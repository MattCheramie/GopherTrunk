package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gtdiag "github.com/MattCheramie/GopherTrunk/internal/diag"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// HealthDTO is the body shape returned by GET /api/v1/health. The
// extended fields (every key beyond status + now) let k8s / Nomad
// readiness probes and operator dashboards distinguish "the daemon
// process is up" from "the daemon process is actually doing work".
// All fields are best-effort — missing collaborators (no SDR pool,
// no engine, no history DB) just leave the corresponding field at
// its zero value rather than failing the request.
type HealthDTO struct {
	// Status is always "ok" for a serving daemon — present so old
	// callers that only check `.status == "ok"` keep working.
	Status string `json:"status"`
	// Now is the daemon-side timestamp, rendered in the configured display
	// timezone (display.timezone; local by default). It carries an explicit
	// offset, so a probe can still detect clock skew against its own clock.
	Now time.Time `json:"now"`
	// Version is the daemon build version, redundant with the
	// dedicated /api/v1/version endpoint but useful so probes can
	// confirm process identity in one round-trip.
	Version string `json:"version,omitempty"`
	// PoolAttachedCount is the number of currently-attached SDR
	// devices. Zero means no Devices provider is wired OR every
	// device has detached — both are operator-actionable signals.
	PoolAttachedCount int `json:"pool_attached_count"`
	// ActiveCalls is the count of in-flight voice calls.
	ActiveCalls int `json:"active_calls"`
	// DBConnected reports whether the call-history database is
	// wired. A daemon configured without `db_path` legitimately
	// runs with DBConnected = false.
	DBConnected bool `json:"db_connected"`
	// MetricsEnabled reports whether /metrics is mounted.
	MetricsEnabled bool `json:"metrics_enabled"`
	// AuthMode echoes the bearer-token auth policy
	// ("auto" / "required" / "disabled") so probes can flag a
	// misconfigured production deployment.
	AuthMode string `json:"auth_mode,omitempty"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	body := HealthDTO{
		Status:         "ok",
		Now:            time.Now().In(orLocal(s.displayLoc)),
		Version:        s.version,
		DBConnected:    s.history != nil,
		MetricsEnabled: s.metrics != nil,
	}
	if s.devices != nil {
		attached := 0
		for _, d := range s.devices.Snapshot() {
			if d.Attached {
				attached++
			}
		}
		body.PoolAttachedCount = attached
	}
	if s.engine != nil {
		body.ActiveCalls = len(s.engine.ActiveCalls())
	}
	if s.auth != nil {
		body.AuthMode = s.auth.mode.String()
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	v := s.version
	if v == "" {
		v = "dev"
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": v})
}

// handleDiagBanner serves the diagnostics banner + system snapshot on
// demand so the web UI can show the same macro context (version, OS,
// system specs, detected dongles) the CLI error banner shows. The
// banner exposes host + dongle info, so it is gated: served to any
// caller when diagnostics.verbose_errors is on, otherwise only when
// the request opts in with ?verbose=1 AND is authorized (the same
// trust level the mutation gate grants). Returns 404 when no
// diagnostics collector is wired.
func (s *Server) handleDiagBanner(w http.ResponseWriter, r *http.Request) {
	if s.diagnostics == nil {
		s.writeError(w, http.StatusNotFound, "diagnostics not available")
		return
	}
	if !s.verboseErrors {
		if r.URL.Query().Get("verbose") != "1" {
			s.writeError(w, http.StatusForbidden, "diagnostics banner is restricted; pass ?verbose=1 or enable diagnostics.verbose_errors")
			return
		}
		if status, reason := s.auth.authorize(r); status != 0 {
			s.writeError(w, status, reason)
			return
		}
	}
	si := s.diagnostics.SysInfo()
	writeJSON(w, http.StatusOK, map[string]any{
		"banner":  gtdiag.FormatBannerPlain(si),
		"sysinfo": si,
	})
}

func (s *Server) handleListSystems(w http.ResponseWriter, _ *http.Request) {
	var live []trunking.SiteInfo
	if s.sites != nil {
		live = s.sites.Sites()
	}
	out := make([]SystemDTO, 0, len(s.systems))
	for _, sys := range s.systems {
		dto := systemToDTO(sys)
		overlayLiveIdentity(&dto, live)
		s.overlayTopology(&dto)
		dto.fillIdentityHex()
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"systems": out})
}

func (s *Server) handleGetSystem(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, sys := range s.systems {
		if sys.Name == name {
			dto := systemToDTO(sys)
			if s.sites != nil {
				overlayLiveIdentity(&dto, s.sites.Sites())
			}
			s.overlayTopology(&dto)
			dto.fillIdentityHex()
			writeJSON(w, http.StatusOK, dto)
			return
		}
	}
	s.writeError(w, http.StatusNotFound, "system not found")
}

// handleGetSystemReport serves GET /api/v1/systems/{name}/report: the live
// human-readable P25 network-configuration report (WACN/SysID/NAC, the camped
// site's control channels and neighbours, and the band plan) rendered from the
// SiteTracker's latest topology snapshot. A configured-but-quiet system returns
// an empty report with available=false; an entirely unknown system 404s.
func (s *Server) handleGetSystemReport(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var report string
	available := false
	if reporter, ok := s.sites.(NetworkReporter); ok {
		report, available = reporter.Report(name)
	}
	if !available {
		known := false
		for _, sys := range s.systems {
			if sys.Name == name {
				known = true
				break
			}
		}
		if !known {
			s.writeError(w, http.StatusNotFound, "system not found")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"system": name, "report": report, "available": available})
}

// overlayLiveIdentity fills WACN/SystemID/RFSS/Site on dto from the live
// SiteTracker snapshot (the same data behind GET /api/v1/sites) for the
// matching system. Network identity (WACN/SYSID/RFSS/Site) is decoded from
// P25 status-broadcast TSBKs over the air, not configured, so the static
// config copy in s.systems leaves these zero — this is what populates the
// web "System Information" panel (issue #673). WACN and SystemID are
// system-wide; RFSS/Site reflect the most-recently-heard site (the currently
// camped one). Live non-zero values win; config values survive when nothing
// has been decoded yet.
func overlayLiveIdentity(dto *SystemDTO, sites []trunking.SiteInfo) {
	var rfssAt, wacnAt, sysAt time.Time
	for _, si := range sites {
		if si.System != dto.Name {
			continue
		}
		if si.LastSeen.After(rfssAt) {
			rfssAt = si.LastSeen
			dto.RFSS = si.RFSSID
			dto.Site = si.SiteID
		}
		if si.WACN != 0 && si.LastSeen.After(wacnAt) {
			wacnAt = si.LastSeen
			dto.WACN = si.WACN
		}
		if si.SystemID != 0 && si.LastSeen.After(sysAt) {
			sysAt = si.LastSeen
			dto.SystemID = si.SystemID
		}
	}
}

// overlayTopology fills dto.Neighbors and dto.FrequencyBands from the live
// topology snapshot for the system, when the wired SitesProvider exposes one
// (the SiteTracker does). Both the adjacent sites and the P25 IDEN_UP band plan
// are decoded from control-channel broadcasts over the air, so a
// configured-but-quiet system simply leaves them empty. One snapshot lookup
// feeds both.
func (s *Server) overlayTopology(dto *SystemDTO) {
	tp, ok := s.sites.(NetworkTopologyProvider)
	if !ok {
		return
	}
	if snap, ok := tp.Topology(dto.Name); ok {
		dto.Neighbors = neighborsFromTopology(snap)
		dto.FrequencyBands = bandPlanFromTopology(snap)
		dto.PrimaryControlChannel, dto.SecondaryControlChannels = siteChannelsFromTopology(snap)
		if snap.NAC != 0 {
			dto.NAC = snap.NAC
			dto.NACHex = trunking.IDHex(uint64(snap.NAC))
		}
		if snap.LRA != 0 {
			dto.LRA = snap.LRA
		}
		// TETRA has no WACN/RFSS/Site; its live identity (MCC/MNC/Location Area +
		// colour code) rides the same topology snapshot. Surface it so the Systems
		// panel can render a protocol-appropriate identity block instead of four
		// forever-empty P25 fields. MCC is always present once identity is decoded.
		if snap.MCC != 0 {
			dto.TETRAMCC = snap.MCC
			dto.TETRAMNC = snap.MNC
			dto.TETRALocationArea = snap.LocationArea
			dto.TETRADecodedColourCode = snap.ColorCode
			dto.HasTETRAIdentity = true
		}
	}
}

func (s *Server) handleListTalkgroups(w http.ResponseWriter, r *http.Request) {
	// ?discovered=false hides auto-discovered entries — the operator's "collapse
	// the phantoms" toggle. Any other value (or absent) includes them; the DTO's
	// `discovered` flag lets the UI badge/filter client-side too.
	includeDiscovered := true
	if v := r.URL.Query().Get("discovered"); v == "false" || v == "0" {
		includeDiscovered = false
	}
	// ?system= keeps the records that system's calls use: its own and the
	// ones that apply to every system. Each row carries its `system`, so two
	// systems' talkgroups with one number are two rows (issue #1510).
	system := strings.TrimSpace(r.URL.Query().Get("system"))
	all := s.talkgroups.All()
	out := make([]*TalkgroupDTO, 0, len(all))
	for _, tg := range all {
		if system != "" && tg.System != system && tg.System != "" {
			continue
		}
		if tg.Tag == trunking.DiscoveredTag {
			// A discovered entry whose id is really a subscriber radio is a leaked
			// phantom (the RadioID→TGID retraction race); never surface it, even
			// when discovered entries are included. Reactive retraction usually
			// removes it already; this closes the window where it hasn't yet.
			if s.engine != nil && s.engine.IsKnownRadio(tg.ID) {
				continue
			}
			if !includeDiscovered {
				continue
			}
		}
		out = append(out, talkgroupToDTO(tg))
	}
	writeJSON(w, http.StatusOK, map[string]any{"talkgroups": out})
}

// handleGetTalkgroup returns one talkgroup.
//
//	GET /api/v1/talkgroups/{id}?system=<name>
//
// With ?system= it is the record that system's calls use; with an empty
// ?system=, the record every system shares. Without it, the one record with
// this id; 409 if more than one system has one (issue #1510), so a client
// never gets another system's record by accident.
func (s *Server) handleGetTalkgroup(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid talkgroup id")
		return
	}
	var tg *trunking.TalkGroup
	if system := strings.TrimSpace(r.URL.Query().Get("system")); system != "" {
		tg = s.talkgroups.Lookup(system, uint32(id))
	} else if r.URL.Query().Has("system") {
		// ?system= with no value: the record every system shares.
		tg = s.talkgroups.Shared(uint32(id))
	} else {
		switch found := s.talkgroups.Matching(uint32(id)); len(found) {
		case 0:
		case 1:
			tg = found[0]
		default:
			s.writeError(w, http.StatusConflict, ambiguousTalkgroup(uint32(id), found).Error())
			return
		}
	}
	if tg == nil {
		s.writeError(w, http.StatusNotFound, "talkgroup not found")
		return
	}
	writeJSON(w, http.StatusOK, talkgroupToDTO(tg))
}

// ambiguousTalkgroup names the systems that have a talkgroup id.
func ambiguousTalkgroup(id uint32, found []*trunking.TalkGroup) *trunking.AmbiguousTalkgroupError {
	systems := make([]string, 0, len(found))
	for _, tg := range found {
		name := tg.System
		if name == "" {
			name = "(every system)"
		}
		systems = append(systems, name)
	}
	return &trunking.AmbiguousTalkgroupError{ID: id, Systems: systems}
}

func (s *Server) handleActiveCalls(w http.ResponseWriter, _ *http.Request) {
	if s.engine == nil {
		writeJSON(w, http.StatusOK, map[string]any{"calls": []ActiveCallDTO{}})
		return
	}
	active := s.engine.ActiveCalls()
	observed := s.engine.ObservedCalls()
	out := make([]ActiveCallDTO, 0, len(active)+len(observed))
	for _, ac := range active {
		out = append(out, activeCallToDTO(ac, true))
	}
	// Control-channel-observed calls a tuner isn't following (every voice
	// device busy) so the operator sees every talkgroup up on the system.
	for _, ac := range observed {
		out = append(out, activeCallToDTO(ac, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": out})
}

// handleCallHistory queries the persisted call_log table.
//
//	?system=<name>      filter by system
//	?group_id=<n>       filter by talkgroup
//	?since=<rfc3339>    only calls started at/after this time
//	?until=<rfc3339>    only calls started before this time
//	?limit=<n>          cap rows (default 100, max 1000)
//	?only_ended=true    skip calls that haven't ended
func (s *Server) handleCallHistory(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		s.writeError(w, http.StatusServiceUnavailable, "call log persistence is not enabled")
		return
	}
	q := r.URL.Query()
	f := HistoryFilter{
		System: q.Get("system"),
		Limit:  100,
	}
	if v := q.Get("group_id"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid group_id")
			return
		}
		f.GroupID = uint32(n)
	}
	// source_id narrows to the calls one radio was heard in: the per-RID view
	// of the call log, so an operator can find and play a radio's recordings
	// rather than only a talkgroup's. A call matches on its own source (its
	// last talker) or on the talker of any of its recording files (#1379).
	if v := q.Get("source_id"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid source_id")
			return
		}
		f.SourceID = uint32(n)
	}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid since (want RFC3339)")
			return
		}
		f.Since = t
	}
	if v := q.Get("until"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid until (want RFC3339)")
			return
		}
		f.Until = t
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		if n > 1000 {
			n = 1000
		}
		f.Limit = n
	}
	if q.Get("only_ended") == "true" {
		f.OnlyEnded = true
	}
	// Free-text search (alias / system / protocol substring, or an exact
	// talkgroup / RID when numeric) and flag filters — the search every
	// call-playback front end offers and the History panel lacked.
	f.Query = strings.TrimSpace(q.Get("q"))
	f.Protocol = strings.TrimSpace(q.Get("protocol"))
	for _, fl := range []struct {
		key string
		dst **bool
	}{{"encrypted", &f.Encrypted}, {"emergency", &f.Emergency}} {
		if v := q.Get(fl.key); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				s.writeError(w, http.StatusBadRequest, "invalid "+fl.key+" (want true/false)")
				return
			}
			*fl.dst = &b
		}
	}
	format := strings.ToLower(q.Get("format"))
	if format == "csv" && f.Limit == 100 && q.Get("limit") == "" {
		// An export wants the whole filtered range, not the UI page size.
		f.Limit = 1000
	}
	rows, err := s.history.History(r.Context(), f)
	if err != nil {
		s.log.Warn("api: history query failed", "err", err)
		s.writeError(w, http.StatusInternalServerError, "history query failed")
		return
	}
	if rows == nil {
		rows = []CallRow{}
	}
	if format == "csv" {
		writeCallHistoryCSV(w, rows)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"calls": rows})
}

// writeCallHistoryCSV renders call rows as a CSV download (?format=csv on
// the history endpoint): one row per call with the identity, flags, timing,
// quality and recording columns, timestamps in RFC3339 UTC. The column
// order is stable so spreadsheets and scripts can rely on it.
func writeCallHistoryCSV(w http.ResponseWriter, rows []CallRow) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="gophertrunk-calls.csv"`)
	w.WriteHeader(http.StatusOK)
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"id", "started_at", "ended_at", "duration_ms", "system", "protocol",
		"group_id", "talkgroup_alpha", "source_id", "source_alpha", "frequency_hz",
		"timeslot", "individual", "encrypted", "algorithm_id", "key_id", "emergency",
		"data_call", "priority", "end_reason", "device_serial", "signal_dbfs",
		"evm_pct", "snr_db", "has_recording", "transcript",
	})
	f := func(v *float64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatFloat(*v, 'f', 2, 64)
	}
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	for _, r := range rows {
		ended := ""
		if !r.EndedAt.IsZero() {
			ended = r.EndedAt.UTC().Format(time.RFC3339)
		}
		alg := ""
		if r.Encrypted || r.AlgorithmID != 0 {
			alg = fmt.Sprintf("0x%02X", r.AlgorithmID)
		}
		_ = cw.Write([]string{
			strconv.FormatInt(r.ID, 10),
			r.StartedAt.UTC().Format(time.RFC3339),
			ended,
			strconv.FormatInt(r.DurationMs, 10),
			r.System, r.Protocol,
			strconv.FormatUint(uint64(r.GroupID), 10), r.TalkgroupAlpha,
			strconv.FormatUint(uint64(r.SourceID), 10), r.SourceAlpha,
			strconv.FormatUint(uint64(r.FrequencyHz), 10),
			strconv.Itoa(int(r.Timeslot)), b(r.Individual), b(r.Encrypted), alg,
			strconv.Itoa(int(r.KeyID)), b(r.Emergency), b(r.DataCall),
			strconv.Itoa(int(r.Priority)), r.EndReason, r.DeviceSerial,
			f(r.SignalDbFS), f(r.EVMPct), f(r.SNRDb), b(r.HasRecording), r.Transcript,
		})
	}
	cw.Flush()
}

