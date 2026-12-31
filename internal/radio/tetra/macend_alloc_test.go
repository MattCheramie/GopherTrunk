package tetra

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// A fragmented message's channel allocation rides only in the MAC-END
// (EN 300 392-2 §23.5.4.1: it "shall be included within the MAC-END PDU and
// shall not be included within the MAC-RESOURCE PDU") and refers to the MS or
// MSs addressed by the chain's first MAC-RESOURCE. GT used to read the
// MAC-END's allocation only to skip it, so a D-SETUP long enough to be
// fragmented was never followed.

// macResourceStartNoAlloc is a conforming start-fragment MAC-RESOURCE: length
// indication = the start-fragment marker, no channel allocation element.
// encMode is the 2-bit encryption mode (0 = clear).
func macResourceStartNoAlloc(ssi uint32, encMode uint8, partial []byte) []byte {
	w := &cmceBitWriter{}
	w.u(uint64(MACPDUResource), 2)      // MAC PDU type
	w.u(0, 1)                           // fill bit
	w.u(0, 1)                           // grant position
	w.u(uint64(encMode), 2)             // encryption mode
	w.u(0, 1)                           // random access
	w.u(uint64(macLenStartFragment), 6) // length indication = start-fragment marker
	w.u(uint64(addrSSI), 3)             // address type = SSI
	w.u(uint64(ssi), 24)                // SSI
	w.u(0, 1)                           // power control absent
	w.u(0, 1)                           // slot granting absent
	w.u(0, 1)                           // channel allocation absent
	return append(w.bits, partial...)
}

// macEndWithAlloc is a downlink MAC-END (Table 21.59) carrying a channel
// allocation element (§21.5.2) ahead of the last fragment, with its length
// indication stamped to the PDU's octet length.
func macEndWithAlloc(carrier uint16, assigned uint8, payload []byte) []byte {
	w := &cmceBitWriter{}
	w.u(uint64(MACPDUFragEnd), 2)
	w.u(uint64(macEnd), 1)
	w.u(0, 1)                // fill-bit indication
	w.u(0, 1)                // position of grant
	w.u(0, 6)                // length indication, stamped below
	w.u(0, 1)                // slot granting flag
	w.u(1, 1)                // channel allocation flag
	w.u(0, 2)                // allocation type
	w.u(uint64(assigned), 4) // timeslot assigned (bit map)
	w.u(1, 2)                // up/downlink assigned (nonzero: no augmented element)
	w.u(0, 1)                // CLCH permission
	w.u(0, 1)                // cell change
	w.u(uint64(carrier), 12) // carrier number
	w.u(0, 1)                // extended carrier numbering absent
	w.u(1, 2)                // monitoring pattern (nonzero: no frame-18 field)
	bits := append(w.bits, payload...)
	octets := (len(bits) + 7) / 8
	for i := 0; i < 6; i++ {
		bits[5+i] = byte((octets >> (5 - i)) & 1)
	}
	return bits
}

// runMACEndChain delivers tmsdu as a start fragment (split bits) addressed to
// gssi plus a MAC-END carrying the allocation and the rest, one TDMA frame
// apart, and returns the grants and the other events published.
func runMACEndChain(t *testing.T, gssi uint32, encMode uint8, tmsdu []byte, split int, carrier uint16, assigned uint8) ([]trunking.Grant, map[events.Kind]int) {
	t.Helper()
	if split >= len(tmsdu) {
		t.Fatalf("split %d past the %d-bit TM-SDU", split, len(tmsdu))
	}
	bus := events.NewBus(64)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000})
	ingestMACAt(cc, 0, macResourceStartNoAlloc(gssi, encMode, tmsdu[:split]))
	ingestMACAt(cc, 1020, macEndWithAlloc(carrier, assigned, tmsdu[split:]))
	var grants []trunking.Grant
	kinds := map[events.Kind]int{}
	for {
		select {
		case ev := <-sub.C:
			kinds[ev.Kind]++
			if g, ok := ev.Payload.(trunking.Grant); ok && ev.Kind == events.KindGrant {
				grants = append(grants, g)
			}
			continue
		default:
		}
		break
	}
	return grants, kinds
}

// withFCS rebuilds a BL-UDATA TM-SDU as BL-UDATA with FCS (Table 21.8 type
// 0110 + TL-SDU + 32-bit annex C FCS over the TL-SDU, §22.3.1.5), flipping
// one FCS bit when bad. The FCS value comes from llcFCS, which
// TestLLCFCSAnnexCVectors pins against an independent implementation.
func withFCS(t *testing.T, blUData []byte, bad bool) []byte {
	t.Helper()
	tl, ok := ParseLLC(blUData)
	if !ok {
		t.Fatal("not a basic-link PDU")
	}
	fcs := llcFCS(tl)
	if bad {
		fcs ^= 1 << 7
	}
	w := &cmceBitWriter{}
	w.u(uint64(fcs), 32)
	out := append(bl(llcBLUDATAFCS, 0), tl...)
	return append(out, w.bits...)
}

