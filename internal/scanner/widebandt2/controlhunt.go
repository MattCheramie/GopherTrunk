package widebandt2

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The wideband control hunt (#1412): ONE retunable control tap walks a
// system's candidate control channels, as a role: control SDR's hunter does,
// instead of one fixed tap per candidate. A site that rotates its control
// channel among N frequencies used to need N taps running all the time to
// listen to the one that is live; the reporter's 4-vCPU host dropped samples
// with 11 of them. Voice taps keep running on the same stream.
//
// The state machine runs on the pump goroutine and in SIGNAL time (input
// samples processed), never wall time, so a starved host cannot dwell short
// and a fast replay cannot dwell long. Lock and loss are both judged on
// decode evidence — the channel's own CRC-valid frame counter — because
// nothing in the wideband engine ever declares a P25 control channel lost
// (p25phase1.ControlChannel.MarkLost has no caller there): a hunt that
// parked until a cc.lost event would stay on a rotated-away carrier forever.

const (
	// defaultControlHuntDwell is how long a candidate is tried before the
	// tap moves on: the cchunt default dwell plus room for a weak carrier's
	// receiver to pull in.
	defaultControlHuntDwell = 5 * time.Second
	// defaultControlHuntLoss is how long a parked control channel may go
	// without one CRC-valid frame before the hunt declares it lost. A P25
	// control channel sends several TSBKs / MAC PDUs a second, so 10 s of
	// none is a dead or rotated carrier, not a fade.
	defaultControlHuntLoss = 10 * time.Second
	// controlHuntLockFrames is how many CRC-valid frames on a candidate
	// park the hunt there. Two, not one: a CRC-16 passes noise rarely but
	// not never, and the tap would otherwise park on one lucky frame and
	// burn a whole loss timeout before moving on.
	controlHuntLockFrames = 2
)

// ControlHuntState is the hunt's state, as the API reports it.
type ControlHuntState string

const (
	ControlHuntHunting ControlHuntState = "hunting"
	ControlHuntLocked  ControlHuntState = "locked"
)

// ControlHuntStatus is a snapshot of a hunt, safe to read from any goroutine.
type ControlHuntStatus struct {
	System string `json:"system"`
	// CandidateHz is the frequency the control tap is on now; LockedHz is
	// that frequency while State is "locked", else 0.
	CandidateHz uint32           `json:"candidate_hz"`
	LockedHz    uint32           `json:"locked_hz,omitempty"`
	State       ControlHuntState `json:"state"`
	Candidates  []uint32         `json:"candidates"`
	// Retunes counts tap moves; Losses counts locks the hunt gave up.
	Retunes uint64 `json:"retunes"`
	Losses  uint64 `json:"losses"`
}

type controlHunt struct {
	sys        trunking.System
	candidates []uint32
	tapIndex   int // the control tap's index in the DDC bank and e.channels
	dwellIn    uint64
	lossIn     uint64

	// Pump-owned.
	idx          int
	state        ControlHuntState
	samplesHere  uint64 // input samples since the tap moved here
	samplesQuiet uint64 // input samples since the last decoded frame
	baseDecoded  uint64 // the channel's decoded count when the tap moved here
	lastDecoded  uint64

	mu     sync.Mutex
	status ControlHuntStatus
}

func (h *controlHunt) publish() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.status.CandidateHz = h.candidates[h.idx]
	h.status.State = h.state
	h.status.LockedHz = 0
	if h.state == ControlHuntLocked {
		h.status.LockedHz = h.candidates[h.idx]
	}
}

// ControlHunt reports the engine's first control hunt; ok is false when the
// engine has none. Kept for the single-hunt API and older callers.
func (e *Engine) ControlHunt() (ControlHuntStatus, bool) {
	if len(e.hunts) == 0 {
		return ControlHuntStatus{}, false
	}
	return e.hunts[0].snapshot(), true
}

// ControlHunts reports every control hunt on the engine, in tap order.
func (e *Engine) ControlHunts() []ControlHuntStatus {
	out := make([]ControlHuntStatus, 0, len(e.hunts))
	for _, h := range e.hunts {
		out = append(out, h.snapshot())
	}
	return out
}

func (h *controlHunt) snapshot() ControlHuntStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.status
	st.Candidates = append([]uint32(nil), h.status.Candidates...)
	return st
}