// handleCallAudio streams the finished recording for one call so the web UI
// can play a past transmission (the call-history "play" button). The call id
// is resolved to its file(s) through the RecordingProvider capability — the
// filesystem path is never exposed to the client — and a single file is served
// with range support (http.ServeContent) so the browser can seek.
//
// A call recorded in per-transmission grouping has one file PER OVER (the
// recorder rolls the file on a talker change). Serving only the row's single
// path played the first over and silently dropped the rest — a 30 s call with
// a 4 s "recording". With a RecordingSegmentsProvider every segment is decoded
// (WAV or FLAC, content-sniffed) and concatenated into one WAV, with the real
// silence between overs restored (capped, see concatRecordingSegments) so the
// talker change is audible and the timeline stays roughly honest.
//
//	GET /api/v1/calls/{id}/audio
func (s *Server) handleCallAudio(w http.ResponseWriter, r *http.Request) {
	if s.history == nil {
		s.writeError(w, http.StatusServiceUnavailable, "call log persistence is not enabled")
		return
	}
	prov, ok := s.history.(RecordingProvider)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "recording playback is not available")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, http.StatusBadRequest, "invalid call id")
		return
	}
	segs, err := s.recordingSegments(r.Context(), prov, id)
	if err != nil {
		s.log.Warn("api: recording path lookup failed", "err", err, "call", id)
		s.writeError(w, http.StatusInternalServerError, "recording lookup failed")
		return
	}
	if len(segs) == 0 {
		s.writeError(w, http.StatusNotFound, "no recording for this call")
		return
	}
	// Validate every segment's path the same way (see validRecordingPath); a
	// bad row must never make the endpoint serve a non-recording.
	for i := range segs {
		p, ok := validRecordingPath(segs[i].Path)
		if !ok {
			s.writeError(w, http.StatusNotFound, "recording unavailable")
			return
		}
		segs[i].Path = p
	}
	if len(segs) > 1 {
		wav, err := concatRecordingSegments(segs)
		if err == nil {
			w.Header().Set("Content-Type", "audio/wav")
			http.ServeContent(w, r, "call.wav", time.Time{}, bytes.NewReader(wav))
			return
		}
		// e.g. an MP3-transcoded segment the PCM reader can't decode —
		// degrade to the first segment rather than 404 a call that has audio.
		s.log.Warn("api: concatenating segment recordings failed; serving the first segment",
			"call", id, "segments", len(segs), "err", err)
	}
	s.serveRecordingFile(w, r, segs[0].Path)
}

