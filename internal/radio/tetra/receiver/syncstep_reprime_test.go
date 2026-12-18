package receiver

import (
	"math"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
)

// TestSyncStepIgnoresBurstsFromBeforeAnAFCReprime: the AFC has two ways out of
// a wrong alias bucket, its own clustered-reject re-prime (afc.go) and the
// sync-burst step, and they must not both correct the same error. A FRESH
// track seeded one bucket off (the 19 Aug shape: a reset re-seeds the estimate
// from one weak block) is re-primed onto the carrier after three blocks,
// ~170 ms. The sync bursts demodulated before that decoded at a non-zero
// rotation, and the second of them can be reported in the very Process call
// the re-prime lands in. Counting it stepped the corrected estimate a bucket
// PAST the carrier, and two more bursts had to step it back: on this real-air
// capture, started 5/12 in, the right bucket was reached after 0.34 s where
// the re-prime alone takes 0.17 s. A re-prime fences the stepper as a step
// does, so every step taken must start from a wrong bucket.
func TestSyncStepIgnoresBurstsFromBeforeAnAFCReprime(t *testing.T) {
	base := loadRealAirCC(t, 1)
	start := 5 * len(base) / 12
	iq := append(append([]complex64{}, base[start:]...), base[:start]...)
	const rate = 144_000
	const chunk = rate / 100
	for _, k := range []int{1, -1} {
		bus := events.NewBus(64)
		var rx *Receiver
		var steps []CarrierStep
		cc := tetra.New(tetra.Options{Bus: bus, SystemName: "afc", FrequencyHz: 467_912_500,
			SyncRotationSink: func(rot uint8, start int) {
				if st, ok := rx.ObserveSyncBurst(rot, start); ok {
					steps = append(steps, st)
				}
			}})
		cc.SetChannelCoding(tetra.ChannelCodingOn)
		ch, _ := tetra.ParseChannelType("")
		cc.SetExpectedChannel(ch)
		rx = New(Options{
			SampleRateHz:        rate,
			DibitSink:           func(d []uint8, b int) { cc.Process(d, b) },
			SoftSink:            func(d []complex64, b int) { cc.StashSoft(d, b) },
			ClockMode:           ClockGardner,
			GardnerGain:         0.005,
			EnableAFC:           true,
			EnableChannelFilter: true,
			EnableEqualizer:     true,
		})
		poked := false
		var carrier float64
		back := -1.0
		var pokeAt int
		for pos := 0; pos+chunk <= len(iq); pos += chunk {
			// Push the estimate as soon as it exists: a fresh track
			// (accSincePrime 0) in the wrong bucket, raw estimates right.
			if !poked && rx.afc.omegaPrimed {
				carrier = rx.CarrierOffsetHz()
				pokeBuckets(rx, k)
				poked, pokeAt = true, pos
			}
			rx.Process(iq[pos : pos+chunk])
			if poked && back < 0 && math.Abs(rx.CarrierOffsetHz()-carrier) < 1500 {
				back = float64(pos+chunk-pokeAt) / rate
			}
		}
		bus.Close()
		t.Logf("fresh track pushed %+d bucket: back in the carrier's bucket after %.2f s, steps %+v", k, back, steps)
		if !poked {
			t.Fatal("the AFC never primed")
		}
		for _, st := range steps {
			if math.Abs(st.FromHz-carrier) < BucketHz/2 {
				t.Errorf("push %+d: stepped %+d bucket(s) from %.0f Hz, which was already the carrier's bucket (carrier %.0f Hz)",
					k, st.Buckets, st.FromHz, carrier)
			}
		}
		if len(steps) > 1 {
			t.Errorf("push %+d: %d steps for one bucket error, want at most 1", k, len(steps))
		}
		if back < 0 || back > 0.25 {
			t.Errorf("push %+d: back in the carrier's bucket after %.2f s, want within 0.25 s (the re-prime alone: 0.17 s)", k, back)
		}
	}
}
