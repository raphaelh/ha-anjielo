package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// With PHOTO_DIR, the last photo of each kind survives a restart of the
// bridge: it is read back and announced again with its original time.
func TestPhotosKeptAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	jpeg := []byte("\xff\xd8 doorbell \xff\xd9")

	h1, _, _ := newTestHandler()
	h1.LoadPhotos(dir) // empty directory: nothing announced
	h1.publishPhoto(photoDoorbell, jpeg, "")

	h2, p2, _ := newTestHandler() // the restarted bridge
	h2.LoadPhotos(dir)
	got, ok := h2.photos.get(photoDoorbell)
	if !ok || !bytes.Equal(got.jpeg, jpeg) || !got.at.Equal(time.Unix(1000, 0)) {
		t.Fatalf("photo not restored: ok=%t at=%s", ok, got.at)
	}
	m, ok := p2.last(imageTopic(photoDoorbell))
	if !ok || !m.retain || !strings.Contains(m.payload, `"time":"1970-01-01T00:16:40Z"`) {
		t.Fatalf("restored photo not announced: %+v", m)
	}
	if _, ok := p2.last(imageTopic(photoMotion)); ok {
		t.Fatal("a photo never taken was announced")
	}
}
