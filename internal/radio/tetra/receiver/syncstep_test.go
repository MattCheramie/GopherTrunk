package receiver

import (
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
)

// realAirCCFixture is the marginal real-air TETRA control channel (144 kHz
// cs16, ~2 s) the ccdecoder equalizer and AFC-step tests replay.
const realAirCCFixture = "../../../scanner/ccdecoder/testdata/tetra_cc_sync_loss_2s_144k.cs16"

func loadRealAirCC(t *testing.T, loops int) []complex64 {
	t.Helper()
	raw, err := os.ReadFile(realAirCCFixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	one := make([]complex64, len(raw)/4)
	for i := range one {
		re := int16(binary.LittleEndian.Uint16(raw[i*4:]))
		im := int16(binary.LittleEndian.Uint16(raw[i*4+2:]))
		one[i] = complex(float32(re)/32768, float32(im)/32768)
	}
	out := make([]complex64, 0, len(one)*loops)
	for i := 0; i < loops; i++ {
		out = append(out, one...)
	}
	return out
}

type syncObs struct {
	start int
	rot   uint8
}

// realAirCC wires the production CC receiver options to a control channel
// whose SyncRotationSink records every CRC-valid sync burst and, when step is
// set, feeds it to ObserveSyncBurst.
func realAirCC(t *testing.T, step bool) (*Receiver, *[]syncObs) {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	obs := &[]syncObs{}
	var rx *Receiver
	cc := tetra.New(tetra.Options{Bus: bus, SystemName: "afc", FrequencyHz: 467_912_500,
		SyncRotationSink: func(rot uint8, start int) {
			*obs = append(*obs, syncObs{start: start, rot: rot})
			if step {
				rx.ObserveSyncBurst(rot, start)
			}
		}})
	cc.SetChannelCoding(tetra.ChannelCodingOn)
	ch, _ := tetra.ParseChannelType("")
	cc.SetExpectedChannel(ch)
	rx = New(Options{
		SampleRateHz:        144_000,
		DibitSink:           func(d []uint8, b int) { cc.Process(d, b) },
		SoftSink:            func(d []complex64, b int) { cc.StashSoft(d, b) },
		ClockMode:           ClockGardner,
		GardnerGain:         0.005,
		EnableAFC:           true,
		EnableChannelFilter: true,
		EnableEqualizer:     true,
	})
	return rx, obs
}

// pokeBuckets moves the AFC's smoothed estimate by k buckets without
// touching its confidence: the state of an established track that has just
// latched the wrong bucket.
func pokeBuckets(rx *Receiver, k int) {
	rx.afc.omegaEMA += float64(k) * math.Pi / 2
	rx.afc.omega = rx.afc.omegaEMA
}

// TestSyncRotationFollowsAFCBucketError pins the rotation→step mapping from
// the demodulator itself rather than from the table under test: on real air,
// after an established lock, the AFC estimate is pushed k buckets off and the
// rotation the BSCH then decodes at is observed. bucketsForRotation must name
// the step that undoes the push (−k) from that observed rotation and the
// pushed estimate, for ±1 and ±2. (No stepper is wired, so the push persists
// until the AFC's own 18-block re-prime, ~1 s; the window read is 0.6 s.)
func TestSyncRotationFollowsAFCBucketError(t *testing.T) {
	iq := loadRealAirCC(t, 2)
	const rate = 144_000
	const chunk = rate / 100
	pokeAt := int(1.5 * rate)
	window := int(0.6 * rate)
	for _, k := range []int{1, -1, 2, -2} {
		rx, obs := realAirCC(t, false)
		var pokeDibit, firstObs int
		var offAfter float64
		for pos := 0; pos < pokeAt+window; pos += chunk {
			if pos == pokeAt {
				pokeBuckets(rx, k)
				offAfter = rx.CarrierOffsetHz()
				pokeDibit = rx.emitEnd + syncStepFenceMarginDibits
				firstObs = len(*obs)
			}
			rx.Process(iq[pos : pos+chunk])
		}
		var rots []uint8
		for _, o := range (*obs)[firstObs:] {
			if o.start >= pokeDibit {
				rots = append(rots, o.rot)
			}
		}
		t.Logf("estimate pushed %+d bucket(s) to %.0f Hz: BSCH rotations after the push %v", k, offAfter, rots)
		if len(rots) < 3 {
			t.Fatalf("k=%+d: only %d sync bursts decoded after the push", k, len(rots))
		}
		for _, r := range rots {
			if r != rots[0] {
				t.Fatalf("k=%+d: rotations after the push disagree: %v", k, rots)
			}
		}
		if got := bucketsForRotation(rots[0], offAfter); got != -k {
			t.Errorf("k=%+d: observed rotation %d at %.0f Hz maps to a %+d-bucket step, want %+d",
				k, rots[0], offAfter, got, -k)
		}
	}
}

// TestObserveSyncBurstUndoesPushOnRealAir: the same push with the stepper
// wired is undone by exactly one step, and the estimate returns to where it
// was within 0.3 s.
func TestObserveSyncBurstUndoesPushOnRealAir(t *testing.T) {
	iq := loadRealAirCC(t, 2)
	const rate = 144_000
	const chunk = rate / 100
	pokeAt := int(1.5 * rate)
	for _, k := range []int{1, -1, 2, -2} {
		rx, _ := realAirCC(t, true)
		var before float64
		back := -1.0
		for pos := 0; pos+chunk <= len(iq); pos += chunk {
			if pos == pokeAt {
				before = rx.CarrierOffsetHz()
				pokeBuckets(rx, k)
			}
			rx.Process(iq[pos : pos+chunk])
			if pos > pokeAt && back < 0 && math.Abs(rx.CarrierOffsetHz()-before) < 300 {
				back = float64(pos+chunk-pokeAt) / rate
			}
		}
		t.Logf("push %+d: steps %d, estimate back within 300 Hz of %.0f Hz after %.2f s, end %.0f Hz",
			k, rx.CarrierBucketSteps(), before, back, rx.CarrierOffsetHz())
		if rx.CarrierBucketSteps() != 1 {
			t.Errorf("push %+d: %d steps, want exactly 1", k, rx.CarrierBucketSteps())
		}
		if back < 0 || back > 0.3 {
			t.Errorf("push %+d: estimate back after %.2f s, want within 0.3 s", k, back)
		}
	}
}

// primedReceiver returns a receiver whose AFC holds a primed estimate at
// offsetHz, with no IQ processed.
func primedReceiver(offsetHz float64) *Receiver {
	rx := New(Options{SampleRateHz: 144_000, DibitSink: func([]uint8, int) {}, EnableAFC: true})
	rx.afc.track(omegaFromHz(offsetHz))
	rx.afc.omega = rx.afc.omegaEMA
	return rx
}

// TestObserveSyncBurstFence: once a step lands, sync bursts that START before
// its fence were demodulated with the previous estimate (they were already in
// the control channel's look-ahead buffer) and must not count toward another
// step. Two such stale bursts at the old rotation would otherwise form a
// second run and step the estimate a bucket past the carrier.
func TestObserveSyncBurstFence(t *testing.T) {
	rx := primedReceiver(4100) // one bucket high of a −400 Hz carrier
	rx.emitEnd = 10_000
	if _, ok := rx.ObserveSyncBurst(1, 7_000); ok {
		t.Fatal("stepped on one burst")
	}
	st, ok := rx.ObserveSyncBurst(1, 8_020)
	if !ok || st.Buckets != -1 {
		t.Fatalf("second agreeing burst: step %+v ok=%v, want a -1 step", st, ok)
	}
	// Still inside the same DibitSink call: the bursts the control channel
	// decodes next were shaped by the old estimate.
	for _, start := range []int{9_040, 10_000, 10_000 + syncStepFenceMarginDibits - 1} {
		if st, ok := rx.ObserveSyncBurst(1, start); ok {
			t.Fatalf("stale burst at %d (fence %d) stepped again: %+v", start, 10_000+syncStepFenceMarginDibits, st)
		}
	}
	if n := rx.CarrierBucketSteps(); n != 1 {
		t.Fatalf("steps = %d, want 1", n)
	}
	// After the fence a genuine run steps again.
	rx.emitEnd = 20_000
	rx.ObserveSyncBurst(1, 12_000)
	if _, ok := rx.ObserveSyncBurst(1, 13_020); !ok {
		t.Error("a post-fence run of agreeing bursts did not step")
	}
}

// TestSyncStepperRunRules covers what breaks or extends an agreeing run.
func TestSyncStepperRunRules(t *testing.T) {
	const slot = 255
	var s syncStepper
	// A rotation-0 burst between two rotation-1 bursts resets the run.
	if s.observe(1, 0) != 0 || s.observe(0, 4*slot) != 0 || s.observe(1, 8*slot) != 0 {
		t.Error("run survived a rotation-0 burst")
	}
	// A different non-zero rotation restarts it.
	s.reset()
	if s.observe(1, 0) != 0 || s.observe(3, 4*slot) != 0 {
		t.Error("mixed rotations stepped")
	}
	if s.observe(3, 8*slot) != 3 {
		t.Error("two agreeing rotation-3 bursts did not step")
	}
	// A duplicate report of one burst (start within half a slot) counts once.
	s.reset()
	if s.observe(2, 1000) != 0 || s.observe(2, 1000+syncStepDupDibits-1) != 0 {
		t.Error("a duplicate report completed a run")
	}
	// Agreeing bursts further apart than the gap bound do not pair.
	s.reset()
	if s.observe(1, 0) != 0 || s.observe(1, syncStepMaxGapDibits+1) != 0 {
		t.Error("bursts beyond the gap bound paired")
	}
	// Rotation 0 proves the bucket for syncStepProofDibits; a post-fence
	// non-zero burst withdraws the proof.
	s.reset()
	s.observe(0, 5000)
	if !s.proven(5000+syncStepProofDibits-1) || s.proven(5000+syncStepProofDibits) {
		t.Error("rotation-0 proof window wrong")
	}
	s.observe(1, 6000)
	if s.proven(6000) {
		t.Error("a non-zero rotation did not withdraw the proof")
	}
}

// TestBucketsForRotationTwoBucketSign: rotation 2 is ±9000 Hz alike; the step
// goes the way that leaves the smaller estimate.
func TestBucketsForRotationTwoBucketSign(t *testing.T) {
	for _, c := range []struct {
		off  float64
		want int
	}{{8600, -2}, {-9400, 2}, {300, -2}, {-300, 2}} {
		if got := bucketsForRotation(2, c.off); got != c.want {
			t.Errorf("rotation 2 at %.0f Hz: %+d, want %+d", c.off, got, c.want)
		}
	}
}

// TestSyncStepperHoldsAtFalseCandidateFloor: false evidence at the measured
// floor. A random 60-dibit block passes the BSCH CRC and the SYNC PDU parse
// with probability ~6.5e-5 (most at a non-zero rotation), and the sync
// correlator raised 6 candidates in 600 s of random dibits, so on air false
// CRC-valid bursts are far rarer than the pessimistic rate simulated here:
// one non-genuine candidate per second, i.e. a false pass every ~4.3 h. Over
// 30 simulated days on a cell sending its real (rotation-0) sync burst only
// once per multiframe — and over the same 30 days with NO real burst at all
// (a fade) — N = 2 takes no step, while a single-burst rule would have
// stepped on (nearly) every false non-zero candidate.
func TestSyncStepperHoldsAtFalseCandidateFloor(t *testing.T) {
	const (
		days     = 30
		passRate = 6.5e-5 // false CRC-valid passes per second
		dibitsPS = 18_000
	)
	horizon := float64(days * 86_400)
	for _, realBursts := range []bool{true, false} {
		rng := rand.New(rand.NewSource(11))
		var s syncStepper
		steps, wouldN1 := 0, 0
		nextReal := 0.0
		nextFalse := rng.ExpFloat64() / passRate
		for {
			tNext := nextFalse
			isReal := false
			if realBursts && nextReal < nextFalse {
				tNext, isReal = nextReal, true
			}
			if tNext > horizon {
				break
			}
			start := int(tNext * dibitsPS)
			if isReal {
				s.observe(0, start)
				nextReal += float64(syncStepMultiframeDibits) / dibitsPS
				continue
			}
			rot := uint8(1 + rng.Intn(3))
			wouldN1++
			if s.observe(rot, start) != 0 {
				steps++
				s.stepped(start + syncStepFenceMarginDibits)
			}
			nextFalse += rng.ExpFloat64() / passRate
		}
		t.Logf("real rotation-0 bursts: %v; %d days, %d false non-zero candidates: N=2 steps %d (an N=1 rule: %d)",
			realBursts, days, wouldN1, steps, wouldN1)
		if steps != 0 {
			t.Errorf("real bursts %v: %d false steps in %d days, want 0", realBursts, steps, days)
		}
	}
}

// TestAFCProvenBucketFoldsAliasEstimates: while the bucket is proven, a raw
// estimate one bucket off is the coarse stage's bias — folded into the EMA's
// bucket and tracked (its fine residual still moves the estimate), never
// re-primed onto. Without the proof the existing 18-block re-prime fires, as
// TestAFCEstablishedTrackEscapesSustainedAliasShift pins.
func TestAFCProvenBucketFoldsAliasEstimates(t *testing.T) {
	const trueHz = 450.0
	a := newCarrierAFC(8)
	establishTrack(a, trueHz)
	a.bucketProven = true
	for i := 0; i < 4*omegaReprimeStreakEstablished; i++ {
		a.track(omegaFromHz(trueHz + 4500 + 150)) // biased raw, carrier drifted +150 Hz
	}
	if got := emaHz(a); math.Abs(got-(trueHz+150)) > 40 {
		t.Fatalf("proven EMA at %.0f Hz, want it to follow the folded estimate to ~%.0f Hz", got, trueHz+150)
	}
	// An off-grid jump is not alias-class: the fast re-prime still applies.
	jumped := trueHz + 3000
	for i := 0; i < omegaReprimeStreak; i++ {
		a.track(omegaFromHz(jumped))
	}
	if got := emaHz(a); math.Abs(got-jumped) > 300 {
		t.Fatalf("off-grid jump under proof: EMA %.0f Hz, want the fast re-prime to ~%.0f Hz", got, jumped)
	}
}

// TestReceiverWithoutSyncEvidenceNeverProvesBucket: a receiver nobody feeds
// sync-burst evidence (the voice chains, DMO) never sets bucketProven, so its
// AFC runs exactly as before.
func TestReceiverWithoutSyncEvidenceNeverProvesBucket(t *testing.T) {
	iq := loadRealAirCC(t, 1)
	rx, _ := realAirCC(t, false)
	const chunk = 1440
	for pos := 0; pos+chunk <= len(iq); pos += chunk {
		rx.Process(iq[pos : pos+chunk])
		if rx.afc.bucketProven {
			t.Fatal("bucketProven set without sync-burst evidence")
		}
	}
}
