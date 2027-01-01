package sdr

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// PoolEntry tracks a single discovered-and-opened device along with its role.
//
// Hint carries the per-device tuning the pool applied at Open time so a
// later Snapshot can render gain/PPM/bias-tee state without having to
// query the underlying chip.
// deviceRateTolerance is how far a device's actual rate may sit from its
// per-device sample_rate before the pool refuses it: 0.5 %, far above the
// ppm-level rounding of a fractional resampler and far below the gap between
// any two rates a table-driven radio (AirspyHF) offers.
const deviceRateTolerance = 0.005

// checkDeviceRate verifies a device honoured its per-device sample_rate
// (issue #1260). The pool-wide rate is trusted as before, but a per-device
// rate exists precisely for radios with a short rate table, and an AirspyHF
// silently snaps a request to its nearest advertised rate: a scanner built for
// 900 kS/s on a radio running 912 kS/s mis-sizes every filter. Refusing the
// device with both rates named beats a radio that decodes nothing. Devices
// that cannot report their actual rate are trusted.
func checkDeviceRate(dev Device, want uint32) error {
	ar, ok := dev.(interface{ ActualSampleRate() (uint32, error) })
	if !ok {
		return nil
	}
	got, err := ar.ActualSampleRate()
	if err != nil || got == 0 {
		return nil
	}
	if diff := float64(got) - float64(want); diff > deviceRateTolerance*float64(want) || -diff > deviceRateTolerance*float64(want) {
		return fmt.Errorf("sample_rate %d S/s requested but the device runs at %d S/s; set sample_rate to one the device supports", want, got)
	}
	return nil
}

// deviceOwnRate is the rate dev runs at, or 0 when it cannot say.
func deviceOwnRate(dev Device) uint32 {
	ar, ok := dev.(interface{ ActualSampleRate() (uint32, error) })
	if !ok {
		return 0
	}
	r, err := ar.ActualSampleRate()
	if err != nil {
		return 0
	}
	return r
}

// SampleRateHz is the rate this entry's device was programmed at: its own
// Hint.SampleRateHz when set (issue #1260), else poolRate.
func (e *PoolEntry) SampleRateHz(poolRate uint32) uint32 {
	if e != nil && e.Hint.SampleRateHz != 0 {
		return e.Hint.SampleRateHz
	}
	return poolRate
}

type PoolEntry struct {
	Driver Driver
	Device Device
	Info   Info
	Role   Role
	Hint   Hint
	// rateHz is the sample rate the pool programmed on Device at open /
	// reacquire (its own Hint.SampleRateHz, else the pool's shared rate).
	// Reported in the status snapshot so an operator can confirm each SDR's
	// rate (#1411); zero for entries built outside OpenWith.
	rateHz uint32
	// generation counts the Reacquires that replaced Device. absentGen is
	// its value at the watchdog's latest pass that found the serial missing
	// from the bus: the two are equal exactly when the handle in Device was
	// opened before that pass, and so went with the device (#1613). Both
	// are guarded by the pool's mu.
	generation uint64
	absentGen  uint64
}

// Snapshot returns the wire-format status payload for this entry. Used
// by the API's GET /api/v1/devices handler and the bus payload on the
// sdr.attached / sdr.detached events.
//
// attached == true is the normal "device is in the pool" case; the
// detached snapshot published by Pool.Close passes false.
func (e *PoolEntry) Snapshot(attached bool) SDRStatus {
	st := SDRStatus{
		Driver:       e.Info.Driver,
		Index:        e.Info.Index,
		Serial:       e.Info.Serial,
		Manufacturer: e.Info.Manufacturer,
		Product:      e.Info.Product,
		TunerName:    e.Info.TunerName,
		Role:         e.Role.String(),
		Attached:     attached,
		SampleRateHz: e.rateHz,
		PPM:          e.Hint.PPM,
		BiasTee:      e.Hint.BiasTee,
		Gains:        append([]int(nil), e.Info.Gains...),
	}
	if e.Hint.gainSet {
		st.GainTenthDB = e.Hint.Gain
		st.GainAuto = e.Hint.Gain < 0
	} else {
		st.GainAuto = true
	}
	return st
}

// Pool holds a fleet of opened SDR devices and assigns roles.
type Pool struct {
	mu      sync.RWMutex
	entries []*PoolEntry
	log     *slog.Logger
	bus     *events.Bus
	// wrapDevice, when set (via PoolOpenOptions.WrapDevice), wraps every device
	// the moment it is opened — in OpenWith and in Reacquire alike — so a
	// systemwide stage such as the sdr.input_sample_rate pre-decimator applies to
	// every source and survives a USB-disconnect reacquire. A func rather than a
	// concrete type keeps the pool free of a dependency on the wrapper package
	// (which itself imports this one).
	wrapDevice func(Device) Device

	// reacqMu guards reacqLocks, one lock per serial that serialises
	// Reacquire for that SDR, and onReacquire, the listeners told of each
	// handle a Reacquire puts in the pool.
	reacqMu     sync.Mutex
	reacqLocks  map[string]*sync.Mutex
	onReacquire []func(serial string, dev Device)
}

