// Package espsdr drives ESP32-family boards running the ESP-SDR burst
// firmware (github.com/ESPARGOS/esp-sdr) over a serial port: the chips' own
// Wi-Fi / Bluetooth receivers, read out as raw I/Q bursts.
//
// The firmware's protocol is a line protocol (one ASCII command, one reply
// line, binary data after a DATA line). This package implements it from the
// firmware's documentation and its replies; no firmware or host code from
// that project is used. Its behaviour is not tested on hardware yet.
//
// A burst is a single capture of at most a few thousand samples (16,380 on
// most chips, 205 µs at 80 MS/s), and there is a gap between bursts while
// the board sends one to the host. A device from this package therefore
// delivers one burst per chunk, with gaps between chunks: right for power
// sweeps and snapshots, and not for a decoder.
package espsdr

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ProtocolVersion is the only protocol version this package speaks, the one
// INFO reports as its second field.
const ProtocolVersion = 6

// MinimumBuild is the oldest firmware build accepted: builds before it have
// capture defects fixed between 8 and 14 November 2026 (unreliable manual
// gain on the S3 and C3, intermittent constant I/Q values on the ESP32,
// capture clock stalls on the C5 and C61). The firmware's VERSION? reply
// carries its build time.
var MinimumBuild = time.Date(2026, time.November, 14, 0, 0, 0, 0, time.UTC)

// rateCodes is the firmware's rate-code table: index = the code CAP16/CAP20
// take, value = samples per second. Code 8 is 32 MHz / 3.
var rateCodes = [...]uint32{80_000_000, 40_000_000, 20_000_000, 10_000_000, 8_000_000, 4_000_000, 16_000_000, 32_000_000, 10_666_667, 6_400_000}

// RateCode returns the firmware rate code for rate, and false for a rate the
// firmware has no code for.
func RateCode(rate uint32) (int, bool) {
	for i, r := range rateCodes {
		if r == rate {
			return i, true
		}
	}
	return 0, false
}

// Burst limits from the firmware: CAP16 / CAP20 take 256 samples up to the
// maximum INFO reports, which is 16,380 on most chips.
const (
	MinBurstSamples = 256
	maxBurstSamples = 16380
)

// Identity is what INFO says: "S3SDR 6 burst 16380".
type Identity struct {
	// Family is the chip family as the firmware names it: ESP32, C2, C3,
	// C5, C6, C61, H2, S2, S3, S31.
	Family string
	// Protocol is the protocol version, 6 for every current build.
	Protocol int
	// Mode is "burst" for the burst firmware.
	Mode string
	// MaxSamples is the longest capture the board takes.
	MaxSamples int
}

// Chip names the chip: "ESP32" or "ESP32-S3".
func (id Identity) Chip() string {
	if id.Family == "ESP32" {
		return id.Family
	}
	return "ESP32-" + id.Family
}

var infoRE = regexp.MustCompile(`^([A-Z][A-Z0-9]*)SDR ([0-9]+) ([a-z]+) ([0-9]+)$`)

// ParseInfo reads an INFO reply. It accepts only the stock firmware's form
// with protocol 6 in burst mode; anything else is ErrNotStock, naming what it
// looks like when that is known.
func ParseInfo(line string) (Identity, error) {
	m := infoRE.FindStringSubmatch(line)
	if m == nil {
		return Identity{}, notStock(line)
	}
	proto, _ := strconv.Atoi(m[2])
	n, err := strconv.Atoi(m[4])
	id := Identity{Family: m[1], Protocol: proto, Mode: m[3], MaxSamples: n}
	switch {
	case err != nil || n < MinBurstSamples || n > maxBurstSamples:
		return id, fmt.Errorf("%w: INFO %q names a capture length the firmware does not use", ErrNotStock, line)
	case proto != ProtocolVersion:
		return id, fmt.Errorf("%w: INFO %q speaks protocol %d; this driver speaks protocol %d (update the firmware, or GopherTrunk)", ErrNotStock, line, proto, ProtocolVersion)
	case id.Mode != "burst":
		return id, fmt.Errorf("%w: INFO %q is not the burst firmware", ErrNotStock, line)
	}
	return id, nil
}

// ErrNotStock is returned for a board that answers but is not running the
// stock ESP-SDR burst firmware.
var ErrNotStock = errors.New("espsdr: not the stock ESP-SDR burst firmware")

// notStock names a firmware that is known to look like an ESP-SDR board.
func notStock(line string) error {
	l := strings.ToLower(line)
	switch {
	case strings.HasPrefix(l, "widscan58"):
		return fmt.Errorf("%w: the board runs widscan58 (INFO %q)", ErrNotStock, line)
	case line == "":
		return fmt.Errorf("%w: INFO had an empty reply", ErrNotStock)
	}
	if len(line) > 80 {
		line = line[:80] + "…"
	}
	return fmt.Errorf("%w: INFO replied %q", ErrNotStock, line)
}

// Caps is the set of flags CAPS reports. The order of the flags carries no
// meaning.
type Caps map[string]bool

