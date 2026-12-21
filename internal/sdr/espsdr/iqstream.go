package espsdr

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// The ESP32-S3's continuous IQ stream (the firmware's IQS command,
// docs/iq-stream.md upstream). The board captures its 16 MS/s ring without
// gaps, filters and decimates it on its second core, and sends 15.6 to
// 250 kS/s of IQ in IQS1 frames over its native USB port. Not tested on
// hardware yet.

const (
	// streamRingCode is the ring the stream decimates: rate code 6, 16 MS/s.
	// The 80 and 40 MS/s rings are accepted by the firmware, but its filter
	// costs about 12 cycles a sample pair, which only the 16 MS/s ring
	// leaves room for on a 240 MHz core.
	streamRingCode = 6
	streamRingHz   = 16_000_000
	// streamQuarterHz is the IQS mode-2 offset: the board is tuned a
	// quarter of the ring rate below the wanted centre and shifts its
	// samples up by as much before filtering, so its LO leakage and the
	// 1/f noise at 0 Hz fall outside the band it sends.
	streamQuarterHz = streamRingHz / 4
	// The decimations the firmware takes: powers of two from 64 to 1024.
	streamMinDec = 64
	streamMaxDec = 1024
	// iqsPayloadMax is the most payload bytes an IQS1 frame carries.
	iqsPayloadMax  = 1024
	iqsHeaderBytes = 24
	// fofsMaxKHz bounds FOFS, the PLL offset that gives 1 kHz steps.
	fofsMaxKHz = 1000
	// spurGridHz is the grid a measured PLL spur hump follows: with the LO
	// on a multiple of 20 MHz, a hump sits at the centre of the stream
	// (esp-sdr-bridge, 2.2 to 2.4 GHz mainly); 0.5 MHz away it was gone.
	spurGridHz = 20_000_000
	// spurGuardHz is how close to that grid the driver warns: half the
	// distance at which the hump was measured gone. The hump's width is
	// not known.
	spurGuardHz = 250_000
	// crystalHz is the S3's crystal; its harmonics are fixed spurs
	// (2400, 2440, 2480 MHz in the 2.4 GHz band).
	crystalHz = 40_000_000
)

// StreamRates lists the continuous-stream rates, lowest first: 16 MS/s
// divided by 1024 down to 64.
func StreamRates() []uint32 {
	var out []uint32
	for dec := streamMaxDec; dec >= streamMinDec; dec /= 2 {
		out = append(out, uint32(streamRingHz/dec))
	}
	return out
}

// isStreamRate reports whether hz is one of StreamRates.
func isStreamRate(hz uint32) bool {
	if hz == 0 || streamRingHz%hz != 0 {
		return false
	}
	dec := streamRingHz / int(hz)
	return dec >= streamMinDec && dec <= streamMaxDec && dec&(dec-1) == 0
}

// streamBits is the precision the stream runs at for a rate: 8 bits at
// 250 kS/s, the most a USB Serial/JTAG link was measured to carry without
// gaps; 16 bits below it, which was measured gapless at 125 kS/s.
func streamBits(rate uint32) int {
	if rate > 125_000 {
		return 8
	}
	return 16
}

// streamShift is the firmware's default rounding shift for bits: the
// filter's 15-bit output scaled to the component size.
func streamShift(bits int) int {
	if bits >= 15 {
		return 0
	}
	return 15 - bits
}

// streamScale is what one count of a component is worth at a shift: the
// firmware's filter output is the 10-bit sample times 32, so 16384 >> shift
// is full scale, the same ±1 a CAP20 burst is scaled to.
func streamScale(shift int) float32 {
	return float32(math.Ldexp(1, shift) / 16384)
}

// StreamSupport reports whether a board can send the continuous stream on
// this connection, and when it cannot, why: only the ESP32-S3 firmware has
// IQS, and it answers ERR transport anywhere but its native USB port.
func StreamSupport(b Board) (ok bool, why string) {
	if b.Identity.Family != "S3" {
		return false, fmt.Sprintf("only the ESP32-S3 firmware streams; this is an %s", b.Identity.Chip())
	}
	if b.HasTransport {
		if b.Transport.UART {
			return false, "the ESP32-S3 streams only over its native USB port; this board is on its UART"
		}
		return true, ""
	}
	if b.PortKind == serialport.KindUSBSerialJTAG || b.PortKind == serialport.KindNativeUSB {
		return true, ""
	}
	return false, fmt.Sprintf("the ESP32-S3 streams only over its native USB port, and this port (%s) is not one", b.PortKind)
}

// streamCapable is StreamSupport's yes or no.
func streamCapable(b Board) bool {
	ok, _ := StreamSupport(b)
	return ok
}

