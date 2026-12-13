package widebandt2

import (
	"context"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// rmrClusteredChunks loads the #881 real-air fixture (0.25 s of an RTL-SDR
// at 166.55 MHz, 2.048 MS/s: live P25 control channels at 166.450 / 166.4625
// MHz, NAC 365, and 166.650 MHz, NAC 362) as RTL-sized chunks.
func rmrClusteredChunks(t *testing.T) [][]complex64 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rmr-clustered-cc-2048k.u8"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	iq := make([]complex64, len(raw)/2)
	for i := range iq {
		iq[i] = complex((float32(raw[2*i])-127.5)/127.5, (float32(raw[2*i+1])-127.5)/127.5)
	}
	const chunk = 8192
	var out [][]complex64
	for i := 0; i < len(iq); i += chunk {
		end := min(i+chunk, len(iq))
		out = append(out, append([]complex64(nil), iq[i:end]...))
	}
	return out
}

// noiseChunks is s seconds of low-level white noise at rate: an SDR whose
// control channels have all gone quiet.
func noiseChunks(rate int, s float64, seed int64) [][]complex64 {
	r := rand.New(rand.NewSource(seed))
	const chunk = 8192
	n := int(s * float64(rate))
	var out [][]complex64
	for i := 0; i < n; i += chunk {
		c := make([]complex64, min(chunk, n-i))
		for j := range c {
			c[j] = complex(float32(r.NormFloat64()*0.01), float32(r.NormFloat64()*0.01))
		}
		out = append(out, c)
	}
	return out
}

type ccEventLog struct {
	mu     sync.Mutex
	locked []uint32
	lost   []uint32
}

func (l *ccEventLog) watch(bus *events.Bus) func() {
	sub := bus.Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range sub.C {
			lp, ok := ev.Payload.(trunking.LockedPayload)
			if !ok {
				continue
			}
			l.mu.Lock()
			switch ev.Kind {
			case events.KindCCLocked:
				l.locked = append(l.locked, lp.LockedFrequencyHz())
			case events.KindCCLost:
				l.lost = append(l.lost, lp.LockedFrequencyHz())
			}
			l.mu.Unlock()
		}
	}()
	return func() { sub.Close(); <-done }
}

