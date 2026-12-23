// Package espsdrtest is a fake ESP-SDR board for tests: it answers the
// burst protocol the way the stock firmware does, over an in-memory serial
// line, and records every line it does not fully understand so a test can
// fail on it. It does not import espsdr: its encoder is its own statement
// of the protocol (the rate-code table and the (I, −Q) packing included).
package espsdrtest

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// queue is one direction of a fake serial line: a buffer the writer never
// blocks on (a real port has driver buffers), read with a deadline.
type queue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newQueue() *queue {
	q := &queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) write(b []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return 0, os.ErrClosed
	}
	q.buf.Write(b)
	q.cond.Broadcast()
	return len(b), nil
}

// read waits for data until deadline (zero: for ever).
func (q *queue) read(b []byte, deadline time.Time) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var timer *time.Timer
	if !deadline.IsZero() {
		timer = time.AfterFunc(time.Until(deadline), func() {
			q.mu.Lock()
			q.cond.Broadcast()
			q.mu.Unlock()
		})
		defer timer.Stop()
	}
	for q.buf.Len() == 0 {
		if q.closed {
			return 0, io.EOF
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, os.ErrDeadlineExceeded
		}
		q.cond.Wait()
	}
	return q.buf.Read(b)
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// HostPort is the host's end of the line to a Board.
type HostPort struct {
	b          *Board
	baud       int
	mu         sync.Mutex
	rdl        time.Time
	closedOnce sync.Once
}

func (p *HostPort) Read(b []byte) (int, error) {
	p.mu.Lock()
	dl := p.rdl
	p.mu.Unlock()
	n, err := p.b.toHost.read(b, dl)
	if errors.Is(err, io.EOF) {
		return n, serialport.ErrGone
	}
	return n, err
}

func (p *HostPort) Write(b []byte) (int, error) {
	if p.b.hostBaud() != p.b.Baud && !p.b.Native {
		// A wrong rate garbles what the board hears: it reads nothing.
		return len(b), nil
	}
	return p.b.toBoard.write(b)
}

func (p *HostPort) SetReadDeadline(t time.Time) error {
	p.mu.Lock()
	p.rdl = t
	p.mu.Unlock()
	return nil
}
func (p *HostPort) SetWriteDeadline(time.Time) error { return nil }
func (p *HostPort) SetBaud(b int) error {
	p.b.mu.Lock()
	p.b.openBaud = b
	p.b.mu.Unlock()
	return nil
}
func (p *HostPort) SetDTR(on bool) error { p.b.line("DTR", on); return nil }
func (p *HostPort) SetRTS(on bool) error { p.b.line("RTS", on); return nil }
func (p *HostPort) DiscardInput() error  { return nil }
func (p *HostPort) Close() error {
	p.closedOnce.Do(func() { p.b.portClosed() })
	return nil
}

