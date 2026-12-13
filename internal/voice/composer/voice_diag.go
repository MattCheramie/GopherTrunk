package composer

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Per-call voice diagnostics (issue #1438, log.voice_diagnostics).
//
// "The grant timed out with no audio" has several causes that look the same in
// the ordinary log: no IQ reached the chain, IQ arrived too weak, the voice was
// on the other timeslot, the bursts were there but failed sync / FEC / CRC, or
// the grant itself named the wrong channel. The chains' end-of-call lines (the
// P25 Phase 2 census and its siblings) say what the decoder saw; nothing said
// what the tap handed it. With voice diagnostics on, every voice call ends with
// one record that holds all four halves side by side:
//
//   - grant:   what the control channel asked for (frequency, timeslot, NAC, …)
//   - tap:     what the IQ source delivered to the chain (chunks, samples,
//     level, dropped chunks, the DDC geometry when the source is a tap)
//   - sdr:     the physical SDR the IQ came from, its configured ppm, and
//     how far off frequency the chain's receiver found the carrier
//   - decode:  the chain's own end-of-call counters, under the same names its
//     log line uses
//   - outcome: why and when the call ended, and when voice was first and
//     last decoded
//
// The record is logged as one line at call end and kept in memory for the
// last voiceDiagKeep calls (GET /api/v1/diag/voice). Off, it costs a nil check
// per IQ chunk and nothing else: no record is built and no line is logged.

// voiceDiagKeep is how many records the composer keeps for the API.
const voiceDiagKeep = 256

// Values for VoiceDiagOutcome.EndedBy.
const (
	// The voice chain ended the call: no voice for voice_hangtime_ms after
	// voice had been decoded.
	voiceDiagEndedByHangtime = "voice_hangtime"
	// The voice chain ended the call: no voice decoded within the no-voice
	// startup window (2 × voice_hangtime_ms).
	voiceDiagEndedByNoVoice = "no_voice_window"
	// The voice chain ended the call: another talkgroup's voice took the
	// channel.
	voiceDiagEndedByForeignTG = "foreign_talkgroup"
	// Something other than the voice chain ended the call: a channel release
	// from the control channel, the engine's watchdog, preemption, an
	// operator, or shutdown. Outcome.Reason says which.
	voiceDiagEndedByEngine = "engine"
)

// VoiceDiagRecord is one voice call's diagnostic record.
type VoiceDiagRecord struct {
	// CallID is the voice pool's per-process call identifier.
	CallID    uint64    `json:"call_id"`
	System    string    `json:"system"`
	Protocol  string    `json:"protocol"`
	Talkgroup uint32    `json:"tg"`
	SourceID  uint32    `json:"src,omitempty"`
	Serial    string    `json:"serial"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`

	Grant   VoiceDiagGrant   `json:"grant"`
	Tap     VoiceDiagTap     `json:"tap"`
	SDR     VoiceDiagSDR     `json:"sdr"`
	Decode  map[string]any   `json:"decode"`
	Outcome VoiceDiagOutcome `json:"outcome"`

	// decodeAttrs keeps the chain's counters in the order its log line
	// prints them, for the record's own log line.
	decodeAttrs []any
}

// VoiceDiagGrant is what the control channel asked the voice path to follow.
type VoiceDiagGrant struct {
	FrequencyHz uint32 `json:"freq_hz"`
	// ChannelID / ChannelNum are the raw identifiers the frequency was
	// resolved from (P25 band-plan id and channel number, DMR LCN), so a
	// wrong frequency can be traced to the parse.
	ChannelID  uint8  `json:"channel_id"`
	ChannelNum uint16 `json:"channel_num"`
	// Timeslot is the grant's 1-based TDMA timeslot; 0 when the protocol has
	// none or the grant did not name one.
	Timeslot     uint8  `json:"timeslot"`
	NAC          uint16 `json:"nac,omitempty"`
	Encrypted    bool   `json:"encrypted"`
	DataCall     bool   `json:"data_call"`
	Individual   bool   `json:"individual,omitempty"`
	Conventional bool   `json:"conventional,omitempty"`
	// P25DemodMode is the P25 Phase 1 voice demodulator (c4fm / cqpsk / …).
	P25DemodMode string `json:"p25_demod_mode,omitempty"`
	// P25Phase2Seed is the descramble seed the grant carried; 0 means the
	// chain had to wait for the site's identity.
	P25Phase2Seed uint64 `json:"p25p2_seed,omitempty"`
	// DMRInterleavedVoice says the chain decoded both DMR timeslots.
	DMRInterleavedVoice bool `json:"dmr_interleaved_voice,omitempty"`
	// TETRAUsageMarker is the AACH usage marker that names a TETRA call's
	// slot.
	TETRAUsageMarker uint8 `json:"tetra_usage_marker,omitempty"`
}

// VoiceDiagTap is what the call's IQ source delivered to the voice chain.
type VoiceDiagTap struct {
	// Serial is the voice source the call was bound to.
	Serial string `json:"serial"`
	// Shared is set for a same-carrier TETRA call: its IQ is the control
	// carrier's stream, shared with the other calls on it, and the counts
	// below are that stream's during this call.
	Shared bool `json:"shared,omitempty"`
	// RateHz is the sample rate the chain was built for.
	RateHz float64 `json:"rate_hz"`
	// DDC is set when the source is a down-converter tap on a wider stream
	// (a wideband voice tap).
	DDC *sdr.TapGeometry `json:"ddc,omitempty"`
	// Chunks and Samples count the IQ that reached the chain; Seconds is
	// Samples at RateHz.
	Chunks  uint64  `json:"chunks"`
	Samples uint64  `json:"samples"`
	Seconds float64 `json:"seconds"`
	// DroppedChunks is the IQ the stream lost on the way (a lagging
	// subscriber, or the SDR driver); nil when the source cannot say.
	DroppedChunks *uint64 `json:"dropped_chunks"`
	// RMSDbFS and PeakDbFS are the mean power and the strongest sample over
	// the whole call, in dBFS (0 = full scale). Nil when no IQ arrived.
	RMSDbFS  *float64 `json:"rms_dbfs"`
	PeakDbFS *float64 `json:"peak_dbfs"`
	// FirstChunkMs / LastChunkMs time the first and last chunk from the
	// call's start; nil when none arrived. MaxGapMs is the longest wait
	// between two chunks: a stalled stream shows here even when the totals
	// look plausible.
	FirstChunkMs *int64 `json:"first_chunk_ms"`
	LastChunkMs  *int64 `json:"last_chunk_ms"`
	MaxGapMs     int64  `json:"max_gap_ms"`
}

// VoiceDiagSDR is the physical SDR a call's IQ came from and how far off
// frequency the voice chain found the carrier (issue #1438). An SDR whose clock
// is a few ppm off moves every channel it receives by the same ppm, and a
// carrier loop removes it before anything is logged, so this is the one place
// it shows.
type VoiceDiagSDR struct {
	// Serial is the physical SDR: the parent of a wideband voice tap, else
	// the voice source itself.
	Serial string `json:"serial"`
	// PPMConfigured is the sdr.ppm configured for it; nil when unknown.
	PPMConfigured *int `json:"ppm_configured"`
	// CarrierOffsetHz is the received carrier's offset from the grant
	// frequency as the chain's receiver measured it, positive above; nil
	// when the chain measured none (it never found a carrier, or its
	// receiver does not report one). CarrierOffsetPPM is the same in ppm
	// of the grant frequency.
	CarrierOffsetHz  *float64 `json:"carrier_offset_hz"`
	CarrierOffsetPPM *float64 `json:"carrier_offset_ppm"`
	// CarrierTapHz is what the call's tap took out for the SDR's measured
	// clock error before the chain's receiver saw the stream (issue #1438):
	// a wideband voice tap is moved by the error the SDR's control channel
	// established, so the receiver is handed a centred carrier.
	// CarrierOffsetHz includes it: it stays the offset from the grant
	// frequency as the SDR receives the carrier. Nil when the tap was not
	// moved.
	CarrierTapHz *float64 `json:"carrier_tap_hz,omitempty"`
	// CarrierCoarseHz and CarrierAFCHz split the offset for a receiver that
	// removes it in two stages: what its one-shot coarse acquisition (or the
	// chain's autotune) took out, and where its tracking loop sits on top
	// of that. Their sum, with CarrierTapHz where there is one, is
	// CarrierOffsetHz. Nil for a receiver with one tracker, and for a chain
	// that measured no carrier.
	CarrierCoarseHz *float64 `json:"carrier_coarse_hz"`
	CarrierAFCHz    *float64 `json:"carrier_afc_hz"`
	// SymbolTimingPPM is the received symbol rate against the nominal one
	// (positive: symbols arrive faster than this SDR's sample clock says
	// they should), fitted over SymbolTimingSpanS seconds of locked signal.
	// An SDR whose reference is off shows the same ppm here as in
	// CarrierOffsetPPM; a wrong frequency shows it in the carrier only.
	// Nil when the call held no locked stretch long enough to measure
	// (about five seconds), or the chain's receiver does not report it.
	// SymbolTimingErrPPM is the reading's own error estimate: the number
	// is not known better than that, however long the stretch. It is
	// large on a weak signal, and when samples were lost inside the
	// stretch without anything counting them.
	SymbolTimingPPM    *float64 `json:"symbol_timing_ppm"`
	SymbolTimingSpanS  *float64 `json:"symbol_timing_span_s"`
	SymbolTimingErrPPM *float64 `json:"symbol_timing_err_ppm"`
}

// VoiceDiagOutcome is how the call ended.
type VoiceDiagOutcome struct {
	// Reason is the engine's end reason (normal, timeout, preempted, …).
	Reason string `json:"reason"`
	// EndedBy says which part of the daemon ended the call: voice_hangtime,
	// no_voice_window or foreign_talkgroup (the voice chain), or engine
	// (anything else; Reason says what).
	EndedBy    string `json:"ended_by"`
	DurationMs int64  `json:"duration_ms"`
	// VoiceSeen is whether the chain decoded any voice for this call;
	// FirstVoiceMs / LastVoiceMs time the first and last of it from the
	// call's start.
	VoiceSeen    bool   `json:"voice_seen"`
	FirstVoiceMs *int64 `json:"first_voice_ms"`
	LastVoiceMs  *int64 `json:"last_voice_ms"`
	// VoiceFrames counts the voice frames the chain accepted for this call
	// (on analog FM, the audio blocks written while the channel carried
	// voice).
	VoiceFrames uint64 `json:"voice_frames"`
	// NoVoiceWindowMs is the no-voice startup window the call ran under:
	// a call that decodes no voice in it is ended (2 × voice_hangtime_ms).
	NoVoiceWindowMs int64 `json:"no_voice_window_ms"`
}

// callDiag accumulates one call's record while it runs. The IQ meter is fed
// from the goroutine that hands the chain its IQ, the decode counters and
// voice times from the chain, and the record is finished by handleEnd once
// the chain has drained; mu orders all of them.
type callDiag struct {
	mu      sync.Mutex
	started time.Time
	rec     VoiceDiagRecord

	// IQ meter.
	chunks, samples  uint64
	sumSq, peakSq    float64
	firstChunk, last time.Time
	maxGap           time.Duration

	// Voice times and who ended the call.
	firstVoice, lastVoice time.Time
	voiceFrames           uint64
	endedBy               string
}

// newCallDiag starts the record for a call bound at start.
func newCallDiag(cs trunking.CallStart, rateHz float64, noVoiceWindow time.Duration, start time.Time, carrier callCarrier) *callDiag {
	g := cs.Grant
	var ppm *int
	if carrier.havePPM {
		v := carrier.ppm
		ppm = &v
	}
	return &callDiag{
		started: start,
		rec: VoiceDiagRecord{
			CallID:    g.CallID,
			System:    g.System,
			Protocol:  g.Protocol,
			Talkgroup: g.GroupID,
			SourceID:  g.SourceID,
			Serial:    cs.DeviceSerial,
			StartedAt: start,
			Grant: VoiceDiagGrant{
				FrequencyHz:         g.FrequencyHz,
				ChannelID:           g.ChannelID,
				ChannelNum:          g.ChannelNum,
				Timeslot:            g.Timeslot,
				NAC:                 g.NAC,
				Encrypted:           g.Encrypted,
				DataCall:            g.DataCall,
				Individual:          g.Individual,
				Conventional:        g.Conventional,
				P25DemodMode:        g.P25Phase1DemodMode,
				P25Phase2Seed:       g.P25Phase2Decode.Seed,
				DMRInterleavedVoice: g.DMRInterleavedVoice,
				TETRAUsageMarker:    g.TETRAUsageMarker,
			},
			Tap: VoiceDiagTap{
				Serial: cs.DeviceSerial,
				RateHz: rateHz,
			},
			SDR: VoiceDiagSDR{
				Serial:        carrier.sdrSerial,
				PPMConfigured: ppm,
			},
			Outcome: VoiceDiagOutcome{
				NoVoiceWindowMs: noVoiceWindow.Milliseconds(),
			},
		},
	}
}

// setTap records the source's DDC geometry, or marks the tap as a shared
// carrier stream.
func (d *callDiag) setTap(geom *sdr.TapGeometry, shared bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.rec.Tap.DDC = geom
	d.rec.Tap.Shared = shared
	d.mu.Unlock()
}

// observeIQ meters one chunk of the IQ the chain was handed.
func (d *callDiag) observeIQ(iq []complex64, now time.Time) {
	if d == nil {
		return
	}
	var sum, peak float64
	for _, s := range iq {
		re, im := float64(real(s)), float64(imag(s))
		p := re*re + im*im
		sum += p
		if p > peak {
			peak = p
		}
	}
	d.mu.Lock()
	if d.chunks == 0 {
		d.firstChunk = now
	} else if gap := now.Sub(d.last); gap > d.maxGap {
		d.maxGap = gap
	}
	d.last = now
	d.chunks++
	d.samples += uint64(len(iq))
	d.sumSq += sum
	if peak > d.peakSq {
		d.peakSq = peak
	}
	d.mu.Unlock()
}

// noteVoice records a decoded voice frame of this call.
func (d *callDiag) noteVoice(now time.Time) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.firstVoice.IsZero() {
		d.firstVoice = now
	}
	d.lastVoice = now
	d.voiceFrames++
	d.mu.Unlock()
}

