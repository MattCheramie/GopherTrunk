package trunking

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Issue #1475: a P25 control channel repeats a call's grant for as long as
// the call is up, mostly in the update form, which carries no service
// options. The engine kept no record of a call it had ended as encrypted,
// so every repeat started the transmission again as a new call.

const (
	memTG   = 7507
	memFreq = 851_000_000
)

// mkMemEngine is mkEncEngine with a per-system recheck window (0 = the
// engine's default).
func mkMemEngine(t *testing.T, mode EncryptedMode, follow, recheck time.Duration, keys map[string]map[uint16]bool) (*Engine, *events.Bus, *fakeClock) {
	t.Helper()
	bus := events.NewBus(16)
	pool, _ := mkPool(1)
	clock := &fakeClock{t: time.Unix(1000, 0)}
	opts := EngineOptions{
		Bus:            bus,
		VoicePool:      pool,
		Talkgroups:     NewTalkgroupDB(),
		CallTimeout:    time.Hour,
		Now:            clock.Now,
		EncryptedModes: map[string]EncryptedMode{"X": mode, "Y": mode},
		ConfiguredKeys: keys,
	}
	if follow > 0 {
		opts.EncryptedFollows = map[string]time.Duration{"X": follow, "Y": follow}
	}
	if recheck != 0 {
		opts.EncryptedRechecks = map[string]time.Duration{"X": recheck, "Y": recheck}
	}
	e, err := NewEngine(opts)
	if err != nil {
		t.Fatal(err)
	}
	return e, bus, clock
}

// updateGrant is the P25 grant update form (opcode 0x02): a channel and a
// talkgroup, no service options, no source radio.
func updateGrant() Grant {
	return Grant{System: "X", Protocol: "p25", GroupID: memTG, FrequencyHz: memFreq}
}

// fullGrant is a grant in a form that carries service options and names
// the radio (opcode 0x00).
func fullGrant(src uint32, encrypted bool) Grant {
	g := updateGrant()
	g.SourceID = src
	g.Encrypted = encrypted
	g.ServiceOptionsKnown = true
	return g
}

// followed reports whether the engine is following a call, and, when it
// is, plays the voice channel's encryption sync for it (an algorithm that
// is not clear, a key the operator does not hold).
func followedThenSync(t *testing.T, e *Engine) bool {
	t.Helper()
	actives := e.ActiveCalls()
	if len(actives) == 0 {
		return false
	}
	e.handleCallEncryption(CallEncryption{DeviceSerial: actives[0].Device.Serial, AlgorithmID: 0x84, KeyID: 0x10})
	return true
}

// TestEngineIgnoreFollowsAnEncryptedTransmissionOncePerRecheck is the
// case from the issue: one encrypted transmission, ten seconds long, its
// grant repeated once a second in the update form. The engine used to
// start ten calls. It now starts one, and one more each time the recheck
// window (4 s by default) runs out.
func TestEngineIgnoreFollowsAnEncryptedTransmissionOncePerRecheck(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()
	start := clock.t

	var startedAt []time.Duration
	for sec := 0; sec < 10; sec++ {
		clock.t = start.Add(time.Duration(sec) * time.Second)
		e.HandleGrant(updateGrant())
		// The sync is in the second voice frame, about 0.4 s in.
		clock.t = clock.t.Add(400 * time.Millisecond)
		if followedThenSync(t, e) {
			startedAt = append(startedAt, time.Duration(sec)*time.Second)
		}
		if got := e.ActiveCalls(); len(got) != 0 {
			t.Fatalf("second %d: ignore mode must free the tuner at the sync; active = %+v", sec, got)
		}
	}
	// Found encrypted at 0.4 s, remembered until 4.4 s: the grants at
	// 1..4 s are skipped and the one at 5 s is followed, found encrypted
	// at 5.4 s, remembered until 9.4 s.
	want := []time.Duration{0, 5 * time.Second}
	if len(startedAt) != len(want) {
		t.Fatalf("calls started at %v, want %v: the control channel's repeats of an encrypted call's grant must not each start a call", startedAt, want)
	}
	for i := range want {
		if startedAt[i] != want[i] {
			t.Fatalf("calls started at %v, want %v", startedAt, want)
		}
	}
}

