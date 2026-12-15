package tuner

import (
	"testing"
	"time"
)

// PrepareTapRate builds the wide mask a later OpenTap at that rate uses, so
// the tap's opener does not design it. Pinned by identity: the tap's mask is
// the very slice the prepare call cached, and OpenTap added nothing.
func TestOverlapSavePrepareTapRateCachesTheMask(t *testing.T) {
	for _, in := range []float64{2_400_000, 10_000_000} {
		b, err := NewOverlapSaveBank(in, 48_000, 0.45)
		if err != nil {
			t.Fatal(err)
		}
		key := olsMaskKey{48_000, b.WideCutoffHz(48_000)}
		if _, ok := b.masks[key]; ok {
			t.Fatalf("%.0f: a fresh bank already holds the 48 kHz mask", in)
		}
		start := time.Now()
		if err := b.PrepareTapRate(48_000); err != nil {
			t.Fatal(err)
		}
		design := time.Since(start)
		cached, ok := b.masks[key]
		if !ok {
			t.Fatalf("%.0f: PrepareTapRate cached no 48 kHz mask", in)
		}
		n := len(b.masks)
		start = time.Now()
		if _, _, err := b.OpenTap(100_000, 48_000, 0, func([]complex64) {}); err != nil {
			t.Fatal(err)
		}
		open := time.Since(start)
		tap := b.order[len(b.order)-1]
		if &tap.mask[0] != &cached[0] || len(b.masks) != n {
			t.Errorf("%.0f: OpenTap designed its own mask after PrepareTapRate (%d masks, was %d)", in, len(b.masks), n)
		}
		t.Logf("%.0f S/s: mask design %v, OpenTap after it %v", in, design, open)
		if err := b.PrepareTapRate(0); err != nil { // the default rate, again
			t.Errorf("%.0f: PrepareTapRate(default): %v", in, err)
		}
		if len(b.masks) != n {
			t.Errorf("%.0f: preparing a cached rate designed another mask", in)
		}
	}
}

// PrepareTapRate refuses the rates OpenTap refuses.
func TestOverlapSavePrepareTapRateRejectsWhatOpenTapRejects(t *testing.T) {
	b, err := NewOverlapSaveBank(2_400_000, 48_000, 0.45)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []float64{48_000.5, 4_800_000, 48_010} {
		perr := b.PrepareTapRate(r)
		_, _, oerr := b.OpenTap(0, r, 0, func([]complex64) {})
		if perr == nil || oerr == nil {
			t.Errorf("rate %.1f: PrepareTapRate %v, OpenTap %v; want both to refuse", r, perr, oerr)
		}
	}
}