// NewPool constructs an empty pool. The optional bus is used to publish
// events.KindSDRAttached / events.KindSDRDetached as devices come and
// go; pass nil to disable that side effect (tests and the
// `gophertrunk sdr list` CLI both run without a bus).
func NewPool(logger *slog.Logger) *Pool {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pool{log: logger}
}

// SetBus attaches an events bus so the pool can publish attach/detach
// events. Idempotent; passing nil silently disables publishing.
func (p *Pool) SetBus(bus *events.Bus) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bus = bus
}

// Hint guides role assignment when opening devices. Match by serial first;
// fall back to first-found.
//
// PPM, Gain, and BiasTee carry per-device tuning that Pool.Open
// applies once the device is opened. Gain follows the Device.SetGain
// convention: a negative value selects automatic gain control. PPM
// is in parts-per-million; 0 is fine for the TCXO-equipped NESDR
// Smart v5 and similar dongles.
type Hint struct {
	Serial string
	Role   Role
	// Dedicated marks a serial a single-channel decoder section pins to
	// its own frequency (#1316). The device opens with RoleDedicated
	// whatever Role says, so no by-role consumer can take it; a
	// configured control / voice / wideband role is logged as ignored.
	Dedicated bool
	PPM       int
	Gain      int // tenths of dB; negative = auto
	BiasTee   bool
	// NarrowbandFilter engages the HackRF Pro's switchable narrowband
	// anti-alias filter after open. Ignored (with a warning) on devices
	// that don't implement NarrowbandFilterer.
	NarrowbandFilter bool
	// FPGADCBlock engages the HackRF Pro's FPGA-side DC-offset blocker
	// after open. Ignored (with a warning) on devices that don't
	// implement FPGADCBlocker.
	FPGADCBlock bool
	// RFAmp engages the front-end RF amplifier after open (the HackRF's
	// amp on the "auto" gain preset). Ignored (with a warning) on devices
	// that don't implement RFAmper.
	RFAmp bool
	// ForceBlogV4 forces RTL-SDR Blog V4 mode (28.8 MHz crystal +
	// HF/VHF/UHF input routing) on a device whose USB strings don't
	// auto-identify it as a V4, so the R828D stops mistuning by ~1.8×
	// (issue #264). ForceBlogV4Lite selects the two-band Lite variant.
	ForceBlogV4     bool
	ForceBlogV4Lite bool
	// SampleRateHz, when non-zero, programs this device at its own rate
	// instead of the pool-wide one (issue #1260: an AirspyHF tops out near
	// 912 kS/s, so it cannot share the RTL-SDRs' 2.4 MS/s). Honoured by
	// OpenWith and Reacquire alike.
	SampleRateHz uint32
	// OwnRate, with SampleRateHz zero, keeps the rate the device opened
	// at (read back through ActualSampleRate) instead of programming the
	// pool-wide one: for a radio whose rates are its own and known only
	// once it is open (an ESP-SDR board offers 16, 40, 80 MS/s or 20 and
	// below by chip). The rate found is recorded as SampleRateHz, so a
	// reacquire programs it again.
	OwnRate bool
	// GainElements overrides named gain stages after Gain is applied
	// (sdr.devices[].gain_elements, issue #1431), e.g. {"VGA": 5} on an
	// Airspy. Applied only to a device implementing GainElementSetter;
	// others log a warning and open normally. Nil = no override.
	GainElements map[string]int
	// gainSet distinguishes "Gain not configured" (apply auto) from
	// the explicit "auto" choice. The daemon sets this when it parses
	// the YAML; tests that don't care can leave Hint zero-valued and
	// pool.Open won't touch the device's gain.
	gainSet bool
}

// WithGain returns a copy of h with Gain set and the gain-set flag
// flipped so Pool.Open knows to apply it.
func (h Hint) WithGain(tenthDB int) Hint {
	h.Gain = tenthDB
	h.gainSet = true
	return h
}

// DefaultSampleRateHz mirrors librtlsdr's open-time default and is the
// rate Pool.Open programs when the caller passes 0. Matches the value
// the rtlsdr driver also programs during bring-up so the two layers
// agree on a known-good fallback.
const DefaultSampleRateHz uint32 = 2_048_000

