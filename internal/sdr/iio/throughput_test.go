package iio

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestThroughputMeterWarnsOnceWhenShort(t *testing.T) {
	m := throughputMeter{rate: 4_800_000}
	t0 := time.Unix(1000, 0)
	// The #1230 reporter's board: 131072-sample buffers, one every 57 ms
	// (about 2.3 MS/s of the 4.8 configured).
	const buf = 131072
	step := 57 * time.Millisecond
	var warned int
	var delivered float64
	for i := 0; i < 400; i++ {
		d, short := m.observe(t0.Add(time.Duration(i)*step), buf)
		if d > 0 {
			delivered = d
		}
		if short {
			warned++
		}
	}
	if warned != 1 {
		t.Errorf("warned %d times, want once", warned)
	}
	if delivered < 2.2e6 || delivered > 2.4e6 {
		t.Errorf("delivered %.0f S/s, want ~2.3 MS/s", delivered)
	}
}

func TestThroughputMeterQuietWhenKeepingUp(t *testing.T) {
	m := throughputMeter{rate: 2_400_000}
	t0 := time.Unix(1000, 0)
	buf := 65536
	step := time.Duration(float64(buf) / 2_400_000 * float64(time.Second))
	for i := 0; i < 1000; i++ {
		// Jitter: every tenth buffer late by a third of a period, the next
		// one early by as much, as a link that keeps up on average does.
		jit := time.Duration(0)
		switch i % 10 {
		case 4:
			jit = step / 3
		}
		if _, short := m.observe(t0.Add(time.Duration(i)*step+jit), buf); short {
			t.Fatalf("warned at buffer %d on a link that keeps up", i)
		}
	}
}

func TestThroughputWarningNamesTheNumbers(t *testing.T) {
	w := throughputWarning("192.168.1.179:30431", 4_800_000, 2_300_000)
	for _, want := range []string{"2.30 MS/s of the 4.80 MS/s", "(48%)", "74 Mbit/s", "needs 154 Mbit/s", "2.30 MS/s or less"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning lacks %q:\n%s", want, w)
		}
	}
}

// TestStreamIQWarnsWhenTheBoardDeliversTooLittle drives the real stream
// against a fake iiod that takes twice a buffer's duration to send it, the
// #1230 shape. Before this check such a stream ran with holes and said nothing.
func TestStreamIQWarnsWhenTheBoardDeliversTooLittle(t *testing.T) {
	old := throughputWindow
	throughputWindow = 400 * time.Millisecond
	defer func() { throughputWindow = old }()

	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	logs := &lockedBuffer{}
	dev.log = slog.New(slog.NewTextHandler(logs, nil))
	if err := dev.SetSampleRate(300_000); err != nil { // 8192-sample buffers, 27 ms each
		t.Fatal(err)
	}
	const samples = 8192
	payload := make([]byte, samples*4)
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, _ int) {
		if n != samples*4 {
			fmt.Fprintf(w, "-22\n")
			return
		}
		time.Sleep(55 * time.Millisecond) // about half the rate
		writeChunk(w, payload, true)
	}
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for !strings.Contains(logs.String(), "the board delivers") {
		select {
		case <-ch:
		case <-deadline:
			t.Fatalf("no throughput warning; log:\n%s", logs.String())
		}
	}
	if !strings.Contains(logs.String(), "of the 0.30 MS/s configured") {
		t.Errorf("warning does not name the configured rate:\n%s", logs.String())
	}
}

// lockedBuffer is a bytes.Buffer the stream goroutine writes while the test
// reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
