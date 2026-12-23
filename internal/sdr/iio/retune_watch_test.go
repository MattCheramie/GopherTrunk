package iio

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

const loKey = "iio:device0 altvoltage0 frequency"

// streamingFake opens a fake board whose writes stick, starts a stream that
// keeps delivering IQ, and returns the device and the board.
func streamingFake(t *testing.T) (*fakeIIOD, *device) {
	t.Helper()
	f := newFakeIIOD(t)
	f.mu.Lock()
	f.writesStick = true
	f.readbuf = func(w io.Writer, devID string, n int, call int) {
		time.Sleep(5 * time.Millisecond)
		writeChunk(w, make([]byte, n), true)
	}
	f.mu.Unlock()
	dev := openFake(t, f, Spec{})
	dev.retuneCheck = 20 * time.Millisecond
	if err := dev.SetSampleRate(300_000); err != nil {
		t.Fatal(err)
	}
	if err := dev.SetCenterFreq(446_000_000); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range ch {
		}
	}()
	return f, dev
}

func (f *fakeIIOD) attr(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attrs[key]
}

func (f *fakeIIOD) setAttr(key, v string) {
	f.mu.Lock()
	f.attrs[key] = v
	f.mu.Unlock()
}

// TestStreamUndoesAnotherProgramsRetune covers the daemon and `capture` on a
// board another program also uses (#1230). iiod takes a retune from any
// client and tells no other: only `power` read the tuning back, so a daemon
// sharing the board decoded the other program's frequency with nothing in
// the log. A streaming device now reads its tuning back, tunes the board
// back and counts it.
func TestStreamUndoesAnotherProgramsRetune(t *testing.T) {
	f, dev := streamingFake(t)

	// Another program moves the board to 200 MHz.
	f.setAttr(loKey, "200000000")
	deadline := time.Now().Add(5 * time.Second)
	for f.attr(loKey) != "446000000" || dev.ForeignRetunes() != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("board at %s Hz with %d retunes counted; want it tuned back to 446000000 and 1 counted",
				f.attr(loKey), dev.ForeignRetunes())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The synthesiser's own rounding is not a retune.
	f.setAttr(loKey, "446000003")
	time.Sleep(150 * time.Millisecond)
	if n := dev.ForeignRetunes(); n != 1 {
		t.Errorf("a board 3 Hz from the request counted as retuned: %d retunes", n)
	}
	if got := f.attr(loKey); got != "446000003" {
		t.Errorf("a board 3 Hz from the request was written again: reads %s", got)
	}

	// This program's own retunes are not counted.
	for _, hz := range []uint32{450_000_000, 451_000_000, 452_000_000} {
		if err := dev.SetCenterFreq(hz); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n := dev.ForeignRetunes(); n != 1 {
		t.Errorf("this program's own retunes counted: %d retunes, want 1", n)
	}
}

// TestWatchRetunesOffLeavesTheBoardAlone: `power` has a check of its own,
// which measures a moved hop again; a board tuned back under it would hide
// the move and the contaminated measurement would be kept. It turns the
// watcher off.
func TestWatchRetunesOffLeavesTheBoardAlone(t *testing.T) {
	f, dev := streamingFake(t)
	dev.WatchRetunes(false)
	before := len(f.commands())
	f.setAttr(loKey, "200000000")
	time.Sleep(150 * time.Millisecond)
	if got := f.attr(loKey); got != "200000000" {
		t.Errorf("watcher off, but the board was tuned back: reads %s", got)
	}
	if n := dev.ForeignRetunes(); n != 0 {
		t.Errorf("watcher off, but %d retunes counted", n)
	}
	for _, c := range f.commands()[before:] {
		if strings.HasPrefix(c, "READ iio:device0 OUTPUT altvoltage0 frequency") {
			t.Errorf("watcher off, but the tuning was read: %q", c)
			break
		}
	}
}
