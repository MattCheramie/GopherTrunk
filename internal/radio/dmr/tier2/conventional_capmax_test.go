package tier2

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr/tier3"
	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// #1567: a Motorola Capacity Max traffic channel with RAS on. Its Voice LC
// Headers and Terminators carry a MAC where the RS(12,9) parity goes (the
// reporter's ~60 "voiceheader-rs" decode errors in 3 minutes), its LCs use
// the Capacity Max opcode 0x10 under FID 0x10, and its embedded LCs carry a
// RAS checksum. The values come from transcribing dsd-fme
// (framing/dmr_ras.go); no Capacity Max capture is in the repository.

// capMaxLC is a Capacity Max group voice LC: FLCO 0x10, FID 0x10.
func capMaxLC(tg, src uint32) dmr.FLC {
	return dmr.FLC{FLCO: dmr.FLCOCapMaxGroupVoice, FID: dmr.FIDMotorola, DstAddr: tg, SrcAddr: src}
}

// rasLCBurst builds a full-LC burst as a RAS site sends it: the RAS MAC in
// place of the RS parity (masked with seed) and R(2) set.
func rasLCBurst(f dmr.FLC, seed [3]byte) *dmr.Burst {
	data := dmr.AssembleFLC(f)
	par := framing.DefaultDMRRAS().LCParity(data)
	info := append(append([]byte{}, data...), par[0]^seed[0], par[1]^seed[1], par[2]^seed[2])
	bits := make([]byte, 96)
	for i := 0; i < 96; i++ {
		bits[i] = (info[i>>3] >> uint(7-(i&7))) & 1
	}
	channel := framing.EncodeBPTC196_96Reserved(bits, framing.BPTCReserved{R2: 1})
	var b dmr.Burst
	for i := 0; i < dmr.HalfPayloadDibits; i++ {
		b.Dibits[i] = (channel[2*i] << 1) | channel[2*i+1]
	}
	for i := 0; i < dmr.HalfPayloadDibits; i++ {
		b.Dibits[dmr.BurstDibits-dmr.HalfPayloadDibits+i] =
			(channel[2*(dmr.HalfPayloadDibits+i)] << 1) | channel[2*(dmr.HalfPayloadDibits+i)+1]
	}
	return &b
}

// Fails on main: the header's parity is the RAS MAC, RS(12,9) rejects it
// and no call is ever granted.
func TestConventionalCapacityMaxRASHeaderGrants(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	c := New(Options{Bus: bus, SystemName: "capmax", FrequencyHz: 467_100_000})

	c.IngestBurst(rasLCBurst(capMaxLC(100, 1234), framing.RS129SeedVoiceLCHeader),
		dmr.SlotType{ColorCode: 1, DataType: dmr.DTVoiceLCHeader})

	grants := grantsOf(drainEvents(sub, 100*time.Millisecond))
	if len(grants) != 1 {
		t.Fatalf("got %d grants, want 1", len(grants))
	}
	if g := grants[0]; g.GroupID != 100 || g.SourceID != 1234 || g.Individual {
		t.Errorf("grant = tg %d src %d individual %v, want tg 100 src 1234 group", g.GroupID, g.SourceID, g.Individual)
	}
	cnt := c.Counters()
	if cnt.RASBlocks != 1 || cnt.FECFail != 0 || cnt.FECPass != 1 {
		t.Errorf("counters ras %d fec pass %d fail %d, want 1 / 1 / 0", cnt.RASBlocks, cnt.FECPass, cnt.FECFail)
	}
}

// The same header without the RAS flag in the reserved bits is not tried
// against the MAC: a site without RAS keeps the plain RS(12,9) check.
func TestConventionalRASMACNeedsTheFlag(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	c := New(Options{Bus: bus, FrequencyHz: 467_100_000})

	b := rasLCBurst(capMaxLC(100, 1234), framing.RS129SeedVoiceLCHeader)
	// Rebuild the BPTC block with the reserved bits clear.
	bits, _, _ := framing.DecodeBPTC196_96Reserved(b.PayloadBits())
	channel := framing.EncodeBPTC196_96(bits)
	for i := 0; i < dmr.HalfPayloadDibits; i++ {
		b.Dibits[i] = (channel[2*i] << 1) | channel[2*i+1]
		b.Dibits[dmr.BurstDibits-dmr.HalfPayloadDibits+i] =
			(channel[2*(dmr.HalfPayloadDibits+i)] << 1) | channel[2*(dmr.HalfPayloadDibits+i)+1]
	}
	c.IngestBurst(b, dmr.SlotType{ColorCode: 1, DataType: dmr.DTVoiceLCHeader})
	if g := grantsOf(drainEvents(sub, 100*time.Millisecond)); len(g) != 0 {
		t.Fatalf("an unflagged block passed on the RAS MAC: %+v", g)
	}
}

