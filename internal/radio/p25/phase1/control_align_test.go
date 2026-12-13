package phase1

import (
	"go/importer"
	"go/token"
	"go/types"
	"testing"
)

// TestControlChannelCountersAreAlignedOn32Bit pins the layout of the
// counters Process and Stats update atomically. On 386 and 32-bit ARM a
// 64-bit atomic on a field that isn't 8-byte aligned panics ("unaligned
// 64-bit atomic operation"), and only the first word of an allocated struct
// is guaranteed that alignment, so each counter's offset in ControlChannel
// must be a multiple of 8 under those platforms' sizes.
func TestControlChannelCountersAreAlignedOn32Bit(t *testing.T) {
	t.Parallel()
	pkg, err := importer.ForCompiler(token.NewFileSet(), "source", nil).
		Import("github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1")
	if err != nil {
		t.Fatalf("type-check phase1: %v", err)
	}
	cc, ok := pkg.Scope().Lookup("ControlChannel").Type().Underlying().(*types.Struct)
	if !ok {
		t.Fatal("ControlChannel is not a struct")
	}
	statsIdx := -1
	for i := 0; i < cc.NumFields(); i++ {
		if cc.Field(i).Name() == "stats" {
			statsIdx = i
		}
	}
	if statsIdx < 0 {
		t.Fatal("ControlChannel has no stats field")
	}
	counters, ok := cc.Field(statsIdx).Type().Underlying().(*types.Struct)
	if !ok {
		t.Fatal("ControlChannel.stats is not a struct")
	}
	for _, arch := range []string{"386", "arm"} {
		sizes := types.SizesFor("gc", arch)
		base := offsetOf(sizes, cc, statsIdx)
		for i := 0; i < counters.NumFields(); i++ {
			if off := base + offsetOf(sizes, counters, i); off%8 != 0 {
				t.Errorf("%s: ControlChannel.stats.%s at offset %d is not 8-byte aligned",
					arch, counters.Field(i).Name(), off)
			}
		}
	}
}

func offsetOf(sizes types.Sizes, s *types.Struct, i int) int64 {
	fields := make([]*types.Var, s.NumFields())
	for j := range fields {
		fields[j] = s.Field(j)
	}
	return sizes.Offsetsof(fields)[i]
}
