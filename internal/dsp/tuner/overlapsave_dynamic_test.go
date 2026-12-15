package tuner

import (
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func olsTestInput(seed int64, inRate float64, seconds float64) []complex64 {
	r := rand.New(rand.NewSource(seed))
	in := noiseIQ(r, int(inRate*seconds), 0.3)
	tone := newToneGen(inRate, 0.5, 123_456.7).Next(len(in))
	for i := range in {
		in[i] += tone[i]
	}
	return in
}

func exactEqual(t *testing.T, name string, want, got []complex64) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("%s: %d samples, want %d", name, len(got), len(want))
	}
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("%s: sample %d is %v, want %v (not bit-identical)", name, i, got[i], want[i])
		}
	}
}

// Adding a tap mid-stream and removing it again does not change another
// tap's output by a single bit, serial or with workers.
func TestOverlapSaveAddRemoveLeavesOtherTapsExact(t *testing.T) {
	const inRate = 2_400_000.0
	const chunk = 16384
	in := olsTestInput(21, inRate, 1.0)
	for _, workers := range []int{0, 4} {
		run := func(extra bool) []complex64 {
			b, err := NewOverlapSaveBank(inRate, 48000, 0.05)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			var common []complex64
			if _, err := b.AddTapAtRate(123_457.3, 48000, collect(&common)); err != nil {
				t.Fatal(err)
			}
			// A second fixed tap so the worker pool exists from the start.
			if err := b.AddTap(-300_000, func([]complex64) {}); err != nil {
				t.Fatal(err)
			}
			b.EnableWorkers(workers)
			var id TapID
			var extraOut []complex64
			for i, n := 0, 0; i < len(in); i, n = i+chunk, n+1 {
				if extra && n == 20 {
					var err error
					id, _, err = b.OpenTap(500_017, 144000, 0, collect(&extraOut))
					if err != nil {
						t.Fatal(err)
					}
				}
				if extra && n == 90 {
					if err := b.RemoveTap(id); err != nil {
						t.Fatal(err)
					}
				}
				b.Process(in[i:min(i+chunk, len(in))])
			}
			if extra && len(extraOut) == 0 {
				t.Fatal("the extra tap never produced output")
			}
			return common
		}
		ref := run(false)
		got := run(true)
		exactEqual(t, "common tap", ref, got)
	}
}

// A tap opened mid-stream emits, from its first block, exactly the samples
// a tap with the same parameters registered at the start emits for those
// blocks: the fine-tune NCO phase is a function of the block index, so there
// is not even a constant phase offset.
func TestOverlapSaveMidStreamTapMatchesFromStart(t *testing.T) {
	const inRate = 3_000_000.0
	const chunk = 10000 // not a block multiple: adds land mid-block
	in := olsTestInput(22, inRate, 0.8)
	for _, workers := range []int{0, 3} {
		for _, off := range []float64{123_457.3, -401_020, 7.7} {
			b, err := NewOverlapSaveBank(inRate, 48000, 0.05)
			if err != nil {
				t.Fatal(err)
			}
			b.EnableWorkers(workers)
			var early, late []complex64
			if _, err := b.AddTapFiltered(off, 48000, 6250, collect(&early)); err != nil {
				t.Fatal(err)
			}
			if err := b.AddTap(0, func([]complex64) {}); err != nil {
				t.Fatal(err)
			}
			at := -1
			for i, n := 0, 0; i < len(in); i, n = i+chunk, n+1 {
				if n == 37 {
					at = len(early)
					if _, _, err := b.OpenTap(off, 48000, 6250, collect(&late)); err != nil {
						t.Fatal(err)
					}
				}
				b.Process(in[i:min(i+chunk, len(in))])
			}
			b.Close()
			if at <= 0 || len(late) == 0 {
				t.Fatalf("offset %.1f: no output (at %d, late %d)", off, at, len(late))
			}
			exactEqual(t, "mid-stream tap", early[at:], late)
		}
	}
}

// After RemoveTap returns the sink is never called again; handles stay valid
// across other removals and RetuneTap's index counts live taps only.
func TestOverlapSaveRemoveTapAndHandles(t *testing.T) {
	const inRate = 2_400_000.0
	in := olsTestInput(23, inRate, 0.2)
	b, err := NewOverlapSaveBank(inRate, 48000, 0.05)
	if err != nil {
		t.Fatal(err)
	}
	var calls [3]int
	var ids [3]TapID
	for i := range ids {
		i := i
		ids[i], _, err = b.OpenTap(float64(i)*100_000, 48000, 0, func([]complex64) { calls[i]++ })
		if err != nil {
			t.Fatal(err)
		}
	}
	b.Process(in[:100_000])
	if err := b.RemoveTap(ids[0]); err != nil {
		t.Fatal(err)
	}
	if b.TapCount() != 2 {
		t.Fatalf("TapCount %d after a removal, want 2", b.TapCount())
	}
	if err := b.RemoveTap(ids[0]); err == nil {
		t.Error("removing a removed tap succeeded")
	}
	before := calls[0]
	b.Process(in[100_000:200_000])
	if calls[0] != before {
		t.Errorf("removed tap's sink called %d more times", calls[0]-before)
	}
	if calls[1] != 2 || calls[2] != 2 {
		t.Errorf("remaining taps called %d and %d times, want 2 each", calls[1], calls[2])
	}
	// Index 0 is now the tap that was index 1.
	if err := b.RetuneTap(0, 50_000); err != nil {
		t.Fatal(err)
	}
	if err := b.RetuneTapID(ids[2], -50_000); err != nil {
		t.Fatal(err)
	}
	if err := b.RetuneTapID(ids[0], 0); err == nil {
		t.Error("retuning a removed tap succeeded")
	}
	b.Process(in[200_000:300_000])
	b.mu.Lock()
	o1, o2 := b.order[0].offsetHz, b.order[1].offsetHz
	b.mu.Unlock()
	if o1 != 50_000 || o2 != -50_000 {
		t.Errorf("offsets after retune %.0f, %.0f; want 50000, -50000", o1, o2)
	}
}

