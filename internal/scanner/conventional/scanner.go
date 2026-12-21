package conventional

import (
	"context"
	"errors"
	"fmt"
	nxdnrx "github.com/MattCheramie/GopherTrunk/internal/radio/nxdn/receiver"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	p25p1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

const (
	// defaultActivityDebounce is the sustained-activity window applied
	// when a channel leaves ActivityDebounce unset. 50 ms is ~30 chunks
	// at the default DwellChunkLen / 2.4 MS/s — comfortably above a
	// single-chunk blip and below the shortest real syllable.
	defaultActivityDebounce = 50 * time.Millisecond
	// defaultSquelchHysteresisDb is the close-side level margin applied
	// when a channel leaves SquelchHysteresisDb unset.
	defaultSquelchHysteresisDb = 3.0
	// dmrBurstBridge is how long a DMR channel's dwell keeps counting as
	// active after its last above-threshold chunk (issue #1261). A
	// direct-mode / simplex DMR radio transmits one 27.5 ms burst per
	// 60 ms TDMA frame and is OFF for the other 32.5 ms, so the in-channel
	// power drops below squelch ~16 times a second during a single over.
	// Judged chunk by chunk, every gap started the hangtime countdown and
	// no burst (27.5 ms) could outlast the 50 ms activity debounce to stop
	// it, so each over was cut into hangtime-sized calls — one WAV each.
	// 100 ms covers the 32.5 ms gap with room for chunk granularity and a
	// lost burst, and adds at most that much to the real release.
	dmrBurstBridge = 100 * time.Millisecond
)

// Channel is one entry in the conventional scan list.
type Channel struct {
	Label       string
	FrequencyHz uint32
	// Mode is "fm" or "nfm" — the latter narrows the post-demod
	// audio LPF; both share the IQ-power squelch — or "am" (issue
	// #1219): envelope-detected audio (protocol "am-conv") and a
	// carrier-to-noise squelch (SquelchCNDb) instead of SquelchDbFS —
	// or "p25" (issue #1239): P25 Phase 1 conventional, the FM
	// channel's in-channel power squelch with the call decoded by the
	// composer's P25 Phase 1 voice chain (protocol "p25") — or "dmr",
	// "nxdn", "dstar", "ysf" (issue #1261) or "dpmr" (issue #1374), likewise
	// decoded by that protocol's voice chain.
	Mode string
	// SquelchDbFS is the threshold above which the scanner declares
	// "carrier present", compared against the CHANNEL's power
	// (channel_power.go, issue #1239), not the whole SDR span. A
	// typical value for an RTL-SDR-class receiver is around -50 dBFS;
	// tune per channel as needed. Ignored on an AM channel. An fm / nfm
	// channel must clear its noise squelch as well (NoiseSquelchOff).
	SquelchDbFS float64
	// SquelchCNDb is an AM channel's open threshold: the carrier's C/N
	// in one ~188 Hz bin, measured from the channel's own spectrum
	// (am_squelch.go), so it does not depend on gain or absolute level.
	// Default DefaultAMSquelchCNDb. Ignored on FM channels.
	SquelchCNDb float64
	// Hangtime is how long below threshold must elapse before the
	// scanner declares the call over and resumes hopping. Default
	// 1500 ms keeps the scanner from clipping the tail of normal
	// FM transmissions.
	Hangtime time.Duration
	// ActivityDebounce is the minimum time carrier (and tone, when
	// gated) must be continuously present before it counts as renewed
	// activity that resets the hangtime countdown. It de-bounces the
	// trailing edge: a single momentary above-threshold IQ chunk
	// (carrier tail, impulse noise, intermod, a brief tone dropout's
	// recovery) no longer zeroes the countdown, so a channel peppered
	// with brief blips still releases on time instead of hanging open
	// indefinitely (issue #1090). Default 50 ms — well above a single
	// chunk, well below the shortest real syllable. Set below one
	// chunk's duration to effectively disable.
	ActivityDebounce time.Duration
	// SquelchHysteresisDb is the level margin below SquelchDbFS that
	// power must drop to before a chunk counts as "inactive" while
	// dwelling. The squelch OPENS at SquelchDbFS (unchanged) but only
	// starts/continues the hangtime countdown once power falls to
	// SquelchDbFS - SquelchHysteresisDb, so a signal sitting right at
	// the threshold and flickering across it doesn't chatter the
	// countdown. Default 3 dB. Zero uses the default; a tiny value
	// disables the margin.
	SquelchHysteresisDb float64
	// SquelchOpenDelay is how long the channel must stay above its open
	// threshold (SquelchDbFS, or SquelchCNDb on AM) before the squelch
	// opens: ActivityDebounce for the LEADING edge. A short click above the
	// threshold then no longer opens a hangtime-length call, so a channel
	// with impulsive noise can run a lower squelch (issue #1321 follow-up).
	// Measured in stream time (samples), so chunk size does not change it;
	// the scan window is extended while a run is in progress. On an
	// OnsetIQSource (a wideband conventional tap) the call's audio still
	// starts where the run began; on the scan-list scanner the delay is
	// not recorded, so keep it short. 0
	// (default) opens on the first chunk, as before; at most
	// MaxSquelchOpenDelay.
	SquelchOpenDelay time.Duration
	// Priority is forwarded to the synthetic talkgroup so the
	// engine's preemption logic respects it relative to other
	// conv-scanner channels.
	Priority int
	// TalkgroupID, when non-zero, is the fixed talkgroup ID this
	// channel's synthetic calls surface under instead of the
	// positional 0x80000000|index default — so the ID survives scan-
	// list reordering and talkgroup_file roster rows stay valid.
	// Issue #1105.
	TalkgroupID uint32
	// Tone is the optional CTCSS / DCS gate. When set, the
	// scanner only declares "carrier present" while BOTH the
	// IQ-power squelch is open AND the configured sub-audible
	// tone is detected. Zero value (Mode="" / "none") disables
	// tone gating and the scanner behaves identically to its
	// pre-tone version. Detectors: ctcss.go, dcs.go.
	Tone ToneConfig
	// GainTenthDB is this channel's tuner gain, in tenths of a dB
	// (negative = automatic), applied to the scanner's SDR before the
	// channel is tuned. Only meaningful with GainSet; a channel without
	// its own gain runs at Options.DefaultGainTenthDB. See gain.go
	// (issue #1239).
	GainTenthDB int
	GainSet     bool
	// AudioGainDB is carried on the channel's grant (Grant.AudioGainDB) so
	// the voice path scales this channel's recovered audio by it (#1239).
	AudioGainDB float64
	// Decoders names the data decoders (DecoderMDC1200, DecoderFleetSync,
	// DecoderACARS)
	// to run on this channel's IQ while the scanner is on it, built through
	// Options.DataDecoders. Empty runs none. See data.go (issue #1220).
	Decoders []string
	// NAC, with NACSet, is a p25 channel's NAC filter: the scanner opens
	// and holds the channel only while it decodes a NID carrying this NAC,
	// so another system's P25 traffic on the frequency is skipped like a
	// wrong CTCSS tone. NACReceiveAny / NACReceiveAnyRepeat accept any
	// NAC (but still only P25). Unset is the same as NACReceiveAny: a p25
	// channel opens on a decoded NID, never on a carrier alone. See nac.go
	// (issue #1262).
	NAC    uint16
	NACSet bool
	// P25Phase1DemodMode is a p25 channel's demod, "" / "c4fm" (default)
	// or "cqpsk" for a linear (LSM) transmitter; carried on the grant to
	// the voice chain and used by the NAC gate (issue #1262).
	P25Phase1DemodMode string
	// NoiseSquelchOff switches off an analog FM channel's noise squelch
	// (fm_noise_squelch.go, issue #1329), leaving SquelchDbFS as its only
	// carrier test, as before that squelch existed: for a channel listed
	// as fm to record something that is not FM. Ignored on other modes,
	// which have no noise squelch.
	NoiseSquelchOff bool
}

// ToneConfig configures CTCSS / DCS squelch gating for one channel.
// Mode selects the family; the relevant field for the chosen mode
// must be populated.
type ToneConfig struct {
	// Mode is "ctcss", "dcs", or "" / "none" (default). Unknown
	// values are rejected at validation time.
	Mode string
	// CTCSSHz is the target CTCSS frequency (50–300 Hz). Required
	// when Mode is "ctcss". Standard EIA codes range from 67.0 to
	// 254.1 Hz; 38 are widely deployed.
	CTCSSHz float64
	// DCSCode is the three-digit octal DCS code (e.g. "023",
	// "754"). Required when Mode is "dcs".
	DCSCode string
	// DCSPolarity is the NRZ sense that opens a DCS gate: "" /
	// "normal" (a radio's D023N), "inverted" (D023I) or "both". See
	// ParseDCSPolarity.
	DCSPolarity string
}

// Tuner is the subset of sdr.Device the scanner needs.
type Tuner interface {
	SetCenterFreq(hz uint32) error
}

// IQSource provides the IQ stream the scanner consumes for both
// squelch detection and (downstream) recorder integration. The
// scanner cancels and re-opens the stream every tune to drop any
// in-flight samples from the previous channel.
type IQSource interface {
	StreamIQ(ctx context.Context) (<-chan []complex64, error)
}

// OnsetIQSource is an IQSource whose call voice chain can start at the
// transmission's first samples instead of at the call start (issue #1288).
// A call starts only once squelch breaks, and on a tone-gated channel only
// once the CTCSS / DCS gate confirms, up to about half a second after the
// carrier came up; a voice chain that subscribes then misses the first
// words. Such a source numbers the samples it streams: StreamIQCounted
// returns the stream position of the scanner's first sample, and
// MarkCallOnset, called just before the call is declared, names the
// position where the transmission's above-squelch run began. The source then
// hands the voice chain the IQ from there. The wideband conventional tap
// (widebandt2.ChannelVoiceSource) implements it; a retuning scan-list SDR
// does not, since its stream before the dwell belongs to other channels.
type OnsetIQSource interface {
	StreamIQCounted(ctx context.Context) (<-chan []complex64, uint64, error)
	MarkCallOnset(onset uint64)
}

// onsetGap is how long a channel must sit below squelch before the next
// above-squelch chunk starts a new transmission for MarkCallOnset: longer
// than a DMR simplex radio's 32.5 ms TDMA gap (dmrBurstBridge), so one
// over's bursts count as one run, and short next to the gap between overs.
const onsetGap = dmrBurstBridge

// streamPos follows an OnsetIQSource stream through scanWindow: next is the
// position of the next sample, onset the start of the current above-squelch
// run (valid while inRun), lastAbove the position just after the run's most
// recent above-squelch chunk. A chunk the subscription dropped is not
// counted, which can only place the onset earlier (a little more pre-roll).
type streamPos struct {
	next, onset, lastAbove uint64
	inRun                  bool
	gap                    uint64 // onsetGap in samples
	// lead is how many samples the squelch decision trails the carrier's
	// arrival by: an analog FM channel's noise squelch reports a carrier
	// one measurement window after it came up (fmNoiseLatency), so a run's
	// onset is placed that far before its first above-squelch chunk, never
	// before first, the stream's first sample. Zero on other channels.
	lead, first uint64
}

// advance accounts for chunk iq, above squelch or not.
func (p *streamPos) advance(n int, above bool) {
	start := p.next
	p.next += uint64(n)
	if !above {
		return
	}
	if !p.inRun || start-p.lastAbove > p.gap {
		back := min(p.lead, start-p.first)
		p.onset, p.inRun = start-back, true
	}
	p.lastAbove = p.next
}

// Engine is the subset of trunking.Engine the scanner needs. Only
// the synthetic-call entry points; this keeps tests trivial without
// constructing a full Engine.
type Engine interface {
	HandleSyntheticCall(g trunking.Grant, deviceSerial string)
	EndSyntheticCall(deviceSerial string, reason trunking.EndReason) bool
	Touch(deviceSerial string)
}

// Recorder is the subset of voice.Recorder the scanner feeds. The
// real recorder accepts WritePCM by device serial; tests can stub
// with a noop.
type Recorder interface {
	WritePCM(deviceSerial string, samples []int16) error
}

// Options configure the conventional scanner.
// DefaultStreamStallTimeout is the Options.StreamStallTimeout applied when
// unset: long enough that an RTL-SDR's ~4096-sample chunks (a few ms) or a
// throttled remote stream never trip it, short enough that a dead pump
// releases the channel before an operator notices.
const DefaultStreamStallTimeout = 3 * time.Second

type Options struct {
	Log          *slog.Logger
	Tuner        Tuner
	IQ           IQSource
	Engine       Engine
	Recorder     Recorder
	DeviceSerial string
	SystemName   string // surfaces on the synthetic Grant.System
	Channels     []Channel
	// DwellChunkLen is the IQ-power measurement window in samples
	// during SCANNING. Default 4096 (≈ 1.7 ms at 2.4 MS/s).
	DwellChunkLen int
	// MinDwellPerChannel is the minimum time on each channel during
	// SCANNING before advancing — even if squelch never opens. Default
	// 100 ms; let signals settle after retune.
	MinDwellPerChannel time.Duration
	// SampleRateHz is the IQ sample rate the IQ source delivers
	// (typically 2.4e6 for RTL-SDR). Required when any configured
	// channel has Tone gating — without it the CTCSS detector
	// can't pick the right Goertzel bin. Zero is fine when no
	// tone gating is in play; the field is otherwise inert.
	SampleRateHz float64
	// Now is injectable for tests; defaults to time.Now.
	Now func() time.Time

	// DataDecoders builds the per-channel data decoders a Channel names in
	// Decoders (issue #1220). Nil disables them: a channel that names
	// decoders then WARNs at construction and scans without them.
	DataDecoders DataDecoderFactory

	// Gain programs per-channel gain (Channel.GainTenthDB) on the
	// scanner's SDR. Nil disables per-channel gain. See gain.go.
	Gain GainSetter
	// DefaultGainTenthDB is the gain a channel without its own runs at
	// once any channel sets one: the device's configured gain, negative
	// for automatic.
	DefaultGainTenthDB int

	// LockedOutHz seeds the runtime lockout set from a persisted store
	// (storage.ConvLockoutStore): every channel whose frequency appears
	// here starts locked out, exactly as if the operator had pressed
	// lockout on it before the restart. Frequencies that match no channel
	// are ignored.
	LockedOutHz []uint32
	// OnLockoutChange, when set, is called (off the scanner's lock, on the
	// caller's goroutine) after every LockoutChannel / UnlockoutChannel
	// with the affected channel so the daemon can persist the change.
	OnLockoutChange func(ch Channel, locked bool)
	// PriorityInterleave enables Uniden-style priority scan: after this
	// many ordinary channels the rotation visits the next channel whose
	// Priority is set (1 = highest), so priority channels are sampled
	// several times per lap instead of once. 0 (default) disables it;
	// with it set but no channel carrying a Priority the rotation is the
	// plain round robin.
	PriorityInterleave int
	// StreamStallTimeout bounds how long a dwell tolerates receiving NO
	// IQ chunks at all before it declares the stream stalled, ends the
	// call (EndReasonError) and re-opens the stream. Hangtime cannot end
	// such a dwell — it measures silence in chunks that never arrive —
	// and the watchdog is touched from a timer, so a stalled USB pump
	// held a phantom call open until the daemon was killed (#1184). Zero
	// selects DefaultStreamStallTimeout.
	StreamStallTimeout time.Duration
	// PositionalIDOffset shifts the positional 0x80000000|index talkgroup
	// ID of a channel without an explicit TalkgroupID. With one scanner
	// per SDR (issue #1260) each scanner indexes its own channels from 0,
	// so a second scanner's channel 0 would otherwise surface under the
	// same synthetic talkgroup as the first's and the engine would fold
	// the two calls together. Zero (one scanner) keeps the plain index.
	PositionalIDOffset int
}

// State is the high-level scanner state surfaced through Snapshot.
type State string

const (
	StateScanning State = "scanning"
	StateDwell    State = "dwell"
	StateHeld     State = "held"
)

// ChannelStatus is one row in the Snapshot.
type ChannelStatus struct {
	Index int `json:"index"`
	// TalkgroupID is the synthetic talkgroup ID this channel's calls carry
	// (channelTalkgroupID): the channel's explicit TalkgroupID, else
	// 0x80000000|(PositionalIDOffset+Index). The daemon gives every
	// configured channel an explicit one, taken from its place in the whole
	// scan list, so only a manual-tune channel uses the positional form.
	TalkgroupID uint32 `json:"talkgroup_id"`
	Label       string `json:"label"`
	FrequencyHz uint32 `json:"frequency_hz"`
	Mode        string `json:"mode"`
	Active      bool   `json:"active"`
	// LockedOut reports whether the channel is excluded from the
	// scan cycle by operator action. Persisted by frequency when the
	// daemon has storage configured, so it survives a restart.
	LockedOut   bool      `json:"locked_out,omitempty"`
	LastBreakAt time.Time `json:"last_break_at,omitempty"`
	// Decoders lists the data decoders configured on the channel
	// (issue #1220).
	Decoders []string `json:"decoders,omitempty"`
	// LevelDbFS is the channel's live in-channel power, the number
	// SquelchDbFS is compared with (FM and digital channels), smoothed over
	// ~200 ms; LevelCNDb is the AM channel equivalent, the carrier-to-noise
	// SquelchCNDb is compared with. Unset until the channel has been
	// visited; LevelAt is when it was last measured — the scanner measures
	// a channel only while it is on it. Issue #1321 follow-up.
	LevelDbFS *float64 `json:"level_dbfs,omitempty"`
	LevelCNDb *float64 `json:"level_cn_db,omitempty"`
	// QuietingDb is an analog FM channel's noise squelch reading: how far
	// the discriminator's noise sits below what an empty channel gives.
	// About 0 dB on noise at any gain, 3 dB where the squelch opens, 15 dB
	// and up on a usable signal. Unset on a channel without the noise
	// squelch or not visited yet. Issue #1329.
	QuietingDb  *float64  `json:"quieting_db,omitempty"`
	LevelAt     time.Time `json:"level_at,omitempty"`
	SquelchDbFS float64   `json:"squelch_dbfs,omitempty"`
	SquelchCNDb float64   `json:"squelch_cn_db,omitempty"`
}

// Status is the scanner-wide snapshot.
type Status struct {
	State        State           `json:"state"`
	Channels     []ChannelStatus `json:"channels"`
	CursorIndex  int             `json:"cursor_index"`
	DeviceSerial string          `json:"device_serial,omitempty"`
}

// Scanner is the state machine. Construct via New, Run with a ctx.
type Scanner struct {
	opts Options
	log  *slog.Logger

	mu       sync.RWMutex
	channels []Channel // mutable; opts.Channels is the seed, AddTemporaryChannel grows it
	// detectors parallels channels: detectors[i] is non-nil iff
	// channels[i] has Tone gating configured. Built at New() and
	// kept in sync by AddTemporaryChannel / RemoveTemporaryChannel.
	detectors []toneDetector
	// amMeters parallels channels: amMeters[i] is non-nil iff
	// channels[i] is an AM channel, and then replaces the IQ-power
	// squelch with a carrier-to-noise one. Same lifecycle as detectors.
	amMeters []*amCNMeter
	// powerMeters parallels channels: powerMeters[i] is the in-channel
	// power meter of an FM channel (nil for AM, or without a sample
	// rate). Issue #1239.
	powerMeters []*channelPowerMeter
	// data parallels channels: data[i] is non-nil iff channels[i] has
	// data decoders (Channel.Decoders) that could be built. Same
	// lifecycle as detectors.
	data []*channelData
	// levels parallels channels: the live squelch level Snapshot reports
	// (squelch_open.go). Same lifecycle as detectors.
	levels      []*levelGauge
	cursor      int
	state       State
	held        bool
	lastBreakAt []time.Time
	// dwellIndex is the channel index currently dwelling (when
	// state == StateDwell); -1 otherwise. Operator hold and
	// "dwell on N" mutations write through this field.
	dwellIndex int
	// forcedDwellIndex is set by DwellOn — the next round picks this
	// channel up directly, bypassing the scan cursor.
	forcedDwellIndex int
	// tempChannels tracks indices added by AddTemporaryChannel so
	// RemoveTemporaryChannel can validate the index belongs to a
	// VFO-style entry rather than a config-seeded one. Bool value
	// is irrelevant — set membership only.
	tempChannels map[int]bool
	// lockedOut tracks indices the operator has skipped at
	// runtime. The scan loop omits these from pickNextChannel
	// rotation. Cleared by UnlockoutChannel; seeded from
	// Options.LockedOutHz and reported through Options.OnLockoutChange,
	// which is how the daemon persists it across restarts.
	lockedOut map[int]bool
	// priCursor walks the priority channels for PriorityInterleave;
	// sincePriority counts ordinary picks since the last priority visit.
	priCursor     int
	sincePriority int
	// dcsPolarityWarned records the DCS detectors whose opposite-
	// polarity WARN has fired, so a misconfigured channel warns once
	// instead of on every scan pass. Scan-goroutine only.
	dcsPolarityWarned map[*DCSDetector]bool

	// Per-channel gain state (gain.go). gainActive turns on once any
	// channel sets a gain; appliedGain is the gain last programmed (seeded
	// with the device default the pool applied at open); gainWarned
	// rate-limits write failures to one WARN per value. Guarded by mu.
	gainActive  bool
	appliedGain int
	gainWarned  map[int]bool
	// noiseNoted records the channels (by their noise squelch) whose
	// "above squelch_dbfs on noise alone" note has been logged, so each
	// says it once. Scan-goroutine only.
	noiseNoted map[*fmNoiseMeter]bool
	// gateShut tallies, per channel frequency, the signal time a call-gated
	// channel's squelch held open with the gate shut (gate_shut.go). Scan
	// goroutine only.
	gateShut map[uint32]*gateShutTally
	// lap holds each channel's first scan window (by frequency) until the
	// first-pass report is logged (lapDone); allLockedWarned is the
	// all-locked-out WARN's latch. Scan goroutine only (scan_report.go).
	lap             map[uint32]lapReading
	lapDone         bool
	allLockedWarned bool
	// squelchState publishes beginDwell's live per-chunk squelch
	// decision for SquelchOpen (one of the squelch* constants).
	// Atomic because the composer's FM chain polls it from its own
	// goroutine on every IQ chunk.
	squelchState atomic.Int32
	// visit is the Run loop's current channel visit (scan window or
	// dwell), nil between visits. Guarded by mu. RemoveTemporaryChannel
	// and LockoutChannel abort it through here: ending the engine call is
	// not enough, the Run goroutine is still reading that channel's
	// stream (issue #1321 follow-up).
	visit *channelVisit
}

// channelVisit is one Run-loop visit to a channel. idx follows the channel
// through a RemoveTemporaryChannel re-index; aborted is set (with the
// stream cancelled) when an operator action ended the visit from outside,
// in which case that action has already ended any synthetic call. Both
// fields are guarded by Scanner.mu.
type channelVisit struct {
	idx     int
	aborted bool
	cancel  context.CancelFunc
}

// abortVisitLocked aborts the current visit when it is on channel idx. It
// returns the visit's stream cancel (nil when there was nothing to abort)
// and whether a synthetic call was open on it, which the caller must end
// with its own reason AFTER releasing mu and BEFORE calling cancel, so the
// Run loop cannot start the next call before this one has ended. Callers
// hold mu.
func (s *Scanner) abortVisitLocked(idx int) (cancel context.CancelFunc, dwelling bool) {
	v := s.visit
	if v == nil || v.idx != idx || v.aborted {
		return nil, false
	}
	v.aborted = true
	dwelling = s.dwellIndex == idx
	if dwelling {
		s.dwellIndex = -1
		s.state = StateScanning
	}
	return v.cancel, dwelling
}

// squelchState values published by beginDwell and read by SquelchOpen.
const (
	// squelchNoDwell: no dwell in progress — there is no live squelch
	// decision to report (SquelchOpen returns ok=false).
	squelchNoDwell int32 = iota
	// squelchClosed: dwelling, and the hangtime countdown is running —
	// the channel is squelch-closed (only receiver noise on the air).
	squelchClosed
	// squelchOpenState: dwelling with activity present (carrier + tone
	// where gated), i.e. real audio is expected on the channel.
	squelchOpenState
)

// DeviceSerial is the SDR this scanner tunes (Options.DeviceSerial).
func (s *Scanner) DeviceSerial() string { return s.opts.DeviceSerial }

// SquelchOpen reports the scanner's live per-chunk squelch decision for
// its device, so the composer's FM voice chain can gate audio on it
// (issue #1090 follow-up). beginDwell's hangtime debounce only decides
// when the call ENDS; during the hangtime window the FM chain used to
// keep demodulating pure receiver noise — and the audio AGC actively
// amplified it toward full scale — producing the loud audible tail the
// reporter measured. The published state follows the same debounced
// decision the countdown uses, so a brief blip that cannot reset the
// countdown cannot pop through the recording either.
//
// ok=false means there is no live decision for this serial (not this
// scanner's device, or no dwell in progress). Callers must treat that
// as "no decision from the scanner" — never as "squelch closed". A
// trunked analog voice chain, which never has one, runs its own
// CarrierSquelch instead (issue #1408).
func (s *Scanner) SquelchOpen(deviceSerial string) (open, ok bool) {
	if deviceSerial != s.opts.DeviceSerial {
		return false, false
	}
	switch s.squelchState.Load() {
	case squelchOpenState:
		return true, true
	case squelchClosed:
		return false, true
	default:
		return false, false
	}
}

// New constructs a Scanner. Channels may be empty when the operator
// only intends to drive the scanner via AddTemporaryChannel (manual
// VFO tune from the TUI / API).
func New(opts Options) (*Scanner, error) {
	if opts.Engine == nil {
		return nil, errors.New("conventional: Engine is required")
	}
	if opts.Tuner == nil {
		return nil, errors.New("conventional: Tuner is required")
	}
	if opts.IQ == nil {
		return nil, errors.New("conventional: IQSource is required")
	}
	if opts.Recorder == nil {
		return nil, errors.New("conventional: Recorder is required")
	}
	if opts.DeviceSerial == "" {
		return nil, errors.New("conventional: DeviceSerial is required")
	}
	if opts.DwellChunkLen <= 0 {
		opts.DwellChunkLen = 4096
	}
	if opts.MinDwellPerChannel <= 0 {
		opts.MinDwellPerChannel = 100 * time.Millisecond
	}
	if opts.StreamStallTimeout <= 0 {
		opts.StreamStallTimeout = DefaultStreamStallTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	// Copy + apply per-channel defaults so the caller's slice
	// stays untouched.
	channels := make([]Channel, len(opts.Channels))
	copy(channels, opts.Channels)
	for i := range channels {
		ch := &channels[i]
		if ch.SquelchDbFS == 0 {
			ch.SquelchDbFS = -50
		}
		if ch.Hangtime <= 0 {
			ch.Hangtime = 1500 * time.Millisecond
		}
		if ch.ActivityDebounce <= 0 {
			ch.ActivityDebounce = defaultActivityDebounce
		}
		if ch.SquelchHysteresisDb <= 0 {
			ch.SquelchHysteresisDb = defaultSquelchHysteresisDb
		}
		if ch.Mode == "" {
			ch.Mode = "fm"
		}
		if !ValidMode(ch.Mode) {
			return nil, fmt.Errorf("conventional: channel %q: mode %q must be fm|nfm|am|p25|dmr|nxdn|nxdn48|dstar|ysf|dpmr", ch.Label, ch.Mode)
		}
		if IsDigitalMode(ch.Mode) {
			if ch.Tone.Mode != "" && ch.Tone.Mode != "none" {
				return nil, fmt.Errorf("conventional: channel %q: tone gating applies to analog channels, not mode %q", ch.Label, ch.Mode)
			}
			if len(ch.Decoders) > 0 {
				return nil, fmt.Errorf("conventional: channel %q: data decoders run on analog channels, not mode %q", ch.Label, ch.Mode)
			}
		} else if ch.NACSet || ch.P25Phase1DemodMode != "" {
			return nil, fmt.Errorf("conventional: channel %q: nac and p25_phase1_demod_mode apply to mode p25, not %q", ch.Label, ch.Mode)
		}
		if ch.P25Phase1DemodMode != "" {
			if _, ok := p25p1rx.ParseDemodMode(ch.P25Phase1DemodMode); !ok {
				return nil, fmt.Errorf("conventional: channel %q: p25_phase1_demod_mode %q must be c4fm|cqpsk", ch.Label, ch.P25Phase1DemodMode)
			}
		}
		if ch.NACSet && ch.NAC > 0xFFF {
			return nil, fmt.Errorf("conventional: channel %q: nac %#x is outside 000..FFF", ch.Label, ch.NAC)
		}
		if ch.Mode == ModeAM && ch.SquelchCNDb <= 0 {
			ch.SquelchCNDb = DefaultAMSquelchCNDb
		}
		if ch.SquelchOpenDelay < 0 || ch.SquelchOpenDelay > MaxSquelchOpenDelay {
			return nil, fmt.Errorf("conventional: channel %q: squelch open delay %v must be 0..%v", ch.Label, ch.SquelchOpenDelay, MaxSquelchOpenDelay)
		}
		if err := validateTone(ch.Tone); err != nil {
			return nil, fmt.Errorf("conventional: channel %q: %w", ch.Label, err)
		}
		if err := validateDecoders(ch.Decoders); err != nil {
			return nil, fmt.Errorf("conventional: channel %q: %w", ch.Label, err)
		}
	}
	// Bump min dwell when any channel has tone gating so the
	// detector has time to fire. 350 ms covers the CTCSS detector's
	// 250 ms Goertzel block (ctcssBlockSeconds) plus chunk-granularity
	// margin; without this the scanner would advance before the
	// detector ever updated and tone-gated channels would never lock.
	// A DCS gate needs longer still (see dcsMinDwell) — its first
	// match takes a full codeword plus confirmation bits.
	minDwell := minToneDwell(channels)
	for _, ch := range channels {
		if ch.Mode == ModeAM {
			minDwell = max(minDwell, amMinDwell)
		}
	}
	if minDwell > 0 && opts.MinDwellPerChannel < minDwell {
		opts.MinDwellPerChannel = minDwell
	}
	detectors := make([]toneDetector, len(channels))
	for i, ch := range channels {
		if d := buildChannelDetector(ch, opts.SampleRateHz, opts.Log); d != nil {
			detectors[i] = d
		}
	}
	data := make([]*channelData, len(channels))
	amMeters := make([]*amCNMeter, len(channels))
	powerMeters := make([]*channelPowerMeter, len(channels))
	levels := make([]*levelGauge, len(channels))
	for i, ch := range channels {
		levels[i] = &levelGauge{}
		data[i] = buildChannelData(ch, opts.SampleRateHz, opts.DataDecoders, opts.Log)
		amMeters[i] = buildAMMeter(ch, opts.SampleRateHz, opts.Log)
		powerMeters[i] = buildChannelPowerMeter(ch, opts.SampleRateHz)
	}
	warnSpanPowerSquelch(channels, opts.SampleRateHz, opts.Log)
	// Restore persisted lockouts by frequency — the operator's lockout
	// memory, applied before the first pick so a locked channel is never
	// dwelt on even once after a restart.
	lockedOut := make(map[int]bool)
	if len(opts.LockedOutHz) > 0 {
		seed := make(map[uint32]bool, len(opts.LockedOutHz))
		for _, hz := range opts.LockedOutHz {
			seed[hz] = true
		}
		for i, ch := range channels {
			if seed[ch.FrequencyHz] {
				lockedOut[i] = true
			}
		}
	}
	return &Scanner{
		opts:             opts,
		log:              opts.Log,
		channels:         channels,
		levels:           levels,
		detectors:        detectors,
		data:             data,
		amMeters:         amMeters,
		powerMeters:      powerMeters,
		state:            StateScanning,
		dwellIndex:       -1,
		forcedDwellIndex: -1,
		lastBreakAt:      make([]time.Time, len(channels)),
		tempChannels:     make(map[int]bool),
		lockedOut:        lockedOut,

		dcsPolarityWarned: make(map[*DCSDetector]bool),
		gainActive:        usesChannelGain(channels),
		appliedGain:       opts.DefaultGainTenthDB,
		gainWarned:        make(map[int]bool),
	}, nil
}

// warnDCSOppositePolarity tells the operator, once per channel, that
// the configured DCS code is being received in the polarity the gate
// does not accept — a radio set to I on a channel configured normal, or
// the reverse. The gate stays shut; the fix is tone.dcs_polarity.
func (s *Scanner) warnDCSOppositePolarity(idx int, ch Channel, d *DCSDetector) {
	if s.dcsPolarityWarned[d] {
		return
	}
	s.dcsPolarityWarned[d] = true
	heard := "inverted"
	if d.Polarity() == DCSPolarityInverted {
		heard = "normal"
	}
	s.log.Warn("conv: DCS code heard with the opposite polarity; gate kept shut — set tone.dcs_polarity to match the radio (N = normal, I = inverted) or both",
		"freq_hz", ch.FrequencyHz, "label", ch.Label, "index", idx,
		"dcs_code", d.Code(), "dcs_polarity", d.Polarity().String(), "heard", heard)
}

// validateTone rejects malformed tone configs at construction time.
// "" / "none" disables gating; "ctcss" requires CTCSSHz in the
// practical band; "dcs" requires a 3-digit octal code and a valid
// polarity.
func validateTone(t ToneConfig) error {
	switch t.Mode {
	case "", "none":
		return nil
	case "ctcss":
		if t.CTCSSHz < 50 || t.CTCSSHz > 300 {
			return fmt.Errorf("tone.ctcss_hz %v outside 50..300 Hz", t.CTCSSHz)
		}
		return nil
	case "dcs":
		if len(t.DCSCode) != 3 {
			return fmt.Errorf("tone.dcs_code must be a 3-digit octal code")
		}
		for _, r := range t.DCSCode {
			if r < '0' || r > '7' {
				return fmt.Errorf("tone.dcs_code %q must be octal digits 0..7", t.DCSCode)
			}
		}
		if _, err := ParseDCSPolarity(t.DCSPolarity); err != nil {
			return fmt.Errorf("tone.dcs_polarity: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("tone.mode %q must be ctcss|dcs|none", t.Mode)
	}
}

// minToneDwell is the shortest dwell that lets the slowest configured
// tone detector report: zero when no channel is tone-gated.
func minToneDwell(channels []Channel) time.Duration {
	var d time.Duration
	for _, ch := range channels {
		// A p25 channel's NAC gate is a call gate: it extends its own
		// channel's window (nacMinDwell) once that channel's squelch breaks,
		// so it no longer lengthens every channel's visit.
		switch ch.Tone.Mode {
		case "ctcss":
			d = max(d, ctcssMinDwell)
		case "dcs":
			d = max(d, dcsMinDwell)
		}
	}
	return d
}

// ctcssMinDwell covers one ctcssBlockSeconds Goertzel block plus
// chunk-granularity margin.
const ctcssMinDwell = 350 * time.Millisecond

// toneDetector is the shared interface CTCSS / DCS detectors satisfy.
// Lets the scanner store either one in a single field without losing
// the typed Process / Reset signatures. Adding a new tone family
// (e.g. selective five-call) reduces to adding a new implementation
// and a new branch in buildDetector.
type toneDetector interface {
	// Process feeds one IQ chunk and returns the latest detection
	// state. Implementations must be safe to call between Resets.
	Process(iq []complex64) bool
	// Present reports the most recent detection state without
	// processing any new samples.
	Present() bool
	// Reset clears all internal state. The scanner calls this on
	// every retune so leftover state from a previous channel
	// doesn't bias the new dwell.
	Reset()
}

// buildChannelDetector returns the gate the scanner checks alongside the
// channel's carrier power: the NAC gate on every p25 channel (its own NAC,
// or any NAC when it has none; issue #1262), a digital mode's call gate,
// else the CTCSS / DCS detector from its tone config, else nil (no gate).
func buildChannelDetector(ch Channel, sampleHz float64, log *slog.Logger) toneDetector {
	if ch.Mode == ModeP25 {
		return buildNACDetector(ch, sampleHz, log)
	}
	if ch.Mode == ModeDMR {
		// A DMR channel opens only on a call, not on a repeater's idle
		// beacon (issue #1261). Without a sample rate there is no gate and
		// the channel opens on power alone, as before.
		if d := NewDMRCallDetector(sampleHz); d != nil {
			return d
		}
		return nil
	}
	if ch.Mode == ModeNXDN || ch.Mode == ModeNXDN48 {
		// An nxdn channel opens only on NXDN traffic frames, not on any
		// carrier or an NXDN control channel (issue #1261).
		rate := nxdnrx.SymbolRate
		if ch.Mode == ModeNXDN48 {
			rate = nxdnrx.SymbolRateNXDN48
		}
		if d := NewNXDNCallDetector(sampleHz, rate); d != nil {
			return d
		}
		return nil
	}
	if ch.Mode == ModeDStar {
		// A dstar channel opens only on a D-STAR header or slow-data
		// sync pair, not on any carrier (issue #1261).
		if d := NewDStarCallDetector(sampleHz); d != nil {
			return d
		}
		return nil
	}
	if ch.Mode == ModeYSF {
		// A ysf channel opens only on a System Fusion frame sync, not on
		// any carrier (issue #1261: an analog FM test tone on the channel
		// opened a "ysf" call that recorded nothing).
		if d := NewYSFCallDetector(sampleHz); d != nil {
			return d
		}
		return nil
	}
	if ch.Mode == ModeDPMR {
		// A dpmr channel opens only when the dPMR framer locks onto a
		// transmission, not on any carrier (issue #1374).
		if d := NewDPMRCallDetector(sampleHz); d != nil {
			return d
		}
		return nil
	}
	return buildDetector(ch.Tone, sampleHz, log)
}

// callGate is a toneDetector that runs a protocol receiver on the channel's
// IQ and reports a CALL rather than a carrier: the DMR gate (a voice sync or
// Voice LC Header, not an idle beacon) and the YSF gate (a frame sync, not an
// analog carrier), both issue #1261. Unlike a tone detector it must see
// EVERY chunk of the dwell, gaps and all (a simplex radio's TDMA gaps, the
// receiver's own settling), and once the channel's power squelch has broken
// it may hold the scan window open for minDwell so its receiver can settle
// and hear the next sync. A silent channel costs no extra time.
type callGate interface {
	toneDetector
	gateName() string
	minDwell() time.Duration
}

// buildDetector returns a tone detector when gating is configured for
// the channel and the sample rate is set. CTCSS routes to the
// Goertzel-based CTCSSDetector; DCS routes to the Golay-based
// DCSDetector. Returns nil for ungated channels or when SampleHz is
// zero. The scanner treats nil as "no gating".
//
// When tone gating IS configured but the detector can't be built
// (zero sample rate, or the detector constructor refuses the inputs)
// the function warn-logs through log so operators see why a CTCSS /
// DCS channel they configured is passing every signal through
// ungated. Issue #356 follow-up: the silent-nil path used to make
// "my CTCSS doesn't work" impossible to diagnose from the logs
// alone. log==nil suppresses the warning — kept for the existing
// in-package unit tests that call buildDetector directly.
func buildDetector(t ToneConfig, sampleHz float64, log *slog.Logger) toneDetector {
	if t.Mode == "" || t.Mode == "none" {
		return nil
	}
	if sampleHz <= 0 {
		if log != nil {
			log.Warn("conv: tone gating configured but scanner sample rate is zero; tone gate disabled — every signal passes the gate",
				"mode", t.Mode, "ctcss_hz", t.CTCSSHz, "dcs_code", t.DCSCode)
		}
		return nil
	}
	switch t.Mode {
	case "ctcss":
		if d := NewCTCSSDetector(CTCSSConfig{SampleHz: sampleHz, TargetHz: t.CTCSSHz}); d != nil {
			return d
		}
		if log != nil {
			log.Warn("conv: CTCSS detector failed to initialise; tone gate disabled — every signal passes the gate",
				"ctcss_hz", t.CTCSSHz, "sample_hz", sampleHz)
		}
	case "dcs":
		pol, err := ParseDCSPolarity(t.DCSPolarity)
		if err == nil {
			if d := NewDCSDetector(DCSConfig{SampleHz: sampleHz, Code: t.DCSCode, Polarity: pol}); d != nil {
				return d
			}
		}
		if log != nil {
			log.Warn("conv: DCS detector failed to initialise; tone gate disabled — every signal passes the gate",
				"dcs_code", t.DCSCode, "sample_hz", sampleHz)
		}
	}
	return nil
}

// Run blocks until ctx cancels. Tunes, measures squelch, hands off
// to the engine on break, and resumes scanning after hangtime.
// Returns ctx.Err() on shutdown.
func (s *Scanner) Run(ctx context.Context) error {
	s.logScanStart()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.IsHeld() {
			s.sleep(ctx, 100*time.Millisecond)
			continue
		}
		// The visit is published under the same lock that picks the
		// channel. A remove or lockout landing before the stream is open
		// (while tuning, say) must find it and abort it: when the visit was
		// published only after the stream opened, such a remove found no
		// visit, and the loop went on to read and dwell on a freed index
		// (index out of range, CI 16 Nov).
		v, ch, ok := s.pickVisit()
		if !ok {
			// Empty channel list (neither static channels nor a
			// temporary one), or every channel locked out. Idle in
			// 100 ms ticks so AddTemporaryChannel or an unlock picks up
			// on the next round; the all-locked case says so once.
			s.noteAllLockedOut()
			s.sleep(ctx, 100*time.Millisecond)
			continue
		}
		s.allLockedWarned = false

		s.applyChannelGain(ch)
		if err := s.opts.Tuner.SetCenterFreq(ch.FrequencyHz); err != nil {
			s.endVisit(v)
			s.log.Warn("conv: tune failed", "freq_hz", ch.FrequencyHz, "err", err)
			s.sleep(ctx, 100*time.Millisecond)
			continue
		}

		// Open the IQ stream for this dwell. We close it on advance.
		streamCtx, cancel := context.WithCancel(ctx)
		var stream <-chan []complex64
		var err error
		var pos *streamPos
		onsetSrc, counted := s.opts.IQ.(OnsetIQSource)
		if counted {
			var start uint64
			stream, start, err = onsetSrc.StreamIQCounted(streamCtx)
			pos = &streamPos{next: start, first: start, gap: uint64(onsetGap.Seconds() * float64(s.opts.SampleRateHz))}
		} else {
			stream, err = s.opts.IQ.StreamIQ(streamCtx)
		}
		if err != nil {
			s.endVisit(v)
			cancel()
			s.log.Warn("conv: StreamIQ failed", "err", err)
			s.sleep(ctx, 200*time.Millisecond)
			continue
		}

		// Hand the visit its stream cancel. If an operator removed or
		// locked out the channel while it was being tuned, the visit is
		// already aborted (and its index may be gone): drop it here.
		s.mu.Lock()
		aborted := v.aborted
		v.cancel = cancel
		idx := v.idx
		s.mu.Unlock()
		if aborted {
			s.endVisit(v)
			cancel()
			continue
		}

		// Reset the per-channel CTCSS detector (if any) so leftover
		// state from a previous dwell on this index doesn't bias
		// the new window. The detector itself is owned by the
		// scanner so we don't need to thread it through.
		if det := s.detectorFor(idx); det != nil {
			det.Reset()
		}
		if cd := s.dataFor(idx); cd != nil {
			cd.reset()
		}
		if am := s.amMeterFor(idx); am != nil {
			am.reset()
		}
		if pm := s.powerMeterFor(idx); pm != nil {
			pm.reset()
			if pm.noise != nil && pos != nil {
				pos.lead = uint64(fmNoiseLatency.Seconds() * float64(s.opts.SampleRateHz))
			}
		}
		if g := s.levelFor(idx); g != nil {
			g.startVisit()
		}

		// Wait for either squelch to break, the min-dwell timer to
		// expire (advance), or ctx cancel. streamCtx, not ctx: an operator
		// removing or locking out this channel cancels it.
		broken := s.scanWindow(streamCtx, idx, ch, stream, pos)
		if !broken {
			s.endVisit(v)
			cancel()
			continue
		}
		if pos != nil && pos.inRun {
			// Before beginDwell declares the call, so the voice chain the
			// call starts finds the mark (OnsetIQSource).
			onsetSrc.MarkCallOnset(pos.onset)
		}

		// Squelch is open — hand off to the engine and stay on this
		// channel feeding PCM through the recorder until hangtime.
		s.beginDwell(v, ch, stream, streamCtx, cancel)
		s.endVisit(v)
	}
}

// endVisit clears the current visit when it is still v.
func (s *Scanner) endVisit(v *channelVisit) {
	s.mu.Lock()
	if s.visit == v {
		s.visit = nil
	}
	s.mu.Unlock()
}

// scanWindow returns true when squelch opens within MinDwellPerChannel,
// false when the timer expires (advance to next channel). When the
// channel has tone gating configured the detector must also be
// matched — power alone isn't enough to declare "right system".
//
// A channel with data decoders feeds them every chunk that clears the
// power squelch, and a decoder part-way through a burst when the window
// expires extends it (in dataScanHoldStep steps, at most the channel's
// holdMax: dataScanHoldMax, or acarsScanHoldMax with the ACARS decoder)
// so the scanner does not hop away mid-frame (issue #1220).
//
// pos, when the stream comes from an OnsetIQSource, follows the stream
// position so the caller can mark where the transmission began.
//
// An analog FM channel must also clear its noise squelch (issue #1329):
// level above squelch_dbfs AND a quieted discriminator. Everywhere below,
// "above the squelch" on such a channel means both.
func (s *Scanner) scanWindow(ctx context.Context, idx int, ch Channel, stream <-chan []complex64, pos *streamPos) bool {
	deadline := time.NewTimer(s.opts.MinDwellPerChannel)
	defer deadline.Stop()
	det := s.detectorFor(idx)
	cd := s.dataFor(idx)
	gauge := s.levelFor(idx)
	level, open := s.squelchMeasure(idx, ch)
	nsq := s.noiseSquelchFor(idx)
	// levelOnly counts the samples that cleared squelch_dbfs while the
	// noise squelch said "no carrier", and seen every sample measured: a
	// window spent that way is reported once (noteNoiseAboveSquelch).
	// int64: a wideband conventional channel's window lasts a day, and a
	// 32-bit int would wrap in half of one.
	var levelOnly, seen int64
	var lastLevel float64
	// maxLevel is the window's loudest chunk, for the first-pass report.
	maxLevel := math.Inf(-1)
	// sawLevel: some chunk cleared squelch_dbfs. If the window ends before
	// the noise squelch has made its first reading (a stream that started
	// late, a short window), it is extended to make it, like a call gate's;
	// a channel under the level costs no extra time.
	//
	// The reading takes signal (fmNoiseLatency of it), and the timer is
	// wall-clock: on a CPU slower than real time (a Pi under load, -race on
	// CI) one extension ended with the meter still short of samples, and a
	// carrier that had been there the whole window was passed over. So the
	// first extension is unconditional, as before, and after it the window
	// is extended again while samples keep arriving (seenAtNoiseExtend is
	// seen at the last extension) and the meter has been fed less than
	// fmNoiseSettle of signal, over twice what a first reading takes. A
	// stream that stops, or a meter that never reads, still ends the window.
	sawLevel, noiseExtended := false, false
	var seenAtNoiseExtend int64
	onset := onsetRun{delay: ch.SquelchOpenDelay, rateHz: s.opts.SampleRateHz, now: s.opts.Now}
	onsetExtended := false
	var held time.Duration
	// A call gate (DMR, YSF) runs its own receiver, so it sees every chunk
	// (a simplex radio's TDMA gaps included); once the channel's power
	// squelch has broken it may extend the window to its minDwell to hear
	// the next sync. A silent channel costs no extra time.
	gate, _ := det.(callGate)
	started := s.opts.Now()
	gateExtended := false
	// gateSamples counts the samples the gate has processed, and
	// gateSamplesAtExtend its count at the last extension. minDwell is how
	// much AIR the gate needs; the window's timer is wall-clock, so on a CPU
	// slower than real time (a Pi under load, -race on CI) the wall clock
	// ran out before the gate had seen its signal and a real call was
	// skipped. The window is extended to minDwell of signal time, again for
	// as long as samples keep arriving to fill it.
	var gateSamples int64
	gateSamplesAtExtend := int64(-1)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			if cd != nil && held < cd.holdMax && cd.busy() {
				held += dataScanHoldStep
				deadline.Reset(dataScanHoldStep)
				continue
			}
			if gate != nil && gateExtended && gateSamples > gateSamplesAtExtend {
				rest := gate.minDwell() - s.opts.Now().Sub(started)
				if s.opts.SampleRateHz > 0 {
					heard := time.Duration(float64(gateSamples) / s.opts.SampleRateHz * float64(time.Second))
					if r := gate.minDwell() - heard; r > rest {
						rest = r
					}
				}
				if rest > 0 {
					gateSamplesAtExtend = gateSamples
					deadline.Reset(rest)
					continue
				}
			}
			// A carrier run still short of SquelchOpenDelay gets one
			// extension, so a delay longer than the scan window can open.
			if rest := onset.remaining(); rest > 0 && !onsetExtended {
				deadline.Reset(rest + openDelaySlack)
				onsetExtended = true
				continue
			}
			if nsq != nil && sawLevel && math.IsInf(nsq.ratio(), 1) {
				more := !noiseExtended
				if !more && seen > seenAtNoiseExtend && s.opts.SampleRateHz > 0 {
					heard := time.Duration(float64(seen) / s.opts.SampleRateHz * float64(time.Second))
					more = heard < fmNoiseSettle
				}
				if more {
					noiseExtended = true
					seenAtNoiseExtend = seen
					deadline.Reset(fmNoiseSettle)
					continue
				}
			}
			if nsq != nil && seen > 0 && levelOnly*2 > seen {
				s.noteNoiseAboveSquelch(ch, nsq, lastLevel)
			}
			s.noteLapWindow(idx, ch, maxLevel, nsq, false)
			return false
		case iq, ok := <-stream:
			if !ok {
				return false
			}
			lv := level(iq)
			if lv > maxLevel {
				maxLevel = lv
			}
			gauge.observeChunk(lv, len(iq), s.opts.SampleRateHz, s.opts.Now)
			// levelOK: the level clears squelch_dbfs. powerOK: the squelch
			// is open, which on an analog FM channel also takes a carrier.
			levelOK := lv >= open
			powerOK := levelOK
			if nsq != nil {
				// The meter was fed by level(iq). Until its first window is
				// in, it reads +Inf: not open, and not counted as noise.
				r := nsq.ratio()
				seen += int64(len(iq))
				sawLevel = sawLevel || levelOK
				if levelOK && r > fmNoiseOpenRatio && !math.IsInf(r, 1) {
					levelOnly += int64(len(iq))
					lastLevel = lv
				}
				powerOK = levelOK && r <= fmNoiseOpenRatio
			}
			// openOK: above threshold for SquelchOpenDelay (the chunk itself
			// when the delay is 0, exactly as before).
			openOK := onset.observe(len(iq), powerOK)
			if pos != nil {
				pos.advance(len(iq), powerOK)
			}
			if gate != nil {
				present := gate.Process(iq)
				gateSamples += int64(len(iq))
				if powerOK {
					gateExtended = true
				}
				nd, isNAC := gate.(*NACDetector)
				if isNAC {
					if nac, foreign := nd.TakeForeign(); foreign {
						s.log.Debug("conv: P25 carrier with another NAC; channel skipped",
							"freq_hz", ch.FrequencyHz, "label", ch.Label,
							"heard_nac", fmt.Sprintf("%03X", nac), "want_nac", fmt.Sprintf("%03X", nd.Want()))
					}
				}
				if present {
					s.gateOpened(ch)
				} else if powerOK && !(isNAC && nd.foreignHeld()) {
					// Another system's P25 on a nac channel is the filter
					// working, not a signal the gate cannot hear.
					s.noteGateShut(ch, gate, len(iq), lv)
				}
				if openOK && present {
					if isNAC {
						s.logSquelchOpened(idx, ch, lv, nsq)
						s.log.Info("conv: NAC gate opened",
							"freq_hz", ch.FrequencyHz, "label", ch.Label,
							"nac", fmt.Sprintf("%03X", nd.lastNAC))
					} else {
						s.log.Info("conv: call gate opened", "gate", gate.gateName(), "freq_hz", ch.FrequencyHz, "label", ch.Label)
					}
					s.noteLapWindow(idx, ch, maxLevel, nsq, true)
					return true
				}
				continue
			}
			// The data decoders and the tone detector run from the level
			// alone, as before the noise squelch: a burst's first bits and
			// a tone's first block arrive before the noise squelch's window
			// has filled.
			if !levelOK {
				continue
			}
			if cd != nil {
				cd.feed(iq)
			}
			if det == nil {
				if openOK {
					s.logSquelchOpened(idx, ch, lv, nsq)
					s.noteLapWindow(idx, ch, maxLevel, nsq, true)
					return true
				}
				continue
			}
			if det.Process(iq) {
				if !openOK {
					continue
				}
				s.logSquelchOpened(idx, ch, lv, nsq)
				s.noteLapWindow(idx, ch, maxLevel, nsq, true)
				if dcs, ok := det.(*DCSDetector); ok {
					s.log.Info("conv: DCS gate opened",
						"freq_hz", ch.FrequencyHz, "label", ch.Label,
						"dcs_code", dcs.Code(), "nrz_inverted", dcs.Inverted())
				}
				return true
			}
			if dcs, ok := det.(*DCSDetector); ok && dcs.TakeOppositeHeard() {
				s.warnDCSOppositePolarity(idx, ch, dcs)
			}
		}
	}
}

// beginDwell takes the open IQ stream, announces a synthetic call
// via the engine, and stays on the channel feeding PCM to the
// recorder until hangtime silence is observed. Returns after
// publishing CallEnd.
func (s *Scanner) beginDwell(v *channelVisit, ch Channel, stream <-chan []complex64, streamCtx context.Context, cancel context.CancelFunc) {
	defer cancel()
	now := s.opts.Now()
	s.mu.Lock()
	if v.aborted {
		// Removed or locked out between squelch breaking and here: the
		// channel (and possibly its index) is gone, so open nothing.
		s.mu.Unlock()
		return
	}
	idx := v.idx
	s.state = StateDwell
	s.dwellIndex = idx
	s.lastBreakAt[idx] = now
	s.mu.Unlock()

	// Squelch just broke in scanWindow, so the dwell starts open; every
	// exit path (hangtime, stream error, ctx cancel) clears the
	// published state so SquelchOpen reports ok=false between dwells.
	s.squelchState.Store(squelchOpenState)
	defer s.squelchState.Store(squelchNoDwell)

	// Synthesize a Grant. GroupID defaults to a channel-index-derived
	// value so each conv channel surfaces as a distinct talkgroup in the
	// API + call log; bit 31 set so it can't collide with a real
	// trunked GroupID (which are 24/28-bit fields in practice). An
	// explicit talkgroup_id pins the ID so it survives scan-list
	// reordering (#1105); config validation rejects collisions.
	gid := s.channelTalkgroupID(ch, idx)
	g := trunking.Grant{
		System:     s.opts.SystemName,
		Protocol:   conventionalProtocol(ch),
		GroupID:    gid,
		GroupLabel: ch.Label, // #1105: surface the channel's configured name to scan consumers
		// GroupID is the channel's synthetic ID, not an on-air
		// talkgroup: digital voice chains must not gate on it (#1239).
		Conventional: true,
		// No DMR carrier sends a call's bursts back to back (a repeater
		// interleaves two slots, a direct-mode radio sends one burst per
		// frame), so DMR voice needs the cadence-detecting decoder, as
		// trunking.DMRVoiceCadenceDetected gives every DMR system.
		DMRInterleavedVoice: ch.Mode == ModeDMR,
		// A p25 channel's demod reaches the voice chain the way a trunked
		// system's does (issue #1262); empty on analog channels.
		P25Phase1DemodMode: ch.P25Phase1DemodMode,
		AudioGainDB:        ch.AudioGainDB,
		SourceID:           0,
		FrequencyHz:        ch.FrequencyHz,
		At:                 now,
	}
	s.opts.Engine.HandleSyntheticCall(g, s.opts.DeviceSerial)

	// Carrier-drop detection: keep reading IQ; track time below
	// threshold. Touch the engine watchdog on each chunk so it
	// doesn't time the call out prematurely. We DON'T run a real
	// FM-demod chain here — that's a follow-up. For now the
	// recorder gets a silent WAV that documents the carrier-active
	// window, which is enough to validate the integration.
	//
	// When the channel has tone gating, an "active" sample requires
	// BOTH carrier present AND tone matched. Hangtime starts as soon
	// as either condition goes false — so a transmitter dropping
	// the CTCSS tone (e.g. switching to a different talkgroup on
	// the same repeater) hangs up just like a true carrier drop.
	det := s.detectorFor(idx)
	// cd is the channel's data decoders (nil when none): fed every chunk of
	// the dwell, and a decoder mid-burst counts as activity so hangtime
	// cannot cut the burst off (issue #1220).
	cd := s.dataFor(idx)
	// keepAlive is the power a chunk must clear to count as carrier
	// present while dwelling. Squelch already OPENED at SquelchDbFS in
	// scanWindow; here we require power to fall a hysteresis margin
	// below that before the chunk counts as inactive, so a signal
	// hovering at the threshold doesn't flicker the countdown.
	level, open := s.squelchMeasure(idx, ch)
	keepAlive := open - ch.SquelchHysteresisDb
	gauge := s.levelFor(idx)
	// nsq is an analog FM channel's noise squelch (nil otherwise): the
	// carrier must also keep the discriminator quiet, so the call ends
	// when the transmitter drops even if what is left on the channel,
	// noise under an AGC say, still clears squelch_dbfs (issue #1329).
	nsq := s.noiseSquelchFor(idx)
	// belowSince marks the start of the current below-threshold run
	// (zero => currently active). aboveSince marks the start of a run
	// of above-threshold chunks seen *during* a countdown — it is the
	// de-bounce accumulator: only once activity has been continuously
	// present for ActivityDebounce do we treat it as real and reset the
	// countdown. A lone blip sets aboveSince, then the next inactive
	// chunk clears it, so belowSince (and the elapsed silence) survives.
	belowSince := time.Time{}
	aboveSince := time.Time{}
	// lastAbove is when the channel last cleared keepAlive; a DMR
	// channel bridges its TDMA gaps from it (dmrBurstBridge).
	lastAbove := now
	var bridge time.Duration
	if ch.Mode == ModeDMR {
		bridge = dmrBurstBridge
	}
	// lastChunk is when the stream last delivered anything; the ticker
	// compares it against StreamStallTimeout so a pump that stops
	// producing (without closing) cannot hold the call open forever.
	lastChunk := now
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-streamCtx.Done():
			s.endDwell(v, trunking.EndReasonError)
			return
		case <-ticker.C:
			if stalled := s.opts.Now().Sub(lastChunk); stalled >= s.opts.StreamStallTimeout {
				s.log.Warn("conv: IQ stream stalled during dwell — ending call and re-opening the stream",
					"freq_hz", ch.FrequencyHz, "label", ch.Label,
					"no_samples_for", stalled.Round(time.Millisecond))
				s.endDwell(v, trunking.EndReasonError)
				return
			}
			s.opts.Engine.Touch(s.opts.DeviceSerial)
		case iq, ok := <-stream:
			if !ok {
				s.endDwell(v, trunking.EndReasonError)
				return
			}
			lastChunk = s.opts.Now()
			lv := level(iq)
			gauge.observeChunk(lv, len(iq), s.opts.SampleRateHz, s.opts.Now)
			active := lv >= keepAlive
			if active && nsq != nil && nsq.ratio() > fmNoiseHoldRatio {
				active = false
			}
			if active {
				lastAbove = lastChunk
			} else if bridge > 0 && lastChunk.Sub(lastAbove) < bridge {
				active = true // a TDMA gap inside one over, not a release
			}
			if gate, ok := det.(callGate); ok {
				// Fed every chunk: its receiver needs the gaps too.
				active = gate.Process(iq) && active
			} else if active && det != nil {
				active = det.Process(iq)
			}
			if cd != nil {
				cd.feed(iq)
				if !active && cd.busy() {
					active = true
				}
			}
			now := s.opts.Now()
			if active {
				if aboveSince.IsZero() {
					aboveSince = now
				}
				// Reset the countdown only when activity has been
				// sustained past the de-bounce window, or when we were
				// not counting down at all (call still live). A brief
				// blip inside the window leaves belowSince untouched.
				if belowSince.IsZero() || now.Sub(aboveSince) >= ch.ActivityDebounce {
					belowSince = time.Time{}
				}
			} else {
				aboveSince = time.Time{}
				if belowSince.IsZero() {
					belowSince = now
				} else if now.Sub(belowSince) >= ch.Hangtime {
					s.endDwell(v, trunking.EndReasonNormal)
					return
				}
			}
			// Publish the debounced decision for the composer's FM
			// chain: open exactly while the countdown is NOT running.
			// A blip inside the debounce window leaves belowSince set,
			// so it can't unmute the recording any more than it can
			// reset the countdown.
			if belowSince.IsZero() {
				s.squelchState.Store(squelchOpenState)
			} else {
				s.squelchState.Store(squelchClosed)
			}
		}
	}
}

