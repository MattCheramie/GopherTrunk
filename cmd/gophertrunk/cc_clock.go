package main

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
)

// The control channel carrier line (issue #1438).
//
// A voice call's diagnostic record says how far off frequency that call's
// carrier sat, but only once calls are being granted and their chains find
// a carrier. The control channel is the one signal an SDR receives all day,
// so its carrier is the earliest and steadiest reading of an SDR's clock:
// this watcher logs it for every locked control channel (the single-tuner
// decoder's and each wideband tap's) a few seconds into the lock and again
// when it moves, and hands it to the composer's clock watcher, which can
// then name an SDR whose clock is off before any call has been lost to it.

// controlCarrierPoll is how often the locked control channels are read.
const controlCarrierPoll = 5 * time.Second

// A lock's line is written on its second reading (the receiver's carrier
// loops have settled by then) and again when the offset has moved by
// controlCarrierMoveHz, or controlCarrierMovePPM of the channel frequency
// where that is more, no sooner than controlCarrierRelog after the last
// line, and only once two readings in a row agree on where it moved to: a
// receiver's estimate can jump for a block or two (the TETRA one by a
// quarter of the symbol rate, issue #815) while the carrier stays put, and
// one poll that caught such a jump is not news. One more line follows when
// the symbol timing has controlCarrierSymSpanS of unbroken lock behind it:
// a reading over the first few seconds is loose (the C4FM timing loop
// wanders by several ppm over 5 s on a weak signal), and the line prints
// each reading's own error estimate beside it. (It is also the span the
// clock watcher asks of a control channel before it judges an SDR on it.)
const (
	controlCarrierMoveHz   = 250.0
	controlCarrierMovePPM  = 0.5
	controlCarrierRelog    = time.Minute
	controlCarrierSymSpanS = 10.0
)

// controlCarrierReading is one locked control channel's carrier, as the
// decoder hosting it measured it.
type controlCarrierReading struct {
	// serial is the physical SDR the control channel is received on.
	serial string
	system string
	freqHz uint32
	// offsetHz is the carrier's offset from freqHz (positive: above).
	offsetHz float64
	// symPPM is the received symbol rate against the nominal one over
	// symSpanS seconds of lock, known to about symErrPPM (haveSym).
	symPPM, symSpanS, symErrPPM float64
	haveSym                     bool
	// wideband: the control channel is a tap on a wideband SDR, whose voice
	// taps share its reference. (A single-tuner control SDR has no voice
	// taps of its own to correct.) Its tap sits on the configured frequency
	// with nothing corrected ahead of the receiver, so offsetHz is the
	// whole error.
	wideband bool
}

type controlCarrierKey struct {
	serial, system string
	freqHz         uint32
}

type controlCarrierState struct {
	polls     int
	logged    bool
	loggedAt  time.Time
	loggedHz  float64
	loggedSym bool
	// movedHz is the last reading that sat away from loggedHz (haveMoved),
	// waiting for the next one to agree with it.
	movedHz   float64
	haveMoved bool
	seen      bool
}

// controlCarrierWatch turns the periodic readings into log lines and feeds
// the clock watcher.
type controlCarrierWatch struct {
	log *slog.Logger
	// ppm is the sdr.ppm configured for an SDR (ok false when unknown).
	ppm func(serial string) (int, bool)
	// note hands a settled reading to the composer's clock watcher (sym
	// nil when the symbol timing has not read); nil when the daemon has no
	// composer.
	note func(serial string, freqHz uint32, offsetHz float64, sym *composer.ControlSymbolTiming)
	// track hands the same settled reading to the clock-correction tracker,
	// whose estimate the SDR's wideband voice taps follow; nil in tests
	// that do not need it.
	track func(serial string, freqHz uint32, offsetHz float64, sym *composer.ControlSymbolTiming, now time.Time)
	locks map[controlCarrierKey]*controlCarrierState
}

