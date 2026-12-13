package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// listenTestWait is how long these tests wait for the session's goroutines.
// Generous: CI runs them under the race detector on a loaded runner.
const listenTestWait = 30 * time.Second

// fmCarrierFake is an SDR in front of one transmitter: a narrow-FM carrier
// at carrierHz with a 1 kHz tone at ±2.5 kHz deviation. Like the air, the
// carrier stays where it is when the SDR is retuned, so it moves through the
// stream. It delivers IQ only while streamed and closes its channel when the
// stream's ctx is cancelled, as a real driver does.
type fmCarrierFake struct {
	serial    string
	rateHz    float64
	carrierHz float64
	centerHz  atomic.Uint32
}

func (f *fmCarrierFake) Info() sdr.Info { return sdr.Info{Driver: "fake", Serial: f.serial} }
func (f *fmCarrierFake) SetCenterFreq(hz uint32) error {
	f.centerHz.Store(hz)
	return nil
}
func (f *fmCarrierFake) SetSampleRate(uint32) error { return nil }
func (f *fmCarrierFake) SetGain(int) error          { return nil }
func (f *fmCarrierFake) SetPPM(int) error           { return nil }
func (f *fmCarrierFake) SetBiasTee(bool) error      { return nil }
func (f *fmCarrierFake) Close() error               { return nil }
func (f *fmCarrierFake) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	out := make(chan []complex64, 4)
	go func() {
		defer close(out)
		t := time.NewTicker(2 * time.Millisecond)
		defer t.Stop()
		const (
			toneHz = 1_000
			devHz  = 2_500
		)
		var phase float64
		var n int
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			offHz := f.carrierHz - float64(f.centerHz.Load())
			chunk := make([]complex64, 1024)
			for i := range chunk {
				inst := offHz + devHz*math.Cos(2*math.Pi*toneHz*float64(n)/f.rateHz)
				phase += 2 * math.Pi * inst / f.rateHz
				if phase > math.Pi {
					phase -= 2 * math.Pi
				} else if phase < -math.Pi {
					phase += 2 * math.Pi
				}
				chunk[i] = complex64(cmplx.Rect(0.3, phase))
				n++
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// newListenTestProvider is a spectrum provider over one idle SDR (nothing
// has called StreamIQ on it) at 240 kS/s, centred on 446 MHz, hearing a
// carrier on 446.03 MHz.
func newListenTestProvider(serial string) (*spectrumProvider, *Daemon, *iqtap.Broker) {
	const rate = 240_000
	br := iqtap.New(&fmCarrierFake{serial: serial, rateHz: rate, carrierHz: 446_030_000}, 0, nil)
	_ = br.SetCenterFreq(446_000_000)
	_ = br.SetSampleRate(rate)
	d := &Daemon{
		log:            slog.New(slog.DiscardHandler),
		iqPrimary:      map[string]bool{},
		scannerBrokers: map[string]*iqtap.Broker{},
		iqBrokers:      map[string]*iqtap.Broker{serial: br},
	}
	p := &spectrumProvider{brokers: d.iqBrokers, log: d.log,
		viewerIQ: func(s string) func() { return d.acquireViewerIQForRole(s, sdr.RoleControl) }}
	return p, d, br
}

// blockToneLevel is the amplitude of a block's 1 kHz component as a fraction
// of full scale. A 20 ms block holds a whole number of its periods.
func blockToneLevel(block []int16, rateHz float64) float64 {
	var acc complex128
	for i, s := range block {
		acc += complex(float64(s), 0) * cmplx.Rect(1, -2*math.Pi*1_000*float64(i)/rateHz)
	}
	return 2 * cmplx.Abs(acc) / float64(len(block)) / 32768
}

// nextBlocks reads n PCM blocks from a session.
func nextBlocks(t *testing.T, pcm <-chan []int16, n int) [][]int16 {
	t.Helper()
	deadline := time.After(listenTestWait)
	blocks := make([][]int16, 0, n)
	for len(blocks) < n {
		select {
		case b, ok := <-pcm:
			if !ok {
				t.Fatalf("the session ended after %d of %d blocks", len(blocks), n)
			}
			blocks = append(blocks, b)
		case <-deadline:
			t.Fatalf("%d of %d blocks arrived within %v", len(blocks), n, listenTestWait)
		}
	}
	return blocks
}

// medianToneLevel is the middle 1 kHz level of blocks. The median, because a
// test machine slow enough to make the session drop a chunk puts a click in
// one block and that says nothing about the demodulator.
func medianToneLevel(blocks [][]int16, rateHz float64) float64 {
	levels := make([]float64, len(blocks))
	for i, b := range blocks {
		levels[i] = blockToneLevel(b, rateHz)
	}
	sort.Float64s(levels)
	return levels[len(levels)/2]
}

// awaitTone reads a 16 kHz session until ten blocks in a row (0.2 s) carry
// the transmitter's tone at the level ±2.5 kHz of deviation calls for, half
// of narrow FM's reference: 0.35 of full scale. It waits rather than skips a
// fixed stretch because what is still queued from before (filters filling,
// IQ from before a retune) depends on how fast the machine is.
func awaitTone(t *testing.T, pcm <-chan []int16, when string) {
	t.Helper()
	deadline := time.Now().Add(listenTestWait)
	var last [][]int16
	for {
		last = append(last, nextBlocks(t, pcm, 1)...)
		if len(last) < 10 {
			continue
		}
		last = last[len(last)-10:]
		level := medianToneLevel(last, 16_000)
		if level >= 0.30 && level <= 0.40 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no steady 1 kHz tone at about 0.35 of full scale within %v; the last ten blocks have it at %.3f",
				when, listenTestWait, level)
		}
	}
}

