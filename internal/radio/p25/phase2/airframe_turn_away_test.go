package phase2

import (
	"bytes"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// TestAirFramerKeepsBurstsWhenTheStreamTurnsAway is the counterpart of
// TestAirFramerKeepsBurstsWhenTheStreamTurns: the stream starts unturned and
// is turned by one, two or three carrier quarter turns from a packet boundary
// on (a carrier step away from the lock, not back to it). The turn is applied
// with the physical cycle written out here (0→1→3→2→0 in canonical dibits),
// not with rotDibit. The framer must read the turned ISCH on its grid, keep
// its timeslot count, and hand the packets back unturned. With the turned
// ISCH read as (d+r) mod 4 it cannot: that table is a physical rotation only
// for r = 0, and on the S-ISCH (dibits 1 and 3 only) for a half turn.
func TestAirFramerKeepsBurstsWhenTheStreamTurnsAway(t *testing.T) {
	masks := NewAirMasks(framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164))
	frames := func(burst int) [][]byte {
		return [][]byte{testFrame(burst, 0), testFrame(burst, 1), testFrame(burst, 2), testFrame(burst, 3)}
	}
	clean := buildAirStream(t, masks, 3, 1, frames)
	quarter := [4]uint8{1, 3, 0, 2} // one quarter turn forward: 0→1, 1→3, 2→0, 3→2
	const packets = 3 * AirSlotsPerSuperframe
	for turns := 1; turns <= 3; turns++ {
		for turnAt := AirSlotsPerSuperframe; turnAt < 2*AirSlotsPerSuperframe; turnAt++ {
			stream := append([]uint8(nil), clean...)
			for i := turnAt * AirPacketDibits; i < len(stream); i++ {
				for k := 0; k < turns; k++ {
					stream[i] = quarter[stream[i]]
				}
			}
			f := NewAirFramer()
			got := map[int]int{}
			pkts := map[int][]uint8{}
			for i := 0; i < len(stream); i += 97 {
				for _, b := range f.Process(stream[i:min(i+97, len(stream))], i) {
					p := b.StartDibit / AirPacketDibits
					got[p] = b.Slot
					pkts[p] = b.Packet
				}
			}
			if n := f.GridChanges(); n != 1 {
				t.Errorf("%d quarter turns at packet %d: %d grid changes, the grid did not move", turns, turnAt, n)
			}
			first := turnAt
			for !airSlotHasIISCH(first % AirSlotsPerSuperframe) {
				first++
			}
			for p := first; p < packets; p++ {
				slot, ok := got[p]
				if !ok {
					t.Errorf("%d quarter turns at packet %d: packet %d was not returned", turns, turnAt, p)
					continue
				}
				if slot != p%AirSlotsPerSuperframe {
					t.Errorf("%d quarter turns at packet %d: packet %d named timeslot %d", turns, turnAt, p, slot)
				}
				if !bytes.Equal(pkts[p], clean[p*AirPacketDibits:(p+1)*AirPacketDibits]) {
					t.Errorf("%d quarter turns at packet %d: packet %d came back turned", turns, turnAt, p)
				}
			}
		}
	}
}
