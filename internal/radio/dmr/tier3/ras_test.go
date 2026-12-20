package tier3

import (
	"bytes"
	"encoding/binary"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// rasFlag is the BPTC reserved-bit pattern a Capacity Max RAS block sends.
var rasFlag = framing.BPTCReserved{R2: 1}

// rasCSBKBurst builds a CSBK burst as a RAS site sends it: the trailer is
// ras's MAC, and the reserved bits carry flag.
func rasCSBKBurst(c CSBK, ras *framing.DMRRAS, flag framing.BPTCReserved) *dmr.Burst {
	info := AssembleCSBK(c)
	binary.BigEndian.PutUint16(info[10:12], ras.CSBKCRC(info[:10])^csbkCRCMask)
	return burstWithInfoBlockReserved(info, flag)
}

// The issue's site: a FID 0x10 C_ALOHA, System Identity Code Tiny / net 1 /
// site 2 (dsd-fme: "Net ID: 1; Site ID: 2; SYS: 000A").
var capMaxAloha = CSBK{
	LB:      true,
	Opcode:  OpAloha,
	FID:     FIDMotorola,
	Payload: [8]byte{0x49, 0x01, 0x16, 0x00, 0x29, 0x00, 0x00, 0x00},
}

// The block the helper builds is the literal one: trailer 4E C2 (the
// independent transcription's value, framing/dmr_ras_test.go).
func TestRASCSBKFixtureIsTheLiteralBlock(t *testing.T) {
	info := AssembleCSBK(capMaxAloha)
	binary.BigEndian.PutUint16(info[10:12], framing.DefaultDMRRAS().CSBKCRC(info[:10])^csbkCRCMask)
	want := []byte{0x99, 0x10, 0x49, 0x01, 0x16, 0x00, 0x29, 0x00, 0x00, 0x00, 0x4E, 0xC2}
	if !bytes.Equal(info, want) {
		t.Fatalf("block = % X, want % X", info, want)
	}
	if !CSBKRASValid(want) {
		t.Fatal("CSBKRASValid rejects the literal block")
	}
	if _, err := ParseCSBK(want); err != CRCError {
		t.Fatalf("ParseCSBK err = %v, want CRCError: the RAS trailer is not a standard CRC", err)
	}
}

// #1567: a Capacity Max site with RAS on never locked, because every CSBK
// failed its CRC. Fails on main (no cc.locked).
func TestCapacityMaxRASAlohaLocks(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	cc := New(Options{Bus: bus, FrequencyHz: 466_000_000})
	cc.IngestBurst(rasCSBKBurst(capMaxAloha, framing.DefaultDMRRAS(), rasFlag),
		dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	select {
	case ev := <-sub.C:
		if ev.Kind != events.KindCCLocked {
			t.Fatalf("kind = %s, want cc.locked", ev.Kind)
		}
		if ls := ev.Payload.(LockState); ls.SystemID != 0x0029 || ls.ColorCode != 1 {
			t.Errorf("lock = %+v, want system 0x0029 cc 1", ls)
		}
	case <-time.After(time.Second):
		t.Fatal("no lock from a RAS-signed Capacity Max C_ALOHA")
	}
	if cc.RASBlocks() != 1 || cc.DecodedFrames() != 1 {
		t.Fatalf("ras blocks %d decoded %d, want 1 and 1", cc.RASBlocks(), cc.DecodedFrames())
	}
}

// A grant on a RAS site follows the call like any other.
func TestCapacityMaxRASGrantIsFollowed(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	cc := New(Options{Bus: bus, FrequencyHz: 466_000_000, Resolver: TableBandPlan{4: 467_100_000}})
	grant := CSBK{LB: true, Opcode: OpTVGrant, FID: FIDMotorola, Payload: tvGrantPayload(100, 1234, 4)}
	cc.IngestBurst(rasCSBKBurst(grant, framing.DefaultDMRRAS(), rasFlag),
		dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})

	deadline := time.After(time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind != events.KindGrant {
				continue
			}
			return
		case <-deadline:
			t.Fatal("no grant from a RAS-signed TV_GRANT")
		}
	}
}

// The MAC is tried only on a block whose reserved bits say RAS, so a site
// without RAS keeps the plain CRC; and a RAS block whose MAC does not check
// stays dropped.
func TestRASMACNeedsTheFlagAndTheKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		ras  *framing.DMRRAS
		flag framing.BPTCReserved
	}{
		{"default key, flag clear", framing.DefaultDMRRAS(), framing.BPTCReserved{}},
		{"other key, flag set", framing.NewDMRRAS(0x0123456789ABCD), rasFlag},
		{"default key, R(1) set too", framing.DefaultDMRRAS(), framing.BPTCReserved{R2: 1, R1: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := events.NewBus(8)
			defer bus.Close()
			sub := bus.Subscribe()
			defer sub.Close()
			cc := New(Options{Bus: bus, FrequencyHz: 466_000_000})
			cc.IngestBurst(rasCSBKBurst(capMaxAloha, tc.ras, tc.flag),
				dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})
			select {
			case ev := <-sub.C:
				t.Fatalf("event %s from a block that should be dropped", ev.Kind)
			case <-time.After(100 * time.Millisecond):
			}
			if cc.RASBlocks() != 0 {
				t.Fatalf("ras blocks = %d", cc.RASBlocks())
			}
		})
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A site with a key of its own says so once, instead of a silent channel.
func TestRASSiteKeyIsReportedOnce(t *testing.T) {
	var buf lockedBuf
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cc := New(Options{Log: log, FrequencyHz: 466_000_000})
	other := framing.NewDMRRAS(0x0123456789ABCD)
	for i := 0; i < 2*rasKeyWarnAfter; i++ {
		cc.IngestBurst(rasCSBKBurst(capMaxAloha, other, rasFlag),
			dmr.SlotType{ColorCode: 1, DataType: dmr.DTCSBK})
	}
	out := buf.String()
	if n := strings.Count(out, "with a key of its own"); n != 1 {
		t.Fatalf("site-key warning written %d times, want once:\n%s", n, out)
	}
	if strings.Contains(out, "default key); decoding them") {
		t.Fatal("the default-key line was written for a site that does not use it")
	}
}
