package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/storage"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Issue #1510: two systems that use one talkgroup number keep a record each,
// and the API names the system on every row and refuses to guess which one a
// bare ID means.

func perSystemTalkgroups() *trunking.TalkgroupDB {
	tgs := trunking.NewTalkgroupDB()
	tgs.Add(&trunking.TalkGroup{System: "King George County", ID: 100, AlphaTag: "KGFR Main", Scan: true})
	tgs.Add(&trunking.TalkGroup{System: "Virginia STARS", ID: 100, AlphaTag: "VSP App 3", Scan: false})
	tgs.Add(&trunking.TalkGroup{System: "Virginia STARS", ID: 4638, AlphaTag: "DOE Tac 1", Scan: true})
	tgs.Add(&trunking.TalkGroup{ID: 900, AlphaTag: "EVERY SYSTEM", Scan: true})
	return tgs
}

func listTalkgroups(t *testing.T, u string) []TalkgroupDTO {
	t.Helper()
	resp := mustGet(t, u)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", u, resp.StatusCode)
	}
	var body struct {
		Talkgroups []TalkgroupDTO `json:"talkgroups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Talkgroups
}

func TestListTalkgroupsHasARowPerSystem(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	base, teardown := mkServer(t, ServerOptions{Bus: bus, Talkgroups: perSystemTalkgroups()})
	defer teardown()

	rows := listTalkgroups(t, base+"/api/v1/talkgroups")
	var got []string
	for _, r := range rows {
		got = append(got, r.System+"/"+r.AlphaTag)
	}
	want := []string{"King George County/KGFR Main", "Virginia STARS/VSP App 3", "/EVERY SYSTEM", "Virginia STARS/DOE Tac 1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("rows = %v, want %v", got, want)
	}

	rows = listTalkgroups(t, base+"/api/v1/talkgroups?system="+url.QueryEscape("King George County"))
	got = got[:0]
	for _, r := range rows {
		got = append(got, r.System+"/"+r.AlphaTag)
	}
	want = []string{"King George County/KGFR Main", "/EVERY SYSTEM"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("?system=King George County rows = %v, want %v", got, want)
	}
}

func TestGetTalkgroupNeedsTheSystemWhenTwoHaveTheID(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	base, teardown := mkServer(t, ServerOptions{Bus: bus, Talkgroups: perSystemTalkgroups()})
	defer teardown()

	resp := mustGet(t, base+"/api/v1/talkgroups/100")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("GET 100 without a system: status %d (%s), want 409", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "King George County") || !strings.Contains(string(body), "Virginia STARS") {
		t.Errorf("409 body does not name both systems: %s", body)
	}

	for system, want := range map[string]string{"King George County": "KGFR Main", "Virginia STARS": "VSP App 3"} {
		resp := mustGet(t, base+"/api/v1/talkgroups/100?system="+url.QueryEscape(system))
		var dto TalkgroupDTO
		_ = json.NewDecoder(resp.Body).Decode(&dto)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || dto.AlphaTag != want || dto.System != system {
			t.Errorf("GET 100?system=%s: %d %+v, want %s", system, resp.StatusCode, dto, want)
		}
	}
	// An empty system names the record every system shares, exactly.
	resp = mustGet(t, base+"/api/v1/talkgroups/900?system=")
	var shared TalkgroupDTO
	_ = json.NewDecoder(resp.Body).Decode(&shared)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || shared.AlphaTag != "EVERY SYSTEM" || shared.System != "" {
		t.Errorf("GET 900?system=: %d %+v", resp.StatusCode, shared)
	}
	resp = mustGet(t, base+"/api/v1/talkgroups/4638?system=")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET 4638?system= (no shared record): status %d, want 404", resp.StatusCode)
	}

	// An ID one system has needs no system.
	resp = mustGet(t, base+"/api/v1/talkgroups/4638")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET 4638: status %d, want 200", resp.StatusCode)
	}
}

func TestPatchTalkgroupEditsOnlyTheNamedSystem(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	store := newFakeLabelStore()
	tgs := perSystemTalkgroups()
	base, teardown := mkServer(t, ServerOptions{
		Bus: bus, Talkgroups: tgs, Labels: store, AllowMutations: true,
	})
	defer teardown()

	resp := patchJSON(t, base+"/api/v1/talkgroups/100", map[string]any{"alpha_tag": "WRONG", "scan": false})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("PATCH 100 without a system: status %d (%s), want 409", resp.StatusCode, body)
	}
	if tg := tgs.Lookup("King George County", 100); tg.AlphaTag != "KGFR Main" || !tg.Scan {
		t.Errorf("refused PATCH changed King George's record: %+v", tg)
	}

	resp = patchJSON(t, base+"/api/v1/talkgroups/100?system="+url.QueryEscape("Virginia STARS"),
		map[string]any{"alpha_tag": "VSP 3", "scan": true})
	var dto TalkgroupDTO
	_ = json.NewDecoder(resp.Body).Decode(&dto)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || dto.System != "Virginia STARS" || dto.AlphaTag != "VSP 3" {
		t.Fatalf("PATCH 100?system=Virginia STARS: %d %+v", resp.StatusCode, dto)
	}
	if tg := tgs.Lookup("King George County", 100); tg.AlphaTag != "KGFR Main" {
		t.Errorf("PATCH on STARS' 100 changed King George's to %q", tg.AlphaTag)
	}
	if _, ok := store.get(storage.LabelKindTalkgroup, "Virginia STARS", 100); !ok {
		t.Error("the name was not stored under Virginia STARS")
	}
	if _, ok := store.get(storage.LabelKindTalkgroup, "", 100); ok {
		t.Error("the name was stored for every system")
	}

	// A system with no record of its own for an ID gets one; the record
	// every system shares is left alone.
	resp = patchJSON(t, base+"/api/v1/talkgroups/900?system="+url.QueryEscape("King George County"),
		map[string]any{"alpha_tag": "KG 900"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH 900?system=King George County: status %d", resp.StatusCode)
	}
	if tg := tgs.Lookup("Virginia STARS", 900); tg.AlphaTag != "EVERY SYSTEM" {
		t.Errorf("PATCH for King George changed the shared 900 to %q", tg.AlphaTag)
	}
	if tg := tgs.Lookup("King George County", 900); tg.AlphaTag != "KG 900" || tg.System != "King George County" {
		t.Errorf("King George 900 = %+v", tg)
	}

	// Now two records have 900; ?system= with no value names the shared one.
	resp = patchJSON(t, base+"/api/v1/talkgroups/900", map[string]any{"priority": 2})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("PATCH 900 with no system: status %d, want 409", resp.StatusCode)
	}
	resp = patchJSON(t, base+"/api/v1/talkgroups/900?system=", map[string]any{"alpha_tag": "ALL 900"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH 900?system=: status %d", resp.StatusCode)
	}
	if tg := tgs.Lookup("Virginia STARS", 900); tg.AlphaTag != "ALL 900" || tg.System != "" {
		t.Errorf("shared 900 = %+v, want ALL 900", tg)
	}
	if tg := tgs.Lookup("King George County", 900); tg.AlphaTag != "KG 900" {
		t.Errorf("PATCH ?system= changed King George's own 900 to %q", tg.AlphaTag)
	}
}

func TestLiveAudioFilterBySystem(t *testing.T) {
	r, _ := http.NewRequest(http.MethodGet, "/api/v1/audio/stream?talkgroup=100&system=Virginia+STARS&system=+", nil)
	f := parseAudioStreamFilter(r)
	if len(f.Systems) != 1 || f.Systems[0] != "Virginia STARS" {
		t.Fatalf("Systems = %q", f.Systems)
	}
	if !f.matches("X", "Virginia STARS", 100) || f.matches("X", "King George County", 100) {
		t.Error("a system filter does not tell two systems' talkgroup 100 apart")
	}
}
