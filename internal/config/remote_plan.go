package config

import (
	"fmt"
	"strings"
)

// SerialKey is how the SDR pool compares serials (sdr.serialKey): trimmed,
// lower-cased, and an Airspy "airspy sn:" / "airspy_sn:" prefix dropped.
// Config validation must compare serials the same way the pool binds them —
// it compared raw strings, so `serial: "lime-mini "` (a trailing space) passed
// the collision check and still bound to the radio (#1404). Repeated here
// rather than imported because sdr imports config; TestSerialKeyMatchesPool
// pins the two together.
func SerialKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch {
	case strings.HasPrefix(s, "airspy sn:"):
		return strings.TrimPrefix(s, "airspy sn:")
	case strings.HasPrefix(s, "airspy_sn:"):
		return strings.TrimPrefix(s, "airspy_sn:")
	}
	return s
}

// RemoteSource is one network SDR source entry (sdr.rtl_tcp, soapy_remote,
// ka9q_radio, iio, sidecar) as the device-plan rule sees it.
type RemoteSource struct {
	Path    string // e.g. "sdr.soapy_remote[0]"
	Serial  string
	Role    string
	Gain    string
	PPM     int
	BiasTee bool
	// IIO marks an sdr.iio board, whose decode rate validateIIOFields bounds.
	IIO bool
}

// RemoteSources lists the configured network sources that carry a serial.
func (c Config) RemoteSources() []RemoteSource {
	var out []RemoteSource
	for i, r := range c.SDR.RTLTCP {
		if r.Serial != "" {
			out = append(out, RemoteSource{Path: fmt.Sprintf("sdr.rtl_tcp[%d]", i), Serial: r.Serial, Role: r.Role, Gain: r.Gain, PPM: r.PPM, BiasTee: r.BiasTee})
		}
	}
	for i, s := range c.SDR.SoapyRemote {
		if s.Serial != "" {
			out = append(out, RemoteSource{Path: fmt.Sprintf("sdr.soapy_remote[%d]", i), Serial: s.Serial, Role: s.Role, Gain: s.Gain, PPM: s.PPM, BiasTee: s.BiasTee})
		}
	}
	for i, k := range c.SDR.Ka9qRadio {
		if k.Serial != "" {
			out = append(out, RemoteSource{Path: fmt.Sprintf("sdr.ka9q_radio[%d]", i), Serial: k.Serial, Role: k.Role})
		}
	}
	for i, b := range c.SDR.IIO {
		if b.Serial != "" {
			out = append(out, RemoteSource{Path: fmt.Sprintf("sdr.iio[%d]", i), Serial: b.Serial, Role: b.Role, Gain: b.Gain, IIO: true})
		}
	}
	for i, sc := range c.SDR.Sidecar {
		if sc.Serial != "" {
			out = append(out, RemoteSource{Path: fmt.Sprintf("sdr.sidecar[%d]", i), Serial: sc.Serial, Role: sc.Role, Gain: sc.Gain})
		}
	}
	return out
}

// RemotePlan reports the network source an sdr.devices entry describes, if
// any (#1404). An sdr.devices entry is normally a hint for a local USB SDR,
// but one whose serial matches a network source is that radio's PLAN instead:
// it carries everything sdr.devices can say about a radio — role (including
// wideband), center_freq_hz, channels, conventional, voice_taps,
// signalling_taps, tuner_strategy, control_hunt, group, sample_rate,
// dc_avoid, iq_correct, iq_invert, autotune — while the network entry keeps
// how to reach it (addr, driver, format, antennas, …). The two are one radio:
// the pool gets one hint for it, and the plan entry does not make the pool
// treat sdr.devices as a USB allowlist.
func (c Config) RemotePlan(d DeviceConfig) (RemoteSource, bool) {
	key := SerialKey(d.Serial)
	if key == "" {
		return RemoteSource{}, false
	}
	for _, r := range c.RemoteSources() {
		if SerialKey(r.Serial) == key {
			return r, true
		}
	}
	return RemoteSource{}, false
}

// LocalDeviceCount is the number of sdr.devices entries that hint a local
// SDR, i.e. not the plan of a network source. The pool's strict USB
// allowlist is on only when this is non-zero.
func (c Config) LocalDeviceCount() int {
	n := 0
	for _, d := range c.SDR.Devices {
		if _, plan := c.RemotePlan(d); !plan {
			n++
		}
	}
	return n
}

// validateRemotePlan checks an sdr.devices entry that plans network source r.
// The network entry keeps transport settings; the radio's role lives on the
// plan alone, and the hardware settings both may carry (gain, ppm) must not
// disagree — otherwise which one wins would depend on hint order.
func validateRemotePlan(i int, d DeviceConfig, r RemoteSource) error {
	if r.Role != "" && r.Role != d.Role {
		return fmt.Errorf("sdr.devices[%d] is the plan for %s (serial %q): set role on the sdr.devices entry only — %s has role %q, the plan %q",
			i, r.Path, d.Serial, r.Path, r.Role, d.Role)
	}
	if d.Gain != "" && r.Gain != "" && !strings.EqualFold(strings.TrimSpace(d.Gain), strings.TrimSpace(r.Gain)) {
		return fmt.Errorf("sdr.devices[%d] and %s (serial %q) set different gains (%q, %q); set it on one of them",
			i, r.Path, d.Serial, d.Gain, r.Gain)
	}
	if d.PPM != 0 && r.PPM != 0 && d.PPM != r.PPM {
		return fmt.Errorf("sdr.devices[%d] and %s (serial %q) set different ppm (%d, %d); set it on one of them",
			i, r.Path, d.Serial, d.PPM, r.PPM)
	}
	if d.BlogV4 || d.BlogV4Lite || d.NarrowbandFilter || d.FPGADCBlock {
		return fmt.Errorf("sdr.devices[%d] plans the network source %s: blog_v4 / blog_v4_lite / narrowband_filter / fpga_dc_block are USB driver settings and do nothing on a network SDR", i, r.Path)
	}
	return nil
}
