package phase1

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestControlChannelSaysWhichGrantsCarryServiceOptions pins
// Grant.ServiceOptionsKnown per grant form (issue #1475). The group voice
// grant (0x00) and the explicit update (0x03) carry service options; the
// update (0x02) carries none, so its Encrypted == false is not a statement
// that the call is clear. The engine depends on the difference to tell a
// repeat of an encrypted call's grant from a grant that says a call is
// clear.
func TestControlChannelSaysWhichGrantsCarryServiceOptions(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	ident := TSBK{Opcode: OpIdentifierUpdate}
	ident.Payload = AssembleIdentifierUpdate(IdentifierUpdate{ChannelID: 1, SpacingHz: 12_500, BaseHz: 450_000_000})

	// 0x00: service options (protected) | channel 1/0x010 | group 204 | source.
	grant := TSBK{Opcode: OpGroupVoiceChannelGrant, Payload: [8]byte{
		0x40, (1 << 4) | 0x00, 0x10, 0x00, 0xCC, 0x00, 0x04, 0xD2,
	}}
	// 0x02: channel 1/0x011 | group 205 | no second call.
	update := TSBK{Opcode: OpGroupVoiceChannelUpdate}
	update.Payload = AssembleGroupVoiceChannelUpdate(GroupVoiceChannelUpdate{
		ChannelAID: 1, ChannelANumber: 0x011, GroupAddressA: 205,
	})
	// 0x03: service options (clear) | reserved | downlink 1/0x012 |
	// uplink 1/0x112 | group 206.
	explicit := TSBK{LB: true, Opcode: OpGroupVoiceChannelUpdateExpl, Payload: [8]byte{
		0x00, 0x00, (1 << 4) | 0x00, 0x12, (1 << 4) | 0x01, 0x12, 0x00, 0xCE,
	}}

	cc := New(Options{Bus: bus, SystemName: "Main_Site_1", FrequencyHz: 450_125_000})
	offset := 0
	for i, tsbk := range []TSBK{ident, grant, update, explicit} {
		lead := 0
		if i == 0 {
			lead = 10
		}
		s := buildLockedStreamWithTSBK(lead, 0x293, DUIDTrunkingSignaling, tsbk)
		cc.Process(s, offset)
		offset += len(s)
	}

	byGroup := map[uint32]trunking.Grant{}
	deadline := time.After(2 * time.Second)
	for len(byGroup) < 3 {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindGrant {
				g := ev.Payload.(trunking.Grant)
				byGroup[g.GroupID] = g
			}
		case <-deadline:
			t.Fatalf("only saw grants %v, want groups 204, 205 and 206", byGroup)
		}
	}
	if g := byGroup[204]; !g.ServiceOptionsKnown || !g.Encrypted {
		t.Errorf("group voice grant (0x00): ServiceOptionsKnown=%v Encrypted=%v, want both true", g.ServiceOptionsKnown, g.Encrypted)
	}
	if g := byGroup[205]; g.ServiceOptionsKnown || g.Encrypted {
		t.Errorf("group voice update (0x02): ServiceOptionsKnown=%v Encrypted=%v, want both false: the message carries no service options", g.ServiceOptionsKnown, g.Encrypted)
	}
	if g := byGroup[206]; !g.ServiceOptionsKnown || g.Encrypted {
		t.Errorf("explicit update (0x03): ServiceOptionsKnown=%v Encrypted=%v, want true and false: it says the call is clear", g.ServiceOptionsKnown, g.Encrypted)
	}
}