// RetuneTapID and RetuneTap give the same output (both phase-continuous).
func TestOverlapSaveRetuneTapIDMatchesIndex(t *testing.T) {
	const inRate = 2_400_000.0
	in := olsTestInput(24, inRate, 0.5)
	run := func(byID bool) []complex64 {
		b, _ := NewOverlapSaveBank(inRate, 48000, 0.05)
		var out []complex64
		id, _, err := b.OpenTap(100_000, 48000, 0, collect(&out))
		if err != nil {
			t.Fatal(err)
		}
		for i, n := 0, 0; i < len(in); i, n = i+16384, n+1 {
			if n == 30 {
				if byID {
					err = b.RetuneTapID(id, 103_017)
				} else {
					err = b.RetuneTap(0, 103_017)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			b.Process(in[i:min(i+16384, len(in))])
		}
		return out
	}
	exactEqual(t, "retune by id", run(false), run(true))
}

// Tap changes from another goroutine while the pump runs: no race (run with
// -race), no deadlock, and the fixed tap's output stays bit-identical to a
// bank nobody touched.
func TestOverlapSaveConcurrentTapChanges(t *testing.T) {
	const inRate = 2_400_000.0
	const chunk = 8192
	in := olsTestInput(25, inRate, 1.5)
	ref := runOLSTap(t, inRate, 48000, 123_457.3, in, chunk)
	for _, workers := range []int{0, 4} {
		b, err := NewOverlapSaveBank(inRate, 48000, 0.05)
		if err != nil {
			t.Fatal(err)
		}
		b.EnableWorkers(workers)
		var common []complex64
		if _, err := b.AddTapAtRate(123_457.3, 48000, collect(&common)); err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		var opened, delivered atomic.Int64
		for g := 0; g < 3; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				r := rand.New(rand.NewSource(int64(g)))
				var ids []TapID
				for {
					select {
					case <-stop:
						for _, id := range ids {
							if err := b.RemoveTap(id); err != nil {
								t.Error(err)
							}
						}
						return
					default:
					}
					switch op := r.Intn(4); {
					case op == 0 || len(ids) == 0:
						rate := []float64{48000, 144000, 24000}[r.Intn(3)]
						id, _, err := b.OpenTap((r.Float64()-0.5)*2e6, rate, 0, func(o []complex64) {
							if len(o) > 0 {
								delivered.Add(1)
							}
						})
						if err != nil {
							t.Error(err)
							return
						}
						opened.Add(1)
						ids = append(ids, id)
					case op == 1:
						i := r.Intn(len(ids))
						if err := b.RemoveTap(ids[i]); err != nil {
							t.Error(err)
						}
						ids = append(ids[:i], ids[i+1:]...)
					case op == 2:
						if err := b.RetuneTapID(ids[r.Intn(len(ids))], (r.Float64()-0.5)*2e6); err != nil {
							t.Error(err)
						}
					default:
						_ = b.TapCount()
					}
				}
			}(g)
		}
		for i := 0; i < len(in); i += chunk {
			b.Process(in[i:min(i+chunk, len(in))])
		}
		close(stop)
		wg.Wait()
		b.Process(nil)
		if b.TapCount() != 1 {
			t.Errorf("workers %d: TapCount %d after every opener removed its taps, want 1", workers, b.TapCount())
		}
		b.Close()
		t.Logf("workers %d: %d taps opened, %d non-empty deliveries", workers, opened.Load(), delivered.Load())
		if opened.Load() == 0 || delivered.Load() == 0 {
			t.Errorf("workers %d: the concurrent taps never ran (opened %d, delivered %d)", workers, opened.Load(), delivered.Load())
		}
		exactEqual(t, "fixed tap under concurrent changes", ref, common)
	}
}

// Close stops the worker pool, but an engine restarted on the same bank
// (Run returns on an IQ stream death and runs again) gets a fresh pool and
// the same output as a bank that was never closed.
func TestOverlapSaveCloseThenProcessRebuildsPool(t *testing.T) {
	const inRate = 2_400_000.0
	in := olsTestInput(26, inRate, 0.4)
	run := func(closeMid bool) ([]complex64, bool) {
		b, _ := NewOverlapSaveBank(inRate, 48000, 0.05)
		var out []complex64
		b.AddTap(100_000, collect(&out))
		b.AddTap(-200_000, func([]complex64) {})
		b.EnableWorkers(4)
		half := len(in) / 2
		b.Process(in[:half])
		if closeMid {
			b.Close()
			b.Close() // idempotent
		}
		b.Process(in[half:])
		pooled := b.pool != nil
		b.Close()
		return out, pooled
	}
	ref, _ := run(false)
	// A bank that kept its stopped pool would block forever in the second
	// Process; fail on a deadline instead of hanging the package.
	type result struct {
		out    []complex64
		pooled bool
	}
	done := make(chan result, 1)
	go func() {
		out, pooled := run(true)
		done <- result{out, pooled}
	}()
	var got []complex64
	var pooled bool
	select {
	case r := <-done:
		got, pooled = r.out, r.pooled
	case <-time.After(10 * time.Second):
		t.Fatal("Process after Close did not return: the stopped worker pool was reused")
	}
	if !pooled {
		t.Error("no worker pool after Close and another Process")
	}
	exactEqual(t, "output across Close", ref, got)
}
