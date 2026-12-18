package trunking

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// mkEncEngine builds an engine wired for encrypted-call-policy tests: a
// one-device pool, an injectable clock, a long call timeout (so the
// inactivity watchdog never interferes with what we're testing), and the
// supplied mode / follow window / configured keys. The mode + follow are
// applied per-system to the system names these tests drive grants for
// (the policy is per-system since issue #711's per-system refactor).
func mkEncEngine(t *testing.T, mode EncryptedMode, follow time.Duration, keys map[string]map[uint16]bool) (*Engine, *VoicePool, *events.Bus, *fakeClock) {
	t.Helper()
	bus := events.NewBus(16)
	pool, _ := mkPool(1)
	clock := &fakeClock{t: time.Unix(1000, 0)}
	modes := map[string]EncryptedMode{}
	follows := map[string]time.Duration{}
	for _, sys := range []string{"X", "DMR-EP"} {
		modes[sys] = mode
		if follow > 0 {
			follows[sys] = follow
		}
	}
	e, err := NewEngine(EngineOptions{
		Bus:              bus,
		VoicePool:        pool,
		Talkgroups:       NewTalkgroupDB(),
		CallTimeout:      time.Hour,
		Now:              clock.Now,
		EncryptedModes:   modes,
		EncryptedFollows: follows,
		ConfiguredKeys:   keys,
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, pool, bus, clock
}

func TestEngineIgnoreDropsEncryptedGrant(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})

	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("ignore mode must not allocate a voice SDR to an encrypted grant; active = %+v", got)
	}
}

func TestEngineIgnoreStillFollowsClearGrant(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})

	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("ignore mode must still follow clear calls; active = %+v", got)
	}
}

// TestEngineFollowHoldsEncryptedGrant is the backward-compatibility guard:
// the default mode keeps tying up a voice SDR for an encrypted call, with
// no metadata release armed.
func TestEngineFollowHoldsEncryptedGrant(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedFollow, time.Second, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})
	if len(e.ActiveCalls()) != 1 {
		t.Fatal("follow mode should bind the encrypted call")
	}
	clock.t = clock.t.Add(10 * time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("follow mode must hold the encrypted call; active = %+v", got)
	}
}

// TestEngineMetadataReleasesEncryptedGrantAfterWindow covers the grant-time
// path: a P25 Phase 2 grant that already signals encryption is followed,
// then released by the watchdog once the metadata window elapses.
func TestEngineMetadataReleasesEncryptedGrantAfterWindow(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000, Encrypted: true})
	if len(e.ActiveCalls()) != 1 {
		t.Fatal("metadata mode should follow the encrypted call briefly")
	}

	// Before the window: the watchdog must not release it yet.
	clock.t = clock.t.Add(500 * time.Millisecond)
	e.runWatchdog()
	if len(e.ActiveCalls()) != 1 {
		t.Fatal("metadata mode released the call before the follow window elapsed")
	}

	// After the window: released with EndReasonEncrypted.
	clock.t = clock.t.Add(time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("metadata mode should release after the window; active = %+v", got)
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonEncrypted {
		t.Errorf("CallEnd.Reason = %v, want EndReasonEncrypted", end.Reason)
	}
}

// TestEngineMetadataKeepsClearCall guards against arming a release on a
// clear call: a clear call under metadata mode must outlive the follow
// window (only the inactivity watchdog, set to an hour here, can end it).
func TestEngineMetadataKeepsClearCall(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	clock.t = clock.t.Add(10 * time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("metadata mode must not release a clear call; active = %+v", got)
	}
}

// TestEngineIgnoreEndsCallOnMidCallEncryption covers the common P25 case:
// the grant looks clear, a voice SDR binds, then the traffic channel
// reveals encryption — ignore mode must free the tuner immediately.
func TestEngineIgnoreEndsCallOnMidCallEncryption(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatal("clear-looking grant should bind")
	}
	dev := actives[0].Device.Serial

	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})

	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("ignore mode should free the tuner on mid-call encryption; active = %+v", got)
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonEncrypted {
		t.Errorf("CallEnd.Reason = %v, want EndReasonEncrypted", end.Reason)
	}
	// The CallEnd grant is what the call log, the API and the UI store. It
	// has to carry the encryption the sync revealed, or the row reads
	// end_reason=encrypted with encrypted=0 (issue #1475).
	if !end.Grant.Encrypted {
		t.Error("CallEnd.Grant.Encrypted = false on a call ended as encrypted")
	}
	if end.Grant.AlgorithmID != 0x84 || end.Grant.KeyID != 0x10 {
		t.Errorf("CallEnd.Grant alg/key = 0x%02X/0x%04X, want 0x84/0x0010",
			end.Grant.AlgorithmID, end.Grant.KeyID)
	}
}

