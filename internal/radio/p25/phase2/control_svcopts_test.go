package phase2

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// TestControlChannelSaysWhichGrantsCarryServiceOptions pins
// Grant.ServiceOptionsKnown per MAC grant message (issue #1475). The group
// grant (0x40) and the explicit grant update (0xC3) carry a SVC_OPTIONS
// octet; the implicit grant update (0x42) does not, and the unit-to-unit
// grant is published without its own. For those, Encrypted == false is not
// a statement that the call is clear.
func TestControlChannelSaysWhichGrantsCarryServiceOptions(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := New(Options{Bus: bus, SystemName: "p2", FrequencyHz: 851_000_000})

	// 0x40: service options | channel | group | source.
	cc.Ingest(macMessage(t, 9, 0x40, macField{8, 8, 0x40},
		macField{16, 4, 0x1}, macField{20, 12, 0x005}, macField{32, 16, 0x0101}, macField{48, 24, 0x000123}))
	// 0x42: channel A | group A | channel B | group B (the same call twice).
	cc.Ingest(macMessage(t, 9, 0x42,
		macField{8, 4, 0x1}, macField{12, 12, 0x006}, macField{24, 16, 0x0202},
		macField{40, 4, 0x1}, macField{44, 12, 0x006}, macField{56, 16, 0x0202}))
	// 0xC3: service options | transmit channel | receive channel | group.
	cc.Ingest(macMessage(t, 8, 0xC3, macField{8, 8, 0x00},
		macField{16, 4, 0x1}, macField{20, 12, 0x007}, macField{32, 4, 0x1}, macField{36, 12, 0x107},
		macField{48, 16, 0x0303}))
	// 0x44: channel | target | source.
	cc.Ingest(macMessage(t, 9, 0x44, macField{8, 4, 0x1}, macField{12, 12, 0x008},
		macField{24, 24, 0xABCDEF}, macField{48, 24, 0x123456}))

	want := map[uint32]struct {
		known, encrypted bool
		what             string
	}{
		0x0101:   {true, true, "group grant (0x40)"},
		0x0202:   {false, false, "implicit grant update (0x42)"},
		0x0303:   {true, false, "explicit grant update (0xC3)"},
		0xABCDEF: {false, false, "unit-to-unit grant (0x44)"},
	}
	grants := countGrants(sub)
	if len(grants) != len(want) {
		t.Fatalf("%d grants published, want %d", len(grants), len(want))
	}
	for _, g := range grants {
		w, ok := want[g.GroupID]
		if !ok {
			t.Errorf("unexpected grant %+v", g)
			continue
		}
		if g.ServiceOptionsKnown != w.known || g.Encrypted != w.encrypted {
			t.Errorf("%s: ServiceOptionsKnown=%v Encrypted=%v, want %v and %v",
				w.what, g.ServiceOptionsKnown, g.Encrypted, w.known, w.encrypted)
		}
	}
}
