package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/listen"
)

// listenTestPattern is the PCM the fake provider repeats: both rails, a
// negative value and a zero, so a byte-order or sign slip in the handler
// shows.
var listenTestPattern = []int16{0, 1, -2, 300, -300, 32767, -32768, 12345}

// listenWait is how long a test waits for something the server does on its
// own goroutines. Generous: CI runs these under the race detector.
const listenWait = 10 * time.Second

type listenCall struct {
	serial string
	req    ListenRequest
}

// fakeListenProvider is a SpectrumProvider that can listen: every session
// streams listenTestPattern until its context ends.
type fakeListenProvider struct {
	fakeSpectrumProvider
	groups    []SpectrumDevice
	listenErr error
	rate      uint32

	mu      sync.Mutex
	calls   []listenCall
	cleaned atomic.Int32
}

func (f *fakeListenProvider) Groups() []SpectrumDevice { return f.groups }

func (f *fakeListenProvider) OpenListen(ctx context.Context, serial string, req ListenRequest) (<-chan []int16, uint32, func(), error) {
	if f.listenErr != nil {
		return nil, 0, nil, f.listenErr
	}
	f.mu.Lock()
	f.calls = append(f.calls, listenCall{serial, req})
	f.mu.Unlock()

	out := make(chan []int16, 4)
	sctx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(out)
		for {
			block := append([]int16(nil), listenTestPattern...)
			select {
			case <-sctx.Done():
				return
			case out <- block:
			}
		}
	}()
	rate := f.rate
	if rate == 0 {
		rate = 16_000
	}
	var once sync.Once
	return out, rate, func() {
		once.Do(func() {
			cancel()
			f.cleaned.Add(1)
		})
	}, nil
}

func (f *fakeListenProvider) lastCall(t *testing.T) listenCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("the provider was never asked to listen")
	}
	return f.calls[len(f.calls)-1]
}

// listenDevice is an SDR centred on PMR446 at 2.4 MS/s: it receives
// 444.872 to 447.128 MHz.
var listenDevice = SpectrumDevice{Serial: "rtl-1", Driver: "rtlsdr", Role: "control", CenterHz: 446_000_000, SampleRateHz: 2_400_000}

func newListenTestServer(t *testing.T, prov SpectrumProvider) (*Server, *httptest.Server) {
	t.Helper()
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	srv, err := NewServer(ServerOptions{Addr: "127.0.0.1:0", Bus: bus, Spectrum: prov})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	return srv, ts
}

// openListen starts a listen request and returns its response once the
// status line is in. Cancelling the returned func is the client leaving.
func openListen(t *testing.T, base, query string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/spectrum/listen?"+query, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("GET listen?%s: %v", query, err)
	}
	t.Cleanup(func() {
		cancel()
		resp.Body.Close()
	})
	return resp, cancel
}

