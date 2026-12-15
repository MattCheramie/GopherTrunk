package widebandt2

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// restreamDevice hands out a fresh IQ stream on every StreamIQ call: a few
// chunks, then the channel closes while ctx is still live (a stream death).
// That is what the engine sees across runWidebandWithRetry's reacquire, which
// runs the same Engine (and so the same tuner bank) again.
type restreamDevice struct {
	chunks, chunkLen int
}

func (d *restreamDevice) Info() sdr.Info             { return sdr.Info{Driver: "mock", Serial: "WB-RESTART"} }
func (d *restreamDevice) SetCenterFreq(uint32) error { return nil }
func (d *restreamDevice) SetSampleRate(uint32) error { return nil }
func (d *restreamDevice) SetGain(int) error          { return nil }
func (d *restreamDevice) SetPPM(int) error           { return nil }
func (d *restreamDevice) SetBiasTee(bool) error      { return nil }
func (d *restreamDevice) Close() error               { return nil }
func (d *restreamDevice) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	ch := make(chan []complex64)
	go func() {
		defer close(ch)
		for i := 0; i < d.chunks; i++ {
			select {
			case <-ctx.Done():
				return
			case ch <- make([]complex64, d.chunkLen):
			}
		}
	}()
	return ch, nil
}

// TestEngineRunAgainAfterStreamDeath: Run closes the bank's worker pool on
// the way out, and the daemon runs the same engine again after reacquiring
// the SDR. The second Run must decode, not hang in its first bank.Process.
func TestEngineRunAgainAfterStreamDeath(t *testing.T) {
	if tuner.DefaultTapWorkers() < 2 {
		t.Skip("host has too few CPUs for the bank's worker pool")
	}
	dense := []uint32{
		439787500, 440012500, 440062500, 440087500, 440112500, 440187500, 440262500,
		440312500, 440362500, 440387500, 440437500, 440462500, 440487500, 440512500,
		440562500, 440587500, 440712500, 440737500,
	}
	cases := []struct {
		name     string
		rate     uint32
		center   uint32
		freqs    []uint32
		strategy string
	}{
		{"ddc two taps", 2_400_000, 453_500_000, []uint32{453_125_000, 453_775_000}, "ddc"},
		{"polyphase 18 taps", 10_000_000, 441_700_000, dense, "polyphase"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bus := events.NewBus(64)
			defer bus.Close()
			chans := make([]ChannelConfig, len(tc.freqs))
			for i, f := range tc.freqs {
				chans[i] = ChannelConfig{FrequencyHz: f, SystemName: "x"}
			}
			e, err := New(Options{
				Device: &restreamDevice{chunks: 3, chunkLen: 8192}, Bus: bus,
				SampleRateHz: tc.rate, CenterFreqHz: tc.center,
				TunerStrategy: tc.strategy,
				Channels:      chans,
				Systems:       []trunking.System{t2System("x")},
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			for run := 1; run <= 2; run++ {
				done := make(chan error, 1)
				go func() { done <- e.Run(ctx) }()
				select {
				case err := <-done:
					if !errors.Is(err, ErrIQStreamClosed) {
						t.Fatalf("run %d: Run = %v, want ErrIQStreamClosed", run, err)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("run %d: Run did not finish its stream within 5s", run)
				}
			}
		})
	}
}
