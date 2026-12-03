package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// Saying so when an SDR is open but nothing will decode with it (#1329).
//
// A role: voice SDR is used by two things only: the trunking engine, which
// tunes it to call grants, and the conventional scanner, which runs the
// scan list on it. A config with no trunking.systems and no
// scanner.conventional channels opens the SDR, starts the web console, and
// then does nothing, and until now it said nothing: the #1329 reporter ran
// a PlutoSky (role: voice) for four minutes with systems=0 and the 144.8 MHz
// test channel in the aprs: section (pointed at an RTL-SDR that was not
// plugged in) instead of the scan list, and the log held no line that named
// the problem. These warnings name it at start-up, per SDR, with the section
// that would use it.

// configGuideURL is the page that explains which section uses which SDR.
const configGuideURL = "https://gophertrunk.org/config-structure.html"

// idleSDRInput is what decides whether each open SDR has a consumer.
type idleSDRInput struct {
	// entries are the pool's open SDRs.
	entries []idleSDREntry
	// trunkingSystems is the number of trunking systems built. Any system
	// can use the control SDR (control channel) and the voice SDRs (grants).
	trunkingSystems int
	// scannerSerials are the SDRs a conventional scanner runs on.
	scannerSerials map[string]bool
}

type idleSDREntry struct {
	serial string
	role   sdr.Role
}

// idleSDR is one open SDR nothing will decode with, and why.
type idleSDR struct {
	serial string
	role   sdr.Role
	msg    string
}

// idleSDRReport returns the SDRs nothing will use, and whether the config
// decodes nothing at all. Wideband and dedicated SDRs always have a consumer
// (their engine or their single-channel decoder), so they are never idle.
func idleSDRReport(in idleSDRInput) (idle []idleSDR, nothingToDecode bool) {
	used := 0
	for _, e := range in.entries {
		if sdrHasConsumer(e, in) {
			used++
			continue
		}
		idle = append(idle, idleSDR{serial: e.serial, role: e.role, msg: idleSDRMessage(e)})
	}
	nothingToDecode = used == 0 && in.trunkingSystems == 0 && len(in.scannerSerials) == 0
	return idle, nothingToDecode
}

func sdrHasConsumer(e idleSDREntry, in idleSDRInput) bool {
	if in.scannerSerials[e.serial] {
		return true
	}
	switch e.role {
	case sdr.RoleWideband, sdr.RoleDedicated:
		return true
	case sdr.RoleControl, sdr.RoleVoice, sdr.RoleAuto:
		return in.trunkingSystems > 0
	}
	return false
}

func idleSDRMessage(e idleSDREntry) string {
	var what string
	switch e.role {
	case sdr.RoleVoice:
		what = "a role: voice SDR follows trunking call grants (trunking.systems: none configured) " +
			"and runs the scan list (scanner.conventional: no channels on this SDR)"
	case sdr.RoleControl:
		what = "a role: control SDR follows a trunking control channel (trunking.systems: none configured)"
	default:
		what = fmt.Sprintf("a role: %s SDR is used by trunking.systems (none configured) "+
			"or the scan list (scanner.conventional: no channels on this SDR)", e.role)
	}
	return fmt.Sprintf("sdr: %q is open but nothing in this config will decode with it: %s. "+
		"To scan channels on it, add scanner.conventional entries (frequency_hz + mode). "+
		"To give it to a single-channel decoder such as aprs, pocsag or ais, set that section's serial: %q. "+
		"It stays available to the Spectrum view and Signal Lab. See %s",
		e.serial, what, e.serial, configGuideURL)
}

// nothingToDecodeMessage is the summary WARN for a config that decodes
// nothing at all.
const nothingToDecodeMessage = "daemon: nothing is configured to decode: no trunking.systems, no " +
	"scanner.conventional channels, no wideband channels, and no single-channel decoder " +
	"(aprs, pocsag, ais, …) has its SDR. The web console runs, but no call will be heard or " +
	"recorded until one of those sections uses an open SDR. See " + configGuideURL

// warnIdleSDRs logs (and surfaces in the console's warnings) every open SDR
// nothing will decode with, and the summary when nothing decodes at all.
func (d *Daemon) warnIdleSDRs() {
	in := idleSDRInput{
		trunkingSystems: len(d.systems),
		scannerSerials:  map[string]bool{},
	}
	for _, cs := range d.convScans {
		in.scannerSerials[cs.DeviceSerial()] = true
	}
	if d.pool != nil {
		for _, e := range d.pool.Entries() {
			in.entries = append(in.entries, idleSDREntry{serial: e.Info.Serial, role: e.Role})
		}
	}
	// A wideband scan list (d.wbConvScans) runs on a wideband SDR, which
	// already counts as used; it still means something decodes.
	if len(d.wbConvScans) > 0 && len(in.scannerSerials) == 0 {
		in.scannerSerials["wideband"] = true
	}
	idle, nothing := idleSDRReport(in)
	for _, s := range idle {
		d.log.Warn(s.msg, "serial", s.serial, "role", s.role.String())
		d.addWarning(s.msg)
	}
	if nothing {
		d.log.Warn(nothingToDecodeMessage, "open_sdrs", openSDRSerialsOf(in.entries))
		d.addWarning(nothingToDecodeMessage)
	}
}

func openSDRSerialsOf(entries []idleSDREntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.serial)
	}
	sort.Strings(out)
	return out
}

// openSDRSerials lists the serials of every open SDR, sorted, for a
// "SDR not found" line to name what IS there.
func (d *Daemon) openSDRSerials() []string {
	if d.pool == nil {
		return nil
	}
	var entries []idleSDREntry
	for _, e := range d.pool.Entries() {
		entries = append(entries, idleSDREntry{serial: e.Info.Serial})
	}
	return openSDRSerialsOf(entries)
}

// sdrNotFoundHint is the tail of a single-channel decoder's "SDR not found"
// line: which SDRs are open, so a section pointed at an unplugged dongle
// shows what its serial could name instead.
func sdrNotFoundHint(open []string) string {
	if len(open) == 0 {
		return "no SDR is open; check the cable, or that sdr.devices / sdr.iio / sdr.soapy_remote names it"
	}
	return "this section's serial must name an open SDR (open: " + strings.Join(open, ", ") +
		"); a section's SDR is its own and nothing else tunes it"
}
