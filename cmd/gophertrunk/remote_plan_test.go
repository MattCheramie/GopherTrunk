package main

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestNetworkSDRPlannedByDevicesEntry is #1404: a network SDR (rtl_tcp here,
// through the real driver against a fake server; soapy_remote, iio, ka9q_radio
// and sidecar take the same path) can be a role: wideband device with
// channels and voice taps, or a control SDR with dc_avoid, by giving it an
// sdr.devices entry with the same serial. Before, validation rejected that as
// a serial collision, and the network entries refuse role: wideband, so there
// was no way to say "this remote radio, this centre, these voice taps". It
// must also be ONE radio: one pool hint, no "configured SDR not present"
// warning for a second. A populated sdr.devices list is the operator's USB
// allowlist (#264) whether its entries are local hints or plans: an unlisted
// local dongle stays closed, while a network SDR named only in its own section
// (no plan) still opens, as network sources always have.
func TestNetworkSDRPlannedByDevicesEntry(t *testing.T) {
	wbSrv := newFakeRTLTCP(t, 0)
	ccSrv := newFakeRTLTCP(t, 0)
	plainSrv := newFakeRTLTCP(t, 0)
	sdr.Register(&fakeWidebandDriver{dev: newStreamingFake("usb-unlisted-1404")})

	cfg := config.Default()
	cfg.SDR.SampleRate = 2_400_000
	cfg.SDR.RTLTCP = []config.RTLTCPConfig{
		{Addr: wbSrv.ln.Addr().String(), Serial: "net-wb", Gain: "300"},
		{Addr: ccSrv.ln.Addr().String(), Serial: "net-cc"},
		{Addr: plainSrv.ln.Addr().String(), Serial: "net-plain"},
	}
	cfg.SDR.Devices = []config.DeviceConfig{
		// The plan for net-wb. A trailing space and a different case still
		// name the same radio, as they do in the pool.
		{Serial: "NET-WB ", Role: "wideband", CenterFreqHz: 770_781_250, VoiceTaps: 2},
		{Serial: "net-cc", Role: "control", DCAvoid: true},
	}
	cfg.Trunking.Systems = []config.SystemConfig{{Name: "KG", Protocol: "p25",
		ControlChannels: []uint32{769_606_250}}}
	cfg.Recordings.Dir = t.TempDir()
	cfg.Storage.Path = ""
	cfg.Storage.CCCacheFile = ""
	cfg.API.HTTPAddr = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config rejected: %v", err)
	}

	var logs syncBuf
	d, err := NewDaemon(cfg, "test-remote-plan", slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	if d.pool == nil {
		t.Fatalf("pool did not open:\n%s", logs.String())
	}

	wb := d.pool.FindBySerial("net-wb")
	if wb == nil || wb.Role != sdr.RoleWideband {
		t.Fatalf("net-wb pool entry = %+v, want role wideband from its sdr.devices plan", wb)
	}
	if st := wb.Snapshot(true); st.GainAuto || st.GainTenthDB != 300 {
		t.Errorf("net-wb gain = %d (auto=%v), want the rtl_tcp entry's fixed 300", st.GainTenthDB, st.GainAuto)
	}
	if len(d.widebandT2) != 1 || d.widebandT2[0].Serial() != "net-wb" {
		t.Fatalf("wideband engines = %d, want one on net-wb", len(d.widebandT2))
	}
	if got := len(d.virtualVoiceTuners); got != 2 {
		t.Errorf("virtual voice taps on net-wb = %d, want 2", got)
	}

	if cc := d.pool.FindBySerial("net-cc"); cc == nil || cc.Role != sdr.RoleControl {
		t.Fatalf("net-cc pool entry = %+v, want role control", cc)
	}
	if d.controlLOOffsetHz == 0 {
		t.Error("dc_avoid on the plan of a network control SDR applied no LO offset")
	}

	if d.pool.FindBySerial("usb-unlisted-1404") != nil {
		t.Error("an unlisted local SDR opened: a plan-only sdr.devices list must keep the USB allowlist on (#1404 follow-up)")
	}
	if d.pool.FindBySerial("net-plain") == nil {
		t.Error("a network SDR with no plan entry did not open under the USB allowlist")
	}
	if strings.Contains(logs.String(), "configured SDR not present") {
		t.Errorf("spurious missing-SDR warning for a planned radio:\n%s", logs.String())
	}
}

// config.SerialKey (validation) must equate exactly the serials the pool binds
// together (sdr.serialKey via FindBySerial): it is repeated in config because
// sdr imports config, and a drift reopens the #1404 trailing-space hole.
func TestSerialKeyMatchesPool(t *testing.T) {
	const devSerial = "Airspy SN:644064DC2B"
	sdr.Register(&fakeWidebandDriver{dev: newStreamingFake(devSerial)})
	log := slog.New(slog.DiscardHandler)
	p := sdr.NewPool(log)
	if err := p.OpenWith(sdr.PoolOpenOptions{SampleRateHz: 2_400_000,
		Hints: []sdr.Hint{{Serial: devSerial}}, Strict: true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"644064dc2b", "airspy_sn:644064DC2B ", " AIRSPY SN:644064dc2b", "644064dc2", "other"} {
		poolSame := p.FindBySerial(q) != nil
		cfgSame := config.SerialKey(q) == config.SerialKey(devSerial)
		if poolSame != cfgSame {
			t.Errorf("serial %q: pool binds it to %q = %v, config.SerialKey says %v", q, devSerial, poolSame, cfgSame)
		}
	}
}