// TestMACEndAllocationFollowedForChainAddressee: a fragmented D-SETUP whose
// allocation rides the MAC-END publishes exactly one grant, on the MAC-END's
// carrier and timeslot, for the start fragment's group, enriched from the
// reassembled D-SETUP. Without an FCS the grant is followed because the chain
// is continuous and the TM-SDU is a call-control PDU. Fails before the fix
// (zero grants).
func TestMACEndAllocationFollowedForChainAddressee(t *testing.T) {
	const (
		gssi     = 0x0F5670
		party    = 0x0123AB
		carrier  = 2717
		assigned = assignTS3 // the allocation's "timeslot assigned" bit map
		timeslot = 3
	)
	for _, tc := range []struct {
		name  string
		tmsdu []byte
	}{
		{"no FCS", cmceSetupEmergencyParty(0x1234, party)},
		{"FCS passes", withFCS(t, cmceSetupEmergencyParty(0x1234, party), false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants, _ := runMACEndChain(t, gssi, 0, tc.tmsdu, 24, carrier, assigned)
			if len(grants) != 1 {
				t.Fatalf("got %d grants, want 1: %+v", len(grants), grants)
			}
			g := grants[0]
			if g.GroupID != gssi || g.SourceID != party || !g.Emergency {
				t.Errorf("grant group=%#x src=%#x emergency=%v, want group=%#x src=%#x emergency=true",
					g.GroupID, g.SourceID, g.Emergency, uint32(gssi), uint32(party))
			}
			if g.ChannelNum != carrier || g.Timeslot != timeslot {
				t.Errorf("grant carrier=%d timeslot=%d, want the MAC-END's carrier=%d timeslot=%d",
					g.ChannelNum, g.Timeslot, carrier, timeslot)
			}
			if g.Encrypted {
				t.Error("clear chain published an encrypted grant")
			}
		})
	}
}

// TestMACEndAllocationRefused: the cases where a MAC-END allocation must not
// become a grant.
func TestMACEndAllocationRefused(t *testing.T) {
	const gssi = 0x0F5670
	// An MM TL-SDU (MLE protocol discriminator 001, Table 18.1): not call
	// control, so with no FCS nothing ties the allocation to a call.
	mm := &cmceBitWriter{}
	mm.u(1, 3)
	mm.u(0x5A5A5A, 24)
	mm.u(0x3C3, 10)
	mmTMSDU := append(bl(llcBLUDATA, 0), mm.bits...)

	for _, tc := range []struct {
		name        string
		encMode     uint8
		tmsdu       []byte
		split       int
		wantRelease int
	}{
		// EN 300 392-7 §6.7.1.2: in an encrypted MAC-END everything after the
		// channel allocation flag is ciphertext, the allocation included.
		{"encrypted chain", 1, cmceSetupEmergencyParty(0x1234, 0x0123AB), 24, 0},
		// §22.3.1.5: a TL-SDU that fails its FCS is not passed up; a chain
		// that fails it may be two messages spliced.
		{"FCS fails", 0, withFCS(t, cmceSetupEmergencyParty(0x1234, 0x0123AB), true), 24, 0},
		// The single-block ghost-call exception: the allocation of a teardown
		// names the resource being reclaimed.
		{"D-RELEASE", 0, cmceReleaseTMSDU(0x1234, 13), 12, 1},
		{"D-DISCONNECT", 0, cmceDisconnectTMSDU(0x1234, 13), 12, 1},
		{"no FCS, not call control", 0, mmTMSDU, 12, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants, kinds := runMACEndChain(t, gssi, tc.encMode, tc.tmsdu, tc.split, 2717, 2)
			if len(grants) != 0 {
				t.Fatalf("got %d grants, want none: %+v", len(grants), grants)
			}
			if got := kinds[events.KindCallRelease]; got != tc.wantRelease {
				t.Errorf("call.release published %d times, want %d", got, tc.wantRelease)
			}
		})
	}
}

// TestParseMACFragmentEncryptedSkipsAllocation: with the chain encrypted, the
// MAC-END's allocation is not parsed and the payload starts right after the
// channel allocation flag (all of it ciphertext), as ParseMACResource does
// for an encrypted MAC-RESOURCE.
func TestParseMACFragmentEncryptedSkipsAllocation(t *testing.T) {
	payload := bitString("1100 1010 0111 0001 1")
	block := macEndWithAlloc(2717, assignTS3, payload)
	clear, alloc := parseMACFragment(block, false)
	if alloc == nil || alloc.CarrierNumber != 2717 || alloc.Timeslot != assignTS3 {
		t.Fatalf("clear MAC-END allocation = %+v, want carrier 2717, timeslot assigned 0010", alloc)
	}
	if string(clear) != string(payload) {
		t.Fatalf("clear payload = %v, want %v", clear, payload)
	}
	enc, alloc := parseMACFragment(block, true)
	if alloc != nil {
		t.Fatalf("encrypted MAC-END returned an allocation: %+v", alloc)
	}
	const flagEnd = 13 // type 2 + subtype 1 + fill 1 + grant position 1 + LI 6 + slot granting 1 + allocation flag 1
	if string(enc) != string(block[flagEnd:]) {
		t.Fatalf("encrypted payload = %v, want everything after the allocation flag %v", enc, block[flagEnd:])
	}
}
