package api

import (
	"encoding/binary"
	"math/rand/v2"
	"time"
)

// Live-stream keepalive (#1417).
//
// A phone browser keeps a media element's OS audio session (the lock-screen
// notification, and with it the tab's right to keep running while the
// screen is off) only while the element is PLAYING audio it counts as
// audible. Between calls the stream used to carry nothing after its 44-byte
// header, so a player opened before the first call sat in `waiting`, never
// created the session, and the phone slept with the tab frozen. And
// Firefox's AudibilityMonitor ignores anything whose peak stays under
// −72 dBFS (≈ 8.2 LSB in 16-bit) for its 2 s window, so all-zero PCM, or a
// ±1 LSB pilot, does not count either (both measured on the reporter's
// Android Firefox).
//
// So while no call is playing, a request that asks for it (`?keepalive=1`;
// the WebUI's mobile <audio> player does) gets a smooth sub-bass random
// waveform: a new uniform target in ±keepaliveAmplitude every 20 ms,
// joined by a cubic smoothstep so the waveform and its slope are
// continuous (no clicks) and it never loops. Its energy sits almost
// entirely below 50 Hz, under what a phone speaker reproduces and 15–45 dB
// under the threshold of hearing there even on a speaker that does, yet its
// peaks cross −72 dBFS many times in every 2 s window. The reporter
// listened on a phone speaker, over-ear headphones, a Bluetooth speaker at
// full volume and a tablet: inaudible on all four.
//
// It is written to this HTTP response only. It never reaches the audio
// publisher, the recorder or any other subscriber. It is opt-in because
// other clients of this URL (VLC, ffmpeg, the desktop Web Audio player)
// have no OS session to keep alive and get the stream unchanged.

const (
	// keepaliveAmplitude bounds the targets, in 16-bit LSB. The smoothed
	// waveform's peak is a little under it (−68.7 dBFS measured at 12).
	keepaliveAmplitude = 12
	// keepaliveTargetHz is how often a new target is drawn: 50 per second.
	keepaliveTargetHz = 50
	// keepaliveTick is how often the handler checks for a deficit.
	keepaliveTick = 100 * time.Millisecond
	// keepaliveSlack is how far behind the wall clock the stream may fall
	// before keepalive fills it. A live call delivers frames in bursts; a
	// fill inside a short gap would only add latency to that call.
	keepaliveSlack = 200 * time.Millisecond
	// keepaliveMaxFill caps one fill. A longer deficit (the response was
	// blocked behind a slow reader) is forgiven rather than written in a
	// burst the player would then have to drain at real time.
	keepaliveMaxFill = time.Second
)

// keepaliveGen synthesises the waveform. Its state lives for the whole
// request so consecutive fills join without a seam.
type keepaliveGen struct {
	rng    *rand.Rand
	period int     // samples per target
	pos    int     // position inside the current segment
	from   float64 // segment start value
	to     float64 // segment end value
}

func newKeepaliveGen(rate uint32, seed uint64) *keepaliveGen {
	period := int(rate) / keepaliveTargetHz
	if period < 1 {
		period = 1
	}
	g := &keepaliveGen{rng: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), period: period}
	g.from = g.target()
	g.to = g.target()
	return g
}

func (g *keepaliveGen) target() float64 {
	return (g.rng.Float64()*2 - 1) * keepaliveAmplitude
}

// fill writes n int16 little-endian samples into dst (len ≥ 2n) and
// returns the filled slice.
func (g *keepaliveGen) fill(dst []byte, n int) []byte {
	dst = dst[:2*n]
	for i := 0; i < n; i++ {
		x := float64(g.pos) / float64(g.period)
		s := x * x * (3 - 2*x) // smoothstep: zero slope at both ends
		v := g.from + (g.to-g.from)*s
		binary.LittleEndian.PutUint16(dst[2*i:], uint16(int16(v)))
		g.pos++
		if g.pos >= g.period {
			g.pos = 0
			g.from = g.to
			g.to = g.target()
		}
	}
	return dst
}

// keepaliveClock tracks how many samples the response has carried against
// the wall clock since the header went out, so keepalive only ever makes
// up a deficit and never runs the stream ahead of real time.
type keepaliveClock struct {
	rate    float64
	start   time.Time
	written int64 // samples written since start (call audio + keepalive)
}

// due returns how many keepalive samples to write at now: zero while the
// stream is within keepaliveSlack of real time, else the deficit, capped at
// keepaliveMaxFill (the rest is forgiven).
func (c *keepaliveClock) due(now time.Time) int {
	target := int64(now.Sub(c.start).Seconds() * c.rate)
	behind := target - c.written
	if behind <= int64(keepaliveSlack.Seconds()*c.rate) {
		return 0
	}
	if max := int64(keepaliveMaxFill.Seconds() * c.rate); behind > max {
		c.written = target - max
		behind = max
	}
	return int(behind)
}
