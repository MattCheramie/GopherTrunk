package composer

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/metrics"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// boundaryTracker is the protocol-agnostic recording-boundary controller
// shared by every voice chain (FM, DMR, P25 Phase 1 / 2, TETRA). It
// centralises the universal call-boundary behaviour so hangtime +
// split/conversation grouping work identically across protocols:
//
//   - Hangtime end-of-call: once voice has been decoding, the call is
//     ended VoiceHangtime after the last decoded voice frame, instead of
//     waiting out the engine's much longer call-timeout watchdog. This
//     keeps recordings tightly bounded to the actual transmission. It
//     controls teardown timing only — for digital protocols the audio is
//     exactly the decoded voice frames, so hangtime never extends a
//     recording's length.
//   - Talkgroup gating (digital protocols that decode an in-band TG):
//     audio whose talkgroup differs from the granted talkgroup is not
//     written, and a sustained foreign talkgroup ends the call — fixing
//     the shared-frequency case where two virtual tuners decode the same
//     IQ and one call would otherwise append the other talkgroup's audio.
//   - Per-transmission splitting: at an end-of-transmission boundary
//     (a P25 terminator, a DMR voice terminator, an FM squelch gap, …)
//     the recorder rolls to a fresh file when split mode is on.
//
// A chain feeds the tracker two facts — onVoice(tg) per decoded voice
// frame and onTransmissionEnd() at an over boundary — and runs run(ctx)
// in a goroutine. Everything else (Touch throttling, EndCall, segment
// publishing) is handled here so the chains stay thin and uniform.
//
// Concurrency: onVoice / onTransmissionEnd are called from the single
// chain goroutine; run executes in its own goroutine and only reads the
// atomics. The mutable match/segment bookkeeping is touched only by the
// chain goroutine. (For the shared TETRA same-carrier demux the "chain
// goroutine" for onVoice is the owner's single vocoder worker, while the
// demux goroutine calls observe(); the two touch disjoint non-atomic field
// sets — onVoice: lastMatch/foreignRun/voiceSinceRoll; observe: sumSq/nSamp —
// so they do not race. See tetraSlotOwner.)
type boundaryTracker struct {
	c              *Composer
	serial         string
	grantTG        uint32
	patches        map[uint32]bool
	hangtime       time.Duration
	startNano      int64         // unixnano the tracker (≈ the call) started
	noVoiceTimeout time.Duration // teardown window when NO voice ever decodes

	lastVoiceNano atomic.Int64 // unixnano of the last MATCHING voice frame
	sawVoice      atomic.Bool

	// Chain-goroutine-only state.
	lastMatch      bool   // most recent talkgroup-match decision (LDU2 etc. inherit it)
	foreignRun     int    // consecutive frames carrying the SAME foreign talkgroup
	lastForeignTG  uint32 // the foreign talkgroup foreignRun is counting
	voiceSinceRoll bool   // wrote audio since the last segment roll / start
	lastTouchNano  int64
	endOnce        sync.Once

	// Signal-level meter. sumSq / nSamp accumulate the call's received
	// channel power and are touched only by the single chain goroutine
	// (observe). meanDbFSBits / haveSignal are the cross-goroutine
	// snapshot end() reads, so they are atomics. See observe / signalDbFS.
	sumSq        float64
	nSamp        uint64
	meanDbFSBits atomic.Uint64
	haveSignal   atomic.Bool

	// Demod-quality accumulator (per-call SNR/EVM). Populated ONLY when the
	// chain installs the receiver's soft/symbol taps — currently just P25
	// Phase 1 — via observeSoft / observeSymbols; other protocols never call
	// them, so their metrics stay unmeasured (nil in the call record). The
	// taps write on the chain goroutine while end() reads on the bt.run
	// goroutine, so the bounded buffers are guarded by demodMu. See
	// demodMetrics for the estimator choice.
	demodMu sync.Mutex
	softBuf []float32   // C4FM 4-level soft symbols (FM-discriminator path)
	symBuf  []complex64 // CQPSK / linear constellation points
	// softPend / symPend hold the symbols received since the last decoded
	// voice frame or transmission end; demodOpen is true from a
	// transmission's first decoded voice frame to its end. Symbols reach
	// softBuf / symBuf only when a later decoded voice frame (or the
	// transmission's terminator) shows they were the transmission's, so the
	// figure is measured on the carrier and never on the empty channel
	// before the key-up or after the unkey. See demodVoice.
	softPend  []float32
	symPend   []complex64
	demodOpen bool

	// diag is the call's voice diagnostic record, nil unless
	// log.voice_diagnostics was on when the call started (issue #1438).
	// The tracker feeds it the IQ the chain was handed (observe), when voice
	// was decoded (onVoice), and why the chain ended the call (end); the
	// chain adds its decode counters through recordDecode.
	diag *callDiag

	// carrier puts a measured carrier offset in context (grant frequency,
	// physical SDR, its configured ppm); reading holds the chain's latest
	// measurement (noteCarrierOffset), read by run's no-voice line and,
	// through the chain, by the SDR clock-error warning. Issue #1438.
	carrier callCarrier
	reading *carrierReading
	// iqLost reads the IQ chunks the call's stream has lost so far (the
	// chain's own loss reader); nil when the source cannot say.
	iqLost func() uint64
	// iq is the chain's count of IQ samples received, read by handleEnd
	// for the no-IQ warning; nil when the chain has none.
	iq *iqSeen
}