// ParseCaps reads a CAPS reply.
func ParseCaps(line string) (Caps, error) {
	f := strings.Fields(line)
	if len(f) == 0 || f[0] != "CAPS" {
		return nil, fmt.Errorf("espsdr: CAPS replied %q", line)
	}
	c := Caps{}
	for _, s := range f[1:] {
		c[s] = true
	}
	return c, nil
}

// Has reports whether the firmware advertises flag.
func (c Caps) Has(flag string) bool { return c[flag] }

// String lists the flags in a stable order.
func (c Caps) String() string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// Limits is the LIMITS? reply.
type Limits struct {
	// GainMin, GainMax and GainStep bound the manual gain index (a PHY
	// gain-table entry, not decibels).
	GainMin, GainMax, GainStep int
	// Bandwidth is the analog bandwidth's [minimum, maximum, step, default]
	// in MHz; HasBandwidth is false when the firmware has no characterized
	// mapping (it then reported null).
	HasBandwidth                              bool
	BandwidthMin, BandwidthMax, BandwidthStep int
	BandwidthDefault                          int
	// Rates are the sample rates CAP16 / CAP20 take, in samples per second.
	Rates []uint32
	// Bits are the precisions per I/Q component: 8 (CAP16) and 10 (CAP20).
	Bits []int
}

