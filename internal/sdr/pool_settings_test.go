package sdr

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestPoolAppliesHintSettings(t *testing.T) {
	drv := &fakeDriver{name: "fake-settings", infos: []Info{
		{Driver: "fake-settings", Index: 0, Serial: "S1"},
	}}
	registryMu.Lock()
	registry["fake-settings"] = drv
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, "fake-settings")
		registryMu.Unlock()
	})

	p := NewPool(nil)
	if err := p.Open(0, []Hint{
		Hint{Serial: "S1", PPM: 7, BiasTee: true}.WithGain(496),
	}); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	entries := p.Entries()
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	dev, ok := entries[0].Device.(*fakeDevice)
	if !ok {
		t.Fatalf("entry device is not *fakeDevice: %T", entries[0].Device)
	}
	if dev.biasTeeSets != 1 {
		t.Errorf("SetBiasTee invocations = %d, want 1", dev.biasTeeSets)
	}
	if !dev.biasTeeOn {
		t.Errorf("biasTeeOn = false, want true")
	}
}

// TestPoolForcesBlogV4FromHint pins the issue #264 override: a device
// whose USB strings don't auto-identify it as a V4 still gets SetBlogV4
// driven from config (ForceBlogV4), with the Lite flag propagated.
func TestPoolForcesBlogV4FromHint(t *testing.T) {
	drv := &fakeDriver{name: "fake-v4", infos: []Info{
		{Driver: "fake-v4", Index: 0, Serial: "V4"},
	}}
	registryMu.Lock()
	registry["fake-v4"] = drv
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, "fake-v4")
		registryMu.Unlock()
	})

	p := NewPool(nil)
	if err := p.Open(0, []Hint{{Serial: "V4", ForceBlogV4: true, ForceBlogV4Lite: true}}); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	dev := p.Entries()[0].Device.(*fakeDevice)
	if dev.blogV4Sets != 1 {
		t.Errorf("SetBlogV4 invocations = %d, want 1", dev.blogV4Sets)
	}
	if !dev.blogV4Lite {
		t.Errorf("blogV4Lite = false, want true (ForceBlogV4Lite not propagated)")
	}
}

// TestPoolSkipsBlogV4WhenHintFalse confirms the override is opt-in: no
// ForceBlogV4 means SetBlogV4 is never called, so non-V4 dongles and
// auto-detected V4s are untouched by config.
func TestPoolSkipsBlogV4WhenHintFalse(t *testing.T) {
	drv := &fakeDriver{name: "fake-no-v4", infos: []Info{
		{Driver: "fake-no-v4", Index: 0, Serial: "S3"},
	}}
	registryMu.Lock()
	registry["fake-no-v4"] = drv
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, "fake-no-v4")
		registryMu.Unlock()
	})

	p := NewPool(nil)
	if err := p.Open(0, []Hint{{Serial: "S3"}}); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	dev := p.Entries()[0].Device.(*fakeDevice)
	if dev.blogV4Sets != 0 {
		t.Errorf("SetBlogV4 called %d times when blog_v4 was false", dev.blogV4Sets)
	}
}

func TestPoolSkipsBiasTeeWhenHintFalse(t *testing.T) {
	drv := &fakeDriver{name: "fake-no-bias", infos: []Info{
		{Driver: "fake-no-bias", Index: 0, Serial: "S2"},
	}}
	registryMu.Lock()
	registry["fake-no-bias"] = drv
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, "fake-no-bias")
		registryMu.Unlock()
	})

	p := NewPool(nil)
	if err := p.Open(0, []Hint{{Serial: "S2"}}); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	dev := p.Entries()[0].Device.(*fakeDevice)
	if dev.biasTeeSets != 0 {
		t.Errorf("SetBiasTee called %d times when bias_tee was false", dev.biasTeeSets)
	}
}

// stagedDevice is a fakeDevice with per-stage gain and a gain warning, the
// optional extensions an Airspy implements (#1431).
type stagedDevice struct {
	fakeDevice
	elements map[string]int
	warnings int
}

func (d *stagedDevice) SetGainElements(m map[string]int) error { d.elements = m; return nil }
func (d *stagedDevice) GainWarning(g int) (string, bool) {
	if g >= 0 && g < 1200 {
		d.warnings++
		return "below range", true
	}
	return "", false
}

type stagedDriver struct{ dev *stagedDevice }

func (d *stagedDriver) Name() string               { return d.dev.info.Driver }
func (d *stagedDriver) Enumerate() ([]Info, error) { return []Info{d.dev.info}, nil }
func (d *stagedDriver) Open(int) (Device, error)   { return d.dev, nil }

func openStaged(t *testing.T, name string, h Hint) (*stagedDevice, string) {
	t.Helper()
	dev := &stagedDevice{fakeDevice: fakeDevice{info: Info{Driver: name, Serial: name}}}
	registryMu.Lock()
	registry[name] = &stagedDriver{dev: dev}
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, name)
		registryMu.Unlock()
	})
	var buf bytes.Buffer
	p := NewPool(slog.New(slog.NewTextHandler(&buf, nil)))
	h.Serial = name
	if err := p.Open(0, []Hint{h}); err != nil {
		t.Fatal(err)
	}
	p.Close()
	return dev, buf.String()
}

func TestPoolAppliesGainElementsAndWarnsOutOfRangeGain(t *testing.T) {
	dev, out := openStaged(t, "fake-staged-1", Hint{GainElements: map[string]int{"VGA": 5}}.WithGain(1200))
	if dev.elements["VGA"] != 5 || !strings.Contains(out, "per-stage gain set") {
		t.Errorf("gain_elements not applied: %v\n%s", dev.elements, out)
	}

	dev, out = openStaged(t, "fake-staged-2", Hint{}.WithGain(500))
	if dev.warnings != 1 || !strings.Contains(out, "outside the documented usable range") {
		t.Errorf("gain 500: warnings=%d, log:\n%s", dev.warnings, out)
	}

	// Per-stage values are explicit: no range warning for the overall gain.
	dev, _ = openStaged(t, "fake-staged-3", Hint{GainElements: map[string]int{"MIX": 15}}.WithGain(500))
	if dev.warnings != 0 {
		t.Errorf("gain 500 with gain_elements: %d warnings, want 0", dev.warnings)
	}
}

// A driver without per-stage gain (every RTL-SDR) opens normally and warns.
func TestPoolIgnoresGainElementsWithoutSupport(t *testing.T) {
	drv := &fakeDriver{name: "fake-no-stages", infos: []Info{{Driver: "fake-no-stages", Serial: "NS1"}}}
	registryMu.Lock()
	registry["fake-no-stages"] = drv
	registryMu.Unlock()
	t.Cleanup(func() {
		registryMu.Lock()
		delete(registry, "fake-no-stages")
		registryMu.Unlock()
	})
	var buf bytes.Buffer
	p := NewPool(slog.New(slog.NewTextHandler(&buf, nil)))
	if err := p.Open(0, []Hint{{Serial: "NS1", GainElements: map[string]int{"VGA": 5}}}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer p.Close()
	if len(p.Entries()) != 1 || !strings.Contains(buf.String(), "no per-stage gain control") {
		t.Errorf("entries=%d log:\n%s", len(p.Entries()), buf.String())
	}
}
