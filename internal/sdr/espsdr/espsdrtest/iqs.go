package espsdrtest

import (
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The ESP32-S3's continuous IQ stream (IQS), as docs/iq-stream.md upstream
// describes it. The fake does not run the firmware's filter: it computes
// the decimated output directly, the air within 0.4 of the output rate of
// the band's centre passed whole and the rest removed.

var iqsRE = regexp.MustCompile(`^IQS ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+)( [0-9]+)?( [0-9]+)?$`)

// iqsRingHz is the firmware's ring rate for each rate code IQS takes.
var iqsRingHz = map[int]float64{0: 80e6, 1: 40e6, 6: 16e6}

// iqStream runs an IQS command the way the firmware does: argument checks
// (ERR args / rate / mode / transport), the start line, IQS1 frames paced
// at the output rate until any byte arrives or the milliseconds run out,
// then IQSEND. It returns the bytes left after the stop byte.
func (b *Board) iqStream(line string, pending []byte, in *queue) []byte {
	b.mu.Lock()
	b.commands = append(b.commands, line)
	b.mu.Unlock()
	if !strings.HasPrefix(b.Info, "S3SDR ") {
		b.reject(line)
		return pending
	}
	m := iqsRE.FindStringSubmatch(line)
	if m == nil {
		b.send("ERR args\n")
		return pending
	}
	arg := func(i int) int { v, _ := strconv.Atoi(strings.TrimSpace(m[i])); return v }
	ms, dec, bits, code := arg(1), arg(2), arg(3), arg(4)
	shift := 0
	if bits < 15 {
		shift = 15 - bits
	}
	if m[5] != "" {
		shift = arg(5)
	}
	mode := 0
	if m[6] != "" {
		mode = arg(6)
	}
	ring, ok := iqsRingHz[code]
	switch {
	case mode != 0 && mode != 2:
		b.send("ERR mode\n")
		return pending
	case !ok:
		b.send("ERR rate\n")
		return pending
	case b.Transport != "TRANSPORT USB 0":
		b.send("ERR transport\n")
		return pending
	case dec < 64 || dec > 1024 || dec&(dec-1) != 0 || (bits != 4 && bits != 8 && bits != 16) || shift > 24:
		b.send("ERR args\n")
		return pending
	}
	b.mu.Lock()
	b.iqsRuns++
	mhz := b.freqMHz
	b.mu.Unlock()
	b.send(fmt.Sprintf("IQS %d %d %d %d %d %d\n", int(ring), dec, bits, shift, mode, mhz))

	per := map[int]int{16: 4, 8: 2, 4: 1}[bits]
	perFrame := 1024 / per
	rate := ring / float64(dec)
	start := time.Now()
	index := b.IQSFirstIndex
	buf := make([]byte, 256)
	var frames, seq int
	var status int
	var flags byte
	stopped := false
	for {
		if len(pending) > 0 {
			pending, stopped = pending[1:], true
			break
		}
		got, err := in.read(buf, time.Now().Add(2*time.Millisecond))
		if got > 0 {
			pending, stopped = append(pending, buf[1:got]...), true
			break
		}
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return pending // the host closed the line
		}
		b.mu.Lock()
		done := b.done
		endOwn := b.IQSEndOnOwn > 0 && frames >= b.IQSEndAfter
		if endOwn {
			b.IQSEndOnOwn--
		}
		b.mu.Unlock()
		if done {
			return pending
		}
		if endOwn {
			status = 7
			break
		}
		elapsed := time.Since(start)
		if ms > 0 && elapsed >= time.Duration(ms)*time.Millisecond {
			break
		}
		// Send what the output rate has produced by now.
		due := uint64(elapsed.Seconds()*rate) + uint64(perFrame)
		for index-b.IQSFirstIndex+uint64(perFrame) <= due {
			b.mu.Lock()
			drop := b.IQSDropFrames > 0
			if drop {
				b.IQSDropFrames--
			}
			corrupt := !drop && b.IQSCorruptFrame > 0
			if corrupt {
				b.IQSCorruptFrame--
			}
			b.mu.Unlock()
			if drop {
				index += uint64(perFrame)
				flags |= 2
				continue
			}
			b.send(string(b.iqsFrame(seq, index, perFrame, bits, shift, dec, mode, ring, flags, corrupt)))
			seq++
			frames++
			flags = 0
			index += uint64(perFrame)
			b.mu.Lock()
			b.iqsFrames++
			b.iqsSamples += uint64(perFrame)
			b.mu.Unlock()
		}
	}
	b.mu.Lock()
	lose := stopped && b.IQSNoEnd > 0
	if lose {
		b.IQSNoEnd--
	}
	b.mu.Unlock()
	if lose {
		return pending
	}
	stop := 0
	if stopped {
		stop = 1
	}
	b.send(fmt.Sprintf("IQSEND %d 0 0 0 %d 0 0 %d 0 0 0 %d\n", status, time.Since(start).Microseconds(), frames, stop))
	return pending
}

