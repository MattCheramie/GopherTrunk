package iio

import (
	"fmt"
	"time"
)

// Saying so when the board cannot deliver the configured rate (#1230).
//
// iiod hands out one buffer per READBUF, and the board's DMA keeps filling
// its few kernel blocks in between. When the link to the board carries less
// than the sample rate, each READBUF still returns a whole, contiguous
// buffer, but the blocks the board filled while the last one was on the
// wire are overwritten: the IQ arrives with holes between buffers, nothing
// on this side is dropped, and no counter sees it. The #1230 reporter's
// PlutoSky delivered 48-51 % of 4.8 MS/s in every `power` run (about
// 2.3 MS/s, 74 Mbit/s of 16-bit IQ), and the same board ran the #1329 scan
// list at 4.8 MS/s. The stream now measures what arrives against wall time
// and warns once when it stays well short of the rate.

// throughputWindow is how long the stream measures before judging. Long
// enough that one slow READBUF (a retune, a scheduling hiccup) cannot trip
// it; short enough that the warning lands within seconds of start-up. A var
// so a test can shorten it.
var throughputWindow = 5 * time.Second

// throughputShortFraction is the delivered share of the rate under which the
// stream warns: a link that keeps up delivers the rate within a few percent
// over a whole window.
const throughputShortFraction = 0.9

// iqWireBits is what one complex sample costs on the wire: two 16-bit words.
const iqWireBits = 32

// throughputMeter measures the sample rate a stream actually delivers.
type throughputMeter struct {
	rate float64
	// window is the measuring window; zero means throughputWindow.
	window  time.Duration
	start   time.Time
	samples int64
	warned  bool
}

// observe records n samples arriving at now. At the end of each window it
// returns the delivered rate, and short=true the first time that rate is
// under throughputShortFraction of the configured one. The window starts at
// the first buffer's arrival, so the time the board takes to fill the first
// buffer after OPEN is not counted against it.
func (m *throughputMeter) observe(now time.Time, n int) (delivered float64, short bool) {
	if m.start.IsZero() {
		m.start = now
		return 0, false
	}
	m.samples += int64(n)
	window := m.window
	if window <= 0 {
		window = throughputWindow
	}
	elapsed := now.Sub(m.start)
	if elapsed < window {
		return 0, false
	}
	delivered = float64(m.samples) / elapsed.Seconds()
	m.start, m.samples = now, 0
	if !m.warned && delivered < throughputShortFraction*m.rate {
		m.warned = true
		return delivered, true
	}
	return delivered, false
}

// throughputWarning is the WARN for a stream that delivers too little.
func throughputWarning(addr string, rate, delivered float64) string {
	return fmt.Sprintf("iio %s: the board delivers %.2f MS/s of the %.2f MS/s configured (%.0f%%); the rest is lost on the board "+
		"between buffers, so the IQ has holes and decodes from it suffer. The link to the board carries %.0f Mbit/s of IQ here, "+
		"and %.2f MS/s needs %.0f Mbit/s. Lower the sample rate to %.2f MS/s or less (sdr.sample_rate, the device's "+
		"sample_rate, or power -rate), or use a faster link to the board (wired gigabit Ethernet rather than Wi-Fi or 100 Mbit)",
		addr, delivered/1e6, rate/1e6, 100*delivered/rate,
		delivered*iqWireBits/1e6, rate/1e6, rate*iqWireBits/1e6, delivered/1e6)
}