// endDwell ends the visit's synthetic call — unless an operator action
// already aborted the visit and ended the call itself (see
// abortVisitLocked), which this checks in the same critical section that
// clears dwellIndex, so a call is never ended twice.
func (s *Scanner) endDwell(v *channelVisit, reason trunking.EndReason) {
	s.mu.Lock()
	if v.aborted {
		s.mu.Unlock()
		return
	}
	if s.dwellIndex == v.idx {
		s.state = StateScanning
		s.dwellIndex = -1
	}
	s.mu.Unlock()
	s.opts.Engine.EndSyntheticCall(s.opts.DeviceSerial, reason)
}

// pickNextChannel returns the index + a copy of the next channel to
// tune, respecting any forced-dwell override from DwellOn and
// skipping locked-out channels. The returned ok=false signals
// either an empty channel list OR every channel locked out — the
// Run loop idles in both cases until AddTemporaryChannel populates
// one or the operator unlocks a row.
//
// Forced-dwell beats lockout: pressing the conv-dwell key on a
// locked-out row deliberately overrides the lockout for one cycle.
// The operator's explicit intent wins; the lockout flag stays
// set so the scanner skips it again on the next pass.
func (s *Scanner) pickNextChannel() (int, Channel, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pickNextChannelLocked()
}

// pickVisit picks the next channel and publishes the Run loop's visit to
// it in one critical section, so no remove or lockout can fall between the
// two. The visit's cancel is set once its stream is open.
func (s *Scanner) pickVisit() (*channelVisit, Channel, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, ch, ok := s.pickNextChannelLocked()
	if !ok {
		return nil, Channel{}, false
	}
	v := &channelVisit{idx: idx}
	s.visit = v
	return v, ch, true
}