// Board answers the burst protocol the way the stock firmware does, and
// refuses anything else: every line it does not fully understand is
// recorded, and the test fails on it unless it asked for that.
type Board struct {
	t testing.TB

	// What the board reports.
	Info, Caps, Limits, Version, Transport, RangeLine string
	GainMax                                           int

	// The air: a tone at ToneHz (RF) of amplitude ToneAmp, any Tones
	// besides, white noise of RMS Noise, plus a DC offset the receiver adds
	// at its LO.
	ToneHz  float64
	ToneAmp float64
	Tones   []Tone
	Noise   float64
	DC      complex128

	// BandwidthMin / BandwidthMax are the BANDWIDTH values it takes (and 0).
	BandwidthMin, BandwidthMax int

	// Lock, when set, lists the MHz ranges (both ends included) where its
	// PLL locks. A FREQ outside them is answered OK, as the firmware
	// answers every tune in its accepted range, but the LO stays where it
	// last locked: one way a failed lock can look (the firmware reports
	// none, and what the stock firmware's LO does then is not known).
	Lock [][2]int

	// Faults.
	Baud           int  // the UART rate it runs at
	Native         bool // a native USB port: the host's rate does not matter
	SilentTillJTAG bool // silent until DTR falls while RTS is high
	CorruptCRC     int  // captures to send with a wrong CRC
	StallPayload   int  // captures to send only half of, then stall
	ErrReplies     []string
	PPM            float64 // crystal error: LO and sample clock run (1+ppm·10⁻⁶) fast

	// GPIOPins are the spare outputs GPIO? offers (every one starts at Z,
	// as at the chip's boot); GPIOFailIO answers the next sets with
	// ERR gpio_io.
	GPIOPins   []int
	GPIOFailIO int

	// SpecInfo is the SPECINFO? reply; empty answers ERR command.
	SpecInfo string
	// Spectrum faults, each for the next runs or frames.
	SpecNoEnd        int // stops answered with no SPECEND (the end is lost)
	SpecCorruptFrame int // frames sent with a wrong CRC
	SpecEndOnOwn     int // runs the board ends itself (status 7) after SpecEndAfter frames
	SpecEndAfter     int

	// The continuous stream (IQS, ESP32-S3 on native USB).
	// IQSFirstIndex is the sample index each run starts at (the firmware's
	// comes from the ring position, so it need not be 0).
	IQSFirstIndex uint64
	// IQSGain is the gain byte the frames carry.
	IQSGain byte
	// Stream faults, each for the next frames or runs.
	IQSDropFrames   int // frames not sent (the index jumps; the next carries flag bit 1)
	IQSCorruptFrame int // frames sent with a wrong CRC
	IQSEndOnOwn     int // runs the board ends itself (status 7) after IQSEndAfter frames
	IQSEndAfter     int
	IQSNoEnd        int // stops answered with no IQSEND

	toHost, toBoard *queue

	mu         sync.Mutex
	openBaud   int
	commands   []string
	lines      []string // "DTR=0", "RTS=1", in order
	dtr, rts   bool
	unexpected []string
	freqMHz    int // FREQ last asked for
	specRuns   int // SPEC commands run
	specFrames int // SPC1 frames sent
	iqsRuns    int // IQS commands run
	iqsFrames  int // IQS1 frames sent
	iqsSamples uint64
	fofs       int // FOFS last set, kHz: applied from the next FREQ
	loKHz      int // the PLL offset the LO was tuned with
	loMHz      int // where the LO is
	bwMHz      int // last BANDWIDTH; 0 the widest
	gpio       map[int]string
	rng        *rand.Rand
	rateCode   int
	silent     bool
	closed     bool
	serving    bool
	done       bool
}

func NewBoard(t testing.TB) *Board {
	b := &Board{
		t:            t,
		Info:         "S3SDR 6 burst 16380",
		Caps:         "CAPS VERSION GPIO SPEC SPECN SPECCAPS SPECSTAT DCT UARTBAUD RXLIMITS SERIALLEASE TUNEEXT RX40 RX16 LPFANA GAIN HWAGC IQ8",
		Limits:       `LIMITS {"gain":[0,82,1],"bandwidth":[13,69,1,0],"rates":[80000000,40000000,16000000],"bits":[8,10]}`,
		Version:      `VERSION {"revision":"3ab3b65","build_date":"2026-11-16","build_timestamp":"2026-11-16T21:13:26Z","profile":"esp32s3"}`,
		Transport:    "TRANSPORT USB 0",
		RangeLine:    "RANGE 100 6000 1",
		GainMax:      82,
		ToneHz:       2_440_300_000,
		ToneAmp:      0.5,
		DC:           complex(0.1, -0.05),
		Baud:         2_000_000,
		Native:       true,
		toHost:       newQueue(),
		toBoard:      newQueue(),
		freqMHz:      2412,
		loMHz:        2412,
		rng:          rand.New(rand.NewPCG(1, 2)),
		BandwidthMin: 13,
		BandwidthMax: 69,
		GPIOPins:     []int{1, 2, 4, 5, 14, 21},
		// The S3's continuous profiles on native USB: three rates, four sizes.
		SpecInfo: `SPECINFO {"continuous":true,"transports":["USB"],"profiles":[` +
			`[80000000,0,256,1,1,1],[80000000,0,512,1,1,1],[80000000,0,1024,1,1,1],[80000000,0,2048,1,1,1],` +
			`[40000000,1,256,1,1,1],[40000000,1,512,1,1,1],[40000000,1,1024,1,1,1],[40000000,1,2048,1,1,1],` +
			`[16000000,6,256,1,1,1],[16000000,6,512,1,1,1],[16000000,6,1024,1,1,1],[16000000,6,2048,1,1,1]]}`,
	}
	t.Cleanup(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.done = true
		for _, u := range b.unexpected {
			t.Errorf("fake board got a line it does not understand: %q", u)
		}
	})
	return b
}

