package trunking

import (
	"testing"
	"time"
)

// TestEngineHandoffKeepsTalker covers a call that moves to another channel
// after the engine learned who is talking. The control channel's grant for
// the new channel often names no radio (the P25 update forms carry no
// source), and the pool used to replace the call's grant wholesale, so the
// talker went back to 0: the active-call view lost the radio, and so did the
// call's History row, which takes its source from the grant at the call's
// end. A grant that names no radio says nothing about the talker; one that
// names a radio is the newer word.
func TestEngineHandoffKeepsTalker(t *testing.T) {
	cases := []struct {
		name        string
		firstSrc    uint32 // source on the grant that starts the call
		inCallSrc   uint32 // source the voice channel reports (0 = none)
		handoffSrc  uint32 // source on the grant for the new channel
		wantSrc     uint32
		inCallEmerg bool
		wantEmerg   bool
	}{
		{name: "learned in call, handoff names none", inCallSrc: 555, wantSrc: 555},
		{name: "from the first grant, handoff names none", firstSrc: 777, wantSrc: 777},
		{name: "handoff names a new radio", firstSrc: 777, inCallSrc: 555, handoffSrc: 888, wantSrc: 888},
		{name: "emergency learned in call survives", inCallSrc: 555, inCallEmerg: true, wantSrc: 555, wantEmerg: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
			defer bus.Close()
			sub := bus.Subscribe()
			defer sub.Close()

			e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100,
				SourceID: tc.firstSrc, FrequencyHz: 851_000_000})
			actives := e.ActiveCalls()
			if len(actives) != 1 {
				t.Fatalf("%d active calls after the first grant, want 1", len(actives))
			}
			dev := actives[0].Device.Serial
			if tc.inCallSrc != 0 || tc.inCallEmerg {
				e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev,
					SourceID: tc.inCallSrc, Emergency: tc.inCallEmerg})
			}

			e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100,
				SourceID: tc.handoffSrc, FrequencyHz: 852_000_000})
			actives = e.ActiveCalls()
			if len(actives) != 1 || actives[0].Grant.FrequencyHz != 852_000_000 {
				t.Fatalf("the call should have followed the grant to 852 MHz; %d active", len(actives))
			}
			g := actives[0].Grant
			if g.SourceID != tc.wantSrc {
				t.Errorf("after the handoff the active call's source = %d, want %d", g.SourceID, tc.wantSrc)
			}
			if g.Emergency != tc.wantEmerg {
				t.Errorf("after the handoff emergency = %v, want %v", g.Emergency, tc.wantEmerg)
			}

			if !e.EndCall(dev, EndReasonNormal) {
				t.Fatal("EndCall found no call to end")
			}
			end := drainCallEnd(t, sub, 500*time.Millisecond)
			if end.Grant.SourceID != tc.wantSrc {
				t.Errorf("CallEnd source = %d, want %d", end.Grant.SourceID, tc.wantSrc)
			}
		})
	}
}