// TestControlHuntFollowsARotatingControlChannel is #1412 on real air: ONE
// retunable control tap walks a system's candidates and follows the live
// control channel when it moves.
//
//   - 166.500 MHz carries no control channel: the tap dwells and moves on.
//   - 166.450 MHz is live: the tap parks there and cc.locked names 166.450,
//     from the state machine the hunt rebuilt for it.
//   - Then the band goes quiet (the site rotated away). Nothing in the
//     wideband engine ever calls MarkLost on a P25 control channel, so a hunt
//     that waited for cc.lost would park on 166.450 for ever; this one judges
//     loss on decode evidence, publishes cc.lost for 166.450 and moves on.
//   - When the air comes back, the tap finds 166.650, the next live candidate.
//
// All of it on ONE DDC tap: the engine never builds a tap per candidate.
func TestControlHuntFollowsARotatingControlChannel(t *testing.T) {
	const (
		rate     = 2_048_000
		centerHz = 166_550_000
		emptyHz  = 166_500_000
		firstHz  = 166_450_000
		secondHz = 166_650_000
	)
	air := rmrClusteredChunks(t)
	var chunks [][]complex64
	for i := 0; i < 3; i++ {
		chunks = append(chunks, air...)
	}
	chunks = append(chunks, noiseChunks(rate, 0.6, 1)...)
	for i := 0; i < 3; i++ {
		chunks = append(chunks, air...)
	}

	bus := events.NewBus(8192)
	defer bus.Close()
	var evs ccEventLog
	stop := evs.watch(bus)

	sys := trunking.System{Name: "RMR", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{emptyHz, firstHz, secondHz}}
	e, err := New(Options{
		Log:                    huntTestLog(t),
		Device:                 newMockDevice(chunks),
		Bus:                    bus,
		SampleRateHz:           rate,
		CenterFreqHz:           centerHz,
		Systems:                []trunking.System{sys},
		ControlHunt:            true,
		ControlHuntDwell:       600 * time.Millisecond,
		ControlHuntLossTimeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.channels); n != 1 {
		t.Fatalf("engine built %d channels for a 3-candidate hunt, want 1", n)
	}
	if ddc, ok := e.bank.(*tuner.DDCBank); !ok || ddc.TapCount() != 1 {
		t.Fatalf("bank = %T with taps != 1; the hunt must run one DDC tap", e.bank)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// API goroutines read the channel while the pump rebuilds it (-race).
	readers := make(chan struct{})
	readersDone := make(chan struct{})
	go func() {
		defer close(readersDone)
		for {
			select {
			case <-readers:
				return
			default:
				_ = e.ChannelHealth()
				_ = e.Channels()
				_ = e.ChannelProtocolTags()
				_, _ = e.ControlHunt()
			}
		}
	}()
	_ = e.Run(ctx) // ends with the mock stream's close
	close(readers)
	<-readersDone
	time.Sleep(50 * time.Millisecond)
	stop()

	st, ok := e.ControlHunt()
	if !ok {
		t.Fatal("ControlHunt() reports no hunt")
	}
	evs.mu.Lock()
	defer evs.mu.Unlock()
	t.Logf("hunt status %+v; cc.locked %v; cc.lost %v", st, evs.locked, evs.lost)
	// The exact sequence: empty → 166.450 parks → quiet → lost → 166.650.
	if want := []uint32{firstHz, secondHz}; !equalU32(evs.locked, want) {
		t.Errorf("cc.locked %v, want %v (never %d, which carries no control channel)", evs.locked, want, emptyHz)
	}
	if want := []uint32{firstHz}; !equalU32(evs.lost, want) {
		t.Errorf("cc.lost %v, want %v: the hunt must judge loss on decode evidence and close the lock it leaves", evs.lost, want)
	}
	if st.State != ControlHuntLocked || st.LockedHz != secondHz {
		t.Errorf("final hunt state %s on %d, want locked on %d", st.State, st.LockedHz, secondHz)
	}
	if st.Losses != 1 || st.Retunes != 2 {
		t.Errorf("hunt Losses=%d Retunes=%d, want 1 and 2", st.Losses, st.Retunes)
	}
	if got := e.Channels(); len(got) != 1 || got[0] != secondHz {
		t.Errorf("Channels() = %v, want the tap's current frequency [%d]", got, secondHz)
	}
}

func TestControlHuntRejectsBadPlans(t *testing.T) {
	p25 := trunking.System{Name: "S", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{851_250_000, 859_487_500}}
	base := func() Options {
		return Options{
			Log:          slog.New(slog.NewTextHandler(discardWriter{}, nil)),
			Device:       newMockDevice(nil),
			Bus:          events.NewBus(16),
			SampleRateHz: 10_000_000,
			CenterFreqHz: 855_368_750,
			Systems:      []trunking.System{p25},
			ControlHunt:  true,
		}
	}
	if _, err := New(base()); err != nil {
		t.Fatalf("valid 10 MS/s hunt rejected: %v", err)
	}
	cases := []struct {
		name string
		mod  func(*Options)
		want string
	}{
		{"candidate outside the window", func(o *Options) { o.SampleRateHz = 2_400_000 }, "outside this dongle's IQ window"},
		{"polyphase", func(o *Options) { o.TunerStrategy = "polyphase" }, "tuner_strategy ddc"},
		{"not P25", func(o *Options) {
			o.Systems = []trunking.System{{Name: "S", Protocol: trunking.ProtocolDMR, ControlChannels: p25.ControlChannels}}
		}, "P25 Phase 1 / Phase 2"},
		{"two systems, none named", func(o *Options) {
			o.Systems = append(o.Systems, trunking.System{Name: "T", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{855_000_000}})
		}, "needs ControlHuntSystem"},
		{"fixed tap for the hunted system", func(o *Options) {
			o.Channels = []ChannelConfig{{FrequencyHz: 851_250_000, SystemName: "S"}}
		}, "also has a fixed channel"},
	}
	for _, c := range cases {
		o := base()
		c.mod(&o)
		_, err := New(o)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
}

// huntTestLog shows the hunt's own lines in -v output (GT_HUNT_LOG=1).
func huntTestLog(t *testing.T) *slog.Logger {
	if os.Getenv("GT_HUNT_LOG") == "" {
		return slog.New(slog.NewTextHandler(discardWriter{}, nil))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func equalU32(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestControlHuntsAllocateOneTapPerSystem is the multi-system control_hunts
// form: two systems on one wideband device get two independent hunt taps,
// each bound to its own system, at the same tap cost as the fixed+hunt
// workaround.
func TestControlHuntsAllocateOneTapPerSystem(t *testing.T) {
	a := trunking.System{Name: "A", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{851_250_000, 852_000_000}}
	b := trunking.System{Name: "B", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{855_000_000, 856_137_500}}
	bus := events.NewBus(16)
	defer bus.Close()
	e, err := New(Options{
		Log:          huntTestLog(t),
		Device:       newMockDevice(nil),
		Bus:          bus,
		SampleRateHz: 10_000_000,
		CenterFreqHz: 855_368_750,
		Systems:      []trunking.System{a, b},
		ControlHunts: []ControlHuntSpec{{System: "A"}, {System: "B", Dwell: time.Second}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.channels); n != 2 {
		t.Fatalf("engine built %d channels for two hunts, want 2", n)
	}
	if ddc, ok := e.bank.(*tuner.DDCBank); !ok || ddc.TapCount() != 2 {
		t.Fatalf("bank = %T with taps != 2; each hunt must own one DDC tap", e.bank)
	}
	if got := e.Channels(); len(got) != 2 || got[0] != a.ControlChannels[0] || got[1] != b.ControlChannels[0] {
		t.Errorf("Channels() = %v, want the two hunt taps on %d/%d", got, a.ControlChannels[0], b.ControlChannels[0])
	}
	sts := e.ControlHunts()
	if len(sts) != 2 || sts[0].System != "A" || sts[1].System != "B" {
		t.Fatalf("ControlHunts() = %+v, want A then B", sts)
	}
	for _, st := range sts {
		if st.State != ControlHuntHunting || len(st.Candidates) != 2 {
			t.Errorf("hunt %q = %+v, want hunting over 2 candidates", st.System, st)
		}
	}
	if st, ok := e.ControlHunt(); !ok || st.System != "A" {
		t.Errorf("ControlHunt() = %+v (ok=%v), want the legacy view of the first hunt A", st, ok)
	}
}

func TestControlHuntsRejectAmbiguousPlans(t *testing.T) {
	a := trunking.System{Name: "A", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{851_250_000}}
	b := trunking.System{Name: "B", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{855_000_000}}
	base := func() Options {
		return Options{
			Log:          huntTestLog(t),
			Device:       newMockDevice(nil),
			Bus:          events.NewBus(16),
			SampleRateHz: 10_000_000,
			CenterFreqHz: 855_368_750,
			Systems:      []trunking.System{a, b},
			ControlHunts: []ControlHuntSpec{{System: "A"}, {System: "B"}},
		}
	}
	cases := []struct {
		name string
		mod  func(*Options)
		want string
	}{
		{"legacy and list", func(o *Options) { o.ControlHunt = true }, "mutually exclusive"},
		{"duplicate system", func(o *Options) { o.ControlHunts[1].System = "A" }, "listed more than once"},
		{"outside window", func(o *Options) { o.SampleRateHz = 1_000_000 }, "outside this dongle's IQ window"},
	}
	for _, c := range cases {
		o := base()
		c.mod(&o)
		_, err := New(o)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.name, err, c.want)
		}
	}
}

// onlyCarrierAt returns the chunks with everything further than about 20 kHz
// from offsetHz removed, over a low noise floor: the same air with every
// other transmitter switched off. Mix the carrier to DC, low-pass, mix back.
func onlyCarrierAt(chunks [][]complex64, rate int, offsetHz float64, seed int64) [][]complex64 {
	var iq []complex64
	for _, c := range chunks {
		iq = append(iq, c...)
	}
	// Hamming-windowed sinc, 10 kHz cutoff; the transition ends near 36 kHz.
	const taps = 257
	fc := 10_000.0 / float64(rate)
	h := make([]float64, taps)
	var sum float64
	for i := range h {
		m := float64(i - taps/2)
		v := 2 * fc
		if m != 0 {
			v = math.Sin(2*math.Pi*fc*m) / (math.Pi * m)
		}
		h[i] = v * (0.54 - 0.46*math.Cos(2*math.Pi*float64(i)/float64(taps-1)))
		sum += h[i]
	}
	step := 2 * math.Pi * offsetHz / float64(rate)
	base := make([]complex128, len(iq))
	for n, x := range iq {
		sn, cs := math.Sincos(-step * float64(n))
		base[n] = complex128(x) * complex(cs, sn)
	}
	r := rand.New(rand.NewSource(seed))
	out := make([]complex64, len(iq))
	for n := range iq {
		var acc complex128
		for k, c := range h {
			if j := n - k; j >= 0 {
				acc += base[j] * complex(c/sum, 0)
			}
		}
		sn, cs := math.Sincos(step * float64(n))
		y := acc * complex(cs, sn)
		out[n] = complex(float32(real(y)+r.NormFloat64()*0.01), float32(imag(y)+r.NormFloat64()*0.01))
	}
	var res [][]complex64
	for i := 0; i < len(out); i += 8192 {
		res = append(res, out[i:min(i+8192, len(out))])
	}
	return res
}

// TestControlHuntsAreIndependentOnRealAir is control_hunts (#1467) on real
// air: two systems on one wideband device, one retunable control tap each.
// The fixture holds two sites, 166.450 MHz (NAC 365) and 166.650 MHz
// (NAC 362).
//
//   - Both taps park on their site's control channel.
//   - Then the first site goes off the air while the second keeps
//     transmitting. Only the first system's hunt leaves: cc.lost names
//     166.450 and nothing else, and that tap walks on to its next candidate,
//     which is empty.
//   - The second system's tap never moves and never loses its lock.
//   - When the first site comes back its hunt finds it again.
//
// What the #1467 reporter saw on their own two systems, pinned here.
func TestControlHuntsAreIndependentOnRealAir(t *testing.T) {
	controlHuntsAreIndependentOnRealAir(t, "")
}

// controlHuntsAreIndependentOnRealAir runs the walk above with the given
// tuner strategy ("" is the default, which hunts put on the DDC bank).
func controlHuntsAreIndependentOnRealAir(t *testing.T, strategy string) {
	const (
		rate     = 2_048_000
		centerHz = 166_550_000
		northHz  = 166_450_000
		emptyHz  = 166_500_000
		southHz  = 166_650_000
		spareHz  = 166_600_000 // carries nothing; where a coupled hunt would send the south tap
	)
	air := rmrClusteredChunks(t)
	southOnly := onlyCarrierAt(air, rate, southHz-centerHz, 7)
	var chunks [][]complex64
	for range 3 {
		chunks = append(chunks, air...)
	}
	for range 2 {
		chunks = append(chunks, southOnly...)
	}
	for range 4 {
		chunks = append(chunks, air...)
	}

	bus := events.NewBus(8192)
	defer bus.Close()
	var evs ccEventLog
	stop := evs.watch(bus)

	north := trunking.System{Name: "North", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{northHz, emptyHz}}
	south := trunking.System{Name: "South", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{southHz, spareHz}}
	e, err := New(Options{
		Log:          huntTestLog(t),
		Device:       newMockDevice(chunks),
		Bus:          bus,
		SampleRateHz: rate,
		CenterFreqHz: centerHz,
		Systems:      []trunking.System{north, south},
		ControlHunts: []ControlHuntSpec{
			{System: "North", Dwell: 600 * time.Millisecond},
			{System: "South", Dwell: 600 * time.Millisecond},
		},
		ControlHuntLossTimeout: 250 * time.Millisecond,
		TunerStrategy:          strategy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ols := e.bank.(*tuner.OverlapSaveBank); ols != (strategy == "ols") {
		t.Fatalf("strategy %q built %T", strategy, e.bank)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// API goroutines read both hunts while the pump rebuilds one (-race).
	readers := make(chan struct{})
	readersDone := make(chan struct{})
	go func() {
		defer close(readersDone)
		for {
			select {
			case <-readers:
				return
			default:
				_ = e.ChannelHealth()
				_ = e.Channels()
				_ = e.ControlHunts()
			}
		}
	}()
	_ = e.Run(ctx) // ends with the mock stream's close
	close(readers)
	<-readersDone
	time.Sleep(50 * time.Millisecond)
	stop()

	sts := e.ControlHunts()
	if len(sts) != 2 {
		t.Fatalf("ControlHunts() = %+v, want two", sts)
	}
	n, s := sts[0], sts[1]
	evs.mu.Lock()
	defer evs.mu.Unlock()
	t.Logf("north %+v; south %+v; cc.locked %v; cc.lost %v", n, s, evs.locked, evs.lost)

	if s.State != ControlHuntLocked || s.LockedHz != southHz || s.Losses != 0 || s.Retunes != 0 {
		t.Errorf("south hunt = %+v, want locked on %d with no loss and no retune: the north site going quiet must not move it", s, southHz)
	}
	if n.State != ControlHuntLocked || n.LockedHz != northHz || n.Losses != 1 || n.Retunes != 2 {
		t.Errorf("north hunt = %+v, want locked on %d again after 1 loss and 2 retunes (to %d and back)", n, northHz, emptyHz)
	}
	if want := []uint32{northHz}; !equalU32(evs.lost, want) {
		t.Errorf("cc.lost %v, want %v: only the system whose site went quiet loses its control channel", evs.lost, want)
	}
	// Both lock at the start, in either order; the north lock comes again.
	if len(evs.locked) != 3 || evs.locked[2] != northHz ||
		!(evs.locked[0] == northHz && evs.locked[1] == southHz || evs.locked[0] == southHz && evs.locked[1] == northHz) {
		t.Errorf("cc.locked %v, want %d and %d (either order), then %d again", evs.locked, northHz, southHz, northHz)
	}
	if got := e.Channels(); len(got) != 2 || got[0] != northHz || got[1] != southHz {
		t.Errorf("Channels() = %v, want [%d %d]", got, northHz, southHz)
	}
	for _, h := range e.ChannelHealth() {
		if h.Hunting || h.HuntTotal != 2 {
			t.Errorf("health row %s on %d: hunting=%v total=%d, want parked with 2 candidates", h.System, h.FreqHz, h.Hunting, h.HuntTotal)
		}
	}
}