// waitUntil polls cond until it holds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(listenTestWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A listen session on an SDR nothing else is streaming: it starts the IQ
// stream itself, the PCM holds the transmitter's tone at the level its
// deviation calls for, and closing the session gives back the subscription
// and stops the stream.
func TestSpectrumListenDemodulatesAnIdleSDR(t *testing.T) {
	const serial = "listen-1"
	p, d, br := newListenTestProvider(serial)

	pcm, rate, cleanup, err := p.OpenListen(context.Background(), serial,
		api.ListenRequest{FreqHz: 446_030_000, Mode: listen.ModeNFM})
	if err != nil {
		t.Fatalf("OpenListen: %v", err)
	}
	defer cleanup()
	if rate != 16_000 {
		t.Fatalf("audio rate = %d, want 16000", rate)
	}

	for i, b := range nextBlocks(t, pcm, 5) {
		if len(b) != 320 {
			t.Fatalf("block %d holds %d samples, want 20 ms at 16 kHz = 320", i, len(b))
		}
	}
	awaitTone(t, pcm, "listening to the carrier")
	if !br.Stats().Streaming {
		t.Error("the SDR is not streaming while it is listened to")
	}

	cleanup()
	cleanup() // a second call is harmless
	waitUntil(t, "the session to give the SDR back", func() bool {
		st := br.Stats()
		d.iqPrimaryMu.Lock()
		pumps := len(d.viewerPumps)
		d.iqPrimaryMu.Unlock()
		return st.Subscribers == 0 && !st.Streaming && pumps == 0
	})
	waitUntil(t, "the PCM channel to close", func() bool {
		select {
		case _, ok := <-pcm:
			return !ok
		default:
			return false
		}
	})
}

// The SDR is retuned under a session. The session follows: it works out
// where its frequency sits in the stream again, so the tone carries on, and
// when the frequency is no longer in the span the audio is silence.
func TestSpectrumListenFollowsARetune(t *testing.T) {
	const serial = "listen-2"
	p, _, br := newListenTestProvider(serial)
	pcm, _, cleanup, err := p.OpenListen(context.Background(), serial,
		api.ListenRequest{FreqHz: 446_030_000, Mode: listen.ModeNFM})
	if err != nil {
		t.Fatalf("OpenListen: %v", err)
	}
	defer cleanup()
	awaitTone(t, pcm, "before the retune")

	// 20 kHz down: the carrier is now 50 kHz above the centre. A session
	// still mixing 30 kHz would have it outside its channel filter, and
	// silent from here on. Two seconds of audio are read and thrown away
	// first: that is more than the session can have queued from before the
	// retune (a second of PCM, 0.4 s of IQ), so what is measured after it
	// was demodulated at the new tuning.
	if err := br.SetCenterFreq(445_980_000); err != nil {
		t.Fatal(err)
	}
	nextBlocks(t, pcm, 100)
	awaitTone(t, pcm, "after the retune")

	// 6 MHz away: nothing of 446.03 MHz is in a 240 kHz stream.
	if err := br.SetCenterFreq(440_000_000); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "silence once the frequency left the span", func() bool {
		for _, s := range nextBlocks(t, pcm, 1)[0] {
			if s != 0 {
				return false
			}
		}
		return true
	})
}

