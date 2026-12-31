package tetra

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The channel allocation's "timeslot assigned" element, as EN 300 392-2
// V3.8.1 gives it. Table 21.87: 0000 "Go to appropriate common control
// channel", 0001 "Timeslot number 4", 0010 to 1110 "Timeslot bit map", 1111
// "All four timeslots". Clause 23.5.4.2.1: "'timeslot assigned' = 1000, i.e.
// allocation of timeslot 1". So the first bit sent is timeslot 1 and the
// last is timeslot 4. The values below are written out from that text; none
// comes from the code under test.
const (
	assignTS1  = 0b1000
	assignTS2  = 0b0100
	assignTS3  = 0b0010
	assignTS4  = 0b0001
	assignNone = 0b0000
)

// grantFor decodes one MAC-RESOURCE whose channel allocation carries the
// given "timeslot assigned" bits and returns the grants it published.
func grantFor(t *testing.T, gssi uint32, carrier uint16, assigned uint8) []trunking.Grant {
	t.Helper()
	bus := events.NewBus(16)
	t.Cleanup(bus.Close)
	sub := bus.Subscribe()
	t.Cleanup(sub.Close)
	cc := New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000})
	cc.ingestMAC(macResourceGrant(gssi, carrier, assigned, cmceSetupTMSDU(0x1234)))
	return collectGrants(sub)
}

// TestGrantTimeslotFollowsTheBitMap: a grant names the timeslot its channel
// allocation assigns. The element was read as a number (its low two bits,
// plus one), which is right for timeslots 1 and 3 only: timeslot 2 (0100)
// was published as timeslot 1 and timeslot 4 (0001) as timeslot 2.
func TestGrantTimeslotFollowsTheBitMap(t *testing.T) {
	for _, tc := range []struct {
		name     string
		assigned uint8
		want     uint8
	}{
		{"1000 is timeslot 1 (23.5.4.2.1)", assignTS1, 1},
		{"0100 is timeslot 2", assignTS2, 2},
		{"0010 is timeslot 3", assignTS3, 3},
		{"0001 is timeslot 4 (Table 21.87)", assignTS4, 4},
		// A channel of several timeslots is named by its first.
		{"1100, timeslots 1 and 2", assignTS1 | assignTS2, 1},
		{"0110, timeslots 2 and 3", assignTS2 | assignTS3, 2},
		{"0011, timeslots 3 and 4", assignTS3 | assignTS4, 3},
		{"1111, all four timeslots (Table 21.87)", 0b1111, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants := grantFor(t, 0x0F5670, 2716, tc.assigned)
			if len(grants) != 1 {
				t.Fatalf("published %d grants, want 1: %+v", len(grants), grants)
			}
			if got := grants[0].Timeslot; got != tc.want {
				t.Errorf("timeslot assigned %04b published as timeslot %d, want %d", tc.assigned, got, tc.want)
			}
		})
	}
}

// TestGrantsOnTimeslots1And2AreToldApart: two calls on timeslots 1 and 2 of
// one carrier are two channels. Read as a number, 1000 and 0100 both gave
// timeslot 1, and the engine takes a second grant on an active call's
// (frequency, timeslot) for a repeat of that call.
func TestGrantsOnTimeslots1And2AreToldApart(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	cc := New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000})

	cc.ingestMAC(macResourceGrant(0x0F0001, 2717, assignTS1, cmceSetupTMSDU(0x1111)))
	cc.ingestMAC(macResourceGrant(0x0F0002, 2717, assignTS2, cmceSetupTMSDU(0x2222)))

	grants := collectGrants(sub)
	if len(grants) != 2 {
		t.Fatalf("published %d grants, want 2: %+v", len(grants), grants)
	}
	a, b := grants[0], grants[1]
	if a.ChannelNum != b.ChannelNum {
		t.Fatalf("the two grants are on carriers %d and %d, want one carrier", a.ChannelNum, b.ChannelNum)
	}
	if a.Timeslot != 1 || b.Timeslot != 2 {
		t.Errorf("grants on timeslots 1 and 2 published as timeslots %d and %d", a.Timeslot, b.Timeslot)
	}
}

// TestGoToControlChannelAllocationIsNoGrant: "timeslot assigned" 0000 assigns
// no channel. It sends the radio back to its common control channel
// (23.5.4.3.2), which is how a call ends for it, so it starts no call here
// whatever the TM-SDU beside it says. It was published as a grant on
// timeslot 1 of the allocation's carrier.
func TestGoToControlChannelAllocationIsNoGrant(t *testing.T) {
	bus := events.NewBus(16)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	// Debug logging turns the decode counters on.
	debug := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cc := New(Options{Bus: bus, Log: debug, SystemName: "Sys", FrequencyHz: 467_913_000})

	cc.ingestMAC(macResourceGrant(0x0F5670, 2716, assignNone, cmceSetupTMSDU(0x1234)))

	if grants := collectGrants(sub); len(grants) != 0 {
		t.Errorf("published %d grant(s) for a return to the control channel: %+v", len(grants), grants)
	}
	if st := cc.DrainStats(); st.ChanAllocToControl != 1 {
		t.Errorf("ChanAllocToControl = %d, want 1", st.ChanAllocToControl)
	}

	// The same radio's next real allocation is a grant as usual.
	cc.ingestMAC(macResourceGrant(0x0F5670, 2716, assignTS4, cmceSetupTMSDU(0x1235)))
	grants := collectGrants(sub)
	if len(grants) != 1 || grants[0].Timeslot != 4 {
		t.Errorf("after the return, a timeslot 4 allocation published %+v, want one grant on timeslot 4", grants)
	}
}
