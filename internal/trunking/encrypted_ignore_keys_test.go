package trunking

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Under encrypted_calls mode ignore, HandleGrant lets a grant flagged
// encrypted through on a system the operator holds keys for, so that the
// voice channel can name the call's key first: the grant says that the call
// is encrypted, not with which key. startCall then ran the policy on the
// grant's own key id (none named) and ended the call in the same instant it
// started it, so a call the operator holds the key for was never recorded.

// pendingCallEnds returns the CallEnd events already queued on sub. Bus
// delivery is synchronous, so everything the engine published before the
// call is there.
func pendingCallEnds(t *testing.T, sub *events.Subscription) []CallEnd {
	t.Helper()
	var out []CallEnd
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindCallEnd {
				ce, ok := ev.Payload.(CallEnd)
				if !ok {
					t.Fatalf("CallEnd payload type = %T", ev.Payload)
				}
				out = append(out, ce)
			}
		default:
			return out
		}
	}
}

// TestEngineIgnoreWaitsForTheKeyOnAKeyedSystem: a grant flagged encrypted,
// naming no key, on a system with keys is followed until the voice channel
// names the key; the operator's key keeps it, another key ends it.
func TestEngineIgnoreWaitsForTheKeyOnAKeyedSystem(t *testing.T) {
	keys := map[string]map[uint16]bool{"X": {0x2B: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	// The operator's key.
	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})
	if ends := pendingCallEnds(t, sub); len(ends) != 0 {
		t.Fatalf("the call was ended as it started (reason %v), before its voice channel could name a key", ends[0].Reason)
	}
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("a call flagged encrypted on a system with keys must be followed until its key is named; %d active", len(actives))
	}
	dev := actives[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x2B})
	if n := len(e.ActiveCalls()); n != 1 {
		t.Fatalf("a call whose voice channel names a configured key must be kept; %d active", n)
	}
	e.endCall(e.ActiveCalls()[0], EndReasonNormal)
	pendingCallEnds(t, sub)

	// Another call, another key.
	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 200, FrequencyHz: 852_000_000, Encrypted: true})
	actives = e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("second call: %d active, want 1", len(actives))
	}
	e.handleCallEncryption(CallEncryption{DeviceSerial: actives[0].Device.Serial, AlgorithmID: 0x84, KeyID: 0x99})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a key the operator does not hold: ignore mode ends the call; active = %+v", got)
	}
	ends := pendingCallEnds(t, sub)
	if len(ends) != 1 || ends[0].Reason != EndReasonEncrypted {
		t.Fatalf("CallEnd events = %+v, want one with EndReasonEncrypted", ends)
	}
	if ends[0].Grant.KeyID != 0x99 {
		t.Errorf("CallEnd key id = 0x%04X, want 0x0099", ends[0].Grant.KeyID)
	}
}

// TestEngineIgnoreWaitsForTheKeyAfterASourceUpdate: the same for a call
// that the traffic channel shows to be encrypted (a P25 Phase 2 source
// update), which names no key either.
func TestEngineIgnoreWaitsForTheKeyAfterASourceUpdate(t *testing.T) {
	keys := map[string]map[uint16]bool{"X": {0x2B: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 555, Encrypted: true})
	if n := len(e.ActiveCalls()); n != 1 {
		t.Fatalf("an encrypted flag with no key named must not end the call on a system with keys; %d active", n)
	}
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x99})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a key the operator does not hold: ignore mode ends the call; active = %+v", got)
	}
}

// TestEngineIgnoreEndsAGrantThatNamesAnotherKey: a grant that names its key
// itself needs no wait. A key the operator does not hold ends the call at
// once, as before.
func TestEngineIgnoreEndsAGrantThatNamesAnotherKey(t *testing.T) {
	keys := map[string]map[uint16]bool{"DMR-EP": {0x2B: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()

	e.HandleGrant(Grant{System: "DMR-EP", Protocol: "dmr", GroupID: 7, FrequencyHz: 460_000_000, Encrypted: true, KeyID: 0x99})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a grant naming a key the operator does not hold must not be followed under ignore; active = %+v", got)
	}
}

// TestEngineIgnoreStillDropsAtTheGrantWithoutKeys: on a system with no keys
// nothing can be decrypted, and the flagged grant is not followed at all,
// even beside a system that has keys.
func TestEngineIgnoreStillDropsAtTheGrantWithoutKeys(t *testing.T) {
	keys := map[string]map[uint16]bool{"DMR-EP": {0x2B: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("ignore mode must not allocate a voice SDR to an encrypted grant on a system without keys; active = %+v", got)
	}
	if ends := pendingCallEnds(t, sub); len(ends) != 0 {
		t.Fatalf("the grant should be dropped before a call starts; CallEnd events = %+v", ends)
	}
}

// TestEngineMetadataOnAKeyedSystemStillArmsTheRelease: the metadata mode is
// unchanged by the ignore fix: a flagged grant with no key named is armed
// for release after the follow window.
func TestEngineMetadataOnAKeyedSystemStillArmsTheRelease(t *testing.T) {
	keys := map[string]map[uint16]bool{"X": {0x2B: true}}
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, keys)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})
	if n := len(e.ActiveCalls()); n != 1 {
		t.Fatalf("metadata mode follows the call first; %d active", n)
	}
	clock.t = clock.t.Add(2 * time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("metadata mode should release the call after its window; active = %+v", got)
	}
}