// noteEndedBy records that the voice chain is ending the call, and why. The
// first cause wins.
func (d *callDiag) noteEndedBy(cause string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.endedBy == "" {
		d.endedBy = cause
	}
	d.mu.Unlock()
}

// withdrawEndedBy undoes noteEndedBy(cause) when the engine turned the end
// down (the call had already ended another way).
func (d *callDiag) withdrawEndedBy(cause string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.endedBy == cause {
		d.endedBy = ""
	}
	d.mu.Unlock()
}

// setDecode stores the chain's end-of-call counters: the key/value pairs of
// its own summary line, so the record and the line use the same names.
// serial, device and system are dropped (the record has them already).
func (d *callDiag) setDecode(attrs []any) {
	if d == nil {
		return
	}
	m := make(map[string]any, len(attrs)/2)
	ordered := make([]any, 0, len(attrs))
	for i := 0; i+1 < len(attrs); i += 2 {
		k, ok := attrs[i].(string)
		if !ok || k == "serial" || k == "device" || k == "system" {
			continue
		}
		v := voiceDiagValue(attrs[i+1])
		m[k] = v
		ordered = append(ordered, k, v)
	}
	d.mu.Lock()
	d.rec.Decode = m
	d.rec.decodeAttrs = ordered
	d.mu.Unlock()
}