// Open is a fresh line to the board at baud, as opening its serial port
// would be: DTR and RTS asserted, the board's input and output emptied.
func (b *Board) Open(name string, baud int) (*HostPort, error) {
	b.mu.Lock()
	b.openBaud = baud
	b.dtr, b.rts = true, true // as a system leaves them on open
	b.silent = b.SilentTillJTAG
	b.toHost, b.toBoard = newQueue(), newQueue()
	b.closed = false
	start := !b.serving
	b.serving = true
	b.mu.Unlock()
	if start {
		go b.serve()
	}
	return &HostPort{b: b, baud: baud}, nil
}

func (b *Board) hostBaud() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openBaud
}

func (b *Board) line(name string, on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := map[bool]string{true: "1", false: "0"}[on]
	b.lines = append(b.lines, name+"="+v)
	switch name {
	case "DTR":
		if b.dtr && !on && b.rts {
			b.silent = false // USB Serial/JTAG chip reset
		}
		b.dtr = on
	case "RTS":
		b.rts = on
	}
}

func (b *Board) portClosed() {
	b.mu.Lock()
	b.closed = true
	tb, th := b.toBoard, b.toHost
	b.mu.Unlock()
	tb.close()
	th.close()
}

func (b *Board) Commands() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.commands...)
}

func (b *Board) Lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.lines...)
}

// serve reads command lines and answers them, for as long as test lines
// are opened.
func (b *Board) serve() {
	var pending []byte
	buf := make([]byte, 4096)
	for {
		b.mu.Lock()
		in := b.toBoard
		closed, done := b.closed, b.done
		b.mu.Unlock()
		if done {
			return
		}
		if closed {
			time.Sleep(time.Millisecond)
			b.mu.Lock()
			reopened := !b.closed
			b.mu.Unlock()
			if !reopened {
				continue
			}
			pending = nil
			continue
		}
		n, err := in.read(buf, time.Now().Add(20*time.Millisecond))
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		pending = append(pending, buf[:n]...)
		for {
			i := bytes.IndexByte(pending, '\n')
			if i < 0 {
				break
			}
			line := strings.TrimSuffix(string(pending[:i]), "\r")
			pending = pending[i+1:]
			if line == "" {
				continue
			}
			b.mu.Lock()
			silent := b.silent
			b.mu.Unlock()
			if silent {
				continue
			}
			if strings.HasPrefix(line, "SPEC ") {
				pending = b.spectrum(line, pending, in)
				continue
			}
			if strings.HasPrefix(line, "IQS ") {
				pending = b.iqStream(line, pending, in)
				continue
			}
			b.handle(line)
		}
	}
}

func (b *Board) send(s string) {
	b.mu.Lock()
	q := b.toHost
	b.mu.Unlock()
	_, _ = q.write([]byte(s))
}

// rateCodes is the firmware's rate-code table (docs/protocol.md).
var rateCodes = [...]float64{80e6, 40e6, 20e6, 10e6, 8e6, 4e6, 16e6, 32e6, 32e6 / 3, 6.4e6}

// SetErrReplies makes the next captures answer with these ERR lines.
func (b *Board) SetErrReplies(r ...string) {
	b.mu.Lock()
	b.ErrReplies = append([]string(nil), r...)
	b.mu.Unlock()
}

// SetCorruptCRC makes the next n captures carry a wrong CRC.
func (b *Board) SetCorruptCRC(n int) {
	b.mu.Lock()
	b.CorruptCRC = n
	b.mu.Unlock()
}

// SetStallPayload makes the next n captures stop halfway through their data.
func (b *Board) SetStallPayload(n int) {
	b.mu.Lock()
	b.StallPayload = n
	b.mu.Unlock()
}

var (
	syncRE = regexp.MustCompile(`^SYNC ([0-9]+)$`)
	freqRE = regexp.MustCompile(`^FREQ ([0-9]+)$`)
	capRE  = regexp.MustCompile(`^CAP(16|20) ([0-9]+) ([0-9]+)$`)
	bwRE   = regexp.MustCompile(`^BANDWIDTH ([0-9]+)$`)
	gainRE = regexp.MustCompile(`^GAIN MANUAL ([0-9]+)$`)
	fofsRE = regexp.MustCompile(`^FOFS (-?[0-9]+)$`)
	gpioRE = regexp.MustCompile(`^GPIO `)
	// gpioSetRE is the one form the firmware takes (burst_gpio.c compares
	// the line with its canonical rendering): no leading zero, upper-case
	// Z, single spaces.
	gpioSetRE = regexp.MustCompile(`^GPIO (0|[1-9][0-9]*) ([Z01])$`)
)

