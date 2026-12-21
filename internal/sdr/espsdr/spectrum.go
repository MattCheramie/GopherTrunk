package espsdr

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// On-chip spectra (the firmware's SPEC command, docs/spectrum.md upstream).
// The board computes FFTs of its own samples and sends one byte per bin, so
// a spectrum costs n bytes on the serial line where a burst of the same
// samples costs 2.5n, and on the ESP32-S3, C6, C61 and S31 the board keeps
// capturing between FFTs. Not tested on hardware yet.

// SpectrumProfile is one spectrum the board offers: an FFT size at a rate.
type SpectrumProfile struct {
	RateHz   uint32
	RateCode int
	Bins     int
	// Stride and UnitsPerFrame are the SPEC arguments the profile names.
	Stride, UnitsPerFrame int
	// Continuous is a board that keeps capturing between FFTs (ESP32-S3,
	// S31, and C6 / C61 at 256 bins on native USB); otherwise the board
	// stops capturing while it computes, and the spectra have gaps.
	Continuous bool
}

// SpectrumInfo is a board's SPECINFO? reply. It describes the connection
// it was asked on: a C6 offers continuous spectra on native USB and
// snapshots over a UART.
type SpectrumInfo struct {
	Continuous bool
	Transports []string
	Profiles   []SpectrumProfile
}

// ParseSpectrumInfo parses a SPECINFO? reply: "SPECINFO" and a JSON object
// whose profiles are [rate_hz, rate_code, fft_bins, stride, units_per_frame]
// with an optional sixth field, continuous, that a five-field profile takes
// from the top level.
func ParseSpectrumInfo(line string) (SpectrumInfo, error) {
	body, ok := strings.CutPrefix(line, "SPECINFO ")
	if !ok {
		return SpectrumInfo{}, fmt.Errorf("espsdr: not a SPECINFO reply: %q", line)
	}
	return parseSpectrumInfoBody(body)
}

