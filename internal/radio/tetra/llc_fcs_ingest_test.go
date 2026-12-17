package tetra

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// releaseTLSDUFCS is the annex C FCS of the 27-bit D-RELEASE TL-SDU built by
// releaseTLSDU (call 0x1234, cause 13): 010001100100100011010001101. Computed
// by an independent integer long-division implementation written from the
// annex text (complement the first min(32, n) bits, M(x)·x^32 mod G(x),
// complement), not by llcFCS.
const releaseTLSDUFCS = 0xCE7CE004

func releaseTLSDU() []byte {
	c := &cmceBitWriter{}
	c.header(CMCETypeDRelease)
	c.u(0x1234, 14)
	c.u(13, 5)
	return c.bits
}

// macResourceSSI builds a MAC-RESOURCE addressed by SSI with no power control,
// slot granting or channel allocation, carrying tmsdu (an LLC PDU).
func macResourceSSI(ssi uint32, tmsdu []byte) []byte {
	w := &cmceBitWriter{}
	w.u(uint64(MACPDUResource), 2) // MAC PDU type
	w.u(0, 1)                      // fill bit
	w.u(0, 1)                      // grant position
	w.u(0, 2)                      // encryption mode (0 = clear)
	w.u(0, 1)                      // random access
	w.u(0, 6)                      // length indication — stamped below
	w.u(uint64(addrSSI), 3)        // address type = SSI
	w.u(uint64(ssi), 24)           // SSI
	w.u(0, 1)                      // power control absent
	w.u(0, 1)                      // slot granting absent
	w.u(0, 1)                      // channel allocation absent
	return stampMACResourceLength(append(w.bits, tmsdu...))
}

// TestIngestMACDropsLLCPDUWithBadFCS: a BL-UDATA with FCS carrying a D-RELEASE
// must reach CMCE only when its FCS checks (EN 300 392-2 §22.3.1.5: the
// receiving LLC "shall not pass the erroneous TL-SDU to the service user").
// ParseLLC used to strip the 32-bit FCS unchecked, so a corrupt or spliced
// TL-SDU ended a live call.
func TestIngestMACDropsLLCPDUWithBadFCS(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fcs         uint32
		wantRelease bool
	}{
		{"good FCS", releaseTLSDUFCS, true},
		{"bad FCS", releaseTLSDUFCS ^ 0x00010000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := events.NewBus(16)
			defer bus.Close()
			sub := bus.Subscribe()
			defer sub.Close()
			cc := New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000})

			w := &cmceBitWriter{}
			w.u(uint64(tc.fcs), 32)
			sdu := append(bl(llcBLUDATAFCS, 0), releaseTLSDU()...)
			sdu = append(sdu, w.bits...)
			ingestMACAt(cc, 0, macResourceSSI(0x0F5670, sdu))

			got := drainKinds(sub)[events.KindCallRelease] > 0
			if got != tc.wantRelease {
				t.Fatalf("call.release published = %v, want %v", got, tc.wantRelease)
			}
		})
	}
}