// PoolOpenOptions parameterises Pool.OpenWith. Use this when callers
// need to engage strict mode; the historical Pool.Open(rate, hints)
// signature still works and remains the default for code paths that
// want today's open-everything behaviour.
type PoolOpenOptions struct {
	// SampleRateHz is the IQ rate to program on every opened device.
	// Zero falls back to DefaultSampleRateHz.
	SampleRateHz uint32
	// Hints carries the per-device tuning the pool applies once each
	// device is opened (PPM, gain, bias-tee, role). Hints are matched
	// to discovered devices by serial.
	Hints []Hint
	// Strict treats Hints as an allowlist: a discovered device whose
	// serial is not present in Hints is logged and skipped instead of
	// being auto-roled. The daemon engages strict mode when the user
	// has populated cfg.SDR.Devices — that's the operator's signal
	// that they want only the devices they named, not whatever else
	// happens to be on the USB bus.
	Strict bool
	// WrapDevice, when non-nil, wraps every device the moment it is opened
	// (before SetSampleRate) — in OpenWith and in every later Reacquire — so a
	// systemwide Device-boundary stage applies uniformly. Today it carries the
	// sdr.input_sample_rate pre-decimator: the wrapper programs the inner device
	// M times faster than the rate passed here and streams the M:1-decimated
	// result, so SampleRateHz stays the DECODE rate every downstream consumer
	// sees. nil (the default) opens devices unwrapped, exactly as before.
	WrapDevice func(Device) Device
}

// Open is a backwards-compatible shim over OpenWith. It preserves the
// historical "open every enumerated device" behaviour; callers that
// want allowlist semantics should construct PoolOpenOptions and call
// OpenWith directly.
func (p *Pool) Open(sampleRateHz uint32, hints []Hint) error {
	return p.OpenWith(PoolOpenOptions{SampleRateHz: sampleRateHz, Hints: hints})
}