// The RAS terminator ends the call it names.
func TestConventionalCapacityMaxRASTerminatorReleases(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	c := New(Options{Bus: bus, FrequencyHz: 467_100_000})

	lc := capMaxLC(100, 1234)
	c.IngestBurst(rasLCBurst(lc, framing.RS129SeedVoiceLCHeader), dmr.SlotType{ColorCode: 1, DataType: dmr.DTVoiceLCHeader})
	c.IngestBurst(rasLCBurst(lc, framing.RS129SeedTerminatorLC), dmr.SlotType{ColorCode: 1, DataType: dmr.DTTerminatorWithLC})

	var released bool
	for _, ev := range drainEvents(sub, 100*time.Millisecond) {
		if ev.Kind == events.KindCallRelease {
			released = true
		}
	}
	if !released {
		t.Fatal("a RAS Terminator with LC did not release the call")
	}
	if got := c.Counters().RASBlocks; got != 2 {
		t.Errorf("ras blocks = %d, want 2", got)
	}
}

// A Capacity Max transmission whose headers were lost is still granted from
// its embedded LC: opcode 0x10 is a group voice user, and the RAS checksum
// passes. Fails on main on both counts.
func TestConventionalCapacityMaxLateEntry(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	c := New(Options{Bus: bus, SystemName: "capmax", FrequencyHz: 467_100_000, InterleavedVoice: true})

	lc := capMaxLC(100, 1234)
	info := dmr.AssembleFLC(lc)
	lcBits := make([]byte, framing.EmbLCBits)
	for i := range lcBits {
		lcBits[i] = (info[i/8] >> uint(7-(i%8))) & 1
	}
	ch := framing.EncodeEmbeddedLCRAS(lcBits, framing.DefaultDMRRAS())
	var frags [4][]byte
	for i := range frags {
		frags[i] = ch[i*framing.EmbeddedFragmentBits : (i+1)*framing.EmbeddedFragmentBits]
	}

	const cc = 1
	cach := make([]uint8, 12)
	var s []uint8
	weave := func(slotA []uint8) {
		s = append(s, cach...)
		s = append(s, slotA...)
		s = append(s, cach...)
		s = append(s, idleBurstDibits(cc)...)
	}
	seed := 0
	for sf := 0; sf < 4; sf++ {
		for b := 0; b < dmrvoice.BurstsPerSuperframe; b++ {
			sync := dmr.BSVoice.Dibits
			if b >= 1 && b <= 4 {
				sync = embeddedSyncField(dmr.EMB{ColorCode: cc, LCSS: lcssFor(b)}, frags[b-1])
			} else if b == 5 {
				sync = embeddedSyncField(dmr.EMB{ColorCode: cc, LCSS: dmr.LCSSSingle}, make([]byte, 32))
			}
			weave(voiceBurstDibits(seed, sync))
			seed++
		}
	}
	for i := 0; i < 3; i++ {
		b := rasLCBurst(lc, framing.RS129SeedTerminatorLC)
		stampSlotType(b, cc, dmr.DTTerminatorWithLC)
		weave(b.Dibits[:])
	}
	for i := 0; i < 8; i++ {
		weave(idleBurstDibits(cc))
	}
	feedChunks(c, s, 1000)

	grants := grantsOf(drainEvents(sub, 100*time.Millisecond))
	if len(grants) != 1 {
		t.Fatalf("got %d grants, want 1 late-entry grant", len(grants))
	}
	if g := grants[0]; g.GroupID != 100 || g.SourceID != 1234 {
		t.Errorf("grant tg %d src %d, want 100 / 1234", g.GroupID, g.SourceID)
	}
	if c.Counters().LateEntries != 1 {
		t.Errorf("late entries = %d, want 1", c.Counters().LateEntries)
	}
}

// A RAS CSBK on a traffic channel counts as the site alive, not as a CSBK
// CRC failure.
func TestConventionalCapacityMaxRASCSBKIsABeacon(t *testing.T) {
	c := New(Options{FrequencyHz: 467_100_000})
	info := tier3.AssembleCSBK(tier3.CSBK{LB: true, Opcode: tier3.OpAloha, FID: tier3.FIDMotorola,
		Payload: [8]byte{0x49, 0x01, 0x16, 0x00, 0x29, 0x00, 0x00, 0x00}})
	binary.BigEndian.PutUint16(info[10:12], framing.DefaultDMRRAS().CSBKCRC(info[:10])^0x5A5A)
	bits := make([]byte, 96)
	for i := 0; i < 96; i++ {
		bits[i] = (info[i>>3] >> uint(7-(i&7))) & 1
	}
	channel := framing.EncodeBPTC196_96Reserved(bits, framing.BPTCReserved{R2: 1})
	var b dmr.Burst
	for i := 0; i < dmr.HalfPayloadDibits; i++ {
		b.Dibits[i] = (channel[2*i] << 1) | channel[2*i+1]
		b.Dibits[dmr.BurstDibits-dmr.HalfPayloadDibits+i] =
			(channel[2*(dmr.HalfPayloadDibits+i)] << 1) | channel[2*(dmr.HalfPayloadDibits+i)+1]
	}
	c.IngestBurst(&b, dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})
	cnt := c.Counters()
	if cnt.Beacons != 1 || cnt.CSBKCRCFail != 0 || cnt.RASBlocks != 1 {
		t.Fatalf("beacons %d csbk crc fail %d ras %d, want 1 / 0 / 1", cnt.Beacons, cnt.CSBKCRCFail, cnt.RASBlocks)
	}
}
