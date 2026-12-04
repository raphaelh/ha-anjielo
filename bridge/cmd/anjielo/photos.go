package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// photo is the latest JPEG of one kind (doorbell, motion, alert, gate, lock).
type photo struct {
	jpeg []byte
	at   time.Time
}

// photoStore keeps the latest photo of each kind. The JPEG itself is served
// by GET /api/image/<kind>; the event stream only carries a small notice on
// image/<kind>, so clients download a photo when they need it.
//
// With a directory (PHOTO_DIR), each photo is also written there as
// <kind>.jpg (its modification time is the photo's time) and read back at
// start, so the last photos survive a restart of the bridge.
type photoStore struct {
	mu     sync.Mutex
	m      map[string]photo
	dir    string
	series map[string][]photoSeries // per kind, oldest first, at most keptSeries
}

// photoSeries: the photos taken after one event's first photo (index 1…n),
// kept in memory only: Home Assistant downloads them as soon as announced.
type photoSeries struct {
	eventID string
	photos  []photo
}

// keptSeries: series kept per kind, so a series replaced by the next event's
// before Home Assistant downloaded it stays readable.
const keptSeries = 3

func newPhotoStore() *photoStore {
	return &photoStore{m: map[string]photo{}, series: map[string][]photoSeries{}}
}

// putSeries keeps an event's series (its photos, in order).
func (s *photoStore) putSeries(kind, eventID string, photos []photo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := append(s.series[kind], photoSeries{eventID: eventID, photos: photos})
	if len(l) > keptSeries {
		l = l[len(l)-keptSeries:]
	}
	s.series[kind] = l
}

// seriesPhoto returns photo index (1…n) of an event's series.
func (s *photoStore) seriesPhoto(kind, eventID string, index int) (photo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ser := range s.series[kind] {
		if ser.eventID == eventID && index >= 1 && index <= len(ser.photos) {
			return ser.photos[index-1], true
		}
	}
	return photo{}, false
}

func (s *photoStore) put(kind string, jpeg []byte, at time.Time) {
	s.mu.Lock()
	s.m[kind] = photo{jpeg: jpeg, at: at}
	dir := s.dir
	s.mu.Unlock()
	if dir != "" {
		if err := writePhoto(dir, kind, jpeg, at); err != nil {
			slog.Warn("Photo not saved", "kind", kind, "err", err)
		}
	}
}

// writePhoto writes <dir>/<kind>.jpg atomically (temporary file, rename).
func writePhoto(dir, kind string, jpeg []byte, at time.Time) error {
	tmp, err := os.CreateTemp(dir, kind+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if _, err := tmp.Write(jpeg); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chtimes(tmp.Name(), at, at); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, kind+".jpg"))
}

// load reads the photos saved in dir and keeps writing new ones there.
// Returns the kinds found.
func (s *photoStore) load(dir string, kinds []string) []string {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("Photo directory unusable: photos kept in memory only", "dir", dir, "err", err)
		return nil
	}
	var found []string
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dir = dir
	for _, kind := range kinds {
		path := filepath.Join(dir, kind+".jpg")
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		jpeg, err := os.ReadFile(path)
		if err != nil || len(jpeg) == 0 {
			continue
		}
		s.m[kind] = photo{jpeg: jpeg, at: fi.ModTime()}
		found = append(found, kind)
	}
	return found
}

func (s *photoStore) get(kind string) (photo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.m[kind]
	return p, ok
}

// LoadPhotos restores the photos saved in dir (PHOTO_DIR) and announces them
// on image/<kind>, so Home Assistant shows the last photos after a restart of
// the bridge. New photos are saved there too.
func (h *Handler) LoadPhotos(dir string) {
	for _, kind := range h.photos.load(dir, photoKinds) {
		if p, ok := h.photos.get(kind); ok {
			h.pub.Publish(imageTopic(kind), map[string]any{
				"time": p.at.UTC().Format(time.RFC3339Nano), "size": len(p.jpeg),
			}, true)
		}
	}
}

// publishPhoto stores a new photo and announces it on image/<kind> with
// {"time", "size", "event_id"} (retained). The notice is published once the
// photo is ready, which may be up to a minute after the event that triggered
// it (a ring): automations that send the photo should trigger on this notice,
// not on the event. event_id is the "event_id" of that event; it is left out
// when the photo has no event of its own ("" here).
func (h *Handler) publishPhoto(kind string, jpeg []byte, eventID string) {
	at := h.now()
	h.photos.put(kind, jpeg, at)
	notice := map[string]any{"time": at.UTC().Format(time.RFC3339Nano), "size": len(jpeg)}
	if eventID != "" {
		notice["event_id"] = eventID
	}
	h.pub.Publish(imageTopic(kind), notice, true)
}

// publishSeries stores an event's series and announces each photo on
// photos/<kind> with {"time", "size", "width", "height", "event_id",
// "index"} (not retained: a notice only matters when it comes). The photo is
// served by GET /api/image/<kind>?event=<event_id>&index=<index>.
func (h *Handler) publishSeries(kind, eventID string, photos []seriesPhoto) {
	if len(photos) == 0 {
		return
	}
	stored := make([]photo, len(photos))
	for i, p := range photos {
		stored[i] = photo{jpeg: p.jpeg, at: p.at}
	}
	h.photos.putSeries(kind, eventID, stored)
	for i, p := range photos {
		h.pub.Publish(seriesTopic(kind), map[string]any{
			"time": p.at.UTC().Format(time.RFC3339Nano), "size": len(p.jpeg),
			"width": p.w, "height": p.h, "event_id": eventID, "index": i + 1,
		}, false)
	}
}
