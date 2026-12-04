package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
)

// fakeVoiceDiag holds records newest first, as the composer returns them.
type fakeVoiceDiag struct {
	enabled bool
	recs    []composer.VoiceDiagRecord
}

func (f *fakeVoiceDiag) VoiceDiagnosticsEnabled() bool { return f.enabled }

func (f *fakeVoiceDiag) RecentVoiceDiagnostics(limit int) []composer.VoiceDiagRecord {
	if limit > 0 && limit < len(f.recs) {
		return f.recs[:limit]
	}
	return f.recs
}

func (f *fakeVoiceDiag) VoiceDiagnostic(id uint64) (composer.VoiceDiagRecord, bool) {
	for _, r := range f.recs {
		if r.CallID == id {
			return r, true
		}
	}
	return composer.VoiceDiagRecord{}, false
}

func newVoiceDiagTestServer(t *testing.T, prov VoiceDiagProvider) *httptest.Server {
	t.Helper()
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	srv, err := NewServer(ServerOptions{Addr: "127.0.0.1:0", Bus: bus, VoiceDiag: prov})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	return ts
}

func voiceDiagFixture() *fakeVoiceDiag {
	t0 := time.Unix(1_765_000_000, 0).UTC()
	return &fakeVoiceDiag{enabled: true, recs: []composer.VoiceDiagRecord{
		{CallID: 30, System: "metro", Protocol: "p25-phase2", Talkgroup: 200, Serial: "wb:1",
			StartedAt: t0.Add(20 * time.Second), EndedAt: t0.Add(25 * time.Second),
			Grant:   composer.VoiceDiagGrant{FrequencyHz: 771_956_250, Timeslot: 1, NAC: 0x164},
			Decode:  map[string]any{"voice_bursts_by_lch": "0/115"},
			Outcome: composer.VoiceDiagOutcome{Reason: "normal", EndedBy: "engine"}},
		{CallID: 20, System: "metro", Protocol: "p25", Talkgroup: 300, Serial: "wb:2",
			StartedAt: t0.Add(10 * time.Second), EndedAt: t0.Add(12 * time.Second),
			Outcome: composer.VoiceDiagOutcome{Reason: "timeout", EndedBy: "no_voice_window"}},
		{CallID: 10, System: "county", Protocol: "p25-phase2", Talkgroup: 200, Serial: "wb:1",
			StartedAt: t0, EndedAt: t0.Add(3 * time.Second),
			Outcome: composer.VoiceDiagOutcome{Reason: "normal", EndedBy: "voice_hangtime"}},
	}}
}

type voiceDiagList struct {
	Enabled bool                       `json:"enabled"`
	Records []composer.VoiceDiagRecord `json:"records"`
}

func getVoiceDiagList(t *testing.T, url string) (int, voiceDiagList) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	var out voiceDiagList
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	return resp.StatusCode, out
}

func callIDs(recs []composer.VoiceDiagRecord) []uint64 {
	out := make([]uint64, len(recs))
	for i, r := range recs {
		out[i] = r.CallID
	}
	return out
}

func TestVoiceDiagReturns503WhenNotWired(t *testing.T) {
	ts := newVoiceDiagTestServer(t, nil)
	for _, path := range []string{"/api/v1/diag/voice", "/api/v1/diag/voice/10"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: status = %d, want 503", path, resp.StatusCode)
		}
	}
}

func TestVoiceDiagListFiltersAndLimits(t *testing.T) {
	ts := newVoiceDiagTestServer(t, voiceDiagFixture())
	cases := []struct {
		query string
		want  []uint64
	}{
		{"", []uint64{30, 20, 10}},
		{"?limit=2", []uint64{30, 20}},
		{"?limit=0", []uint64{30, 20, 10}},
		{"?serial=wb:1", []uint64{30, 10}},
		{"?system=metro", []uint64{30, 20}},
		{"?protocol=p25", []uint64{20}},
		{"?tg=200", []uint64{30, 10}},
		{"?tg=200&system=county", []uint64{10}},
		// The limit counts MATCHES, not records scanned.
		{"?tg=200&limit=1", []uint64{30}},
		{"?serial=nope", []uint64{}},
	}
	for _, tc := range cases {
		code, got := getVoiceDiagList(t, ts.URL+"/api/v1/diag/voice"+tc.query)
		if code != http.StatusOK {
			t.Errorf("%q: status %d", tc.query, code)
			continue
		}
		if !got.Enabled {
			t.Errorf("%q: enabled = false", tc.query)
		}
		if got.Records == nil {
			t.Errorf("%q: records is null, want an array", tc.query)
		}
		ids := callIDs(got.Records)
		if len(ids) != len(tc.want) {
			t.Errorf("%q: call ids %v, want %v", tc.query, ids, tc.want)
			continue
		}
		for i := range ids {
			if ids[i] != tc.want[i] {
				t.Errorf("%q: call ids %v, want %v", tc.query, ids, tc.want)
				break
			}
		}
	}
}

func TestVoiceDiagListRejectsBadParameters(t *testing.T) {
	ts := newVoiceDiagTestServer(t, voiceDiagFixture())
	for _, q := range []string{"?limit=-1", "?limit=x", "?tg=abc", "?tg=-3"} {
		code, _ := getVoiceDiagList(t, ts.URL+"/api/v1/diag/voice"+q)
		if code != http.StatusBadRequest {
			t.Errorf("%q: status %d, want 400", q, code)
		}
	}
}

func TestVoiceDiagListReportsDisabled(t *testing.T) {
	prov := voiceDiagFixture()
	prov.enabled = false
	ts := newVoiceDiagTestServer(t, prov)
	code, got := getVoiceDiagList(t, ts.URL+"/api/v1/diag/voice")
	if code != http.StatusOK || got.Enabled {
		t.Fatalf("status %d enabled %v, want 200 / false", code, got.Enabled)
	}
	// Records kept from before it was switched off are still served.
	if len(got.Records) != 3 {
		t.Errorf("records = %d, want 3", len(got.Records))
	}
}

func TestVoiceDiagGetOneCall(t *testing.T) {
	ts := newVoiceDiagTestServer(t, voiceDiagFixture())
	resp, err := http.Get(ts.URL + "/api/v1/diag/voice/30")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if raw["call_id"] != float64(30) || raw["protocol"] != "p25-phase2" {
		t.Errorf("record = %v", raw)
	}
	grant, _ := raw["grant"].(map[string]any)
	if grant["timeslot"] != float64(1) || grant["freq_hz"] != float64(771_956_250) {
		t.Errorf("grant = %v", grant)
	}
	dec, _ := raw["decode"].(map[string]any)
	if dec["voice_bursts_by_lch"] != "0/115" {
		t.Errorf("decode = %v", dec)
	}

	for path, want := range map[string]int{
		"/api/v1/diag/voice/99":  http.StatusNotFound,
		"/api/v1/diag/voice/abc": http.StatusBadRequest,
		"/api/v1/diag/voice/0":   http.StatusBadRequest,
	} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, r.StatusCode, want)
		}
	}
}