// Demod-metric accumulation bounds, mirroring internal/siglab so a per-call
// figure agrees with the `replay -diag` line an operator would compare against.
const (
	// demodWarmupSkip drops the receiver's sync/AGC/timing warm-up symbols,
	// whose EVM is transient and unrepresentative of the settled decode.
	demodWarmupSkip = 256
	// demodMinSymbols is the minimum settled (post-warmup) symbol count before
	// a stable EVM/SNR is reported; a shorter blip reports NULL rather than a
	// noisy figure (mirrors how signal_dbfs is nil when unmeasured).
	demodMinSymbols = 64
	// demodMaxSymbols bounds the per-call buffer past the warm-up prefix —
	// enough for a stable RMS EVM without holding a whole 30 s call in memory.
	demodMaxSymbols = 8192
	// demodSNRCapDB is the finite ceiling for a (near) noise-free residual,
	// mirroring siglab's demodSNRCapDB so a capped value is JSON-marshalable.
	demodSNRCapDB = 99.0
)

// foreignRunToEnd is how many consecutive frames carrying the SAME known
// foreign talkgroup end the call. A couple of frames debounces a single
// mis-decoded Link Control word without letting a real foreign
// transmission append more than ~one LDU of audio (which is gated out
// anyway). Requiring the same value across the run guards against a
// one-off RS-aliased mis-decode (a garbage-but-valid LC) ending a call.
const foreignRunToEnd = 2

// noVoiceStartupFactor sets the no-initial-voice teardown window as a
// multiple of the hangtime gap tolerance: a call that has NEVER decoded a
// matching voice frame is ended this-many hangtimes after it started,
// rather than holding the voice tap for the engine's much longer
// call-timeout watchdog (the "hanging silent call").
//
// A live P25 voice channel delivers LDUs continuously the instant the
// transmitter keys — even a keyed-but-silent PTT sends silence-coded IMBE
// frames, which still drive onVoice — so producing nothing at all for two
// full hangtimes means the carrier was already gone (a stale / late CC
// grant), or we are mis-tuned / wrong-demod / under-gained on it. Either
// way the right move is to free the tap promptly, not sit idle for 30 s;
// if voice does resume the CC re-announces the grant and a fresh call
// starts. Two hangtimes leaves ample margin for normal sync acquisition
// (the first LDU on a healthy call lands well inside one hangtime).
const noVoiceStartupFactor = 2