// pickNextChannelLocked is pickNextChannel for a caller holding mu.
func (s *Scanner) pickNextChannelLocked() (int, Channel, bool) {
	n := len(s.channels)
	if n == 0 {
		return 0, Channel{}, false
	}
	if s.forcedDwellIndex >= 0 && s.forcedDwellIndex < n {
		idx := s.forcedDwellIndex
		s.forcedDwellIndex = -1
		s.cursor = (idx + 1) % n
		return idx, s.channels[idx], true
	}
	if s.cursor >= n {
		s.cursor = 0
	}
	// Priority scan: every PriorityInterleave ordinary picks, visit the
	// next priority channel instead (without moving the main cursor), so
	// a priority channel is sampled several times per lap the way a
	// hardware scanner's priority check does. Skipped when the only
	// unlocked channels are the priority ones — plain rotation already
	// visits nothing else.
	if s.opts.PriorityInterleave > 0 && s.sincePriority >= s.opts.PriorityInterleave {
		if idx, ok := s.nextPriorityLocked(); ok {
			s.sincePriority = 0
			return idx, s.channels[idx], true
		}
	}
	// Walk at most n steps looking for a non-locked-out channel.
	// One full lap with no candidates means every channel is
	// locked out — return ok=false so the Run loop idles.
	for attempts := 0; attempts < n; attempts++ {
		idx := s.cursor
		s.cursor = (s.cursor + 1) % n
		if s.lockedOut[idx] {
			continue
		}
		if s.opts.PriorityInterleave > 0 {
			if s.channels[idx].Priority > 0 {
				// The rotation reached a priority channel on its own:
				// that is a sample, so the interleave clock restarts.
				s.sincePriority = 0
			} else {
				s.sincePriority++
			}
		}
		return idx, s.channels[idx], true
	}
	return 0, Channel{}, false
}