// OpenWith enumerates every registered driver, opens the devices the
// options select, programs the IQ sample rate on each one (issue #275 —
// without this the chip streams at whatever rate its resampler powered
// up at), and assigns roles. The first opened device gets RoleControl
// unless a hint says otherwise; subsequent devices get RoleVoice.
//
// When opts.Strict is false, every discovered device is opened. A
// non-hinted device gets an auto-assigned role and runs with the
// driver's default PPM / gain.
//
// When opts.Strict is true, only devices whose serial matches a hint
// are opened. Discovered devices without a matching hint are logged at
// INFO and skipped. Hints whose serial doesn't match any discovered
// device produce a WARN. Hints with empty serial are dropped at ingest
// with a WARN — an empty-serial hint in strict mode is ambiguous (no
// way to honour an allowlist entry that doesn't name anything).
//
// Strict mode is how operators get "only the devices I listed in
// config.yaml are touched"; rtl_tcp and baseband replay always
// originate from explicit config entries, so strict mode applies to
// them uniformly. An rtl_tcp endpoint without a serial: in config is
// therefore skipped in strict mode — set serial: on the endpoint to
// keep it.
//
// A device whose SetSampleRate fails is closed and skipped — a
// wrong-rate radio produces silent decoder failures, which is worse
// than no radio at all.
func (p *Pool) OpenWith(opts PoolOpenOptions) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.entries) > 0 {
		return errors.New("pool already populated; close first")
	}

	rate := opts.SampleRateHz
	if rate == 0 {
		rate = DefaultSampleRateHz
	}
	// Remember the device wrapper so Reacquire re-wraps a re-opened device the
	// same way (a systemwide stage must survive a USB-disconnect cycle).
	p.wrapDevice = opts.WrapDevice

	type discovered struct {
		drv  Driver
		info Info
	}
	var all []discovered
	for _, drv := range Drivers() {
		infos, err := drv.Enumerate()
		if err != nil {
			p.log.Warn("driver enumerate failed", "driver", drv.Name(), "err", err)
			continue
		}
		for _, info := range infos {
			all = append(all, discovered{drv, info})
		}
	}
	if len(all) == 0 {
		return errors.New("no SDR devices discovered")
	}

	controlClaimed := false
	for _, h := range opts.Hints {
		if h.Serial == "" {
			if opts.Strict {
				p.log.Warn("ignoring hint with empty serial in strict mode; set serial: in config to use this entry",
					"role", h.Role.String())
			}
			continue
		}
		if h.Role == RoleControl && !h.Dedicated {
			controlClaimed = true
		}
	}

	// Resolve which hint configures each discovered device. Exact serial
	// matches win; an unmatched hint then falls back to an unambiguous
	// substring match so a partial serial — or one captured from a build
	// that truncated it — still binds (see matchHintSerials).
	deviceSerials := make([]string, len(all))
	for i, d := range all {
		deviceSerials[i] = d.info.Serial
	}
	hintSerials := make([]string, len(opts.Hints))
	for i, h := range opts.Hints {
		hintSerials[i] = h.Serial
	}
	hintForDevice, partialMatched := matchHintSerials(deviceSerials, hintSerials)

	hintUsed := make([]bool, len(opts.Hints))
	for di, d := range all {
		hi := hintForDevice[di]
		hinted := hi >= 0
		var hint Hint
		if hinted {
			hint = opts.Hints[hi]
		}
		if opts.Strict && !hinted {
			p.log.Info("skipping non-configured SDR; add its serial to sdr.devices to use it",
				"driver", d.drv.Name(), "serial", d.info.Serial)
			continue
		}
		if hinted && partialMatched[di] {
			p.log.Info("matched configured SDR by partial serial; use the full serial from `gophertrunk sdr list` to pin it exactly",
				"driver", d.drv.Name(), "config_serial", hint.Serial, "device_serial", d.info.Serial)
		}
		role := RoleAuto
		if hinted {
			role = hint.Role
		}
		switch {
		case hinted && hint.Dedicated:
			// Pinned to a single-channel decoder (#1316): never a control
			// or voice candidate, whatever the operator wrote. Before this
			// an `auto` APRS dongle could become THE control SDR (rigctld
			// and the CC hunter then retuned it) or a spare voice SDR
			// (the manual-tune scanner and a live hunt took it).
			if role != RoleAuto && role != RoleDedicated {
				p.log.Warn("sdr: device is pinned to a single-channel decoder; its configured role is ignored and it is reserved for that decoder",
					"driver", d.drv.Name(), "serial", d.info.Serial, "configured_role", role.String())
			}
			role = RoleDedicated
		case role == RoleAuto:
			if !controlClaimed {
				role = RoleControl
				controlClaimed = true
			} else {
				role = RoleVoice
			}
		}
		dev, err := d.drv.Open(d.info.Index)
		if err != nil {
			p.log.Error("open device failed",
				"driver", d.drv.Name(),
				"index", d.info.Index,
				"serial", d.info.Serial,
				"err", err)
			continue
		}
		if p.wrapDevice != nil {
			dev = p.wrapDevice(dev)
		}
		devRate := rate
		if hinted && hint.SampleRateHz == 0 && hint.OwnRate {
			if r := deviceOwnRate(dev); r != 0 {
				hint.SampleRateHz = r
			}
		}
		if hinted && hint.SampleRateHz != 0 {
			devRate = hint.SampleRateHz
		}
		if err := dev.SetSampleRate(devRate); err != nil {
			p.log.Error("set sample rate failed",
				"driver", d.drv.Name(), "serial", d.info.Serial, "rate_hz", devRate, "err", err)
			_ = dev.Close()
			continue
		}
		if hinted && hint.SampleRateHz != 0 {
			if err := checkDeviceRate(dev, hint.SampleRateHz); err != nil {
				p.log.Error("device cannot run at its configured sample_rate; not using it",
					"driver", d.drv.Name(), "serial", d.info.Serial, "err", err)
				_ = dev.Close()
				continue
			}
		}
		// Apply per-device tuning supplied via Hint. Failures are
		// non-fatal — the device is still usable, just possibly
		// with the driver's defaults — but they get logged so an
		// operator who put bias_tee: true in config sees that the
		// device rejected it.
		if hinted {
			p.applyHintSettings(dev, d.info, hint)
		}
		entry := &PoolEntry{Driver: d.drv, Device: dev, Info: d.info, Role: role, Hint: hint, rateHz: devRate}
		p.entries = append(p.entries, entry)
		if hinted {
			hintUsed[hi] = true
		}
		// Include the per-device tuning in the open log so an
		// operator can grep the boot log to confirm the value they
		// put in config.yaml actually landed on this serial (issue
		// #264 surfaced as "ppm of -4 is not adopted" because the
		// device that received the SetPPM call wasn't the one
		// driving cchunt).
		p.log.Info("device opened",
			"driver", d.drv.Name(),
			"serial", d.info.Serial,
			"role", role.String(),
			"rate_hz", devRate,
			"ppm", hint.PPM,
			"bias_tee", hint.BiasTee)
		p.logTunerDiag(dev, d.info)
		p.publish(events.KindSDRAttached, entry.Snapshot(true))
	}
	for hi, h := range opts.Hints {
		if h.Serial == "" || hintUsed[hi] {
			continue
		}
		p.log.Warn("configured SDR not present on the bus; check the cable / dmesg / lsusb",
			"serial", h.Serial)
	}
	if len(p.entries) == 0 {
		return errors.New("no SDR devices opened")
	}
	return nil
}

func (p *Pool) Entries() []*PoolEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]*PoolEntry, len(p.entries))
	copy(out, p.entries)
	return out
}

// Snapshot returns a status payload for every entry currently in the
// pool. Safe to call concurrently with Open / Close.
func (p *Pool) Snapshot() []SDRStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]SDRStatus, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, e.Snapshot(true))
	}
	return out
}

