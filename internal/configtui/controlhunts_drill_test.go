package configtui

import "testing"

// TestControlHuntsEditableInTUI drives the sdr.devices[].control_hunts drill
// path with keystrokes (#1467): add a device, add a hunt inside it, name its
// system and set its dwell. TestEveryLeafEditable classifies kinds but never
// walks a path, so a list of structs inside a list of structs needs its own.
func TestControlHuntsEditableInTUI(t *testing.T) {
	m := newTestModel()
	m = gotoSection(m, "sdr")
	m = selectRow(t, m, "Devices")
	m = send(m, "a", "enter") // add a device and open it
	_ = m.View()
	m = selectRow(t, m, "ControlHunts")
	m = send(m, "a", "enter") // add a hunt and open it
	_ = m.View()
	m = selectRow(t, m, "System")
	m = send(m, "N", "o", "r", "t", "h", "enter")
	_ = m.View()
	m = selectRow(t, m, "DwellMs")
	m = send(m, "backspace", "3", "0", "0", "0", "enter")
	_ = m.View()
	devs := m.cfg.SDR.Devices
	if len(devs) != 1 || len(devs[0].ControlHunts) != 1 {
		t.Fatalf("devices after edit: %+v", devs)
	}
	if h := devs[0].ControlHunts[0]; h.System != "North" || h.DwellMs != 3000 {
		t.Fatalf("control hunt after edit: %+v", h)
	}
}
