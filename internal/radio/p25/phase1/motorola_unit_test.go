package phase1

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Motorola (MFID 0x90) unit signalling OSPs, TIA-102.AABH §4.4.5-4.4.8. The
// payloads are built with tsbkBits from the figures' bit positions, not with
// the Assemble* inverses.

// motorolaIR builds a MOT_EXT_FNCT_CMD payload (AABH Figure 4-10): class
// 16-23, operand 24-31, arguments 32-55 (top justified, so a 16-bit
// talkgroup sits in 32-47 and 48-55 is reserved), target 56-79.
func motorolaIR(operand, talkgroup, target uint64) [8]byte {
	return tsbkBits([3]uint64{16, 8, 0x02}, [3]uint64{24, 8, operand},
		[3]uint64{32, 16, talkgroup}, [3]uint64{56, 24, target})
}

func TestMotorolaUnitSignallingLayouts(t *testing.T) {
	// IR Command (class $02 operand $00): dynamic talkgroup 1234.
	efc, ok := TSBK{MFID: MFIDMotorola, Opcode: OpMotorolaExtendedFunctionCommand,
		Payload: motorolaIR(0x00, 1234, 0x01E240)}.AsMotorolaExtendedFunction()
	if !ok || efc.Function != ExtFnIndividualRegroup || efc.Arguments != 0x04D200 || efc.TargetID != 0x01E240 {
		t.Fatalf("MOT_EXT_FNCT_CMD = %+v ok=%v", efc, ok)
	}
	if tg, ok := efc.DynamicTalkgroup(); !ok || tg != 1234 {
		t.Errorf("dynamic talkgroup = %d ok=%v, want 1234", tg, ok)
	}
	// IR Cancellation: Arguments are Null (AABH Table 4-2).
	cancel, _ := TSBK{MFID: MFIDMotorola, Opcode: OpMotorolaExtendedFunctionCommand,
		Payload: motorolaIR(0x01, 0, 7)}.AsMotorolaExtendedFunction()
	if cancel.Function != ExtFnIndividualRegroupCancel || cancel.TargetID != 7 {
		t.Errorf("IR cancel = %+v", cancel)
	}
	if _, ok := cancel.DynamicTalkgroup(); ok {
		t.Error("IR cancel reported a dynamic talkgroup; its arguments are Null")
	}

	// MOT_QUE_RSP (Figure 4-11): AIV 16, bit 17 zero, service type 18-23
	// (an MFID90 ISP), reason 24-31, additional info 32-55 (octet 4
	// reserved, supergroup in 40-55 for a regroup request), target 56-79.
	qr, ok := TSBK{MFID: MFIDMotorola, Opcode: OpMotorolaQueuedResponse,
		Payload: tsbkBits([3]uint64{16, 1, 1}, [3]uint64{18, 6, 0x00}, [3]uint64{24, 8, 0x40},
			[3]uint64{40, 16, 1234}, [3]uint64{56, 24, 0x0ABCDE})}.AsMotorolaQueuedResponse()
	if !ok || qr != (ServiceResponse{AdditionalInfoValid: true, ServiceType: 0x00, Reason: 0x40, AdditionalInfo: 1234, TargetID: 0x0ABCDE}) {
		t.Errorf("MOT_QUE_RSP = %+v ok=%v", qr, ok)
	}

	// MOT_ACK_RSP_FNE (Figure 4-13): bits 16-17 reserved, service type
	// 18-23, octet 3 reserved, source 32-55, target 56-79. The source is
	// unconditional: there is no AIV / extended flag as in the standard
	// ACK_RSP_FNE, so reserved bits set to 1 must not change the decode.
	ack, ok := TSBK{MFID: MFIDMotorola, Opcode: OpMotorolaAcknowledgeResponse,
		Payload: tsbkBits([3]uint64{16, 2, 3}, [3]uint64{18, 6, 0x01}, [3]uint64{24, 8, 0xFF},
			[3]uint64{32, 24, 0x09FBF1}, [3]uint64{56, 24, 0x01E240})}.AsMotorolaAcknowledgeResponse()
	if !ok || ack != (MotorolaAcknowledgeResponse{ServiceType: 0x01, SourceID: 0x09FBF1, TargetID: 0x01E240}) {
		t.Errorf("MOT_ACK_RSP_FNE = %+v ok=%v", ack, ok)
	}
	ack2, _ := TSBK{MFID: MFIDMotorola, Opcode: OpMotorolaAcknowledgeResponse,
		Payload: tsbkBits([3]uint64{18, 6, 0x00}, [3]uint64{32, 24, 0x000001}, [3]uint64{56, 24, 2})}.AsMotorolaAcknowledgeResponse()
	if ack2.SourceID != 1 || ack2.TargetID != 2 {
		t.Errorf("MOT_ACK_RSP_FNE without flags = %+v, want source 1 target 2", ack2)
	}

	// The same opcode values under the standard MFID are UU_V_CH_GRANT,
	// UU_V_CH_GRANT_UPDT and TELE_INT_CH_GRANT, never these.
	for _, op := range []Opcode{OpMotorolaExtendedFunctionCommand, OpMotorolaQueuedResponse, OpMotorolaAcknowledgeResponse} {
		std := TSBK{MFID: MFIDStandard, Opcode: op}
		_, a := std.AsMotorolaExtendedFunction()
		_, b := std.AsMotorolaQueuedResponse()
		_, c := std.AsMotorolaAcknowledgeResponse()
		if a || b || c {
			t.Errorf("standard opcode 0x%02X matched a Motorola accessor", uint8(op))
		}
	}
	if MotorolaISPName(0x00) != "MOT_GRG_V_REQ" || MotorolaISPName(0x01) != "MOT_EXT_FNCT_RSP" || MotorolaISPName(0x2A) != "MFID90 ISP 0x2A" {
		t.Errorf("ISP names: %q %q %q", MotorolaISPName(0x00), MotorolaISPName(0x01), MotorolaISPName(0x2A))
	}
}