// TestEngineMetadataEndsMidCallEncryptionAsEncrypted is the metadata-mode
// half of issue #1475: a clear-looking grant, an in-call encryption sync
// that arms the release, and a watchdog that ends the call as encrypted.
// That CallEnd has to say the call was encrypted too.
func TestEngineMetadataEndsMidCallEncryptionAsEncrypted(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})

	clock.t = clock.t.Add(2 * time.Second)
	e.runWatchdog()
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonEncrypted {
		t.Fatalf("CallEnd.Reason = %v, want EndReasonEncrypted", end.Reason)
	}
	if !end.Grant.Encrypted {
		t.Error("CallEnd.Grant.Encrypted = false on a call ended as encrypted")
	}
}

// TestEngineEncryptedEndSurvivesHandoff covers a second way to the same
// row. A grant that moves the call to another channel replaces the active
// call's grant with the control channel's, which knows nothing of what the
// traffic channel showed. In metadata mode the release armed by the sync
// then ends the call as encrypted. Whatever the grant says by then, a call
// ended as encrypted is an encrypted call.
func TestEngineEncryptedEndSurvivesHandoff(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, 5*time.Second, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})

	// The same talkgroup is granted another channel inside the follow window.
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 852_000_000})
	actives := e.ActiveCalls()
	if len(actives) != 1 || actives[0].Grant.FrequencyHz != 852_000_000 {
		t.Fatalf("the call should have followed the grant to 852 MHz; %d active", len(actives))
	}

	clock.t = clock.t.Add(10 * time.Second)
	e.runWatchdog()
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonEncrypted {
		t.Fatalf("CallEnd.Reason = %v, want EndReasonEncrypted", end.Reason)
	}
	if !end.Grant.Encrypted {
		t.Error("CallEnd.Grant.Encrypted = false on a call ended as encrypted")
	}
}

// TestEngineFollowMarksMidCallEncryption covers follow mode, where the
// policy leaves the call running: the active call the API and the TUI
// list has to show the encryption the sync revealed, and so does the
// CallEnd when the call ends in the ordinary way.
func TestEngineFollowMarksMidCallEncryption(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})

	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("follow mode must keep the call; active = %+v", actives)
	}
	if !actives[0].Grant.Encrypted {
		t.Error("active call's Grant.Encrypted = false after an encryption sync named ALGID 0x84")
	}

	if !e.EndCall(dev, EndReasonNormal) {
		t.Fatal("EndCall found no call to end")
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonNormal {
		t.Errorf("CallEnd.Reason = %v, want EndReasonNormal", end.Reason)
	}
	if !end.Grant.Encrypted {
		t.Error("CallEnd.Grant.Encrypted = false on a call whose encryption sync named ALGID 0x84")
	}
}

// TestEngineSyntheticCallMarksMidCallEncryption covers a scan-list call
// (a conventional P25, DMR or NXDN channel), which lives on the engine and
// not in the voice pool: its encryption surfaces the same way.
func TestEngineSyntheticCallMarksMidCallEncryption(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	const dev = "scanner-0"
	e.HandleSyntheticCall(Grant{System: "scanner", Protocol: "p25", GroupID: 1, FrequencyHz: 155_752_500}, dev)
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0xAA, KeyID: 0x01})

	var got *ActiveCall
	for _, ac := range e.ActiveCalls() {
		if ac.Device.Serial == dev {
			got = ac
		}
	}
	if got == nil {
		t.Fatal("synthetic call is gone after an encryption sync")
	}
	if !got.Grant.Encrypted {
		t.Error("synthetic call's Grant.Encrypted = false after an encryption sync named ALGID 0xAA")
	}

	if !e.EndSyntheticCall(dev, EndReasonNormal) {
		t.Fatal("EndSyntheticCall found no call to end")
	}
	if end := drainCallEnd(t, sub, 500*time.Millisecond); !end.Grant.Encrypted {
		t.Error("CallEnd.Grant.Encrypted = false on a synthetic call whose encryption sync named ALGID 0xAA")
	}
}

