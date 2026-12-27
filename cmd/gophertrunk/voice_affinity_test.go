package main

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

func sameSerial(s string) string { return s }

func TestVoiceSDRPreferencesFromConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Trunking.Systems = []config.SystemConfig{
		{Name: "Alpha"}, {Name: "Beta"}, {Name: "Gamma"}, {Name: "Delta"},
	}
	cfg.SDR.Devices = []config.DeviceConfig{
		{Serial: "sdr-one", Role: "wideband", ControlHunt: true, ControlSystem: "Alpha"},
		{Serial: "sdr-two", Role: "wideband", ControlHunts: []config.ControlHuntConfig{
			{System: "Beta"}, {System: "Gamma"},
		}},
		{Serial: "sdr-three", Role: "wideband", Channels: []config.DeviceChannelConfig{
			{FrequencyHz: 851_000_000, System: "Delta"},
		}},
		{Serial: "not-wideband", Role: "voice"},
	}
	got := voiceSDRPreferences(cfg, sameSerial)
	want := map[string]string{
		"Alpha": "sdr-one",
		"Beta":  "sdr-two",
		"Gamma": "sdr-two",
		"Delta": "sdr-three",
	}
	if len(got) != len(want) {
		t.Fatalf("voiceSDRPreferences = %v, want %v", got, want)
	}
	for system, serial := range want {
		if got[system] != serial {
			t.Errorf("preferred serial for %s = %q, want %q", system, got[system], serial)
		}
	}

	// The map carries the serial the open SDR reports, which is what a voice
	// tap's ParentSerial holds; an SDR that is not open is left out.
	reported := func(configured string) string {
		if configured == "sdr-three" {
			return ""
		}
		return "REPORTED:" + strings.ToUpper(configured)
	}
	got = voiceSDRPreferences(cfg, reported)
	if got["Alpha"] != "REPORTED:SDR-ONE" || got["Gamma"] != "REPORTED:SDR-TWO" {
		t.Errorf("resolved preferences = %v, want the reported serials", got)
	}
	if _, ok := got["Delta"]; ok {
		t.Errorf("Delta mapped to %q although its SDR is not open", got["Delta"])
	}

	// A lone system with control_hunt and no explicit control_system resolves
	// the same way the daemon's config validation does.
	one := config.Default()
	one.Trunking.Systems = []config.SystemConfig{{Name: "Solo"}}
	one.SDR.Devices = []config.DeviceConfig{
		{Serial: "sdr-solo", Role: "wideband", ControlHunt: true},
	}
	if got := voiceSDRPreferences(one, sameSerial); got["Solo"] != "sdr-solo" {
		t.Errorf("lone control_hunt preference = %v, want Solo -> sdr-solo", got)
	}

	// The first configured control device for a system wins.
	dup := config.Default()
	dup.Trunking.Systems = []config.SystemConfig{{Name: "Alpha"}}
	dup.SDR.Devices = []config.DeviceConfig{
		{Serial: "first", Role: "wideband", Channels: []config.DeviceChannelConfig{
			{FrequencyHz: 851_000_000, System: "Alpha"},
		}},
		{Serial: "second", Role: "wideband", ControlHunt: true, ControlSystem: "Alpha"},
	}
	if got := voiceSDRPreferences(dup, sameSerial); got["Alpha"] != "first" {
		t.Errorf("duplicate system preference = %v, want first", got)
	}
}

func TestCollectVoiceDevicesStampsWidebandParent(t *testing.T) {
	dbg := &Daemon{}
	src := widebandt2.NewChannelVoiceSource(nil, 467_912_500, "wb:wb-1:same-carrier:467912500:1")
	dbg.wbVoiceSources = []*widebandt2.ChannelVoiceSource{src}
	dbg.noteWidebandVoiceParent(src.Serial(), "wb-1")

	got := dbg.collectVoiceDevices()
	if len(got) != 1 {
		t.Fatalf("collectVoiceDevices = %d devices, want 1", len(got))
	}
	if got[0].Serial != src.Serial() || got[0].ParentSerial != "wb-1" {
		t.Errorf("VoiceDevice = %+v, want Serial %q ParentSerial wb-1", got[0], src.Serial())
	}
}

// twoWidebandDriver enumerates two streaming fakes under the serials a real
// Airspy reports ("AIRSPY SN:…"), so a config can name them in the short
// form the pool also accepts.
type twoWidebandDriver struct{ devs [2]*streamingFakeDevice }

func (f *twoWidebandDriver) Name() string { return "fakewb-affinity" }

