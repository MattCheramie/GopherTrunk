package ccdecoder

import (
	"context"
	"log/slog"
	"math/rand"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// phasedIQSource streams a looped "signal" buffer until goQuiet, then a looped
// "quiet" buffer: a control channel that leaves the air while the SDR keeps
// streaming. Chunks are paced a little so the decode queue never sheds them.
type phasedIQSource struct {
	signal, quiet []complex64
	chunk         int

	quietNow      atomic.Bool
	signalSamples atomic.Int64 // delivered while in the signal phase
	quietSamples  atomic.Int64 // delivered since goQuiet
}

func (s *phasedIQSource) goQuiet() { s.quietNow.Store(true) }

func (s *phasedIQSource) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	ch := make(chan []complex64)
	go func() {
		defer close(ch)
		sigOff, quietOff := 0, 0
		for {
			buf, off := s.signal, &sigOff
			if s.quietNow.Load() {
				buf, off = s.quiet, &quietOff
			}
			end := *off + s.chunk
			if end > len(buf) {
				end = len(buf)
			}
			c := buf[*off:end]
			*off = end % len(buf)
			select {
			case <-ctx.Done():
				return
			case ch <- c:
			}
			if s.quietNow.Load() {
				s.quietSamples.Add(int64(len(c)))
			} else {
				s.signalSamples.Add(int64(len(c)))
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return ch, nil
}

// quietRig runs the production decoder on one control channel in its real air
// format and reports its lock edges.
type quietRig struct {
	src    *phasedIQSource
	rateHz float64
	locked chan struct{}
	lost   chan struct{}
}

func (r *quietRig) seconds(samples int64) float64 { return float64(samples) / r.rateHz }

// quietCase is one protocol's control channel for the rig.
type quietCase struct {
	name   string
	proto  trunking.Protocol
	freq   uint32
	rateHz float64
	signal func(rateHz float64) []complex64
}

var quietCases = []quietCase{
	{"motorola", trunking.ProtocolMotorola, 854_562_500, 90_000, func(rate float64) []complex64 {
		return demod.ModulateGFSK(buildMotorolaRealAirBits(8), 25, 4, 0.5, rate, 1200.0)
	}},
	{"p25", trunking.ProtocolP25, 851_012_500, 48_000, func(rate float64) []complex64 {
		return demod.ModulateP25C4FM(buildP25CCDibits(0x293, 60), rate, 1800)
	}},
}

func newQuietRig(t *testing.T, c quietCase) *quietRig {
	t.Helper()
	rng := rand.New(rand.NewSource(1487))
	quiet := make([]complex64, int(c.rateHz))
	for i := range quiet {
		quiet[i] = complex(float32(rng.NormFloat64()*0.05), float32(rng.NormFloat64()*0.05))
	}
	src := &phasedIQSource{signal: c.signal(c.rateHz), quiet: quiet, chunk: 4096}

	bus := events.NewBus(1 << 15)
	t.Cleanup(bus.Close)
	sub := bus.Subscribe()
	t.Cleanup(sub.Close)

	sysName := "Quiet-" + c.name
	d, err := New(Options{
		Bus: bus, Log: slog.Default(), IQ: src, Tuner: fakeTuner{},
		Systems: []trunking.System{{
			Name: sysName, Protocol: c.proto, ControlChannels: []uint32{c.freq},
		}},
		SampleRateHz: c.rateHz,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &quietRig{src: src, rateHz: c.rateHz, locked: make(chan struct{}, 64), lost: make(chan struct{}, 64)}
	go func() {
		for ev := range sub.C {
			switch ev.Kind {
			case events.KindCCLocked:
				r.locked <- struct{}{}
			case events.KindCCLost:
				r.lost <- struct{}{}
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Run(ctx)
	}()
	bus.Publish(events.Event{Kind: events.KindHuntProgress, Payload: trunking.HuntProgress{
		System: sysName, AttemptedFreqHz: c.freq, AttemptIndex: 1, TotalCandidates: 1, At: time.Now(),
	}})
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-r.locked:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: the control channel never locked", c.name)
	}
	return r
}

// TestQuietControlChannelIsDeclaredLost is the issue #1487 rule on the
// production pipelines: a control channel locks, then leaves the air while
// the SDR keeps streaming noise. Before the change nothing ever ended that
// lock, so the hunt stayed parked on a dead frequency until Retune. When the
// carrier comes back the same pipeline locks again.
func TestQuietControlChannelIsDeclaredLost(t *testing.T) {
	for _, c := range quietCases {
		t.Run(c.name, func(t *testing.T) {
			r := newQuietRig(t, c)
			r.src.goQuiet()
			select {
			case <-r.lost:
			case <-time.After(60 * time.Second):
				t.Fatalf("no cc.lost after %.1f s of signal with nothing decoded", r.seconds(r.src.quietSamples.Load()))
			}
			// Signal time, not wall time: at least the window of noise went through.
			if got := r.seconds(r.src.quietSamples.Load()); got < defaultQuietLossWindow.Seconds()-0.5 {
				t.Errorf("lock declared lost after %.1f s of noise, want at least %.0f s", got, defaultQuietLossWindow.Seconds())
			}
			r.src.quietNow.Store(false)
			select {
			case <-r.locked:
			case <-time.After(30 * time.Second):
				t.Fatal("the control channel came back but never locked again")
			}
		})
	}
}

// TestDecodingControlChannelStaysLocked: a control channel that keeps
// decoding is never declared lost, however long it runs.
func TestDecodingControlChannelStaysLocked(t *testing.T) {
	r := newQuietRig(t, quietCases[0])
	start := r.src.signalSamples.Load()
	want := int64(3 * defaultQuietLossWindow.Seconds() * r.rateHz)
	deadline := time.After(60 * time.Second)
	for r.src.signalSamples.Load()-start < want {
		select {
		case <-r.lost:
			t.Fatalf("a decoding control channel was declared lost after %.1f s",
				r.seconds(r.src.signalSamples.Load()-start))
		case <-deadline:
			t.Fatal("the source did not deliver enough signal in time")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// TestQuietLossNeedsAWholeWindow: a fade shorter than the window keeps the
// lock; the count restarts when frames decode again.
func TestQuietLossNeedsAWholeWindow(t *testing.T) {
	r := newQuietRig(t, quietCases[0])
	fade := int64(0.6 * defaultQuietLossWindow.Seconds() * r.rateHz)
	for i := 0; i < 2; i++ {
		r.src.quietSamples.Store(0)
		r.src.goQuiet()
		for r.src.quietSamples.Load() < fade {
			time.Sleep(5 * time.Millisecond)
		}
		r.src.quietNow.Store(false)
		back := r.src.signalSamples.Load()
		for r.src.signalSamples.Load()-back < int64(2*r.rateHz) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	select {
	case <-r.lost:
		t.Fatal("two fades, each shorter than the window, ended the lock")
	default:
	}
}

// fakeQuietPipeline counts frames and records MarkLost calls.
type fakeQuietPipeline struct {
	frames uint64
	lost   int
}

func (f *fakeQuietPipeline) Process([]complex64)   {}
func (f *fakeQuietPipeline) Reset()                {}
func (f *fakeQuietPipeline) Close() error          { return nil }
func (f *fakeQuietPipeline) DecodedFrames() uint64 { return f.frames }
func (f *fakeQuietPipeline) MarkLost()             { f.lost++ }

// TestQuietWatchCountsSamplesWhileLocked pins the bookkeeping: only samples
// processed while locked with no new frame count, and exactly one window of
// them ends the lock.
func TestQuietWatchCountsSamplesWhileLocked(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	d, err := New(Options{Bus: bus, IQ: &fakeIQSource{}, SampleRateHz: 1000})
	if err != nil {
		t.Fatal(err)
	}
	d.quietLossWindow = 10 * time.Second // 10 000 samples at 1 kS/s
	p := &fakeQuietPipeline{frames: 5}
	d.active = p

	step := func(n int) { d.mu.Lock(); d.checkQuietLockLocked(n); d.mu.Unlock() }

	// Not locked: nothing counts.
	for i := 0; i < 30; i++ {
		step(1000)
	}
	if p.lost != 0 {
		t.Fatalf("unlocked: MarkLost called %d times", p.lost)
	}
	d.locked.Store(true)
	step(1000) // arms at the current count
	for i := 0; i < 9; i++ {
		step(1000)
	}
	p.frames++ // a frame decodes at 9 s: the count restarts
	step(1000)
	for i := 0; i < 9; i++ {
		step(1000)
	}
	if p.lost != 0 {
		t.Fatalf("lost after 9 s of silence: MarkLost called %d times", p.lost)
	}
	step(1000) // the 10th second
	if p.lost != 1 {
		t.Fatalf("after 10 s of silence MarkLost called %d times, want 1", p.lost)
	}
}

// TestQuietLossCoversEveryContinuousControlChannel holds the protocol list:
// every pipeline whose control channel transmits without pause takes part,
// and none whose channel is silent between transmissions does.
func TestQuietLossCoversEveryContinuousControlChannel(t *testing.T) {
	continuous := map[trunking.Protocol]bool{
		trunking.ProtocolP25:       true,
		trunking.ProtocolP25Phase2: true,
		trunking.ProtocolDMR:       true, // Tier III
		trunking.ProtocolDPMR:      true,
		trunking.ProtocolNXDN:      true,
		trunking.ProtocolEDACS:     true,
		trunking.ProtocolMotorola:  true,
		trunking.ProtocolMPT1327:   true,
	}
	bus := events.NewBus(64)
	defer bus.Close()
	for _, proto := range RegisteredProtocols() {
		p, ok, err := NewPipeline(proto, PipelineOptions{
			Bus: bus, Log: slog.Default(), SystemName: "S", FrequencyHz: 851_012_500,
			SampleRateHz: ddcTargetForProtocol(proto),
			System:       trunking.System{Name: "S", Protocol: proto, ControlChannels: []uint32{851_012_500}},
		})
		if !ok || err != nil {
			t.Fatalf("%v: NewPipeline ok=%v err=%v", proto, ok, err)
		}
		_, counts := p.(frameCounter)
		_, drops := p.(lockDropper)
		takesPart := counts && drops
		if want := continuous[proto]; takesPart != want {
			t.Errorf("%v: takes part in the quiet-lock rule = %v, want %v", proto, takesPart, want)
		}
		_ = p.Close()
	}
}
