package ccdecoder

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestP25Phase1PipelineRealAirKeepsBlocksAfterFailedBlock replays the MMR
// captures (nine separate 1.09 s grabs, P25 Phase 1 control channel at
// +37.5 kHz) with white noise at the channel's power, where about a third
// of the TSBK blocks fail behind the receiver's channel filter. Every TSDU
// on this site carries three blocks. A failed block used to end its TSDU,
// so the good blocks after it were lost: 131 TSBKs decoded on these seeds
// before, 195 after. (At -3 dB, the level this test used before the channel
// filter, the filtered receiver decodes 330 either way and the test pinned
// nothing.)
func TestP25Phase1PipelineRealAirKeepsBlocksAfterFailedBlock(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var decoded int64
	for fi := 1; fi <= 9; fi++ {
		raw, err := os.ReadFile(fmt.Sprintf("../../../samples/mmr/mmr-s9-%d.cfile", fi))
		if err != nil {
			t.Skipf("MMR capture not present: %v", err)
		}
		n := len(raw) / 8
		in := make([]complex64, n)
		for i := range in {
			in[i] = complex(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i:])),
				math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i+4:])))
		}
		dc := NewDownconverterWithOffset(2_400_000, 48_000, 37_500)
		var iq, buf []complex64
		for i := 0; i < n; i += 4096 {
			buf = dc.Process(buf[:0], in[i:min(i+4096, n)])
			iq = append(iq, buf...)
		}
		var pw float64
		for _, s := range iq {
			pw += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
		}
		sd := math.Sqrt(pw / float64(len(iq)) * math.Pow(10, 0.0/10) / 2)
		rng := rand.New(rand.NewSource(int64(1000*fi + 2)))
		for i := range iq {
			iq[i] += complex(float32(rng.NormFloat64()*sd), float32(rng.NormFloat64()*sd))
		}

		bus := events.NewBus(4096)
		sub := bus.Subscribe()
		go func() {
			for range sub.C {
			}
		}()
		p, err := newP25Phase1Pipeline(PipelineOptions{
			Bus: bus, Log: log, SystemName: "mmr", FrequencyHz: 420_050_000,
			SampleRateHz: 48_000,
			System:       trunking.System{Name: "mmr", Protocol: trunking.ProtocolP25},
		})
		if err != nil {
			t.Fatal(err)
		}
		pp := p.(*p25Phase1Pipeline)
		for i := 0; i < len(iq); i += 4096 {
			pp.Process(iq[i:min(i+4096, len(iq))])
		}
		decoded += pp.cc.Stats().TSBKDecoded
		bus.Close()
	}
	t.Logf("%d TSBKs decoded over nine captures at 0 dB noise", decoded)
	if decoded < 165 {
		t.Errorf("%d TSBKs decoded, want at least 165 (131 when a failed block ended its TSDU)", decoded)
	}
}