// nextPriorityLocked returns the next unlocked channel with a Priority set,
// walking priCursor so several priority channels take turns. ok is false
// when there is none, or when every unlocked channel is a priority one
// (interleaving would then only reorder the plain rotation). Caller holds
// s.mu.
func (s *Scanner) nextPriorityLocked() (int, bool) {
	n := len(s.channels)
	ordinary := false
	for i, ch := range s.channels {
		if !s.lockedOut[i] && ch.Priority <= 0 {
			ordinary = true
			break
		}
	}
	if !ordinary {
		return 0, false
	}
	for attempts := 0; attempts < n; attempts++ {
		idx := s.priCursor % n
		s.priCursor = (s.priCursor + 1) % n
		if s.lockedOut[idx] || s.channels[idx].Priority <= 0 {
			continue
		}
		return idx, true
	}
	return 0, false
}

// dataFor returns the data decoders for the given channel index, or nil
// when it has none. Same ownership rule as detectorFor.
func (s *Scanner) dataFor(idx int) *channelData {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if idx < 0 || idx >= len(s.data) {
		return nil
	}
	return s.data[idx]
}

// detectorFor returns the CTCSS detector for the given channel
// index, or nil if the channel has no tone gating configured. The
// returned detector is owned by the scanner; callers must not
// retain it across Run iterations.
func (s *Scanner) detectorFor(idx int) toneDetector {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if idx < 0 || idx >= len(s.detectors) {
		return nil
	}
	return s.detectors[idx]
}