// FirstByRole returns the first device with the given role, or nil.
func (p *Pool) FirstByRole(r Role) *PoolEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, e := range p.entries {
		if e.Role == r {
			return e
		}
	}
	return nil
}

// AllByRole returns every device with the given role.
func (p *Pool) AllByRole(r Role) []*PoolEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*PoolEntry
	for _, e := range p.entries {
		if e.Role == r {
			out = append(out, e)
		}
	}
	return out
}

// FindBySerial returns the entry whose info.Serial matches, or nil.
// Used by the demod-pipeline composer to look up a Voice device that
// the engine has just bound to a call.
func (p *Pool) FindBySerial(serial string) *PoolEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	target := serialKey(serial)
	for _, e := range p.entries {
		if serialKey(e.Info.Serial) == target {
			return e
		}
	}
	return nil
}

func serialKey(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ToLower(s)
	switch {
	case strings.HasPrefix(s, "airspy sn:"):
		return strings.TrimPrefix(s, "airspy sn:")
	case strings.HasPrefix(s, "airspy_sn:"):
		return strings.TrimPrefix(s, "airspy_sn:")
	default:
		return s
	}
}

// minPartialSerialLen is the shortest configured serial allowed to bind a
// device via the substring fallback in matchHintSerials. Short serials
// (the RTL-SDR "00000001" style, or test fixtures like "S1"/"V4") must
// match exactly; only a reasonably distinctive fragment may match a
// longer device serial, which keeps the fallback from grabbing the wrong
// dongle. HackRF serials are 32 hex digits, so a tail or the 16-digit
// prefix older builds displayed comfortably clears this bar.
const minPartialSerialLen = 6

// matchHintSerials decides which hint configures each discovered device.
// It returns hintForDevice (one entry per device — the index into
// hintSerials of the matching hint, or -1) and partialMatched (whether
// that binding came from the substring fallback rather than an exact
// match, for logging).
//
// Exact normalized-serial matches are resolved first so existing configs
// behave identically. Each hint still unmatched then binds to a device
// only when its serial is a substring of exactly one still-unmatched
// device serial — an unambiguous partial match. This lets an operator put
// just the distinctive tail of a long serial in config, and recovers
// configs that captured a serial from a build which truncated it (the
// HackRF "0000000000000000" report fixed alongside this). Empty hint
// serials never match.
func matchHintSerials(deviceSerials, hintSerials []string) (hintForDevice []int, partialMatched []bool) {
	hintForDevice = make([]int, len(deviceSerials))
	partialMatched = make([]bool, len(deviceSerials))
	for i := range hintForDevice {
		hintForDevice[i] = -1
	}
	dk := make([]string, len(deviceSerials))
	for i, s := range deviceSerials {
		dk[i] = serialKey(s)
	}
	hk := make([]string, len(hintSerials))
	for i, s := range hintSerials {
		hk[i] = serialKey(s)
	}
	hintUsed := make([]bool, len(hintSerials))

	// Phase 1: exact matches (preserves legacy behaviour exactly).
	for i := range dk {
		for j, h := range hk {
			if h == "" || hintUsed[j] {
				continue
			}
			if dk[i] == h {
				hintForDevice[i] = j
				hintUsed[j] = true
				break
			}
		}
	}

	// Phase 2: unambiguous substring fallback for still-unmatched hints.
	for j, h := range hk {
		if h == "" || hintUsed[j] || len(h) < minPartialSerialLen {
			continue
		}
		matches := 0
		first := -1
		for i := range dk {
			if hintForDevice[i] != -1 {
				continue
			}
			if strings.Contains(dk[i], h) {
				matches++
				if first == -1 {
					first = i
				}
			}
		}
		if matches == 1 {
			hintForDevice[first] = j
			partialMatched[first] = true
			hintUsed[j] = true
		}
	}
	return hintForDevice, partialMatched
}

