package trunking

import (
	"errors"
	"strings"
	"testing"
)

// Issue #1510: the talkgroup catalogue was keyed by the ID alone, so the
// system whose talkgroup_file loaded last owned a shared number for every
// system. The reporter's case: King George County 100 "KGFR Main" (Scan=Y)
// and Virginia STARS 100 "VSP App 3" (Scan=N), STARS loaded second; in
// scan_mode list every King George grant on 100 was dropped.

const (
	kgCSV = `Decimal,Alpha Tag,Scan
100,KGFR Main,Y
101,KGFR Inc 1,Y
`
	starsCSV = `Decimal,Alpha Tag,Scan,Lockout
100,VSP App 3,N,
101,VSP App Tac3,N,Y
4638,DOE Tac 1,Y,
`
)

func loadSystems(t *testing.T, db *TalkgroupDB) {
	t.Helper()
	if _, err := db.LoadCSV("King George County", strings.NewReader(kgCSV)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LoadCSV("Virginia STARS", strings.NewReader(starsCSV)); err != nil {
		t.Fatal(err)
	}
}

// starsGrant is scanGrant on another band, so a STARS grant never shares a
// frequency with a King George call and reads as its repeat.
func starsGrant(tg uint32) Grant {
	g := scanGrant("Virginia STARS", tg)
	g.FrequencyHz += 5_000_000
	return g
}

func TestEngineSharedTalkgroupIDKeepsEachSystemsRecord(t *testing.T) {
	e, tuners := mkScanModeEngine(t, 4, ScanModeList, nil)
	loadSystems(t, e.talkgroups)

	if !grantFollowed(e, tuners, scanGrant("King George County", 100)) {
		t.Error("King George's Scan=Y talkgroup 100 was dropped: Virginia STARS' Scan=N record for 100 was used")
	}
	if grantFollowed(e, tuners, starsGrant(100)) {
		t.Error("Virginia STARS' Scan=N talkgroup 100 was followed")
	}
	// STARS locks 101 out; King George's 101 is a different talkgroup.
	if !grantFollowed(e, tuners, scanGrant("King George County", 101)) {
		t.Error("King George's talkgroup 101 was locked out by Virginia STARS' record")
	}
	if grantFollowed(e, tuners, starsGrant(101)) {
		t.Error("Virginia STARS' locked-out talkgroup 101 was followed")
	}

	if tg := e.talkgroups.Lookup("King George County", 100); tg == nil || tg.AlphaTag != "KGFR Main" {
		t.Errorf("King George 100 = %+v, want KGFR Main", tg)
	}
	if tg := e.talkgroups.Lookup("Virginia STARS", 100); tg == nil || tg.AlphaTag != "VSP App 3" {
		t.Errorf("Virginia STARS 100 = %+v, want VSP App 3", tg)
	}
	if n := e.talkgroups.Len(); n != 5 {
		t.Errorf("catalogue holds %d records, want 5 (two systems' files)", n)
	}
}

func TestTalkgroupLookupOrder(t *testing.T) {
	db := NewTalkgroupDB()
	loadSystems(t, db)
	db.Add(&TalkGroup{ID: 900, AlphaTag: "EVERY SYSTEM", Scan: true})

	cases := []struct {
		system string
		id     uint32
		want   string // "" = no record
	}{
		{"King George County", 100, "KGFR Main"},
		{"Virginia STARS", 100, "VSP App 3"},
		// A record with no system applies to every system.
		{"King George County", 900, "EVERY SYSTEM"},
		{"Virginia STARS", 900, "EVERY SYSTEM"},
		// A system with a catalogue of its own never borrows another's.
		{"King George County", 4638, ""},
		// A system with no catalogue (the conventional scanner's synthetic
		// system) sees the one record any system has for the ID...
		{"scanner", 4638, "DOE Tac 1"},
		// ...but not an ID two systems define.
		{"scanner", 100, ""},
		// No system asks for the record every system shares, else the
		// unique one.
		{"", 900, "EVERY SYSTEM"},
		{"", 4638, "DOE Tac 1"},
		{"", 100, ""},
	}
	for _, c := range cases {
		tg := db.Lookup(c.system, c.id)
		got := ""
		if tg != nil {
			got = tg.AlphaTag
		}
		if got != c.want {
			t.Errorf("Lookup(%q, %d) = %q, want %q", c.system, c.id, got, c.want)
		}
	}
	if m := db.Matching(100); len(m) != 2 || m[0].System != "King George County" || m[1].System != "Virginia STARS" {
		t.Errorf("Matching(100) = %+v, want King George then STARS", m)
	}
}

// A system's discovered talkgroups do not give it a catalogue of its own:
// it still sees the unique record of a system that has one.
func TestTalkgroupDiscoveredRecordsDoNotHideOtherSystems(t *testing.T) {
	db := NewTalkgroupDB()
	loadSystems(t, db)
	db.Add(&TalkGroup{System: "Spotsylvania County", ID: 6001, Tag: DiscoveredTag, Scan: true})
	if tg := db.Lookup("Spotsylvania County", 4638); tg == nil || tg.AlphaTag != "DOE Tac 1" {
		t.Errorf("system with only discovered records: Lookup(4638) = %+v, want STARS' DOE Tac 1", tg)
	}
	db.Add(&TalkGroup{System: "Spotsylvania County", ID: 6002, AlphaTag: "SPOT FD"})
	if tg := db.Lookup("Spotsylvania County", 4638); tg != nil {
		t.Errorf("system with a catalogue borrowed another system's record: %+v", tg)
	}
	if !db.Delete("Spotsylvania County", 6002) {
		t.Fatal("Delete of the catalogued record failed")
	}
	if tg := db.Lookup("Spotsylvania County", 4638); tg == nil {
		t.Error("system whose only catalogued record was deleted still treated as catalogued")
	}
}

func TestTalkgroupEditNamesItsSystem(t *testing.T) {
	db := NewTalkgroupDB()
	loadSystems(t, db)

	// No system on an ID two systems define: refused, nothing changed.
	_, err := db.Edit("", 100, func(tg *TalkGroup) { tg.AlphaTag = "WRONG" })
	var amb *AmbiguousTalkgroupError
	if !errors.Is(err, ErrAmbiguousTalkgroup) || !errors.As(err, &amb) {
		t.Fatalf("Edit(\"\", 100) err = %v, want an AmbiguousTalkgroupError", err)
	}
	if len(amb.Systems) != 2 || amb.Systems[0] != "King George County" || amb.Systems[1] != "Virginia STARS" {
		t.Errorf("ambiguity names %v", amb.Systems)
	}

	// A named system edits its own record only.
	tg, err := db.Edit("King George County", 100, func(tg *TalkGroup) { tg.AlphaTag = "KG FIRE" })
	if err != nil || tg.System != "King George County" {
		t.Fatalf("Edit(KG, 100) = %+v, %v", tg, err)
	}
	if got := db.Lookup("Virginia STARS", 100).AlphaTag; got != "VSP App 3" {
		t.Errorf("editing King George's 100 changed STARS' to %q", got)
	}

	// A named system without a record of its own gets one, starting from
	// what it sees now; the shared record is left alone.
	db.Add(&TalkGroup{ID: 900, AlphaTag: "EVERY SYSTEM", Scan: true, Priority: 3})
	tg, err = db.Edit("Virginia STARS", 900, func(tg *TalkGroup) { tg.AlphaTag = "STARS 900" })
	if err != nil || tg.System != "Virginia STARS" || tg.Priority != 3 {
		t.Fatalf("Edit(STARS, 900) = %+v, %v; want a STARS record copied from the shared one", tg, err)
	}
	if got := db.Lookup("King George County", 900).AlphaTag; got != "EVERY SYSTEM" {
		t.Errorf("shared record changed to %q", got)
	}

	// No system on an ID nobody has: a record for every system.
	tg, err = db.Edit("", 7777, func(tg *TalkGroup) { tg.AlphaTag = "NEW" })
	if err != nil || tg.System != "" || !tg.Scan || !tg.Record || !tg.Stream {
		t.Fatalf("Edit(\"\", 7777) = %+v, %v", tg, err)
	}

	// An edit of a discovered record's ID on another system does not keep
	// the Discovered tag, or DeleteDiscovered would retract it.
	db.Add(&TalkGroup{System: "Stafford", ID: 5000, Tag: DiscoveredTag, Scan: true})
	tg, err = db.Edit("Spotsylvania County", 5000, func(tg *TalkGroup) { tg.AlphaTag = "SPOT 5000" })
	if err != nil || tg.Tag == DiscoveredTag {
		t.Fatalf("Edit on a discovered base = %+v, %v", tg, err)
	}
	if db.DeleteDiscovered("Spotsylvania County", 5000) {
		t.Error("DeleteDiscovered removed the operator's edit")
	}
}

func TestTalkgroupDeleteDiscoveredIsPerSystem(t *testing.T) {
	db := NewTalkgroupDB()
	db.Add(&TalkGroup{System: "A", ID: 42, Tag: DiscoveredTag})
	db.Add(&TalkGroup{System: "B", ID: 42, Tag: DiscoveredTag})
	if !db.DeleteDiscovered("A", 42) {
		t.Fatal("DeleteDiscovered(A, 42) found nothing")
	}
	if db.Lookup("B", 42) == nil {
		t.Error("retracting A's discovered 42 removed B's")
	}
}