func (c *Composer) newBoundaryTracker(serial string, grantTG uint32, patched []uint32) *boundaryTracker {
	var patches map[uint32]bool
	if len(patched) > 0 {
		patches = make(map[uint32]bool, len(patched))
		for _, p := range patched {
			patches[p] = true
		}
	}
	var carrier callCarrier
	var reading *carrierReading
	var iqLost func() uint64
	var iq *iqSeen
	c.mu.Lock()
	if ch := c.chains[serial]; ch != nil {
		carrier, reading, iqLost, iq = ch.carrier, ch.reading, ch.lost, ch.iq
	}
	c.mu.Unlock()
	if reading == nil {
		reading = &carrierReading{}
	}
	return &boundaryTracker{
		c:              c,
		serial:         serial,
		grantTG:        grantTG,
		patches:        patches,
		hangtime:       c.hangtime,
		startNano:      time.Now().UnixNano(),
		noVoiceTimeout: c.hangtime * noVoiceStartupFactor,
		lastMatch:      true, // write optimistically until a talkgroup proves foreign
		diag:           c.callDiagFor(serial),
		carrier:        carrier,
		reading:        reading,
		iqLost:         iqLost,
		iq:             iq,
	}
}

// recordDecode hands the call's diagnostic record the chain's end-of-call
// counters, as the key/value pairs of its summary line. A no-op when
// diagnostics are off.
func (bt *boundaryTracker) recordDecode(attrs []any) {
	bt.diag.setDecode(attrs)
}

// onVoice records one decoded voice frame and returns whether its audio
// should be written. tg is the in-band talkgroup the frame belongs to,
// or 0 when this frame carries no talkgroup (P25 LDU2, FM, protocols
// without per-frame TG) — in which case the previous match decision is
// inherited. When the grant has no talkgroup (grantTG == 0) gating is
// disabled and everything matches.
func (bt *boundaryTracker) onVoice(tg uint32) bool {
	if bt.grantTG == 0 {
		bt.lastMatch = true
	} else if tg != 0 {
		bt.lastMatch = tg == bt.grantTG || bt.patches[tg]
		if bt.lastMatch {
			bt.foreignRun = 0
		} else {
			// Only count a sustained run of the SAME foreign talkgroup;
			// a different value restarts the debounce so a lone mis-decode
			// can't tip the count over the edge.
			if tg != bt.lastForeignTG {
				bt.lastForeignTG = tg
				bt.foreignRun = 0
			}
			bt.foreignRun++
			if bt.foreignRun >= foreignRunToEnd {
				// A different talkgroup has taken this (shared) frequency;
				// our call is over. The engine will start the other
				// talkgroup's call on its own tuner.
				bt.end(trunking.EndReasonNormal, voiceDiagEndedByForeignTG)
			}
		}
	}
	if bt.lastMatch {
		now := time.Now()
		bt.lastVoiceNano.Store(now.UnixNano())
		bt.sawVoice.Store(true)
		bt.voiceSinceRoll = true
		bt.diag.noteVoice(now)
	}
	bt.demodVoice(bt.lastMatch)
	return bt.lastMatch
}

// onTransmissionEnd marks an end-of-transmission boundary. In split
// (per-transmission) mode it rolls the recording to a fresh file via a
// KindCallSegment event — but only when audio was written since the last
// roll, so a run of terminators / idle frames doesn't spawn empty files.
func (bt *boundaryTracker) onTransmissionEnd() {
	bt.demodTransmissionEnd()
	if !bt.c.splitTx || !bt.voiceSinceRoll {
		return
	}
	bt.voiceSinceRoll = false
	bt.c.bus.Publish(events.Event{
		Kind: events.KindCallSegment,
		Payload: trunking.CallSegment{
			DeviceSerial: bt.serial,
			At:           time.Now(),
		},
	})
}

// demodPendingMax bounds the symbols held back while no voice frame decodes:
// four LDUs (720 ms). A transmission that goes that long without one has
// faded or ended without a terminator, so the symbols held are dropped and
// measuring waits for the next decoded voice frame.
const demodPendingMax = 4 * 864

// demodVoice is the per-call EVM/SNR window's half of onVoice. A voice chain
// starts at the grant, before the transmitter keys up, and outlives it by the
// hangtime, so the receiver's first symbols are often the empty channel. The
// window used to take the call's first symbols whatever they were, and a call
// whose grant came a second before the key-up was measured mostly on noise.
// Now symbols count only between decoded voice frames of the call's own
// talkgroup: the first decoded frame of a transmission opens the window and
// drops what came before it (the empty channel, and the frame's own symbols,
// which arrived before it decoded), each later frame commits the symbols
// received since the one before, and a frame of another talkgroup closes it.
func (bt *boundaryTracker) demodVoice(matched bool) {
	bt.demodMu.Lock()
	defer bt.demodMu.Unlock()
	if matched && bt.demodOpen {
		bt.commitDemodLocked()
	}
	bt.softPend = bt.softPend[:0]
	bt.symPend = bt.symPend[:0]
	bt.demodOpen = matched
}