// TestEngineClearEncryptionSyncLeavesCallClear is the guard on the other
// side. A P25 Phase 2 traffic channel publishes its encryption sync for a
// clear call too, with ALGID 0x80 (unencrypted). That must neither mark
// the call encrypted nor end it.
func TestEngineClearEncryptionSyncLeavesCallClear(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: algorithmClear})

	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("a clear encryption sync ended the call; active = %+v", actives)
	}
	if actives[0].Grant.Encrypted {
		t.Error("a clear (0x80) encryption sync marked the call encrypted")
	}
	if !e.EndCall(dev, EndReasonNormal) {
		t.Fatal("EndCall found no call to end")
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonNormal || end.Grant.Encrypted {
		t.Errorf("CallEnd = reason %v, encrypted %v; want normal, clear", end.Reason, end.Grant.Encrypted)
	}
}

// TestEngineClearSyncAfterEncryptedKeepsCallEncrypted pins the merge rule:
// once a sync has named a cipher, a later clear sync on the same call (the
// next radio keys up in the clear) does not take the mark back. The call
// held encrypted traffic, and that is what the row has to say.
func TestEngineClearSyncAfterEncryptedKeepsCallEncrypted(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: algorithmClear})

	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("follow mode must keep the call; %d active", len(actives))
	}
	if !actives[0].Grant.Encrypted {
		t.Error("a later clear sync took back the call's encrypted mark")
	}
}

// TestEngineMetadataArmsOnMidCallSourceUpdate covers a Phase 2 compressed
// grant whose encryption only surfaces via a GROUP_VOICE_CHANNEL_USER PDU:
// metadata mode arms the release, and the watchdog reaps it after the
// window.
func TestEngineMetadataArmsOnMidCallSourceUpdate(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial

	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 555, Encrypted: true})

	clock.t = clock.t.Add(2 * time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("metadata mode should release after the window once encryption surfaces; active = %+v", got)
	}
}

// TestEngineExemptsDecryptableGrant covers the configured-key exemption: a
// call whose KeyID matches a configured encryption_keys entry is always
// followed, even under ignore mode.
func TestEngineExemptsDecryptableGrant(t *testing.T) {
	keys := map[string]map[uint16]bool{"DMR-EP": {0x2B: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()

	e.HandleGrant(Grant{System: "DMR-EP", Protocol: "dmr", GroupID: 7, FrequencyHz: 460_000_000, Encrypted: true, KeyID: 0x2B})

	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("a call with a configured key must be followed even under ignore; active = %+v", got)
	}
}

// TestEngineMetadataDisarmsWhenKeyDiscoveredMidCall covers the case where a
// call is armed for release (encryption known, KeyID not yet matched) and a
// later in-call encryption sync reveals a KeyID the operator holds a key
// for: the pending release is cancelled and the call is followed.
func TestEngineMetadataDisarmsWhenKeyDiscoveredMidCall(t *testing.T) {
	keys := map[string]map[uint16]bool{"DMR-EP": {0x2B: true}}
	e, pool, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Second, keys)
	defer bus.Close()

	// Bind a clear-looking call, then surface encryption with an unknown
	// KeyID — this arms the metadata release.
	e.HandleGrant(Grant{System: "DMR-EP", Protocol: "dmr", GroupID: 7, FrequencyHz: 460_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0xAA, KeyID: 0x99})
	if pool.EncryptedReleasesDue(clock.t.Add(2*time.Second)) == nil {
		t.Fatal("expected a release armed for the unknown-key encrypted call")
	}

	// A later sync reveals the operator's key ID — the release is cancelled.
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0xAA, KeyID: 0x2B})
	clock.t = clock.t.Add(2 * time.Second)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("discovering a configured key must cancel the release; active = %+v", got)
	}
}

