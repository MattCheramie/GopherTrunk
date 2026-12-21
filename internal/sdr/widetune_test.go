package sdr

import (
	"context"
	"strings"
	"testing"
)

// narrowDev records SetCenterFreq; it has no WideTuner.
type narrowDev struct {
	tuned []uint32
}

func (d *narrowDev) Info() Info                    { return Info{Driver: "narrow"} }
func (d *narrowDev) SetCenterFreq(hz uint32) error { d.tuned = append(d.tuned, hz); return nil }
func (d *narrowDev) SetSampleRate(uint32) error    { return nil }
func (d *narrowDev) SetGain(int) error             { return nil }
func (d *narrowDev) SetPPM(int) error              { return nil }
func (d *narrowDev) SetBiasTee(bool) error         { return nil }
func (d *narrowDev) Close() error                  { return nil }
func (d *narrowDev) StreamIQ(context.Context) (<-chan []complex64, error) {
	return nil, nil
}
func (d *narrowDev) FreqRange() (uint32, uint32) { return 24_000_000, 1_766_000_000 }

// wideDev records both tuning methods.
type wideDev struct {
	narrowDev
	wide []uint64
}

func (d *wideDev) SetCenterFreqHz(hz uint64) error  { d.wide = append(d.wide, hz); return nil }
func (d *wideDev) FreqRangeHz() (uint64, uint64)    { return 1_000_000, 6_000_000_000 }
func (d *wideDev) FreqRange() (minHz, maxHz uint32) { return 1_000_000, MaxNarrowTuneHz }

// TestTuneHzUsesWideTuner: a WideTuner gets every frequency through
// SetCenterFreqHz, above 4.29 GHz included.
func TestTuneHzUsesWideTuner(t *testing.T) {
	d := &wideDev{}
	for _, hz := range []uint64{462_000_000, 5_800_000_000} {
		if err := TuneHz(d, hz); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.tuned) != 0 || len(d.wide) != 2 || d.wide[1] != 5_800_000_000 {
		t.Fatalf("narrow %v, wide %v: want both through SetCenterFreqHz", d.tuned, d.wide)
	}
	lo, hi, ok := TuneRangeHz(d)
	if !ok || lo != 1_000_000 || hi != 6_000_000_000 {
		t.Fatalf("range %d-%d (%v), want the wide range", lo, hi, ok)
	}
}

// TestTuneHzRefusesWhatSetCenterFreqCannotCarry: without WideTuner, a
// frequency above 4.294967295 GHz is refused by name instead of wrapping to
// a low one (5.8 GHz as uint32 is 1.505 GHz).
func TestTuneHzRefusesWhatSetCenterFreqCannotCarry(t *testing.T) {
	d := &narrowDev{}
	if err := TuneHz(d, MaxNarrowTuneHz); err != nil {
		t.Fatal(err)
	}
	err := TuneHz(d, 5_800_000_000)
	if err == nil || !strings.Contains(err.Error(), "5800.000000 MHz") || !strings.Contains(err.Error(), "narrow driver") {
		t.Fatalf("err = %v, want 5.8 GHz refused naming the driver", err)
	}
	if len(d.tuned) != 1 || d.tuned[0] != MaxNarrowTuneHz {
		t.Fatalf("tuned %v, want only the in-range frequency", d.tuned)
	}
	lo, hi, ok := TuneRangeHz(d)
	if !ok || lo != 24_000_000 || hi != 1_766_000_000 {
		t.Fatalf("range %d-%d (%v), want FreqRange's", lo, hi, ok)
	}
}