// TestEngineIgnoreRemembersAGrantItDropped covers the other way in: the
// full grant says the call is encrypted, so ignore mode never follows it.
// The update-form repeats that come after it look clear, and used to be
// followed.
func TestEngineIgnoreRemembersAGrantItDropped(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()

	e.HandleGrant(fullGrant(1001, true))
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a grant flagged encrypted must not be followed in ignore mode; active = %+v", got)
	}
	for i := 0; i < 3; i++ {
		clock.t = clock.t.Add(time.Second)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 0 {
			t.Fatalf("repeat %d of a grant the control channel flagged encrypted was followed; active = %+v", i+1, got)
		}
	}
	// A control channel that keeps saying "encrypted" keeps the memory
	// alive: no look at the channel is needed while it does.
	clock.t = clock.t.Add(time.Second) // 4 s after the first grant
	e.HandleGrant(fullGrant(1001, true))
	clock.t = clock.t.Add(2 * time.Second)
	e.HandleGrant(updateGrant())
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("an update 2 s after the control channel last said the call is encrypted was followed; active = %+v", got)
	}
}

// TestEngineEncryptedMemoryRunsOut pins that the skipped repeats do not
// extend the memory: a transmission is looked at again one window after
// it was found encrypted, however often its grant repeats. That look is
// what picks up a clear reply nothing announced.
func TestEngineEncryptedMemoryRunsOut(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()

	e.HandleGrant(updateGrant())
	if !followedThenSync(t, e) {
		t.Fatal("the first grant should be followed")
	}
	for i := 0; i < 39; i++ { // every 100 ms up to 3.9 s
		clock.t = clock.t.Add(100 * time.Millisecond)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 0 {
			t.Fatalf("repeat at %d ms was followed; active = %+v", (i+1)*100, got)
		}
	}
	clock.t = clock.t.Add(100 * time.Millisecond) // 4.0 s: the window is over
	e.HandleGrant(updateGrant())
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("the grant after the recheck window must be followed again")
	}
}

// TestEngineEncryptedMemoryFollowsAnotherRadio: a grant that names a
// different radio is a different transmission, and is followed at once.
// That is how a clear reply inside an encrypted conversation is heard.
func TestEngineEncryptedMemoryFollowsAnotherRadio(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()

	e.HandleGrant(fullGrant(1001, true)) // dropped, remembered with its radio
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(updateGrant())
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("the update form names no radio and must count as a repeat; active = %+v", got)
	}
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(fullGrant(2002, false))
	got := e.ActiveCalls()
	if len(got) != 1 {
		t.Fatal("a clear grant from another radio, 2 s after an encrypted transmission, must be followed")
	}
	if got[0].Grant.SourceID != 2002 {
		t.Errorf("followed call's source = %d, want 2002", got[0].Grant.SourceID)
	}
}

// TestEngineEncryptedMemoryLearnsTheRadioFromTheVoiceChannel: the call was
// started from an update (no radio named) and the voice channel named the
// radio before the sync ended it. A later grant from that radio is the
// same transmission; one from another radio is not.
func TestEngineEncryptedMemoryLearnsTheRadioFromTheVoiceChannel(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedMetadata, time.Second, 0, nil)
	defer bus.Close()

	e.HandleGrant(updateGrant())
	dev := e.ActiveCalls()[0].Device.Serial
	e.handleCallSourceUpdate(CallSourceUpdate{DeviceSerial: dev, SourceID: 1001})
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x10})
	clock.t = clock.t.Add(1100 * time.Millisecond)
	e.runWatchdog() // the metadata window is over: released as encrypted
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("metadata mode should have released the call; active = %+v", got)
	}

	// The same radio, flagged encrypted (metadata mode follows such a
	// grant; ignore mode would drop it on the flag alone).
	e.HandleGrant(fullGrant(1001, true))
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a repeat of the same radio's encrypted transmission was followed for another window; active = %+v", got)
	}
	e.HandleGrant(fullGrant(2002, true))
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("another radio's transmission must be followed (metadata mode collects its metadata)")
	}
}

