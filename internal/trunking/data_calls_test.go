package trunking

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// mkDataEngine builds an engine for the data_calls policy tests (#1429): a
// one-device pool, an injectable clock, a long call timeout, a captured
// DEBUG log, and the supplied mode on system "X".
func mkDataEngine(t *testing.T, mode DataMode) (*Engine, *fakeClock, *bytes.Buffer) {
	t.Helper()
	bus := events.NewBus(16)
	t.Cleanup(bus.Close)
	pool, _ := mkPool(1)
	clock := &fakeClock{t: time.Unix(1000, 0)}
	var buf bytes.Buffer
	e, err := NewEngine(EngineOptions{
		Bus:         bus,
		Log:         slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		VoicePool:   pool,
		Talkgroups:  NewTalkgroupDB(),
		CallTimeout: time.Hour,
		Now:         clock.Now,
		DataModes:   map[string]DataMode{"X": mode},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, clock, &buf
}

// sndcpGrant is a P25 SNDCP data channel grant as the Phase 1 control
// channel publishes it: unit-addressed, flagged data.
func sndcpGrant() Grant {
	return Grant{System: "X", Protocol: "p25", GroupID: 1234567, FrequencyHz: 851_000_000, DataCall: true, Individual: true}
}

// TestEngineDataCallsSkipVoicePool is the failing-first pin: under
// metadata and ignore a data grant takes no voice SDR (before #1429 every
// data grant bound one), while follow keeps the old behaviour.
func TestEngineDataCallsSkipVoicePool(t *testing.T) {
	for _, c := range []struct {
		mode DataMode
		want int
	}{{DataFollow, 1}, {DataMetadata, 0}, {DataIgnore, 0}} {
		e, _, _ := mkDataEngine(t, c.mode)
		e.HandleGrant(sndcpGrant())
		if got := len(e.ActiveCalls()); got != c.want {
			t.Errorf("data_calls %s: %d active calls, want %d", c.mode, got, c.want)
		}
	}
}

// TestEngineDataCallsStillFollowVoice: the policy touches data grants only.
func TestEngineDataCallsStillFollowVoice(t *testing.T) {
	for _, mode := range []DataMode{DataMetadata, DataIgnore} {
		e, _, _ := mkDataEngine(t, mode)
		e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 200, FrequencyHz: 851_000_000})
		if got := len(e.ActiveCalls()); got != 1 {
			t.Errorf("data_calls %s: a voice grant got %d active calls, want 1", mode, got)
		}
	}
}

// TestEngineDataCallsOtherSystemUnaffected: the mode is per system.
func TestEngineDataCallsOtherSystemUnaffected(t *testing.T) {
	e, _, _ := mkDataEngine(t, DataIgnore)
	g := sndcpGrant()
	g.System = "Y"
	e.HandleGrant(g)
	if got := len(e.ActiveCalls()); got != 1 {
		t.Errorf("a data grant on a system without data_calls got %d active calls, want 1", got)
	}
}

// TestEngineDataCallsEmergencyBypasses mirrors lockout, the scan list and
// encrypted ignore: an emergency grant is always followed.
func TestEngineDataCallsEmergencyBypasses(t *testing.T) {
	e, _, _ := mkDataEngine(t, DataIgnore)
	g := sndcpGrant()
	g.Emergency = true
	e.HandleGrant(g)
	if got := len(e.ActiveCalls()); got != 1 {
		t.Errorf("emergency data grant got %d active calls, want 1", got)
	}
}

// TestEngineDataCallsMetadataLogsEachSessionOnce: metadata mode logs a data
// grant at INFO once while the control channel repeats it, and again once
// it has been quiet for dataGrantLogWindow. Ignore never logs above DEBUG.
func TestEngineDataCallsMetadataLogsEachSessionOnce(t *testing.T) {
	const info = `level=INFO msg="data grant not followed (data_calls mode: metadata)"`

	e, clock, buf := mkDataEngine(t, DataMetadata)
	for i := 0; i < 5; i++ {
		e.HandleGrant(sndcpGrant())
		clock.t = clock.t.Add(time.Second)
	}
	if n := strings.Count(buf.String(), info); n != 1 {
		t.Fatalf("5 repeats of one data grant logged %d INFO lines, want 1:\n%s", n, buf)
	}
	other := sndcpGrant()
	other.GroupID = 7654321
	e.HandleGrant(other)
	if n := strings.Count(buf.String(), info); n != 2 {
		t.Fatalf("a second unit's data grant: %d INFO lines, want 2", n)
	}
	clock.t = clock.t.Add(dataGrantLogWindow + time.Second)
	e.HandleGrant(sndcpGrant())
	if n := strings.Count(buf.String(), info); n != 3 {
		t.Fatalf("the first unit after a quiet minute: %d INFO lines, want 3", n)
	}
	if n := len(e.dataSeen); n != 1 {
		t.Errorf("dataSeen holds %d entries after the window, want 1 (stale ones pruned)", n)
	}

	e, _, buf = mkDataEngine(t, DataIgnore)
	e.HandleGrant(sndcpGrant())
	if strings.Contains(buf.String(), `level=INFO msg="data grant`) || !strings.Contains(buf.String(), "data_calls mode: ignore") {
		t.Errorf("ignore mode should log one DEBUG line and nothing at INFO:\n%s", buf)
	}
}

func TestParseDataMode(t *testing.T) {
	cases := map[string]DataMode{
		"":          DataFollow,
		"follow":    DataFollow,
		" FOLLOW ":  DataFollow,
		"metadata":  DataMetadata,
		" Metadata": DataMetadata,
		"ignore":    DataIgnore,
		"drop":      DataFollow,
	}
	for in, want := range cases {
		if got := ParseDataMode(in); got != want {
			t.Errorf("ParseDataMode(%q) = %v, want %v", in, got, want)
		}
		if in == strings.TrimSpace(strings.ToLower(in)) && in != "" && in != "drop" && want.String() != in {
			t.Errorf("DataMode(%d).String() = %q, want %q", want, want.String(), in)
		}
	}
}
