package main

import (
	"fmt"
	"log/slog"

	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/wbvoice"
)

// engineSharedTaps adapts a widebandt2.Engine to wbvoice.SharedTapProvider
// (wbvoice does not import widebandt2).
type engineSharedTaps struct{ eng *widebandt2.Engine }

func (p engineSharedTaps) SharedTapRateHz(outRateHz float64) (float64, error) {
	return p.eng.SharedTapRateHz(outRateHz)
}

func (p engineSharedTaps) OpenSharedTap(offsetHz, outRateHz float64) (wbvoice.SharedTap, error) {
	t, err := p.eng.OpenSharedTap(offsetHz, outRateHz)
	if err != nil {
		return nil, err // not a typed nil inside the interface
	}
	return t, nil
}

// warnOLSFallback surfaces, as a startup warning, a wideband device that asked
// for tuner_strategy ols and got the DDC because its rates do not fit the
// overlap-save block geometry (the engine already logged why).
func (d *Daemon) warnOLSFallback(serial, requested string, rate uint32, eng *widebandt2.Engine) {
	if requested != "ols" || eng == nil || eng.SharedTapsAvailable() {
		return
	}
	d.addWarning(fmt.Sprintf("sdr.devices %q: tuner_strategy ols does not fit sample_rate %d (sample_rate/40 must be a whole number with only factors 2, 3 and 5); using ddc", serial, rate))
}

// noteWidebandTap records a virtual tuner under the wideband SDR it reads.
func (d *Daemon) noteWidebandTap(serial string, vt *wbvoice.VirtualTuner) {
	if d.wbTapsBySerial == nil {
		d.wbTapsBySerial = make(map[string][]*wbvoice.VirtualTuner)
	}
	d.wbTapsBySerial[serial] = append(d.wbTapsBySerial[serial], vt)
}

// bindWidebandSharedTaps points the SDR's virtual tuners (voice and
// signalling taps) at the engine's own bank when, and only when, the engine
// runs the overlap-save bank: then each call costs one small inverse FFT per
// block on the engine's bank instead of a DDC over the raw wideband stream.
// The tuners are built before the engine (the voice pool needs them first),
// so this runs right after the engine is built, before anything runs. The
// engine object lives as long as the daemon (an IQ stream death restarts
// its Run on the same bank; SDR settings are not hot-reloaded), so the
// binding never has to move.
func (d *Daemon) bindWidebandSharedTaps(serial string, eng *widebandt2.Engine, log *slog.Logger) {
	if eng == nil || !eng.SharedTapsAvailable() {
		return
	}
	taps := d.wbTapsBySerial[serial]
	if len(taps) == 0 {
		return
	}
	p := engineSharedTaps{eng: eng}
	bound := 0
	for _, vt := range taps {
		if err := vt.SetSharedTaps(p); err != nil {
			log.Warn("daemon: wideband: virtual tap keeps its own DDC; the overlap-save bank cannot serve it",
				"serial", serial, "tap_serial", vt.Serial(), "err", err)
			continue
		}
		bound++
	}
	if bound == 0 {
		return
	}
	// Design the 48 kHz mask now, once, instead of inside the first call's
	// StreamIQ: on an engine with no 48 kHz channel of its own (voice only,
	// a group member, TETRA only) that call would spend tens to hundreds of
	// milliseconds on it before its first sample.
	if err := eng.PrepareSharedTaps(wbvoice.NarrowbandRateHz); err != nil {
		log.Warn("daemon: wideband: could not prepare the shared voice tap filter; the first call designs it",
			"serial", serial, "err", err)
	}
	log.Info("daemon: wideband: virtual taps read the engine's overlap-save bank (shared taps)",
		"serial", serial, "taps", bound)
}