// iqsFrame is one IQS1 frame of n output samples starting at index: the
// air around the band's centre (the LO, or the LO plus a quarter of the
// ring in mode 2) as the firmware holds it, (I, −Q), at full scale
// 16384 >> shift.
func (b *Board) iqsFrame(seq int, index uint64, n, bits, shift, dec, mode int, ring float64, flags byte, corrupt bool) []byte {
	b.mu.Lock()
	scaleClock := 1 + b.PPM*1e-6
	lo := (float64(b.loMHz)*1e6 + float64(b.loKHz)*1e3) * scaleClock
	rate := ring / float64(dec) * scaleClock
	centre := lo
	if mode == 2 {
		centre += ring / 4 * scaleClock
	}
	var tones []Tone
	for _, t := range append([]Tone{{Hz: b.ToneHz, Amp: b.ToneAmp}}, b.Tones...) {
		if math.Abs(t.Hz-centre) < 0.4*rate {
			tones = append(tones, t)
		}
	}
	noise := make([]complex128, n)
	for j := range noise {
		noise[j] = complex(b.rng.NormFloat64(), b.rng.NormFloat64()) * complex(b.Noise/math.Sqrt2, 0)
	}
	var dc complex128
	if mode == 0 {
		dc = b.DC // the LO leakage sits at the centre of a mode-0 band
	}
	gain := b.IQSGain
	first := b.IQSFirstIndex
	b.mu.Unlock()
	full := math.Ldexp(16384, -shift)
	lim := int(math.Ldexp(1, bits-1)) - 1
	per := map[int]int{16: 4, 8: 2, 4: 1}[bits]
	frame := make([]byte, 24+n*per+4)
	copy(frame, "IQS1")
	putU32 := func(at int, v uint32) {
		frame[at], frame[at+1], frame[at+2], frame[at+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
	}
	putU32(4, uint32(seq))
	putU32(8, uint32(index))
	putU32(12, uint32(index>>32))
	frame[16], frame[17] = byte(n), byte(n>>8)
	frame[18] = byte(bits)
	frame[19] = flags
	frame[20], frame[21] = byte(dec), byte(dec>>8)
	frame[22] = gain
	frame[23] = byte(shift)
	for j := range n {
		k := float64(index-first) + float64(j) // samples since the run began
		s := dc + noise[j]
		for _, t := range tones {
			ph := 2 * math.Pi * (t.Hz - centre) / rate * k
			s += complex(t.Amp*math.Cos(ph), t.Amp*math.Sin(ph))
		}
		i := max(-lim-1, min(lim, int(math.Round(real(s)*full))))
		q := max(-lim-1, min(lim, -int(math.Round(imag(s)*full))))
		o := frame[24+j*per:]
		switch bits {
		case 16:
			o[0], o[1], o[2], o[3] = byte(i), byte(i>>8), byte(q), byte(q>>8)
		case 8:
			o[0], o[1] = byte(i), byte(q)
		default:
			o[0] = byte(i&15) | byte(q<<4)
		}
	}
	crc := crc32.ChecksumIEEE(frame[:24+n*per])
	if corrupt {
		crc ^= 1
	}
	putU32(24+n*per, crc)
	return frame
}

// IQSRuns is how many IQS commands the board has run.
func (b *Board) IQSRuns() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.iqsRuns
}

// IQSFrames is how many IQS1 frames the board has sent.
func (b *Board) IQSFrames() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.iqsFrames
}

// SetIQSDropFrames makes the board drop its next n frames.
func (b *Board) SetIQSDropFrames(n int) {
	b.mu.Lock()
	b.IQSDropFrames = n
	b.mu.Unlock()
}

// SetIQSCorruptFrame makes the next n frames carry a wrong CRC.
func (b *Board) SetIQSCorruptFrame(n int) {
	b.mu.Lock()
	b.IQSCorruptFrame = n
	b.mu.Unlock()
}

// SetIQSEndOnOwn makes the next runs runs end on the board's side (status
// 7) once each has sent after frames.
func (b *Board) SetIQSEndOnOwn(runs, after int) {
	b.mu.Lock()
	b.IQSEndOnOwn, b.IQSEndAfter = runs, after
	b.mu.Unlock()
}

// SetIQSNoEnd makes the next n stops send no IQSEND.
func (b *Board) SetIQSNoEnd(n int) {
	b.mu.Lock()
	b.IQSNoEnd = n
	b.mu.Unlock()
}

// LO is where the board's LO is, in Hz before the crystal error: the
// whole megahertz plus the PLL offset it was tuned with.
func (b *Board) LO() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return float64(b.loMHz)*1e6 + float64(b.loKHz)*1e3
}
