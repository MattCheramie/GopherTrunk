package serialport

import "testing"

func TestKindFromUSB(t *testing.T) {
	cases := []struct {
		vid, pid uint16
		want     Kind
	}{
		{0x303a, 0x1001, KindUSBSerialJTAG},
		{0x303a, 0x0002, KindUSBOTGCDC},
		{0x303a, 0x4531, KindNativeUSB},  // the S31 streaming firmware's vendor interface
		{0x10c4, 0xea60, KindUARTBridge}, // CP2102
		{0x1a86, 0x7523, KindUARTBridge}, // CH340
		{0x1a86, 0x55d4, KindUARTBridge}, // CH9102
		{0x0403, 0x6001, KindUARTBridge}, // FT232R
		{0x067b, 0x2303, KindUARTBridge}, // PL2303
		{0x2341, 0x0043, KindUnknown},    // an Arduino Uno
	}
	for _, c := range cases {
		if got := KindFromUSB(c.vid, c.pid); got != c.want {
			t.Errorf("KindFromUSB(%04x:%04x) = %v, want %v", c.vid, c.pid, got, c.want)
		}
	}
}

// Windows names a USB device's Enum key with its IDs; FTDI's own bus driver
// joins them with "+" instead of "&".
func TestParseUSBIDs(t *testing.T) {
	cases := []struct {
		key      string
		vid, pid uint16
		ok       bool
	}{
		{"VID_303A&PID_1001", 0x303a, 0x1001, true},
		{"VID_303A&PID_1001&MI_00", 0x303a, 0x1001, true},
		{"vid_10c4&pid_ea60", 0x10c4, 0xea60, true},
		{"VID_0403+PID_6001+A50285BI", 0x0403, 0x6001, true},
		{"ROOT_HUB30", 0, 0, false},
		{"VID_303A", 0, 0, false},
		{"VID_30&PID_1001", 0, 0, false},
	}
	for _, c := range cases {
		vid, pid, ok := parseUSBIDs(c.key)
		if ok != c.ok || (ok && (vid != c.vid || pid != c.pid)) {
			t.Errorf("parseUSBIDs(%q) = %04x, %04x, %v; want %04x, %04x, %v", c.key, vid, pid, ok, c.vid, c.pid, c.ok)
		}
	}
}
