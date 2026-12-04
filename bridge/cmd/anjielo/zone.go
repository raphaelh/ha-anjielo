package main

// Detection zones (DP 239): written from POST /api/cmd/detection_zone.
//
// The value is base64 of [{"ispoly":0,"points":[x1,y1,…,x8,y8]}, …]: 1 to 4
// zones, 8 vertices each, integers 0-100 (% of the picture). The intercom
// echoes any write, then silently clears the zone ([]) if it does not like
// it (4 vertices, {x,y} objects…): so the bridge validates first and writes
// nothing invalid. The write waits for the intercom's echo of DP 239 (it
// rounds some x by 1), which is the answer: DP 239 cannot be queried, it only
// comes in that echo and in the DP burst when the media opens or closes.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	maxZones       = 4
	zoneVertices   = 8
	zoneCoordinate = 100
)

var (
	errBadZones = errors.New("invalid detection zones")
	errNoEcho   = errors.New("the intercom did not echo the detection zones")
)

// zoneEchoTimeout: how long POST /api/cmd/detection_zone waits for the echo.
var zoneEchoTimeout = 6 * time.Second

type zoneDP struct {
	Ispoly int   `json:"ispoly"`
	Points []int `json:"points"`
}

// parseZones validates the request body {"zones":[{"points":[16 integers]}, …]}.
// Any vertex order is accepted (Smart Life allows crossed shapes).
func parseZones(body []byte) ([]zoneDP, error) {
	var req struct {
		Zones []struct {
			Points []json.RawMessage `json:"points"`
		} `json:"zones"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadZones, err)
	}
	if len(req.Zones) < 1 || len(req.Zones) > maxZones {
		return nil, fmt.Errorf("%w: %d zones (1 to %d)", errBadZones, len(req.Zones), maxZones)
	}
	out := make([]zoneDP, 0, len(req.Zones))
	for i, z := range req.Zones {
		if len(z.Points) != 2*zoneVertices {
			return nil, fmt.Errorf("%w: zone %d has %d values (%d expected)", errBadZones, i+1, len(z.Points), 2*zoneVertices)
		}
		pts := make([]int, len(z.Points))
		for j, raw := range z.Points {
			n, err := strconv.Atoi(string(raw))
			if err != nil || n < 0 || n > zoneCoordinate {
				return nil, fmt.Errorf("%w: zone %d value %d = %s (integer 0-%d)", errBadZones, i+1, j+1, raw, zoneCoordinate)
			}
			pts[j] = n
		}
		out = append(out, zoneDP{Ispoly: 0, Points: pts})
	}
	return out, nil
}

// SetZones writes the detection zones and returns them as the intercom echoed
// them. errBadZones: nothing written; errNoSession: intercom disconnected;
// errNoEcho: written, but no echo before ctx ended.
func (h *Handler) SetZones(ctx context.Context, body []byte) ([]any, error) {
	zones, err := parseZones(body)
	if err != nil {
		return nil, err
	}
	if h.Availability() != "online" || h.writeDP == nil {
		return nil, errNoSession
	}
	raw, err := json.Marshal(zones)
	if err != nil {
		return nil, err
	}
	value := base64.StdEncoding.EncodeToString(raw)

	echo := make(chan any, 1)
	h.mu.Lock()
	h.zoneWait = echo
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.zoneWait == echo {
			h.zoneWait = nil
		}
		h.mu.Unlock()
	}()

	if err := h.writeDP(ctx, "239", value); err != nil {
		if errors.Is(err, errNoSession) {
			return nil, errNoSession
		}
		return nil, fmt.Errorf("%w: %w", errNoEcho, err)
	}
	select {
	case v := <-echo:
		_, attrs := decodeZone(v)
		got, _ := attrs["zones"].([]any)
		return got, nil
	case <-ctx.Done():
		return nil, errNoEcho
	}
}
