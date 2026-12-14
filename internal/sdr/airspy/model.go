package airspy

import (
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// Telling an Airspy Mini from an Airspy R2 (#1428).
//
// The two boards share VID:PID 0x1d50:0x60a1, the USB Product string
// ("AIRSPY"), the board ID and the part ID, so nothing on the USB descriptor
// tells them apart and every Mini was labelled an R2. What does differ:
//
//   - the firmware banner (vendor request VERSION_STRING_READ, the request
//     airspy_info prints): "AirSpy MINI v1.0.0-rc10-…" on a Mini,
//     "AirSpy NOS v1.0.0-rc10-…" on an R2;
//   - the sample-rate table: 6 / 3 MS/s on a Mini, 10 / 2.5 MS/s on an R2.
//
// Open settles it from the rate table it reads anyway, and asks for the
// banner only when the table does not decide it. Enumerate reads the banner
// only for a device this process does not have open: opening a device is
// exclusive on Windows (WinUSB) and macOS (USBDeviceOpen), so probing one the
// daemon is streaming would fail (harmlessly) at best. A label learned either
// way is cached by serial, so the probe runs once per device per process.
// Any failure (permissions, a device busy in another program) keeps the old
// product-string label, so enumeration can never fail because of this.

const (
	// reqVersionStringRead is libairspy's AIRSPY_VERSION_STRING_READ.
	reqVersionStringRead uint8 = 10
	// versionStringMax is how many bytes the request asks for; the banner is
	// NUL-terminated ASCII well inside it.
	versionStringMax = 255

	labelR2   = "R820T (Airspy R2)"
	labelMini = "R820T (Airspy Mini)"
)

// modelKey identifies a device across enumerations: its serial, else its
// bus path.
func modelKey(desc usb.Descriptor) string {
	if desc.Serial != "" {
		return desc.Serial
	}
	return desc.Path
}

// readVersionString reads the firmware banner over t.
func readVersionString(t usb.Transport) (string, error) {
	buf, err := t.ControlIn(reqVersionStringRead, 0, 0, versionStringMax, controlTimeoutMs)
	if err != nil {
		return "", err
	}
	if i := strings.IndexByte(string(buf), 0); i >= 0 {
		buf = buf[:i]
	}
	return strings.TrimSpace(string(buf)), nil
}

// modelLabel picks the board label from the firmware banner, then the
// sample-rate table, and reports whether either settled it. ok false means
// neither did; the caller keeps the product-string label.
func modelLabel(banner string, rates []uint32) (label string, ok bool) {
	// The banner's second word names the board: "AirSpy MINI …" / "AirSpy
	// NOS …". Match words, not substrings, so a version suffix can't match.
	for _, w := range strings.Fields(strings.ToUpper(banner)) {
		switch w {
		case "MINI":
			return labelMini, true
		case "NOS", "R2":
			return labelR2, true
		}
	}
	switch {
	case hasRates(rates, 6_000_000, 3_000_000):
		return labelMini, true
	case hasRates(rates, 10_000_000, 2_500_000):
		return labelR2, true
	}
	return "", false
}

// hasRates reports whether every rate in want is in have.
func hasRates(have []uint32, want ...uint32) bool {
	for _, w := range want {
		found := false
		for _, h := range have {
			if h == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return len(want) > 0
}

// enumeratedTunerName is Enumerate's label for desc: the cached model, else
// a one-off banner read when this process does not hold the device, else the
// product string.
func (d *Driver) enumeratedTunerName(desc usb.Descriptor) string {
	if d.hydra {
		return d.tunerName(desc.Product)
	}
	key := modelKey(desc)
	d.mu.Lock()
	label, cached := d.models[key]
	busy := d.openKeys[key] > 0
	d.mu.Unlock()
	if cached {
		return label
	}
	if busy || key == "" {
		return d.tunerName(desc.Product)
	}
	t, err := d.enum.Open(desc)
	if err != nil {
		return d.tunerName(desc.Product)
	}
	banner, err := readVersionString(t)
	_ = t.Close()
	if err != nil {
		return d.tunerName(desc.Product)
	}
	label, ok := modelLabel(banner, nil)
	if !ok {
		return d.tunerName(desc.Product)
	}
	d.rememberModel(key, label)
	return label
}

// openedTunerName is the label for a device Open holds: the rate table Open
// already read, else the firmware banner (one more control transfer, only
// when the rates did not settle it), else the product string. A settled
// label is cached for Enumerate.
func (d *Driver) openedTunerName(desc usb.Descriptor, t usb.Transport, rates []uint32) string {
	if d.hydra {
		return d.tunerName(desc.Product)
	}
	label, ok := modelLabel("", rates)
	if !ok {
		banner, err := readVersionString(t)
		if err == nil {
			label, ok = modelLabel(banner, nil)
		}
	}
	if !ok {
		return d.tunerName(desc.Product)
	}
	d.rememberModel(modelKey(desc), label)
	return label
}

func (d *Driver) rememberModel(key, label string) {
	if key == "" {
		return
	}
	d.mu.Lock()
	if d.models == nil {
		d.models = make(map[string]string)
	}
	d.models[key] = label
	d.mu.Unlock()
}

// markOpen counts a device this process holds open (delta +1 on Open, -1 on
// Close), so Enumerate never opens a second handle to it.
func (d *Driver) markOpen(key string, delta int) {
	if key == "" {
		return
	}
	d.mu.Lock()
	if d.openKeys == nil {
		d.openKeys = make(map[string]int)
	}
	d.openKeys[key] += delta
	if d.openKeys[key] <= 0 {
		delete(d.openKeys, key)
	}
	d.mu.Unlock()
}
