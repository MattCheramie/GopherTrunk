package symbolscope

import (
	"encoding/json"
	"math"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestCQPSKScopeKeepsSendingFramesOnAnEmptyChannel: the P25 CQPSK symbol scope
// on a channel with nothing on it must keep producing frames a client can be
// sent.
//
// The CQPSK receiver's equalizer used to overflow on noise within seconds and
// every symbol point after that was NaN (issue #1492). JSON has no NaN, so the
// symbol stream's handler could encode none of those frames and dropped each
// one: the constellation, eye and histogram panels stopped updating, with the
// socket still open, until the panel was opened again. A scope has no decode
// drought to reset its receiver on, so it never recovered by itself.
func TestCQPSKScopeKeepsSendingFramesOnAnEmptyChannel(t *testing.T) {
	const (
		rateHz  = 48_000
		seconds = 12
	)
	rnd := rand.New(rand.NewSource(7))

	frames, unsendable, badPoints := 0, 0, 0
	e, err := New(Options{
		Emit: func(f Frame) {
			frames++
			for i := range f.SymI {
				re, im := float64(f.SymI[i]), float64(f.SymQ[i])
				if math.IsNaN(re) || math.IsInf(re, 0) || math.IsNaN(im) || math.IsInf(im, 0) {
					badPoints++
				}
			}
			if _, err := json.Marshal(f); err != nil {
				unsendable++
			}
		},
		InRateHz:     rateHz,
		Protocol:     trunking.ProtocolP25,
		DemodMode:    "cqpsk",
		FrameSymbols: 64,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	chunk := make([]complex64, 4096)
	for done := 0; done < rateHz*seconds; done += len(chunk) {
		for i := range chunk {
			chunk[i] = complex(float32(rnd.NormFloat64()*0.01), float32(rnd.NormFloat64()*0.01))
		}
		e.Process(chunk)
	}

	if frames < 100 {
		t.Fatalf("only %d frames from %d s of noise", frames, seconds)
	}
	if unsendable != 0 || badPoints != 0 {
		t.Fatalf("%d of %d frames cannot be encoded as JSON (%d symbol points are NaN or infinite): the panels would stop updating",
			unsendable, frames, badPoints)
	}
}