// voiceDiagValue keeps a counter as a JSON-friendly value: numbers, bools and
// strings as they are, anything else as its printed form.
func voiceDiagValue(v any) any {
	switch x := v.(type) {
	case nil, bool, string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return x
	case float32:
		return finiteOrNil(float64(x))
	case float64:
		return finiteOrNil(x)
	case error:
		return x.Error()
	case fmt.Stringer:
		return x.String()
	}
	if _, err := json.Marshal(v); err == nil {
		return v
	}
	return fmt.Sprint(v)
}

func finiteOrNil(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

// finish completes the record from the call's end and the IQ it lost.
func (d *callDiag) finish(ce trunking.CallEnd, lost func() uint64, carrier carrierValues, now time.Time) VoiceDiagRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.rec
	ended := ce.EndedAt
	if ended.IsZero() {
		ended = now
	}
	r.EndedAt = ended
	ms := func(t time.Time) *int64 {
		if t.IsZero() {
			return nil
		}
		v := t.Sub(d.started).Milliseconds()
		return &v
	}

	t := &r.Tap
	t.Chunks, t.Samples = d.chunks, d.samples
	if t.RateHz > 0 {
		t.Seconds = math.Round(float64(d.samples)/t.RateHz*1000) / 1000
	}
	if d.samples > 0 {
		rms := roundDB(10 * math.Log10(d.sumSq/float64(d.samples)+1e-12))
		peak := roundDB(10 * math.Log10(d.peakSq+1e-12))
		t.RMSDbFS, t.PeakDbFS = &rms, &peak
	}
	t.FirstChunkMs, t.LastChunkMs = ms(d.firstChunk), ms(d.last)
	t.MaxGapMs = d.maxGap.Milliseconds()
	if lost != nil {
		n := lost()
		t.DroppedChunks = &n
	}

	if t.DDC != nil && t.DDC.ClockCorrectionHz != 0 {
		tap := t.DDC.ClockCorrectionHz
		r.SDR.CarrierTapHz = &tap
	}
	if carrier.have {
		hz := math.Round(carrier.hz)
		r.SDR.CarrierOffsetHz = &hz
		if ppm, ok := carrierPPM(hz, r.Grant.FrequencyHz); ok {
			r.SDR.CarrierOffsetPPM = &ppm
		}
		if carrier.haveParts {
			coarse, afc := math.Round(carrier.coarseHz), math.Round(carrier.trackHz)
			r.SDR.CarrierCoarseHz, r.SDR.CarrierAFCHz = &coarse, &afc
		}
	}
	if carrier.haveSym {
		ppm, span := math.Round(carrier.symPPM*10)/10, math.Round(carrier.symSpanS*10)/10
		errPPM := math.Round(carrier.symErrPPM*10) / 10
		r.SDR.SymbolTimingPPM, r.SDR.SymbolTimingSpanS, r.SDR.SymbolTimingErrPPM = &ppm, &span, &errPPM
	}

	o := &r.Outcome
	o.Reason = ce.Reason.String()
	o.EndedBy = d.endedBy
	if o.EndedBy == "" {
		o.EndedBy = voiceDiagEndedByEngine
	}
	o.DurationMs = ended.Sub(d.started).Milliseconds()
	o.VoiceSeen = !d.firstVoice.IsZero()
	o.FirstVoiceMs, o.LastVoiceMs = ms(d.firstVoice), ms(d.lastVoice)
	o.VoiceFrames = d.voiceFrames
	if r.Decode == nil {
		r.Decode = map[string]any{}
	}
	return r
}

