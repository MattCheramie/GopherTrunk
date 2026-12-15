package airspy

import (
	"encoding/binary"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// The #1428 reporter's two boards, side by side on one host. Board ID, part
// ID and USB Product ("AIRSPY") are identical; airspy_info tells them apart
// by these banners and rate tables (pasted in the issue).
const (
	bannerMini = "AirSpy MINI v1.0.0-rc10-0-g946184a 2016-09-19"
	bannerR2   = "AirSpy NOS v1.0.0-rc10-0-g946184a 2016-09-19"
)

func bannerReply(s string) []byte {
	b := make([]byte, versionStringMax)
	copy(b, s) // NUL-padded, as the firmware answers
	return b
}

func rateScript(rates ...uint32) []usb.CtrlExchange {
	count := make([]byte, 4)
	binary.LittleEndian.PutUint32(count, uint32(len(rates)))
	list := make([]byte, 4*len(rates))
	for i, r := range rates {
		binary.LittleEndian.PutUint32(list[4*i:], r)
	}
	return []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
		{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 0, Reply: count, N: 4},
		{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: uint16(len(rates)), Reply: list, N: 4 * len(rates)},
		{In: true, BRequest: reqSetPacking, Reply: []byte{1}, N: 1},
	}
}

// twoBoards is the reporter's bus: Mini at index 0, R2 at index 1, both
// Product "AIRSPY". Each open gets the script the board would answer.
func twoBoards(t *testing.T, opens map[string]int, script func(serial string, nth int) []usb.CtrlExchange) *usb.MockEnumerator {
	t.Helper()
	return &usb.MockEnumerator{
		Devices: []usb.Descriptor{
			{Bus: 1, Address: 4, VID: vidAirspy, PID: pidAirspy, Serial: "AIRSPY SN:637862DC2E575DD7", Product: "AIRSPY", Path: "mock/mini"},
			{Bus: 1, Address: 5, VID: vidAirspy, PID: pidAirspy, Serial: "AIRSPY SN:637862DC2E62B1D7", Product: "AIRSPY", Path: "mock/r2"},
		},
		OpenFunc: func(d usb.Descriptor) (*usb.MockTransport, error) {
			opens[d.Serial]++
			mt := usb.NewMockTransport()
			mt.Script = script(d.Serial, opens[d.Serial])
			return mt, nil
		},
	}
}

func TestEnumerateTellsMiniFromR2ByFirmwareBanner(t *testing.T) {
	opens := map[string]int{}
	enum := twoBoards(t, opens, func(serial string, _ int) []usb.CtrlExchange {
		b := bannerR2
		if serial == "AIRSPY SN:637862DC2E575DD7" {
			b = bannerMini
		}
		return []usb.CtrlExchange{{In: true, BRequest: reqVersionStringRead, Reply: bannerReply(b)}}
	})
	drv := New(enum)
	infos, err := drv.Enumerate()
	if err != nil || len(infos) != 2 {
		t.Fatalf("Enumerate = %+v, %v", infos, err)
	}
	want := []string{labelMini, labelR2}
	for i, inf := range infos {
		if inf.TunerName != want[i] {
			t.Errorf("index %d (%s): TunerName %q, want %q", i, inf.Serial, inf.TunerName, want[i])
		}
	}
	// Ordering and serials are untouched.
	if infos[0].Serial != "AIRSPY SN:637862DC2E575DD7" || infos[1].Serial != "AIRSPY SN:637862DC2E62B1D7" {
		t.Errorf("order changed: %s, %s", infos[0].Serial, infos[1].Serial)
	}
	// A second enumeration (inventory refresh) reuses the labels: no reopen.
	if _, err := drv.Enumerate(); err != nil {
		t.Fatal(err)
	}
	for s, n := range opens {
		if n != 1 {
			t.Errorf("%s opened %d times over two enumerations, want 1", s, n)
		}
	}
}