// gpioList is the GPIO? reply, pins by number. b.mu is not held.
func (b *Board) gpioList() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := "GPIO"
	for _, p := range slices.Sorted(slices.Values(b.GPIOPins)) {
		st := b.gpio[p]
		if st == "" {
			st = "Z"
		}
		out += fmt.Sprintf(" %d:%s", p, st)
	}
	return out
}

// setGPIO answers GPIO <pin> <state> as burst_gpio.c does: ERR gpio_args
// for anything but an offered pin in the canonical form.
func (b *Board) setGPIO(line string) {
	m := gpioSetRE.FindStringSubmatch(line)
	b.mu.Lock()
	if m == nil {
		b.unexpected = append(b.unexpected, line)
		b.mu.Unlock()
		b.send("ERR gpio_args\n")
		return
	}
	pin, _ := strconv.Atoi(m[1])
	if !slices.Contains(b.GPIOPins, pin) {
		b.mu.Unlock()
		b.send("ERR gpio_args\n")
		return
	}
	if b.GPIOFailIO > 0 {
		b.GPIOFailIO--
		b.mu.Unlock()
		b.send("ERR gpio_io\n")
		return
	}
	if b.gpio == nil {
		b.gpio = map[int]string{}
	}
	b.gpio[pin] = m[2]
	b.mu.Unlock()
	b.send(fmt.Sprintf("OK GPIO %d %s\n", pin, m[2]))
}

// GPIO reports how each offered pin is driven: "Z", "0" or "1".
func (b *Board) GPIO() map[int]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[int]string{}
	for _, p := range b.GPIOPins {
		out[p] = "Z"
		if st := b.gpio[p]; st != "" {
			out[p] = st
		}
	}
	return out
}

// Reboot restarts the chip as a reset through the serial port's control
// lines would: every GPIO goes back to Z.
func (b *Board) Reboot() {
	b.mu.Lock()
	b.gpio = nil
	b.mu.Unlock()
}

func (b *Board) handle(line string) {
	b.mu.Lock()
	b.commands = append(b.commands, line)
	b.mu.Unlock()
	switch {
	case syncRE.MatchString(line):
		b.send(line + "\n")
	case line == "INFO":
		b.send(b.Info + "\n")
	case line == "CAPS":
		b.send(b.Caps + "\n")
	case line == "TRANSPORT?":
		b.send(b.Transport + "\n")
	case line == "RANGE?":
		b.send(b.RangeLine + "\n")
	case line == "LIMITS?":
		b.send(b.Limits + "\n")
	case line == "GAIN?":
		b.send(fmt.Sprintf("GAIN HARDWARE -1 0 %d 0\n", b.GainMax))
	case line == "VERSION?":
		if b.Version == "" {
			b.send("ERR command\n")
		} else {
			b.send(b.Version + "\n")
		}
	case line == "SPECINFO?":
		if b.SpecInfo == "" {
			b.reject(line)
			return
		}
		b.send(b.SpecInfo + "\n")
	case line == "GPIO?" && strings.Contains(b.Caps+" ", " GPIO "):
		b.send(b.gpioList() + "\n")
	case gpioRE.MatchString(line) && strings.Contains(b.Caps+" ", " GPIO "):
		b.setGPIO(line)
	case line == "RELEASE", line == "GAIN HARDWARE":
		b.send("OK\n")
	case gainRE.MatchString(line):
		n, _ := strconv.Atoi(gainRE.FindStringSubmatch(line)[1])
		if n > b.GainMax {
			b.reject(line)
			return
		}
		b.send("OK\n")
	case bwRE.MatchString(line):
		n, _ := strconv.Atoi(bwRE.FindStringSubmatch(line)[1])
		if n != 0 && (n < b.BandwidthMin || n > b.BandwidthMax) {
			b.reject(line)
			return
		}
		b.mu.Lock()
		b.bwMHz = n
		b.mu.Unlock()
		b.send("OK\n")
	case freqRE.MatchString(line):
		n, _ := strconv.Atoi(freqRE.FindStringSubmatch(line)[1])
		if n < 100 || n > 6000 {
			b.reject(line)
			return
		}
		b.mu.Lock()
		b.freqMHz = n
		if b.locks(n) {
			b.loMHz, b.loKHz = n, b.fofs
		}
		b.mu.Unlock()
		b.send("OK\n")
	case fofsRE.MatchString(line) && strings.HasPrefix(b.Info, "S3SDR "):
		// The S3's PLL offset, applied from the next tune.
		n, err := strconv.Atoi(fofsRE.FindStringSubmatch(line)[1])
		if err != nil || n < -1000 || n > 1000 {
			b.send("ERR args\n")
			return
		}
		b.mu.Lock()
		b.fofs = n
		b.mu.Unlock()
		b.send("OK\n")
	case capRE.MatchString(line):
		m := capRE.FindStringSubmatch(line)
		bits := map[string]int{"16": 8, "20": 10}[m[1]]
		n, _ := strconv.Atoi(m[2])
		code, _ := strconv.Atoi(m[3])
		if n < 256 || n > 16380 || code > 9 {
			b.reject(line)
			return
		}
		b.capture(n, code, bits)
	default:
		b.reject(line)
	}
}