// TestEngineMetadataReleasesOnTalkerAlias covers the alias short-circuit
// (issue #711 follow-up): a metadata-mode call armed for release is torn
// down immediately when the system's talker alias completes, well before
// the metadata_follow_ms window would have elapsed.
func TestEngineMetadataReleasesOnTalkerAlias(t *testing.T) {
	e, _, bus, clock := mkEncEngine(t, EncryptedMetadata, time.Hour, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	// A Phase 2 grant whose source surfaces mid-call, flagged encrypted —
	// this arms the metadata release with a long (1h) window.
	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 4242, Encrypted: true})

	// The alias completes for this system + source: release immediately,
	// without advancing the clock anywhere near the follow window.
	e.handleTalkerAlias(TalkerAlias{System: "X", Protocol: "p25-phase2", SourceID: 4242, Alias: "MEDIC 7"})

	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a completed talker alias should release the armed metadata call; active = %+v", got)
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if end.Reason != EndReasonEncrypted {
		t.Errorf("CallEnd.Reason = %v, want EndReasonEncrypted", end.Reason)
	}
	_ = clock
}

// TestEngineFollowIgnoresTalkerAlias guards the short-circuit's scope: a
// follow-mode call is never armed for release, so a completed alias must
// not tear it down.
func TestEngineFollowIgnoresTalkerAlias(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, time.Hour, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 4242, Encrypted: true})

	e.handleTalkerAlias(TalkerAlias{System: "X", Protocol: "p25-phase2", SourceID: 4242, Alias: "MEDIC 7"})

	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("follow mode must keep the call despite a completed alias; active = %+v", got)
	}
}

// TestEngineHandoffKeepsMidCallEncryption covers a followed call that moves
// to another channel after its voice channel showed it to be encrypted
// (issue #1475). The control channel's grant for the new channel says
// nothing about encryption, and a voice chain that has already reported an
// algorithm and key does not report the same pair again (the P25 Phase 2
// chain filters repeats). The call must still be listed, and end, as
// encrypted with the algorithm and key the sync named.
func TestEngineHandoffKeepsMidCallEncryption(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 852_000_000})
	actives := e.ActiveCalls()
	if len(actives) != 1 || actives[0].Grant.FrequencyHz != 852_000_000 {
		t.Fatalf("the call should have followed the grant to 852 MHz; %d active", len(actives))
	}
	g := actives[0].Grant
	if !g.Encrypted || g.AlgorithmID != 0x84 || g.KeyID != 0x10 {
		t.Errorf("after the handoff the active call reads encrypted=%v alg=0x%02X key=0x%04X, want true/0x84/0x0010",
			g.Encrypted, g.AlgorithmID, g.KeyID)
	}

	if !e.EndCall(dev, EndReasonNormal) {
		t.Fatal("EndCall found no call to end")
	}
	end := drainCallEnd(t, sub, 500*time.Millisecond)
	if !end.Grant.Encrypted || end.Grant.AlgorithmID != 0x84 || end.Grant.KeyID != 0x10 {
		t.Errorf("CallEnd reads encrypted=%v alg=0x%02X key=0x%04X, want true/0x84/0x0010",
			end.Grant.Encrypted, end.Grant.AlgorithmID, end.Grant.KeyID)
	}
}

// TestEngineHandoffKeepsDecryptableCallExempt covers the key id a handoff
// used to take away. The operator holds the key the sync named, so the
// call is exempt from mode ignore. After the call moved to another
// channel the engine no longer knew the key id, and the next in-call
// update that said "encrypted" ended a call the operator can decrypt.
func TestEngineHandoffKeepsDecryptableCallExempt(t *testing.T) {
	keys := map[string]map[uint16]bool{"X": {0x10: true}}
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, keys)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0xAA, KeyID: 0x10})
	if n := len(e.ActiveCalls()); n != 1 {
		t.Fatalf("a call with a configured key must be followed under ignore; %d active", n)
	}

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 852_000_000})
	// The traffic channel names the talker and repeats that the call is
	// encrypted; it does not repeat the key id.
	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 555, Encrypted: true})

	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("a handoff must not cost a decryptable call its exemption; %d active", len(actives))
	}
	if actives[0].Grant.KeyID != 0x10 {
		t.Errorf("key id after the handoff = 0x%04X, want 0x0010", actives[0].Grant.KeyID)
	}
}