// TestEngineEncryptedMemoryBelievesAClearGrantOnce: a grant that says
// "clear" in a form that carries service options is believed, and
// followed. If the voice channel then shows encryption, the control
// channel was wrong about this transmission, and the same statement is
// not believed again inside the window. Without that a system whose
// service options do not show encryption would start a call per repeat.
func TestEngineEncryptedMemoryBelievesAClearGrantOnce(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()

	e.HandleGrant(updateGrant())
	if !followedThenSync(t, e) {
		t.Fatal("the first grant should be followed")
	}

	clock.t = clock.t.Add(500 * time.Millisecond)
	e.HandleGrant(fullGrant(1001, false))
	if !followedThenSync(t, e) {
		t.Fatal("a grant that says the call is clear must be followed: nothing has shown that statement to be wrong yet")
	}

	for i := 0; i < 3; i++ {
		clock.t = clock.t.Add(500 * time.Millisecond)
		e.HandleGrant(fullGrant(1001, false))
		if got := e.ActiveCalls(); len(got) != 0 {
			t.Fatalf("repeat %d: the control channel said \"clear\" about a transmission the voice channel showed to be encrypted, and was believed again; active = %+v", i+1, got)
		}
	}
	// A grant that names no radio cannot be told from that transmission.
	g := fullGrant(0, false)
	e.HandleGrant(g)
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a \"clear\" grant naming no radio was believed after the same statement proved wrong; active = %+v", got)
	}
	// Another radio is another transmission.
	e.HandleGrant(fullGrant(2002, false))
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("another radio's clear grant must still be followed")
	}
}

// TestEngineEncryptedMemoryIsPerChannel: the memory is about one
// transmission on one channel. Another talkgroup, another system, another
// frequency and another timeslot are not it.
func TestEngineEncryptedMemoryIsPerChannel(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Grant)
	}{
		{"another talkgroup", func(g *Grant) { g.GroupID = memTG + 1 }},
		{"another system", func(g *Grant) { g.System = "Y" }},
		{"another frequency", func(g *Grant) { g.FrequencyHz = memFreq + 25_000 }},
		{"another timeslot", func(g *Grant) { g.Protocol = "p25-phase2"; g.Timeslot = 2 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
			defer bus.Close()

			first := updateGrant()
			first.Protocol = "p25-phase2"
			first.Timeslot = 1
			e.HandleGrant(first)
			if !followedThenSync(t, e) {
				t.Fatal("the first grant should be followed")
			}
			clock.t = clock.t.Add(time.Second)
			e.HandleGrant(first)
			if got := e.ActiveCalls(); len(got) != 0 {
				t.Fatalf("the repeat itself must not be followed; active = %+v", got)
			}

			other := first
			tc.edit(&other)
			e.HandleGrant(other)
			if got := e.ActiveCalls(); len(got) != 1 {
				t.Fatalf("a grant for %s was held back by the memory of a different call", tc.name)
			}
		})
	}
}

// TestEngineEncryptedMemoryLetsAnEmergencyGrantThrough: emergency grants
// bypass the encrypted-call policy at grant time, as they bypass lockout
// and the scan list. The memory keeps to that.
func TestEngineEncryptedMemoryLetsAnEmergencyGrantThrough(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedMetadata, time.Second, 0, nil)
	defer bus.Close()

	e.HandleGrant(updateGrant())
	if !followedThenSync(t, e) {
		t.Fatal("the first grant should be followed")
	}
	clock.t = clock.t.Add(1100 * time.Millisecond)
	e.runWatchdog()
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("metadata mode should have released the call; active = %+v", got)
	}

	g := fullGrant(1001, true)
	g.Emergency = true
	e.HandleGrant(g)
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("an emergency grant must be followed whatever is remembered")
	}
}