// TestControlChannelPublishesMotorolaUnitSignalling drives 0x04 / 0x06 /
// 0x08 under MFID 0x90 through ControlChannel.Process. They used to fall
// through to logUnhandledTSBK and publish nothing.
func TestControlChannelPublishesMotorolaUnitSignalling(t *testing.T) {
	cases := []struct {
		name  string
		tsbk  TSBK
		kind  events.Kind
		check func(any) bool
	}{
		{"0x04 IR command", TSBK{LB: true, MFID: MFIDMotorola, Opcode: 0x04, Payload: motorolaIR(0x00, 1234, 123456)}, events.KindUnitFunction,
			func(p any) bool {
				f, ok := p.(trunking.UnitFunction)
				return ok && f.FunctionName == "individual regroup command" && f.Function == 0x0200 &&
					f.GroupID == 1234 && f.TargetID == 123456 && f.SourceID == 0
			}},
		{"0x06 queued", TSBK{LB: true, MFID: MFIDMotorola, Opcode: 0x06,
			Payload: tsbkBits([3]uint64{16, 1, 1}, [3]uint64{18, 6, 0x00}, [3]uint64{24, 8, 0x40},
				[3]uint64{40, 16, 1234}, [3]uint64{56, 24, 123456})}, events.KindUnitQueued,
			func(p any) bool {
				r, ok := p.(trunking.UnitResponse)
				return ok && r.Response == "queued" && r.TargetID == 123456 && r.ServiceName == "MOT_GRG_V_REQ" &&
					r.ReasonName == "channel resources unavailable" && r.AdditionalHx == "0004D2"
			}},
		{"0x08 ack", TSBK{LB: true, MFID: MFIDMotorola, Opcode: 0x08,
			Payload: tsbkBits([3]uint64{18, 6, 0x01}, [3]uint64{32, 24, 654321}, [3]uint64{56, 24, 123456})}, events.KindUnitAck,
			func(p any) bool {
				r, ok := p.(trunking.UnitResponse)
				return ok && r.Response == "ack" && r.SourceID == 654321 && r.TargetID == 123456 &&
					r.ServiceType == 0x01 && r.ServiceName == "MOT_EXT_FNCT_RSP"
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bus := events.NewBus(16)
			defer bus.Close()
			sub := bus.Subscribe()
			defer sub.Close()
			cc := New(Options{Bus: bus, SystemName: "SIG"})
			cc.Process(buildLockedStreamWithTSBK(10, 0x293, DUIDTrunkingSignaling, c.tsbk), 0)
			deadline := time.After(3 * time.Second)
			for {
				select {
				case ev := <-sub.C:
					if ev.Kind != c.kind {
						continue
					}
					if !c.check(ev.Payload) {
						t.Fatalf("%s payload = %+v", c.kind, ev.Payload)
					}
					return
				case <-deadline:
					t.Fatalf("no %s published", c.kind)
				}
			}
		})
	}
}

