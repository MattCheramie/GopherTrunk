package trunking

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Per-system scan mode (trunking.systems[].scan_mode), issue #1476: a
// system with its own mode is gated by it, every other system by the global
// one. The first three tests are the reporter's (@mmiller7), adapted.

func mkScanModeEngine(t *testing.T, devices int, global ScanMode, own map[string]ScanMode) (*Engine, []*fakeVoiceTuner) {
	t.Helper()
	bus := events.NewBus(256)
	t.Cleanup(bus.Close)
	pool, tuners := mkPool(devices)
	e, err := NewEngine(EngineOptions{
		Bus:         bus,
		VoicePool:   pool,
		Talkgroups:  NewTalkgroupDB(),
		CallTimeout: time.Minute,
		ScanMode:    global,
		ScanModes:   own,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e, tuners
}

// grantFollowed hands g to the engine and reports whether a voice device
// was tuned for it. HandleGrant binds the device before it returns.
func grantFollowed(e *Engine, tuners []*fakeVoiceTuner, g Grant) bool {
	count := func() int {
		n := 0
		for _, t := range tuners {
			n += len(t.tuned())
		}
		return n
	}
	before := count()
	e.HandleGrant(g)
	return count() > before
}

// scanGrant is a P25 group grant on its own frequency, so two grants in
// one test never read as the same call.
func scanGrant(system string, tg uint32) Grant {
	return Grant{System: system, Protocol: "p25", GroupID: tg, FrequencyHz: 851_000_000 + tg*12_500}
}

func TestEnginePerSystemScanModeTwoSystems(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 4, ScanModeAll, map[string]ScanMode{
		"A-list": ScanModeList,
		"B-all":  ScanModeAll,
	})
	e.talkgroups.Add(&TalkGroup{ID: 200, AlphaTag: "OFF-LIST", Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 201, AlphaTag: "OFF-LIST-2", Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 202, AlphaTag: "OFF-LIST-3", Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 210, AlphaTag: "ON-LIST", Scan: true})

	// A sets "list": its own mode wins over the global "all".
	if grantFollowed(e, tuners, scanGrant("A-list", 200)) {
		t.Error("system with scan_mode list followed a Scan=false talkgroup")
	}
	if !grantFollowed(e, tuners, scanGrant("A-list", 210)) {
		t.Error("system with scan_mode list dropped a Scan=true talkgroup")
	}
	// B sets "all": followed although the flag is off.
	if !grantFollowed(e, tuners, scanGrant("B-all", 201)) {
		t.Error("system with scan_mode all dropped a Scan=false talkgroup")
	}
	// C sets nothing: the global "all".
	if !grantFollowed(e, tuners, scanGrant("C-none", 202)) {
		t.Error("system without a scan_mode did not use the global all")
	}
}

func TestEnginePerSystemScanModeOverGlobalList(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 2, ScanModeList, map[string]ScanMode{
		"B-all": ScanModeAll,
	})
	e.talkgroups.Add(&TalkGroup{ID: 300, AlphaTag: "OFF-LIST", Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 301, AlphaTag: "OFF-LIST-2", Scan: false})

	if grantFollowed(e, tuners, scanGrant("A-none", 300)) {
		t.Error("system without a scan_mode did not use the global list")
	}
	if !grantFollowed(e, tuners, scanGrant("B-all", 301)) {
		t.Error("system with scan_mode all was gated by the global list")
	}
}

// A talkgroup heard for the first time gets its Scan flag from the mode of
// the system it was heard on, so a curated list is not widened by traffic
// and an "all" system's catalogue stays followable.
func TestEnginePerSystemScanModeDiscovery(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 2, ScanModeAll, map[string]ScanMode{
		"A-list": ScanModeList,
	})

	if grantFollowed(e, tuners, scanGrant("A-list", 400)) {
		t.Error("list system followed a talkgroup it had never heard")
	}
	if tg := e.talkgroups.Lookup("", 400); tg == nil {
		t.Fatal("list system did not catalogue the talkgroup")
	} else if tg.Scan {
		t.Errorf("talkgroup discovered on a list system has Scan=true: %+v", tg)
	}

	if !grantFollowed(e, tuners, scanGrant("B-none", 401)) {
		t.Error("system on the global all dropped a talkgroup it had never heard")
	}
	if tg := e.talkgroups.Lookup("", 401); tg == nil {
		t.Fatal("all system did not catalogue the talkgroup")
	} else if !tg.Scan {
		t.Errorf("talkgroup discovered on an all system has Scan=false: %+v", tg)
	}
}