// streamTuning works out FREQ, FOFS and the residual mix for a stream
// centred on hz at rate. The board's LO goes a quarter of the ring rate
// below hz, in whole megahertz plus FOFS kilohertz; the remainder, under
// half a kilohertz, is mixed on the host. ppm scales the LO and the ring
// clock alike, so the band's centre is (LO + ring/4)·(1+ppm·10⁻⁶).
func streamTuning(hz uint64, rate uint32, ppm float64, loMHz, hiMHz int) (mhz, khz int, cyclesPerSample float64, err error) {
	scale := 1 + ppm*1e-6
	lo := float64(hz)/scale - streamQuarterHz
	mhz = int(math.Round(lo / 1e6))
	mhz = max(loMHz, min(hiMHz, mhz))
	khz = int(math.Round((lo - float64(mhz)*1e6) / 1e3))
	if khz < -fofsMaxKHz || khz > fofsMaxKHz {
		return 0, 0, 0, fmt.Errorf("espsdr: %.6f MHz needs the board's LO at %.3f MHz, outside the frequencies it tunes (%d–%d MHz)",
			float64(hz)/1e6, lo/1e6, loMHz, hiMHz)
	}
	resid := float64(hz) - (float64(mhz)*1e6+float64(khz)*1e3+streamQuarterHz)*scale
	return mhz, khz, resid / (float64(rate) * scale), nil
}

// streamSpurNote names the known spurs a stream tuned this way may show:
// the PLL hump when the LO sits on the 20 MHz grid, and a crystal harmonic
// inside the band. Empty when neither applies.
func streamSpurNote(mhz, khz int, centerHz uint64, rate uint32) string {
	var notes []string
	lo := float64(mhz)*1e6 + float64(khz)*1e3
	grid := math.Round(lo/spurGridHz) * spurGridHz
	if math.Abs(lo-grid) < spurGuardHz {
		notes = append(notes, fmt.Sprintf("its LO (%.3f MHz, a quarter of the ring rate below the centre) is %.0f kHz from %.0f MHz, on the 20 MHz grid where a PLL spur hump was measured at the centre of the stream (gone with the LO 0.5 MHz away)",
			lo/1e6, math.Abs(lo-grid)/1e3, grid/1e6))
	}
	harm := math.Round(float64(centerHz)/crystalHz) * crystalHz
	if math.Abs(float64(centerHz)-harm) < float64(rate)/2 {
		notes = append(notes, fmt.Sprintf("the crystal's harmonic at %.0f MHz falls inside the band", harm/1e6))
	}
	return strings.Join(notes, "; ")
}

// iqsStartRE is the reply to IQS: ring rate, decimation, bits, shift, mode
// and the LO in megahertz.
var iqsStartRE = regexp.MustCompile(`^IQS ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+)$`)

// parseIQSStart checks an IQS reply against what was asked and returns the
// LO it names, in megahertz.
func parseIQSStart(line string, dec, bits, shift, mode int) (int, error) {
	m := iqsStartRE.FindStringSubmatch(line)
	if m == nil {
		return 0, fmt.Errorf("espsdr: IQS replied %q", line)
	}
	n := make([]int, 6)
	for i := range n {
		v, err := strconv.Atoi(m[i+1])
		if err != nil {
			return 0, fmt.Errorf("espsdr: IQS replied %q", line)
		}
		n[i] = v
	}
	if n[0] != streamRingHz || n[1] != dec || n[2] != bits || n[3] != shift || n[4] != mode {
		return 0, fmt.Errorf("espsdr: IQS started a %d S/s ring /%d at %d bits, shift %d, mode %d; asked for %d /%d at %d, shift %d, mode %d",
			n[0], n[1], n[2], n[3], n[4], streamRingHz, dec, bits, shift, mode)
	}
	return n[5], nil
}

// IQS1 frame flags.
const (
	// IQSGap: the board lost input before this frame (abandoned work).
	IQSGap = 1 << 0
	// IQSDropped: frames before this one were dropped (its output queue
	// was full: the host stopped reading).
	IQSDropped = 1 << 1
)

// iqsFrame is one IQS1 frame as received.
type iqsFrame struct {
	Seq     uint32
	Index   uint64 // output sample index of the first sample
	Samples int
	Bits    int
	Flags   byte
	Dec     int
	Gain    byte
	Shift   int
	Payload []byte
}

// iqsBytesPer is the payload bytes per sample at bits.
func iqsBytesPer(bits int) int {
	switch bits {
	case 16:
		return 4
	case 8:
		return 2
	default:
		return 1
	}
}

// decodeIQS appends a frame's samples, scaled to ±1, with Q negated back
// (the board sends (I, −Q)). 4-bit samples carry I in the low nibble and
// −Q in the high one, each signed.
func decodeIQS(f *iqsFrame, out []complex64) []complex64 {
	s := streamScale(f.Shift)
	p := f.Payload
	switch f.Bits {
	case 16:
		for j := range f.Samples {
			i := int16(binary.LittleEndian.Uint16(p[4*j:]))
			q := int16(binary.LittleEndian.Uint16(p[4*j+2:]))
			out = append(out, complex(float32(i)*s, -float32(q)*s))
		}
	case 8:
		for j := range f.Samples {
			out = append(out, complex(float32(int8(p[2*j]))*s, -float32(int8(p[2*j+1]))*s))
		}
	case 4:
		for j := range f.Samples {
			i := int8(p[j]<<4) >> 4
			q := int8(p[j]) >> 4
			out = append(out, complex(float32(i)*s, -float32(q)*s))
		}
	}
	return out
}