func roundDB(v float64) float64 { return math.Round(v*10) / 10 }

// logAttrs renders the record as one log line's attributes: the identity at
// the top level and each half as a group (grant.freq_hz=…, tap.chunks=…,
// decode.air_bursts=…, outcome.reason=… in text; nested objects in JSON).
func (r VoiceDiagRecord) logAttrs() []any {
	opt := func(p *int64) any {
		if p == nil {
			return "none"
		}
		return *p
	}
	optF := func(p *float64) any {
		if p == nil {
			return "none"
		}
		return *p
	}
	optU := func(p *uint64) any {
		if p == nil {
			return "unknown"
		}
		return *p
	}
	grant := []any{
		"freq_hz", r.Grant.FrequencyHz,
		"channel_id", r.Grant.ChannelID,
		"channel_num", r.Grant.ChannelNum,
		"timeslot", r.Grant.Timeslot,
		"nac", r.Grant.NAC,
		"encrypted", r.Grant.Encrypted,
		"data_call", r.Grant.DataCall,
	}
	if r.Grant.P25DemodMode != "" {
		grant = append(grant, "p25_demod_mode", r.Grant.P25DemodMode)
	}
	if r.Grant.P25Phase2Seed != 0 {
		grant = append(grant, "p25p2_seed", r.Grant.P25Phase2Seed)
	}
	tap := []any{"serial", r.Tap.Serial}
	if r.Tap.Shared {
		tap = append(tap, "shared", true)
	}
	tap = append(tap, "rate_hz", r.Tap.RateHz)
	if g := r.Tap.DDC; g != nil {
		tap = append(tap,
			"physical_serial", g.PhysicalSerial,
			"physical_center_hz", g.PhysicalCenterHz,
			"target_hz", g.TargetHz,
			"offset_hz", g.OffsetHz,
			"in_rate_hz", g.InRateHz,
			"out_rate_hz", g.OutRateHz)
		if g.Converter != "" {
			tap = append(tap, "converter", g.Converter)
		}
	}
	tap = append(tap,
		"chunks", r.Tap.Chunks,
		"samples", r.Tap.Samples,
		"seconds", r.Tap.Seconds,
		"dropped_chunks", optU(r.Tap.DroppedChunks),
		"rms_dbfs", optF(r.Tap.RMSDbFS),
		"peak_dbfs", optF(r.Tap.PeakDbFS),
		"first_chunk_ms", opt(r.Tap.FirstChunkMs),
		"last_chunk_ms", opt(r.Tap.LastChunkMs),
		"max_gap_ms", r.Tap.MaxGapMs)
	optI := func(p *int) any {
		if p == nil {
			return "unknown"
		}
		return *p
	}
	sdrAttrs := []any{
		"serial", r.SDR.Serial,
		"ppm_configured", optI(r.SDR.PPMConfigured),
		"carrier_offset_hz", optF(r.SDR.CarrierOffsetHz),
		"carrier_offset_ppm", optF(r.SDR.CarrierOffsetPPM),
	}
	// The split and the symbol timing only where the chain measured them:
	// most receivers have one carrier tracker, and most calls are too
	// short for a symbol-rate reading.
	if r.SDR.CarrierTapHz != nil {
		sdrAttrs = append(sdrAttrs, "carrier_tap_hz", *r.SDR.CarrierTapHz)
	}
	if r.SDR.CarrierCoarseHz != nil && r.SDR.CarrierAFCHz != nil {
		sdrAttrs = append(sdrAttrs, "carrier_coarse_hz", *r.SDR.CarrierCoarseHz, "carrier_afc_hz", *r.SDR.CarrierAFCHz)
	}
	if r.SDR.SymbolTimingPPM != nil && r.SDR.SymbolTimingSpanS != nil && r.SDR.SymbolTimingErrPPM != nil {
		sdrAttrs = append(sdrAttrs, "symbol_timing_ppm", *r.SDR.SymbolTimingPPM,
			"symbol_timing_err_ppm", *r.SDR.SymbolTimingErrPPM, "symbol_timing_span_s", *r.SDR.SymbolTimingSpanS)
	}
	outcome := []any{
		"reason", r.Outcome.Reason,
		"ended_by", r.Outcome.EndedBy,
		"duration_ms", r.Outcome.DurationMs,
		"voice_seen", r.Outcome.VoiceSeen,
		"first_voice_ms", opt(r.Outcome.FirstVoiceMs),
		"last_voice_ms", opt(r.Outcome.LastVoiceMs),
		"voice_frames", r.Outcome.VoiceFrames,
		"no_voice_window_ms", r.Outcome.NoVoiceWindowMs,
	}
	return []any{
		"call_id", r.CallID,
		"system", r.System,
		"protocol", r.Protocol,
		"tg", r.Talkgroup,
		"serial", r.Serial,
		slog.Group("grant", grant...),
		slog.Group("tap", tap...),
		slog.Group("sdr", sdrAttrs...),
		slog.Group("decode", r.decodeAttrs...),
		slog.Group("outcome", outcome...),
	}
}