// applyHintSettings runs the per-device tuners after Open. Caller
// holds p.mu.
func (p *Pool) applyHintSettings(dev Device, info Info, h Hint) {
	// Force RTL-SDR Blog V4 mode first: it swaps the reference crystal
	// that the PPM correction below biases, and it must land before any
	// SetCenterFreq (the pool tunes later, when decoders bind). Idempotent
	// with the driver's USB-string auto-detect — config wins, since it
	// runs after open (issue #264).
	if h.ForceBlogV4 {
		if bf, ok := dev.(BlogV4Forcer); ok {
			if err := bf.SetBlogV4(h.ForceBlogV4Lite); err != nil {
				p.log.Warn("force blog_v4 failed", "serial", info.Serial, "err", err)
			} else {
				p.log.Info("sdr: forced RTL-SDR Blog V4 mode from config",
					"serial", info.Serial, "lite", h.ForceBlogV4Lite)
			}
		} else {
			p.log.Warn("blog_v4 override set but this driver does not support it; ignoring",
				"serial", info.Serial)
		}
	}
	if h.PPM != 0 {
		if err := dev.SetPPM(h.PPM); err != nil {
			p.log.Warn("set ppm failed", "serial", info.Serial, "ppm", h.PPM, "err", err)
		}
	}
	if h.gainSet {
		if err := dev.SetGain(h.Gain); err != nil {
			p.log.Warn("set gain failed", "serial", info.Serial, "gain", h.Gain, "err", err)
		} else if h.Gain < 0 {
			p.log.Info("sdr: gain set to automatic (AGC)", "serial", info.Serial, "role", h.Role.String())
		} else {
			// Surface the *applied* gain in dB at INFO. The driver snaps
			// h.Gain to the nearest rung on the tuner's ladder, so a
			// units mistake (gain: "32" → 3.2 dB, see parseGain) ends up
			// near the bottom of the ladder and silently deaf. Logging
			// the dB figure on the normal startup path lets the operator
			// catch it without enabling debug.
			p.log.Info("sdr: gain set",
				"serial", info.Serial,
				"role", h.Role.String(),
				"gain_db", float64(h.Gain)/10.0)
		}
	} else {
		// No explicit gain hint reached the pool. The daemon now resolves an
		// empty `gain:` to auto (-1) so this branch is normally bypassed; it
		// still fires for callers that build hints directly without a gain
		// (e.g. baseband replay / tests). The RTL-SDR driver establishes AGC
		// at open (runBringup), so this is informational, not a deafness
		// hazard — historically (issue #356) the raw driver default could
		// read deaf, which is why a specific tenth-dB value is still worth
		// surfacing for weak-signal sites.
		p.log.Info("sdr: no explicit gain hint; relying on the driver's AGC default — set a specific tenth-dB `gain:` (e.g. \"496\" = 49.6 dB) if reception is weak",
			"serial", info.Serial, "role", h.Role.String())
	}
	// Out-of-range fixed gain (#1431): applied as asked, but say why it may
	// leave the receiver deaf. Skipped when gain_elements names the stages,
	// since those are explicit.
	if h.gainSet && h.Gain >= 0 && len(h.GainElements) == 0 {
		if gw, ok := dev.(GainWarner); ok {
			if msg, warn := gw.GainWarning(h.Gain); warn {
				p.log.Warn("sdr: fixed gain is outside the documented usable range; applied as configured",
					"serial", info.Serial, "driver", info.Driver, "gain", h.Gain, "detail", msg)
			}
		}
	}
	if len(h.GainElements) > 0 {
		if gs, ok := dev.(GainElementSetter); !ok {
			p.log.Warn("sdr: gain_elements set but this driver has no per-stage gain control; ignoring it",
				"serial", info.Serial, "driver", info.Driver)
		} else if err := gs.SetGainElements(h.GainElements); err != nil {
			p.log.Warn("sdr: set gain_elements failed", "serial", info.Serial, "err", err)
		} else {
			p.log.Info("sdr: per-stage gain set",
				"serial", info.Serial, "role", h.Role.String(), "elements", h.GainElements)
		}
	}
	if h.BiasTee {
		if err := dev.SetBiasTee(true); err != nil {
			p.log.Warn("set bias_tee failed", "serial", info.Serial, "err", err)
		}
	}
	if h.NarrowbandFilter {
		if nf, ok := dev.(NarrowbandFilterer); !ok {
			p.log.Warn("narrowband_filter requested but this driver has no switchable filter (HackRF Pro only)",
				"serial", info.Serial)
		} else if err := nf.SetNarrowbandFilter(true); err != nil {
			p.log.Warn("set narrowband_filter failed", "serial", info.Serial, "err", err)
		} else {
			p.log.Info("sdr: narrowband anti-alias filter engaged (HackRF Pro)",
				"serial", info.Serial, "role", h.Role.String())
		}
	}
	if h.FPGADCBlock {
		if b, ok := dev.(FPGADCBlocker); !ok {
			p.log.Warn("fpga_dc_block requested but this driver has no FPGA DC blocker (HackRF Pro only)",
				"serial", info.Serial)
		} else if err := b.SetFPGADCBlock(true); err != nil {
			p.log.Warn("set fpga_dc_block failed", "serial", info.Serial, "err", err)
		} else {
			p.log.Info("sdr: FPGA DC-offset blocker engaged (HackRF Pro)",
				"serial", info.Serial, "role", h.Role.String())
		}
	}
	if h.RFAmp {
		if a, ok := dev.(RFAmper); !ok {
			p.log.Warn("rf_amp requested but this driver has no switchable RF amplifier",
				"serial", info.Serial)
		} else if err := a.SetRFAmp(true); err != nil {
			p.log.Warn("set rf_amp failed", "serial", info.Serial, "err", err)
		} else {
			p.log.Info("sdr: front-end RF amplifier engaged",
				"serial", info.Serial, "role", h.Role.String())
		}
	}
}