// The body is a WAV header at the rate the provider reported, then the
// provider's samples as 16-bit little-endian PCM, for as long as the client
// reads.
func TestSpectrumListenStreamsWAV(t *testing.T) {
	prov := &fakeListenProvider{rate: 32_000}
	prov.devices = []SpectrumDevice{listenDevice}
	srv, ts := newListenTestServer(t, prov)

	req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/spectrum/listen?device=rtl-1&freq_hz=446006250&mode=WFM&deemph_us=75", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Media players open with this; a live stream has no ranges to give.
	req.Header.Set("Range", "bytes=0-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/wav" {
		t.Errorf("Content-Type = %q, want audio/wav", ct)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		t.Errorf("Content-Range = %q on a live stream, want none", cr)
	}

	hdr := make([]byte, wavHeaderSize)
	if _, err := io.ReadFull(resp.Body, hdr); err != nil {
		t.Fatalf("read WAV header: %v", err)
	}
	if string(hdr[0:4]) != "RIFF" || string(hdr[8:12]) != "WAVE" || string(hdr[36:40]) != "data" {
		t.Fatalf("not a WAV header: % x", hdr)
	}
	if ch, bits := binary.LittleEndian.Uint16(hdr[22:24]), binary.LittleEndian.Uint16(hdr[34:36]); ch != 1 || bits != 16 {
		t.Errorf("WAV is %d channel(s) of %d bits, want 1 of 16", ch, bits)
	}
	if rate := binary.LittleEndian.Uint32(hdr[24:28]); rate != 32_000 {
		t.Errorf("WAV rate = %d, want the provider's 32000", rate)
	}

	// Three rounds of the pattern, wherever the read boundaries fall.
	body := make([]byte, 2*3*len(listenTestPattern))
	if _, err := io.ReadFull(resp.Body, body); err != nil {
		t.Fatalf("read PCM: %v", err)
	}
	for i := 0; i < len(body)/2; i++ {
		got := int16(binary.LittleEndian.Uint16(body[2*i:]))
		if want := listenTestPattern[i%len(listenTestPattern)]; got != want {
			t.Fatalf("PCM sample %d = %d, want %d", i, got, want)
		}
	}

	call := prov.lastCall(t)
	want := ListenRequest{FreqHz: 446_006_250, Mode: listen.ModeWFM, DeemphasisUs: 75}
	if call.serial != "rtl-1" || call.req != want {
		t.Errorf("provider asked for %q %+v, want rtl-1 %+v", call.serial, call.req, want)
	}
	if n := srv.listenSessions.Load(); n != 1 {
		t.Errorf("%d listen sessions counted while one is open", n)
	}
}

// A request that cannot be served is answered with a status and a reason
// before any audio, and leaves no session behind.
func TestSpectrumListenRefusals(t *testing.T) {
	const ok = "device=rtl-1&freq_hz=446006250&mode=nfm"
	group := SpectrumDevice{Serial: "group:uhf", Group: true, Members: []string{"rtl-1", "rtl-2"}, CenterHz: 446_000_000, SampleRateHz: 4_000_000}
	untuned := SpectrumDevice{Serial: "rtl-idle", SampleRateHz: 2_400_000}

	listening := func(mod func(*fakeListenProvider)) SpectrumProvider {
		p := &fakeListenProvider{groups: []SpectrumDevice{group}}
		p.devices = []SpectrumDevice{listenDevice, untuned}
		if mod != nil {
			mod(p)
		}
		return p
	}
	cases := []struct {
		name   string
		prov   SpectrumProvider
		query  string
		status int
		reason string // a piece of the error text the client is shown
	}{
		{"no spectrum provider", nil, ok, http.StatusServiceUnavailable, "not enabled"},
		{"a provider that cannot listen", &fakeSpectrumProvider{devices: []SpectrumDevice{listenDevice}}, ok,
			http.StatusServiceUnavailable, "not available"},
		{"no device", listening(nil), "freq_hz=446006250&mode=nfm", http.StatusBadRequest, "device"},
		{"no frequency", listening(nil), "device=rtl-1&mode=nfm", http.StatusBadRequest, "freq_hz"},
		{"a frequency that is not a number", listening(nil), "device=rtl-1&freq_hz=446.00625&mode=nfm", http.StatusBadRequest, "freq_hz"},
		{"a zero frequency", listening(nil), "device=rtl-1&freq_hz=0&mode=nfm", http.StatusBadRequest, "freq_hz"},
		{"no mode", listening(nil), "device=rtl-1&freq_hz=446006250", http.StatusBadRequest, "mode"},
		{"an unknown mode", listening(nil), "device=rtl-1&freq_hz=446006250&mode=fm", http.StatusBadRequest, "nfm, wfm, am, usb or lsb"},
		{"a de-emphasis that is not 50 or 75", listening(nil), ok + "&deemph_us=60", http.StatusBadRequest, "deemph_us"},
		{"an unknown device", listening(nil), "device=nope&freq_hz=446006250&mode=nfm", http.StatusNotFound, "nope"},
		{"an SDR group", listening(nil), "device=group:uhf&freq_hz=446006250&mode=nfm", http.StatusBadRequest, "rtl-1, rtl-2"},
		// 0.47 of 2.4 MS/s either side of 446 MHz.
		{"a frequency above the span", listening(nil), "device=rtl-1&freq_hz=447200000&mode=nfm", http.StatusBadRequest, "444.8720 to 447.1280 MHz"},
		{"a frequency below the span", listening(nil), "device=rtl-1&freq_hz=433500000&mode=nfm", http.StatusBadRequest, "433.5000 MHz is outside"},
		{"a device that is not tuned", listening(nil), "device=rtl-idle&freq_hz=446006250&mode=nfm", http.StatusBadRequest, "not tuned"},
		{"a request the device cannot serve", listening(func(p *fakeListenProvider) {
			p.listenErr = &ListenRefusedError{Reason: "wfm needs an SDR sample rate of at least 150000 Hz"}
		}), ok, http.StatusBadRequest, "at least 150000 Hz"},
		{"a device gone since it was listed", listening(func(p *fakeListenProvider) {
			p.listenErr = fmt.Errorf("%w: rtl-1", ErrUnknownDevice)
		}), ok, http.StatusNotFound, "rtl-1"},
		{"a provider failure", listening(func(p *fakeListenProvider) {
			p.listenErr = errors.New("broker closed")
		}), ok, http.StatusInternalServerError, "broker closed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, ts := newListenTestServer(t, tc.prov)
			resp, err := http.Get(ts.URL + "/api/v1/spectrum/listen?" + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("the refusal is not a JSON error body: %v", err)
			}
			if !strings.Contains(body.Error, tc.reason) {
				t.Errorf("error = %q, want it to mention %q", body.Error, tc.reason)
			}
			if n := srv.listenSessions.Load(); n != 0 {
				t.Errorf("%d listen sessions counted after a refused request", n)
			}
		})
	}
}