// Tone is a carrier on the fake board's air.
type Tone struct {
	Hz, Amp float64
}

// locks reports whether the PLL locks at mhz (always, without Lock).
func (b *Board) locks(mhz int) bool {
	if len(b.Lock) == 0 {
		return true
	}
	for _, r := range b.Lock {
		if mhz >= r[0] && mhz <= r[1] {
			return true
		}
	}
	return false
}

// SetTones replaces the extra tones while the board runs.
func (b *Board) SetTones(t ...Tone) {
	b.mu.Lock()
	b.Tones = t
	b.mu.Unlock()
}

func clampInt(v, lim int) int {
	return max(-lim, min(lim, v))
}

func (b *Board) reject(line string) {
	b.mu.Lock()
	b.unexpected = append(b.unexpected, line)
	b.mu.Unlock()
	b.send("ERR command\n")
}

// capture sends a burst of the air as the firmware would: (I, −Q), with a
// CRC-32 over the payload.
func (b *Board) capture(n, code, bits int) {
	b.mu.Lock()
	if len(b.ErrReplies) > 0 {
		r := b.ErrReplies[0]
		b.ErrReplies = b.ErrReplies[1:]
		b.mu.Unlock()
		b.send(r + "\n")
		return
	}
	corrupt := b.CorruptCRC > 0
	if corrupt {
		b.CorruptCRC--
	}
	stall := b.StallPayload > 0
	if stall {
		b.StallPayload--
	}
	b.mu.Unlock()
	iq := b.air(n, code, bits)
	rate := float64(rateCodes[code]) * (1 + b.PPM*1e-6)
	payload := make([]byte, (n*bits*2+7)/8)
	var acc uint64
	held, k := 0, 0
	for j := range n {
		i, q := iq[2*j], iq[2*j+1]
		if bits == 8 {
			payload[2*j], payload[2*j+1] = byte(int8(i)), byte(int8(q))
			continue
		}
		acc |= uint64(uint32(i)&0x3ff|(uint32(q)&0x3ff)<<10) << held
		held += 20
		for held >= 8 {
			payload[k] = byte(acc)
			k++
			acc >>= 8
			held -= 8
		}
	}
	if held > 0 {
		payload[k] = byte(acc)
	}
	crc := crc32.ChecksumIEEE(payload)
	if corrupt {
		crc ^= 1
	}
	b.send(fmt.Sprintf("DATA %d %x %d\n", n, crc, int(float64(n)/rate*1e6)))
	if stall {
		b.send(string(payload[:len(payload)/2]))
		return
	}
	b.send(string(payload))
}