// voiceDiagStore keeps the last voiceDiagKeep records, oldest overwritten.
type voiceDiagStore struct {
	mu   sync.Mutex
	recs []VoiceDiagRecord
	next int
}

func (s *voiceDiagStore) add(r VoiceDiagRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recs) < voiceDiagKeep {
		s.recs = append(s.recs, r)
		return
	}
	s.recs[s.next] = r
	s.next = (s.next + 1) % voiceDiagKeep
}

// recent returns the records newest first.
func (s *voiceDiagStore) recent() []VoiceDiagRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.recs)
	out := make([]VoiceDiagRecord, 0, n)
	// Until the ring first wraps the newest record is the last one; after,
	// it is the one just before next.
	newest := n - 1
	if n == voiceDiagKeep {
		newest = (s.next - 1 + n) % n
	}
	for i := 0; i < n; i++ {
		out = append(out, s.recs[(newest-i+n)%n])
	}
	return out
}

// SetVoiceDiagnostics switches the per-call voice diagnostic record on or off
// (log.voice_diagnostics, issue #1438). It takes effect from the next call;
// a call already running keeps the setting it started with. Records already
// kept stay readable after it is switched off.
func (c *Composer) SetVoiceDiagnostics(on bool) {
	c.voiceDiagOn.Store(on)
}

