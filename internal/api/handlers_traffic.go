package api

import (
	"net/http"
	"strconv"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// trafficDefaultLimit / trafficMaxLimit bound the ended runs one request
// returns.
const (
	trafficDefaultLimit = 100
	trafficMaxLimit     = 1024
)

// TrafficProvider is the read side of the traffic tracker, supplying
// GET /api/v1/traffic (issue #1607): the runs of traffic no decoded grant
// accounts for that are in progress, and the most recent ones that ended.
// RecentTraffic returns newest first, up to limit (limit <= 0 = all retained).
type TrafficProvider interface {
	ActiveTraffic() []trunking.TrafficActivity
	RecentTraffic(limit int) []trunking.TrafficActivity
}

// handleTraffic answers GET /api/v1/traffic: the pollable form of the
// traffic.start / traffic.end events. "active" holds the runs in progress,
// one per busy timeslot (oldest first, duration_ms brought up to now);
// "recent" the ones that ended, newest first.
//
// These are not calls: a run is a timeslot that carries traffic while no
// grant for it was decoded, as on a TETRA cell that encrypts its signalling.
// A call GopherTrunk follows is under /api/v1/calls/active instead.
//
// Query params:
//   - system: restrict both lists to one trunking-system name (exact match).
//   - limit:  max ended runs (default trafficDefaultLimit, capped at
//     trafficMaxLimit).
//
// Always 200; both lists empty when the tracker is not wired.
func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	active := []trunking.TrafficActivity{}
	recent := []trunking.TrafficActivity{}
	if s.traffic != nil {
		limit := trafficDefaultLimit
		if v := r.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		if limit > trafficMaxLimit {
			limit = trafficMaxLimit
		}
		system := r.URL.Query().Get("system")
		for _, a := range s.traffic.ActiveTraffic() {
			if system == "" || a.System == system {
				active = append(active, a)
			}
		}
		// With a system filter, read every retained run and cap after
		// filtering, so the filtered list still reaches limit.
		fetch := limit
		if system != "" {
			fetch = 0
		}
		for _, a := range s.traffic.RecentTraffic(fetch) {
			if system != "" && a.System != system {
				continue
			}
			recent = append(recent, a)
			if len(recent) >= limit {
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": active, "recent": recent})
}
