package espsdrtest

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// S31Board is a fake ESP32-S31 running the esp32s31-stream firmware: an
// HTTP control interface at /api/rx that takes and refuses requests the
// way the firmware's control.c does, and a stream of ESR2 packets over UDP
// to the requester's address. Like Board it does not import espsdr; its
// packet encoder is its own statement of the format (true I+jQ, the top 8
// bits of the converter). A request key the firmware does not know is
// ignored by the firmware but recorded here, so a test fails on it.
type S31Board struct {
	t   testing.TB
	srv *httptest.Server
	// Host is the board's address for Spec.Host: 127.0.0.1 and the port.
	Host string

	mu sync.Mutex

	// The air: a tone at ToneHz (RF) of ToneAmp (in 8-bit steps), white
	// noise of Noise steps RMS, and a DC offset at the LO.
	ToneHz  float64
	ToneAmp float64
	Noise   float64
	DC      complex128
	// Air, when set, is played on a loop on top of the rest: complex
	// samples at the rate the board streams, in 8-bit steps, centred at
	// AirHz (RF). Stream sample n carries Air[n mod len(Air)], so a test
	// generates it for the rate it expects the driver to choose.
	Air   []complex128
	AirHz float64
	// PPM is the crystal error: LO and sample clock run (1+ppm·10⁻⁶) fast.
	PPM float64
	// GainMax is the highest gain index; LinkMbps the Ethernet link speed.
	GainMax  int
	LinkMbps int
	// Product and Protocol are what the status names.
	Product  string
	Protocol int

	// OldFirmwareHolds makes the stream hold one value for 1.7 µs every
	// 139 ms, as builds before 8 November 2026 did.
	OldFirmwareHolds bool
	// Faults.
	ARPMisses int  // starts refused with "Invalid UDP destination" first
	USBOwner  bool // another program streams over USB

	transport           string
	epoch               uint32
	freq, rate, gain    uint32
	agc, dcCorr         uint32
	unreachable         bool
	bandwidth           uint32
	dest                *net.UDPAddr
	streamStart         time.Time
	position            uint64
	startUS             uint64
	held                [2]int8
	dropNext, dupNext   int
	staleNext, junkNext int
	sent                uint64
	requests            []map[string]any
	unexpected          []string
	conn                *net.UDPConn
	gen                 chan struct{}
	noise               []complex128
	rng                 *rand.Rand
	boot                time.Time
}

// S31 settings the firmware takes (control.c).
var s31FakeRates = []uint32{4_000_000, 8_000_000, 16_000_000, 20_000_000, 40_000_000}

// NewS31Board starts a fake board on 127.0.0.1 with the firmware's
// defaults (2412 MHz, 16 MS/s, gain 40, DC correction on, AGC off).
func NewS31Board(t testing.TB) *S31Board {
	b := &S31Board{
		t:         t,
		ToneHz:    2_412_300_000,
		ToneAmp:   40,
		Noise:     3,
		DC:        complex(2, -1),
		GainMax:   69,
		LinkMbps:  1000,
		Product:   "ESP-SDR RX",
		Protocol:  2,
		transport: "idle",
		freq:      2_412_000_000,
		rate:      16_000_000,
		gain:      40,
		dcCorr:    1,
		rng:       rand.New(rand.NewPCG(3, 4)),
		boot:      time.Now(),
		gen:       make(chan struct{}),
	}
	b.noise = make([]complex128, 1<<16)
	for i := range b.noise {
		b.noise[i] = complex(b.rng.NormFloat64(), b.rng.NormFloat64())
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("fake S31: %v", err)
	}
	b.conn = conn
	mux := http.NewServeMux()
	mux.HandleFunc("/api/rx", b.api)
	b.srv = httptest.NewUnstartedServer(mux)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake S31: %v", err)
	}
	b.srv.Listener = l
	b.srv.Start()
	b.Host = l.Addr().String()
	go b.generate()
	t.Cleanup(func() {
		b.mu.Lock()
		close(b.gen)
		for _, u := range b.unexpected {
			t.Errorf("fake S31 got a request it does not understand: %s", u)
		}
		b.mu.Unlock()
		b.srv.Close()
		_ = b.conn.Close()
	})
	return b
}

// Requests returns every request the board took, decoded.
func (b *S31Board) Requests() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.requests)
}

// Ops returns the requests' operations in order.
func (b *S31Board) Ops() []string {
	var out []string
	for _, r := range b.Requests() {
		op, _ := r["op"].(string)
		out = append(out, op)
	}
	return out
}