func (s *Scanner) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// --- operator mutation surface ---

// Hold pins the scanner on its current channel (in StateDwell) or
// pauses scanning (in StateScanning). The held state persists until
// Resume.
func (s *Scanner) Hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
	s.state = StateHeld
}

// Resume undoes Hold. The next Run iteration picks scanning back up.
func (s *Scanner) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = false
	if s.dwellIndex >= 0 {
		s.state = StateDwell
	} else {
		s.state = StateScanning
	}
}

// IsHeld reports whether the scanner is currently held.
func (s *Scanner) IsHeld() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.held
}

// DwellOn asks the scanner to advance to the named channel on the
// next round. Returns false if idx is out of range.
func (s *Scanner) DwellOn(idx int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if idx < 0 || idx >= len(s.channels) {
		return false
	}
	s.forcedDwellIndex = idx
	return true
}

// LockoutChannel marks the channel index as skipped during scan.
// The scan loop's pickNextChannel respects this — a locked-out
// channel is omitted from rotation. If the locked-out channel is
// currently dwelling, the synthetic call ends immediately so the
// operator's intent ("don't listen to this") takes effect within
// one IQ chunk rather than waiting for hangtime.
//
// Returns false when idx is out of range. Locking out an already-
// locked channel is a no-op (still true).
func (s *Scanner) LockoutChannel(idx int) bool {
	s.mu.Lock()
	if idx < 0 || idx >= len(s.channels) {
		s.mu.Unlock()
		return false
	}
	s.lockedOut[idx] = true
	cancel, dwelling := s.abortVisitLocked(idx)
	ch := s.channels[idx]
	s.mu.Unlock()
	if dwelling {
		s.opts.Engine.EndSyntheticCall(s.opts.DeviceSerial, trunking.EndReasonLockout)
	}
	if cancel != nil {
		cancel() // leave the channel now, not after hangtime (#1321)
	}
	if s.opts.OnLockoutChange != nil {
		s.opts.OnLockoutChange(ch, true)
	}
	return true
}

