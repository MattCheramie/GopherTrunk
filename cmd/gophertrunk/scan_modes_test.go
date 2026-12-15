package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Per-system scan mode (trunking.systems[].scan_mode, issue #1476), from
// the config file to the engine, the scanner status and a reload.

const scanModesYAML = `scanner:
  scan_mode: list
trunking:
  systems:
    - name: Curated
      protocol: p25
      control_channels: [851012500]
      scan_mode: list
    - name: Everything
      protocol: p25
      control_channels: [769606250]
      scan_mode: all
    - name: Default
      protocol: p25
      control_channels: [774181250]
`

// The same three systems; Curated gives up its own mode and Default takes
// one.
const scanModesChangedYAML = `scanner:
  scan_mode: list
trunking:
  systems:
    - name: Curated
      protocol: p25
      control_channels: [851012500]
    - name: Everything
      protocol: p25
      control_channels: [769606250]
      scan_mode: all
    - name: Default
      protocol: p25
      control_channels: [774181250]
      scan_mode: all
`

// A different system list: that needs a restart, and until then the
// running systems keep the modes they started with.
const scanModesOtherSystemsYAML = `scanner:
  scan_mode: list
trunking:
  systems:
    - name: Elsewhere
      protocol: p25
      control_channels: [851012500]
      scan_mode: all
`

func scanModeDaemon(t *testing.T, yaml string) (*Daemon, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	d, err := NewDaemonWithPath(cfg, path, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	if d.engine == nil {
		t.Fatal("daemon built no engine")
	}
	return d, path
}

func TestScanModesBySystem(t *testing.T) {
	got := scanModesBySystem([]config.SystemConfig{
		{Name: "Curated", ScanMode: "list"},
		{Name: "Everything", ScanMode: "all"},
		{Name: "Default"},
	})
	want := map[string]trunking.ScanMode{
		"Curated":    trunking.ScanModeList,
		"Everything": trunking.ScanModeAll,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("scanModesBySystem = %v, want %v", got, want)
	}
	// No system sets one: no map at all, so the engine and the API see
	// exactly what they saw before the key existed.
	if got := scanModesBySystem([]config.SystemConfig{{Name: "A"}, {Name: "B"}}); got != nil {
		t.Errorf("scanModesBySystem with no scan_mode set = %v, want nil", got)
	}
	if !sameScanModes(want, cloneScanModes(want)) || sameScanModes(want, nil) ||
		sameScanModes(want, map[string]trunking.ScanMode{"Curated": trunking.ScanModeAll, "Everything": trunking.ScanModeAll}) ||
		sameScanModes(want, map[string]trunking.ScanMode{"Curated": trunking.ScanModeList, "Other": trunking.ScanModeAll}) {
		t.Error("sameScanModes does not compare systems and modes")
	}
}

func cloneScanModes(m map[string]trunking.ScanMode) map[string]trunking.ScanMode {
	out := make(map[string]trunking.ScanMode, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// The regression for issue #1476, from the config file to the grant gate:
// with scanner.scan_mode list, a system that sets scan_mode all follows a
// talkgroup whose Scan flag is off, and after the global mode is flipped
// to all a system that sets scan_mode list still drops one. Before the key
// existed it was dropped on load without a word, so every system was gated
// by the global mode.
//
// The test daemon has no voice SDR, so nothing is tuned; the engine's
// activity tracker records every grant that passed the gates.
func TestDaemonGatesGrantsByPerSystemScanMode(t *testing.T) {
	d, _ := scanModeDaemon(t, scanModesYAML)
	for id := uint32(100); id < 110; id++ {
		d.talkgroups.Add(&trunking.TalkGroup{ID: id, Scan: false})
	}
	grant := func(system string, tg uint32) {
		d.engine.HandleGrant(trunking.Grant{
			System: system, Protocol: "p25", GroupID: tg,
			FrequencyHz: 851_000_000 + tg*12_500,
		})
	}
	passed := func() map[uint32]string {
		out := map[uint32]string{}
		for _, ac := range d.engine.ObservedCalls() {
			out[ac.Grant.GroupID] = ac.Grant.System
		}
		return out
	}

	// Global list.
	grant("Curated", 100)    // own list: dropped
	grant("Everything", 101) // own all: passes
	grant("Default", 102)    // no own mode, global list: dropped
	if got, want := passed(), (map[uint32]string{101: "Everything"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("global list: grants past the scan gate = %v, want %v", got, want)
	}

	// Global all: Curated keeps its list, Default follows the flip.
	d.engine.SetScanMode(trunking.ScanModeAll)
	grant("Curated", 103)
	grant("Default", 104)
	if got, want := passed(), (map[uint32]string{101: "Everything", 104: "Default"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("global all: grants past the scan gate = %v, want %v", got, want)
	}

	// A talkgroup heard for the first time takes its Scan flag from its
	// system's mode.
	grant("Curated", 200)
	grant("Everything", 201)
	if tg := d.talkgroups.Lookup("", 200); tg == nil || tg.Scan {
		t.Errorf("talkgroup discovered on the list system = %+v, want Scan off", tg)
	}
	if tg := d.talkgroups.Lookup("", 201); tg == nil || !tg.Scan {
		t.Errorf("talkgroup discovered on the all system = %+v, want Scan on", tg)
	}
}

func TestDaemonPerSystemScanModeReachesEngineAndStatus(t *testing.T) {
	d, _ := scanModeDaemon(t, scanModesYAML)

	wantEngine := map[string]trunking.ScanMode{
		"Curated":    trunking.ScanModeList,
		"Everything": trunking.ScanModeAll,
	}
	if got := d.engine.SystemScanModes(); !reflect.DeepEqual(got, wantEngine) {
		t.Fatalf("engine per-system scan modes = %v, want %v", got, wantEngine)
	}

	cockpit := d.newScannerCockpit()
	st := cockpit.Status()
	wantStatus := map[string]string{"Curated": "list", "Everything": "all"}
	if st.ScanMode != "list" || !reflect.DeepEqual(st.SystemScanModes, wantStatus) {
		t.Fatalf("status scan_mode = %q system_scan_modes = %v, want list and %v",
			st.ScanMode, st.SystemScanModes, wantStatus)
	}
	body, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"system_scan_modes":{"Curated":"list","Everything":"all"}`) {
		t.Errorf("GET /api/v1/scanner body lacks the per-system modes: %s", body)
	}

	// The runtime flip changes the global mode and nothing else.
	prev, err := cockpit.SetScanMode("all")
	if err != nil || prev != "list" {
		t.Fatalf("SetScanMode(all) = %q, %v; want previous list", prev, err)
	}
	st = cockpit.Status()
	if st.ScanMode != "all" || !reflect.DeepEqual(st.SystemScanModes, wantStatus) {
		t.Errorf("after the flip: scan_mode = %q system_scan_modes = %v, want all and %v",
			st.ScanMode, st.SystemScanModes, wantStatus)
	}
}

// A config without the key reports no per-system modes, and the status
// body has no such field: the API reads as it did before.
func TestDaemonWithoutPerSystemScanModeIsUnchanged(t *testing.T) {
	d, _ := scanModeDaemon(t, reloadInitialYAML)
	if got := d.engine.SystemScanModes(); got != nil {
		t.Errorf("engine per-system scan modes = %v, want none", got)
	}
	st := d.newScannerCockpit().Status()
	if st.SystemScanModes != nil {
		t.Errorf("status system_scan_modes = %v, want none", st.SystemScanModes)
	}
	body, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "system_scan_modes") {
		t.Errorf("status body carries system_scan_modes with none configured: %s", body)
	}
}

func TestDaemonReloadAppliesPerSystemScanMode(t *testing.T) {
	d, path := scanModeDaemon(t, scanModesYAML)

	// Nothing changed: nothing reported.
	summary, err := d.Reload()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if strings.Contains(summary, "scan_mode") {
		t.Errorf("reload of an unchanged file reported a scan mode change: %q", summary)
	}

	if err := os.WriteFile(path, []byte(scanModesChangedYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	applied, restartRequired, err := d.reloadFrom(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !contains(applied, "trunking.systems.scan_mode") {
		t.Errorf("applied = %v, want trunking.systems.scan_mode in it", applied)
	}
	if contains(restartRequired, "trunking.systems.scan_mode") || contains(restartRequired, "trunking.systems") {
		t.Errorf("restart required = %v, want no trunking entry", restartRequired)
	}
	want := map[string]trunking.ScanMode{
		"Everything": trunking.ScanModeAll,
		"Default":    trunking.ScanModeAll,
	}
	if got := d.engine.SystemScanModes(); !reflect.DeepEqual(got, want) {
		t.Errorf("engine per-system scan modes after reload = %v, want %v", got, want)
	}
}

func TestDaemonReloadKeepsScanModesWhenSystemsChange(t *testing.T) {
	d, path := scanModeDaemon(t, scanModesYAML)
	before := d.engine.SystemScanModes()

	if err := os.WriteFile(path, []byte(scanModesOtherSystemsYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	applied, restartRequired, err := d.reloadFrom(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if contains(applied, "trunking.systems.scan_mode") {
		t.Errorf("applied = %v: per-system scan modes applied across a changed system list", applied)
	}
	if !contains(restartRequired, "trunking.systems") {
		t.Errorf("restart required = %v, want trunking.systems in it", restartRequired)
	}
	if got := d.engine.SystemScanModes(); !reflect.DeepEqual(got, before) {
		t.Errorf("engine per-system scan modes = %v, want the ones it started with %v", got, before)
	}
}