// logTunerDiag emits a per-device tuner-detection line when the driver
// supports the optional TunerDiagnoser extension. The point is to make
// the issue #264 failure self-diagnosing: ref_xtal_hz=16000000 on an
// R828D means RTL-SDR Blog V4 auto-detection missed (so the LO mistunes
// ~1.8×), while 28800000 means the V4 path armed. Manufacturer/Product
// are echoed so a blank/non-standard EEPROM string — the reason auto-
// detect misses — is visible in the same line.
func (p *Pool) logTunerDiag(dev Device, info Info) {
	td, ok := dev.(TunerDiagnoser)
	if !ok {
		return
	}
	name, v4, v4lite, xtal := td.TunerDiag()
	p.log.Info("sdr tuner detected",
		"serial", info.Serial,
		"manufacturer", info.Manufacturer,
		"product", info.Product,
		"tuner", name,
		"blog_v4", v4,
		"blog_v4_lite", v4lite,
		"ref_xtal_hz", xtal)
}

// publish is a non-blocking helper that fans an event to the optional
// bus. Caller holds p.mu (read or write — Bus.Publish is internally
// safe, and the snapshot is constructed from already-copied data).
func (p *Pool) publish(kind events.Kind, payload any) {
	if p.bus == nil {
		return
	}
	p.bus.Publish(events.Event{Kind: kind, Payload: payload})
}

func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	for _, e := range p.entries {
		p.publish(events.KindSDRDetached, e.Snapshot(false))
		if err := e.Device.Close(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Info.Serial, err))
		}
	}
	p.entries = nil
	return errors.Join(errs...)
}

// Reacquire releases the existing device handle for the given serial
// and tries to re-open the same serial against the entry's original
// driver. On success the PoolEntry's Device is swapped in place —
// Role, Hint, and serial identity are preserved, Info.Index updates to
// reflect the new enumeration — and KindSDRDetached + KindSDRAttached
// events are published so consumers (and the API/web snapshot) observe
// the swap. The configured sample rate plus the original Hint
// (PPM / gain / bias-tee) are re-applied to the fresh handle.
//
// Designed for recovery from transient USB disconnect/re-enumerate
// cycles: the kernel assigns a new device number but the dongle
// reports the same serial. The caller (typically the daemon's
// ccdecoder retry loop) drives the backoff between attempts. Closing
// the existing handle is best-effort — a dead handle's Close may
// return errors which are logged but not surfaced. See issue #345.
//
// Returns the refreshed PoolEntry on success, or an error if the
// serial is unknown to the pool, the driver re-enumerate misses the
// serial, or open / sample-rate programming fails.
func (p *Pool) Reacquire(serial string, sampleRateHz uint32) (*PoolEntry, error) {
	entry, _, err := p.reacquire(serial, sampleRateHz, false)
	return entry, err
}

// OnReacquire registers fn to be called with every handle a Reacquire puts in
// the pool, whoever asked for it: a consumer's retry loop, the voice pool, or
// the watchdog. The daemon uses it to point the serial's IQ broker at the new
// handle. Before it existed each caller had to do that itself and the watchdog
// did not, so a watchdog reopen left the broker on the handle it had just
// closed (#1613).
//
// fn runs on the reacquiring goroutine while that serial's Reacquire is still
// in progress, so calls for one serial arrive in the order the handles were
// opened. It must not call Reacquire for the same serial.
func (p *Pool) OnReacquire(fn func(serial string, dev Device)) {
	if fn == nil {
		return
	}
	p.reacqMu.Lock()
	p.onReacquire = append(p.onReacquire, fn)
	p.reacqMu.Unlock()
}

// reacquireLock returns the lock that serialises Reacquire for serial.
func (p *Pool) reacquireLock(serial string) *sync.Mutex {
	p.reacqMu.Lock()
	defer p.reacqMu.Unlock()
	if p.reacqLocks == nil {
		p.reacqLocks = make(map[string]*sync.Mutex)
	}
	l := p.reacqLocks[serial]
	if l == nil {
		l = new(sync.Mutex)
		p.reacqLocks[serial] = l
	}
	return l
}

