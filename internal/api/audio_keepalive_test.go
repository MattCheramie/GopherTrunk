package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// firefoxAudibleLSB is Firefox's AudibilityMonitor threshold, −72 dBFS
// peak, in 16-bit LSB (#1417).
var firefoxAudibleLSB = 32768 * math.Pow(10, -72.0/20)

func samplesOf(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return out
}

// The waveform must cross Firefox's audibility threshold in every 2 s
// window, stay well under anything a speaker makes audible, never loop,
// and be smooth (no clicks).
func TestKeepaliveWaveform(t *testing.T) {
	const rate = 8000
	g := newKeepaliveGen(rate, 1)
	buf := make([]byte, 2*rate*2)
	var prevWindow []int16
	for w := 0; w < 10; w++ {
		s := samplesOf(g.fill(buf, 2*rate))
		peak, over := 0, 0
		var maxStep int
		for i, v := range s {
			a := int(v)
			if a < 0 {
				a = -a
			}
			if a > peak {
				peak = a
			}
			if float64(a) > firefoxAudibleLSB {
				over++
			}
			if i > 0 {
				d := int(v) - int(s[i-1])
				if d < 0 {
					d = -d
				}
				if d > maxStep {
					maxStep = d
				}
			}
		}
		if over < 200 {
			t.Errorf("window %d: %d samples above −72 dBFS, want a steady supply (Firefox would not count it as playing)", w, over)
		}
		if peak > keepaliveAmplitude {
			t.Errorf("window %d: peak %d LSB over the %d LSB bound", w, peak, keepaliveAmplitude)
		}
		if maxStep > 2 {
			t.Errorf("window %d: a %d LSB step between samples; the waveform should be smooth", w, maxStep)
		}
		if prevWindow != nil && equalInt16(prevWindow[:800], s[:800]) {
			t.Errorf("window %d repeats the previous one", w)
		}
		prevWindow = append([]int16(nil), s...)
	}
}

func equalInt16(a, b []int16) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Keepalive only makes up a deficit against the wall clock: it never runs
// the stream ahead of real time, and call audio counts toward the clock.
func TestKeepaliveClockOnlyFillsDeficit(t *testing.T) {
	t0 := time.Unix(0, 0)
	c := &keepaliveClock{rate: 8000, start: t0}
	if n := c.due(t0.Add(150 * time.Millisecond)); n != 0 {
		t.Errorf("due inside the slack = %d, want 0", n)
	}
	if n := c.due(t0.Add(300 * time.Millisecond)); n != 2400 {
		t.Errorf("due at 300 ms = %d, want 2400", n)
	}
	c.written = 2400
	// A call delivered 1 s of audio in a burst: the stream is ahead.
	c.written += 8000
	if n := c.due(t0.Add(time.Second)); n != 0 {
		t.Errorf("due while call audio is ahead = %d, want 0", n)
	}
	// A long stall is forgiven beyond keepaliveMaxFill.
	if n := c.due(t0.Add(time.Minute)); n != 8000 {
		t.Errorf("due after a stall = %d, want the 1 s cap", n)
	}
}

func openStream(t *testing.T, query string) (io.ReadCloser, func()) {
	t.Helper()
	bus := events.NewBus(8)
	pub, err := NewAudioPublisher(bus, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = pub.Run(ctx) }()
	base, teardown := mkServer(t, ServerOptions{Bus: bus, Audio: newFakeAudio(), AudioPublisher: pub})
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 5*time.Second)
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/api/v1/audio/stream"+query, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, wavHeaderSize)
	if _, err := io.ReadFull(resp.Body, hdr); err != nil || !bytes.Equal(hdr[:4], []byte("RIFF")) {
		t.Fatalf("header: %v %q", err, hdr[:4])
	}
	return resp.Body, func() {
		reqCancel()
		resp.Body.Close()
		teardown()
		pub.Close()
		cancel()
		bus.Close()
	}
}

// #1417: a phone's <audio> element opened before the first call got the
// header and then nothing, so it never left `waiting`, never created the
// OS media session, and the phone slept. With ?keepalive=1 it must get
// real-time, audible-to-Firefox, non-zero PCM with no call at all.
func TestAudioStreamKeepaliveBetweenCalls(t *testing.T) {
	body, done := openStream(t, "?keepalive=1")
	defer done()

	got := make([]byte, 0, 16000)
	buf := make([]byte, 4096)
	start := time.Now()
	for len(got) < 2*8000 && time.Since(start) < 3*time.Second {
		n, err := body.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start)
	s := samplesOf(got)
	if len(s) < 8000 {
		t.Fatalf("got %d keepalive samples in %v, want 1 s of audio", len(s), elapsed)
	}
	over := 0
	for _, v := range s {
		if math.Abs(float64(v)) > firefoxAudibleLSB {
			over++
		}
	}
	if over == 0 {
		t.Error("keepalive never crossed −72 dBFS; Firefox would not count the stream as playing")
	}
	// Real time, not a burst: 1 s of audio takes about 1 s to arrive.
	if elapsed < 700*time.Millisecond {
		t.Errorf("1 s of keepalive arrived in %v: it is running ahead of real time", elapsed)
	}
}

// Without the opt-in, the stream is unchanged: nothing after the header
// until a call plays.
func TestAudioStreamNoKeepaliveByDefault(t *testing.T) {
	body, done := openStream(t, "")
	defer done()
	type res struct{ n int }
	ch := make(chan res, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := body.Read(buf)
		ch <- res{n}
	}()
	select {
	case r := <-ch:
		if r.n > 0 {
			t.Fatalf("got %d bytes after the header with no call and no keepalive", r.n)
		}
	case <-time.After(600 * time.Millisecond):
	}
}
