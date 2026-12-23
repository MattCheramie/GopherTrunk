package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

// watchRecorder is an SDR that reports what WatchRetunes was told.
type watchRecorder struct {
	plainDevice
	calls []bool
}

func (w *watchRecorder) WatchRetunes(on bool)   { w.calls = append(w.calls, on) }
func (w *watchRecorder) ForeignRetunes() uint64 { return 0 }

// TestPowerTurnsTheRetuneWatcherOff: an iio board tunes itself back when
// another program retunes it while it streams (#1230), which is right for the
// daemon and `capture`. power has a check of its own, which measures a moved
// hop again; a board tuned back under it would read correct afterwards and
// the measurement of the other program's frequency would be kept.
func TestPowerTurnsTheRetuneWatcherOff(t *testing.T) {
	srv := newFakeIIODBoard(t, 0)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	rec := &watchRecorder{plainDevice: plainDevice{dev}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := newPowerIQSource(ctx, rec, 600_000, 10*time.Millisecond, log); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 || rec.calls[0] {
		t.Errorf("WatchRetunes calls = %v, want [false]", rec.calls)
	}
}