// reacquire is Reacquire, one call at a time per serial. Two that overlapped
// (a consumer's retry loop and the watchdog) each closed the handle the other
// was opening or had just handed out.
//
// onlyIfStale is the watchdog's form: the SDR is reopened only when no
// Reacquire has replaced its handle since the watchdog last found the serial
// missing from the bus. A handle opened after that is its consumer's own
// recovery, already in use; closing it again took the stream out from under
// the wideband engine (#1613). reopened reports whether a new handle was
// opened.
func (p *Pool) reacquire(serial string, sampleRateHz uint32, onlyIfStale bool) (entry *PoolEntry, reopened bool, err error) {
	if serial == "" {
		return nil, false, errors.New("sdr: Reacquire requires a non-empty serial")
	}
	rate := sampleRateHz
	if rate == 0 {
		rate = DefaultSampleRateHz
	}
	lock := p.reacquireLock(serial)
	lock.Lock()
	defer lock.Unlock()

	// Snapshot entry identity under the lock, then drop it before the
	// slow driver enumerate / open calls (USB I/O, potentially
	// hundreds of ms). The entry itself is preserved — only its Device
	// handle and Info.Index change — so concurrent readers that hold a
	// pointer keep working; the actual handle swap is done under the
	// lock at the end.
	p.mu.RLock()
	for _, e := range p.entries {
		if e.Info.Serial == serial {
			entry = e
			break
		}
	}
	if entry == nil {
		p.mu.RUnlock()
		return nil, false, fmt.Errorf("sdr: Reacquire: serial %q not in pool", serial)
	}
	if onlyIfStale && entry.generation != entry.absentGen {
		p.mu.RUnlock()
		return entry, false, nil
	}
	drv := entry.Driver
	oldInfo := entry.Info
	hint := entry.Hint
	oldDev := entry.Device
	p.mu.RUnlock()

	// Best-effort close of the (likely dead) handle. The purego
	// Device.Close is idempotent and safe to call against a
	// transport whose USB endpoint has already disappeared.
	if oldDev != nil {
		if err := oldDev.Close(); err != nil {
			p.log.Debug("sdr: Reacquire: close of stale handle returned error",
				"serial", serial, "err", err)
		}
	}
	// Tell the bus the device went away so the API snapshot and any
	// UI can show the gap. The Attached event below republishes the
	// fresh state.
	p.publish(events.KindSDRDetached, entry.Snapshot(false))

	infos, err := drv.Enumerate()
	if err != nil {
		return nil, false, fmt.Errorf("sdr: Reacquire: %s enumerate: %w", drv.Name(), err)
	}
	var freshInfo Info
	found := false
	for _, info := range infos {
		if info.Serial == serial {
			freshInfo = info
			found = true
			break
		}
	}
	if !found {
		return nil, false, fmt.Errorf("sdr: Reacquire: serial %q not present after %s re-enumerate", serial, drv.Name())
	}

	dev, err := drv.Open(freshInfo.Index)
	if err != nil {
		return nil, false, fmt.Errorf("sdr: Reacquire: open serial %q: %w", serial, err)
	}
	if p.wrapDevice != nil {
		// Re-apply the systemwide Device-boundary stage (e.g. input_sample_rate
		// pre-decimation) to the re-opened device, as OpenWith did originally.
		dev = p.wrapDevice(dev)
	}
	if hint.SampleRateHz != 0 {
		rate = hint.SampleRateHz // the device's own rate wins, as in OpenWith
	}
	if err := dev.SetSampleRate(rate); err != nil {
		_ = dev.Close()
		return nil, false, fmt.Errorf("sdr: Reacquire: set sample rate on serial %q: %w", serial, err)
	}
	if hint.SampleRateHz != 0 {
		if err := checkDeviceRate(dev, hint.SampleRateHz); err != nil {
			_ = dev.Close()
			return nil, false, fmt.Errorf("sdr: Reacquire: serial %q: %w", serial, err)
		}
	}
	// Re-apply per-device tuning (PPM, gain, bias-tee). applyHintSettings
	// only logs failures — it is non-fatal in the original Open path and
	// stays non-fatal here for the same reason.
	p.applyHintSettings(dev, freshInfo, hint)
	p.logTunerDiag(dev, freshInfo)

	// Carry forward identity-stable Info fields (Serial, Driver,
	// Manufacturer/Product/TunerName, Gains list) but accept the
	// possibly-changed Index from the fresh enumerate.
	mergedInfo := oldInfo
	mergedInfo.Index = freshInfo.Index
	mergedInfo.Gains = freshInfo.Gains
	mergedInfo.TunerName = freshInfo.TunerName

	p.mu.Lock()
	entry.Device = dev
	entry.Info = mergedInfo
	entry.rateHz = rate
	entry.generation++
	p.mu.Unlock()

	// Tell the listeners before anyone else can reopen this serial, so the
	// handle they end up holding is the one the pool holds.
	p.reacqMu.Lock()
	listeners := slices.Clone(p.onReacquire)
	p.reacqMu.Unlock()
	for _, fn := range listeners {
		fn(serial, dev)
	}

	p.publish(events.KindSDRAttached, entry.Snapshot(true))
	p.log.Info("sdr: reacquired",
		"driver", drv.Name(), "serial", serial, "role", entry.Role.String(),
		"old_index", oldInfo.Index, "new_index", freshInfo.Index)
	return entry, true, nil
}