func (f *twoWidebandDriver) Enumerate() ([]sdr.Info, error) {
	out := make([]sdr.Info, len(f.devs))
	for i, d := range f.devs {
		out[i] = sdr.Info{Driver: f.Name(), Index: i, Serial: d.serial, Gains: []int{0}}
	}
	return out, nil
}

func (f *twoWidebandDriver) Open(idx int) (sdr.Device, error) { return f.devs[idx], nil }

// TestVoicePoolPrefersTheSDRDecodingTheSystemsControlChannel is #1602 on the
// daemon's own wiring: two wideband SDRs whose spans both cover a voice
// channel, the first listed hosting King George's control channel and the
// second Stafford's. A Stafford grant must take a tap on the second SDR. The
// second SDR's serial is written in the short form ("637862dc2e8972d7") that
// the pool matches to the "AIRSPY SN:637862DC2E8972D7" the SDR reports, so
// the preference has to compare the reported form, as the taps carry it.
func TestVoicePoolPrefersTheSDRDecodingTheSystemsControlChannel(t *testing.T) {
	const (
		kgSerial       = "AIRSPY SN:637862DC2E490BD7"
		staffordSerial = "AIRSPY SN:637862DC2E8972D7"
		sampleRate     = 6_000_000
		voiceHz        = 771_106_250 // inside both SDRs' spans
	)
	sdr.Register(&twoWidebandDriver{devs: [2]*streamingFakeDevice{
		newStreamingFake(kgSerial), newStreamingFake(staffordSerial),
	}})

	log := slog.New(slog.DiscardHandler)
	cfg := config.Config{
		Trunking: config.TrunkingConfig{Systems: []config.SystemConfig{
			{Name: "King George"}, {Name: "Stafford"},
		}},
		SDR: config.SDRConfig{
			SampleRate: sampleRate,
			Devices: []config.DeviceConfig{
				{
					Serial: kgSerial, Role: "wideband", CenterFreqHz: 771_850_000, VoiceTaps: 2,
					Channels: []config.DeviceChannelConfig{{FrequencyHz: 769_606_250, System: "King George"}},
				},
				{
					Serial: "637862dc2e8972d7", Role: "wideband", CenterFreqHz: 772_500_000, VoiceTaps: 2,
					Channels: []config.DeviceChannelConfig{{FrequencyHz: 774_181_250, System: "Stafford"}},
				},
			},
		},
	}

	d := &Daemon{pool: sdr.NewPool(log)}
	if err := d.pool.OpenWith(sdr.PoolOpenOptions{
		SampleRateHz: sampleRate,
		Hints: []sdr.Hint{
			{Serial: kgSerial, Role: sdr.RoleWideband},
			{Serial: "637862dc2e8972d7", Role: sdr.RoleWideband},
		},
		Strict: true,
	}); err != nil {
		t.Fatalf("pool open: %v", err)
	}
	d.wrapIQBrokers(cfg, log)
	if err := d.buildVirtualVoiceTuners(cfg, log); err != nil {
		t.Fatalf("buildVirtualVoiceTuners: %v", err)
	}
	vp := d.buildVoicePool(cfg)

	kgTap := "wb:" + kgSerial + ":tap-0"
	staffordTap := "wb:" + staffordSerial + ":tap-0"

	free := vp.FindFreeForFrequencyForSystem(voiceHz, "Stafford")
	if free == nil || free.Serial != staffordTap {
		t.Fatalf("Stafford grant took %v, want %s (the SDR decoding Stafford's control channel)", free, staffordTap)
	}
	if free := vp.FindFreeForFrequencyForSystem(voiceHz, "King George"); free == nil || free.Serial != kgTap {
		t.Fatalf("King George grant took %v, want %s", free, kgTap)
	}
	// A system no wideband SDR decodes keeps the first-fit order.
	if free := vp.FindFreeForFrequencyForSystem(voiceHz, "Elsewhere"); free == nil || free.Serial != kgTap {
		t.Fatalf("unmapped system took %v, want first-fit %s", free, kgTap)
	}

	// Both of Stafford's taps busy: the next Stafford grant falls back to the
	// other SDR rather than being dropped.
	for _, dev := range vp.Devices() {
		if strings.HasPrefix(dev.Serial, "wb:"+staffordSerial+":tap-") {
			if _, err := vp.Bind(dev, trunking.Grant{System: "Stafford", FrequencyHz: voiceHz}, nil, time.Now()); err != nil {
				t.Fatalf("bind %s: %v", dev.Serial, err)
			}
		}
	}
	if free := vp.FindFreeForFrequencyForSystem(voiceHz, "Stafford"); free == nil || free.Serial != kgTap {
		t.Fatalf("Stafford grant with its own taps busy took %v, want fallback %s", free, kgTap)
	}
}