// controlHuntSpecs normalizes the legacy single-hunt options and the
// multi-hunt list into one slice. The two forms are mutually exclusive.
func controlHuntSpecs(opts Options) ([]ControlHuntSpec, error) {
	if len(opts.ControlHunts) > 0 {
		if opts.ControlHunt || opts.ControlHuntSystem != "" || opts.ControlHuntDwell != 0 {
			return nil, errors.New("widebandt2: ControlHunts and ControlHunt/ControlHuntSystem/ControlHuntDwell are mutually exclusive")
		}
		return append([]ControlHuntSpec(nil), opts.ControlHunts...), nil
	}
	if opts.ControlHunt {
		return []ControlHuntSpec{{System: opts.ControlHuntSystem, Dwell: opts.ControlHuntDwell}}, nil
	}
	return nil, nil
}

// controlHuntSystem resolves and checks one hunted system for New.
func controlHuntSystem(name string, opts Options, systemsByName map[string]trunking.System) (trunking.System, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		if len(opts.Systems) != 1 {
			return trunking.System{}, errors.New("widebandt2: control hunt needs ControlHuntSystem when the engine has more than one system")
		}
		name = opts.Systems[0].Name
	}
	sys, ok := systemsByName[name]
	if !ok {
		return trunking.System{}, fmt.Errorf("widebandt2: control hunt system %q is not in the systems table", name)
	}
	switch sys.Protocol {
	case trunking.ProtocolP25, trunking.ProtocolP25Phase2:
	default:
		return trunking.System{}, fmt.Errorf("widebandt2: control hunt supports P25 Phase 1 / Phase 2 systems, not %s (%q)", sys.Protocol, name)
	}
	if len(sys.ControlChannels) == 0 {
		return trunking.System{}, fmt.Errorf("widebandt2: control hunt system %q has no control_channels", name)
	}
	for _, ch := range opts.Channels {
		if !ch.Conventional && ch.SystemName == name {
			return trunking.System{}, fmt.Errorf("widebandt2: control hunt system %q also has a fixed channel at %d Hz; the hunt owns that system's control channels", name, ch.FrequencyHz)
		}
	}
	return sys, nil
}

// controlHuntDurations converts one hunt's dwell / loss timeouts to input
// samples at the engine's rate. A zero per-hunt dwell falls back to the
// device default, then the engine default.
func controlHuntDurations(opts Options, dwell time.Duration) (dwellIn, lossIn uint64) {
	if dwell <= 0 {
		dwell = opts.ControlHuntDwell
	}
	if dwell <= 0 {
		dwell = defaultControlHuntDwell
	}
	loss := opts.ControlHuntLossTimeout
	if loss <= 0 {
		loss = defaultControlHuntLoss
	}
	toSamples := func(d time.Duration) uint64 {
		return uint64(math.Ceil(d.Seconds() * float64(opts.SampleRateHz)))
	}
	return toSamples(dwell), toSamples(loss)
}

// stepControlHunts advances every hunt by n input samples, after the bank has
// processed them. Pump goroutine only.
func (e *Engine) stepControlHunts(n int) {
	for _, h := range e.hunts {
		e.stepControlHunt(h, n)
	}
}

// stepControlHunt advances one hunt by n input samples.
func (e *Engine) stepControlHunt(h *controlHunt, n int) {
	if h == nil {
		return
	}
	ec := e.channels[h.tapIndex]
	decoded := uint64(0)
	if ec.decoded != nil {
		decoded = ec.decoded()
	}
	h.samplesHere += uint64(n)
	if decoded != h.lastDecoded {
		h.lastDecoded = decoded
		h.samplesQuiet = 0
	} else {
		h.samplesQuiet += uint64(n)
	}

	switch h.state {
	case ControlHuntHunting:
		if decoded-h.baseDecoded >= controlHuntLockFrames {
			h.state = ControlHuntLocked
			h.publish()
			e.log.Info("widebandt2: control hunt locked",
				"system", h.sys.Name, "freq_hz", ec.freqHz, "serial", e.serial,
				"after_s", fmt.Sprintf("%.1f", float64(h.samplesHere)/float64(e.sampleRate)))
			return
		}
		if h.samplesHere >= h.dwellIn {
			// The state machine may have locked on the carrier's sync and
			// NAC without the hunt seeing CRC-valid frames yet; leaving
			// closes that lock so a cc.locked is never left dangling.
			markLost(ec)
			e.retuneControlHunt(h, (h.idx+1)%len(h.candidates))
		}
	case ControlHuntLocked:
		if h.samplesQuiet >= h.lossIn {
			h.mu.Lock()
			h.status.Losses++
			h.mu.Unlock()
			e.log.Warn("widebandt2: control hunt lost the control channel (no decoded frame); hunting the next candidate",
				"system", h.sys.Name, "freq_hz", ec.freqHz, "serial", e.serial,
				"silent_s", fmt.Sprintf("%.1f", float64(h.samplesQuiet)/float64(e.sampleRate)))
			markLost(ec) // cc.lost for the old frequency, while it is still its CC
			e.retuneControlHunt(h, (h.idx+1)%len(h.candidates))
		}
	}
}