// TestEngineMetadataDoesNotFollowWindowAfterWindow: metadata mode releases
// an encrypted call after its window so the voice SDR is free. The repeats
// used to start the next window at once, which held the SDR for nearly the
// whole transmission.
func TestEngineMetadataDoesNotFollowWindowAfterWindow(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedMetadata, time.Second, 0, nil)
	defer bus.Close()
	start := clock.t

	// One 12 s transmission, its grant repeated every 250 ms; the sync
	// arrives 400 ms into each call that is followed.
	bound := time.Duration(0)
	var boundSince time.Time
	calls := 0
	syncDue := time.Time{}
	for ms := 0; ms < 12_000; ms += 50 {
		clock.t = start.Add(time.Duration(ms) * time.Millisecond)
		if ms%250 == 0 {
			was := len(e.ActiveCalls())
			e.HandleGrant(updateGrant())
			if was == 0 && len(e.ActiveCalls()) == 1 {
				calls++
				boundSince = clock.t
				syncDue = clock.t.Add(400 * time.Millisecond)
			}
		}
		if !syncDue.IsZero() && !clock.t.Before(syncDue) {
			followedThenSync(t, e)
			syncDue = time.Time{}
		}
		was := len(e.ActiveCalls())
		e.runWatchdog()
		if was == 1 && len(e.ActiveCalls()) == 0 {
			bound += clock.t.Sub(boundSince)
		}
	}
	if len(e.ActiveCalls()) == 1 { // a call still up when the transmission ends
		bound += clock.t.Sub(boundSince)
	}
	t.Logf("calls started = %d, voice SDR bound for %v of 12 s", calls, bound)
	// Each followed call lasts 0.4 s + the 1 s window, then 4 s pass
	// before the next: calls at 0, 5.5 and 11 s.
	if calls != 3 {
		t.Errorf("calls started = %d, want 3 (one per recheck)", calls)
	}
	if bound > 4*time.Second {
		t.Errorf("voice SDR bound for %v of a 12 s encrypted transmission, want under 4 s: metadata mode exists to free it", bound)
	}
}

// TestEngineEncryptedRecheckIsConfigurable: the window is the system's
// encrypted_calls.recheck_ms, and a negative value turns the memory off.
func TestEngineEncryptedRecheckIsConfigurable(t *testing.T) {
	t.Run("longer window", func(t *testing.T) {
		e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 10*time.Second, nil)
		defer bus.Close()
		e.HandleGrant(updateGrant())
		if !followedThenSync(t, e) {
			t.Fatal("the first grant should be followed")
		}
		clock.t = clock.t.Add(9 * time.Second)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 0 {
			t.Fatalf("a repeat 9 s into a 10 s window was followed; active = %+v", got)
		}
		clock.t = clock.t.Add(time.Second)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 1 {
			t.Fatal("the grant after the 10 s window must be followed")
		}
	})
	t.Run("off", func(t *testing.T) {
		e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, -time.Millisecond, nil)
		defer bus.Close()
		e.HandleGrant(updateGrant())
		if !followedThenSync(t, e) {
			t.Fatal("the first grant should be followed")
		}
		clock.t = clock.t.Add(time.Second)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 1 {
			t.Fatal("with the memory off every repeat is followed, as before")
		}
	})
}

// TestEngineEncryptedMemoryIsP25Only: a protocol that grants once per
// transmission must not be held back, or a radio's next over inside the
// window would never be looked at.
func TestEngineEncryptedMemoryIsP25Only(t *testing.T) {
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
	defer bus.Close()

	g := Grant{System: "X", Protocol: "dmr", GroupID: memTG, FrequencyHz: 460_000_000, SourceID: 1001}
	e.HandleGrant(g)
	if !followedThenSync(t, e) {
		t.Fatal("the first grant should be followed")
	}
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(g)
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("a DMR grant 1 s after an encrypted over must still be followed")
	}
}