// Settings returns the board's frequency, rate and gain, AGC and
// transport.
func (b *S31Board) Settings() (freq, rate, gain uint32, agc bool, transport string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.freq, b.rate, b.gain, b.agc != 0, b.transport
}

// Epoch is the current epoch.
func (b *S31Board) Epoch() uint32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.epoch
}

// Sent is how many packets the board sent.
func (b *S31Board) Sent() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sent
}

// Set changes the board under its lock.
func (b *S31Board) Set(f func(b *S31Board)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f(b)
}

// DropNext makes the board skip the next n packets: the position jumps, as
// a dropped DMA block or a packet lost on the network does.
func (b *S31Board) DropNext(n int) { b.Set(func(b *S31Board) { b.dropNext += n }) }

// DuplicateNext sends the next packet twice.
func (b *S31Board) DuplicateNext() { b.Set(func(b *S31Board) { b.dupNext++ }) }

// StaleNext sends n packets of the previous epoch ahead of the next one.
func (b *S31Board) StaleNext(n int) { b.Set(func(b *S31Board) { b.staleNext += n }) }

// JunkNext sends n datagrams that are not ESR2 packets.
func (b *S31Board) JunkNext(n int) { b.Set(func(b *S31Board) { b.junkNext += n }) }

// Recalibrate restarts the stream on the board's own account, as its
// periodic recalibration does: a new epoch, positions from 0, the clock
// gapUS later.
func (b *S31Board) Recalibrate(gapUS uint64) {
	b.Set(func(b *S31Board) {
		if b.transport == "idle" {
			return
		}
		b.restartLocked(gapUS)
	})
}

// ChangeByOther applies settings as another client (the board's web page)
// would: a new epoch with them.
func (b *S31Board) ChangeByOther(fields map[string]uint32) {
	b.Set(func(b *S31Board) {
		for k, v := range fields {
			switch k {
			case "frequency":
				b.freq = v
			case "rate":
				b.rate = v
			case "gain":
				b.gain = v
			case "agc":
				b.agc = v
			case "dc_correction":
				b.dcCorr = v
			}
		}
		b.restartLocked(100)
	})
}

// Unreachable makes the board drop every control request from now on,
// with no reply, as a board that lost power or its link would.
func (b *S31Board) Unreachable() { b.Set(func(b *S31Board) { b.unreachable = true }) }

// DCCorrection reports whether the board's analog DC calibration is on.
func (b *S31Board) DCCorrection() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dcCorr != 0
}

// StopStreaming stops the stream as if the board rebooted: idle, epoch 0.
func (b *S31Board) StopStreaming() {
	b.Set(func(b *S31Board) {
		b.transport, b.epoch, b.dest = "idle", 0, nil
		b.boot = time.Now()
	})
}

// restartLocked begins a new epoch. Its clock starts gapUS after the last
// sample the board sent (or after now when it was idle), so the time a
// restart costs is gapUS however far the fake's sending lags real time.
func (b *S31Board) restartLocked(gapUS uint64) {
	from := b.nowUSLocked()
	if b.transport == "ethernet" && b.dest != nil && b.rate > 0 {
		from = b.startUS + b.position/uint64(b.rate/1_000_000)
	}
	b.epoch++
	b.position = 0
	b.startUS = from + gapUS
	b.streamStart = time.Now().Add(time.Duration(gapUS) * time.Microsecond)
}

func (b *S31Board) nowUSLocked() uint64 {
	return uint64(time.Since(b.boot).Microseconds()) + 1_000_000
}

func (b *S31Board) unexpectedf(format string, a ...any) {
	b.unexpected = append(b.unexpected, fmt.Sprintf(format, a...))
}

