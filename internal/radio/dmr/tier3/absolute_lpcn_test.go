package tier3

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// lpcnBlock is a 96-bit information block written field by field from the
// ETSI TS 102 361-4 tables, MSB first, without the production assemblers.
type lpcnBlock [12]byte

func (b *lpcnBlock) put(pos, width int, v uint64) {
	for i := 0; i < width; i++ {
		if v>>(width-1-i)&1 != 0 {
			bit := pos + i
			b[bit>>3] |= 0x80 >> (bit & 7)
		}
	}
}

// csbkCRC is a bitwise CRC-CCITT (poly 0x1021, init 0) over the leading 80
// bits, XOR the CSBK mask in GT's convention (csbk.go pins it to off-air
// CSBKs).
func (b *lpcnBlock) csbkCRC() {
	var crc uint16
	for bit := 0; bit < 80; bit++ {
		in := uint16(b[bit>>3]>>(7-bit&7)) & 1
		fb := (crc>>15)&1 ^ in
		crc <<= 1
		if fb != 0 {
			crc ^= 0x1021
		}
	}
	b.put(80, 16, uint64(crc^0x5A5A))
}

// tvGrantBlock lays out a TV_GRANT (Table 7.11): LB 1, PF 1, CSBKO 6,
// FID 8, LPCN 12, LCN (timeslot) 1, Late_Entry 1, Emergency 1, Offset 1,
// target 24, source 24. lb=false makes it an MBC header.
func tvGrantBlock(lb bool, lpcn uint16, ts uint8, tg, src uint32) lpcnBlock {
	return grantBlock(0x31, lb, lpcn, ts, tg, src) // CSBKO 11 0001
}

// grantBlock writes any grant sharing that layout up to the flag bits
// (TD_GRANT, Table 7.15, differs only in them).
func grantBlock(csbko uint64, lb bool, lpcn uint16, ts uint8, tg, src uint32) lpcnBlock {
	var b lpcnBlock
	if lb {
		b.put(0, 1, 1)
	}
	b.put(2, 6, csbko)
	b.put(8, 8, 0)
	b.put(16, 12, uint64(lpcn))
	b.put(28, 1, uint64(ts))
	b.put(32, 24, uint64(tg))
	b.put(56, 24, uint64(src))
	if lb {
		b.csbkCRC()
	}
	return b
}

// cgAPBlock lays out the CG_AP appended block (Table 7.16) with Cdeftype 0
// CdefParms (Table 7.103): LB 1, PF 1, CSBKO 6, reserved 4, colour code 4,
// Cdeftype 4, reserved 2, then CHAN 12, TXMHz 10, TXKHz 13, RXMHz 10,
// RXKHz 13 (125 Hz steps, Annex C). GT does not check an MBC CRC, so the
// trailer stays zero.
func cgAPBlock(cc uint8, lpcn uint16, txMHz, txSteps, rxMHz, rxSteps uint32) lpcnBlock {
	var b lpcnBlock
	b.put(0, 1, 1)
	b.put(2, 6, 0x31)
	b.put(12, 4, uint64(cc))
	b.put(16, 4, 0)
	b.put(22, 12, uint64(lpcn))
	b.put(34, 10, uint64(txMHz))
	b.put(44, 13, uint64(txSteps))
	b.put(57, 10, uint64(rxMHz))
	b.put(67, 13, uint64(rxSteps))
	return b
}

func absoluteLPCNChannel(bus *events.Bus) *ControlChannel {
	return New(Options{
		Bus:         bus,
		SystemName:  "AbsSys",
		FrequencyHz: 851_000_000,
		Resolver:    LinearBandPlan{BaseHz: 450_000_000, SpacingHz: 12_500, Offset: 1},
		Now:         func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
	})
}

func TestTVGrantFieldWriterMatchesParser(t *testing.T) {
	b := tvGrantBlock(true, 0x123, 1, 0x00ABCD, 0x0F0E0D)
	c, err := ParseCSBK(b[:])
	if err != nil {
		t.Fatalf("ParseCSBK: %v", err)
	}
	g := ParseTVGrant(c.Payload)
	if c.Opcode != OpTVGrant || g.LCN != 0x123 || g.Timeslot != 1 || g.GroupAddress != 0x00ABCD || g.SourceID != 0x0F0E0D {
		t.Fatalf("opcode %v grant %+v", c.Opcode, g)
	}
}

