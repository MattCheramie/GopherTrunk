package composer

import "time"

// Carrier squelch for trunked analog voice (issue #1408).
//
// A conventional scan-list channel is squelched by the scanner, which tells
// the FM chain when the channel is closed (SquelchState). A trunked analog
// voice call (Motorola Type II, LTR, MPT 1327, analog EDACS) has no scanner
// in front of it: the control channel says when the call starts, and nothing
// says when the transmitter unkeys. The chain used to demodulate whatever
// was on the frequency until the call was ended some other way, so every
// recording closed with the open channel at full scale, louder than the
// speech before it (about 3 s of it on the reporter's Type II system, the
// time the engine waits after the grant stops repeating).
//
// The chain now runs the scan list's FM noise squelch on its own IQ
// (conventional.CarrierSquelch) and:
//
//   - writes audio only while a carrier is on the channel;
//   - counts only that as voice, so the call ends voice_hangtime_ms after
//     the carrier drops (or after the no-voice startup window when none ever
//     appears) instead of running on the open channel;
//   - leaves nothing behind when the carrier drops: the audio is held back
//     by trunkSquelchLookahead, longer than the squelch takes to notice, so
//     the mute lands before the open channel reaches the recording.
//
// Measured on the reporter's ten call endings (2.4 MS/s, carrier about
// -18 dBFS, 36 dB over the empty channel): the squelch reads 0.0001 on the
// carrier and 1.00 on the channel after it; it opens 23-24 ms after a
// carrier appears and closes 20-37 ms after it drops.
//
// An open is not applied backwards. The squelch can report a strong carrier
// as little as 10 ms after it comes up, so audio released from before the
// report could be the empty channel; the first few tens of milliseconds of a
// transmission are given up instead.
const (
	// trunkSquelchLookahead is how far the written audio trails the squelch
	// decision. A close is applied to everything still held back, so it
	// takes effect this long before it was detected.
	trunkSquelchLookahead = 60 * time.Millisecond
	// trunkSquelchFade ramps the audio in and out so a gate edge does not
	// click.
	trunkSquelchFade = 5 * time.Millisecond
	// trunkSquelchMaxGap bounds the silence written for a carrier gap
	// inside one call. A longer gap is shortened to this.
	trunkSquelchMaxGap = 10 * time.Second
)

// gatedPCM is the output stage of a carrier-squelched FM chain: a short
// delay line whose samples carry the squelch decision that applies to them.
//
// Closed audio is not written at all, so a recording ends where the carrier
// did instead of with seconds of silence. A gap between two carriers of one
// call is written as silence when the second arrives, so the recording keeps
// its timing; closed audio before the first carrier is dropped.
type gatedPCM struct {
	delay, fade, maxGap int

	buf  []int16
	open []bool // per held sample: does a carrier cover it
	out  []int16

	state bool    // the squelch decision of the last push
	gain  float32 // 0..1, ramped by 1/fade a sample
	gap   int     // closed samples withheld since the last written one
	wrote bool    // any audio written yet
}

func newGatedPCM(pcmHz uint32) *gatedPCM {
	n := func(d time.Duration) int {
		return max(int(d.Seconds()*float64(pcmHz)+0.5), 1)
	}
	return &gatedPCM{
		delay:  n(trunkSquelchLookahead),
		fade:   n(trunkSquelchFade),
		maxGap: n(trunkSquelchMaxGap),
	}
}

// push takes the chain's newest audio with the squelch decision made on the
// IQ behind it, and returns what is now due to be written (possibly nothing).
// The returned slice is reused by the next call.
func (g *gatedPCM) push(pcm []int16, open bool) []int16 {
	if g.state && !open {
		// The carrier dropped some time inside the look-ahead: mute
		// everything held, which starts ahead of the drop.
		for i := range g.open {
			g.open[i] = false
		}
	}
	g.state = open
	for _, s := range pcm {
		g.buf = append(g.buf, s)
		g.open = append(g.open, open)
	}
	due := len(g.buf) - g.delay
	if due <= 0 {
		return nil
	}
	g.out = g.out[:0]
	step := 1 / float32(g.fade)
	for i := 0; i < due; i++ {
		if g.open[i] {
			if g.gain == 0 && g.gap > 0 {
				if g.wrote {
					g.out = append(g.out, make([]int16, min(g.gap, g.maxGap))...)
				}
				g.gap = 0
			}
			g.gain = min(g.gain+step, 1)
		} else {
			g.gain = max(g.gain-step, 0)
			if g.gain == 0 {
				g.gap++
				continue
			}
		}
		g.out = append(g.out, int16(float32(g.buf[i])*g.gain))
		g.wrote = true
	}
	n := copy(g.buf, g.buf[due:])
	g.buf = g.buf[:n]
	n = copy(g.open, g.open[due:])
	g.open = g.open[:n]
	return g.out
}
