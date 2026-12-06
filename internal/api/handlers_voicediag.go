package api

import (
	"net/http"
	"strconv"

	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
)

// VoiceDiagProvider is the read surface of the per-call voice diagnostic
// records (log.voice_diagnostics, issue #1438). The voice composer implements
// it: it keeps the last 256 records in memory, so they do not survive a
// restart.
type VoiceDiagProvider interface {
	// VoiceDiagnosticsEnabled reports whether new calls get a record.
	VoiceDiagnosticsEnabled() bool
	// RecentVoiceDiagnostics returns up to limit records, newest first
	// (limit <= 0: all kept).
	RecentVoiceDiagnostics(limit int) []composer.VoiceDiagRecord
	// VoiceDiagnostic returns one call's record by its call_id.
	VoiceDiagnostic(callID uint64) (composer.VoiceDiagRecord, bool)
}

// voiceDiagUnavailable is the 503 text when the daemon has no voice composer.
const voiceDiagUnavailable = "voice diagnostics need the voice path: this daemon has no voice composer (no SDR pool, or no voice decoder)"

// handleVoiceDiagList answers GET /api/v1/diag/voice: the kept records,
// newest first, optionally narrowed to one voice source (serial=), system
// (system=), talkgroup (tg=) or protocol (protocol=), and capped by limit=
// (default 50).
func (s *Server) handleVoiceDiagList(w http.ResponseWriter, r *http.Request) {
	if s.voiceDiag == nil {
		s.writeError(w, http.StatusServiceUnavailable, voiceDiagUnavailable)
		return
	}
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, "limit must be a non-negative integer")
			return
		}
		limit = n
	}
	var tg uint64
	haveTG := false
	if v := q.Get("tg"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "tg must be a talkgroup number")
			return
		}
		tg, haveTG = n, true
	}
	serial, system, protocol := q.Get("serial"), q.Get("system"), q.Get("protocol")

	out := make([]composer.VoiceDiagRecord, 0)
	for _, rec := range s.voiceDiag.RecentVoiceDiagnostics(0) {
		if serial != "" && rec.Serial != serial {
			continue
		}
		if system != "" && rec.System != system {
			continue
		}
		if protocol != "" && rec.Protocol != protocol {
			continue
		}
		if haveTG && uint64(rec.Talkgroup) != tg {
			continue
		}
		out = append(out, rec)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": s.voiceDiag.VoiceDiagnosticsEnabled(),
		"records": out,
	})
}

// handleVoiceDiagGet answers GET /api/v1/diag/voice/{call_id}: one call's
// record, 404 when it is not (or no longer) kept.
func (s *Server) handleVoiceDiagGet(w http.ResponseWriter, r *http.Request) {
	if s.voiceDiag == nil {
		s.writeError(w, http.StatusServiceUnavailable, voiceDiagUnavailable)
		return
	}
	id, err := strconv.ParseUint(r.PathValue("call_id"), 10, 64)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "call_id must be a number")
		return
	}
	if id == 0 {
		// Calls the engine starts without the voice pool (scan-list calls)
		// all carry call_id 0.
		s.writeError(w, http.StatusBadRequest, "call_id 0 names no single call (scan-list calls have none): list them with ?serial= or ?tg=")
		return
	}
	rec, ok := s.voiceDiag.VoiceDiagnostic(id)
	if !ok {
		s.writeError(w, http.StatusNotFound, "no voice diagnostic record for that call_id (voice diagnostics off when it started, or it is no longer among the last 256 calls)")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}