// serveRecordingFile serves one recording file as it is on disk, with range
// support. path must already have passed validRecordingPath.
func (s *Server) serveRecordingFile(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		// Retention may have deleted it, or the volume moved.
		s.writeError(w, http.StatusNotFound, "recording file is gone")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		s.writeError(w, http.StatusNotFound, "recording unavailable")
		return
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp3":
		w.Header().Set("Content-Type", "audio/mpeg")
	case ".flac":
		w.Header().Set("Content-Type", "audio/flac")
	default:
		w.Header().Set("Content-Type", "audio/wav")
	}
	http.ServeContent(w, r, filepath.Base(path), fi.ModTime(), f)
}

// handleRecordingFeed is the finalized-recording feed (issue #1288 §10): every
// recording the recorder finished, in completion order, each with its call's
// metadata and a URL for the original file. A consumer keeps the last id it
// processed and asks for the ones after it, so it can catch up on whatever
// finished while it was down; re-reading from an older id returns the same
// entries with the same ids, so a duplicate is recognisable. An entry appears
// only once its file is finalized, so a partial recording is never listed.
//
//	GET /api/v1/recordings?after=<id>&limit=<n>   (limit default 100, max 1000)
//
// The response's next_after is the cursor for the following request (the
// last id returned, or after itself when there were none).
func (s *Server) handleRecordingFeed(w http.ResponseWriter, r *http.Request) {
	prov, ok := s.history.(RecordingFeedProvider)
	if s.history == nil || !ok {
		s.writeError(w, http.StatusServiceUnavailable, "call log persistence is not enabled")
		return
	}
	q := r.URL.Query()
	var after int64
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, http.StatusBadRequest, "invalid after (want a recording id)")
			return
		}
		after = n
	}
	limit := 100
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			s.writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = min(n, 1000)
	}
	recs, err := prov.RecordingFeed(r.Context(), after, limit)
	if err != nil {
		s.log.Warn("api: recording feed query failed", "err", err)
		s.writeError(w, http.StatusInternalServerError, "recording feed query failed")
		return
	}
	next := after
	for i := range recs {
		recs[i].Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(recs[i].path)), ".")
		recs[i].AudioURL = "/api/v1/recordings/" + strconv.FormatInt(recs[i].ID, 10) + "/audio"
		next = recs[i].ID
	}
	if recs == nil {
		recs = []FinalizedRecording{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"recordings": recs, "next_after": next})
}

