package widebandt2

import (
	"encoding/binary"
	"io"
	"log/slog"
	"math"
	"os"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestWidebandTETRAStepsAFCOutOfWrongBucket: the wideband TETRA tap wires the
// same sync-burst AFC step as the ccdecoder pipeline. The real-air marginal CC
// capture with a +13.5 kHz tone at the signal's RMS (it biases the AFC's
// coarse stage one f_sym/4 bucket high from the first block; see the ccdecoder
// test of the same name) decodes no SCH at all without the step; through
// buildTETRAChannel it takes one step and SCH decodes within 0.5 s.
func TestWidebandTETRAStepsAFCOutOfWrongBucket(t *testing.T) {
	raw, err := os.ReadFile("../ccdecoder/testdata/tetra_cc_sync_loss_2s_144k.cs16")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	one := make([]complex64, len(raw)/4)
	var p float64
	for i := range one {
		re := int16(binary.LittleEndian.Uint16(raw[i*4:]))
		im := int16(binary.LittleEndian.Uint16(raw[i*4+2:]))
		one[i] = complex(float32(re)/32768, float32(im)/32768)
		p += float64(real(one[i])*real(one[i]) + imag(one[i])*imag(one[i]))
	}
	a := math.Sqrt(p / float64(len(one)))
	iq := make([]complex64, 0, 3*len(one))
	for i := 0; i < 3; i++ {
		iq = append(iq, one...)
	}
	for i := range iq {
		s, c := math.Sincos(2 * math.Pi * 13_500 * float64(i) / tetraChannelRateHz)
		iq[i] += complex64(complex(a*c, a*s))
	}

	const freq = 467_912_500
	sys := trunking.System{Name: "wbafc", Protocol: trunking.ProtocolTETRA, ControlChannels: []uint32{freq}}
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var sampleIdx int64
	now := func() time.Time {
		return time.Unix(0, 0).Add(time.Duration(float64(sampleIdx) / tetraChannelRateHz * 1e9))
	}
	ec, err := buildTETRAChannel(sys, ChannelConfig{FrequencyHz: freq, SystemName: sys.Name}, tetraChannelRateHz, bus, log, now)
	if err != nil {
		t.Fatalf("buildTETRAChannel: %v", err)
	}
	rcv := ec.receiver.(*tetraChannelReceiver)

	const chunk = int(tetraChannelRateHz / 100)
	var sch int64
	firstSCH := -1.0
	for pos := 0; pos < len(iq); pos += chunk {
		end := pos + chunk
		if end > len(iq) {
			end = len(iq)
		}
		sampleIdx = int64(end)
		rcv.Process(iq[pos:end])
		if st := rcv.cc.DrainStats(); st.SCHPDUs > 0 {
			sch += st.SCHPDUs
			if firstSCH < 0 {
				firstSCH = float64(end) / tetraChannelRateHz
			}
		}
	}
	t.Logf("wideband tap, tone from 0 s: steps %d, first SCH at %.2f s, SCH %d, AFC offset at end %.0f Hz",
		rcv.rx.CarrierBucketSteps(), firstSCH, sch, rcv.rx.CarrierOffsetHz())
	if n := rcv.rx.CarrierBucketSteps(); n != 1 {
		t.Errorf("AFC bucket steps = %d, want exactly 1", n)
	}
	if firstSCH < 0 || firstSCH > 0.5 {
		t.Errorf("first SCH payload at %.2f s, want within 0.5 s (without the step: never)", firstSCH)
	}
}
