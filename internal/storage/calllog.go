package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// CallLog persists trunking calls to the SQLite call_log table by
// subscribing to events.KindCallStart and events.KindCallEnd on the
// shared events bus.
//
// Rows are keyed by (device_serial, started_at). On CallStart we INSERT
// with a NULL ended_at; on CallEnd we UPDATE the matching row with the
// ended_at, duration, and end-reason. The unique index in the schema
// keeps duplicate-start events idempotent.
type CallLog struct {
	db        *DB
	bus       *events.Bus
	log       *slog.Logger
	sub       *events.Subscription
	runDone   chan struct{}
	closeOnce sync.Once
	// ridAlias resolves a source radio ID to its human alias/name (from the
	// operator RID catalogue + live-decoded talker aliases). Optional — nil
	// leaves source_alpha unresolved. Set via SetRIDResolver.
	ridAlias func(radioID uint32) string
}

// SetRIDResolver installs the source-radio alias resolver used to stamp
// source_alpha onto call records — "who was talking", not just the RID.
// Safe to call once before Run. A nil fn (or nil resolver) leaves
// source_alpha NULL.
func (c *CallLog) SetRIDResolver(fn func(radioID uint32) string) { c.ridAlias = fn }

// sourceAlpha resolves the source radio's alias, or "" when no resolver is
// set or the radio is unknown / anonymous (id 0).
func (c *CallLog) sourceAlpha(radioID uint32) string {
	if c.ridAlias == nil || radioID == 0 {
		return ""
	}
	return c.ridAlias(radioID)
}

// NewCallLog wires the call log to the bus. It subscribes immediately
// so callers can publish events before Run is called.
func NewCallLog(db *DB, bus *events.Bus, logger *slog.Logger) (*CallLog, error) {
	if db == nil {
		return nil, errors.New("storage/calllog: DB is required")
	}
	if bus == nil {
		return nil, errors.New("storage/calllog: events.Bus is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	cl := &CallLog{
		db:      db,
		bus:     bus,
		log:     logger,
		runDone: make(chan struct{}),
	}
	cl.sub = bus.Subscribe()
	return cl, nil
}

// Run drains call.start / call.end events until ctx cancels.
func (c *CallLog) Run(ctx context.Context) error {
	defer close(c.runDone)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-c.sub.C:
			if !ok {
				return nil
			}
			switch ev.Kind {
			case events.KindCallStart:
				if cs, ok := ev.Payload.(trunking.CallStart); ok {
					if err := c.recordStart(cs); err != nil {
						c.log.Warn("calllog: insert start failed", "err", err, "device", cs.DeviceSerial)
					}
				}
			case events.KindCallEnd:
				if ce, ok := ev.Payload.(trunking.CallEnd); ok {
					if err := c.recordEnd(ce); err != nil {
						c.log.Warn("calllog: update end failed", "err", err, "device", ce.DeviceSerial)
					}
				}
			case events.KindCallComplete:
				// The recorder finished writing the WAV; stamp its path onto the
				// row so History can offer playback. Fired after CallEnd, keyed by
				// the same (device_serial, started_at).
				if cc, ok := ev.Payload.(trunking.CallComplete); ok {
					if err := c.recordComplete(cc); err != nil {
						c.log.Warn("calllog: update recording path failed", "err", err, "device", cc.DeviceSerial)
					}
				}
			}
		}
	}
}

// Close releases the bus subscription and waits for Run to drain.
func (c *CallLog) Close() error {
	c.closeOnce.Do(func() {
		c.sub.Close()
		select {
		case <-c.runDone:
		case <-time.After(time.Second):
		}
	})
	return nil
}