// demodTransmissionEnd is the window's half of onTransmissionEnd: the
// symbols up to a decoded terminator are the transmission's, and those after
// it are not, until the next transmission's first decoded voice frame.
func (bt *boundaryTracker) demodTransmissionEnd() {
	bt.demodMu.Lock()
	defer bt.demodMu.Unlock()
	if bt.demodOpen {
		bt.commitDemodLocked()
	}
	bt.softPend = bt.softPend[:0]
	bt.symPend = bt.symPend[:0]
	bt.demodOpen = false
}

// commitDemodLocked moves the held symbols into the call's buffers, up to the
// warm-up prefix plus demodMaxSymbols. demodMu must be held.
func (bt *boundaryTracker) commitDemodLocked() {
	if room := demodWarmupSkip + demodMaxSymbols - len(bt.softBuf); room > 0 {
		bt.softBuf = append(bt.softBuf, bt.softPend[:min(room, len(bt.softPend))]...)
	}
	if room := demodWarmupSkip + demodMaxSymbols - len(bt.symBuf); room > 0 {
		bt.symBuf = append(bt.symBuf, bt.symPend[:min(room, len(bt.symPend))]...)
	}
}

// run drives the hangtime timer and throttled Touch heartbeat until ctx
// is cancelled (which the composer does when the call ends). It ends the
// call once matching voice stops arriving for hangtime — or, when no
// matching voice EVER arrives, once the no-voice startup window elapses,
// so a phantom / mis-tuned grant frees its voice tap instead of hanging
// for the engine's much longer call-timeout watchdog.
func (bt *boundaryTracker) run(ctx context.Context) {
	// Poll fast enough that the hangtime end + Touch heartbeat are
	// responsive, but coarser than a frame interval so we don't spin.
	tick := 200 * time.Millisecond
	if bt.c.touchEvery > 0 && bt.c.touchEvery < tick {
		tick = bt.c.touchEvery
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !bt.sawVoice.Load() {
				// No matching voice frame has EVER decoded. End the call
				// once the no-voice startup window elapses instead of
				// holding the tap for the full engine watchdog — this is
				// the "hanging silent call" (carrier already dropped, stale
				// CC grant, or a mis-tuned / wrong-demod channel). Reason
				// timeout: not a single frame was delivered, matching the
				// engine's silent-from-start classification.
				if elapsed := time.Since(time.Unix(0, bt.startNano)); elapsed > bt.noVoiceTimeout {
					// Say so: the engine's "call ended reason=timeout"
					// line cannot tell this from its own watchdog, and
					// the window is the number to compare the call's
					// first burst / first voice against (issue #1438).
					// The carrier fields say whether the chain ever found
					// the transmitter, and how far off frequency: a
					// tuner a few ppm off looks exactly like this.
					attrs := append([]any{
						"serial", bt.serial,
						"window_ms", bt.noVoiceTimeout.Milliseconds(),
						"elapsed_ms", elapsed.Milliseconds()}, bt.carrierAttrs()...)
					bt.c.log.Info("composer: no voice decoded within the no-voice startup window; ending the call", attrs...)
					bt.end(trunking.EndReasonTimeout, voiceDiagEndedByNoVoice)
					return
				}
				continue
			}
			last := bt.lastVoiceNano.Load()
			// Keep the engine's LastHeardAt fresh: Touch once per new
			// activity (gated on progress — when voice stops, last stops
			// advancing and we stop touching, so the engine watchdog
			// backstop still sees the call go idle).
			if bt.c.engine != nil && last != bt.lastTouchNano {
				bt.c.engine.Touch(bt.serial)
				bt.lastTouchNano = last
			}
			if time.Since(time.Unix(0, last)) > bt.hangtime {
				bt.end(trunking.EndReasonNormal, voiceDiagEndedByHangtime)
				return
			}
		}
	}
}