// VoiceDiagnosticsEnabled reports whether new calls get a diagnostic record.
func (c *Composer) VoiceDiagnosticsEnabled() bool {
	return c.voiceDiagOn.Load()
}

// RecentVoiceDiagnostics returns up to limit of the kept records, newest
// first (limit <= 0: all of them).
func (c *Composer) RecentVoiceDiagnostics(limit int) []VoiceDiagRecord {
	out := c.voiceDiags.recent()
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// VoiceDiagnostic returns the kept record of one call.
func (c *Composer) VoiceDiagnostic(callID uint64) (VoiceDiagRecord, bool) {
	if callID == 0 {
		// A call the engine started without the voice pool (a scan-list
		// call) has call_id 0, so 0 names no single call.
		return VoiceDiagRecord{}, false
	}
	for _, r := range c.voiceDiags.recent() {
		if r.CallID == callID {
			return r, true
		}
	}
	return VoiceDiagRecord{}, false
}

// startCallDiag opens the record for a call, when diagnostics are on, and
// registers it for the call's boundary tracker to find.
func (c *Composer) startCallDiag(cs trunking.CallStart, src IQSource, rateHz float64, shared bool, carrier callCarrier) *callDiag {
	if !c.voiceDiagOn.Load() {
		return nil
	}
	d := newCallDiag(cs, rateHz, c.hangtime*noVoiceStartupFactor, time.Now(), carrier)
	var geom *sdr.TapGeometry
	if ts, ok := src.(tapGeometrySource); ok {
		g := ts.TapGeometry()
		geom = &g
	}
	d.setTap(geom, shared)
	c.mu.Lock()
	c.diags[cs.DeviceSerial] = d
	c.mu.Unlock()
	return d
}

// callDiagFor returns the running record of the call on serial, nil when
// diagnostics were off at its start.
func (c *Composer) callDiagFor(serial string) *callDiag {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.diags[serial]
}

// dropCallDiag forgets a call's record without finishing it (a chain replaced
// or cancelled without a CallEnd).
func (c *Composer) dropCallDiag(serial string) {
	c.mu.Lock()
	delete(c.diags, serial)
	c.mu.Unlock()
}

// finishCallDiag completes a call's record once its chain has drained, logs
// it as one line and keeps it for the API.
func (c *Composer) finishCallDiag(d *callDiag, ce trunking.CallEnd, lost func() uint64, carrier carrierValues) {
	if d == nil {
		return
	}
	c.mu.Lock()
	if c.diags[ce.DeviceSerial] == d {
		delete(c.diags, ce.DeviceSerial)
	}
	c.mu.Unlock()
	rec := d.finish(ce, lost, carrier, time.Now())
	// The line first, then the record: whoever sees the record through the
	// API (or a test waiting on it) can rely on the line being written.
	c.log.Info("composer: voice call diagnostics", rec.logAttrs()...)
	c.voiceDiags.add(rec)
}

// tapGeometrySource is the optional capability of a voice IQ source that is a
// down-converter tap on a wider stream (wbvoice.VirtualTuner): it reports where
// the tap sits, for the call's diagnostic record.
type tapGeometrySource interface {
	TapGeometry() sdr.TapGeometry
}
