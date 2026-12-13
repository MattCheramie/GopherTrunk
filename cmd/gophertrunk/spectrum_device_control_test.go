package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The rig of issue #1495: two P25 Phase 1 systems whose control channels are
// 4.6 MHz apart, each decoded by its own wideband SDR, and both control
// channels inside both passbands. The system listed first is C4FM, the other
// CQPSK.
const (
	kgCCHz       = 769_606_250
	staffordCCHz = 774_181_250

	kgSDR         = "kg-mini"
	kgCentreHz    = 771_850_000
	kgRateHz      = 6_000_000
	staffordSDR   = "AIRSPY SN:637862DC2E27B1D7"
	staffordCtrHz = 772_500_000
	staffordRate  = 10_000_000
)

func overlapSystems() []trunking.System {
	return []trunking.System{
		{Name: "KG", Protocol: trunking.ProtocolP25,
			ControlChannels: []uint32{kgCCHz}, P25Phase1DemodMode: "c4fm"},
		{Name: "Stafford / Fredericksburg", Protocol: trunking.ProtocolP25,
			ControlChannels: []uint32{staffordCCHz}, P25Phase1DemodMode: "cqpsk"},
	}
}

var (
	kgRow       = deviceControl{ControlChannelHz: kgCCHz, P25Modulation: "c4fm", SymbolProto: "p25-c4fm"}
	staffordRow = deviceControl{ControlChannelHz: staffordCCHz, P25Modulation: "cqpsk", SymbolProto: "p25-cqpsk"}
)