// observe accumulates the received channel power of one IQ chunk into the
// call's running signal-level meter. Called from the single chain goroutine
// on every IQ chunk (before decode), so it must stay cheap. The running sum
// stays chain-goroutine-local; only the per-chunk dBFS snapshot is published
// to the atomics end() reads.
//
// SignalDbFS = 10*log10(mean(|iq|²) + eps) is a channel-power / RSSI-style
// figure in dBFS (0 = digital full scale; real signals negative). It is NOT
// calibrated absolute RSSI (no front-end gain / antenna correction) and NOT
// SNR/EVM (no noise-floor reference). Being a mean of |iq|² it is
// sample-rate-invariant, so it is comparable across the ~48 kHz wideband
// virtual voice tap and a physical-SDR voice tuner alike.
func (bt *boundaryTracker) observe(iq []complex64) {
	if len(iq) == 0 {
		return
	}
	if bt.iq != nil {
		bt.iq.Add(uint64(len(iq)))
	}
	if bt.diag != nil {
		bt.diag.observeIQ(iq, time.Now())
	}
	for _, s := range iq {
		re := float64(real(s))
		im := float64(imag(s))
		bt.sumSq += re*re + im*im
	}
	bt.nSamp += uint64(len(iq))
	if bt.nSamp == 0 {
		return
	}
	dbfs := 10 * math.Log10(bt.sumSq/float64(bt.nSamp)+1e-12)
	bt.meanDbFSBits.Store(math.Float64bits(dbfs))
	bt.haveSignal.Store(true)
}

// signalDbFS returns the call's mean received channel power in dBFS and
// whether any IQ was measured. Safe to call from any goroutine.
func (bt *boundaryTracker) signalDbFS() (float64, bool) {
	if !bt.haveSignal.Load() {
		return 0, false
	}
	return math.Float64frombits(bt.meanDbFSBits.Load()), true
}

// observeSoft accumulates a batch of C4FM 4-level soft symbols (the
// FM-discriminator path's post-matched-filter symbol values) for the call's
// EVM/SNR estimate, capped at the warm-up prefix plus demodMaxSymbols. They are
// held until a decoded voice frame shows they were the call's (demodVoice).
// Called from the chain goroutine via the receiver's SoftSink.
func (bt *boundaryTracker) observeSoft(soft []float32) {
	if len(soft) == 0 {
		return
	}
	bt.demodMu.Lock()
	if len(bt.softBuf) < demodWarmupSkip+demodMaxSymbols {
		// A sample that is not finite is not a measurement: one NaN in the
		// buffer made the nearest-rail search return +Inf for the call's
		// whole EVM (issue #1492).
		for _, v := range soft {
			if finite32(v) {
				bt.softPend = append(bt.softPend, v)
			}
		}
		if len(bt.softPend) > demodPendingMax {
			bt.softPend = bt.softPend[:0]
			bt.demodOpen = false
		}
	}
	bt.demodMu.Unlock()
}

// observeSymbols accumulates a batch of complex constellation points (the
// linear CQPSK/LSM path) for the call's EVM/SNR estimate, held like
// observeSoft's. Called from the chain goroutine via the receiver's SymbolSink.
func (bt *boundaryTracker) observeSymbols(pts []complex64) {
	if len(pts) == 0 {
		return
	}
	bt.demodMu.Lock()
	if len(bt.symBuf) < demodWarmupSkip+demodMaxSymbols {
		// As in observeSoft: a point that is not finite is not a measurement.
		for _, v := range pts {
			if finite32(real(v)) && finite32(imag(v)) {
				bt.symPend = append(bt.symPend, v)
			}
		}
		if len(bt.symPend) > demodPendingMax {
			bt.symPend = bt.symPend[:0]
			bt.demodOpen = false
		}
	}
	bt.demodMu.Unlock()
}

// finite32 reports whether v is neither NaN nor ±Inf.
func finite32(v float32) bool {
	return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0)
}