var iqsEndRE = regexp.MustCompile(`^IQSEND(?: [0-9]+){12}$`)

// iqsEndMax bounds an IQSEND line: twelve 20-digit fields and spaces.
const iqsEndMax = 7 + 12*21

// iqsDecoder splits the byte stream of one IQS run into frames and the end
// report (IQSEND, with SPECEND's twelve fields; its ffts field counts the
// input pairs lost to abandoned work). Anything else, or a frame whose
// header or CRC does not check, is skipped a byte at a time until the next
// record.
type iqsDecoder struct {
	bits, dec int
	buf       []byte
	crcErrors int
}

func newIQSDecoder(bits, dec int) *iqsDecoder {
	return &iqsDecoder{bits: bits, dec: dec}
}

// iqsEvent is one record: exactly one field is set.
type iqsEvent struct {
	frame *iqsFrame
	end   *SpectrumEnd
}

// feed takes bytes from the line and returns the records they complete.
// The end report is the last event of a run; bytes after it are dropped.
func (d *iqsDecoder) feed(p []byte) []iqsEvent {
	d.buf = append(d.buf, p...)
	var out []iqsEvent
	at := 0
	for len(d.buf)-at >= 4 {
		b := d.buf[at:]
		var used int
		var ev *iqsEvent
		switch string(b[:4]) {
		case "IQS1":
			used, ev = d.frame(b)
		case "IQSE":
			used, ev = d.end(b)
		default:
			used = 1
		}
		if used == 0 {
			break // wait for more bytes
		}
		at += used
		if ev != nil {
			out = append(out, *ev)
			if ev.end != nil {
				d.buf = d.buf[:0]
				return out
			}
		}
	}
	d.buf = append(d.buf[:0], d.buf[at:]...)
	return out
}

func (d *iqsDecoder) frame(b []byte) (int, *iqsEvent) {
	if len(b) < iqsHeaderBytes {
		return 0, nil
	}
	samples := int(binary.LittleEndian.Uint16(b[16:]))
	bits := int(b[18])
	dec := int(binary.LittleEndian.Uint16(b[20:]))
	n := samples * iqsBytesPer(bits)
	if bits != d.bits || dec != d.dec || samples == 0 || n > iqsPayloadMax {
		d.crcErrors++
		return 1, nil
	}
	size := iqsHeaderBytes + n + 4
	if len(b) < size {
		// An end report inside a frame's span: the frame was cut short.
		if i := bytes.Index(b, []byte("IQSEND ")); i > 0 {
			if j := bytes.IndexByte(b[i:], '\n'); j > 0 && iqsEndRE.Match(bytes.TrimRight(b[i:i+j], "\r")) {
				d.crcErrors++
				return i, nil
			}
		}
		return 0, nil
	}
	if crc32.ChecksumIEEE(b[:size-4]) != binary.LittleEndian.Uint32(b[size-4:size]) {
		d.crcErrors++
		return 1, nil
	}
	f := &iqsFrame{
		Seq:     binary.LittleEndian.Uint32(b[4:]),
		Index:   binary.LittleEndian.Uint64(b[8:]),
		Samples: samples,
		Bits:    bits,
		Flags:   b[19],
		Dec:     dec,
		Gain:    b[22],
		Shift:   int(b[23]),
		Payload: append([]byte(nil), b[iqsHeaderBytes:iqsHeaderBytes+n]...),
	}
	return size, &iqsEvent{frame: f}
}

func (d *iqsDecoder) end(b []byte) (int, *iqsEvent) {
	if len(b) < 7 {
		return 0, nil
	}
	if string(b[:7]) != "IQSEND " {
		return 1, nil
	}
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		if len(b) > iqsEndMax {
			return 1, nil
		}
		return 0, nil
	}
	line := strings.TrimRight(string(b[:i]), "\r")
	if !iqsEndRE.MatchString(line) {
		return 1, nil
	}
	var e SpectrumEnd
	for k, f := range strings.Fields(line)[1:] {
		v, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return 1, nil
		}
		e.Fields[k] = v
	}
	e.Status = uint32(min(e.Fields[0], math.MaxUint32))
	return i + 1, &iqsEvent{end: &e}
}

// mixAt shifts iq by −cyclesPerSample, its first sample being sample n0 of
// a run: the phase follows the sample index, so a stream mixed chunk by
// chunk, gaps included, stays coherent.
func mixAt(iq []complex64, cyclesPerSample float64, n0 uint64) {
	if cyclesPerSample == 0 {
		return
	}
	const anchor = 1024
	w := -2 * math.Pi * cyclesPerSample
	step := complex(math.Cos(w), math.Sin(w))
	for start := 0; start < len(iq); start += anchor {
		turns := cyclesPerSample * float64(n0+uint64(start))
		ph := -2 * math.Pi * (turns - math.Floor(turns))
		rot := complex(math.Cos(ph), math.Sin(ph))
		end := min(start+anchor, len(iq))
		for j := start; j < end; j++ {
			iq[j] = complex64(complex128(iq[j]) * rot)
			rot *= step
		}
	}
}