// TestEngineClearCallLeavesNoMemory: only a call the encrypted-call policy
// ended is remembered. A clear call that ended, and an encrypted call that
// follow mode kept to its end, leave the next grant alone.
func TestEngineClearCallLeavesNoMemory(t *testing.T) {
	t.Run("clear call", func(t *testing.T) {
		e, bus, _ := mkMemEngine(t, EncryptedIgnore, 0, 0, nil)
		defer bus.Close()
		e.HandleGrant(updateGrant())
		dev := e.ActiveCalls()[0].Device.Serial
		e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: algorithmClear})
		e.endCall(e.ActiveCalls()[0], EndReasonNormal)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 1 {
			t.Fatal("the grant after a clear call must be followed")
		}
	})
	t.Run("follow mode", func(t *testing.T) {
		e, bus, _ := mkMemEngine(t, EncryptedFollow, 0, 0, nil)
		defer bus.Close()
		e.HandleGrant(updateGrant())
		if !followedThenSync(t, e) {
			t.Fatal("the first grant should be followed")
		}
		if got := e.ActiveCalls(); len(got) != 1 {
			t.Fatal("follow mode keeps an encrypted call")
		}
		e.endCall(e.ActiveCalls()[0], EndReasonNormal)
		e.HandleGrant(updateGrant())
		if got := e.ActiveCalls(); len(got) != 1 {
			t.Fatal("follow mode must follow the next grant too")
		}
	})
}

// TestEngineEncryptedMemoryWaitsForTheKeyOnAKeyedSystem: on a system the
// operator holds keys for, a call flagged encrypted is not ended on the
// grant's flag alone, and so not remembered. The engine does not know yet
// which key the call uses, and skipping its repeats could skip a call the
// operator can decrypt. Once the voice channel has named a key the
// operator does not hold, the transmission is ended and remembered like
// any other.
func TestEngineEncryptedMemoryWaitsForTheKeyOnAKeyedSystem(t *testing.T) {
	keys := map[string]map[uint16]bool{"X": {0x2B: true}}
	e, bus, clock := mkMemEngine(t, EncryptedIgnore, 0, 0, keys)
	defer bus.Close()

	// Flagged, no key named: followed until the voice channel names the key
	// (it used to be started and ended on the flag in the same instant).
	e.HandleGrant(fullGrant(1001, true))
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatalf("a call flagged encrypted on a system with keys must wait for its key; active = %+v", got)
	}
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(updateGrant())
	actives := e.ActiveCalls()
	if len(actives) != 1 {
		t.Fatal("the repeat must keep the call: it may use the key the operator holds")
	}
	dev := actives[0].Device.Serial

	// The voice channel names the operator's key: the call is kept.
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x2B})
	if got := e.ActiveCalls(); len(got) != 1 {
		t.Fatal("a call with a configured key must be followed")
	}
	e.endCall(e.ActiveCalls()[0], EndReasonNormal)

	// Another transmission, another key: ended, and now remembered.
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(updateGrant())
	dev = e.ActiveCalls()[0].Device.Serial
	e.handleCallEncryption(CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x99})
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("a key the operator does not hold: ignore mode ends the call; active = %+v", got)
	}
	clock.t = clock.t.Add(time.Second)
	e.HandleGrant(updateGrant())
	if got := e.ActiveCalls(); len(got) != 0 {
		t.Fatalf("the repeat of a transmission whose key the operator does not hold was followed; active = %+v", got)
	}
}

// TestVoicePoolBindRecordsWhatTheGrantSaid pins GrantSaidClear: only a
// grant that carries service options and says "clear" sets it, and it
// survives the encryption update that raises Grant.Encrypted.
func TestVoicePoolBindRecordsWhatTheGrantSaid(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name string
		g    Grant
		want bool
	}{
		{"update form", updateGrant(), false},
		{"full grant, clear", fullGrant(1001, false), true},
		{"full grant, encrypted", fullGrant(1001, true), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool, _ := mkPool(1)
			d := pool.FindFree()
			ac, err := pool.Bind(d, tc.g, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			if ac.GrantSaidClear != tc.want {
				t.Errorf("GrantSaidClear = %v, want %v", ac.GrantSaidClear, tc.want)
			}
			pool.UpdateEncryption(d.Serial, 0x84, 0x10, true)
			if got := pool.Release(d.Serial); got.GrantSaidClear != tc.want {
				t.Errorf("after the sync GrantSaidClear = %v, want %v", got.GrantSaidClear, tc.want)
			}
		})
	}
}