// handleRecordingAudio serves one finalized recording's original file (WAV,
// FLAC or MP3 as recorded) by its feed id, unlike /calls/{id}/audio, which
// joins a multi-over call's segments into one WAV for playback.
//
//	GET /api/v1/recordings/{id}/audio
func (s *Server) handleRecordingAudio(w http.ResponseWriter, r *http.Request) {
	prov, ok := s.history.(RecordingFeedProvider)
	if s.history == nil || !ok {
		s.writeError(w, http.StatusServiceUnavailable, "call log persistence is not enabled")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, http.StatusBadRequest, "invalid recording id")
		return
	}
	path, err := prov.RecordingFileByID(r.Context(), id)
	if err != nil {
		s.log.Warn("api: recording file lookup failed", "err", err, "recording", id)
		s.writeError(w, http.StatusInternalServerError, "recording lookup failed")
		return
	}
	if path == "" {
		s.writeError(w, http.StatusNotFound, "no such recording")
		return
	}
	p, ok := validRecordingPath(path)
	if !ok {
		s.writeError(w, http.StatusNotFound, "recording unavailable")
		return
	}
	s.serveRecordingFile(w, r, p)
}

// recordingSegments resolves a call id to its recording file(s): every segment
// when the provider can enumerate them, else the row's single path.
func (s *Server) recordingSegments(ctx context.Context, prov RecordingProvider, id int64) ([]RecordingSegment, error) {
	if sp, ok := prov.(RecordingSegmentsProvider); ok {
		return sp.RecordingSegmentsByID(ctx, id)
	}
	path, err := prov.RecordingPathByID(ctx, id)
	if err != nil || path == "" {
		return nil, err
	}
	return []RecordingSegment{{Path: path}}, nil
}