// retuneControlHunt moves the control tap to candidate i: the tap moves (a
// DDC tap's NCO at once; an overlap-save tap at the bank's next block, which
// is the next Process call either way), and the channel's receiver and control-channel state machine are
// rebuilt for the new frequency, exactly as a fixed tap there would have been
// built. Rebuilding rather than resetting means no frame state, symbol timing,
// NAC or band plan from the previous carrier can leak into the next, and every
// event the new state machine publishes (cc.locked, grants) names the right
// frequency. Pump goroutine only.
func (e *Engine) retuneControlHunt(h *controlHunt, i int) {
	ec := e.channels[h.tapIndex]
	freq := h.candidates[i]
	rb, ok := e.bank.(retunableBank)
	if !ok {
		// New admits a hunt only on a retunable bank; this cannot happen.
		e.log.Error("widebandt2: control hunt needs a tuner strategy that can retune a tap (ddc or ols)", "serial", e.serial)
		return
	}
	offset := float64(freq) - float64(e.centerHz)
	if err := rb.RetuneTap(h.tapIndex, offset); err != nil {
		// Out of band was rejected in New for every candidate; log and stay.
		e.log.Error("widebandt2: control hunt retune failed",
			"system", h.sys.Name, "freq_hz", freq, "offset_hz", offset, "serial", e.serial, "err", err)
		return
	}
	fresh, err := buildChannel(h.sys, ChannelConfig{FrequencyHz: freq, SystemName: h.sys.Name},
		ec.rateHz, e.bus, e.log, e.nowOpt)
	if err != nil {
		e.log.Error("widebandt2: control hunt could not build the channel",
			"system", h.sys.Name, "freq_hz", freq, "serial", e.serial, "err", err)
		return
	}
	fresh.sysProto = ec.sysProto
	fresh.rateHz = ec.rateHz
	fresh.fan = ec.fan

	// API readers (ChannelHealth, Channels, ...) read the channel under
	// these locks; the pump, which also reads it, is this goroutine.
	e.chanMu.Lock()
	e.health.mu.Lock()
	*ec = *fresh
	if h.tapIndex < len(e.health.states) {
		e.health.states[h.tapIndex] = channelHealthState{}
	}
	e.health.mu.Unlock()
	e.chanMu.Unlock()

	h.idx = i
	h.state = ControlHuntHunting
	h.samplesHere = 0
	h.samplesQuiet = 0
	h.baseDecoded = 0
	h.lastDecoded = 0
	h.mu.Lock()
	h.status.Retunes++
	h.mu.Unlock()
	h.publish()
	e.log.Info("widebandt2: control hunt tuned",
		"system", h.sys.Name, "freq_hz", freq, "candidate", i+1, "of", len(h.candidates), "serial", e.serial)
}

func dwellOf(opts Options, dwell time.Duration) time.Duration {
	if dwell > 0 {
		return dwell
	}
	if opts.ControlHuntDwell > 0 {
		return opts.ControlHuntDwell
	}
	return defaultControlHuntDwell
}

// markLost ends the channel state machine's lock, if it has one, so it
// publishes cc.lost for its frequency before the hunt rebuilds it for the
// next. Both P25 control channels make MarkLost a no-op when not locked.
func markLost(ec *engineChannel) {
	if ml, ok := ec.processor.(interface{ MarkLost() }); ok {
		ml.MarkLost()
	}
}
