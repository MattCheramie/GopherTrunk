package ccdecoder

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// tetraPipelineBSCH runs the production control-channel pipeline over iq and
// returns its CRC-clean BSCH count and the receiver's timing seeds.
func tetraPipelineBSCH(t *testing.T, iq []complex64) (ok int64, seeds int) {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	pp, err := newTETRAPipeline(PipelineOptions{
		Bus: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), SystemName: "seed",
		FrequencyHz: 467_912_500, SampleRateHz: 144_000,
		System: trunking.System{
			Name: "seed", Protocol: trunking.ProtocolTETRA,
			ControlChannels: []uint32{467_912_500},
		},
	})
	if err != nil {
		t.Fatalf("newTETRAPipeline: %v", err)
	}
	p := pp.(*tetraPipeline)
	const chunk = 4096
	for pos := 0; pos < len(iq); pos += chunk {
		p.Process(iq[pos:min(pos+chunk, len(iq))])
	}
	ok, _ = p.cc.BSCHCounts()
	return ok, p.rx.TimingSeeds()
}

// TestTETRAControlChannelSeedsItsSymbolTiming: the TETRA receiver had no
// feed-forward timing acquisition, so its Gardner loop started at whatever
// sub-symbol phase the stream began on and pulled in from there. From near
// half a symbol that takes most of a 2 s capture: the real marginal capture
// started at 400 sample offsets decoded 31-36 CRC-clean BSCH at 395 of them
// and 0-29 at five (offset 335: none), through the voice chain's receiver
// settings. Production recovered only through the 1.5 s decode-drought
// resync, which restarts the same blind way. The receiver now measures the
// symbol instant from the constant-modulus eye and seeds the loop. These are
// the five offsets, through the production control-channel pipeline.
func TestTETRAControlChannelSeedsItsSymbolTiming(t *testing.T) {
	iq := loadCS16(t, marginalCCFixture)
	for _, off := range []int{7, 135, 167, 326, 335} {
		ok, seeds := tetraPipelineBSCH(t, iq[off:])
		t.Logf("offset %3d: %d CRC-clean BSCH, %d timing seed(s)", off, ok, seeds)
		if seeds < 1 {
			t.Errorf("offset %d: the timing loop was never seeded", off)
		}
		if ok < 30 {
			t.Errorf("offset %d: %d CRC-clean BSCH, want 30 or more (the capture's ordinary start gives 31-36)", off, ok)
		}
	}
}
