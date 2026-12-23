package ccdecoder

import (
	"encoding/binary"
	"math"
	"os"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
)

// The first real System Fusion transmission (issue #1261: a handheld in DN
// mode on 448.900 MHz, 1.2 s from its keyup) through the YSF control-channel
// pipeline: it locks, grants the call, and frames the header and all six
// voice frames, as captured and moved 600 Hz either way. It produced nothing
// from this radio: the receiver had no symbol AGC (every inner symbol read as
// an outer one). With the AGC but no carrier correction, which every other
// YSF receiver path runs, the capture as a whole lost a third of its frames
// and both terminators (so a call's grant never cleared and the next keyup on
// the same DG-ID was not granted), and this slice moved 600 Hz lower framed
// nothing: the carrier is already 0.3 to 0.5 kHz low, and the inner symbols
// deviate only 0.9 kHz.
func TestYSFPipelineDecodesRealAirDNKeyup(t *testing.T) {
	raw, err := os.ReadFile("../../radio/ysf/receiver/testdata/ysf_issue1261_dn_keyup_448900k_48k.cs16")
	if err != nil {
		t.Fatal(err)
	}
	base := make([]complex64, len(raw)/4)
	for i := range base {
		re := int16(binary.LittleEndian.Uint16(raw[4*i:]))
		im := int16(binary.LittleEndian.Uint16(raw[4*i+2:]))
		base[i] = complex(float32(re)/32768, float32(im)/32768)
	}
	for _, shiftHz := range []float64{0, -600, 600} {
		iq := make([]complex64, len(base))
		for i, s := range base {
			sn, cs := math.Sincos(2 * math.Pi * shiftHz * float64(i) / 48000)
			iq[i] = s * complex(float32(cs), float32(sn))
		}
		bus := events.NewBus(256)
		sub := bus.Subscribe()
		framer := ysf.NewAirFramer(2)
		frames := 0
		pipe, err := newYSFPipeline(PipelineOptions{
			Bus: bus, SampleRateHz: 48000, SystemName: "fusion", FrequencyHz: 448_900_000,
			SymbolTap: func(d []uint8, _ bool, base int) {
				for _, af := range framer.Process(d, base) {
					if af.FICHOK {
						frames++
					}
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(iq); i += 1024 {
			pipe.Process(iq[i:min(i+1024, len(iq))])
		}
		kinds := map[events.Kind]int{}
		deadline := time.After(2 * time.Second)
	wait:
		for kinds[events.KindCCLocked] == 0 || kinds[events.KindGrant] == 0 {
			select {
			case ev := <-sub.C:
				kinds[ev.Kind]++
			case <-deadline:
				t.Errorf("moved %+.0f Hz: events %v, want cc.locked and a grant", shiftHz, kinds)
				break wait
			}
		}
		sub.Close()
		bus.Close()
		if frames < 7 {
			t.Errorf("moved %+.0f Hz: framed %d frames with a valid FICH, want the header and six voice frames", shiftHz, frames)
		}
	}
}