// TestIndividualRegroupCancelLeavesPatch: the regroup extended functions
// (MFID 0x90 opcode 0x04 and standard EXT_FNCT_CMD 0x24, class $02) are
// INDIVIDUAL regrouping of one radio (TIA-102.AABC Table 2.3.15-1, AABH
// §3.5), and the cancel's arguments are Null (AABH Table 4-2). A patch
// (supergroup) loses talkgroups only through MOT_GRG_DEL_CMD (AABH §3.4.1).
// So both cancels publish a unit-function event naming the radio and leave
// the patch alone; the 0x01 delete still removes it.
func TestIndividualRegroupCancelLeavesPatch(t *testing.T) {
	const target = 123456
	bus := events.NewBus(64)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := New(Options{Bus: bus, SystemName: "SIG"})

	add := tsbkBits([3]uint64{16, 16, 1234}, [3]uint64{32, 16, 100}, [3]uint64{48, 16, 200})
	stdCancel := tsbkBits([3]uint64{16, 8, 0x02}, [3]uint64{24, 8, 0x01}, [3]uint64{56, 24, target + 1})
	frames := []TSBK{
		{LB: true, MFID: MFIDMotorola, Opcode: OpMotorolaPatchGroupAdd, Payload: add},
		{LB: true, MFID: MFIDMotorola, Opcode: 0x04, Payload: motorolaIR(0x01, 0, target)},
		{LB: true, MFID: MFIDStandard, Opcode: OpExtendedFunctionCommand, Payload: stdCancel},
	}
	for i, f := range frames {
		lead := 0
		if i == 0 {
			lead = 10
		}
		cc.Process(buildLockedStreamWithTSBK(lead, 0x293, DUIDTrunkingSignaling, f), i<<20)
	}

	reg := trunking.NewPatchRegistry()
	var patches []trunking.Patch
	var cancels []trunking.UnitFunction
	collect := func(window time.Duration, done func() bool) {
		deadline := time.After(window)
		for !done() {
			select {
			case ev := <-sub.C:
				switch p := ev.Payload.(type) {
				case trunking.Patch:
					patches = append(patches, p)
					if p.Add {
						reg.Apply(trunking.PatchGroup{SuperGroup: p.SuperGroup, Members: p.Members})
					} else {
						reg.Delete(p.SuperGroup)
					}
				case trunking.UnitFunction:
					cancels = append(cancels, p)
				}
			case <-deadline:
				return
			}
		}
	}
	collect(3*time.Second, func() bool { return len(cancels) >= 2 })
	collect(200*time.Millisecond, func() bool { return false })

	if len(cancels) != 2 {
		t.Fatalf("unit-function events = %+v, want the two IR cancels", cancels)
	}
	for i, want := range []uint32{target, target + 1} {
		if cancels[i].FunctionName != "individual regroup cancel" || cancels[i].TargetID != want || cancels[i].GroupID != 0 {
			t.Errorf("cancel %d = %+v, want individual regroup cancel for %d", i, cancels[i], want)
		}
	}
	if len(patches) != 1 || !patches[0].Add {
		t.Errorf("patch events = %+v, want only the 0x00 add", patches)
	}
	if got := reg.MembersOf(1234); len(got) != 2 || got[0] != 100 || got[1] != 200 {
		t.Errorf("members of 1234 after the IR cancels = %v, want [100 200]", got)
	}

	// Positive control: MOT_GRG_DEL_CMD (0x01) for the supergroup deletes it.
	cc.Process(buildLockedStreamWithTSBK(0, 0x293, DUIDTrunkingSignaling,
		TSBK{LB: true, MFID: MFIDMotorola, Opcode: OpMotorolaPatchGroupDelete, Payload: tsbkBits([3]uint64{16, 16, 1234})}), 3<<20)
	collect(3*time.Second, func() bool { return len(patches) >= 2 })
	if len(patches) != 2 || patches[1].Add || patches[1].SuperGroup != 1234 || reg.MembersOf(1234) != nil {
		t.Errorf("after 0x01 delete: patches %+v, members %v", patches, reg.MembersOf(1234))
	}
}
