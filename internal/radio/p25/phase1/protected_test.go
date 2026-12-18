package phase1

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// tsbkInfo builds a 12-octet TSBK from the field positions of
// TIA-102.AABC-D Figure 2.1-1, bit 0 being the MSB of octet 0: LB (bit 0),
// P (bit 1), opcode (bits 2-7), MFID (8-15), arguments (16-79), then the
// CRC trailer. The arguments go in as (start, width, value) triples on the
// same numbering tsbkBits uses. Nothing here is shared with ParseTSBK or
// AssembleTSBK.
func tsbkInfo(lb, p bool, opcode, mfid uint64, args ...[3]uint64) []byte {
	var bits [80]uint8
	set := func(start, width, val uint64) {
		for i := uint64(0); i < width; i++ {
			bits[start+i] = uint8(val >> (width - 1 - i) & 1)
		}
	}
	if lb {
		set(0, 1, 1)
	}
	if p {
		set(1, 1, 1)
	}
	set(2, 6, opcode)
	set(8, 8, mfid)
	for _, a := range args {
		set(a[0], a[1], a[2])
	}
	info := make([]byte, 12)
	for i, b := range bits {
		info[i/8] |= b << (7 - uint(i%8))
	}
	binary.BigEndian.PutUint16(info[10:], framing.CRCCCITTAugmented(info))
	return info
}

// rawTSBKStream frames one 12-octet TSBK as an on-air control channel frame
// (FSW + NID + trellis-coded block, status symbols inserted).
func rawTSBKStream(nac uint16, info []byte) []uint8 {
	frame := make([]uint8, 0, 24+32+98)
	frame = append(frame, FrameSyncWord[:]...)
	nid := EncodeNIDBits(nac, DUIDTrunkingSignaling)
	for i := 0; i < 32; i++ {
		frame = append(frame, nid[2*i]<<1|nid[2*i+1])
	}
	frame = append(frame, EncodeTSBKChannel(info)...)
	onAir := InjectControlStatusSymbols(frame)
	out := make([]uint8, 10+len(onAir)+16)
	copy(out[10:], onAir)
	return out
}

// protectedGrantInfo is a Group Voice Channel Grant (opcode 0x00): service
// options bits 16-23, channel ID 24-27, channel number 28-39, group 40-55,
// source 56-79.
func protectedGrantInfo(p bool) []byte {
	return tsbkInfo(true, p, 0x00, 0x00,
		[3]uint64{16, 8, 0x00}, [3]uint64{24, 4, 1}, [3]uint64{28, 12, 0x010},
		[3]uint64{40, 16, 0x1234}, [3]uint64{56, 24, 0x0ABCDE})
}

// protectedIdenInfo is an Identifier Update (opcode 0x3D): channel ID
// bits 16-19, bandwidth 20-28, transmit offset 29-37, spacing 38-47, base
// frequency 48-79 (units of 5 Hz).
func protectedIdenInfo(p bool, id uint64) []byte {
	return tsbkInfo(true, p, 0x3D, 0x00,
		[3]uint64{16, 4, id}, [3]uint64{20, 9, 100}, [3]uint64{29, 9, 0},
		[3]uint64{38, 10, 100}, [3]uint64{48, 32, 851_000_000 / 5})
}

// TestProtectedTSBKGrantIsNotPublished: a TSBK with the P flag set carries
// encrypted arguments (TIA-102.AABC-D section 2.1). Parsed by opcode, its
// bytes read as a group voice grant; the decoder must count the frame and
// refresh the lock heartbeat but publish nothing. The same bytes with P = 0
// still grant.
func TestProtectedTSBKGrantIsNotPublished(t *testing.T) {
	const nac = 0x293
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	clock := time.Unix(1_700_000_000, 0)
	cc := New(Options{Bus: bus, SystemName: "S", FrequencyHz: 851_000_000,
		Now: func() time.Time { return clock }})
	// A clear band plan for channel ID 1, so a grant on it resolves.
	cc.Process(rawTSBKStream(nac, protectedIdenInfo(false, 1)), 0)

	clock = clock.Add(time.Second)
	cc.Process(rawTSBKStream(nac, protectedGrantInfo(true)), 1<<20)
	if g := drainGrants(t, sub); len(g) != 0 {
		t.Fatalf("protected TSBK published %d grant(s): %+v", len(g), g)
	}
	st := cc.Stats()
	if st.TSBKDecoded != 2 || st.TSBKProtected != 1 {
		t.Errorf("TSBKDecoded=%d TSBKProtected=%d, want 2/1", st.TSBKDecoded, st.TSBKProtected)
	}
	if st.TSBKCRCFailed != 0 || st.TSBKTrellisFailed != 0 {
		t.Errorf("a protected TSBK counted as a decode failure: %+v", st)
	}
	if got := cc.LastActivityNano(); got != clock.UnixNano() {
		t.Errorf("LastActivityNano = %d, want %d (a protected TSBK is decode evidence)", got, clock.UnixNano())
	}

	clock = clock.Add(time.Second)
	cc.Process(rawTSBKStream(nac, protectedGrantInfo(false)), 2<<20)
	g := drainGrants(t, sub)
	if len(g) != 1 || g[0].GroupID != 0x1234 || g[0].SourceID != 0x0ABCDE || g[0].FrequencyHz != 851_000_000+16*12_500 {
		t.Fatalf("clear grant: got %+v, want one grant for group 0x1234 source 0xABCDE on 851.2 MHz", g)
	}
	if st := cc.Stats(); st.TSBKDecoded != 3 || st.TSBKProtected != 1 {
		t.Errorf("after the clear grant TSBKDecoded=%d TSBKProtected=%d, want 3/1", st.TSBKDecoded, st.TSBKProtected)
	}
}

// TestProtectedTSBKIdentifierUpdateLeavesBandPlan: a protected TSBK whose
// bytes read as an Identifier Update must not change the band plan.
func TestProtectedTSBKIdentifierUpdateLeavesBandPlan(t *testing.T) {
	const nac = 0x293
	bus := events.NewBus(16)
	defer bus.Close()
	cc := New(Options{Bus: bus, SystemName: "S", FrequencyHz: 851_000_000})

	cc.Process(rawTSBKStream(nac, protectedIdenInfo(true, 2)), 0)
	if cc.bandPlan.Known(2) {
		t.Fatalf("protected identifier update installed channel ID 2: %+v", cc.bandPlan.Snapshot())
	}
	if st := cc.Stats(); st.TSBKDecoded != 1 || st.TSBKProtected != 1 {
		t.Errorf("TSBKDecoded=%d TSBKProtected=%d, want 1/1", st.TSBKDecoded, st.TSBKProtected)
	}

	cc.Process(rawTSBKStream(nac, protectedIdenInfo(false, 2)), 1<<20)
	if !cc.bandPlan.Known(2) {
		t.Fatal("clear identifier update did not install channel ID 2")
	}
	if hz, err := cc.bandPlan.Frequency(2, 10); err != nil || hz != 851_000_000+10*12_500 {
		t.Errorf("channel 2-10 = %d (%v), want %d", hz, err, 851_000_000+10*12_500)
	}
}