func (b *S31Board) api(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	gone := b.unreachable
	b.mu.Unlock()
	if gone {
		panic(http.ErrAbortHandler) // the connection drops with no reply
	}
	if r.Method != http.MethodPost {
		b.mu.Lock()
		b.unexpectedf("%s %s", r.Method, r.URL.Path)
		b.mu.Unlock()
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if len(body) == 0 || len(body) >= 512 {
		http.Error(w, "Invalid request size", http.StatusBadRequest)
		return
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	reply := b.control(body, host)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if _, bad := reply["error"]; bad {
		w.WriteHeader(http.StatusBadRequest)
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func failure(msg string) map[string]any { return map[string]any{"error": msg} }

// number reads an optional setting as control.c does: absent is fine; a
// value must be a whole number within [low, high] on the step.
func number(req map[string]any, key string, low, high, step uint32, v *uint32) bool {
	x, ok := req[key]
	if !ok {
		return true
	}
	f, ok := x.(float64)
	if !ok || math.IsNaN(f) || f < float64(low) || f > float64(high) || f != math.Trunc(f) {
		return false
	}
	n := uint32(f)
	if (n-low)%step != 0 {
		return false
	}
	*v = n
	return true
}

func (b *S31Board) control(body []byte, peer string) map[string]any {
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return failure("Expected a JSON object")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, req)
	for k := range req {
		switch k {
		case "op", "frequency", "dc_correction", "agc", "gain", "rate", "bandwidth", "port":
		default:
			b.unexpectedf("key %q in %s", k, body)
		}
	}
	op, ok := req["op"].(string)
	if !ok {
		return failure("Missing operation")
	}
	if op == "status" {
		return b.statusLocked()
	}
	if op != "configure" && op != "start" && op != "stop" {
		b.unexpectedf("operation %q", op)
		return failure("Unknown operation")
	}
	freq, rate, gain, agc, dc, bw := b.freq, b.rate, b.gain, b.agc, b.dcCorr, b.bandwidth
	if !number(req, "frequency", 2_150_000_000, 2_800_000_000, 1_000_000, &freq) ||
		!number(req, "dc_correction", 0, 1, 1, &dc) ||
		!number(req, "agc", 0, 1, 1, &agc) ||
		!number(req, "gain", 0, uint32(b.GainMax), 1, &gain) ||
		!number(req, "rate", 1_000_000, 40_000_000, 1, &rate) ||
		!number(req, "bandwidth", 0, 54_000_000, 1_000_000, &bw) ||
		(bw != 0 && bw < 13_000_000) || !slices.Contains(s31FakeRates, rate) {
		b.unexpectedf("refused settings %s", body)
		return failure("Unsupported receiver setting")
	}
	owner := b.transport
	if b.USBOwner {
		owner = "usb"
	}
	switch op {
	case "start":
		if owner == "usb" {
			return failure("Receiver is owned by the other transport")
		}
		var port uint32
		if !number(req, "port", 1024, 65535, 1, &port) || port == 0 {
			return failure("Invalid UDP destination")
		}
		if b.ARPMisses > 0 {
			b.ARPMisses--
			return failure("Invalid UDP destination")
		}
		ip := net.ParseIP(peer).To4()
		if ip == nil {
			return failure("Invalid UDP destination")
		}
		b.dest = &net.UDPAddr{IP: ip, Port: int(port)}
		owner = "ethernet"
	case "stop":
		if owner == "usb" {
			return failure("Receiver is owned by the other transport")
		}
		owner, b.dest = "idle", nil
	}
	b.freq, b.rate, b.gain, b.agc, b.dcCorr, b.bandwidth = freq, rate, gain, agc, dc, bw
	b.transport = owner
	b.restartLocked(0)
	return b.statusLocked()
}

func (b *S31Board) statusLocked() map[string]any {
	transport := b.transport
	if b.USBOwner {
		transport = "usb"
	}
	eff := b.bandwidth
	if eff == 0 {
		eff = max(13_000_000, b.rate)
	}
	return map[string]any{
		"product": b.Product, "protocol": b.Protocol, "transport": transport,
		"epoch": b.epoch, "frequency": b.freq, "rate": b.rate,
		"dc_correction": b.dcCorr, "dc_before_i": 1.5, "dc_before_q": -0.5, "dc_after_i": 0.25, "dc_after_q": 0.125,
		"dc_steps": 3, "dc_j00": 1.0, "dc_j01": 0.0, "dc_j10": 0.0, "dc_j11": 1.0,
		"gain": b.gain, "agc": b.agc, "gain_max": b.GainMax,
		"bandwidth": b.bandwidth, "effective_bandwidth": eff,
		"capture_drops": 0, "capture_overruns": 0, "ring_drops": 0, "transport_drops": 0,
		"time_us": b.nowUSLocked(), "usb_connected": false, "ip": "127.0.0.1",
		"ethernet_mbps": b.LinkMbps, "dma_free": 123456,
	}
}

// generate sends packets in real time to whoever started the stream.
func (b *S31Board) generate() {
	t := time.NewTicker(time.Millisecond)
	defer t.Stop()
	var pkt []byte
	for {
		select {
		case <-b.gen:
			return
		case <-t.C:
		}
		b.mu.Lock()
		if b.dest == nil || b.transport != "ethernet" || time.Now().Before(b.streamStart) {
			b.mu.Unlock()
			continue
		}
		due := uint64(time.Since(b.streamStart).Seconds() * float64(b.rate))
		// Never more than 20 ms at once, so a slow test machine does not
		// flood the socket after a pause.
		limit := b.position + uint64(0.02*float64(b.rate))
		var out [][]byte
		for b.position+672 <= min(due, limit) {
			out = append(out, b.packetsLocked(&pkt)...)
		}
		dest := b.dest
		b.mu.Unlock()
		for _, p := range out {
			_, _ = b.conn.WriteToUDP(p, dest)
		}
	}
}

// packetsLocked builds what goes out for the next 672 samples: usually one
// packet, none when it is dropped, more for faults.
func (b *S31Board) packetsLocked(scratch *[]byte) [][]byte {
	var out [][]byte
	for ; b.junkNext > 0; b.junkNext-- {
		out = append(out, []byte("GET / HTTP/1.0\r\n\r\n"))
	}
	if b.staleNext > 0 && b.epoch > 0 {
		for ; b.staleNext > 0; b.staleNext-- {
			out = append(out, b.encodeLocked(b.epoch-1, b.position+5000))
		}
	}
	p := b.encodeLocked(b.epoch, b.position)
	b.position += 672
	if b.dropNext > 0 {
		b.dropNext--
		return out
	}
	out = append(out, p)
	if b.dupNext > 0 {
		b.dupNext--
		out = append(out, p)
	}
	b.sent += uint64(len(out))
	return out
}

// encodeLocked is one ESR2 packet of the air at position pos.
func (b *S31Board) encodeLocked(epoch uint32, pos uint64) []byte {
	scale := 1 + b.PPM*1e-6
	lo := float64(b.freq) * scale
	fs := float64(b.rate) * scale
	cyc := (b.ToneHz - lo) / fs
	p := make([]byte, 0, 1376)
	p = append(p, "ESR2"...)
	p = binary.LittleEndian.AppendUint16(p, 2)
	p = binary.LittleEndian.AppendUint16(p, 8)
	p = binary.LittleEndian.AppendUint32(p, epoch)
	p = binary.LittleEndian.AppendUint32(p, b.rate)
	p = binary.LittleEndian.AppendUint64(p, pos)
	p = binary.LittleEndian.AppendUint64(p, b.startUS+pos/uint64(b.rate/1_000_000))
	turns := cyc * float64(pos)
	ph := 2 * math.Pi * (turns - math.Floor(turns))
	rot := complex(math.Cos(ph), math.Sin(ph))
	step := complex(math.Cos(2*math.Pi*cyc), math.Sin(2*math.Pi*cyc))
	airCyc := (b.AirHz - lo) / fs
	airTurns := airCyc * float64(pos)
	airPh := 2 * math.Pi * (airTurns - math.Floor(airTurns))
	airRot := complex(math.Cos(airPh), math.Sin(airPh))
	airStep := complex(math.Cos(2*math.Pi*airCyc), math.Sin(2*math.Pi*airCyc))
	holdLen := uint64(math.Round(1.7e-6 * float64(b.rate)))
	period := uint64(0.139 * float64(b.rate))
	for k := uint64(0); k < 672; k++ {
		n := pos + k
		v := complex(b.ToneAmp, 0)*rot + complex(b.Noise, 0)*b.noise[n%uint64(len(b.noise))] + b.DC
		rot *= step
		if len(b.Air) > 0 {
			v += b.Air[n%uint64(len(b.Air))] * airRot
			airRot *= airStep
		}
		iq := [2]int8{clip8(real(v)), clip8(imag(v))}
		if b.OldFirmwareHolds && period > 0 {
			switch off := n % period; {
			case off == 0:
				b.held = iq
			case off < holdLen:
				iq = b.held
			}
		}
		p = append(p, byte(iq[0]), byte(iq[1]))
	}
	return p
}

func clip8(v float64) int8 {
	return int8(max(-128, min(127, math.Round(v))))
}

// RequestKeys lists the keys of the requests with operation op, sorted,
// one string per request ("frequency,op,rate").
func (b *S31Board) RequestKeys(op string) []string {
	var out []string
	for _, r := range b.Requests() {
		if r["op"] != op {
			continue
		}
		keys := make([]string, 0, len(r))
		for k := range r {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out = append(out, strings.Join(keys, ","))
	}
	return out
}
