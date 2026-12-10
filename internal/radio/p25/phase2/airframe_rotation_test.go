package phase2

import (
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// Rotation reports a rotation only once the grid is confirmed under it
// (airRotConfirm recognized ISCHs), and CarrierStepped turns the stream back
// from the given dibit on: dibits before it, buffered or arriving late, keep
// the old rotation and are turned back by the framer, dibits after it
// arrive unturned, and the framer carries on at rotation 0 on the same grid
// without dropping a burst.
func TestAirFramerRotationAndCarrierStep(t *testing.T) {
	masks := NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	frames := func(burst int) [][]byte {
		return [][]byte{testFrame(burst, 0), testFrame(burst, 1), testFrame(burst, 2), testFrame(burst, 3)}
	}
	stream := buildAirStream(t, masks, 4, 1, frames)
	const rot = 3
	// The receiver steps its carrier inside the second superframe; its
	// filters still emit stepAt-from dibits mixed before the step.
	stepAt := AirSlotsPerSuperframe*AirPacketDibits + 7*AirPacketDibits + 41
	from := stepAt + 13
	turned := make([]uint8, len(stream))
	for i, d := range stream {
		turned[i] = d
		if i < from {
			turned[i] = rotDibit(d, rot)
		}
	}
	f := NewAirFramer()
	var got []AirBurst
	sawRotation := false
	for i := 0; i < len(turned); i += 37 {
		end := min(i+37, len(turned))
		if i < stepAt && end > stepAt {
			end = stepAt
		}
		got = append(got, f.Process(turned[i:end], i)...)
		if r, ok := f.Rotation(); ok && end <= stepAt {
			if r != rot {
				t.Fatalf("Rotation = %d at dibit %d, want %d", r, end, rot)
			}
			sawRotation = true
		}
		if end == stepAt {
			if !sawRotation {
				t.Fatal("no confirmed rotation before the step")
			}
			f.CarrierStepped(from)
			if r, ok := f.Rotation(); r != 0 || ok {
				t.Fatalf("after the step: Rotation = %d, %v", r, ok)
			}
		}
		if end != min(i+37, len(turned)) {
			got = append(got, f.Process(turned[end:min(i+37, len(turned))], end)...)
		}
	}
	if len(got) != 4*AirSlotsPerSuperframe {
		t.Fatalf("framed %d bursts of %d", len(got), 4*AirSlotsPerSuperframe)
	}
	for _, b := range got {
		if !b.DUID.IsVoice() {
			continue
		}
		if fr, errs := ExtractAirVoiceFrames(b, masks); errs != 0 || len(fr) != b.DUID.VoiceFrames() {
			t.Fatalf("burst at %d (timeslot %d): %d frames, %d corrections", b.StartDibit, b.Slot, len(fr), errs)
		}
	}
	if !f.OnGrid() {
		t.Fatal("off grid at the end of a clean stream")
	}
	if r, _ := f.Rotation(); r != 0 {
		t.Fatalf("rotation %d after the step, want 0", r)
	}
}

// A lone S-ISCH under a rotation (here planted in random dibits, as a
// chance match would be) finds a grid, but no rotation a receiver may act
// on: Rotation waits for a second recognized ISCH on that grid.
func TestAirFramerRotationNeedsConfirmation(t *testing.T) {
	r := rand.New(rand.NewSource(1438))
	stream := make([]uint8, 8*AirPacketDibits)
	for i := range stream {
		stream[i] = uint8(r.Intn(4))
	}
	at := 3*AirPacketDibits + 50
	for k := 0; k < AirISCHDibits; k++ {
		d := uint8(SISCHSync>>(2*(AirISCHDibits-1-k))) & 3
		stream[at+k] = rotDibit(d, 2)
	}
	f := NewAirFramer()
	locked := false
	for i := 0; i < len(stream); i += 20 {
		f.Process(stream[i:min(i+20, len(stream))], i)
		locked = locked || f.Locked()
		if rot, ok := f.Rotation(); ok {
			t.Fatalf("rotation %d confirmed at dibit %d from one planted S-ISCH", rot, i)
		}
	}
	if !locked {
		t.Fatal("the planted S-ISCH never found a grid; the test checks nothing")
	}
}
