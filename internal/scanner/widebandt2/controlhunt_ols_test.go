package widebandt2

import (
	"context"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The #1412 rotating-control-channel walk on the overlap-save bank: the
// hunt retunes its overlap-save tap in place and follows the live control
// channel exactly as it does on a DDC tap (same cc.locked / cc.lost
// sequence, same retune and loss counts), with a shared tap opened ahead of
// the run sitting after the hunt's tap in the bank so the hunt's index is
// unaffected.
func TestControlHuntFollowsARotatingControlChannelOnOverlapSave(t *testing.T) {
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
		TunerStrategy:          "ols",
		Systems:                []trunking.System{sys},
		ControlHunt:            true,
		ControlHuntDwell:       600 * time.Millisecond,
		ControlHuntLossTimeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ols, ok := e.bank.(*tuner.OverlapSaveBank)
	if !ok || ols.TapCount() != 1 {
		t.Fatalf("bank = %T (strategy %s); a hunt with tuner_strategy ols must run one overlap-save tap", e.bank, e.strategyTag)
	}
	shared, err := e.OpenSharedTap(-300_000, 48_000)
	if err != nil {
		t.Fatal(err)
	}
	defer shared.Close()
	go func() {
		for range shared.C() { //nolint:revive // drain
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_ = e.Run(ctx)
	time.Sleep(50 * time.Millisecond)
	stop()

	st, ok := e.ControlHunt()
	if !ok {
		t.Fatal("ControlHunt() reports no hunt")
	}
	evs.mu.Lock()
	defer evs.mu.Unlock()
	t.Logf("hunt status %+v; cc.locked %v; cc.lost %v", st, evs.locked, evs.lost)
	if want := []uint32{firstHz, secondHz}; !equalU32(evs.locked, want) {
		t.Errorf("cc.locked %v, want %v", evs.locked, want)
	}
	if want := []uint32{firstHz}; !equalU32(evs.lost, want) {
		t.Errorf("cc.lost %v, want %v", evs.lost, want)
	}
	if st.State != ControlHuntLocked || st.LockedHz != secondHz {
		t.Errorf("final hunt state %s on %d, want locked on %d", st.State, st.LockedHz, secondHz)
	}
	if st.Losses != 1 || st.Retunes != 2 {
		t.Errorf("hunt Losses=%d Retunes=%d, want 1 and 2", st.Losses, st.Retunes)
	}
}

// Two systems' control hunts on one wideband SDR (#1467) on the
// overlap-save bank: the same walk as on the DDC bank, with one site going
// quiet while the other's tap never moves.
func TestControlHuntsAreIndependentOnRealAirOverlapSave(t *testing.T) {
	controlHuntsAreIndependentOnRealAir(t, "ols")
}

// ols with control hunts is accepted (and polyphase still refused).
func TestControlHuntAcceptsOverlapSave(t *testing.T) {
	p25 := trunking.System{Name: "S", Protocol: trunking.ProtocolP25,
		ControlChannels: []uint32{851_250_000, 859_487_500}}
	for _, hunts := range []bool{false, true} {
		o := Options{
			Log: huntTestLog(t), Device: newMockDevice(nil), Bus: events.NewBus(16),
			SampleRateHz: 10_000_000, CenterFreqHz: 855_368_750,
			Systems: []trunking.System{p25}, TunerStrategy: "ols",
		}
		if hunts {
			o.ControlHunts = []ControlHuntSpec{{System: "S"}}
		} else {
			o.ControlHunt = true
		}
		e, err := New(o)
		if err != nil {
			t.Fatalf("ols hunt (control_hunts=%v) rejected: %v", hunts, err)
		}
		ols, ok := e.bank.(*tuner.OverlapSaveBank)
		if !ok {
			t.Fatalf("ols hunt built %T (%s)", e.bank, e.strategyTag)
		}
		if n := ols.TapCount(); n != 1 {
			t.Errorf("one hunt built %d overlap-save taps, want 1", n)
		}
	}
}