// poll takes the readings of every control channel that is locked now.
func (w *controlCarrierWatch) poll(readings []controlCarrierReading, now time.Time) {
	if w.locks == nil {
		w.locks = map[controlCarrierKey]*controlCarrierState{}
	}
	for _, st := range w.locks {
		st.seen = false
	}
	for _, r := range readings {
		if r.freqHz == 0 || r.serial == "" || math.IsNaN(r.offsetHz) || math.IsInf(r.offsetHz, 0) {
			continue
		}
		key := controlCarrierKey{r.serial, r.system, r.freqHz}
		st := w.locks[key]
		if st == nil {
			st = &controlCarrierState{}
			w.locks[key] = st
		}
		st.seen = true
		st.polls++
		if st.polls < 2 {
			continue // the first reading can still be the loops pulling in
		}
		if w.note != nil || w.track != nil {
			var sym *composer.ControlSymbolTiming
			if r.haveSym {
				sym = &composer.ControlSymbolTiming{PPM: r.symPPM, SpanSeconds: r.symSpanS, ErrPPM: r.symErrPPM}
			}
			// The tracker first, so a warning the reading raises can say
			// that the SDR's taps already follow the error.
			if w.track != nil && r.wideband {
				w.track(r.serial, r.freqHz, r.offsetHz, sym, now)
			}
			if w.note != nil {
				w.note(r.serial, r.freqHz, r.offsetHz, sym)
			}
		}
		moveBy := math.Max(controlCarrierMoveHz, controlCarrierMovePPM*float64(r.freqHz)/1e6)
		moved := false
		if st.logged && math.Abs(r.offsetHz-st.loggedHz) >= moveBy {
			moved = st.haveMoved && math.Abs(r.offsetHz-st.movedHz) < moveBy
			st.movedHz, st.haveMoved = r.offsetHz, true
		} else {
			st.haveMoved = false
		}
		symSettled := r.haveSym && r.symSpanS >= controlCarrierSymSpanS
		switch {
		case !st.logged:
		case symSettled && !st.loggedSym:
		case moved && now.Sub(st.loggedAt) >= controlCarrierRelog:
		default:
			continue
		}
		st.logged, st.loggedAt, st.loggedHz, st.loggedSym = true, now, r.offsetHz, st.loggedSym || symSettled
		st.haveMoved = false
		attrs := []any{
			"sdr", r.serial,
			"system", r.system,
			"freq_hz", r.freqHz,
			"carrier_offset_hz", int(math.Round(r.offsetHz)),
			"carrier_offset_ppm", math.Round(r.offsetHz/float64(r.freqHz)*1e8) / 100,
		}
		if r.haveSym {
			attrs = append(attrs,
				"symbol_timing_ppm", math.Round(r.symPPM*100)/100,
				"symbol_timing_err_ppm", math.Round(r.symErrPPM*100)/100,
				"symbol_timing_span_s", math.Round(r.symSpanS*10)/10)
		}
		if w.ppm != nil {
			if ppm, ok := w.ppm(r.serial); ok {
				attrs = append(attrs, "ppm_configured", ppm)
			}
		}
		w.log.Info("control channel carrier: how far the locked control channel sits from its configured frequency as this SDR receives it "+
			"(an SDR whose clock is off shows the same ppm in symbol_timing_ppm; a wrong frequency shows it in the carrier alone)", attrs...)
	}
	for key, st := range w.locks {
		if !st.seen {
			delete(w.locks, key) // the lock ended: the next one is reported afresh
		}
	}
}

// controlCarrierReadings collects the carrier of every control channel
// that is locked now: the single-tuner decoder's, and each decoding
// wideband channel whose receiver measures one.
func (d *Daemon) controlCarrierReadings() []controlCarrierReading {
	var out []controlCarrierReading
	d.mu.Lock()
	dec, serial := d.ccDecoder, d.controlSerial
	d.mu.Unlock()
	if dec != nil && serial != "" {
		if cc, ok := dec.ControlCarrier(); ok {
			out = append(out, controlCarrierReading{serial: serial, system: cc.System, freqHz: cc.FrequencyHz,
				offsetHz: cc.OffsetHz, symPPM: cc.SymbolTimingPPM, symSpanS: cc.SymbolTimingSpanS,
				symErrPPM: cc.SymbolTimingErrPPM, haveSym: cc.HaveSymbolTiming})
		}
	}
	for _, e := range d.widebandT2 {
		if e == nil {
			continue
		}
		for _, h := range e.ChannelHealth() {
			if !h.Decoding || !h.HasCarrier {
				continue
			}
			out = append(out, controlCarrierReading{serial: h.Serial, system: h.System, freqHz: h.FreqHz,
				offsetHz: h.CarrierOffsetHz, symPPM: h.SymbolTimingPPM, symSpanS: h.SymbolTimingSpanS,
				symErrPPM: h.SymbolTimingErrPPM, haveSym: h.HasSymbolTiming, wideband: true})
		}
	}
	return out
}

// runControlCarrierWatch polls the locked control channels until ctx ends.
func (d *Daemon) runControlCarrierWatch(ctx context.Context) error {
	w := &controlCarrierWatch{log: d.log, ppm: d.sdrPPM, track: d.clockCorr.NoteControl}
	if d.composer != nil {
		w.note = d.composer.NoteControlCarrier
	}
	t := time.NewTicker(controlCarrierPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-t.C:
			w.poll(d.controlCarrierReadings(), now)
		}
	}
}

// clockCorrectionOn reports whether sdr.clock_correction is on: unless it is
// set false.
func clockCorrectionOn(cfg config.Config) bool {
	return cfg.SDR.ClockCorrection == nil || *cfg.SDR.ClockCorrection
}

// newClockCorrection builds the daemon's clock-correction tracker, switched
// as the config says.
func newClockCorrection(cfg config.Config, log *slog.Logger) *composer.ClockCorrection {
	c := composer.NewClockCorrection(log)
	c.SetEnabled(clockCorrectionOn(cfg))
	return c
}

// clockErrorOf returns the source a wideband SDR's taps ask for that SDR's
// established clock error (wbvoice.Options.ClockErrorPPM).
func (d *Daemon) clockErrorOf(serial string) func() (float64, bool) {
	return func() (float64, bool) { return d.clockCorr.PPM(serial) }
}