// The route through a daemon built the way the daemon builds itself: its own
// API server over its own spectrum provider and SDR pool. The API finds the
// listen half of the provider by type assertion, so this is what shows the
// two are joined; a route answering 503 would mean they are not.
func TestSpectrumListenThroughTheDaemonAPI(t *testing.T) {
	d := buildWidebandDaemonWithAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := d.httpAPI
	go func() { _ = srv.Run(ctx) }()
	waitUntil(t, "the API server to bind", func() bool { return srv.BoundAddr() != "" })
	listenURL := func(query string) string {
		return "http://" + srv.BoundAddr() + "/api/v1/spectrum/listen?" + query
	}
	br := d.iqBrokers["mock-00"]
	before := br.Stats().Subscribers

	// Refused from the daemon's own view of the dongle: 467.9 MHz at
	// 2.4 MS/s can be listened to from 466.772 to 469.028 MHz.
	for _, tc := range []struct {
		name, query string
		status      int
		reason      string
	}{
		{"outside the span", "device=mock-00&freq_hz=470000000&mode=nfm", http.StatusBadRequest,
			"outside what mock-00 is receiving (466.7720 to 469.0280 MHz)"},
		{"an SDR the daemon does not have", "device=nope&freq_hz=467912500&mode=nfm", http.StatusNotFound, "nope"},
	} {
		resp, err := http.Get(listenURL(tc.query))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.status || !strings.Contains(string(body), tc.reason) {
			t.Errorf("%s: %s %s, want %d mentioning %q", tc.name, resp.Status, body, tc.status, tc.reason)
		}
	}
	if got := br.Stats().Subscribers; got != before {
		t.Errorf("refused requests left %d subscribers on the SDR, want %d", got, before)
	}

	reqCtx, leave := context.WithCancel(ctx)
	defer leave()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet,
		listenURL("device=mock-00&freq_hz=467912500&mode=nfm"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("listen: %s %s, want 200", resp.Status, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/wav" {
		t.Errorf("Content-Type = %q, want audio/wav", ct)
	}
	header := make([]byte, 44)
	if _, err := io.ReadFull(resp.Body, header); err != nil {
		t.Fatalf("reading the WAV header: %v", err)
	}
	if string(header[:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		t.Errorf("body starts %q, want a RIFF/WAVE header", header[:12])
	}
	if rate := binary.LittleEndian.Uint32(header[24:28]); rate != 16_000 {
		t.Errorf("WAV sample rate = %d, want 16000 for nfm", rate)
	}
	waitUntil(t, "the session to subscribe to the SDR's IQ", func() bool {
		return br.Stats().Subscribers == before+1
	})

	// The client leaves: the session gives its subscription back.
	leave()
	waitUntil(t, "the session to end once the client left", func() bool {
		return br.Stats().Subscribers == before
	})
}

// Requests a device cannot serve are refused in words, before anything is
// subscribed or started.
func TestSpectrumListenRefusals(t *testing.T) {
	const serial = "listen-3"
	p, d, br := newListenTestProvider(serial)
	p.groups = []config.SDRGroupPlan{{Name: "uhf"}}
	idle := iqtap.New(&fmCarrierFake{serial: "untuned", rateHz: 240_000}, 0, nil)
	p.brokers["untuned"] = idle

	nfm := api.ListenRequest{FreqHz: 446_030_000, Mode: listen.ModeNFM}
	if _, _, _, err := p.OpenListen(context.Background(), "nope", nfm); !errors.Is(err, api.ErrUnknownDevice) {
		t.Errorf("unknown serial: err = %v, want api.ErrUnknownDevice", err)
	}
	for _, tc := range []struct {
		name, serial string
		req          api.ListenRequest
		reason       string
	}{
		{"an SDR group", sdrGroupSpectrumPrefix + "uhf", nfm, "SDR group"},
		{"a device with no sample rate", "untuned", nfm, "no sample rate"},
		{"a mode the request did not name", serial, api.ListenRequest{FreqHz: 446_030_000}, "unknown mode"},
		{"a de-emphasis nobody uses", serial, api.ListenRequest{FreqHz: 446_030_000, Mode: listen.ModeWFM, DeemphasisUs: 60}, "50 or 75"},
	} {
		_, _, _, err := p.OpenListen(context.Background(), tc.serial, tc.req)
		var refused *api.ListenRefusedError
		if !errors.As(err, &refused) {
			t.Errorf("%s: err = %v, want a *api.ListenRefusedError", tc.name, err)
			continue
		}
		if !strings.Contains(refused.Reason, tc.reason) {
			t.Errorf("%s: reason = %q, want it to mention %q", tc.name, refused.Reason, tc.reason)
		}
	}

	// Broadcast FM needs more stream than a narrow SDR rate carries.
	if err := br.SetSampleRate(96_000); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := p.OpenListen(context.Background(), serial, api.ListenRequest{FreqHz: 446_030_000, Mode: listen.ModeWFM})
	var refused *api.ListenRefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "at least 150000 Hz") {
		t.Errorf("wfm on a 96 kS/s stream: err = %v, want a refusal naming the 150000 Hz it needs", err)
	}

	if st := br.Stats(); st.Subscribers != 0 || st.Streaming {
		t.Errorf("refused requests left the SDR with %d subscribers, streaming = %v", st.Subscribers, st.Streaming)
	}
	d.iqPrimaryMu.Lock()
	pumps := len(d.viewerPumps)
	d.iqPrimaryMu.Unlock()
	if pumps != 0 {
		t.Errorf("refused requests left %d viewer pumps", pumps)
	}

	// A trunking voice SDR's IQ never reaches its broker; the conventional
	// scanner's, a voice SDR too, does.
	if listenRoleRefusal("v", sdr.RoleVoice, false) == "" {
		t.Error("a voice SDR nothing streams through its broker was not refused")
	}
	if r := listenRoleRefusal("v", sdr.RoleVoice, true); r != "" {
		t.Errorf("a voice SDR that is streaming (the scanner's) was refused: %s", r)
	}
	for _, role := range []sdr.Role{sdr.RoleAuto, sdr.RoleControl, sdr.RoleWideband, sdr.RoleDedicated} {
		if r := listenRoleRefusal("d", role, false); r != "" {
			t.Errorf("a %s SDR was refused: %s", role, r)
		}
	}
}