// UnlockoutChannel undoes LockoutChannel. The scanner picks the
// channel back up on the next pass.
//
// Returns false when idx is out of range. Unlocking an already-
// unlocked channel is a no-op (still true).
func (s *Scanner) UnlockoutChannel(idx int) bool {
	s.mu.Lock()
	if idx < 0 || idx >= len(s.channels) {
		s.mu.Unlock()
		return false
	}
	delete(s.lockedOut, idx)
	ch := s.channels[idx]
	s.mu.Unlock()
	if s.opts.OnLockoutChange != nil {
		s.opts.OnLockoutChange(ch, false)
	}
	return true
}

// AddTemporaryChannel appends a runtime "VFO" channel and forces
// the scanner to dwell on it next round. Returns the new index.
// Defaults are applied identically to the config-seeded path
// (SquelchDbFS=-50, Hangtime=1500ms, Mode=fm). Tone config is
// validated and may produce an out-of-range detector failure
// that's silently ignored — the manual-tune path is best-effort
// for the v1 surface. Safe to call from any goroutine.
func (s *Scanner) AddTemporaryChannel(ch Channel) int {
	if ch.SquelchDbFS == 0 {
		ch.SquelchDbFS = -50
	}
	if ch.Hangtime <= 0 {
		ch.Hangtime = 1500 * time.Millisecond
	}
	if ch.ActivityDebounce <= 0 {
		ch.ActivityDebounce = defaultActivityDebounce
	}
	if ch.SquelchHysteresisDb <= 0 {
		ch.SquelchHysteresisDb = defaultSquelchHysteresisDb
	}
	if ch.Mode == "" {
		ch.Mode = "fm"
	}
	if !ValidMode(ch.Mode) {
		s.log.Warn("conv: unknown mode on temp channel; using fm", "mode", ch.Mode)
		ch.Mode = "fm"
	}
	if IsDigitalMode(ch.Mode) && (ch.Tone.Mode != "" && ch.Tone.Mode != "none" || len(ch.Decoders) > 0) {
		s.log.Warn("conv: tone gate / data decoders ignored on a digital temp channel", "mode", ch.Mode)
		ch.Tone = ToneConfig{}
		ch.Decoders = nil
	}
	if ch.Mode == ModeAM && ch.SquelchCNDb <= 0 {
		ch.SquelchCNDb = DefaultAMSquelchCNDb
	}
	if ch.SquelchOpenDelay < 0 || ch.SquelchOpenDelay > MaxSquelchOpenDelay {
		s.log.Warn("conv: squelch open delay out of range on temp channel; using 0", "delay", ch.SquelchOpenDelay, "max", MaxSquelchOpenDelay)
		ch.SquelchOpenDelay = 0
	}
	if err := validateTone(ch.Tone); err != nil {
		// Bad tone config on a temp channel: log and strip the
		// tone rather than reject the whole tune. The manual
		// tune surface is meant to be forgiving.
		s.log.Warn("conv: dropping invalid tone config on temp channel", "err", err)
		ch.Tone = ToneConfig{}
	}
	if !IsDigitalMode(ch.Mode) && (ch.NACSet || ch.P25Phase1DemodMode != "") {
		s.log.Warn("conv: nac / p25_phase1_demod_mode ignored on a non-p25 temp channel", "mode", ch.Mode)
		ch.NACSet, ch.NAC, ch.P25Phase1DemodMode = false, 0, ""
	}
	if _, ok := p25p1rx.ParseDemodMode(ch.P25Phase1DemodMode); !ok {
		s.log.Warn("conv: unknown p25_phase1_demod_mode on temp channel; using c4fm", "demod", ch.P25Phase1DemodMode)
		ch.P25Phase1DemodMode = ""
	}
	if ch.NAC > 0xFFF {
		s.log.Warn("conv: nac outside 000..FFF on temp channel; NAC filter dropped", "nac", ch.NAC)
		ch.NACSet, ch.NAC = false, 0
	}
	det := buildChannelDetector(ch, s.opts.SampleRateHz, s.log)
	if err := validateDecoders(ch.Decoders); err != nil {
		s.log.Warn("conv: dropping invalid decoders on temp channel", "err", err)
		ch.Decoders = nil
	}
	cd := buildChannelData(ch, s.opts.SampleRateHz, s.opts.DataDecoders, s.log)
	am := buildAMMeter(ch, s.opts.SampleRateHz, s.log)
	pm := buildChannelPowerMeter(ch, s.opts.SampleRateHz)
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := len(s.channels)
	s.channels = append(s.channels, ch)
	s.detectors = append(s.detectors, det)
	s.data = append(s.data, cd)
	s.amMeters = append(s.amMeters, am)
	s.powerMeters = append(s.powerMeters, pm)
	s.levels = append(s.levels, &levelGauge{})
	s.lastBreakAt = append(s.lastBreakAt, time.Time{})
	s.tempChannels[idx] = true
	s.forcedDwellIndex = idx
	// Make sure we're not held — a manual tune is an explicit
	// "listen now" intent.
	s.held = false
	s.state = StateScanning
	return idx
}

