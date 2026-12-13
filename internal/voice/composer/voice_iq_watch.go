package composer

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// A voice call whose chain was handed no IQ at all is not a weak signal or
// a late grant: the SDR's sample stream is not running. Issue #1487 is the
// case that showed it. A wideband SDR dropped off USB, the engine that
// streams it ended, and the control SDR went on decoding grants: about 1,450
// calls were started, each held for three seconds and logged as a call, with
// no audio, and nothing at INFO or above said the voice path was gone.
//
// The count is of SAMPLES, so it cannot be set off by RF: an empty channel
// still delivers noise. It is kept per physical SDR (a wideband SDR's voice
// taps share one stream), and only for chains that read their own stream.

const (
	// voiceNoIQWarnCalls is how many calls in a row have to end with no
	// IQ before the warning. One can be a call that ended as its stream
	// opened; three in a row on one SDR is a stream that is not there.
	voiceNoIQWarnCalls = 3
	// voiceNoIQMinCall is the shortest call that counts. A call ended
	// within its first moments may not have seen its first chunk yet.
	voiceNoIQMinCall = time.Second
	// voiceNoIQRepeat is how often the warning repeats while calls keep
	// ending with no IQ.
	voiceNoIQRepeat = 10 * time.Minute
)

// voiceIQWatch follows, per SDR, the run of calls that received no IQ.
type voiceIQWatch struct {
	mu   sync.Mutex
	sdrs map[string]*voiceIQRun
}

type voiceIQRun struct {
	calls    int       // calls in a row with no IQ
	since    time.Time // start of the first of them
	warnedAt time.Time // zero until the first warning of this run
}

// noteVoiceIQ is called once per ended call whose chain read its own IQ
// stream, with the samples that reached it.
func (c *Composer) noteVoiceIQ(ch *chain, ce trunking.CallEnd, samples uint64) {
	sdr := ch.carrier.sdrSerial
	if sdr == "" {
		sdr = ce.DeviceSerial
	}
	now := time.Now()
	w := &c.iqWatch
	w.mu.Lock()
	run := w.sdrs[sdr]
	if samples > 0 {
		back := run != nil && !run.warnedAt.IsZero()
		var calls int
		var since time.Time
		if run != nil {
			calls, since = run.calls, run.since
			delete(w.sdrs, sdr)
		}
		w.mu.Unlock()
		if back {
			c.log.Info("composer: voice calls on this SDR are receiving IQ again",
				"sdr", sdr, "device", ce.DeviceSerial, "calls_without_iq", calls,
				"silent_for", now.Sub(since).Round(time.Second))
		}
		return
	}
	started, ended := ce.StartedAt, ce.EndedAt
	if ended.IsZero() {
		ended = now
	}
	if started.IsZero() || ended.Sub(started) < voiceNoIQMinCall {
		w.mu.Unlock()
		return
	}
	if run == nil {
		if w.sdrs == nil {
			w.sdrs = make(map[string]*voiceIQRun)
		}
		run = &voiceIQRun{since: started}
		w.sdrs[sdr] = run
	}
	run.calls++
	warn := run.calls >= voiceNoIQWarnCalls &&
		(run.warnedAt.IsZero() || now.Sub(run.warnedAt) >= voiceNoIQRepeat)
	if warn {
		run.warnedAt = now
	}
	calls, since := run.calls, run.since
	w.mu.Unlock()
	if !warn {
		return
	}
	c.log.Warn("composer: voice calls on this SDR are receiving no IQ samples at all, so they are started and nothing can be decoded or recorded. "+
		"The SDR's sample stream is not running: the SDR dropped out, or the decoder that streams it stopped or never started "+
		"(look for an earlier \"IQ stream died\", \"component exited with error\" or \"device closed\" line for this SDR). "+
		"This is not a weak signal: an empty channel still delivers noise samples",
		"sdr", sdr, "device", ce.DeviceSerial, "calls_without_iq", calls,
		"since", since.Format(time.RFC3339), "system", ce.Grant.System, "frequency_hz", ce.Grant.FrequencyHz)
}

// iqSeen is the count of IQ samples a call's chain has been handed, shared
// between the chain's boundary tracker (which adds) and handleEnd (which
// reads it once the chain has drained).
type iqSeen = atomic.Uint64
