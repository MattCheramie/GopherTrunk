package widebandt2

import (
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	p25phase1 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
)

// TestBuildChannelP25Phase1WiresPhase2Options is the regression test for
// issue #882: a wideband Phase 1 control channel on a hybrid system
// (Phase 1 CC issuing Phase 2 TDMA voice grants — e.g. Victorian MMR)
// must forward the per-system Phase 2 configuration into the Phase 1 CC
// decoder, which stamps it onto every Phase 2 grant it publishes. Before
// the fix buildChannel constructed p25phase1.Options without those
// fields, so they defaulted to zero and the operator's settings never
// reached the voice composer. The settings #882 was about (trellis / RS /
// interleave / scrambler) belonged to the old working-model framing and
// are no longer read; the receiver options that remain take the same path.
//
// The equivalent ccdecoder pipeline already wires these (see
// newP25Phase1Pipeline in ccdecoder/pipelines.go); this pins the
// wideband path to the same behaviour.
func TestBuildChannelP25Phase1WiresPhase2Options(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	log := slog.New(slog.NewTextHandler(discardWriter{}, nil))

	const ccHz = 420_012_500
	sys := p25Phase1System("mmr", ccHz)
	// Non-default values, so the test proves the config is forwarded
	// rather than landing on a coincidental default.
	sys.P25Phase2SoftDecision = "on"
	sys.P25Phase2Equalizer = "cma"
	sys.P25Phase2DCBlock = "on"

	ch := ChannelConfig{FrequencyHz: ccHz, SystemName: sys.Name}
	ec, err := buildChannel(sys, ch, narrowbandRateHz, bus, log, nil)
	if err != nil {
		t.Fatalf("buildChannel: %v", err)
	}

	cc, ok := ec.processor.(*p25phase1.ControlChannel)
	if !ok {
		t.Fatalf("processor type = %T, want *p25phase1.ControlChannel", ec.processor)
	}

	soft, eq, dc := cc.P25Phase2ReceiverOptions()
	if !soft || !eq || !dc {
		t.Errorf("Phase 2 receiver options = soft %v, equalizer %v, dc block %v; want all true "+
			"(per-system Phase 2 config not forwarded, issue #882)", soft, eq, dc)
	}
}