// RemoveTemporaryChannel deletes a channel previously added via
// AddTemporaryChannel. Static (config-seeded) channels can't be
// removed at runtime; this returns false for those. If the
// channel is currently dwelling, the scanner ends the synthetic
// call before removing it.
//
// Note: removing a temporary channel re-indexes everything after
// it. This is fine for the v1 manual-tune flow (which adds one
// VFO at a time and revokes it on a new tune) but callers must
// not assume indices are stable across a remove.
func (s *Scanner) RemoveTemporaryChannel(idx int) bool {
	s.mu.Lock()
	if !s.tempChannels[idx] || idx >= len(s.channels) {
		s.mu.Unlock()
		return false
	}
	// Abort the Run loop's visit if it is on this channel — scan window
	// or dwell. Ending the engine call alone left the dwell loop reading
	// the removed channel's stream, with its frequency and squelch, until
	// hangtime: forever with a squelch under the noise floor (#1321).
	cancel, dwelling := s.abortVisitLocked(idx)
	s.removeChannelLocked(idx)
	s.mu.Unlock()
	if dwelling {
		s.opts.Engine.EndSyntheticCall(s.opts.DeviceSerial, trunking.EndReasonManual)
	}
	if cancel != nil {
		cancel()
	}
	return true
}

// removeChannelLocked drops channel idx from every per-channel slice and
// shifts the indices that point past it. Callers hold mu.
func (s *Scanner) removeChannelLocked(idx int) {
	s.channels = append(s.channels[:idx], s.channels[idx+1:]...)
	s.detectors = append(s.detectors[:idx], s.detectors[idx+1:]...)
	s.data = append(s.data[:idx], s.data[idx+1:]...)
	s.amMeters = append(s.amMeters[:idx], s.amMeters[idx+1:]...)
	s.powerMeters = append(s.powerMeters[:idx], s.powerMeters[idx+1:]...)
	s.levels = append(s.levels[:idx], s.levels[idx+1:]...)
	s.lastBreakAt = append(s.lastBreakAt[:idx], s.lastBreakAt[idx+1:]...)
	// Rebuild the tempChannels + lockedOut sets with shifted indices.
	// Both maps share the same shift rule: drop the removed entry,
	// decrement anything above it.
	s.tempChannels = shiftIndexSet(s.tempChannels, idx)
	s.lockedOut = shiftIndexSet(s.lockedOut, idx)
	if s.cursor > idx {
		s.cursor--
	}
	if s.cursor >= len(s.channels) {
		s.cursor = 0
	}
	if s.dwellIndex == idx {
		s.dwellIndex = -1
		s.state = StateScanning
	} else if s.dwellIndex > idx {
		s.dwellIndex--
	}
	if s.forcedDwellIndex == idx {
		s.forcedDwellIndex = -1
	} else if s.forcedDwellIndex > idx {
		s.forcedDwellIndex--
	}
	if s.visit != nil && s.visit.idx > idx {
		s.visit.idx--
	}
}