// ParseLimits reads a LIMITS? reply and checks it the way the firmware's
// own browser client does: every number in range, every rate one with a
// rate code, every precision 8 or 10.
func ParseLimits(line string) (Limits, error) {
	bad := func(why string) (Limits, error) {
		return Limits{}, fmt.Errorf("espsdr: LIMITS? replied %q: %s", line, why)
	}
	body, ok := strings.CutPrefix(line, "LIMITS ")
	if !ok {
		return bad("not a LIMITS line")
	}
	var raw struct {
		Gain      []int           `json:"gain"`
		Bandwidth json.RawMessage `json:"bandwidth"`
		Rates     []uint32        `json:"rates"`
		Bits      []int           `json:"bits"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return bad(err.Error())
	}
	var l Limits
	if !validRange(raw.Gain, 127) {
		return bad("gain range")
	}
	l.GainMin, l.GainMax, l.GainStep = raw.Gain[0], raw.Gain[1], raw.Gain[2]
	if s := strings.TrimSpace(string(raw.Bandwidth)); s != "" && s != "null" {
		var b []int
		if err := json.Unmarshal(raw.Bandwidth, &b); err != nil || len(b) != 4 || !validRange(b[:3], 1000) || b[0] <= 0 {
			return bad("bandwidth range")
		}
		if d := b[3]; d != 0 && (d < b[0] || d > b[1] || (d-b[0])%b[2] != 0) {
			return bad("bandwidth default")
		}
		l.HasBandwidth = true
		l.BandwidthMin, l.BandwidthMax, l.BandwidthStep, l.BandwidthDefault = b[0], b[1], b[2], b[3]
	}
	if len(raw.Rates) == 0 {
		return bad("no rates")
	}
	seen := map[uint32]bool{}
	for _, r := range raw.Rates {
		if _, ok := RateCode(r); !ok || seen[r] {
			return bad(fmt.Sprintf("rate %d", r))
		}
		seen[r] = true
	}
	l.Rates = raw.Rates
	if len(raw.Bits) == 0 {
		return bad("no precisions")
	}
	seenBits := map[int]bool{}
	for _, b := range raw.Bits {
		if (b != 8 && b != 10) || seenBits[b] {
			return bad(fmt.Sprintf("precision %d", b))
		}
		seenBits[b] = true
	}
	l.Bits = raw.Bits
	return l, nil
}

// validRange checks a [min, max, step] triple: whole numbers, 0 ≤ min ≤ max
// ≤ limit, a positive step that divides the span.
func validRange(r []int, limit int) bool {
	if len(r) != 3 {
		return false
	}
	lo, hi, step := r[0], r[1], r[2]
	return lo >= 0 && hi >= lo && hi <= limit && step > 0 && step <= max(1, hi-lo) && (hi-lo)%step == 0
}

// HasRate reports whether CAP16 / CAP20 take rate.
func (l Limits) HasRate(rate uint32) bool {
	for _, r := range l.Rates {
		if r == rate {
			return true
		}
	}
	return false
}

// HasBits reports whether the firmware captures at bits per component.
func (l Limits) HasBits(bits int) bool {
	for _, b := range l.Bits {
		if b == bits {
			return true
		}
	}
	return false
}

// GainState is the GAIN? reply: "GAIN HARDWARE -1 0 82 0" or
// "GAIN MANUAL 40 0 82 1".
type GainState struct {
	// Hardware is true while the chip's AGC sets the gain.
	Hardware bool
	// Index is the manual gain index, -1 under the AGC.
	Index int
	// Min and Max bound the index.
	Min, Max int
}

// ParseGain reads a GAIN? reply. Fields after the range are not read.
func ParseGain(line string) (GainState, error) {
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "GAIN" || (f[1] != "HARDWARE" && f[1] != "MANUAL") {
		return GainState{}, fmt.Errorf("espsdr: GAIN? replied %q", line)
	}
	idx, e1 := strconv.Atoi(f[2])
	lo, e2 := strconv.Atoi(f[3])
	hi, e3 := strconv.Atoi(f[4])
	if e1 != nil || e2 != nil || e3 != nil || lo < 0 || hi < lo {
		return GainState{}, fmt.Errorf("espsdr: GAIN? replied %q", line)
	}
	g := GainState{Hardware: f[1] == "HARDWARE", Index: idx, Min: lo, Max: hi}
	if g.Hardware {
		g.Index = -1
	}
	return g, nil
}

// Version is the VERSION? reply's record.
type Version struct {
	Revision       string `json:"revision"`
	BuildDate      string `json:"build_date"`
	BuildTimestamp string `json:"build_timestamp"`
	Profile        string `json:"profile"`
}

// ParseVersion reads a VERSION? reply.
func ParseVersion(line string) (Version, error) {
	body, ok := strings.CutPrefix(line, "VERSION ")
	if !ok {
		return Version{}, fmt.Errorf("espsdr: VERSION? replied %q", line)
	}
	var v Version
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return Version{}, fmt.Errorf("espsdr: VERSION? replied %q: %w", line, err)
	}
	return v, nil
}

// Built is when the firmware was built: its build_timestamp, or its
// build_date at midnight UTC when only that parses. ok is false when
// neither does.
func (v Version) Built() (t time.Time, ok bool) {
	if t, err := time.Parse(time.RFC3339, v.BuildTimestamp); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.DateOnly, v.BuildDate); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// Transport is the TRANSPORT? reply: the interface the board heard the
// command on, and the UART's baud rate.
type Transport struct {
	// UART is true for the chip's UART (a USB-UART bridge on the board),
	// false for its native USB.
	UART bool
	Baud int
}

// String names the transport as the firmware does.
func (t Transport) String() string {
	if t.UART {
		return fmt.Sprintf("UART at %d baud", t.Baud)
	}
	return "native USB"
}

// ParseTransport reads a TRANSPORT? reply: "TRANSPORT USB 0" or
// "TRANSPORT UART 2000000".
func ParseTransport(line string) (Transport, error) {
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != "TRANSPORT" {
		return Transport{}, fmt.Errorf("espsdr: TRANSPORT? replied %q", line)
	}
	n, err := strconv.Atoi(f[2])
	switch {
	case err != nil:
	case f[1] == "USB" && n == 0:
		return Transport{}, nil
	case f[1] == "UART" && n > 0:
		return Transport{UART: true, Baud: n}, nil
	}
	return Transport{}, fmt.Errorf("espsdr: TRANSPORT? replied %q", line)
}

// ParseRange reads a RANGE? reply: "RANGE 100 6000 1", the whole-MHz
// frequencies FREQ accepts. Accepting a frequency does not mean the radio
// receives there; the firmware reports no PLL lock.
func ParseRange(line string) (loMHz, hiMHz int, err error) {
	f := strings.Fields(line)
	if len(f) == 4 && f[0] == "RANGE" && f[3] == "1" {
		lo, e1 := strconv.Atoi(f[1])
		hi, e2 := strconv.Atoi(f[2])
		if e1 == nil && e2 == nil && lo >= 100 && hi <= 6000 && lo < hi {
			return lo, hi, nil
		}
	}
	return 0, 0, fmt.Errorf("espsdr: RANGE? replied %q", line)
}

// DataHeader is the line before a capture's samples:
// "DATA <samples> <crc32-hex> <capture-microseconds>".
type DataHeader struct {
	Samples   int
	CRC       uint32
	CaptureUS int64
}

var dataRE = regexp.MustCompile(`^DATA ([0-9]+) ([0-9a-fA-F]{1,8}) ([0-9]+)$`)

// ParseDataHeader reads a DATA line.
func ParseDataHeader(line string) (DataHeader, error) {
	m := dataRE.FindStringSubmatch(line)
	if m == nil {
		return DataHeader{}, fmt.Errorf("espsdr: expected a DATA line, got %q", line)
	}
	n, e1 := strconv.Atoi(m[1])
	crc, e2 := strconv.ParseUint(m[2], 16, 32)
	us, e3 := strconv.ParseInt(m[3], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return DataHeader{}, fmt.Errorf("espsdr: expected a DATA line, got %q", line)
	}
	return DataHeader{Samples: n, CRC: uint32(crc), CaptureUS: us}, nil
}

// ReplyError is an ERR reply.
type ReplyError struct {
	Command string
	Reply   string
}

func (e *ReplyError) Error() string {
	msg := fmt.Sprintf("espsdr: %s: board replied %q", e.Command, e.Reply)
	switch e.Code() {
	case "busy":
		msg += " (another program, on the board's other port, holds the receiver; it is free once that program sends RELEASE or stays silent for five seconds)"
	case "command":
		msg += " (the firmware does not know the command: update it)"
	}
	return msg
}

// Code is the reply's first word after ERR: "busy", "rate", "gain",
// "capture_timeout".
func (e *ReplyError) Code() string {
	f := strings.Fields(strings.TrimPrefix(e.Reply, "ERR"))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}
