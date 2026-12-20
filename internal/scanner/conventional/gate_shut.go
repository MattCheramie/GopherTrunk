package conventional

import (
	"math"
	"time"
)

// A digital channel that hears a signal and never opens (#1261).
//
// A p25 / dmr / ysf / nxdn / dstar / dpmr scan-list channel opens on its mode's
// evidence, not on a carrier. The #1261 reporter keyed a System Fusion radio
// beside a `ysf` channel and the log said nothing at all: no "call gate
// opened", and no line saying a signal had been there. Their capture then
// showed the slice rising 19 dB, flat, with no YSF carrier in it, which the
// live run could have pointed at. So a channel whose squelch has held open
// for gateShutNoteAfter of signal while its gate stayed shut says so, at
// most once per channel every gateShutNoteEvery.

const (
	// gateShutNoteAfter is the signal time, summed over scan windows, that
	// a channel's squelch must hold open with its gate shut before the
	// note is logged: long enough that a gate still acquiring a real call
	// (the slowest, NXDN48, measured 770 ms) has had its chance.
	gateShutNoteAfter = 2 * time.Second
	// gateShutNoteEvery rate-limits the note per channel. A DMR repeater
	// that sits keyed with its idle beacon reads this way for good.
	gateShutNoteEvery = 10 * time.Minute
)

// gateDescriber is implemented by a call gate that can name the evidence it
// opens on, for the note. It is separate from callGate on purpose: a gate
// without it must stay a gate (the scanner type-asserts callGate, so a
// method added there silently turns a gate that lacks it into a plain tone
// detector).
type gateDescriber interface {
	gateWants() string
}

// Every production gate names its evidence.
var (
	_ gateDescriber = (*DMRCallDetector)(nil)
	_ gateDescriber = (*YSFCallDetector)(nil)
	_ gateDescriber = (*NXDNCallDetector)(nil)
	_ gateDescriber = (*DStarCallDetector)(nil)
	_ gateDescriber = (*DPMRCallDetector)(nil)
	_ gateDescriber = (*NACDetector)(nil)
	_ callGate      = (*DMRCallDetector)(nil)
	_ callGate      = (*YSFCallDetector)(nil)
	_ callGate      = (*NXDNCallDetector)(nil)
	_ callGate      = (*DStarCallDetector)(nil)
	_ callGate      = (*DPMRCallDetector)(nil)
	_ callGate      = (*NACDetector)(nil)
)

// gateWants names what a gate waits for: its own description, or its name.
func gateWants(gate callGate) string {
	if d, ok := gate.(gateDescriber); ok {
		return d.gateWants()
	}
	return gate.gateName() + " signal"
}

// gateShutTally is one channel's signal time with the gate shut since the
// gate last opened, and when the note was last logged.
type gateShutTally struct {
	signal   time.Duration
	lastNote time.Time
}

// noteGateShut adds samples of signal that held the channel's squelch open
// while its call gate stayed shut, and logs the note once enough has
// accumulated. Scan goroutine only.
func (s *Scanner) noteGateShut(ch Channel, gate callGate, samples int, levelDb float64) {
	if s.opts.SampleRateHz <= 0 {
		return
	}
	if s.gateShut == nil {
		s.gateShut = make(map[uint32]*gateShutTally)
	}
	t := s.gateShut[ch.FrequencyHz]
	if t == nil {
		t = &gateShutTally{}
		s.gateShut[ch.FrequencyHz] = t
	}
	t.signal += time.Duration(float64(samples) / s.opts.SampleRateHz * float64(time.Second))
	if t.signal < gateShutNoteAfter {
		return
	}
	now := s.opts.Now()
	if !t.lastNote.IsZero() && now.Sub(t.lastNote) < gateShutNoteEvery {
		return
	}
	s.log.Info("conv: a signal held this channel above squelch with no "+gateWants(gate)+" heard, so its call gate stayed shut and nothing was recorded. "+
		"A transmitter in another mode (analog FM, another digital mode, or a mode of this one GopherTrunk does not decode), a transmitter on a nearby frequency, "+
		"or a front end the transmitter is overloading reads this way; `gophertrunk capture` of the channel shows which. issue #1261",
		"freq_hz", ch.FrequencyHz, "label", ch.Label, "gate", gate.gateName(),
		"signal_s", math.Round(t.signal.Seconds()*10)/10, "level_dbfs", roundTenth(levelDb))
	t.lastNote = now
	t.signal = 0
}

// gateOpened clears a channel's tally: its gate heard its mode.
func (s *Scanner) gateOpened(ch Channel) {
	if t := s.gateShut[ch.FrequencyHz]; t != nil {
		t.signal = 0
	}
}
