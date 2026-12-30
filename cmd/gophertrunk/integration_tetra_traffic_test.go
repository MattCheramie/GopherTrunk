//go:build integration

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/baseband"
)

// cs16AsIQWav wraps a headerless cs16 recording in a 16-bit stereo WAV
// header, the container the replay driver mounts.
func cs16AsIQWav(t *testing.T, cs16Path string, rateHz uint32) string {
	t.Helper()
	body, err := os.ReadFile(cs16Path)
	if err != nil {
		t.Fatalf("read %s: %v", cs16Path, err)
	}
	hdr := make([]byte, 44)
	copy(hdr[0:], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+len(body)))
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)       // fmt chunk size
	binary.LittleEndian.PutUint16(hdr[20:], 1)        // PCM
	binary.LittleEndian.PutUint16(hdr[22:], 2)        // I and Q
	binary.LittleEndian.PutUint32(hdr[24:], rateHz)   // sample rate
	binary.LittleEndian.PutUint32(hdr[28:], rateHz*4) // byte rate
	binary.LittleEndian.PutUint16(hdr[32:], 4)        // block align
	binary.LittleEndian.PutUint16(hdr[34:], 16)       // bits per sample
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(len(body)))
	out := filepath.Join(t.TempDir(), "tetra-cc.wav")
	if err := os.WriteFile(out, append(hdr, body...), 0o644); err != nil {
		t.Fatalf("write %s: %v", out, err)
	}
	return out
}

// TestDaemonReportsTETRATrafficWithNoGrant runs the whole daemon on the
// real-air TETRA control-channel capture whose timeslot 3 carries a traffic
// channel with no grant in the recording (#1607), and reads the result where
// an operator would: GET /api/v1/traffic. It is the check that the pieces are
// joined up: control channel → bus → tracker → REST. A tracker nothing feeds,
// or one the API was never handed, answers with two empty lists for ever,
// which looks exactly like an idle cell.
func TestDaemonReportsTETRATrafficWithNoGrant(t *testing.T) {
	const (
		controlFreqHz = 467_912_500
		rateHz        = 144_000
	)
	wav := cs16AsIQWav(t, filepath.Join("..", "..", "internal", "scanner", "ccdecoder", "testdata", "tetra_cc_sync_loss_2s_144k.cs16"), rateHz)
	sdr.Register(baseband.NewFileDriver([]baseband.ReplaySpec{
		{Path: wav, Serial: "replay-traffic", Loop: true},
	}))

	cfg := config.Default()
	cfg.SDR.SampleRate = rateHz
	cfg.SDR.Devices = []config.DeviceConfig{{Serial: "replay-traffic", Role: "control"}}
	cfg.Trunking.Systems = []config.SystemConfig{{
		Name: "TETRATraffic", Protocol: "tetra", ControlChannels: []uint32{controlFreqHz},
	}}
	cfg.API.HTTPAddr = freeAddr(t)

	d, err := NewDaemon(cfg, "integration-tetra-traffic", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runErrCh := make(chan error, 1)
	go func() { runErrCh <- d.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-runErrCh:
		case <-time.After(10 * time.Second):
			t.Error("daemon did not stop within 10 s")
		}
	})

	base := "http://" + cfg.API.HTTPAddr
	waitReachable(t, base+"/api/v1/health", 5*time.Second)

	type run struct {
		System      string `json:"system"`
		Protocol    string `json:"protocol"`
		FrequencyHz uint32 `json:"frequency_hz"`
		Timeslot    int    `json:"timeslot"`
		UsageMarker int    `json:"usage_marker"`
		State       string `json:"state"`
		DurationMs  int64  `json:"duration_ms"`
	}
	var last struct {
		Active []run `json:"active"`
		Recent []run `json:"recent"`
	}
	// The capture is 2 s and loops; the run is announced 1.1 s after its
	// first slot, so it is there within the first pass or two. Across the
	// loop seam it may carry on or end and start again: either list will do.
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(base + "/api/v1/traffic?system=TETRATraffic")
		if err != nil {
			t.Fatalf("GET /api/v1/traffic: %v", err)
		}
		err = json.NewDecoder(resp.Body).Decode(&last)
		resp.Body.Close()
		if err != nil {
			t.Fatalf("decode /api/v1/traffic: %v", err)
		}
		for _, r := range append(append([]run{}, last.Active...), last.Recent...) {
			if r.Timeslot != 3 || r.UsageMarker != 10 {
				t.Fatalf("a run on timeslot %d with usage marker %d; the capture's only traffic is timeslot 3, marker 10: %+v",
					r.Timeslot, r.UsageMarker, last)
			}
			if r.System != "TETRATraffic" || r.Protocol != "tetra" || r.FrequencyHz != controlFreqHz {
				t.Fatalf("run identity = %+v", r)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no traffic run on /api/v1/traffic within 20 s: %+v", last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