// air is n samples of what the board's converter sees at rate code code, as
// the integers the firmware holds: (I, -Q) pairs at bits per component. The
// tones the analog filter passes, noise, and the DC offset at the LO.
func (b *Board) air(n, code, bits int) []int {
	b.mu.Lock()
	scaleClock := 1 + b.PPM*1e-6
	lo := (float64(b.loMHz)*1e6 + float64(b.loKHz)*1e3) * scaleClock
	// The analog filter: a tone outside the set bandwidth never reaches
	// the converter (an ideal brick wall; the widest when none is set).
	bw := b.bwMHz
	if bw == 0 {
		bw = b.BandwidthMax
	}
	var tones []Tone
	for _, t := range append([]Tone{{Hz: b.ToneHz, Amp: b.ToneAmp}}, b.Tones...) {
		if math.Abs(t.Hz-lo) <= float64(bw)*1e6/2 {
			tones = append(tones, t)
		}
	}
	noise := make([]complex128, n)
	for j := range noise {
		noise[j] = complex(b.rng.NormFloat64(), b.rng.NormFloat64()) * complex(b.Noise/math.Sqrt2, 0)
	}
	dc := b.DC
	b.mu.Unlock()
	rate := float64(rateCodes[code]) * scaleClock
	freqs := make([]float64, len(tones))
	for i, t := range tones {
		freqs[i] = (t.Hz - lo) / rate
	}
	scale := 511.0
	if bits == 8 {
		scale = 127
	}
	out := make([]int, 2*n)
	for j := range n {
		s := dc + noise[j]
		for i, t := range tones {
			ph := 2 * math.Pi * freqs[i] * float64(j)
			s += complex(t.Amp*math.Cos(ph), t.Amp*math.Sin(ph))
		}
		out[2*j] = clampInt(int(math.Round(real(s)*scale)), int(scale))
		out[2*j+1] = -clampInt(int(math.Round(imag(s)*scale)), int(scale))
	}
	return out
}

// SetSpecNoEnd makes the next n stops send no SPECEND.
func (b *Board) SetSpecNoEnd(n int) {
	b.mu.Lock()
	b.SpecNoEnd = n
	b.mu.Unlock()
}

// SetSpecCorruptFrame makes the next n SPC1 frames carry a wrong CRC.
func (b *Board) SetSpecCorruptFrame(n int) {
	b.mu.Lock()
	b.SpecCorruptFrame = n
	b.mu.Unlock()
}

// SetSpecEndOnOwn makes the next runs runs end on the board's side (status
// 7) once each has sent after frames.
func (b *Board) SetSpecEndOnOwn(runs, after int) {
	b.mu.Lock()
	b.SpecEndOnOwn, b.SpecEndAfter = runs, after
	b.mu.Unlock()
}

// SpecRuns is how many SPEC commands the board has run.
func (b *Board) SpecRuns() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.specRuns
}

// SpecFrames is how many SPC1 frames the board has sent.
func (b *Board) SpecFrames() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.specFrames
}

var specRE = regexp.MustCompile(`^SPEC ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+) ([0-9]+)( [01])?$`)

// spectrum runs a SPEC command the way the firmware does: the start line,
// then SPC1 frames until any byte arrives (the stop: one byte is taken,
// the rest stays for the command reader) or the milliseconds run out, then
// SPECEND. It returns the bytes left after the stop byte.
func (b *Board) spectrum(line string, pending []byte, in *queue) []byte {
	b.mu.Lock()
	b.commands = append(b.commands, line)
	b.mu.Unlock()
	m := specRE.FindStringSubmatch(line)
	if m == nil {
		b.reject(line)
		return pending
	}
	arg := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	ms, stride, units, det, code, n := arg(1), arg(2), arg(3), arg(4), arg(5), arg(6)
	if stride != 1 || units < 1 || units > 8 || det > 1 || code >= len(rateCodes) ||
		n < 256 || n > 2048 || n&(n-1) != 0 || !b.offersSpectrum(code, n) {
		b.reject(line)
		return pending
	}
	b.mu.Lock()
	b.specRuns++
	mhz := b.freqMHz
	b.mu.Unlock()
	rate := int(math.Round(rateCodes[code]))
	b.send(fmt.Sprintf("SPEC %d %d %d %d\n", n, rate, n, mhz))
	window := make([]float64, n)
	for j := range n {
		window[j] = math.Round(16383.5 * (1 - math.Cos(2*math.Pi*float64(j)/float64(n))))
	}
	start := time.Now()
	buf := make([]byte, 256)
	var frames, ffts int
	var status int
	stopped := false
	for {
		if len(pending) > 0 {
			pending, stopped = pending[1:], true
			break
		}
		got, err := in.read(buf, time.Now().Add(3*time.Millisecond))
		if got > 0 {
			pending, stopped = append(pending, buf[1:got]...), true
			break
		}
		if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
			return pending // the host closed the line
		}
		b.mu.Lock()
		done, corrupt := b.done, b.SpecCorruptFrame > 0
		if corrupt {
			b.SpecCorruptFrame--
		}
		endOwn := b.SpecEndOnOwn > 0 && frames >= b.SpecEndAfter
		if endOwn {
			b.SpecEndOnOwn--
		}
		b.mu.Unlock()
		if done {
			return pending
		}
		if endOwn {
			status = 7
			break
		}
		if ms > 0 && time.Since(start) >= time.Duration(ms)*time.Millisecond {
			break
		}
		b.send(string(b.specFrame(n, code, units, frames, window, corrupt)))
		frames++
		ffts += units
		b.mu.Lock()
		b.specFrames++
		b.mu.Unlock()
	}
	b.mu.Lock()
	lose := stopped && b.SpecNoEnd > 0
	if lose {
		b.SpecNoEnd--
	}
	b.mu.Unlock()
	if lose {
		return pending
	}
	stop := 0
	if stopped {
		stop = 1
	}
	b.send(fmt.Sprintf("SPECEND %d 0 %d %d %d 0 0 %d 0 0 %d %d\n",
		status, ffts, ffts*n, time.Since(start).Microseconds(), frames, ffts, stop))
	return pending
}