func (c *CallLog) recordStart(cs trunking.CallStart) error {
	alpha := ""
	if cs.Talkgroup != nil {
		alpha = cs.Talkgroup.AlphaTag
	}
	const q = `
INSERT OR REPLACE INTO call_log (
    system, protocol, group_id, source_id, frequency_hz,
    encrypted, algorithm_id, key_id, emergency, data_call, individual, timeslot, priority,
    device_serial, started_at, talkgroup_alpha, source_alpha
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := c.db.sql.Exec(q,
		cs.Grant.System, cs.Grant.Protocol, cs.Grant.GroupID, cs.Grant.SourceID, cs.Grant.FrequencyHz,
		boolToInt(cs.Grant.Encrypted), cs.Grant.AlgorithmID, cs.Grant.KeyID,
		boolToInt(cs.Grant.Emergency), boolToInt(cs.Grant.DataCall), boolToInt(cs.Grant.Individual),
		cs.Grant.Timeslot, cs.Grant.Priority,
		cs.DeviceSerial, cs.StartedAt.UnixNano(),
		alpha, c.sourceAlpha(cs.Grant.SourceID),
	)
	return err
}

func (c *CallLog) recordEnd(ce trunking.CallEnd) error {
	// Persist the call's final identity alongside the end timestamp. On
	// P25 Phase 2 compressed grants the SourceID (RID) starts at 0 and is
	// only backfilled mid-call on the traffic channel; ALGID/KID likewise
	// surface mid-call (P25 Phase 1 LDU2, Phase 2 EncryptionSync). The
	// engine backfills these onto the bound grant, so ce.Grant carries the
	// real values here — without this UPDATE the history row would keep the
	// grant-time placeholders (source_id=0, algorithm_id=0) and the RID
	// would never appear in call history (issue #696).
	//
	// The guards mirror the voice pool's never-downgrade semantics
	// (UpdateSource / UpdateEncryption): COALESCE(NULLIF(?, 0), col) keeps a
	// legitimate start-time value when the end grant is still zero (source_id,
	// algorithm_id, key_id, priority), and the CASE only ever latches
	// encrypted / emergency / individual on (never off). A DMR Tier III / P25
	// Phase 2 grant carries no Service Options, so the emergency + priority bits
	// arrive only on the traffic channel (UpdateSource) and must be persisted
	// here, the same way encrypted already is. individual latches on too: a
	// TETRA unit-to-unit destination cannot be flagged on first sighting, so a
	// call can be recognised as individual after its start row is written.
	// signal_dbfs uses COALESCE(?, signal_dbfs) with a NULL-valued bind
	// when the call carried no measurement, so a non-composer end (watchdog
	// timeout, preemption, shutdown) never clobbers a value an earlier
	// composer stamp may have written. nil → NULL → keeps the existing cell.
	//
	// A value that is not finite binds NULL as well (finiteNull): SQLite
	// stores ±Inf as it is given, and one such cell made every JSON reader of
	// the row fail (issue #1492).
	sig := finiteNull(ce.SignalDbFS)
	// evm_pct / snr_db use the same COALESCE(?, col) never-clobber discipline
	// as signal_dbfs: a non-composer end (or a non-Phase-1 chain) carries no
	// measurement, so a NULL bind keeps whatever an earlier composer stamp wrote.
	evm, snr := finiteNull(ce.EVMPct), finiteNull(ce.SNRDb)
	const q = `
UPDATE call_log
   SET ended_at = ?,
       duration_ms = ?,
       end_reason = ?,
       source_id    = COALESCE(NULLIF(?, 0), source_id),
       encrypted    = CASE WHEN ? != 0 THEN 1 ELSE encrypted END,
       emergency    = CASE WHEN ? != 0 THEN 1 ELSE emergency END,
       individual   = CASE WHEN ? != 0 THEN 1 ELSE individual END,
       algorithm_id = COALESCE(NULLIF(?, 0), algorithm_id),
       key_id       = COALESCE(NULLIF(?, 0), key_id),
       priority     = COALESCE(NULLIF(?, 0), priority),
       source_alpha = COALESCE(NULLIF(?, ''), source_alpha),
       signal_dbfs  = COALESCE(?, signal_dbfs),
       evm_pct      = COALESCE(?, evm_pct),
       snr_db       = COALESCE(?, snr_db)
 WHERE device_serial = ? AND started_at = ?`
	_, err := c.db.sql.Exec(q,
		ce.EndedAt.UnixNano(),
		ce.Duration().Milliseconds(),
		ce.Reason.String(),
		ce.Grant.SourceID,
		boolToInt(ce.Grant.Encrypted),
		boolToInt(ce.Grant.Emergency),
		boolToInt(ce.Grant.Individual),
		ce.Grant.AlgorithmID,
		ce.Grant.KeyID,
		ce.Grant.Priority,
		// Re-resolve from the end grant's SourceID: a compressed grant's RID is
		// backfilled mid-call, so the source alias may only be resolvable now.
		c.sourceAlpha(ce.Grant.SourceID),
		sig,
		evm,
		snr,
		ce.DeviceSerial, ce.StartedAt.UnixNano(),
	)
	return err
}

// recordComplete attaches a finished recording file to its call row. Keyed
// by (device_serial, CALL started_at) — cc.CallStart(), not cc.StartedAt —
// because a per-transmission segment roll announces each over with its OWN
// start time, which matched no row: a multi-over call kept only its first
// segment's recording and every later over was orphaned on disk (the "30 s
// call with a 4 s recording" report). Every file lands in call_recordings
// (ordered by segment, deduped on path so a replayed event is harmless), and
// call_log.recording_path keeps the FIRST file so HasRecording / the legacy
// single-path readers see the call as recorded. A CallComplete with no
// matching row (a recording without a persisted call, e.g. replay tooling)
// attaches nothing and is not an error.
func (c *CallLog) recordComplete(cc trunking.CallComplete) error {
	if cc.AudioPath == "" {
		return nil
	}
	callKey := cc.CallStart().UnixNano()
	const q = `
UPDATE call_log
   SET recording_path = COALESCE(recording_path, NULLIF(?, ''))
 WHERE device_serial = ? AND started_at = ?`
	if _, err := c.db.sql.Exec(q, cc.AudioPath, cc.DeviceSerial, callKey); err != nil {
		return err
	}
	var endedAt any
	if !cc.EndedAt.IsZero() {
		endedAt = cc.EndedAt.UnixNano()
	}
	const ins = `
INSERT OR IGNORE INTO call_recordings (call_id, seq, path, started_at, ended_at, iq_lost_chunks, source_id)
SELECT id, ?, ?, ?, ?, ?, ? FROM call_log WHERE device_serial = ? AND started_at = ?`
	_, err := c.db.sql.Exec(ins, cc.Segment, cc.AudioPath, cc.StartedAt.UnixNano(), endedAt,
		int64(cc.IQLostChunks), int64(cc.Grant.SourceID), cc.DeviceSerial, callKey)
	return err
}

// HistoryFilter narrows a History query.
type HistoryFilter struct {
	System  string
	GroupID uint32 // 0 = no filter (filters call_log.group_id)
	// SourceID keeps the calls this radio (RID) was heard in: the call row's
	// own source (its last talker) or the talker of any of its recording
	// files, so a radio that spoke first and was answered is still found
	// (#1379). 0 = no filter.
	SourceID  uint32
	Since     time.Time
	Until     time.Time
	Limit     int
	OnlyEnded bool
	// Query is a free-text search: a case-insensitive substring match
	// against the talkgroup alias, the source alias, the system name and
	// the protocol, or an exact match on the talkgroup / source ID when the
	// text is a number. Empty = no filter. This is the "search by name"
	// every call-playback front end (rdio-scanner, OpenMHz) offers.
	Query string
	// Encrypted / Emergency, when non-nil, keep only rows whose flag equals
	// the pointed-to value.
	Encrypted *bool
	Emergency *bool
	// Protocol narrows to one protocol name (e.g. "p25", "dmr-tier2").
	Protocol string
	// IDs, when non-empty, keeps only these call rows.
	IDs []int64
}

// CallRow is one row from the call_log table.
type CallRow struct {
	ID          int64  `json:"id"`
	System      string `json:"system"`
	Protocol    string `json:"protocol"`
	GroupID     uint32 `json:"group_id"`
	SourceID    uint32 `json:"source_id"`
	FrequencyHz uint32 `json:"frequency_hz"`
	Encrypted   bool   `json:"encrypted"`
	AlgorithmID uint8  `json:"algorithm_id"`
	KeyID       uint16 `json:"key_id"`
	Emergency   bool   `json:"emergency"`
	DataCall    bool   `json:"data_call"`
	// Individual is true for a unit-to-unit / private call, where GroupID is a
	// target radio address rather than a talkgroup. Omitted for group calls.
	Individual bool `json:"individual,omitempty"`
	// Timeslot is the 1-based DMR TDMA slot (0 = n/a, 1 = TS1, 2 = TS2).
	Timeslot uint8 `json:"timeslot,omitempty"`
	// Priority is the call's on-air signalled priority (service-options low
	// 3 bits, 0 = none/lowest). Distinct from a talkgroup's configured priority.
	Priority       uint8     `json:"priority,omitempty"`
	DeviceSerial   string    `json:"device_serial"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at,omitempty"` // zero if call still active
	DurationMs     int64     `json:"duration_ms,omitempty"`
	EndReason      string    `json:"end_reason,omitempty"`
	TalkgroupAlpha string    `json:"talkgroup_alpha,omitempty"`
	// SourceAlpha is the resolved alias/name of the source radio (RID), from
	// the operator RID catalogue + live-decoded talker aliases; "" when
	// unresolved.
	SourceAlpha string `json:"source_alpha,omitempty"`
	// Talkers lists every radio heard in the call, in the order each first
	// spoke, when there was more than one: the talkers of the call's
	// recording files (call_recordings.source_id), then SourceID if no file
	// names it. SourceID alone is the call's LAST talker, so a reply that
	// keyed inside the hangtime hid the radio that opened the call (#1379).
	// nil for a single-radio call and for a call recorded before the files
	// carried their talker.
	Talkers []uint32 `json:"talkers,omitempty"`
	// SignalDbFS is the call's mean received channel power in dBFS
	// (channel power, not calibrated RSSI or SNR). nil when unmeasured.
	SignalDbFS *float64 `json:"signal_dbfs,omitempty"`
	// EVMPct / SNRDb are the call's demod quality — RMS error-vector
	// magnitude (%) and estimated symbol SNR (dB). nil when unmeasured
	// (only P25 Phase 1 chains measure them). These ARE the demod-quality
	// figures to compare against another decoder, unlike SignalDbFS.
	EVMPct *float64 `json:"evm_pct,omitempty"`
	SNRDb  *float64 `json:"snr_db,omitempty"`
	// HasRecording is true when a finished recording is on disk for this call
	// (recording_path is set). The path itself is deliberately not serialised —
	// the UI plays via GET /api/v1/calls/{id}/audio, not a filesystem path.
	HasRecording bool `json:"has_recording,omitempty"`
	// Transcript is the speech-to-text of the call's recording(s) when the
	// transcription backend produced one.
	Transcript string `json:"transcript,omitempty"`
}

