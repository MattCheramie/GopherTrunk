package tetra

import (
	"bytes"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// The advanced-link header fields, written here from the tables (EN 300
// 392-2 V3.8.1 Tables 21.1, 21.3, 21.17-21.20, 21.24-21.27), not from
// parseALSegment.
type alHdr struct {
	pduType   uint64 // 4-bit LLC PDU type
	sub       int    // supplementary subtype (Table 21.3), -1 for none
	final     uint64
	ar        int // AR bit, -1 when the PDU has none
	link      int // 2-bit advanced link number, -1 when the PDU has none
	nsBits    int
	ns        uint64
	ss        uint64
	fcsFlag   int // FCS flag of an extended final segment, -1 when absent
	wantAck   bool
	wantExt   bool
	wantFinal bool
	wantFCS   bool
}

func (h alHdr) bits() []byte {
	w := &cmceBitWriter{}
	w.u(h.pduType, 4)
	if h.sub >= 0 {
		w.u(uint64(h.sub), 2)
	}
	w.u(h.final, 1)
	if h.ar >= 0 {
		w.u(uint64(h.ar), 1)
	}
	if h.link >= 0 {
		w.u(uint64(h.link), 2)
	}
	w.u(h.ns, h.nsBits)
	w.u(h.ss, 8)
	if h.fcsFlag >= 0 {
		w.u(uint64(h.fcsFlag), 1)
	}
	return w.bits
}

func alUData(final bool, ns, ss uint64) alHdr {
	f := uint64(0)
	if final {
		f = 1
	}
	return alHdr{pduType: 0xA, sub: -1, final: f, ar: -1, link: -1, nsBits: 8, ns: ns, ss: ss, fcsFlag: -1,
		wantFinal: final, wantFCS: final}
}

func alData(final bool, ns, ss uint64) alHdr {
	f := uint64(0)
	if final {
		f = 1
	}
	return alHdr{pduType: 0x9, sub: -1, final: f, ar: 1, link: -1, nsBits: 3, ns: ns, ss: ss, fcsFlag: -1,
		wantAck: true, wantFinal: final, wantFCS: final}
}

func alXUData(final bool, link, ns, ss uint64, fcs bool) alHdr {
	h := alHdr{pduType: 0xD, sub: 1, ar: -1, link: int(link), nsBits: 8, ns: ns, ss: ss, fcsFlag: -1, wantExt: true}
	if final {
		h.final, h.wantFinal = 1, true
		h.fcsFlag, h.wantFCS = 0, fcs
		if fcs {
			h.fcsFlag = 1
		}
	}
	return h
}

func alXData(final bool, link, ns, ss uint64, fcs bool) alHdr {
	h := alHdr{pduType: 0xD, sub: 0, ar: 0, link: int(link), nsBits: 5, ns: ns, ss: ss, fcsFlag: -1, wantAck: true, wantExt: true}
	if final {
		h.final, h.wantFinal = 1, true
		h.fcsFlag, h.wantFCS = 0, fcs
		if fcs {
			h.fcsFlag = 1
		}
	}
	return h
}

// TestParseALSegmentLayouts reads every advanced-link segment header and
// checks that the payload starts right after it.
func TestParseALSegmentLayouts(t *testing.T) {
	payload := []byte{1, 0, 1, 1, 0, 0, 1, 0, 1, 1, 1, 0, 0, 0, 0, 1, 1}
	for _, tc := range []struct {
		name string
		h    alHdr
	}{
		{"AL-DATA", alData(false, 5, 3)},
		{"AL-FINAL", alData(true, 7, 200)},
		{"AL-UDATA", alUData(false, 0xA5, 0)},
		{"AL-UFINAL", alUData(true, 0x5A, 17)},
		{"AL-X-DATA", alXData(false, 2, 0x1D, 9, false)},
		{"AL-X-FINAL with FCS", alXData(true, 3, 0x11, 4, true)},
		{"AL-X-FINAL without FCS", alXData(true, 1, 0x0E, 4, false)},
		{"AL-X-UDATA", alXUData(false, 2, 0xC3, 1, false)},
		{"AL-X-UFINAL with FCS", alXUData(true, 1, 0x3C, 2, true)},
		{"AL-X-UFINAL without FCS", alXUData(true, 3, 0x81, 255, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seg, isSeg, isAL := parseALSegment(append(tc.h.bits(), payload...))
			if !isAL || !isSeg {
				t.Fatalf("isAL=%v isSeg=%v, want both", isAL, isSeg)
			}
			wantLink := uint8(0)
			if tc.h.link >= 0 {
				wantLink = uint8(tc.h.link)
			}
			if seg.acknowledged != tc.h.wantAck || seg.extended != tc.h.wantExt || seg.final != tc.h.wantFinal ||
				seg.fcs != tc.h.wantFCS || seg.link != wantLink || uint64(seg.ns) != tc.h.ns || uint64(seg.ss) != tc.h.ss {
				t.Errorf("got %+v, want ack=%v ext=%v final=%v fcs=%v link=%d ns=%d ss=%d", seg,
					tc.h.wantAck, tc.h.wantExt, tc.h.wantFinal, tc.h.wantFCS, wantLink, tc.h.ns, tc.h.ss)
			}
			if !bytes.Equal(seg.payload, payload) {
				t.Errorf("payload = %v, want %v (header width wrong)", seg.payload, payload)
			}
		})
	}
	// The advanced link's control PDUs carry no TL-SDU.
	for _, h := range [][]uint64{{0x8}, {0xB}, {0xC}, {0xE}, {0xF}, {0xD, 2}, {0xD, 3}} {
		w := &cmceBitWriter{}
		w.u(h[0], 4)
		if len(h) > 1 {
			w.u(h[1], 2)
		}
		w.u(0, 30)
		if _, isSeg, isAL := parseALSegment(w.bits); !isAL || isSeg {
			t.Errorf("type %#x %v: isAL=%v isSeg=%v, want an advanced-link PDU that is not a segment", h[0], h[1:], isAL, isSeg)
		}
	}
	// Basic-link PDUs are not the advanced link's.
	for pt := uint64(0); pt < 8; pt++ {
		w := &cmceBitWriter{}
		w.u(pt, 4)
		w.u(0, 30)
		if _, _, isAL := parseALSegment(w.bits); isAL {
			t.Errorf("basic-link type %#x read as advanced link", pt)
		}
	}
}

// releaseWithFCS is the D-RELEASE TL-SDU followed by its 32-bit FCS, the
// value an independent implementation of annex C gave (releaseTLSDUFCS).
func releaseWithFCS(fcs uint32) []byte {
	w := &cmceBitWriter{}
	w.u(uint64(fcs), 32)
	return append(releaseTLSDU(), w.bits...)
}

func alDebugCC(bus *events.Bus) *ControlChannel {
	return New(Options{
		Bus:         bus,
		SystemName:  "Sys",
		FrequencyHz: 467_913_000,
		Log:         slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
}

type alPiece struct {
	ssi uint32
	pdu []byte
}

func runALPieces(t *testing.T, pieces []alPiece) (map[events.Kind]int, Stats) {
	t.Helper()
	bus := events.NewBus(64)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := alDebugCC(bus)
	for i, p := range pieces {
		ingestMACAt(cc, i*1020, macResourceSSI(p.ssi, p.pdu))
	}
	return drainKinds(sub), cc.DrainStats()
}

// TestIngestMACRebuildsAdvancedLinkTLSDU: a D-RELEASE sent over the advanced
// link, segmented with its FCS split across the segments (§21.1.4.2: the FCS
// is over the whole TL-SDU), reaches call control once every segment is in
// and the FCS matches. GT dropped every advanced-link LLC PDU (#1531): no
// call.release.
func TestIngestMACRebuildsAdvancedLinkTLSDU(t *testing.T) {
	const ssi = 0x0F5670
	whole := releaseWithFCS(releaseTLSDUFCS) // 27 + 32 bits
	cat := func(h alHdr, part []byte) []byte { return append(h.bits(), part...) }
	for _, tc := range []struct {
		name   string
		pieces [][]byte
	}{
		{"unacknowledged, FCS across both segments", [][]byte{
			cat(alUData(false, 0x42, 0), whole[:40]),
			cat(alUData(true, 0x42, 1), whole[40:]),
		}},
		{"acknowledged, three segments", [][]byte{
			cat(alData(false, 3, 0), whole[:20]),
			cat(alData(false, 3, 1), whole[20:35]),
			cat(alData(true, 3, 2), whole[35:]),
		}},
		{"final segment first", [][]byte{
			cat(alUData(true, 0x42, 1), whole[30:]),
			cat(alUData(false, 0x42, 0), whole[:30]),
		}},
		{"one segment", [][]byte{
			cat(alUData(true, 0x07, 0), whole),
		}},
		{"extended link with FCS", [][]byte{
			cat(alXUData(false, 2, 0x10, 0, false), whole[:33]),
			cat(alXUData(true, 2, 0x10, 1, true), whole[33:]),
		}},
		{"extended acknowledged link with FCS", [][]byte{
			cat(alXData(false, 1, 0x1F, 0, false), whole[:45]),
			cat(alXData(true, 1, 0x1F, 1, true), whole[45:]),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pieces []alPiece
			for _, p := range tc.pieces {
				pieces = append(pieces, alPiece{ssi, p})
			}
			kinds, st := runALPieces(t, pieces)
			if kinds[events.KindCallRelease] != 1 {
				t.Fatalf("call.release published %d times, want 1", kinds[events.KindCallRelease])
			}
			if st.ALSegments != int64(len(pieces)) || st.ALTLSDUPass != 1 || st.ALTLSDUFail != 0 {
				t.Errorf("al_segments=%d al_tlsdu_pass=%d al_tlsdu_fail=%d, want %d/1/0",
					st.ALSegments, st.ALTLSDUPass, st.ALTLSDUFail, len(pieces))
			}
		})
	}
}

// TestIngestMACAdvancedLinkNotDelivered: what must not reach call control.
func TestIngestMACAdvancedLinkNotDelivered(t *testing.T) {
	const ssi = 0x0F5670
	good := releaseWithFCS(releaseTLSDUFCS)
	bad := releaseWithFCS(releaseTLSDUFCS ^ 0x00010000)
	cat := func(h alHdr, part []byte) []byte { return append(h.bits(), part...) }
	for _, tc := range []struct {
		name      string
		pieces    []alPiece
		wantStats func(Stats) bool
	}{
		{"FCS fails", []alPiece{
			{ssi, cat(alUData(false, 1, 0), bad[:40])},
			{ssi, cat(alUData(true, 1, 1), bad[40:])},
		}, func(s Stats) bool { return s.ALTLSDUFail == 1 && s.ALTLSDUPass == 0 }},
		{"a segment missing", []alPiece{
			{ssi, cat(alUData(true, 1, 1), good[40:])},
		}, func(s Stats) bool { return s.ALSegments == 1 && s.ALTLSDUPass == 0 && s.ALTLSDUFail == 0 }},
		{"segments sent to two addresses", []alPiece{
			{ssi, cat(alUData(false, 1, 0), good[:40])},
			{ssi + 1, cat(alUData(true, 1, 1), good[40:])},
		}, func(s Stats) bool { return s.ALTLSDUPass == 0 }},
		{"two N(S)", []alPiece{
			{ssi, cat(alUData(false, 1, 0), good[:40])},
			{ssi, cat(alUData(true, 2, 1), good[40:])},
		}, func(s Stats) bool { return s.ALTLSDUPass == 0 }},
		// An extended link may leave the FCS out (Tables 21.20, 21.27).
		// Nothing then shows the segments are one message, and a spliced
		// CMCE PDU can end a real call (#1530): counted, not decoded.
		{"extended link without FCS", []alPiece{
			{ssi, cat(alXUData(false, 2, 5, 0, false), releaseTLSDU()[:15])},
			{ssi, cat(alXUData(true, 2, 5, 1, false), releaseTLSDU()[15:])},
		}, func(s Stats) bool { return s.ALTLSDUUnchecked == 1 && s.ALTLSDUPass == 0 }},
		{"advanced link control PDUs", []alPiece{
			{ssi, append([]byte{1, 0, 1, 1}, good...)}, // AL-ACK
			{ssi, append([]byte{1, 1, 1, 1}, good...)}, // AL-DISC
		}, func(s Stats) bool { return s.ALLinkPDUs == 2 && s.ALSegments == 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kinds, st := runALPieces(t, tc.pieces)
			if kinds[events.KindCallRelease] != 0 {
				t.Fatalf("call.release published %d times, want none", kinds[events.KindCallRelease])
			}
			if !tc.wantStats(st) {
				t.Errorf("unexpected counters: %+v", st)
			}
		})
	}
}

// TestALReassemblerDuplicatesAndReuse: §22.3.4.2 lets the receiver suppress
// duplicates; a sender reuses N(S) (it wraps at 8 on the original
// acknowledged link) for a new TL-SDU.
func TestALReassemblerDuplicatesAndReuse(t *testing.T) {
	addr := MACAddress{Type: addrSSI, SSI: 0x123456}
	t0 := time.Unix(1_800_000_000, 0)
	seg := func(h alHdr, part []byte) alSegment {
		s, isSeg, _ := parseALSegment(append(h.bits(), part...))
		if !isSeg {
			t.Fatal("not a segment")
		}
		return s
	}
	first := releaseWithFCS(releaseTLSDUFCS)
	// A second TL-SDU: the D-RELEASE with another cause, and its FCS.
	second := releaseTLSDU()
	second[len(second)-1] ^= 1
	w := &cmceBitWriter{}
	w.u(uint64(llcFCS(second)), 32)
	second = append(second, w.bits...)

	var a alReassembler
	if _, _, out := a.add(addr, seg(alData(false, 2, 0), first[:30]), t0); out != alPending {
		t.Fatalf("first segment: %v, want pending", out)
	}
	if _, _, out := a.add(addr, seg(alData(false, 2, 0), first[:30]), t0); out != alPending {
		t.Fatalf("resent first segment: %v, want pending", out)
	}
	tl, segs, out := a.add(addr, seg(alData(true, 2, 1), first[30:]), t0)
	if out != alPass || segs != 2 || !bytes.Equal(tl, releaseTLSDU()) {
		t.Fatalf("completed: out=%v segs=%d tl=%v, want pass, 2, the D-RELEASE", out, segs, tl)
	}
	for _, s := range []alSegment{seg(alData(false, 2, 0), first[:30]), seg(alData(true, 2, 1), first[30:])} {
		if _, _, out := a.add(addr, s, t0.Add(time.Second)); out != alDuplicate {
			t.Fatalf("a resent segment of the delivered TL-SDU: %v, want duplicate", out)
		}
	}
	// N(S) 2 again, other contents: a new TL-SDU.
	if _, _, out := a.add(addr, seg(alData(false, 2, 0), second[:30]), t0.Add(2*time.Second)); out != alPending {
		t.Fatalf("new TL-SDU on a reused N(S): %v, want pending", out)
	}
	tl, _, out = a.add(addr, seg(alData(true, 2, 1), second[30:]), t0.Add(2*time.Second))
	if out != alPass || !bytes.Equal(tl, second[:len(second)-32]) {
		t.Fatalf("new TL-SDU on a reused N(S): out=%v, want pass with its own contents", out)
	}
	// Segments that stopped coming are dropped after alReassemblyTTL.
	if _, _, out := a.add(addr, seg(alData(false, 5, 0), first[:30]), t0); out != alPending {
		t.Fatalf("stale first segment: %v", out)
	}
	if _, _, out := a.add(addr, seg(alData(true, 5, 1), first[30:]), t0.Add(alReassemblyTTL+time.Second)); out != alPending {
		t.Fatalf("a final segment after its TL-SDU expired: %v, want pending", out)
	}
}

func TestALReassemblerBounded(t *testing.T) {
	var a alReassembler
	t0 := time.Unix(1_800_000_000, 0)
	for i := 0; i < 3*alReassemblyMax; i++ {
		addr := MACAddress{Type: addrSSI, SSI: uint32(i)}
		a.add(addr, alSegment{ns: 1, ss: 0, payload: []byte{1, 0}}, t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(a.sdus) > alReassemblyMax {
		t.Fatalf("holding %d TL-SDUs, want at most %d", len(a.sdus), alReassemblyMax)
	}
}

func TestMLEPDName(t *testing.T) {
	for pd, want := range map[uint64]string{0: "reserved", 1: "mm", 2: "cmce", 3: "reserved", 4: "sndcp", 5: "mle", 6: "tme", 7: "testing"} {
		w := &cmceBitWriter{}
		w.u(pd, 3)
		w.u(0, 5)
		if got := mlePDName(w.bits); got != want {
			t.Errorf("PD %03b: %q, want %q", pd, got, want)
		}
	}
	if got := mlePDName([]byte{1}); got != "short" {
		t.Errorf("one bit: %q", got)
	}
}

// TestMACEndAllocationCounters: the decode-status line counts the MAC-END
// allocations followed and turned down (#1531), the on-air instrument for how
// often a real cell sends one.
func TestMACEndAllocationCounters(t *testing.T) {
	const gssi = 0x0F5670
	for _, tc := range []struct {
		name                      string
		tmsdu                     []byte
		wantFollowed, wantRefused int64
	}{
		{"followed", cmceSetupEmergencyParty(0x1234, 0x0123AB), 1, 0},
		{"refused", withFCS(t, cmceSetupEmergencyParty(0x1234, 0x0123AB), true), 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := events.NewBus(64)
			defer bus.Close()
			cc := alDebugCC(bus)
			ingestMACAt(cc, 0, macResourceStartNoAlloc(gssi, 0, tc.tmsdu[:24]))
			ingestMACAt(cc, 1020, macEndWithAlloc(2717, assignTS3, tc.tmsdu[24:]))
			st := cc.DrainStats()
			if st.MACEndAllocFollowed != tc.wantFollowed || st.MACEndAllocRefused != tc.wantRefused {
				t.Errorf("followed=%d refused=%d, want %d/%d", st.MACEndAllocFollowed, st.MACEndAllocRefused,
					tc.wantFollowed, tc.wantRefused)
			}
		})
	}
}