// offersSpectrum reports whether SpecInfo lists n bins at rate code code.
func (b *Board) offersSpectrum(code, n int) bool {
	return strings.Contains(b.SpecInfo, fmt.Sprintf("[%d,%d,%d,", int(math.Round(rateCodes[code])), code, n))
}

// specFrame is one SPC1 frame of units FFTs of the air, as the firmware
// computes it: the 10-bit words as held (Q not negated), times the
// periodic Hann window scaled to 32767, shifted down 9 bits, an FFT scaled
// by 1/n, the mean power of each bin over the FFTs, and 20·log10 of that
// power rounded and clamped to 0..255 (0 below a power of 1). Bins go out
// in natural FFT order.
func (b *Board) specFrame(n, code, units, seq int, window []float64, corrupt bool) []byte {
	power := make([]float64, n)
	re, im := make([]float64, n), make([]float64, n)
	for range units {
		iq := b.air(n, code, 10)
		for j := range n {
			re[j] = float64(iq[2*j]) * window[j] / 512
			im[j] = float64(iq[2*j+1]) * window[j] / 512
		}
		fft(re, im)
		for k := range n {
			x, y := re[k]/float64(n), im[k]/float64(n)
			power[k] += (x*x + y*y) / float64(units)
		}
	}
	frame := make([]byte, 28+n+4)
	copy(frame, "SPC1")
	putU32 := func(at int, v uint32) {
		frame[at], frame[at+1], frame[at+2], frame[at+3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
	}
	putU32(4, uint32(seq))
	start := uint64(seq) * uint64(units*n)
	putU32(8, uint32(start))
	putU32(12, uint32(start>>32))
	putU32(16, uint32(units*n))
	frame[20], frame[21] = byte(units), byte(units>>8)
	frame[26] = byte(math.Round(math.Log2(float64(n))))
	frame[27] = 2
	for k, p := range power {
		code := 0
		if p >= 1 {
			code = int(math.Round(20 * math.Log10(p)))
		}
		frame[28+k] = byte(max(0, min(255, code)))
	}
	crc := crc32.ChecksumIEEE(frame[:28+n])
	if corrupt {
		crc ^= 1
	}
	putU32(28+n, crc)
	return frame
}

// fft is an in-place radix-2 FFT (forward, unscaled) of len(re) points.
func fft(re, im []float64) {
	n := len(re)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j |= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		ang := -2 * math.Pi / float64(size)
		for start := 0; start < n; start += size {
			for k := range size / 2 {
				c, s := math.Cos(ang*float64(k)), math.Sin(ang*float64(k))
				a, bb := start+k, start+k+size/2
				tr := re[bb]*c - im[bb]*s
				ti := re[bb]*s + im[bb]*c
				re[bb], im[bb] = re[a]-tr, im[a]-ti
				re[a], im[a] = re[a]+tr, im[a]+ti
			}
		}
	}
}
