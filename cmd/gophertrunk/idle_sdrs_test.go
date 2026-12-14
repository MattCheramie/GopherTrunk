package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// buildIdleSDRDaemon is the #1329 reporter's shape: one role: voice SDR, no
// trunking system, the APRS test channel in the aprs: section pinned to an
// SDR that is not plugged in, and optionally a scan list.
func buildIdleSDRDaemon(t *testing.T, scanList []config.ConvChannelConfig) (*Daemon, *bytes.Buffer) {
	t.Helper()
	registerMockDongle(t)
	cfg := config.Default()
	cfg.SDR.SampleRate = 2_400_000
	cfg.SDR.Devices = []config.DeviceConfig{{Serial: "mock-00", Role: "voice"}}
	cfg.APRS.Channels = []config.APRSChannelConfig{{Serial: "unplugged-01", FrequencyHz: 144_800_000}}
	cfg.Scanner.Conventional = scanList
	cfg.Trunking.Systems = nil
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.Recordings.Dir = t.TempDir()
	cfg.API.HTTPAddr = ""
	var buf bytes.Buffer
	d, err := NewDaemon(cfg, "test-idle-sdr", slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	return d, &buf
}

// TestIdleVoiceSDRWarnsWhenNothingUsesIt: before #1329's follow-up the
// daemon opened the voice SDR, started the console and said nothing; the
// reporter's four-minute log had no line naming the problem.
func TestIdleVoiceSDRWarnsWhenNothingUsesIt(t *testing.T) {
	d, buf := buildIdleSDRDaemon(t, nil)
	d.warnIdleSDRs()
	log := buf.String()
	if !strings.Contains(log, `sdr: \"mock-00\" is open but nothing in this config will decode with it`) {
		t.Errorf("no idle-SDR warning for the voice SDR; log:\n%s", log)
	}
	if !strings.Contains(log, "daemon: nothing is configured to decode") {
		t.Errorf("no nothing-to-decode summary; log:\n%s", log)
	}
	var surfaced bool
	for _, w := range d.StartupWarnings() {
		if strings.Contains(w, `"mock-00" is open but nothing`) {
			surfaced = true
		}
	}
	if !surfaced {
		t.Errorf("idle-SDR warning not surfaced to the console; warnings: %v", d.StartupWarnings())
	}
}

// TestScanListSDRIsNotIdle: the same SDR with a scan list is used.
func TestScanListSDRIsNotIdle(t *testing.T) {
	d, buf := buildIdleSDRDaemon(t, []config.ConvChannelConfig{{
		Label: "APRS", FrequencyHz: 144_800_000, Mode: "nfm",
	}})
	if len(d.convScans) == 0 {
		t.Fatal("scan list did not build a scanner")
	}
	d.warnIdleSDRs()
	log := buf.String()
	if strings.Contains(log, "is open but nothing") || strings.Contains(log, "nothing is configured to decode") {
		t.Errorf("idle warning with a scan list on the SDR; log:\n%s", log)
	}
}

func TestIdleSDRReport(t *testing.T) {
	cases := []struct {
		name    string
		in      idleSDRInput
		idle    []string
		nothing bool
	}{
		{
			name:    "voice SDR, no systems, no scan list",
			in:      idleSDRInput{entries: []idleSDREntry{{"pluto", sdr.RoleVoice}}},
			idle:    []string{"pluto"},
			nothing: true,
		},
		{
			name: "voice SDR running the scan list",
			in: idleSDRInput{entries: []idleSDREntry{{"pluto", sdr.RoleVoice}},
				scannerSerials: map[string]bool{"pluto": true}},
		},
		{
			name: "trunking uses control and voice",
			in: idleSDRInput{entries: []idleSDREntry{{"a", sdr.RoleControl}, {"b", sdr.RoleVoice}},
				trunkingSystems: 1},
		},
		{
			name: "a dedicated SDR decodes; the spare voice SDR is idle",
			in:   idleSDRInput{entries: []idleSDREntry{{"aprs", sdr.RoleDedicated}, {"spare", sdr.RoleVoice}}},
			idle: []string{"spare"},
		},
		{
			name: "wideband always has its engine",
			in:   idleSDRInput{entries: []idleSDREntry{{"wb", sdr.RoleWideband}}},
		},
		{
			name:    "no SDR open and nothing configured",
			nothing: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idle, nothing := idleSDRReport(c.in)
			var got []string
			for _, s := range idle {
				got = append(got, s.serial)
			}
			if strings.Join(got, ",") != strings.Join(c.idle, ",") {
				t.Errorf("idle = %v, want %v", got, c.idle)
			}
			if nothing != c.nothing {
				t.Errorf("nothingToDecode = %v, want %v", nothing, c.nothing)
			}
		})
	}
}

func TestSDRNotFoundHintNamesOpenSDRs(t *testing.T) {
	if got := sdrNotFoundHint([]string{"plutosky"}); !strings.Contains(got, "open: plutosky") {
		t.Errorf("hint does not name the open SDR: %q", got)
	}
	if got := sdrNotFoundHint(nil); !strings.Contains(got, "no SDR is open") {
		t.Errorf("hint for an empty pool: %q", got)
	}
}