// Open labels from the rate table it already reads, so a normal open costs no
// extra control transfer for the label; the label then serves later
// enumerations.
func TestOpenLabelsFromRateTable(t *testing.T) {
	opens := map[string]int{}
	enum := twoBoards(t, opens, func(serial string, nth int) []usb.CtrlExchange {
		if nth == 1 { // Enumerate's probe: the board is busy elsewhere
			return nil
		}
		if serial == "AIRSPY SN:637862DC2E575DD7" {
			return rateScript(6_000_000, 3_000_000)
		}
		return rateScript(10_000_000, 2_500_000)
	})
	drv := New(enum)
	if _, err := drv.Enumerate(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{labelMini, labelR2} {
		dev, err := drv.Open(i)
		if err != nil {
			t.Fatalf("Open(%d): %v", i, err)
		}
		if got := dev.Info().TunerName; got != want {
			t.Errorf("Open(%d) TunerName %q, want %q", i, got, want)
		}
		if mt := dev.(*Device).t.(*usb.MockTransport); mt.Err != nil {
			t.Errorf("Open(%d) sent an unscripted transfer: %v", i, mt.Err)
		}
		defer dev.Close()
	}
	infos, err := drv.Enumerate()
	if err != nil {
		t.Fatal(err)
	}
	if infos[0].TunerName != labelMini || infos[1].TunerName != labelR2 {
		t.Errorf("enumeration after Open: %q, %q", infos[0].TunerName, infos[1].TunerName)
	}
}

// A device this process holds open is never opened a second time by
// Enumerate (exclusive on Windows and macOS); a device it cannot read keeps
// the old product-string label and is asked again next time.
func TestEnumerateNeverReopensAHeldDeviceAndFallsBack(t *testing.T) {
	opens := map[string]int{}
	enum := twoBoards(t, opens, func(serial string, nth int) []usb.CtrlExchange {
		if nth == 1 {
			return nil // banner read fails: busy in another program
		}
		return rateScript(1_000_000) // a table that settles nothing
	})
	enum.OpenFunc = func(d usb.Descriptor) (*usb.MockTransport, error) {
		opens[d.Serial]++
		mt := usb.NewMockTransport()
		if opens[d.Serial] > 1 {
			mt.Script = append(rateScript(1_000_000), usb.CtrlExchange{In: true, BRequest: reqVersionStringRead, Reply: []byte{0}})
		}
		return mt, nil
	}
	drv := New(enum)
	infos, err := drv.Enumerate()
	if err != nil {
		t.Fatal(err)
	}
	for _, inf := range infos {
		if inf.TunerName != labelR2 {
			t.Errorf("%s: unreadable banner gave %q, want the old product-string label %q", inf.Serial, inf.TunerName, labelR2)
		}
	}
	dev, err := drv.Open(0)
	if err != nil {
		t.Fatal(err)
	}
	before := opens["AIRSPY SN:637862DC2E575DD7"]
	if _, err := drv.Enumerate(); err != nil {
		t.Fatal(err)
	}
	if after := opens["AIRSPY SN:637862DC2E575DD7"]; after != before {
		t.Errorf("Enumerate opened a device this process holds (%d -> %d opens)", before, after)
	}
	if opens["AIRSPY SN:637862DC2E62B1D7"] != 2 {
		t.Errorf("the free board was asked %d times, want 2 (a failed read is not cached)", opens["AIRSPY SN:637862DC2E62B1D7"])
	}
	_ = dev.Close()
	before = opens["AIRSPY SN:637862DC2E575DD7"]
	if _, err := drv.Enumerate(); err != nil {
		t.Fatal(err)
	}
	if opens["AIRSPY SN:637862DC2E575DD7"] != before+1 {
		t.Errorf("after Close the board was not asked again")
	}
}

func TestModelLabel(t *testing.T) {
	for _, tc := range []struct {
		banner string
		rates  []uint32
		want   string
		ok     bool
	}{
		{bannerMini, nil, labelMini, true},
		{bannerR2, nil, labelR2, true},
		{"", []uint32{6_000_000, 3_000_000}, labelMini, true},
		{"", []uint32{10_000_000, 2_500_000}, labelR2, true},
		// The banner wins over a table.
		{bannerMini, []uint32{10_000_000, 2_500_000}, labelMini, true},
		// Neither settles it.
		{"", nil, "", false},
		{"AirSpy v1.0.0", []uint32{2_500_000}, "", false},
		// A word match, not a substring: "MINIMUM" is not a Mini.
		{"AirSpy MINIMUM", nil, "", false},
	} {
		got, ok := modelLabel(tc.banner, tc.rates)
		if got != tc.want || ok != tc.ok {
			t.Errorf("modelLabel(%q, %v) = %q, %v; want %q, %v", tc.banner, tc.rates, got, ok, tc.want, tc.ok)
		}
	}
}

// The HydraSDR driver shares this code and keeps its own label, with no probe.
func TestHydraEnumerationDoesNotProbe(t *testing.T) {
	opened := 0
	enum := &usb.MockEnumerator{
		Devices: []usb.Descriptor{{VID: vidHydraSDR, PID: pidHydraSDR, Serial: "H1", Product: "HydraSDR RFOne", Path: "mock/h"}},
		OpenFunc: func(usb.Descriptor) (*usb.MockTransport, error) {
			opened++
			return usb.NewMockTransport(), nil
		},
	}
	infos, err := NewHydraSDR(enum).Enumerate()
	if err != nil || len(infos) != 1 {
		t.Fatalf("Enumerate = %+v, %v", infos, err)
	}
	if infos[0].TunerName != hydraTunerName || opened != 0 {
		t.Errorf("hydra: TunerName %q, opens %d; want %q and no open", infos[0].TunerName, opened, hydraTunerName)
	}
}
