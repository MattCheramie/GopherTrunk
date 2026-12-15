package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// issue1403Files are the King George, VA RadioReference download pair the
// #1403 reporter pasted inline (system 12964).
var issue1403Files = []string{"trs_tg_12964.csv", "trs_sites_12964.csv"}

// noConfigDaemonAPI builds a daemon the way `gophertrunk -web` does with no
// config file (built-in defaults, cfgPath ""), starts its HTTP API, and
// returns the base URL.
func noConfigDaemonAPI(t *testing.T) (*Daemon, string) {
	t.Helper()
	cfg := config.Default()
	cfg.API.HTTPAddr = "127.0.0.1:0"
	cfg.API.GRPCAddr = ""
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.Recordings.Dir = ""
	d, err := NewDaemonWithPath(cfg, "", "test-1403", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDaemonWithPath: %v", err)
	}
	if d.httpAPI == nil {
		t.Fatal("daemon built no HTTP API")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	srv := d.httpAPI
	go func() { _ = srv.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for srv.BoundAddr() == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if srv.BoundAddr() == "" {
		t.Fatal("API server never bound")
	}
	return d, "http://" + srv.BoundAddr()
}

// postUpload sends the #1403 CSV pair as a multipart `files` upload, as the
// Config Builder and the import panel do.
func postUpload(t *testing.T, url string) (int, []byte) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, name := range issue1403Files {
		data, err := os.ReadFile(filepath.Join("testdata", "issue1403", name))
		if err != nil {
			t.Fatal(err)
		}
		fw, err := mw.CreateFormFile("files", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

type parsedSystemsReply struct {
	ID      string `json:"id"`
	Systems []struct {
		Name            string   `json:"name"`
		ControlChannels []uint32 `json:"control_channels"`
		Talkgroups      []struct {
			Decimal uint32 `json:"decimal"`
		} `json:"talkgroups"`
	} `json:"systems"`
}

// TestConfigBuilderParsesCSVOnDaemonWithoutConfig is #1403's 1 Dec report:
// on a daemon started without -config, the Config Builder's CSV / PDF import
// answered `config: import parser not wired`, because the daemon wired its
// importer only when a config file backed it. Parsing writes nothing, so it
// must work there: it is where the builder is used to make a first config.
func TestConfigBuilderParsesCSVOnDaemonWithoutConfig(t *testing.T) {
	_, base := noConfigDaemonAPI(t)
	status, body := postUpload(t, base+"/api/v1/config/parse")
	if status != http.StatusOK {
		t.Fatalf("POST /api/v1/config/parse: %d %s", status, body)
	}
	var got parsedSystemsReply
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if len(got.Systems) != 1 {
		t.Fatalf("got %d systems, want the pair joined into 1: %s", len(got.Systems), body)
	}
	sys := got.Systems[0]
	// The four frequencies RadioReference marks "c"; 771.95625 is voice.
	wantCC := []uint32{769_606_250, 770_806_250, 771_206_250, 771_506_250}
	if len(sys.ControlChannels) != len(wantCC) {
		t.Fatalf("control channels = %v, want %v", sys.ControlChannels, wantCC)
	}
	for i, hz := range wantCC {
		if sys.ControlChannels[i] != hz {
			t.Errorf("control channel %d = %d, want %d", i, sys.ControlChannels[i], hz)
		}
	}
	if len(sys.Talkgroups) != 13 {
		t.Errorf("talkgroups = %d, want 13", len(sys.Talkgroups))
	}
}

// TestImportCommitFollowsConfigLoadedLater covers the other half of the same
// wiring: the import panel's preview works without a config file, a commit
// says what is missing (instead of "not wired"), and once the builder loads a
// config file the same staged upload commits into it.
func TestImportCommitFollowsConfigLoadedLater(t *testing.T) {
	d, base := noConfigDaemonAPI(t)
	status, body := postUpload(t, base+"/api/v1/import")
	if status != http.StatusOK {
		t.Fatalf("POST /api/v1/import: %d %s", status, body)
	}
	var preview parsedSystemsReply
	if err := json.Unmarshal(body, &preview); err != nil || preview.ID == "" {
		t.Fatalf("preview %s: %v", body, err)
	}

	commit := func() (int, string) {
		resp, err := http.Post(base+"/api/v1/import/"+preview.ID+"/commit", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if st, b := commit(); st != http.StatusBadRequest || !strings.Contains(b, "no config file backs this daemon") {
		t.Fatalf("commit with no config file: %d %s", st, b)
	}

	// The builder saves a first config and loads it (reload mode).
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("log:\n  level: info\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.ActivateReload(path); err != nil {
		t.Fatalf("ActivateReload: %v", err)
	}
	st, b := commit()
	if st != http.StatusOK {
		t.Fatalf("commit after loading a config: %d %s", st, b)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load committed config: %v", err)
	}
	if len(cfg.Trunking.Systems) != 1 {
		t.Fatalf("committed systems = %d, want 1", len(cfg.Trunking.Systems))
	}
	if n := len(cfg.Trunking.Systems[0].ControlChannels); n != 4 {
		t.Errorf("committed control channels = %d, want 4", n)
	}
}
