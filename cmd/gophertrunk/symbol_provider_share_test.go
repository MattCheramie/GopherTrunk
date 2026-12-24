package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

func recvSymbolFrame(t *testing.T, name string, ch <-chan api.SymbolFrame) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatalf("%s: stream closed, want a frame", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no frame in 5 s", name)
	}
}

func waitSubscribers(t *testing.T, br *iqtap.Broker, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if br.Stats().Subscribers == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("broker subscribers = %d, want %d", br.Stats().Subscribers, want)
}

// TestSymbolStreamsShareOneEngine: the web console opens a symbol stream per
// panel (Dashboard, Scanner and Plots each measure signal quality, the
// Histogram opens another), and each stream used to build its own engine: a
// down-converter from the SDR's full rate plus a whole receiver, on its own
// broker subscription. Streams that ask for the same SDR, protocol and offset
// now read one engine; a different protocol still gets its own; the engine
// stops when its last stream leaves, and a stream that leaves early does not
// stop it for the others.
func TestSymbolStreamsShareOneEngine(t *testing.T) {
	const serial = "share"
	br := iqtap.New(&closingStreamFake{serial: serial}, 0, nil)
	_ = br.SetCenterFreq(851_012_500)
	_ = br.SetSampleRate(48_000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iq, err := br.StreamIQ(ctx) // the "decoder" that keeps the SDR streaming
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range iq {
		}
	}()
	base := br.Stats().Subscribers

	p := &symbolProvider{brokers: map[string]*iqtap.Broker{serial: br}, log: slog.New(slog.DiscardHandler)}
	open := func(proto string) (<-chan api.SymbolFrame, func()) {
		t.Helper()
		f, cleanup, err := p.OpenSymbolStream(ctx, serial, proto, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f, cleanup
	}
	a, closeA := open("p25-c4fm")
	b, closeB := open("p25-c4fm")
	c, closeC := open("p25-c4fm")
	d, closeD := open("dmr")
	if got := br.Stats().Subscribers - base; got != 2 {
		t.Errorf("four streams (three alike) took %d broker subscriptions, want 2: one per engine", got)
	}
	recvSymbolFrame(t, "a", a)
	recvSymbolFrame(t, "b", b)
	recvSymbolFrame(t, "c", c)
	recvSymbolFrame(t, "d", d)

	closeA()
	if _, ok := <-a; ok {
		// Drain whatever was queued; the channel must then be closed.
		for range a {
		}
	}
	recvSymbolFrame(t, "b after a left", b)
	closeB()
	recvSymbolFrame(t, "c after a and b left", c)
	closeC()
	waitSubscribers(t, br, base+1)
	recvSymbolFrame(t, "d after the shared engine stopped", d)
	closeD()
	closeD() // idempotent
	waitSubscribers(t, br, base)

	// A stream opened after the engine stopped gets a new one.
	e, closeE := open("p25-c4fm")
	recvSymbolFrame(t, "e", e)
	closeE()
	waitSubscribers(t, br, base)
}

// TestSymbolStreamLeavesWhenItsContextEnds: a stream whose request context
// ends leaves its engine (it used to stop its own), and its channel closes.
func TestSymbolStreamLeavesWhenItsContextEnds(t *testing.T) {
	const serial = "ctx"
	br := iqtap.New(&closingStreamFake{serial: serial}, 0, nil)
	_ = br.SetSampleRate(48_000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	iq, _ := br.StreamIQ(ctx)
	go func() {
		for range iq {
		}
	}()
	base := br.Stats().Subscribers
	p := &symbolProvider{brokers: map[string]*iqtap.Broker{serial: br}, log: slog.New(slog.DiscardHandler)}
	reqCtx, reqCancel := context.WithCancel(ctx)
	f, cleanup, err := p.OpenSymbolStream(reqCtx, serial, "p25-c4fm", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	reqCancel()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-f:
			if !ok {
				waitSubscribers(t, br, base)
				return
			}
		case <-deadline:
			t.Fatal("stream not closed 3 s after its context ended")
		}
	}
}