// TestSpectrumDeviceControlOnOverlappingSystems: an SDR's row is one answer.
// The channel its symbol panels open and the receiver they open it with
// belong to the same system, and that system is the one this SDR is decoding,
// not the first one in the config whose control channel happens to be in the
// passband, and not whichever system another SDR is decoding.
func TestSpectrumDeviceControlOnOverlappingSystems(t *testing.T) {
	systems := overlapSystems()
	live := func(serial, system string, hz uint32, decoding bool) liveControlChannel {
		return liveControlChannel{Serial: serial, System: system, FreqHz: hz, Decoding: decoding}
	}
	kgLive := live(kgSDR, "KG", kgCCHz, true)
	staffordLive := live(staffordSDR, "Stafford / Fredericksburg", staffordCCHz, true)
	staffordSilent := live(staffordSDR, "Stafford / Fredericksburg", staffordCCHz, false)

	tests := []struct {
		name     string
		live     []liveControlChannel
		serial   string
		centerHz uint32
		rateHz   uint32
		want     deviceControl
	}{
		{
			// The report: nothing but the config to go on. Stafford's SDR
			// is nearer Stafford's control channel (1.68 MHz) than KG's
			// (2.89 MHz), and was labelled C4FM because KG is listed first.
			name:   "config only: the CQPSK system's SDR",
			serial: staffordSDR, centerHz: staffordCtrHz, rateHz: staffordRate,
			want: staffordRow,
		},
		{
			name:   "config only: the C4FM system's SDR",
			serial: kgSDR, centerHz: kgCentreHz, rateHz: kgRateHz,
			want: kgRow,
		},
		{
			name:   "each SDR decoding its own system",
			live:   []liveControlChannel{kgLive, staffordLive},
			serial: staffordSDR, centerHz: staffordCtrHz, rateHz: staffordRate,
			want: staffordRow,
		},
		{
			name:   "each SDR decoding its own system: the other SDR",
			live:   []liveControlChannel{kgLive, staffordLive},
			serial: kgSDR, centerHz: kgCentreHz, rateHz: kgRateHz,
			want: kgRow,
		},
		{
			// The "before" row in the report: control_channel_hz
			// 769606250, c4fm. The other system was decoding on its own
			// SDR, this SDR's tap was silent, and "the nearest channel
			// being decoded anywhere" handed this SDR the other system.
			name:   "this SDR's tap is silent while the other system decodes elsewhere",
			live:   []liveControlChannel{kgLive, staffordSilent},
			serial: staffordSDR, centerHz: staffordCtrHz, rateHz: staffordRate,
			want: staffordRow,
		},
		{
			// Nearest-to-centre is not the rule for what an SDR decodes:
			// here the other system's channel is the nearer one.
			name:   "this SDR's own channel beats a nearer one another SDR decodes",
			live:   []liveControlChannel{kgLive, staffordLive},
			serial: staffordSDR, centerHz: 770_500_000, rateHz: staffordRate,
			want: staffordRow,
		},
		{
			// One wideband SDR hunting both systems (control_hunts): its
			// row can name only one, and the channel and the labels must
			// be the same system's.
			name: "one SDR decoding both systems, nearer the CQPSK one",
			live: []liveControlChannel{
				live("shared", "KG", kgCCHz, true),
				live("shared", "Stafford / Fredericksburg", staffordCCHz, true),
			},
			serial: "shared", centerHz: 772_000_000, rateHz: staffordRate,
			want: staffordRow,
		},
		{
			name: "one SDR decoding both systems, nearer the C4FM one",
			live: []liveControlChannel{
				live("shared", "KG", kgCCHz, true),
				live("shared", "Stafford / Fredericksburg", staffordCCHz, true),
			},
			serial: "shared", centerHz: 771_500_000, rateHz: staffordRate,
			want: kgRow,
		},
		{
			name: "one SDR on both systems: the one decoding wins over the silent one",
			live: []liveControlChannel{
				live("shared", "KG", kgCCHz, true),
				live("shared", "Stafford / Fredericksburg", staffordCCHz, false),
			},
			serial: "shared", centerHz: 772_000_000, rateHz: staffordRate,
			want: kgRow,
		},
		{
			// A voice SDR decodes no control channel; it rests on the one
			// being decoded that it can see, as before.
			name:   "an SDR with no channel of its own rests on one being decoded",
			live:   []liveControlChannel{kgLive, staffordSilent},
			serial: "voice-sdr", centerHz: staffordCtrHz, rateHz: staffordRate,
			want: kgRow,
		},
		{
			name:   "a channel outside the passband is never this SDR's answer",
			live:   []liveControlChannel{live("narrow", "KG", kgCCHz, true)},
			serial: "narrow", centerHz: staffordCCHz, rateHz: 2_400_000,
			want: staffordRow,
		},
		{
			// A source that names no system: the configured system that
			// lists the frequency supplies the labels.
			name:   "a live channel with no system name is matched by frequency",
			live:   []liveControlChannel{live(staffordSDR, "", staffordCCHz, true)},
			serial: staffordSDR, centerHz: staffordCtrHz, rateHz: staffordRate,
			want: staffordRow,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveDeviceControl(systems, tc.live, tc.serial, tc.centerHz, tc.rateHz)
			if got != tc.want {
				t.Fatalf("resolveDeviceControl = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestSpectrumDeviceControlWithoutASymbolReceiver: a channel being decoded
// counts whatever its protocol, but a system with no symbol receiver gives the
// row a channel and no receiver, rather than borrowing another system's.
func TestSpectrumDeviceControlWithoutASymbolReceiver(t *testing.T) {
	systems := []trunking.System{
		{Name: "P25", Protocol: trunking.ProtocolP25, ControlChannels: []uint32{851_000_000}},
		{Name: "MPT", Protocol: trunking.ProtocolMPT1327, ControlChannels: []uint32{170_000_000}},
	}
	live := []liveControlChannel{{Serial: "ctl", System: "MPT", FreqHz: 170_000_000, Decoding: true}}
	got := resolveDeviceControl(systems, live, "ctl", 170_000_000, 2_400_000)
	want := deviceControl{ControlChannelHz: 170_000_000}
	if got != want {
		t.Fatalf("resolveDeviceControl = %+v, want %+v", got, want)
	}
}

// TestSpectrumProviderDevicesAnswerPerSDR runs the report's rig through the
// provider the API serves: two SDRs in a real pool, each behind its broker,
// and the cockpit's live channels. Each row must describe its own SDR.
func TestSpectrumProviderDevicesAnswerPerSDR(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"a.cfile", "b.cfile"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, 4096), 0o644); err != nil {
			t.Fatalf("write mock IQ: %v", err)
		}
		files = append(files, p)
	}
	sdr.Register(&sdr.MockDriver{Files: files})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := sdr.NewPool(log)
	// Strict, by serial: the driver registry belongs to the whole test
	// binary, and a driver an earlier test registered is still in it.
	if err := pool.OpenWith(sdr.PoolOpenOptions{
		SampleRateHz: 2_400_000,
		Strict:       true,
		Hints:        []sdr.Hint{{Serial: "mock-00"}, {Serial: "mock-01"}},
	}); err != nil {
		t.Fatalf("pool.OpenWith: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	// mock-00 stands in for the C4FM system's SDR, mock-01 for the CQPSK one.
	tuning := map[string][2]uint32{
		"mock-00": {kgCentreHz, kgRateHz},
		"mock-01": {staffordCtrHz, staffordRate},
	}
	brokers := map[string]*iqtap.Broker{}
	for _, e := range pool.Entries() {
		tn, ok := tuning[e.Info.Serial]
		if !ok {
			t.Fatalf("unexpected pool entry %q", e.Info.Serial)
		}
		br := iqtap.New(e.Device, 0, nil)
		_ = br.SetSampleRate(tn[1])
		_ = br.SetCenterFreq(tn[0])
		brokers[e.Info.Serial] = br
	}
	if len(brokers) != 2 {
		t.Fatalf("pool has %d entries, want 2", len(brokers))
	}

	ck := scannerCockpit{wideband: []channelHealthSource{fakeHealth{
		{System: "KG", Protocol: "p25", FreqHz: kgCCHz, Serial: "mock-00", Decoding: true},
		// The CQPSK system's tap is listening, not decoding: the state in
		// which its SDR was handed the other system.
		{System: "Stafford / Fredericksburg", Protocol: "p25", FreqHz: staffordCCHz, Serial: "mock-01"},
	}}}
	provider := newSpectrumProvider(pool, brokers, overlapSystems(), log)
	provider.liveCCs = ck.LiveControlChannels

	want := map[string]deviceControl{"mock-00": kgRow, "mock-01": staffordRow}
	devs := provider.Devices()
	if len(devs) != 2 {
		t.Fatalf("Devices() = %d rows, want 2", len(devs))
	}
	for _, d := range devs {
		got := deviceControl{ControlChannelHz: d.ControlChannelHz, P25Modulation: d.P25Modulation, SymbolProto: d.SymbolProto}
		if got != want[d.Serial] {
			t.Errorf("%s (centre %d): %+v, want %+v", d.Serial, d.CenterHz, got, want[d.Serial])
		}
	}
}

// TestScannerSystemsCarryTheirOwnSymbolReceiver: a system's row names the
// receiver its own configuration calls for. The per-system meters used to
// take it from the SDR's row, which can name only one, so a wideband SDR
// carrying a C4FM and a CQPSK system gave one of them the other's receiver.
func TestScannerSystemsCarryTheirOwnSymbolReceiver(t *testing.T) {
	systems := append(overlapSystems(), trunking.System{
		Name: "MPT", Protocol: trunking.ProtocolMPT1327, ControlChannels: []uint32{170_000_000}})
	ck := scannerCockpit{
		systems: systems,
		wideband: []channelHealthSource{fakeHealth{
			{System: "KG", Protocol: "p25", FreqHz: kgCCHz, Serial: "shared", Decoding: true},
			{System: "Stafford / Fredericksburg", Protocol: "p25", FreqHz: staffordCCHz, Serial: "shared", Decoding: true},
			{System: "MPT", Protocol: "mpt1327", FreqHz: 170_000_000, Serial: "other", Decoding: true},
		}},
	}
	want := map[string]string{
		"KG":                        "p25-c4fm",
		"Stafford / Fredericksburg": "p25-cqpsk",
		"MPT":                       "",
	}
	st := ck.Status()
	if len(st.Systems) != len(want) {
		t.Fatalf("Status().Systems = %d rows, want %d", len(st.Systems), len(want))
	}
	for _, row := range st.Systems {
		if got, ok := want[row.Name]; !ok || row.SymbolProto != got {
			t.Errorf("system %q: symbol_proto %q, want %q", row.Name, row.SymbolProto, got)
		}
	}

	// "No receiver" has to reach the client as an empty string, not as a
	// missing key: a missing key is how an older daemon answers, and the
	// client then falls back to the SDR's receiver.
	raw, err := json.Marshal(st.Systems)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if _, ok := row["symbol_proto"]; !ok {
			t.Errorf("system %v: symbol_proto key missing from the JSON", row["name"])
		}
	}
}
