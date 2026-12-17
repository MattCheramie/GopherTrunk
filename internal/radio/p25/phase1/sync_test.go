package phase1

import "testing"

func TestSymbolToDibit(t *testing.T) {
	cases := map[int8]uint8{1: 0, 3: 1, -1: 2, -3: 3}
	for sym, want := range cases {
		if got := SymbolToDibit(sym); got != want {
			t.Errorf("SymbolToDibit(%d) = %d, want %d", sym, got, want)
		}
	}
}

func TestSyncDetectorMatchesCleanFSW(t *testing.T) {
	det := NewSyncDetector(0)
	stream := make([]uint8, 100)
	// Place an FSW at offset 50.
	copy(stream[50:], FrameSyncWord[:])
	hits, _ := det.Process(nil, stream, 0)
	if len(hits) != 1 || hits[0] != 50+24-1 {
		t.Errorf("hits = %v, want [%d]", hits, 50+24-1)
	}
}

func TestSyncDetectorProcessWithMargin(t *testing.T) {
	// A perfect FSW at tolerance 4 has margin = tolerance+1 − 0 = 5; a
	// 2-error FSW has margin = 5 − 2 = 3.
	det := NewSyncDetector(4)
	stream := make([]uint8, 120)
	copy(stream[10:], FrameSyncWord[:]) // clean → margin 5
	var two [24]uint8
	copy(two[:], FrameSyncWord[:])
	two[3] = (two[3] + 1) % 4
	two[7] = (two[7] + 1) % 4
	copy(stream[60:], two[:]) // 2 errors → margin 3

	hits, _, margins, _ := det.ProcessWithMargin(nil, nil, nil, stream, 0)
	if len(hits) != 2 || len(margins) != 2 {
		t.Fatalf("hits=%v margins=%v, want 2 each", hits, margins)
	}
	if margins[0] != 5 {
		t.Errorf("clean FSW margin = %d, want 5", margins[0])
	}
	if margins[1] != 3 {
		t.Errorf("2-error FSW margin = %d, want 3", margins[1])
	}
}

func TestSyncDetectorTolerates2Errors(t *testing.T) {
	det := NewSyncDetector(2)
	stream := make([]uint8, 100)
	copy(stream[20:], FrameSyncWord[:])
	stream[22] = (stream[22] + 1) % 4
	stream[40] = (stream[40] + 1) % 4
	hits, _ := det.Process(nil, stream, 0)
	if len(hits) != 1 {
		t.Errorf("hits = %v, want exactly 1", hits)
	}
}

func TestSyncDetectorRejectsTooManyErrors(t *testing.T) {
	det := NewSyncDetector(1)
	stream := make([]uint8, 60)
	copy(stream[10:], FrameSyncWord[:])
	stream[12] = (stream[12] + 1) % 4
	stream[14] = (stream[14] + 1) % 4
	stream[16] = (stream[16] + 1) % 4
	hits, _ := det.Process(nil, stream, 0)
	if len(hits) != 0 {
		t.Errorf("hits = %v, want []", hits)
	}
}

// quarterTurnTest is what a carrier SymbolRate/4 (1200 Hz) off does to a
// canonical LSM dibit: every differential phase steps a quarter turn,
// +π/4 (0) → +3π/4 (1) → −3π/4 (3) → −π/4 (2) → +π/4. Written as the
// cycle itself, independent of the detector's table.
var quarterTurnTest = [4]uint8{0: 1, 1: 3, 3: 2, 2: 0}

func turnTest(d uint8, quarters int) uint8 {
	for k := 0; k < quarters; k++ {
		d = quarterTurnTest[d&3]
	}
	return d
}

// receivedUnder returns what a front end hands over for canonical dibit d
// when the transmission meets each physical rotation the default set
// covers, keyed by the rotation code the detector must report to undo it.
var receivedUnder = map[uint8]func(d uint8) uint8{
	RotIdentity:     func(d uint8) uint8 { return d },
	RotQuarter:      func(d uint8) uint8 { return turnTest(d, 3) }, // carrier 1200 Hz below
	RotThreeQuarter: func(d uint8) uint8 { return turnTest(d, 1) }, // carrier 1200 Hz above
	RotHalf:         func(d uint8) uint8 { return turnTest(d, 2) }, // 2400 Hz off
	RotFlip:         func(d uint8) uint8 { return (d + 2) & 3 },    // polarity flip / conjugated IQ
}

// TestRotateDibitUndoesEachPhysicalRotation pins the table against the
// independently written physics above.
func TestRotateDibitUndoesEachPhysicalRotation(t *testing.T) {
	for k, recv := range receivedUnder {
		for d := uint8(0); d < 4; d++ {
			if got := RotateDibit(recv(d), k); got != d {
				t.Errorf("rotation %d: dibit %d received as %d, RotateDibit gives %d", k, d, recv(d), got)
			}
		}
	}
}

// TestSyncDetectorMatchesAllRotations: the FSW search must accept the
// FSW as each physical rotation delivers it (a carrier a multiple of
// 1200 Hz from the CQPSK loop's lock, a discriminator polarity flip) and
// return the rotation that matched so downstream parsing can invert it.
// It used (d+k) mod 4, which no quarter turn produces (issue #1438).
func TestSyncDetectorMatchesAllRotations(t *testing.T) {
	for k, recv := range receivedUnder {
		det := NewSyncDetector(0)
		stream := make([]uint8, 100)
		for i, d := range FrameSyncWord {
			stream[40+i] = recv(d)
		}
		hits, rots, _ := det.ProcessWithRotation(nil, nil, stream, 0)
		if len(hits) != 1 {
			t.Errorf("k=%d hits = %v, want exactly 1", k, hits)
			continue
		}
		if rots[0] != k {
			t.Errorf("k=%d rots[0] = %d, want %d", k, rots[0], k)
		}
		if hits[0] != 40+24-1 {
			t.Errorf("k=%d hits[0] = %d, want %d", k, hits[0], 40+24-1)
		}
	}
}

// TestSyncDetectorPrefersRotationZero: when two rotations tie on
// mismatch count, k=0 must win so existing clean-fixture tests
// keep producing the same hit they always have.
func TestSyncDetectorPrefersRotationZero(t *testing.T) {
	det := NewSyncDetector(0)
	stream := make([]uint8, 80)
	copy(stream[30:], FrameSyncWord[:])
	_, rots, _ := det.ProcessWithRotation(nil, nil, stream, 0)
	if len(rots) != 1 {
		t.Fatalf("rots = %v, want length 1", rots)
	}
	if rots[0] != 0 {
		t.Errorf("rots[0] = %d, want 0 (clean FSW must bind rotation=0)", rots[0])
	}
}
