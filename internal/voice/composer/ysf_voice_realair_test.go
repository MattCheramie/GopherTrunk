package composer

import (
	"context"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The first real System Fusion transmission (issue #1261: a handheld in DN
// mode, 1.2 s from its keyup, the radio's preamble, header and six V/D mode 2
// frames) through the scan-list voice chain records its voice. The chain
// recorded nothing from it: the YSF receiver had no symbol AGC, and its fixed
// slicer read every inner symbol of this radio as an outer one.
func TestComposerYSFRecordsRealAirDNKeyup(t *testing.T) {
	iq := readCS16Fixture(t, "../../radio/ysf/receiver/testdata/ysf_issue1261_dn_keyup_448900k_48k.cs16")
	const sampleRate = 48_000.0

	src := newFakeSource()
	sink := &recordingSink{}
	bus := events.NewBus(64)
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"CONV-1": src}},
		Sink:          sink,
		Engine:        &fakeEngine{},
		IQSampleRate:  uint32(sampleRate),
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()

	bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: trunking.CallStart{
			Grant: trunking.Grant{
				System: "scanner", Protocol: "ysf", Conventional: true,
				GroupID: 0x80000004, GroupLabel: "C4FM DN", FrequencyHz: 448_900_000,
			},
			DeviceSerial: "CONV-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)

	// Six V/D mode 2 frames of five AMBE+2 frames each follow the header;
	// the last is cut by the end of the slice.
	const want = 25
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && len(sink.rawFrames("CONV-1")) < want {
		time.Sleep(20 * time.Millisecond)
	}
	if got := len(sink.rawFrames("CONV-1")); got < want {
		t.Fatalf("recorded %d AMBE+2 frames from the real-air keyup, want >= %d", got, want)
	}
}
