package ccdecoder

import (
	"io"
	"log/slog"
	"math"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// runP25P1PipelineFor is runP25P1Pipeline with the system's settings given.
func runP25P1PipelineFor(t *testing.T, sys trunking.System, iq []complex64) *p25Phase1Pipeline {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	pp, err := newP25Phase1Pipeline(PipelineOptions{
		Bus: bus, Log: log, SystemName: sys.Name, FrequencyHz: 420_050_000,
		SampleRateHz: 48_000, System: sys,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := pp.(*p25Phase1Pipeline)
	for i := 0; i < len(iq); i += 4096 {
		p.Process(iq[i:min(i+4096, len(iq))])
	}
	return p
}

// TestP25Phase1ChannelFilterSwitch: the channel filter narrows the tuner
// error a control channel tolerates. With the tuner 12 kHz off the strong
// MMR site the carrier lies outside the ±6.25 kHz filter, nothing reaches
// the discriminator and nothing decodes; the receiver before the filter
// decoded it (CoarseAFC removes the offset after the discriminator). An
// operator whose SDR is that far off and cannot be calibrated needs the old
// receiver back: p25_phase1_channel_filter: off. Each setting is checked for
// what it costs as well: "off" decodes the strong neighbour when tuned to
// the empty channel beside it, which is the defect the filter removes.
func TestP25Phase1ChannelFilterSwitch(t *testing.T) {
	raw := loadMMRWide(t)
	sys := func(filter string) trunking.System {
		return trunking.System{Name: "mmr", Protocol: trunking.ProtocolP25, P25Phase1ChannelFilter: filter}
	}
	// Tuned 12 kHz above the strong site's carrier.
	farOff := mmrChannel(raw, 37_500+12_000, math.Inf(-1), 0)
	on := runP25P1PipelineFor(t, sys(""), farOff)
	off := runP25P1PipelineFor(t, sys("off"), farOff)
	t.Logf("tuner 12 kHz off: filter on %d TSBKs, off %d TSBKs (AFC offset %.0f Hz)",
		on.cc.Stats().TSBKDecoded, off.cc.Stats().TSBKDecoded, off.rx.AFCOffsetHz())
	if n := on.cc.Stats().TSBKDecoded; n != 0 {
		t.Errorf("filter on, tuner 12 kHz off: %d TSBKs; this test expects the carrier outside the filter (0)", n)
	}
	if n := off.cc.Stats().TSBKDecoded; n < 30 {
		t.Errorf("p25_phase1_channel_filter: off, tuner 12 kHz off: %d TSBKs, want at least 30 (the unfiltered receiver decodes it)", n)
	}
	if nac := uint16(off.cc.LastNAC()); nac != 0x164 {
		t.Errorf("p25_phase1_channel_filter: off decoded NAC %03x, want 164", nac)
	}
	if steps := off.rx.ChannelFilterSteps(); steps != 0 {
		t.Errorf("filter off: the carrier follower stepped %d times", steps)
	}

	// The other side of the trade: on the empty channel one raster step
	// above the strong site, "off" decodes that site and "on" nothing.
	empty := mmrChannel(raw, 50_000, math.Inf(-1), 0)
	if n := runP25P1PipelineFor(t, sys("off"), empty).cc.Stats().TSBKDecoded; n < 30 {
		t.Errorf("filter off, empty channel beside the strong site: %d TSBKs; the unfiltered receiver decoded the neighbour (38)", n)
	}
	if n := runP25P1PipelineFor(t, sys("on"), empty).cc.Stats().TSBKDecoded; n != 0 {
		t.Errorf("filter on, empty channel: %d TSBKs, want 0", n)
	}

	// An unknown value keeps the default.
	if n := runP25P1PipelineFor(t, sys("maybe"), empty).cc.Stats().TSBKDecoded; n != 0 {
		t.Errorf("unrecognised value: %d TSBKs on the empty channel, want the filter left on (0)", n)
	}
}