// TestEngineHandoffGrantNamingAKeyWins is the guard for the other
// direction: a grant that names its own algorithm or key is the newer
// word, and what the earlier channel showed does not replace it.
func TestEngineHandoffGrantNamingAKeyWins(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "dmr", GroupID: 100, FrequencyHz: 460_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0xAA, KeyID: 0x10})

	e.HandleGrant(Grant{System: "X", Protocol: "dmr", GroupID: 100, FrequencyHz: 461_000_000, Encrypted: true, KeyID: 0x2B})
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("the call should have followed the grant; %d active", len(actives))
	}
	g := actives[0].Grant
	if !g.Encrypted || g.KeyID != 0x2B || g.AlgorithmID != 0 {
		t.Errorf("grant after the handoff reads encrypted=%v alg=0x%02X key=0x%04X, want true/0x00/0x002B",
			g.Encrypted, g.AlgorithmID, g.KeyID)
	}
}

// TestEngineHandoffLeavesClearCallClear: a handoff of a call nothing has
// shown to be encrypted stays clear.
func TestEngineHandoffLeavesClearCallClear(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 852_000_000})
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("the call should have followed the grant; %d active", len(actives))
	}
	if g := actives[0].Grant; g.Encrypted || g.AlgorithmID != 0 || g.KeyID != 0 {
		t.Errorf("a clear call reads encrypted=%v alg=0x%02X key=0x%04X after a handoff", g.Encrypted, g.AlgorithmID, g.KeyID)
	}
}

// TestEngineHandoffDoesNotCarryClearIntoEncryptedGrant: the voice channel
// said clear (a P25 Phase 2 channel sends ALGID 0x80 for a clear call),
// then the call is granted another channel by a grant that says it is
// encrypted. The call is encrypted with an algorithm not yet known, not
// "encrypted with the clear algorithm".
func TestEngineHandoffDoesNotCarryClearIntoEncryptedGrant(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: algorithmClear})

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 852_000_000, Encrypted: true})
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("the call should have followed the grant; %d active", len(actives))
	}
	if g := actives[0].Grant; !g.Encrypted || g.AlgorithmID != 0 {
		t.Errorf("grant after the handoff reads encrypted=%v alg=0x%02X, want true/0x00", g.Encrypted, g.AlgorithmID)
	}
}

// TestEngineHandoffKeepsClearAlgorithm: a clear call that changes channel
// keeps the clear algorithm its voice channel reported.
func TestEngineHandoffKeepsClearAlgorithm(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedFollow, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 851_000_000})
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: algorithmClear})

	e.HandleGrant(Grant{System: "X", Protocol: "p25-phase2", GroupID: 100, FrequencyHz: 852_000_000})
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatalf("the call should have followed the grant; %d active", len(actives))
	}
	if g := actives[0].Grant; g.Encrypted || g.AlgorithmID != algorithmClear {
		t.Errorf("grant after the handoff reads encrypted=%v alg=0x%02X, want false/0x80", g.Encrypted, g.AlgorithmID)
	}
}

// TestEngineSyncThatMarksEncryptedIsNotARepeat: the engine republishes
// and applies the encrypted-call policy only when a sync changes the
// call's state. A sync that names the algorithm and key the grant already
// carries, but raises its encrypted mark, is a change: under ignore the
// call ends, as it does for any other sync that shows encryption.
func TestEngineSyncThatMarksEncryptedIsNotARepeat(t *testing.T) {
	e, _, bus, _ := mkEncEngine(t, EncryptedIgnore, 0, nil)
	defer bus.Close()

	e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000, AlgorithmID: 0xAA, KeyID: 1})
	calls := e.ActiveCalls()
	if len(calls) != 1 {
		t.Fatalf("the grant does not say encrypted, so it is followed; active = %+v", calls)
	}
	e.handleCallEncryption(CallEncryption{DeviceSerial: calls[0].Device.Serial, AlgorithmID: 0xAA, KeyID: 1})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a sync that shows the call encrypted must end it under ignore; active = %+v", got)
	}
}
