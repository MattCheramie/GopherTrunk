package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// TestPowerHoldsTheAGCGainPerHop is the #1230 retest of 2 Dec. On the
// reporter's PlutoSky, the -gain auto sweep still had the tuner's DC line in
// a busy hop, and the same sweep at a fixed -gain 400 came out clean in all
// six hops: the AGC stepping its gain mid-hop moves the AD9361's DC offset,
// and an offset that moves cannot be removed.
//
// The board here behaves the same way: while its AGC runs, the offset jumps
// every few FFT frames; held at a manual gain, it stands still. With -gain
// auto, `power` must let the AGC choose each hop's gain after the retune and
// then hold it while the hop integrates, so the line is removed as it is at
// a fixed gain.
func TestPowerHoldsTheAGCGainPerHop(t *testing.T) {
	const rate = 600_000
	r, _ := powersweep.ParseRange("100.0M:100.9M:5k")
	plan, err := powersweep.NewPlan(r, rate, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	const noise = 0.01
	// An offset 10 dB over the noise in the centre bin of a Hann FFT: a
	// steady offset of amplitude a reads a²·n/1.5 there, against 2·noise².
	dc := math.Sqrt(10 * 2 * noise * noise * 1.5 / float64(plan.FFTSize))

	sweep := func(hold bool) (centreOver []float64, notes string, srv *fakeIIODBoard) {
		srv = newFakeIIODBoard(t, 0) // nothing on the air
		srv.noise, srv.dc = noise, dc
		srv.agcJumpFrames, srv.agcFFT, srv.agcGainDB = 4, plan.FFTSize, 41
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
		if err != nil {
			t.Fatal(err)
		}
		defer dev.Close()
		if err := dev.SetSampleRate(rate); err != nil {
			t.Fatal(err)
		}
		if err := dev.SetGain(-1); err != nil { // -gain auto
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		const settle = 60 * time.Millisecond
		src, err := newPowerIQSource(ctx, dev, rate, settle, log)
		if err != nil {
			t.Fatal(err)
		}
		var nb bytes.Buffer
		var sweepSrc powersweep.Source = src
		sched := powerSchedule{every: time.Second, single: true}
		if hold {
			s, h := powerSweepSource(src, dev, -1, settle, &nb)
			if h == nil {
				t.Fatal("no gain hold for an iio board at -gain auto")
			}
			sweepSrc = s
			sched.fixedGain, sched.heldGain = true, h.gainAt
		}
		sched.dcReport = true
		var out bytes.Buffer
		w := bufio.NewWriter(&out)
		if err := runPowerSweeps(ctx, sweepSrc, plan, powersweep.Integration{Samples: 800 * plan.FFTSize}, sched,
			w, &nb, time.Now, sleepCtx, nil); err != nil {
			t.Fatal(err)
		}
		return csvCentreOverMedian(t, out.String(), plan), nb.String(), srv
	}

	// The fixture: with the AGC left running, the line stays, as it did on
	// the board.
	over, _, _ := sweep(false)
	for h, o := range over {
		if o < 5 {
			t.Fatalf("hop %d with the AGC running: centre %.1f dB over the median; the fixture should leave the line", h, o)
		}
	}

	over, notes, srv := sweep(true)
	for h, o := range over {
		if o > 1 {
			t.Errorf("hop %d with the AGC's gain held: centre %.1f dB over the median, want the line removed", h, o)
		}
	}
	if strings.Contains(notes, "still at the centre") {
		t.Errorf("a held gain still left a DC line:\n%s", notes)
	}
	if !strings.Contains(notes, "gain held at 41 dB") {
		t.Errorf("-dc-report lacks the held gain:\n%s", notes)
	}
	srv.mu.Lock()
	modes, gains := append([]string(nil), srv.modes...), append([]string(nil), srv.gainsSet...)
	srv.mu.Unlock()
	// SetGain(-1) at start-up, then per hop: back to the AGC before the
	// retune, manual at the AGC's gain after it.
	want := []string{"slow_attack"}
	for range plan.Hops {
		want = append(want, "slow_attack", "manual")
	}
	if strings.Join(modes, ",") != strings.Join(want, ",") {
		t.Errorf("gain_control_mode writes %v, want %v", modes, want)
	}
	if len(gains) != len(plan.Hops) || gains[0] != "41" {
		t.Errorf("hardwaregain writes %v, want 41 once per hop", gains)
	}
}

// TestPowerGainHoldOnlyForAutoGain: a fixed -gain is already still, and a
// tuner that cannot hold its AGC's gain sweeps as before.
func TestPowerGainHoldOnlyForAutoGain(t *testing.T) {
	srv := newFakeIIODBoard(t, 0)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dev, _, err := openPowerDevice("", srv.ln.Addr().String(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src, err := newPowerIQSource(ctx, dev, 600_000, 10*time.Millisecond, log)
	if err != nil {
		t.Fatal(err)
	}
	if _, h := powerSweepSource(src, dev, 400, 10*time.Millisecond, nil); h != nil {
		t.Error("a fixed -gain 400 got a gain hold")
	}
	if _, h := powerSweepSource(src, plainDevice{dev}, -1, 10*time.Millisecond, nil); h != nil {
		t.Error("a tuner without sdr.GainHolder got a gain hold")
	}
}

// plainDevice hides every optional extension of the device it wraps.
type plainDevice struct{ sdr.Device }