// validRecordingPath makes a stored recording path absolute and checks it is
// plausibly a recording before it is opened: an absolute audio file, no
// traversal, one of the recorder's extensions. Returns the resolved path.
func validRecordingPath(path string) (string, bool) {
	// Rows written while recordings.dir resolved to a relative path (a
	// relative -config invocation, before config.Load absolutized the resolve
	// base) store cwd-relative recording paths. The recorder wrote them
	// relative to the daemon's working directory, so resolving against the
	// same cwd is exactly what makes the file reachable — without this every
	// such row 404'd as "unavailable" while the file was on disk.
	if !filepath.IsAbs(path) {
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if !filepath.IsAbs(path) || strings.Contains(path, "..") ||
		(ext != ".wav" && ext != ".mp3" && ext != ".flac") {
		return "", false
	}
	return path, true
}

// handleListDevices returns the SDR pool snapshot — every opened
// device with its role, configured gain/PPM/bias-tee, tuner identity,
// and the gain ladder. Returns 503 when the daemon was started without
// a pool (e.g. integration tests with no SDR hints in config).
func (s *Server) handleListDevices(w http.ResponseWriter, _ *http.Request) {
	if s.devices == nil {
		writeJSON(w, http.StatusOK, map[string]any{"devices": []any{}})
		return
	}
	devs := s.devices.Snapshot()
	if devs == nil {
		devs = []sdr.SDRStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devs})
}