// History queries the call_log with the supplied filter, newest-first.
func (d *DB) History(ctx context.Context, f HistoryFilter) ([]CallRow, error) {
	q := `SELECT id, system, protocol, group_id, source_id, frequency_hz,
	             encrypted, algorithm_id, key_id, emergency, data_call, individual, timeslot, priority,
	             device_serial, started_at, ended_at, duration_ms,
	             end_reason, talkgroup_alpha, source_alpha, signal_dbfs, evm_pct, snr_db,
	             recording_path, transcript
	      FROM call_log WHERE 1=1`
	args := []any{}
	if f.System != "" {
		q += " AND system = ?"
		args = append(args, f.System)
	}
	if f.GroupID != 0 {
		q += " AND group_id = ?"
		args = append(args, f.GroupID)
	}
	if f.SourceID != 0 {
		// The row's source is only the call's last talker; the files name
		// the radio of each over (idx_call_recordings_source).
		q += " AND (source_id = ? OR id IN (SELECT call_id FROM call_recordings WHERE source_id = ?))"
		args = append(args, f.SourceID, f.SourceID)
	}
	if !f.Since.IsZero() {
		q += " AND started_at >= ?"
		args = append(args, f.Since.UnixNano())
	}
	if !f.Until.IsZero() {
		q += " AND started_at < ?"
		args = append(args, f.Until.UnixNano())
	}
	if f.OnlyEnded {
		q += " AND ended_at IS NOT NULL"
	}
	if f.Protocol != "" {
		q += " AND protocol = ?"
		args = append(args, f.Protocol)
	}
	if len(f.IDs) > 0 {
		q += " AND id IN (?" + strings.Repeat(",?", len(f.IDs)-1) + ")"
		for _, id := range f.IDs {
			args = append(args, id)
		}
	}
	if f.Encrypted != nil {
		q += " AND encrypted = ?"
		args = append(args, boolInt(*f.Encrypted))
	}
	if f.Emergency != nil {
		q += " AND emergency = ?"
		args = append(args, boolInt(*f.Emergency))
	}
	if t := strings.TrimSpace(f.Query); t != "" {
		like := "%" + strings.ToLower(t) + "%"
		q += " AND (LOWER(COALESCE(talkgroup_alpha,'')) LIKE ? OR LOWER(COALESCE(source_alpha,'')) LIKE ? OR LOWER(system) LIKE ? OR LOWER(protocol) LIKE ? OR LOWER(COALESCE(transcript,'')) LIKE ?"
		args = append(args, like, like, like, like, like)
		if n, err := strconv.ParseUint(t, 10, 32); err == nil {
			q += " OR group_id = ? OR source_id = ?"
			args = append(args, n, n)
		}
		q += ")"
	}
	q += " ORDER BY started_at DESC"
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("storage: query history: %w", err)
	}
	defer rows.Close()
	var out []CallRow
	for rows.Next() {
		var r CallRow
		var startNs int64
		var endNs sql.NullInt64
		var durMs sql.NullInt64
		var reason sql.NullString
		var alpha, srcAlpha, recPath, transcript sql.NullString
		var sig, evm, snr sql.NullFloat64
		var enc, emer, data, indiv, algID, keyID, slot, prio int
		if err := rows.Scan(
			&r.ID, &r.System, &r.Protocol, &r.GroupID, &r.SourceID, &r.FrequencyHz,
			&enc, &algID, &keyID, &emer, &data, &indiv, &slot, &prio, &r.DeviceSerial,
			&startNs, &endNs, &durMs, &reason, &alpha, &srcAlpha, &sig, &evm, &snr,
			&recPath, &transcript,
		); err != nil {
			return nil, err
		}
		r.HasRecording = recPath.Valid && recPath.String != ""
		if transcript.Valid {
			r.Transcript = transcript.String
		}
		r.Encrypted = enc != 0
		r.AlgorithmID = uint8(algID)
		r.KeyID = uint16(keyID)
		r.Emergency = emer != 0
		r.DataCall = data != 0
		r.Individual = indiv != 0
		r.Timeslot = uint8(slot)
		r.Priority = uint8(prio)
		r.StartedAt = time.Unix(0, startNs).UTC()
		if endNs.Valid {
			r.EndedAt = time.Unix(0, endNs.Int64).UTC()
		}
		if durMs.Valid {
			r.DurationMs = durMs.Int64
		}
		if reason.Valid {
			r.EndReason = reason.String
		}
		if alpha.Valid {
			r.TalkgroupAlpha = alpha.String
		}
		if srcAlpha.Valid {
			r.SourceAlpha = srcAlpha.String
		}
		// finitePtr: a database written before issue #1492 was fixed can
		// hold ±Inf in these columns. Such a cell reads as unmeasured.
		r.SignalDbFS = finitePtr(sig)
		r.EVMPct = finitePtr(evm)
		r.SNRDb = finitePtr(snr)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := d.attachTalkers(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// talkerQueryChunk bounds the call ids in one attachTalkers query, well
// under SQLite's bound-parameter limit.
const talkerQueryChunk = 500

// attachTalkers fills CallRow.Talkers from the per-file talkers in
// call_recordings (see CallRow.Talkers).
func (d *DB) attachTalkers(ctx context.Context, calls []CallRow) error {
	if len(calls) == 0 {
		return nil
	}
	heard := make(map[int64][]uint32)
	for lo := 0; lo < len(calls); lo += talkerQueryChunk {
		chunk := calls[lo:min(lo+talkerQueryChunk, len(calls))]
		args := make([]any, len(chunk))
		for i, c := range chunk {
			args[i] = c.ID
		}
		if err := d.collectTalkers(ctx, args, heard); err != nil {
			return err
		}
	}
	for i := range calls {
		t := heard[calls[i].ID]
		if len(t) == 0 {
			continue
		}
		if src := calls[i].SourceID; src != 0 && !slices.Contains(t, src) {
			t = append(t, src)
		}
		if len(t) > 1 {
			calls[i].Talkers = t
		}
	}
	return nil
}

// collectTalkers appends, per call id in ids, the distinct non-zero talkers
// of its recording files in over order.
func (d *DB) collectTalkers(ctx context.Context, ids []any, heard map[int64][]uint32) error {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT call_id, source_id FROM call_recordings
		  WHERE source_id != 0 AND call_id IN (?`+strings.Repeat(",?", len(ids)-1)+`)
		  ORDER BY call_id, seq, started_at, id`, ids...)
	if err != nil {
		return fmt.Errorf("storage: call talkers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, src int64
		if err := rows.Scan(&id, &src); err != nil {
			return err
		}
		if t := heard[id]; !slices.Contains(t, uint32(src)) {
			heard[id] = append(t, uint32(src))
		}
	}
	return rows.Err()
}

// RecordingPathByID returns the on-disk recording path for one call row, or
// "" when the call has no recording (or the id is unknown). The audio endpoint
// resolves a call id to a file this way so the filesystem path is never exposed
// to the client.
func (d *DB) RecordingPathByID(ctx context.Context, id int64) (string, error) {
	var p sql.NullString
	err := d.sql.QueryRowContext(ctx,
		`SELECT recording_path FROM call_log WHERE id = ?`, id).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("storage: recording path for call %d: %w", id, err)
	}
	if !p.Valid {
		return "", nil
	}
	return p.String, nil
}

// RecordingSegment is one recording file of a call, in playback order.
type RecordingSegment struct {
	// Seq is the 0-based segment index within the call.
	Seq int
	// Path is the on-disk recording (WAV/FLAC/MP3 — the container is sniffed
	// by whoever reads it, never assumed from the extension).
	Path string
	// StartedAt / EndedAt bound the audio in this file (EndedAt zero when the
	// recorder did not report one). The gap between one segment's end and the
	// next's start is the silence between overs the files do not contain.
	StartedAt time.Time
	EndedAt   time.Time
	// SourceID is the radio heard in THIS file, which is what makes a
	// multi-over call attributable: call_log.source_id holds only the last
	// talker of the whole call. 0 when the grant carried no source.
	SourceID uint32
}

// RecordingSegmentsByID returns every recording file attached to one call, in
// segment order — several for a call recorded in per-transmission grouping
// (one file per over), one for a single-file call. Rows written before the
// call_recordings table existed fall back to call_log.recording_path. nil when
// the call has no recording or the id is unknown.
func (d *DB) RecordingSegmentsByID(ctx context.Context, id int64) ([]RecordingSegment, error) {
	rows, err := d.sql.QueryContext(ctx,
		`SELECT seq, path, started_at, ended_at, source_id FROM call_recordings
		  WHERE call_id = ? ORDER BY seq, started_at, id`, id)
	if err != nil {
		return nil, fmt.Errorf("storage: recording segments for call %d: %w", id, err)
	}
	defer rows.Close()
	var out []RecordingSegment
	for rows.Next() {
		var seg RecordingSegment
		var startNs, src int64
		var endNs sql.NullInt64
		if err := rows.Scan(&seg.Seq, &seg.Path, &startNs, &endNs, &src); err != nil {
			return nil, err
		}
		seg.SourceID = uint32(src)
		seg.StartedAt = time.Unix(0, startNs).UTC()
		if endNs.Valid {
			seg.EndedAt = time.Unix(0, endNs.Int64).UTC()
		}
		out = append(out, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		return out, nil
	}
	// Pre-table rows: the single path on the call row.
	p, err := d.RecordingPathByID(ctx, id)
	if err != nil || p == "" {
		return nil, err
	}
	return []RecordingSegment{{Path: p}}, nil
}

// RIDSummary is one aggregated per-radio (source_id) row derived from the
// persisted call_log. It is the durable, all-time view of a radio the Radio IDs
// list falls back to when the in-memory affiliation tracker has swept the radio
// out of its 30-minute idle window (issue: RID list "reset after each CC lock").
type RIDSummary struct {
	SourceID uint32
	System   string // system of the most recent call
	Protocol string // protocol of the most recent call
	// LastTalkgroup is the group_id of the most recent GROUP call (individual=0)
	// this radio was heard on; 0 when the radio has only ever made individual /
	// unit-to-unit calls (whose group_id is a target radio, not a talkgroup).
	LastTalkgroup uint32
	CallCount     uint64
	FirstSeen     time.Time
	LastSeen      time.Time
	// SourceAlpha is the resolved alias from the most recent call, "" if none.
	SourceAlpha string
}

// RIDSummaryFilter narrows RIDSummaries.
type RIDSummaryFilter struct {
	System   string // "" = all systems
	SourceID uint32 // 0 = all radios (filters call_log.source_id)
	Limit    int    // <= 0 = all radios
}

// RIDSummaries aggregates the call_log by source_id (radio ID) into a durable
// per-radio view: total call count, first/last-seen, and the system, protocol,
// alias and last GROUP talkgroup of the most recent call. Rows with source_id 0
// (unknown source) are excluded. Ordered by most-recently-seen first.
//
// This is the persisted basis for the Radio IDs list, so an observed radio no
// longer collapses out of the list once the live affiliation tracker's 30-minute
// idle TTL sweeps it — the list reflects every radio seen over the daemon's
// lifetime and survives control-channel re-locks and restarts.
func (d *DB) RIDSummaries(ctx context.Context, f RIDSummaryFilter) ([]RIDSummary, error) {
	// agg supplies count/first/last per radio; the outer join pulls the most
	// recent call's system/protocol/alias by matching its started_at, and a
	// correlated subquery picks the last GROUP call's talkgroup (skipping
	// individual calls, whose group_id is a target radio rather than a TG). The
	// optional system / single-source filters appear once per block; args are
	// bound in the order the blocks appear in the statement text (correlated
	// subquery c2, then agg, then outer c).
	filt := func(col string) (string, []any) {
		frag := ""
		var a []any
		if f.System != "" {
			frag += " AND " + col + "system = ?"
			a = append(a, f.System)
		}
		if f.SourceID != 0 {
			frag += " AND " + col + "source_id = ?"
			a = append(a, f.SourceID)
		}
		return frag, a
	}
	c2Frag, c2Args := filt("c2.")
	aggFrag, aggArgs := filt("")
	outerFrag, outerArgs := filt("c.")
	q := `SELECT c.source_id, agg.cnt, agg.first_seen, agg.last_seen,
	             c.system, c.protocol, c.source_alpha,
	             (SELECT c2.group_id FROM call_log c2
	                WHERE c2.source_id = c.source_id AND c2.individual = 0` + c2Frag + `
	                ORDER BY c2.started_at DESC LIMIT 1) AS last_tg
	      FROM call_log c
	      JOIN (SELECT source_id, COUNT(*) AS cnt,
	                   MIN(started_at) AS first_seen, MAX(started_at) AS last_seen
	              FROM call_log
	              WHERE source_id != 0` + aggFrag + `
	              GROUP BY source_id) agg
	        ON agg.source_id = c.source_id AND agg.last_seen = c.started_at
	      WHERE c.source_id != 0` + outerFrag + `
	      GROUP BY c.source_id
	      ORDER BY agg.last_seen DESC`
	args := []any{}
	args = append(args, c2Args...)
	args = append(args, aggArgs...)
	args = append(args, outerArgs...)
	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", f.Limit)
	}

	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("storage: query rid summaries: %w", err)
	}
	defer rows.Close()
	var out []RIDSummary
	for rows.Next() {
		var s RIDSummary
		var firstNs, lastNs int64
		var srcAlpha sql.NullString
		var lastTG sql.NullInt64
		if err := rows.Scan(&s.SourceID, &s.CallCount, &firstNs, &lastNs,
			&s.System, &s.Protocol, &srcAlpha, &lastTG); err != nil {
			return nil, err
		}
		s.FirstSeen = time.Unix(0, firstNs).UTC()
		s.LastSeen = time.Unix(0, lastNs).UTC()
		if srcAlpha.Valid {
			s.SourceAlpha = srcAlpha.String
		}
		if lastTG.Valid {
			s.LastTalkgroup = uint32(lastTG.Int64)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// SetTranscript stores the speech-to-text of one recording file on its call
// row — matched through call_recordings (every segment) or the legacy
// recording_path — appending when the call already has text from an
// earlier segment. A path that belongs to no persisted call is not an error.
func (d *DB) SetTranscript(ctx context.Context, recordingPath, text string) error {
	text = strings.TrimSpace(text)
	if recordingPath == "" || text == "" {
		return nil
	}
	const q = `
UPDATE call_log
   SET transcript = CASE WHEN transcript IS NULL OR transcript = '' THEN ? ELSE transcript || ' ' || ? END
 WHERE id IN (SELECT call_id FROM call_recordings WHERE path = ?)
    OR recording_path = ?`
	_, err := d.sql.ExecContext(ctx, q, text, text, recordingPath, recordingPath)
	if err != nil {
		return fmt.Errorf("storage: set transcript: %w", err)
	}
	return nil
}

// FinalizedRecording is one row of the finalized-recording feed: a recording
// file attached to its call once the recorder finished it.
type FinalizedRecording struct {
	ID        int64 // call_recordings.id: assigned at attach time, the feed's cursor
	CallID    int64
	Seq       int
	Path      string
	StartedAt time.Time
	EndedAt   time.Time
	// IQLostChunks is how many IQ chunks the call's stream lost; > 0 means
	// the file is partial (its audio has gaps), issue #1288.
	IQLostChunks uint64
	// SourceID is the radio heard in this file — see RecordingSegment.
	SourceID uint32
}

// RecordingFeed returns up to limit finalized recordings with an id above
// afterID, oldest first (issue #1288 §10). A recording row is written only
// when the recorder announces the finished file (CallComplete), and its id
// is assigned then, so the ids follow completion order: a consumer that
// keeps the last id it processed and asks for the ones after it sees every
// recording exactly once, including a long call's that finished after
// shorter calls which started later. (A call_log id would not do: it is
// assigned at call START.) Re-reading from an older id replays the same rows
// with the same ids, so a consumer can dedupe on them.
func (d *DB) RecordingFeed(ctx context.Context, afterID int64, limit int) ([]FinalizedRecording, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := d.sql.QueryContext(ctx,
		`SELECT id, call_id, seq, path, started_at, ended_at, iq_lost_chunks, source_id FROM call_recordings
		  WHERE id > ? ORDER BY id LIMIT ?`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("storage: recording feed: %w", err)
	}
	defer rows.Close()
	var out []FinalizedRecording
	for rows.Next() {
		var r FinalizedRecording
		var startNs, lost, src int64
		var endNs sql.NullInt64
		if err := rows.Scan(&r.ID, &r.CallID, &r.Seq, &r.Path, &startNs, &endNs, &lost, &src); err != nil {
			return nil, err
		}
		r.SourceID = uint32(src)
		r.StartedAt = time.Unix(0, startNs).UTC()
		if endNs.Valid {
			r.EndedAt = time.Unix(0, endNs.Int64).UTC()
		}
		if lost > 0 {
			r.IQLostChunks = uint64(lost)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordingPathByRecordingID returns the file of one finalized recording
// (a RecordingFeed id), or "" when the id is unknown.
func (d *DB) RecordingPathByRecordingID(ctx context.Context, id int64) (string, error) {
	var p string
	err := d.sql.QueryRowContext(ctx, `SELECT path FROM call_recordings WHERE id = ?`, id).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

// finiteNull turns an optional measured value into its bind: NULL when the
// call carried no measurement or the value is NaN or ±Inf, the value otherwise.
func finiteNull(p *float64) sql.NullFloat64 {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *p, Valid: true}
}

// finitePtr is the read side of finiteNull: nil for a NULL cell and for one
// that holds NaN or ±Inf, a pointer to the value otherwise.
func finitePtr(n sql.NullFloat64) *float64 {
	if !n.Valid || math.IsNaN(n.Float64) || math.IsInf(n.Float64, 0) {
		return nil
	}
	v := n.Float64
	return &v
}