// The edges of the span are inside it, and the check follows the device's
// own tuning.
func TestSpectrumListenAcceptsTheWholeSpan(t *testing.T) {
	prov := &fakeListenProvider{}
	prov.devices = []SpectrumDevice{listenDevice}
	_, ts := newListenTestServer(t, prov)
	for _, hz := range []uint32{444_872_000, 446_000_000, 447_128_000} {
		resp, cancel := openListen(t, ts.URL, fmt.Sprintf("device=rtl-1&freq_hz=%d&mode=am", hz))
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%d Hz: status = %d, want 200", hz, resp.StatusCode)
		}
		cancel()
	}
}

// Four streams may be open at once. The fifth is turned away, and a slot
// comes back when a client leaves: the session's cleanup has run and the
// next request is served.
func TestSpectrumListenSessionCap(t *testing.T) {
	prov := &fakeListenProvider{}
	prov.devices = []SpectrumDevice{listenDevice}
	srv, ts := newListenTestServer(t, prov)
	const query = "device=rtl-1&freq_hz=446006250&mode=nfm"

	var leave []context.CancelFunc
	for i := 0; i < maxListenSessions; i++ {
		resp, cancel := openListen(t, ts.URL, query)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d: status = %d, want 200", i+1, resp.StatusCode)
		}
		// The header arriving puts the handler inside its loop.
		if _, err := io.ReadFull(resp.Body, make([]byte, wavHeaderSize)); err != nil {
			t.Fatalf("stream %d: read header: %v", i+1, err)
		}
		leave = append(leave, cancel)
	}
	if n := srv.listenSessions.Load(); n != maxListenSessions {
		t.Fatalf("%d sessions counted with %d streams open", n, maxListenSessions)
	}

	resp, err := http.Get(ts.URL + "/api/v1/spectrum/listen?" + query)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream %d: status = %d, want 429", maxListenSessions+1, resp.StatusCode)
	}
	if n := srv.listenSessions.Load(); n != maxListenSessions {
		t.Fatalf("%d sessions counted after a refused one, want %d", n, maxListenSessions)
	}

	// One client leaves: its session ends and is cleaned up.
	leave[0]()
	waitFor(t, listenWait, func() bool {
		return srv.listenSessions.Load() == maxListenSessions-1 && prov.cleaned.Load() == 1
	})

	resp, _ = openListen(t, ts.URL, query)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after one client left: status = %d, want 200", resp.StatusCode)
	}

	for _, cancel := range leave[1:] {
		cancel()
	}
}

// A listen stream does not hold up shutdown: the server's stop signal ends
// it, the body reaches its end and the session is cleaned up.
func TestSpectrumListenEndsWhenTheServerStops(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	prov := &fakeListenProvider{}
	prov.devices = []SpectrumDevice{listenDevice}
	base, stop, done := startServer(t, ServerOptions{Bus: bus, Spectrum: prov})

	resp, err := http.Get(base + "/api/v1/spectrum/listen?device=rtl-1&freq_hz=446006250&mode=nfm")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, wavHeaderSize)); err != nil {
		t.Fatalf("read header: %v", err)
	}

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(io.Discard, resp.Body)
	}()

	stop()
	select {
	case <-done:
	case <-time.After(listenWait):
		t.Fatal("the server did not stop with a listen stream open")
	}
	select {
	case <-ended:
	case <-time.After(listenWait):
		t.Fatal("the listen stream did not end when the server stopped")
	}
	waitFor(t, listenWait, func() bool { return prov.cleaned.Load() == 1 })
}
