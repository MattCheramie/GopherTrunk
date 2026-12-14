package ccdecoder

import (
	"fmt"
	"time"
)

// A locked control channel that stops decoding is declared lost (issue
// #1487). Every control-channel state machine publishes cc.lost from
// MarkLost, but on a role: control SDR only the TETRA pipeline ever called
// it (its own stale and payload watchdogs). So a P25, Motorola, EDACS,
// MPT 1327, NXDN, DMR Tier III or dPMR control channel that left the air, or
// moved to another of the site's frequencies, while the SDR kept streaming
// stayed "locked": the hunt was parked on it, nothing decoded and nothing
// said why, until an operator pressed Retune.
//
// The rule is the one the wideband control hunt already applies (#1412,
// controlhunt.go): judged on decode evidence, the control channel's own count
// of frames that passed their checks, and in SIGNAL time (samples the
// decoder processed), never wall time. A starved host or an SDR that stops
// delivering feeds no samples, so a good lock is never thrown away for
// either; a stream that dies is the reacquire path's business.
//
// Only pipelines whose control channel transmits without pause take part:
// they implement frameCounter and lockDropper. A conventional channel (DMR
// Tier I/II, YSF, D-STAR, TETRA DMO) is silent between transmissions, and LTR
// carries its data on the repeaters' own transmissions, so a silence proves
// nothing there; TETRA keeps its own watchdogs.

// frameCounter is a pipeline whose control channel counts the frames it
// decoded (CRC-valid TSBKs, MAC PDUs, OSWs, CCWs, codewords, CAC frames,
// CSBKs, beacon framesets).
type frameCounter interface {
	DecodedFrames() uint64
}

// lockDropper is a pipeline that can end its control channel's lock; the
// state machine publishes cc.lost with its lock payload, so the hunt
// supervisor matches it to the lock and hunts again.
type lockDropper interface {
	MarkLost()
}

// defaultQuietLossWindow is how long a locked control channel may go without
// one decoded frame before it is declared lost. Every protocol taking part
// sends several frames a second (P25 TSBKs, ~40 Motorola OSWs, ~19 MPT 1327
// codewords, an NXDN CAC every 80 ms, a dPMR frameset every 110 ms), and its
// receiver has been reset by the resync guard several times over by then, so
// 10 s of none is a carrier that is gone, not a fade. The same figure as the
// wideband control hunt's defaultControlHuntLoss.
const defaultQuietLossWindow = 10 * time.Second

// quietWatch is the pump-owned bookkeeping for the rule above. Guarded by
// Decoder.mu.
type quietWatch struct {
	armed   bool   // the frame count below was taken while locked
	frames  uint64 // the control channel's count at the last change
	samples int64  // input samples processed since then
}

// checkQuietLockLocked advances the watch by n input samples just processed
// by the active pipeline, and ends the lock when a whole window of them
// decoded nothing. Caller holds d.mu (the pump).
func (d *Decoder) checkQuietLockLocked(n int) {
	if d.active == nil || d.quietLossWindow <= 0 {
		return
	}
	fc, ok := d.active.(frameCounter)
	if !ok {
		return
	}
	dropper, ok := d.active.(lockDropper)
	if !ok {
		return
	}
	frames := fc.DecodedFrames()
	if !d.locked.Load() {
		d.quiet = quietWatch{}
		return
	}
	if !d.quiet.armed || frames != d.quiet.frames {
		d.quiet = quietWatch{armed: true, frames: frames}
		return
	}
	d.quiet.samples += int64(n)
	if float64(d.quiet.samples) < d.quietLossWindow.Seconds()*d.sampleRateHz {
		return
	}
	silent := float64(d.quiet.samples) / d.sampleRateHz
	d.quiet = quietWatch{}
	d.log.Warn("ccdecoder: control channel is locked but has decoded nothing; declaring it lost so the hunt can find it again "+
		"(the carrier left the air or moved to another control channel frequency)",
		"system", d.activeAt, "freq_hz", d.activeFreqHz,
		"silent_s", fmt.Sprintf("%.1f", silent), "frames_decoded", frames)
	dropper.MarkLost()
}