// parseSpectrumInfoBody reads the JSON; a profile field may be a number or,
// for the continuous flag, a boolean.
func parseSpectrumInfoBody(body string) (SpectrumInfo, error) {
	var raw struct {
		Continuous bool     `json:"continuous"`
		Transports []string `json:"transports"`
		Profiles   [][]any  `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return SpectrumInfo{}, fmt.Errorf("espsdr: SPECINFO: %w", err)
	}
	info := SpectrumInfo{Continuous: raw.Continuous, Transports: raw.Transports}
	for _, p := range raw.Profiles {
		nums := make([]json.Number, len(p))
		for i, v := range p {
			switch v := v.(type) {
			case float64:
				nums[i] = json.Number(strconv.FormatFloat(v, 'f', -1, 64))
			case bool:
				nums[i] = "0"
				if v {
					nums[i] = "1"
				}
			default:
				return SpectrumInfo{}, fmt.Errorf("espsdr: SPECINFO: profile field %v is neither a number nor a boolean", v)
			}
		}
		prof, err := spectrumProfile(nums, raw.Continuous)
		if err != nil {
			return SpectrumInfo{}, err
		}
		info.Profiles = append(info.Profiles, prof)
	}
	return info, nil
}

func spectrumProfile(p []json.Number, continuous bool) (SpectrumProfile, error) {
	if len(p) != 5 && len(p) != 6 {
		return SpectrumProfile{}, fmt.Errorf("espsdr: SPECINFO: a profile has %d fields, want 5 or 6", len(p))
	}
	v := make([]int64, len(p))
	for i, n := range p {
		x, err := n.Int64()
		if err != nil || x < 0 {
			return SpectrumProfile{}, fmt.Errorf("espsdr: SPECINFO: profile field %q is not a count", n)
		}
		v[i] = x
	}
	if v[0] == 0 || v[0] > math.MaxUint32 || v[2] < 2 || v[2]&(v[2]-1) != 0 || v[2] > 1<<16 {
		return SpectrumProfile{}, fmt.Errorf("espsdr: SPECINFO: profile %v names no rate or a size that is not a power of two", v)
	}
	prof := SpectrumProfile{
		RateHz: uint32(v[0]), RateCode: int(v[1]), Bins: int(v[2]),
		Stride: int(v[3]), UnitsPerFrame: int(v[4]), Continuous: continuous,
	}
	if len(v) == 6 {
		prof.Continuous = v[5] != 0
	}
	return prof, nil
}

// Profile finds the profile for n bins at rate.
func (i SpectrumInfo) Profile(rate uint32, n int) (SpectrumProfile, bool) {
	for _, p := range i.Profiles {
		if p.RateHz == rate && p.Bins == n {
			return p, true
		}
	}
	return SpectrumProfile{}, false
}

// Sizes lists the FFT sizes offered at rate, smallest first.
func (i SpectrumInfo) Sizes(rate uint32) []int {
	var out []int
	for _, p := range i.Profiles {
		if p.RateHz == rate && !slices.Contains(out, p.Bins) {
			out = append(out, p.Bins)
		}
	}
	slices.Sort(out)
	return out
}

// Frame flag bits (SPC1 byte 22).
const (
	SpectrumMaxHold   = 1 << 0 // maximum detector (else the mean)
	SpectrumSkipped   = 1 << 1 // the board skipped processing it could not finish
	SpectrumPriorDrop = 1 << 2 // an earlier frame was dropped on the way out
	SpectrumGaps      = 1 << 3 // the board stopped capturing between FFTs
)

// SpectrumFrame is one SPC1 frame: the power of each bin, averaged (or held
// at its maximum) over FFTs FFTs, as the board computed it.
type SpectrumFrame struct {
	Seq         uint32
	FirstSample uint64 // sample index of the first FFT (wall time on a snapshot board)
	Samples     uint32 // samples the frame spans
	FFTs        int
	Flags       byte
	Gain        byte   // gain metadata from the first sample word
	Drops       uint16 // frames dropped on the board so far (saturating)
	// Codes are the board's bins in its own FFT order (bin 0 is DC), each
	// 20·log10 of |FFT(I+jQ)|² with the samples as the board holds them
	// (Q not yet negated), Hann-windowed and scaled as a Q15 FFT, clamped
	// to 0..255. Code 0 is the floor, not the absence of energy.
	Codes []byte
	// CenterHz is the board's LO as the air sees it (whole megahertz, the
	// crystal error applied); SampleRateHz is the rate the FFTs ran at.
	CenterHz     uint64
	SampleRateHz uint32
	Time         time.Time
}

// spectrumDBOffset maps a code's 10·log10|X|² (code/2) to the dB that
// spectrum.PowerDB gives for the same samples: |X_board|² is
// |FFT(IQ10·64·w)|² / n², and PowerDB is |FFT(s·w)|² / (n·Σw²) with
// s = IQ10/512 and Σw² = 3n/8 for the board's periodic Hann window, so
// PowerDB = |X_board|² · 8 / (3 · 2³⁰): a full-scale tone reads -1.76 dB on
// both paths.
var spectrumDBOffset = 10 * math.Log10(8.0/3.0/(1<<30))

// PowerDB writes the frame as spectrum.PowerDB would compute it from the
// host's samples: DC in the middle (dst[len/2]), the host's orientation
// (the board's Q negated, so each bin is mirrored), and GopherTrunk's
// Hann-window power normalization. len(dst) must equal len(f.Codes).
func (f SpectrumFrame) PowerDB(dst []float32) {
	n := len(f.Codes)
	half := n / 2
	for j := range n {
		dst[j] = float32(float64(f.Codes[(half-j+n)%n])/2 + spectrumDBOffset)
	}
}

// SpectrumEnd is a SPECEND report: the twelve fields the board sends when a
// spectrum stream stops.
type SpectrumEnd struct {
	// Status is 0 for a normal stop; anything else is a failure (1: a
	// capture failed; 7: the host stopped reading).
	Status uint32
	// Fields are all twelve, in the board's order: status, detail, units,
	// pairs, elapsed_us, late_max, work_max_cycles, frames, drops,
	// abandoned, ffts, stopped_by_host.
	Fields [12]uint64
}

// StoppedByHost reports whether the stream ended because the host asked.
func (e SpectrumEnd) StoppedByHost() bool { return e.Fields[11] != 0 }

func (e SpectrumEnd) String() string {
	return fmt.Sprintf("status %d after %d frames, %d FFTs, %d abandoned", e.Status, e.Fields[7], e.Fields[10], e.Fields[9])
}

// SpectrumStats is an SPS1 record (firmware with SPECSTAT, when asked).
type SpectrumStats struct {
	Core0Load, Core1Load float64 // per cent of the time processing captures
	Coverage             float64 // per cent of the samples the FFTs analysed
	Flags                uint16
	HeapFree, HeapLarge  uint32
	Abandoned, Drops     uint32
	LateMax              uint16
	QueueFill            float64 // per cent
	FFTsPerSecond        uint32
}

const (
	spcHeaderBytes = 28
	sps1Bytes      = 40
	// specEndMax bounds a SPECEND line: twelve 20-digit fields and spaces.
	specEndMax = 8 + 12*21
)

var specEndRE = regexp.MustCompile(`^SPECEND(?: [0-9]+){12}$`)

// spectrumDecoder splits the byte stream of one SPEC run into frames,
// statistics and the end report. Anything else, or a record whose length,
// marker bytes or CRC do not check, is skipped a byte at a time until the
// next record.
type spectrumDecoder struct {
	n         int
	log2n     byte
	buf       []byte
	crcErrors int
}

func newSpectrumDecoder(n int) *spectrumDecoder {
	return &spectrumDecoder{n: n, log2n: byte(bits.TrailingZeros(uint(n)))}
}

// spectrumEvent is one record: exactly one field is set.
type spectrumEvent struct {
	frame *SpectrumFrame
	stats *SpectrumStats
	end   *SpectrumEnd
}

// feed takes bytes from the line and returns the records they complete. An
// end report is the last event a run produces; bytes after it are dropped.
func (d *spectrumDecoder) feed(p []byte) []spectrumEvent {
	d.buf = append(d.buf, p...)
	var out []spectrumEvent
	at := 0
	for len(d.buf)-at >= 4 {
		b := d.buf[at:]
		var used int
		var ev *spectrumEvent
		switch string(b[:4]) {
		case "SPC1":
			used, ev = d.frame(b)
		case "SPS1":
			used, ev = d.stats(b)
		case "SPEC":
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

func (d *spectrumDecoder) frame(b []byte) (int, *spectrumEvent) {
	size := spcHeaderBytes + d.n + 4
	if len(b) < size {
		// An end report inside a frame's span: the frame was cut short.
		if i := bytes.Index(b, []byte("SPECEND ")); i > 0 {
			if j := bytes.IndexByte(b[i:], '\n'); j > 0 && specEndRE.Match(bytes.TrimRight(b[i:i+j], "\r")) {
				d.crcErrors++
				return i, nil
			}
		}
		return 0, nil
	}
	if b[26] != d.log2n || b[27] != 2 ||
		crc32.ChecksumIEEE(b[:size-4]) != binary.LittleEndian.Uint32(b[size-4:size]) {
		d.crcErrors++
		return 1, nil
	}
	f := &SpectrumFrame{
		Seq:         binary.LittleEndian.Uint32(b[4:]),
		FirstSample: binary.LittleEndian.Uint64(b[8:]),
		Samples:     binary.LittleEndian.Uint32(b[16:]),
		FFTs:        int(binary.LittleEndian.Uint16(b[20:])),
		Flags:       b[22],
		Gain:        b[23],
		Drops:       binary.LittleEndian.Uint16(b[24:]),
		Codes:       append([]byte(nil), b[spcHeaderBytes:spcHeaderBytes+d.n]...),
	}
	return size, &spectrumEvent{frame: f}
}

func (d *spectrumDecoder) stats(b []byte) (int, *spectrumEvent) {
	if len(b) < sps1Bytes {
		return 0, nil
	}
	if crc32.ChecksumIEEE(b[:36]) != binary.LittleEndian.Uint32(b[36:40]) {
		d.crcErrors++
		return 1, nil
	}
	u16 := func(at int) uint16 { return binary.LittleEndian.Uint16(b[at:]) }
	u32 := func(at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }
	s := &SpectrumStats{
		Core0Load: float64(u16(4)) / 10, Core1Load: float64(u16(6)) / 10,
		Coverage: float64(u16(8)) / 10, Flags: u16(10),
		HeapFree: u32(12), HeapLarge: u32(16), Abandoned: u32(20), Drops: u32(24),
		LateMax: u16(28), QueueFill: float64(u16(30)) / 10, FFTsPerSecond: u32(32),
	}
	return sps1Bytes, &spectrumEvent{stats: s}
}

func (d *spectrumDecoder) end(b []byte) (int, *spectrumEvent) {
	if len(b) < 8 {
		return 0, nil
	}
	if string(b[:8]) != "SPECEND " {
		return 1, nil
	}
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		if len(b) > specEndMax {
			return 1, nil
		}
		return 0, nil
	}
	line := strings.TrimRight(string(b[:i]), "\r")
	if !specEndRE.MatchString(line) {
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
	return i + 1, &spectrumEvent{end: &e}
}

// specStartRE is the reply to SPEC: bins, rate, unit pairs and the LO in
// megahertz.
var specStartRE = regexp.MustCompile(`^SPEC ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+)$`)

// parseSpectrumStart checks a SPEC reply against what was asked and returns
// the LO it names, in megahertz.
func parseSpectrumStart(line string, n int, rate uint32) (int, error) {
	m := specStartRE.FindStringSubmatch(line)
	if m == nil {
		return 0, fmt.Errorf("espsdr: SPEC replied %q", line)
	}
	bins, _ := strconv.Atoi(m[1])
	hz, _ := strconv.ParseUint(m[2], 10, 32)
	mhz, _ := strconv.Atoi(m[4])
	if bins != n || uint32(hz) != rate {
		return 0, fmt.Errorf("espsdr: SPEC started %d bins at %d S/s, asked for %d at %d", bins, hz, n, rate)
	}
	return mhz, nil
}

// codePower is each code's |X|² (code/2 = 10·log10|X|²).
var codePower = func() (t [256]float64) {
	for c := range t {
		t[c] = math.Pow(10, float64(c)/20)
	}
	return t
}()

// SpectrumAverager averages frames' bin powers, weighted by the FFTs each
// one holds, until Emit: a board can send hundreds of frames a second, far
// more than a display draws, and averaging keeps what dropping would lose.
// A frame of another size, LO or rate starts the average again.
type SpectrumAverager struct {
	acc      []float64
	ffts     int
	centerHz uint64
	rate     uint32
	last     time.Time
}

// Add folds f into the average.
func (a *SpectrumAverager) Add(f SpectrumFrame) {
	if len(a.acc) != len(f.Codes) || a.centerHz != f.CenterHz || a.rate != f.SampleRateHz {
		a.acc = make([]float64, len(f.Codes))
		a.ffts = 0
		a.centerHz, a.rate = f.CenterHz, f.SampleRateHz
	}
	w := float64(max(f.FFTs, 1))
	for k, c := range f.Codes {
		a.acc[k] += codePower[c] * w
	}
	a.ffts += max(f.FFTs, 1)
	a.last = f.Time
}

// FFTs is how many FFTs the average holds.
func (a *SpectrumAverager) FFTs() int { return a.ffts }

// Emit writes the average as SpectrumFrame.PowerDB lays a frame out (DC in
// the middle, the host's orientation, GopherTrunk's dB), starts a new
// average, and returns the frame's LO, rate and the time of its last frame.
// len(dst) must be the frames' size; an empty average writes nothing.
func (a *SpectrumAverager) Emit(dst []float32) (centerHz uint64, rate uint32, at time.Time) {
	n := len(a.acc)
	if a.ffts == 0 || len(dst) != n {
		return a.centerHz, a.rate, a.last
	}
	half := n / 2
	for j := range n {
		p := a.acc[(half-j+n)%n] / float64(a.ffts)
		if p < 1 {
			p = 1 // code 0: the floor
		}
		dst[j] = float32(10*math.Log10(p) + spectrumDBOffset)
	}
	clear(a.acc)
	a.ffts = 0
	return a.centerHz, a.rate, a.last
}