// channelTalkgroupID is the synthetic talkgroup ID the calls of the channel
// at idx carry: the channel's explicit TalkgroupID, else the positional
// 0x80000000|(PositionalIDOffset+idx). The grant builder and Snapshot both
// take it from here, so the status always names the ID a call on the channel
// really gets (#1479).
func (s *Scanner) channelTalkgroupID(ch Channel, idx int) uint32 {
	if ch.TalkgroupID != 0 {
		return ch.TalkgroupID
	}
	return uint32(0x80000000) | uint32(s.opts.PositionalIDOffset+idx)
}

// Snapshot returns a copy of the current scanner state for the
// REST cockpit / TUI panel.
func (s *Scanner) Snapshot() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	channels := make([]ChannelStatus, len(s.channels))
	for i, ch := range s.channels {
		channels[i] = ChannelStatus{
			Index:       i,
			TalkgroupID: s.channelTalkgroupID(ch, i),
			Label:       ch.Label,
			FrequencyHz: ch.FrequencyHz,
			Mode:        ch.Mode,
			Active:      i == s.dwellIndex,
			LockedOut:   s.lockedOut[i],
			LastBreakAt: s.lastBreakAt[i],
			Decoders:    ch.Decoders,
		}
		if ch.Mode == ModeAM {
			channels[i].SquelchCNDb = ch.SquelchCNDb
		} else {
			channels[i].SquelchDbFS = ch.SquelchDbFS
		}
		if i < len(s.levels) {
			if db, at, ok := s.levels[i].read(); ok {
				v := db
				if ch.Mode == ModeAM {
					channels[i].LevelCNDb = &v
				} else {
					channels[i].LevelDbFS = &v
				}
				channels[i].LevelAt = at
			}
		}
		if i < len(s.powerMeters) && s.powerMeters[i] != nil && s.powerMeters[i].noise != nil {
			if q, ok := s.powerMeters[i].noise.shownQuietingDb(); ok {
				channels[i].QuietingDb = &q
			}
		}
	}
	return Status{
		State:        s.state,
		Channels:     channels,
		CursorIndex:  s.cursor,
		DeviceSerial: s.opts.DeviceSerial,
	}
}

// shiftIndexSet rebuilds a set keyed by channel index after the
// removal of dropIdx. Entries above dropIdx shift down by one;
// the entry at dropIdx is dropped. Used to keep tempChannels and
// lockedOut consistent with the post-removal channels slice.
func shiftIndexSet(in map[int]bool, dropIdx int) map[int]bool {
	out := make(map[int]bool, len(in))
	for i := range in {
		switch {
		case i == dropIdx:
			// dropped
		case i > dropIdx:
			out[i-1] = true
		default:
			out[i] = true
		}
	}
	return out
}