// demodMetrics computes the call's RMS EVM (%) and estimated SNR (dB) from the
// buffered demod symbols, mirroring internal/siglab's demodMetrics: the complex
// constellation (CQPSK/linear) when the receiver populated it, otherwise the
// 4-level C4FM soft eye. Returns ok=false until enough settled (post-warmup)
// symbols accumulated for a stable estimate, or when no soft/symbol tap fed the
// tracker at all (every protocol but P25 Phase 1 today). Safe to call from any
// goroutine.
//
// With ok=true the EVM is always a number, but snrDB is NaN when the symbols
// hold no signal the SNR estimator can measure: CQPSK points of an empty
// channel, where the moment estimator has no answer (see
// metrics.SNRM2M4Constellation). The engine stamps only finite values, so
// such a call is recorded with its EVM and no SNR, where it used to be
// recorded with the estimator's maximum (#1496).
func (bt *boundaryTracker) demodMetrics() (evmPct, snrDB float64, ok bool) {
	bt.demodMu.Lock()
	defer bt.demodMu.Unlock()
	if len(bt.symBuf) >= demodWarmupSkip+demodMinSymbols {
		pts := bt.symBuf[demodWarmupSkip:]
		return finiteDemod(metrics.EVMConstellation(pts), capDemodSNR(metrics.SNRM2M4Constellation(pts)))
	}
	if len(bt.softBuf) >= demodWarmupSkip+demodMinSymbols {
		soft := bt.softBuf[demodWarmupSkip:]
		outer := metrics.EstimateOuterRailC4FM(soft)
		if !(outer > 0) { // a NaN reference fails this as well
			return 0, 0, false
		}
		return finiteDemod(metrics.EVMC4FM(soft, outer), capDemodSNR(metrics.SNRResidualC4FM(soft, outer)))
	}
	return 0, 0, false
}

// finiteDemod is the last check on a call's demod quality. An EVM that is not
// a finite number is reported as no measurement at all (ok=false), the same as
// a call too short to measure. The call record then carries no value, where a
// NaN or an Inf would have been stored and then refused by every JSON encoder
// that met it (issue #1492: one such row emptied the whole History response).
// An SNR that is not a finite number leaves the EVM standing and comes back as
// NaN, "no SNR": the engine does not stamp it, so the call is stored with its
// EVM and a NULL SNR (#1496: the SNR estimator has no answer on noise).
func finiteDemod(evmPct, snrDB float64) (float64, float64, bool) {
	if math.IsNaN(evmPct) || math.IsInf(evmPct, 0) {
		return 0, 0, false
	}
	if math.IsNaN(snrDB) || math.IsInf(snrDB, 0) {
		snrDB = math.NaN()
	}
	return evmPct, snrDB, true
}

// capDemodSNR clamps an SNR estimate to ±demodSNRCapDB so a noise-free residual
// (SNR → ±Inf) stays finite and JSON-marshalable, mirroring siglab's capSNR.
func capDemodSNR(db float64) float64 {
	switch {
	case math.IsInf(db, 1) || db > demodSNRCapDB:
		return demodSNRCapDB
	case math.IsInf(db, -1) || db < -demodSNRCapDB:
		return -demodSNRCapDB
	}
	return db
}

// end ends the call exactly once via the engine, which publishes
// CallEnd; the composer then cancels this chain's context.
//
// cause names, for the call's diagnostic record, why the chain is ending it.
// It is noted before EndCall, because the engine publishes CallEnd from inside
// it and the composer may finish the record straight away, and withdrawn when
// the engine had already ended the call another way.
func (bt *boundaryTracker) end(reason trunking.EndReason, cause string) {
	bt.endOnce.Do(func() {
		if bt.c.engine == nil {
			return
		}
		// Stamp the measured signal level onto the bound call before the
		// engine publishes CallEnd. Same-goroutine ordering guarantees the
		// stamp lands first; calls ended by non-composer paths (watchdog,
		// preemption, shutdown) carry no measurement and read back NULL.
		if d, ok := bt.signalDbFS(); ok {
			bt.c.engine.UpdateSignal(bt.serial, d)
		}
		// Same for the demod-quality (EVM/SNR) figure — the number an operator
		// compares against SDRTrunk. Only P25 Phase 1 feeds the soft/symbol
		// taps today, so other protocols carry no measurement (NULL).
		if evm, snr, ok := bt.demodMetrics(); ok {
			bt.c.engine.UpdateDemod(bt.serial, evm, snr)
		}
		bt.diag.noteEndedBy(cause)
		if !bt.c.engine.EndCall(bt.serial, reason) {
			bt.diag.withdrawEndedBy(cause)
		}
	})
}