// The runtime flip (TUI 'm', the web toggle, PATCH /api/v1/scanner,
// scanner_scan_mode) changes the global mode. A system with its own mode
// keeps it either way; a system without one follows the flip.
func TestEngineGlobalScanModeFlipLeavesSystemsWithTheirOwn(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 8, ScanModeAll, map[string]ScanMode{
		"A-list": ScanModeList,
		"B-all":  ScanModeAll,
	})
	for id := uint32(500); id < 520; id++ {
		e.talkgroups.Add(&TalkGroup{ID: id, Scan: false})
	}

	if prev := e.SetScanMode(ScanModeList); prev != ScanModeAll {
		t.Fatalf("SetScanMode returned previous mode %v, want all", prev)
	}
	if got := e.ScanMode(); got != ScanModeList {
		t.Fatalf("global mode after the flip = %v, want list", got)
	}
	if grantFollowed(e, tuners, scanGrant("A-list", 500)) {
		t.Error("global list: system with its own list followed a Scan=false talkgroup")
	}
	if !grantFollowed(e, tuners, scanGrant("B-all", 501)) {
		t.Error("global list: system with its own all was switched to list by the flip")
	}
	if grantFollowed(e, tuners, scanGrant("C-none", 502)) {
		t.Error("global list: system without a scan_mode did not follow the flip")
	}

	e.SetScanMode(ScanModeAll)
	if grantFollowed(e, tuners, scanGrant("A-list", 503)) {
		t.Error("global all: system with its own list was switched to all by the flip")
	}
	if !grantFollowed(e, tuners, scanGrant("B-all", 504)) {
		t.Error("global all: system with its own all dropped a talkgroup")
	}
	if !grantFollowed(e, tuners, scanGrant("C-none", 505)) {
		t.Error("global all: system without a scan_mode did not follow the flip back")
	}

	want := map[string]ScanMode{"A-list": ScanModeList, "B-all": ScanModeAll}
	got := e.SystemScanModes()
	if len(got) != len(want) || got["A-list"] != ScanModeList || got["B-all"] != ScanModeAll {
		t.Errorf("SystemScanModes after two flips = %v, want %v", got, want)
	}
}

// A config reload replaces the per-system modes: a system whose scan_mode
// was removed goes back to the global mode, a newly set one applies to the
// next grant.
func TestEngineSetSystemScanModesReplacesThem(t *testing.T) {
	own := map[string]ScanMode{"A": ScanModeList}
	e, tuners := mkScanModeEngine(t, 8, ScanModeAll, own)
	for id := uint32(600); id < 620; id++ {
		e.talkgroups.Add(&TalkGroup{ID: id, Scan: false})
	}

	// The engine copied the map it was built with.
	own["A"] = ScanModeAll
	if grantFollowed(e, tuners, scanGrant("A", 600)) {
		t.Fatal("changing the caller's map changed the engine's mode for A")
	}

	next := map[string]ScanMode{"B": ScanModeList}
	e.SetSystemScanModes(next)
	if !grantFollowed(e, tuners, scanGrant("A", 601)) {
		t.Error("A lost its scan_mode in the reload but is still gated by list")
	}
	if grantFollowed(e, tuners, scanGrant("B", 602)) {
		t.Error("B gained scan_mode list in the reload but followed a Scan=false talkgroup")
	}

	// Neither the map handed in nor the one handed out is the engine's.
	next["B"] = ScanModeAll
	snap := e.SystemScanModes()
	snap["B"] = ScanModeAll
	snap["A"] = ScanModeList
	if grantFollowed(e, tuners, scanGrant("B", 603)) {
		t.Error("changing a map outside the engine changed the mode for B")
	}
	if !grantFollowed(e, tuners, scanGrant("A", 604)) {
		t.Error("changing a snapshot changed the mode for A")
	}

	e.SetSystemScanModes(nil)
	if got := e.SystemScanModes(); got != nil {
		t.Errorf("SystemScanModes after clearing = %v, want nil", got)
	}
	if !grantFollowed(e, tuners, scanGrant("B", 605)) {
		t.Error("B still gated by list after every per-system mode was removed")
	}
}

// The list gate's two bypasses hold for a system's own list as they do for
// the global one: an emergency grant, and the held talkgroup.
func TestEnginePerSystemListKeepsEmergencyAndHoldBypass(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 4, ScanModeAll, map[string]ScanMode{
		"A-list": ScanModeList,
	})
	e.talkgroups.Add(&TalkGroup{ID: 700, Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 701, Scan: false})

	emergency := scanGrant("A-list", 700)
	emergency.Emergency = true
	if !grantFollowed(e, tuners, emergency) {
		t.Error("emergency grant was dropped by a system's own list")
	}

	if grantFollowed(e, tuners, scanGrant("A-list", 701)) {
		t.Fatal("Scan=false talkgroup followed before the hold")
	}
	e.Hold("A-list", 701)
	if !grantFollowed(e, tuners, scanGrant("A-list", 701)) {
		t.Error("held talkgroup was dropped by a system's own list")
	}
}