func TestAbsoluteLPCNCSBKGrantPublishesNoGrant(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := absoluteLPCNChannel(bus)

	b := tvGrantBlock(true, LPCNAbsolute, 0, 0x000123, 0x004567)
	cc.IngestBurst(burstWithInfoBlock(b[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	obs, sawObs, sawGrant, sawErr := collectGrantObserved(t, sub)
	if sawGrant {
		t.Error("LPCN 4095 published a grant (a linear plan resolves it to base + 4094 x spacing)")
	}
	if sawObs {
		t.Errorf("LPCN 4095 reached the LCN learner: %+v", obs)
	}
	if sawErr {
		t.Error("LPCN 4095 reported as a band-plan miss")
	}
	if cc.DecodedFrames() != 1 || cc.LastActivityNano() == 0 {
		t.Errorf("decode evidence lost: frames=%d activity=%d", cc.DecodedFrames(), cc.LastActivityNano())
	}
}

func TestOrdinaryLPCNCSBKGrantStillGrants(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := absoluteLPCNChannel(bus)

	b := tvGrantBlock(true, 4094, 1, 0x000123, 0x004567)
	cc.IngestBurst(burstWithInfoBlock(b[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	deadline := time.After(time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind != events.KindGrant {
				continue
			}
			g := ev.Payload.(trunking.Grant)
			want := uint32(450_000_000 + 4093*12_500)
			if g.FrequencyHz != want || g.GroupID != 0x123 || g.SourceID != 0x4567 || g.Timeslot != 2 {
				t.Errorf("grant = %+v, want %d Hz tg 0x123 src 0x4567 ts 2", g, want)
			}
			return
		case <-deadline:
			t.Fatal("LPCN 4094 did not grant")
		}
	}
}

func TestAbsoluteLPCNMBCGrantPublishesNoGrant(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := absoluteLPCNChannel(bus)

	// 451.0125 MHz Rx, 456.0125 Tx: 12.5 kHz = 100 steps of 125 Hz.
	hdr := tvGrantBlock(false, LPCNAbsolute, 0, 0x000123, 0x004567)
	ap := cgAPBlock(1, 77, 456, 100, 451, 100)
	cc.IngestBurst(burstWithInfoBlock(hdr[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTMBCHeader})
	cc.IngestBurst(burstWithInfoBlock(ap[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTMBCContinuation})

	_, sawObs, sawGrant, _ := collectGrantObserved(t, sub)
	if sawGrant || sawObs {
		t.Errorf("MBC LPCN 4095: grant=%v observed=%v, want neither", sawGrant, sawObs)
	}
	if cc.DecodedFrames() != 1 {
		t.Errorf("assembled MBC not counted: frames=%d", cc.DecodedFrames())
	}
}

func TestAbsoluteLPCNDataGrantNotObserved(t *testing.T) {
	bus := events.NewBus(32)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := absoluteLPCNChannel(bus)

	b := grantBlock(0x34, true, LPCNAbsolute, 0, 0x000123, 0x004567) // TD_GRANT, 11 0100
	cc.IngestBurst(burstWithInfoBlock(b[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	if _, sawObs, _, _ := collectGrantObserved(t, sub); sawObs {
		t.Error("data grant with LPCN 4095 reached the LCN learner")
	}
}

func TestResolversRejectAbsoluteLPCN(t *testing.T) {
	for name, r := range map[string]Resolver{
		"linear": LinearBandPlan{BaseHz: 450_000_000, SpacingHz: 12_500, Offset: 1},
		"table":  TableBandPlan{LPCNAbsolute: 451_000_000},
	} {
		if hz, err := r.Frequency(LPCNAbsolute); err == nil {
			t.Errorf("%s: LPCN 4095 resolved to %d Hz", name, hz)
		}
	}
}

func TestAbsoluteLPCNWarnIsRateLimited(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	var logBuf bytes.Buffer
	now := time.Unix(1_700_000_000, 0).UTC()
	cc := New(Options{
		Bus:      bus,
		Log:      slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Resolver: LinearBandPlan{BaseHz: 450_000_000, SpacingHz: 12_500, Offset: 1},
		Now:      func() time.Time { return now },
	})
	b := tvGrantBlock(true, LPCNAbsolute, 0, 0x000123, 0x004567)
	for i := 0; i < 5; i++ {
		cc.IngestBurst(burstWithInfoBlock(b[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})
	}
	now = now.Add(absoluteGrantWarnEvery)
	cc.IngestBurst(burstWithInfoBlock(b[:]), dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	out := logBuf.String()
	if n := strings.Count(out, "LPCN 4095"); n != 2 {
		t.Fatalf("WARN lines = %d, want 2:\n%s", n, out)
	}
	if !strings.Contains(out, "grants=5") {
		t.Errorf("second WARN should count the 4 suppressed grants plus itself:\n%s", out)
	}
}
