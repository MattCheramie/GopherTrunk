package widebandt2

import (
	"context"
	"log/slog"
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
