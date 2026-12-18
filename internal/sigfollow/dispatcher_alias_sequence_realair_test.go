package sigfollow

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	p25p2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// A real Motorola Phase 2 talker alias sent with a NON-ZERO sequence (9).
// Literal MAC messages decoded by this package's production path from the
// 25 kS/s cs16 slice before-UA-771.95625-ts1-29s attached to #1438
// (2026-12-06; WACN 0xBEE00, system 0xC48, NAC 0xC41), logical channel 0,
// FACCH in MAC_HANGTIME at about 6.55 s. They name a dispatch console:
// RID 104, alias "SO Op 4", talkgroup 200. Counting octets from 1 as
// SDRTrunk does, the sequence is the high nibble of header octet 9 (0x9A)
// and of data octet 5 (0x97, 0x9D).
var (
	seqAliasHeaderMSG = []byte{0x91, 0x90, 0x11, 0x00, 0xC8, 0x02, 0x01, 0x00, 0x9A,
		0xBE, 0xE0, 0x0C, 0x48, 0x00, 0x00, 0x68, 0xB5}
	seqAliasData1MSG = []byte{0x95, 0x90, 0x11, 0x01, 0x97,
		0xBE, 0xC5, 0x53, 0xFC, 0xF8, 0x51, 0x24, 0xBF, 0x64, 0xFD, 0x6F, 0xE9}
	seqAliasData2MSG = []byte{0x95, 0x90, 0x11, 0x02, 0x9D,
		0x97, 0x39, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}
)

// TestDispatcherPublishesRealAliasWithNonZeroSequence carries the three
// messages on FACCH-S bursts through the air framer and the MACDispatcher.
// The header parser used to read the sequence from the always-zero octet 8,
// so this header read as sequence 0, the data blocks (sequence 9) were
// dropped, and no alias was published.
func TestDispatcherPublishesRealAliasWithNonZeroSequence(t *testing.T) {
	bus := events.NewBus(64)
	sub := bus.Subscribe()
	defer sub.Close()

	d := NewMACDispatcher(MACDispatcherOptions{
		Bus: bus, Log: quietLog(), LogPrefix: "sigfollow",
		System: "X", Serial: "tap-0",
	})
	masks := p25p2.NewAirMasks(testSeed)
	sf1, sf2 := voiceSlots(), voiceSlots()
	facch := func(msg []byte) p25p2.AirSlotContent {
		return p25p2.AirSlotContent{DUID: p25p2.DUIDFACCHScrambled,
			MAC: macPDU(t, p25p2.AirMACHangtime, p25p2.DUIDFACCHScrambled, msg)}
	}
	sf1[0], sf1[6] = facch(seqAliasHeaderMSG), facch(seqAliasData1MSG)
	sf2[0] = facch(seqAliasData2MSG)
	if sig, dec := d.DispatchAir(airBursts(t, masks, sf1, sf2), masks); sig != 3 || dec != 3 {
		t.Fatalf("DispatchAir = %d signalling / %d decoded, want 3/3", sig, dec)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind != events.KindTalkerAlias {
				continue
			}
			ta, ok := ev.Payload.(trunking.TalkerAlias)
			if !ok {
				t.Fatalf("KindTalkerAlias payload type = %T", ev.Payload)
			}
			if ta.SourceID != 104 || ta.Alias != "SO Op 4" || ta.Unreliable {
				t.Errorf("got rid=%d alias=%q unreliable=%v, want 104 %q false",
					ta.SourceID, ta.Alias, ta.Unreliable, "SO Op 4")
			}
			return
		case <-deadline:
			t.Fatal("no KindTalkerAlias published for a real alias sent with sequence 9")
		}
	}
}
