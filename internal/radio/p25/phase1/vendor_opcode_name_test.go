package phase1

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// TestVendorTSBKNeverRendersStandardMnemonic: the unhandled-TSBK census line
// and the PDU inspector's opcode name rendered every opcode through the
// STANDARD OSP map, so a Motorola (MFID 0x90) opcode 0x04 logged at INFO as
// name=UU_V_CH_GRANT, 0x06 as UU_V_CH_GRANT_UPDT and 0x08 as TELE_INT_CH_GRANT
// — reading as undecoded unit-to-unit / telephone grants (the #1273
// misreading). A vendor opcode carries no standard name; a standard opcode
// GT does not dispatch keeps its. The test uses vendor opcodes GT does not
// decode (0x0A, 0x14, 0x18), so it holds once 0x04/0x06/0x08 are decoded.
func TestVendorTSBKNeverRendersStandardMnemonic(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	bus := events.NewBus(16)
	defer bus.Close()
	var blocks []SignalingBlock
	cc := New(Options{
		Bus: bus, Log: log, SystemName: "MOTO",
		PDUSink: func(b SignalingBlock) { blocks = append(blocks, b) },
	})

	vendor := []Opcode{OpTelephoneAnswerRequest, OpSNDCPDataChannelGrant, OpStatusUpdate}
	payload := [8]byte{0x12, 0x34, 0x56, 0x78, 0x9A, 0xBC, 0xDE, 0xF0}
	for i, op := range vendor {
		lead := 0
		if i == 0 {
			lead = 10 // establish lock on the first frame
		}
		tsbk := TSBK{LB: true, Opcode: op, MFID: MFIDMotorola, Payload: payload}
		cc.Process(buildLockedStreamWithTSBK(lead, 0x1C4, DUIDTrunkingSignaling, tsbk), i<<20)
	}
	// A standard opcode GT does not dispatch still names itself.
	std := TSBK{LB: true, Opcode: OpSystemServiceBroadcast, MFID: MFIDStandard, Payload: payload}
	cc.Process(buildLockedStreamWithTSBK(0, 0x1C4, DUIDTrunkingSignaling, std), len(vendor)<<20)

	out := buf.String()
	for _, op := range vendor {
		if strings.Contains(out, "="+op.String()) {
			t.Errorf("vendor opcode 0x%02X logged with standard mnemonic %s:\n%s", uint8(op), op.String(), out)
		}
		if !strings.Contains(out, fmt.Sprintf(`msg="p25: unhandled tsbk" mfid=144 opcode=0x%02X `, uint8(op))) {
			t.Errorf("no unhandled-tsbk census line for vendor opcode 0x%02X:\n%s", uint8(op), out)
		}
	}
	if !strings.Contains(out, `msg="p25: unhandled tsbk" mfid=0 opcode=0x38 name=SYS_SRV_BCST `) {
		t.Errorf("standard unhandled opcode lost its name:\n%s", out)
	}

	if len(blocks) != len(vendor)+1 {
		t.Fatalf("PDUSink got %d blocks, want %d", len(blocks), len(vendor)+1)
	}
	for i, op := range vendor {
		if got := blocks[i].OpcodeName; got == op.String() || got == "" {
			t.Errorf("PDU %d (MFID 0x90 opcode 0x%02X): OpcodeName = %q, want a non-empty vendor label", i, uint8(op), got)
		}
	}
	if got := blocks[len(vendor)].OpcodeName; got != "SYS_SRV_BCST" {
		t.Errorf("standard PDU OpcodeName = %q, want SYS_SRV_BCST", got)
	}
}

// TestDecodedMotorolaUnitOpcodesAreNamed: the PDU inspector names the
// Motorola unit-signalling OSPs GT now decodes by their TIA-102.AABH
// mnemonics, never by the standard map's names for the same opcode values.
func TestDecodedMotorolaUnitOpcodesAreNamed(t *testing.T) {
	cases := []struct {
		op   Opcode
		want string
	}{
		{OpMotorolaExtendedFunctionCommand, "MOT_EXT_FNCT_CMD"},
		{OpMotorolaQueuedResponse, "MOT_QUE_RSP"},
		{OpMotorolaAcknowledgeResponse, "MOT_ACK_RSP_FNE"},
	}
	for _, tc := range cases {
		if got := tsbkOpcodeLabel(TSBK{MFID: MFIDMotorola, Opcode: tc.op}); got != tc.want {
			t.Errorf("MFID 0x90 opcode 0x%02X: label %q, want %q", uint8(tc.op), got, tc.want)
		}
		// Under the standard MFID the same value keeps its standard name.
		if got := tsbkOpcodeLabel(TSBK{MFID: MFIDStandard, Opcode: tc.op}); got != tc.op.String() {
			t.Errorf("MFID 0x00 opcode 0x%02X: label %q, want %q", uint8(tc.op), got, tc.op.String())
		}
	}
	// Harris has no such opcodes: the same values render numerically.
	if got := tsbkOpcodeLabel(TSBK{MFID: MFIDHarris, Opcode: OpMotorolaQueuedResponse}); got != "MFIDA4(0x06)" {
		t.Errorf("MFID 0xA4 opcode 0x06: label %q, want MFIDA4(0x06)", got)
	}
}
