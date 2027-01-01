package main

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/alerts"
	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/api/rigctld"
	"github.com/MattCheramie/GopherTrunk/internal/autotune"
	"github.com/MattCheramie/GopherTrunk/internal/broadcast"
	"github.com/MattCheramie/GopherTrunk/internal/config"
	gtdiag "github.com/MattCheramie/GopherTrunk/internal/diag"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/narrowband"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/hunt"
	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/metrics"
	"github.com/MattCheramie/GopherTrunk/internal/radioreference"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/ccdecoder"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/cchunt"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/dmrlcn"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/transcribe"

	adsbbeast "github.com/MattCheramie/GopherTrunk/internal/radio/adsb/beast"
	adsbppm "github.com/MattCheramie/GopherTrunk/internal/radio/adsb/ppm"
	aisgmsk "github.com/MattCheramie/GopherTrunk/internal/radio/ais/gmsk"
	aprsafsk "github.com/MattCheramie/GopherTrunk/internal/radio/aprs/afsk"
	dscffsk "github.com/MattCheramie/GopherTrunk/internal/radio/dsc/ffsk"
	fleetsyncafsk "github.com/MattCheramie/GopherTrunk/internal/radio/fleetsync/afsk"
	lorapkg "github.com/MattCheramie/GopherTrunk/internal/radio/lora"
	"github.com/MattCheramie/GopherTrunk/internal/radio/lora/lorawan"
	lorarx "github.com/MattCheramie/GopherTrunk/internal/radio/lora/receiver"
	m17rx "github.com/MattCheramie/GopherTrunk/internal/radio/m17/receiver"
	mdc1200afsk "github.com/MattCheramie/GopherTrunk/internal/radio/mdc1200/afsk"
	flexrx "github.com/MattCheramie/GopherTrunk/internal/radio/pager/flex/receiver"
	pocsagrx "github.com/MattCheramie/GopherTrunk/internal/radio/pager/pocsag/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/baseband"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/decimate"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iio"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/ka9qradio"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtltcp"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/sidecar"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/soapyremote"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/wbvoice"
	"github.com/MattCheramie/GopherTrunk/internal/sigfollow"
	"github.com/MattCheramie/GopherTrunk/internal/storage"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"github.com/MattCheramie/GopherTrunk/internal/voice"
	"github.com/MattCheramie/GopherTrunk/internal/voice/ambe2"
	"github.com/MattCheramie/GopherTrunk/internal/voice/composer"
	"github.com/MattCheramie/GopherTrunk/internal/voice/cryptocap"
	"github.com/MattCheramie/GopherTrunk/internal/voice/mbe"
	"github.com/MattCheramie/GopherTrunk/internal/voice/player"
	"github.com/MattCheramie/GopherTrunk/internal/voice/toneout"
	gtweb "github.com/MattCheramie/GopherTrunk/web"
	configbuilderweb "github.com/MattCheramie/GopherTrunk/web/configbuilder"
	rfscopeweb "github.com/MattCheramie/GopherTrunk/web/rfscope"
	siglabweb "github.com/MattCheramie/GopherTrunk/web/siglab"
)

// firstNonEmptyStr returns the first non-empty (after trimming) string of
// its arguments, or "" when all are blank. Used to layer env-var RR
// credentials over the config file values.
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// parseGain converts a config.DeviceConfig.Gain value to a tenths-
// of-dB integer suitable for sdr.Device.SetGain. Accepts:
//
//	"auto" / "AUTO" / ""        →  -1 (automatic)
//	"49.6" or "49,6"            →  496
//	"496"                       →  496
//
// Returns ok=false on any other shape so the caller can warn and
// move on without crashing the daemon.
func parseGain(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "auto") {
		return -1, true
	}
	// Accept "49.6" by multiplying. Comma is tolerated for non-US
	// locales pasted out of GUI tools.
	if strings.ContainsAny(s, ".,") {
		s = strings.ReplaceAll(s, ",", ".")
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, false
		}
		return int(f*10 + 0.5), true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return n, true
}

// gainLooksLikeDBMistake reports whether a successfully-parsed gain value
// is almost certainly a dB figure the operator forgot to express in
// tenths-of-dB. GopherTrunk's gain: string is tenths (so "320" = 32 dB),
// but SDRTrunk / OP25 / gqrx all take whole dB — a habit that lands "32"
// (= 3.2 dB, which SetGain then snaps to the bottom of the ladder, leaving
// the radio effectively deaf) in many first-run configs. A bare integer
// (no decimal point) that parses to a positive value at or below 50 tenths
// (5.0 dB) is the tell: real manual gains run ~100-496 tenths and the
// shipped examples are all three digits, so this never fires on a correct
// config. Decimal forms like "32.0" are already interpreted as whole dB by
// parseGain, so they're taken at face value and skipped.
func gainLooksLikeDBMistake(raw string, tenthDB int) bool {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, ".,") {
		return false
	}
	return tenthDB > 0 && tenthDB <= 50
}

// warnGainUnits emits a one-line, actionable WARN when a parsed gain looks
// like a dB figure that should have been tenths-of-dB (see
// gainLooksLikeDBMistake). No-op for plausible gains, so it's safe to call
// unconditionally after every successful parseGain.
func warnGainUnits(log *slog.Logger, serial, raw string, tenthDB int) {
	if !gainLooksLikeDBMistake(raw, tenthDB) {
		return
	}
	log.Warn("daemon: gain looks like dB, not tenths-of-dB — radio may be effectively deaf",
		"serial", serial,
		"configured", raw,
		"parsed_db", float64(tenthDB)/10.0,
		"did_you_mean", strconv.Itoa(tenthDB*10),
		"hint", "gain: is in TENTHS of a dB (\"320\" = 32 dB). SDRTrunk/OP25/gqrx users multiply dB by 10. Use 'gain: auto' or run 'gophertrunk sdr list' for the supported ladder.")
}

// lowManualGainTenthDB is the floor below which a manual gain is suspiciously
// low for digital decode on an RTL-SDR. Real manual P25/C4FM gains run
// ~150-496 tenths (15-49.6 dB); below ~15 dB the tuner front-end rarely lifts
// the on-channel signal far enough above the noise floor to acquire sync,
// even when a hot wideband input keeps the aggregate IQ power gauge healthy
// (issue #402: 8.7 dB applied vs the 49 dB the same site decoded at, no FSW).
const lowManualGainTenthDB = 150

// tetraSameCarrierTaps is how many same-carrier voice taps are registered for a
// TETRA system — one per TDMA timeslot, so up to four concurrent calls on the
// control carrier each bind their own tap. The per-slot voice chain filters to
// its granted timeslot (see internal/voice/composer/tetra_voice.go).
const tetraSameCarrierTaps = 4

// dmrSameCarrierTaps is how many same-carrier voice taps are registered for a
// conventional DMR (Tier II / Tier I) system. A conventional DMR repeater carries
// voice on the SAME carrier the state machine decodes (unlike trunked Tier III,
// whose voice hops to a separate traffic channel), and the carrier is 2-slot TDMA,
// so up to two concurrent calls can run — one per timeslot. Each tap's DMR voice
// chain routes to its call's talkgroup (the slotRouter in dmr_voice.go).
const dmrSameCarrierTaps = 2

// sameCarrierVoiceTaps reports how many same-carrier voice taps a system's protocol
// needs, or 0 for protocols whose voice is never on the control/decoded carrier
// (trunked DMR Tier III, P25) — those must bind a real role:voice SDR or a wideband
// tap, and a same-carrier tap would only mask the "no voice SDR" diagnostic.
func sameCarrierVoiceTaps(proto trunking.Protocol) int {
	switch proto {
	case trunking.ProtocolTETRA:
		return tetraSameCarrierTaps
	case trunking.ProtocolTETRADMO:
		// TETRA DMO (Direct Mode) rides voice on the SAME carrier the pipeline
		// decodes (there is no separate traffic channel), and only one PTT
		// transmission is on the channel at a time, so a single same-carrier tap
		// serves the voice chain (composer.runTETRADMOVoiceChain).
		return tetraDMOSameCarrierTaps
	case trunking.ProtocolDMRTier2, trunking.ProtocolDMRTier1:
		return dmrSameCarrierTaps
	default:
		return 0
	}
}

// tetraDMOSameCarrierTaps is how many same-carrier voice taps a TETRA DMO system
// registers. DMO is half-duplex peer-to-peer: one MS transmits at a time, so a
// single tap on the decoded carrier serves the (one) active call.
const tetraDMOSameCarrierTaps = 1

// gainLooksTooLow reports whether a manual (non-auto) gain is below the
// digital-decode floor but above the tenths-of-dB-mistake band that
// gainLooksLikeDBMistake already covers. The two checks partition the
// suspicious range so an operator sees exactly one warning: <=50 tenths reads
// as a forgotten 10x (warnGainUnits); (50,150) tenths reads as a real-but-too-
// low manual gain (warnLowGain).
func gainLooksTooLow(raw string, tenthDB int) bool {
	if gainLooksLikeDBMistake(raw, tenthDB) {
		return false
	}
	return tenthDB > 0 && tenthDB < lowManualGainTenthDB
}

// warnLowGain emits a WARN when a manual gain parses cleanly but is too low
// for reliable digital decode (see gainLooksTooLow). Surfaces the role so a
// control/voice dongle that won't lock points the operator straight at the
// front-end gain. No-op for auto, plausible, or already-dB-mistake gains.
func warnLowGain(log *slog.Logger, serial string, role sdr.Role, raw string, tenthDB int) {
	if !gainLooksTooLow(raw, tenthDB) {
		return
	}
	log.Warn("daemon: manual gain is unusually low for digital decode — the on-channel signal may be too weak to acquire sync even if the IQ power gauge looks healthy",
		"serial", serial,
		"role", role.String(),
		"configured", raw,
		"applied_db", float64(tenthDB)/10.0,
		"hint", "manual P25/C4FM gains typically run 150-496 tenths (15-49.6 dB). gain: is in TENTHS of a dB; a reference 'gain 49' means ~49 dB -> gain: \"490\". Use 'gain: auto' or run 'gophertrunk sdr list' for the supported ladder. NOTE: this assumes the front end is not overloaded — if the iq_clip_ratio metric is non-zero (or iq_power_dbfs sits near 0), the radio is clipping and gain is already too HIGH for this site; reduce it or add attenuation instead of raising it (issue #402).")
}

// fixedGainOnSharedWideband reports whether a device is a multi-tap wideband
// front end pinned to a single MANUAL gain. Every tap on a `role: wideband`
// dongle shares one antenna, one centre and one gain, so a single fixed value
// cannot serve co-tenant sites of differing strength: a gain chosen so the
// strongest site doesn't clip leaves weaker sites under-amplified near the
// ADC's usable floor (dead and flat regardless of the receiver's
// post-discriminator AGC, which can't recover SNR lost at the converter).
// `gain: auto` lets the front end run the band hotter so weak sites clear the
// floor (issue #749). tenthDB >= 0 is a manual gain; auto parses to -1.
func fixedGainOnSharedWideband(role sdr.Role, numChannels, tenthDB int) bool {
	return role == sdr.RoleWideband && numChannels > 1 && tenthDB >= 0
}

// warnFixedGainOnSharedWideband emits a WARN when a multi-tap wideband dongle
// is pinned to a manual gain (see fixedGainOnSharedWideband). No-op for auto,
// single-tap, or non-wideband devices, so it is safe to call unconditionally
// after every successful parseGain.
func warnFixedGainOnSharedWideband(log *slog.Logger, serial string, role sdr.Role, raw string, tenthDB, numChannels int) {
	if !fixedGainOnSharedWideband(role, numChannels, tenthDB) {
		return
	}
	log.Warn("daemon: multi-tap wideband dongle pinned to a fixed gain — a single gain can't serve sites of differing strength on one shared front end; weaker co-tenant sites may sit dead at the noise floor while the strongest decodes",
		"serial", serial,
		"channels", numChannels,
		"configured", raw,
		"applied_db", float64(tenthDB)/10.0,
		"hint", "prefer 'gain: auto' (AGC) for a wideband device hosting more than one site — it lets the front end run the band hot enough for weak sites to clear the ADC floor. Watch each tap on the gophertrunk_sdr_iq_power_dbfs metric to confirm; a genuinely weak/distant site may still need its own dedicated dongle (issue #749).")
}

// effectiveStreamRate returns the IQ sample rate a down-converter should be
// built from. The RTL2832U quantizes a requested rate to its resampler divisor,
// so a requested rate that isn't an exact divisor of the crystal streams at a
// slightly different rate; deriving the decimation ratio from the requested
// value (rather than the delivered one) drifts the symbol clock on the live
// path while offline replay — which reads a file at exactly the configured
// rate — stays correct (issue #402).
//
// This applies to every symbol-clocked consumer of the dongle's IQ — the
// control-channel decoder AND the wideband Tier-II/III engine and voice taps,
// which build per-channel DDCs at a fixed narrowband target and assume the
// delivered rate matches what was requested.
//
// Backends that model the quantization expose the optional
// ActualSampleRate() extension; those that don't (file replay, rtl_tcp)
// deliver exactly the configured rate, so the requested value is returned
// unchanged. A WARN fires only when the delivered rate actually differs, so a
// correct exact-divisor config (2.4 / 0.96 MS/s) stays quiet.
// sdrInputDecimator returns a Pool.WrapDevice hook that installs the
// sdr.input_sample_rate pre-decimation stage on every opened device, or nil when
// the operator did not configure a distinct (higher) native rate. When set, the
// hardware is programmed at the native input rate and the wrapper streams an
// integer-decimated result at cfg.SDR.SampleRate, so every downstream consumer —
// down-converter bank, demods, recording taps, auto-IQ capture, spectrum — runs
// at the decode rate. Config validation already guarantees an exact integer
// ratio; this recomputes it defensively and no-ops on a bad/absent value.
func sdrInputDecimator(cfg config.Config, log *slog.Logger) func(sdr.Device) sdr.Device {
	decode := cfg.SDR.SampleRate
	if decode == 0 {
		decode = sdr.DefaultSampleRateHz
	}
	native := cfg.SDR.InputSampleRate
	if native <= decode || decode == 0 || native%decode != 0 {
		return nil
	}
	m := int(native / decode)
	log.Info("sdr: input pre-decimation enabled",
		"input_sample_rate_hz", native, "sample_rate_hz", decode, "factor", m)
	return func(dev sdr.Device) sdr.Device {
		if _, burst := sdr.IsBurstDevice(dev); burst {
			// A decimating filter run across the gaps between bursts
			// smears one burst into the next; a burst board (ESP-SDR)
			// runs at its own rate instead (Hint.OwnRate).
			return dev
		}
		return decimate.New(dev, m)
	}
}

func effectiveStreamRate(log *slog.Logger, dev sdr.Device, serial string, requested uint32) uint32 {
	ar, ok := dev.(interface{ ActualSampleRate() (uint32, error) })
	if !ok {
		return requested
	}
	actual, err := ar.ActualSampleRate()
	if err != nil || actual == 0 {
		return requested
	}
	if actual != requested {
		log.Warn("daemon: SDR streams a different sample rate than requested; building the down-converter from the actual hardware rate so the symbol clock stays aligned (issue #402)",
			"serial", serial,
			"requested_hz", requested,
			"actual_hz", actual)
	}
	return actual
}

// minControlDDCTarget returns the narrowest per-protocol down-converter
// channel rate over the configured control systems (issue #402). The
// DC-spike-avoidance LO offset is a single fixed shift applied to whatever
// control system the decoder is currently hunting, so the "is there room to
// offset?" gate must use the smallest channel rate among them (e.g. a mixed
// C4FM 48 kHz / TETRA 144 kHz control SDR gates on 48 kHz). Defaults to the
// 48 kHz C4FM-family rate when no systems are configured.
func minControlDDCTarget(systems []trunking.System) float64 {
	min := ccdecoder.DDCTargetRateHz
	first := true
	for _, sys := range systems {
		t := ccdecoder.DDCTargetForProtocol(sys.Protocol)
		if first || t < min {
			min, first = t, false
		}
	}
	return min
}

// controlLOOffsetHz computes the DC-spike-avoidance LO offset for the control
// SDR (issue #402). The hardware LO is tuned this many Hz BELOW each logical
// control-channel frequency and the ccdecoder DDC is built with the same
// +offset so the channel is mixed back to baseband, off the front-end DC
// spur / 1-f noise / self-image. Returns 0 (disabled, byte-exact pre-#402
// behaviour) when: DCAvoid is off; the delivered rate is at/below the
// narrowest channel rate (no room — e.g. the 48 kHz pass-through the
// integration test uses); or an explicit override exceeds Nyquist. A zero
// explicitHz auto-selects rate/4, which keeps the channel maximally clear of
// both DC (at 0) and its image (at -rate/4) while leaving rate/4 of headroom
// to the Nyquist edge.
func controlLOOffsetHz(effectiveRate uint32, minDDCTarget float64, dcAvoid bool, explicitHz int) float64 {
	if !dcAvoid || float64(effectiveRate) <= minDDCTarget {
		return 0
	}
	if explicitHz > 0 {
		if float64(explicitHz) < float64(effectiveRate)/2 {
			return float64(explicitHz)
		}
		return 0 // override exceeds Nyquist — reject (caller warns)
	}
	return float64(effectiveRate) / 4
}

// offsetTuner wraps a control Tuner so the physical LO lands offsetHz below
// every logical frequency the cchunt supervisor / hunter request (issue #402
// DC-spike avoidance). cchunt, the CC state machine, HuntProgress and
// waitForLock all stay in LOGICAL frequency space; only the hardware
// SetCenterFreq is shifted. It sits OUTSIDE the iqtap broker, so broker.SetInner
// and pool.Reacquire keep operating on the broker unchanged. Subtracting on a
// uint32 is safe: control frequencies are hundreds of MHz, the offset sub-MHz.
type offsetTuner struct {
	inner    interface{ SetCenterFreq(uint32) error }
	offsetHz uint32
}

func (t offsetTuner) SetCenterFreq(hz uint32) error {
	return t.inner.SetCenterFreq(hz - t.offsetHz)
}

// looksDriveRootedOnWindows reports whether p, when used on Windows,
// would resolve to the root of the *current* drive (e.g. the Unix-style
// default "/var/lib/gophertrunk/recordings" becomes "C:\var\lib\...")
// because it is rooted but carries no drive letter and is not a UNC
// path. Pure string logic so it is testable on any host OS — Go's
// filepath.VolumeName/Clean use the build OS's rules and cannot be
// exercised from Linux CI.
func looksDriveRootedOnWindows(p string) bool {
	if p == "" {
		return false
	}
	if p[0] != '/' && p[0] != '\\' {
		return false // relative, or "C:\..." with a drive letter — fine
	}
	if len(p) >= 2 && (p[1] == '/' || p[1] == '\\') {
		return false // UNC path: \\server\share
	}
	return true
}

// warnWindowsDriveRootPaths surfaces config paths that will silently
// land on the current drive's root on Windows because they were written
// Unix-style (the hardcoded defaults are "/var/lib/gophertrunk/..."). It
// is a no-op off Windows and never fails startup — operators on a
// drive-root path are still functional, just in a surprising location.
func warnWindowsDriveRootPaths(log *slog.Logger, cfg config.Config) {
	if runtime.GOOS != "windows" {
		return
	}
	for _, e := range []struct{ key, path string }{
		{"recordings.dir", cfg.Recordings.Dir},
		{"storage.path", cfg.Storage.Path},
		{"storage.cc_cache_file", cfg.Storage.CCCacheFile},
	} {
		if looksDriveRootedOnWindows(e.path) {
			log.Warn("daemon: config path has no drive letter; on Windows it resolves to the current drive's root (e.g. C:\\) and may be hard to find or write — use a drive-qualified path",
				"key", e.key, "path", e.path,
				"did_you_mean", "C:\\Users\\<you>\\Documents\\GopherTrunk\\"+filepath.Base(e.path))
		}
	}
}

// Daemon owns the lifecycle of every long-lived component the
// gophertrunk binary runs: the events bus, SDR pool, trunking engine,
// per-call recorder, SQLite call log + retention sweeper, Prometheus
// collector, and HTTP/gRPC API servers.
//
// Components are constructed in dependency order in NewDaemon, started
// by Run, and torn down by Close in reverse order. Run blocks until
// ctx cancels; Close is idempotent.
type Daemon struct {
	// cfgMu guards cfg against concurrent reload via SIGHUP /
	// PATCH /api/v1/settings vs. other goroutines that snapshot
	// config fields (HTTPListenAddr, startup logging, runtime DTO
	// build). Reload takes the write lock for the whole apply
	// phase; readers use Cfg() to take an RLock'd snapshot.
	cfgMu   sync.RWMutex
	cfg     config.Config
	cfgPath string
	// keySystems is cfg.Trunking.Systems with each system's
	// encryption_key_files decrypted into its EncryptionKeys (issue #1305).
	// Only the key consumers read it; cfg itself never holds the decrypted
	// keys, so the API cannot serve or write them back.
	keySystems []config.SystemConfig
	log        *slog.Logger
	writer     *config.Writer // optional; nil when daemon ran without -config

	// displayLoc is the timezone human-facing timestamps render in (the logs,
	// the TUI, and — per the operator's opt-in — the API/webhook/rdioscanner
	// payloads). Resolved once from display.timezone; never nil.
	displayLoc *time.Location

	bus          *events.Bus
	pool         *sdr.Pool
	talkgroups   *trunking.TalkgroupDB
	rids         *trunking.RIDDB
	systems      []trunking.System
	engine       *trunking.Engine
	voicePool    *trunking.VoicePool
	affiliations *trunking.AffiliationTracker
	siteTracker  *trunking.SiteTracker
	grantTracker *trunking.GrantTracker
	// trafficTracker keeps the traffic runs no decoded grant accounts for
	// (traffic.start / traffic.end, #1607) for GET /api/v1/traffic.
	trafficTracker *trunking.TrafficTracker
	recorder       *voice.Recorder
	// voiceDecoder is the recorder the composer decodes digital voice through
	// and taps PCM from for the live web/gRPC stream. It equals `recorder` when
	// a recordings directory is configured; otherwise it is a decode-only
	// recorder (writes no files) so live audio works without recording. Nil
	// only when there is no SDR pool to source voice from.
	voiceDecoder *voice.Recorder
	// iqAutoRec captures short raw-IQ slices of the control SDR on classified
	// events (concurrent calls, unserved grant, encrypted/emergency, or a
	// manual API trigger). Nil when baseband.auto_record is disabled.
	iqAutoRec    *iqAutoRecorder
	iqAutoRecSub *events.Subscription
	broadcast    *broadcast.Manager
	alerts       *alerts.Manager
	transcriber  *transcribe.Manager
	grantHooks   []*broadcast.GrantWebhook
	composer     *composer.Composer
	player       *player.Player
	toneout      *toneout.Detector
	audioPub     *api.AudioPublisher
	liveLoudness *liveLoudnessSink
	db           *storage.DB
	callLog      *storage.CallLog
	locationLog  *storage.LocationLog
	bookmarks    *storage.BookmarkStore
	labels       *storage.LabelStore
	convLockouts *storage.ConvLockoutStore
	pagerLog     *storage.PagerLog
	aprsLog      *storage.APRSLog
	vesselLog    *storage.VesselLog
	dscLog       *storage.DSCLog
	m17Log       *storage.M17Log
	loraLog      *storage.LoRaLog
	aircraftLog  *storage.AircraftLog
	mdc1200Log   *storage.MDC1200Log
	fleetsyncLog *storage.FleetSyncLog
	acarsLog     *storage.ACARSLog
	messageLog   *gtlog.MessageLog
	powerLog     *gtlog.PowerLog
	eventLog     *gtlog.EventLog
	retention    *storage.Retention
	ccCache      *trunking.Cache
	cryptoCap    *cryptocap.FileWriter
	cchuntSup    *cchunt.Supervisor
	huntMgr      *hunt.Manager
	ccDecoder    *ccdecoder.Decoder
	// ccDecoderOpts is captured at construction so the spawn closure
	// can rebuild the decoder after an IQ-stream death — Decoder.Run
	// closes its bus subscription on exit, so a fresh instance is
	// needed to restart cleanly (issue #345).
	ccDecoderOpts ccdecoder.Options
	// controlSerial + controlSampleRate let the ccdecoder retry loop
	// ask the pool to re-acquire the control SDR by serial after a
	// USB disconnect/re-enumerate before rebuilding the decoder
	// against a fresh Device handle (issue #345).
	controlSerial     string
	controlSampleRate uint32
	// controlLOOffsetHz is the DC-spike-avoidance LO offset wrapped around
	// the control tuner (issue #402); kept so the USB-reacquire path can
	// re-wrap the fresh tuner handle and preserve the offset. Zero disables.
	controlLOOffsetHz float64
	// ccRelockPending marks a running check that a control channel locks
	// again after the control SDR was reopened (armControlRelock). Guarded
	// by mu.
	ccRelockPending bool
	// autotune is the per-dongle carrier-error registry shared by the CC
	// decoder and the voice composer (sdr.autotune). Nil-safe: when the
	// knob is off, Get returns nil and both paths keep their pre-autotune
	// behaviour. See internal/autotune.
	autotune *autotune.Registry
	// clockCorr holds the clock error each wideband SDR's control channel
	// has established; that SDR's voice and signalling taps follow it
	// (sdr.clock_correction, issue #1438). Always built; switched off it
	// establishes nothing.
	clockCorr *composer.ClockCorrection
	// convScans holds one conventional scanner per SDR (issue #1260). The
	// LAST one is the shared scanner SDR, which also takes manual-tune
	// temporary channels.
	convScans []*conventional.Scanner
	// convDedicated is the set of voice SDRs a scan-list channel names with
	// `device:`; they are withheld from the trunking voice pool.
	convDedicated map[string]bool
	widebandT2    []*widebandt2.Engine
	// sdrGroups is the plan of every sdr.groups entry (sdrgroups.go): which
	// member serial covers which slice of the group's span. The daemon builds
	// from a config whose group members are already expanded into plain
	// wideband devices; this is what the spectrum view, the capture routes
	// and the member-loss WARN need to treat the members as one receiver.
	sdrGroups []config.SDRGroupPlan
	// dmrLearners holds one DMR LCN autoconfig learner per wideband DMR
	// Tier III control channel whose system ships without a dmr_band_plan.
	// Each watches grants + RF onsets to learn the LCN→frequency plan and
	// hot-swaps it into the running control channel. See internal/scanner/dmrlcn.
	dmrLearners []*dmrlcn.Learner
	// virtualVoiceTuners holds one VirtualTuner per voice tap on a
	// wideband dongle. Each implements both trunking.Tuner (the voice
	// pool calls SetCenterFreq on bind) and composer.IQSource (the
	// composer reads decimated 48 kHz IQ during the call). Wired up
	// alongside each wideband Engine in NewDaemon; surfaced into the
	// voice pool via collectVoiceDevices and into the composer via
	// poolDevices.virtualMap. See internal/sdr/wbvoice.
	virtualVoiceTuners []*wbvoice.VirtualTuner
	// wbTapParent maps each wideband-derived voice tap serial (virtual voice
	// tap or same-carrier wideband source) to its physical wideband SDR
	// serial. collectVoiceDevices copies it onto VoiceDevice.ParentSerial so
	// the voice pool can prefer the SDR hosting a system's control channel.
	wbTapParent map[string]string
	// wbTapsBySerial indexes every wbvoice.VirtualTuner (voice taps and
	// P25 Phase 2 signalling taps) by the wideband SDR it reads, so the
	// engine built later for that SDR can hand them shared taps when it
	// runs the overlap-save bank (bindWidebandSharedTaps).
	wbTapsBySerial map[string][]*wbvoice.VirtualTuner
	// dcAvoidVoiceTuners holds one offset-tuning wrapper per physical
	// role:voice SDR that set dc_avoid in config. Each implements both
	// trunking.Tuner (voice pool) and composer.IQSource (composer), tuning
	// the LO off-channel and mixing the carrier back to baseband so a
	// zero-IF dongle stops parking granted voice on its DC spike (issue
	// #402, extended from the control path). Keyed by device serial; built
	// by buildDCAvoidVoiceTuners, surfaced via collectVoiceDevices +
	// virtualVoiceMap. See voice_dcavoid.go.
	dcAvoidVoiceTuners map[string]*dcAvoidVoiceTuner
	// ccVoiceSource is the same-carrier voice tap: it reuses the control
	// decoder's own channelised IQ for a grant on the control carrier (a TETRA
	// SCBS keeps voice on other timeslots of the control carrier), so no second
	// SDR or retune is needed. Resolves the control decoder lazily since the
	// voice pool is built before the decoder exists. Registered after physical /
	// wideband voice devices so a real role:voice SDR is preferred; it only ever
	// binds a grant whose frequency equals the control channel's own carrier.
	// One tap per TDMA timeslot (up to tetraSameCarrierTaps) so up to four
	// concurrent calls on the control carrier — one per slot — each bind their
	// own tap; the fan-out under the control decoder copies IQ to all of them.
	ccVoiceSources []*ccdecoder.CCVoiceSource
	// wbVoiceSources are the wideband twins of ccVoiceSources: one per TDMA
	// timeslot per TETRA control channel hosted on a `role: wideband` device,
	// each streaming that channel's own 144 kHz tap so a grant on the
	// wideband-hosted CC carrier binds without a retune and reaches the
	// composer's shared per-carrier 4-slot demux (CarrierKey) rather than a
	// 48 kHz VirtualTuner's solo chain. Without them "two TETRA systems on one
	// X310" could lock both CCs on a wideband device but not follow their
	// voice properly (10 Sep report). Resolved lazily — the wideband engines
	// are built after the voice pool. See widebandt2.ChannelVoiceSource.
	wbVoiceSources []*widebandt2.ChannelVoiceSource
	// wbConvChannels are the sdr.devices[].conventional channels on
	// wideband dongles (issue #1288): one tap source per channel under its
	// own virtual serial, outside the voice pool. wbConvScans are their
	// single-channel scanners, which run beside (not in) convScans so the
	// Scanner cockpit's "last scanner takes manual tune" rule is unchanged.
	wbConvChannels []wbConvChannel
	wbConvScans    []*conventional.Scanner
	// p25p2Follower harvests P25 Phase 2 talker aliases off the traffic
	// channel's FACCH-S signalling using standalone signalling DDC taps,
	// independent of the voice pool — so aliases surface even when no
	// voice tuner is free or the call is encrypted (issue #376). Nil when
	// no wideband dongle configures signalling_taps. See internal/sigfollow.
	p25p2Follower *sigfollow.Manager
	// pocsagReceivers holds one POCSAG receiver per configured
	// paging.pocsag entry. Each subscribes to the iqtap broker
	// for its assigned SDR and publishes pages onto the events
	// bus on KindPagerMessage. See internal/radio/pager/pocsag/
	// receiver. Pinned (not auto-discovered): the receiver tunes
	// the SDR directly to its paging frequency, so the operator
	// has to dedicate a dongle to it. Multi-channel-from-one-SDR
	// is a planned follow-up.
	pocsagReceivers []*pocsagrx.Receiver
	pocsagSpecs     []pocsagSpec // index-aligned with pocsagReceivers
	// flexReceivers holds one FLEX receiver per configured paging.flex
	// entry. Same shape as the POCSAG receivers; decoded pages share
	// the pager_log table / panel, tagged protocol="flex".
	flexReceivers []*flexrx.Receiver
	flexSpecs     []flexSpec // index-aligned with flexReceivers
	// pagingGroups holds one entry per configured paging.wideband group.
	// Each group tunes a single SDR to a center frequency and fans its
	// IQ through a DDC bank (internal/dsp/tuner) into one POCSAG / FLEX
	// receiver per channel — letting two pagers a few hundred kHz apart
	// share one dongle. Single-frequency paging.pocsag / paging.flex use
	// the direct-tune path above and are unaffected.
	pagingGroups []widebandPagingGroup
	// m17Receivers holds one M17 link-layer receiver per configured
	// m17.channels entry. Each subscribes to its SDR's iqtap broker and
	// publishes link-setup metadata on KindM17LinkSetup.
	m17Receivers []*m17rx.Receiver
	m17Specs     []m17Spec // index-aligned with m17Receivers
	// aprsReceivers holds one APRS AFSK receiver per configured
	// aprs.channels entry. Each subscribes to the iqtap broker
	// for its assigned SDR and publishes packets onto the events
	// bus on KindAPRSPacket. See internal/radio/aprs/afsk. Same
	// pinned-channel layout as POCSAG: one SDR per APRS frequency.
	aprsReceivers []*aprsafsk.Receiver
	aprsSpecs     []aprsSpec // index-aligned with aprsReceivers
	// aisReceivers holds one AIS GMSK receiver per configured
	// ais.channels entry. Same shape as the APRS receivers above:
	// each subscribes to its assigned SDR's iqtap broker and
	// publishes decoded vessel messages on KindAISMessage.
	aisReceivers []*aisgmsk.Receiver
	aisSpecs     []aisSpec // index-aligned with aisReceivers
	// loraReceivers holds one wide-band LoRa receiver per configured
	// lora.channels entry. Each subscribes to its assigned SDR's iqtap
	// broker, channelizes the IQ band into parallel LoRa sub-channels and
	// publishes decoded frames on KindLoRaFrame.
	loraReceivers []*lorarx.Receiver
	loraSpecs     []loraSpec // index-aligned with loraReceivers
	// dscReceivers holds one DSC FFSK receiver per configured
	// dsc.channels entry. Same shape as the AIS receivers above: each
	// subscribes to its assigned SDR's iqtap broker and publishes
	// decoded DSC sequences on KindDSCMessage.
	dscReceivers []*dscffsk.Receiver
	dscSpecs     []dscSpec // index-aligned with dscReceivers
	// mdc1200Receivers holds one MDC1200 FFSK receiver per configured
	// mdc1200.channels entry. Same shape as the APRS receivers above:
	// each subscribes to its assigned SDR's iqtap broker and publishes
	// decoded signaling bursts on KindMDC1200Message.
	mdc1200Receivers []*mdc1200afsk.Receiver
	mdc1200Specs     []mdc1200Spec // index-aligned with mdc1200Receivers
	// fleetsyncReceivers holds one Kenwood FleetSync FFSK receiver per
	// configured fleetsync.channels entry. Same shape as the MDC1200
	// receivers above: each subscribes to its assigned SDR's iqtap broker
	// and publishes decoded ANI bursts on KindFleetSyncMessage.
	fleetsyncReceivers []*fleetsyncafsk.Receiver
	fleetsyncSpecs     []fleetsyncSpec // index-aligned with fleetsyncReceivers
	// adsbBeastClients consume ADS-B Mode-S frames from external
	// dump1090 / readsb upstreams (BEAST binary protocol). Each
	// client decodes frames, pairs CPR halves via an embedded
	// per-ICAO tracker, and publishes KindAircraftReport.
	adsbBeastClients []*adsbbeast.Client
	adsbBeastNames   []string // index-aligned with adsbBeastClients
	// adsbPPMReceivers hold one native 1090 MHz Mode-S PPM receiver per
	// configured adsb.channels entry. Each subscribes to its assigned
	// SDR's iqtap broker and publishes the same KindAircraftReport the
	// BEAST clients do.
	adsbPPMReceivers []*adsbppm.Receiver
	adsbPPMSpecs     []adsbPPMSpec // index-aligned with adsbPPMReceivers
	// iqBrokers holds an iqtap.Broker per pool entry, keyed by serial.
	// Primary consumers (CC decoder, conventional scanner) stream IQ
	// through the broker so secondary observers (live spectrum,
	// future paging / AIS / ADS-B decoders, rtl_tcp server) can
	// Subscribe without disturbing the primary's StreamIQ contract.
	// Foundation for the trunking-adjacent feature work — see
	// internal/sdr/iqtap. Populated after wrapBasebandRecorders so
	// the broker wraps the recorder when baseband recording is on
	// for the same dongle.
	iqBrokers map[string]*iqtap.Broker
	// iqPrimary is the set of SDR serials whose iqtap broker already has
	// a primary StreamIQ pump driving fan-out — the CC decoder and each
	// wideband engine (seeded at construction), plus the first
	// single-channel decoder claimed per serial at run time. A broker
	// only fans IQ to Subscribe() consumers while a primary stream runs,
	// so a dongle dedicated to paging / AIS / ADS-B needs one of its
	// decoders to own StreamIQ; otherwise every subscriber (the decoder
	// itself, plus capture / spectrum / diagnostics) silently starves.
	// See issue #547. Guarded by iqPrimaryMu — single-channel decoders
	// claim concurrently from their spawn goroutines.
	iqPrimaryMu sync.Mutex
	iqPrimary   map[string]bool
	// singleChannelReopenMu makes a single-channel decoder's SDR reopen
	// (reopenSingleChannelSDR) one at a time, so two decoders on one
	// dedicated dongle that both find its handle dead reopen it once.
	singleChannelReopenMu sync.Mutex
	// viewerPumps holds the on-demand StreamIQ sessions the daemon drives
	// for live viewers (spectrum, scopes, Signal Lab capture) on an SDR
	// that no decoder streams — see acquireViewerIQ. Guarded by iqPrimaryMu
	// so a decoder's claim and a viewer's pump can never both open the
	// device's single-consumer stream.
	viewerPumps map[string]*viewerPump
	// scannerBrokers maps a conventional-scanner voice SDR's serial to the
	// iqtap broker the scanner drives as its primary StreamIQ consumer. The
	// composer's poolDevices consults it so a conventional (fm-conv) call's FM
	// voice chain Subscribes to the scanner's fan-out instead of opening a
	// second StreamIQ on the same physical device — the latter fails with
	// "stream already active" because the scanner already holds the device's
	// single-consumer stream for the whole dwell (issue #1075). Populated at
	// scanner construction and shared by reference with poolDevices, which
	// reads it lazily at call time (after the scanner has registered).
	scannerBrokers map[string]*iqtap.Broker
	// scannerLOOffsets maps a conventional-scanner voice SDR's serial to the
	// LO offset (Hz) its front end tunes below the channel (issue #1184); the
	// composer's convScanVoiceSource mixes the broker fan-out back by it.
	scannerLOOffsets map[string]float64
	metrics          *metrics.Metrics
	httpAPI          *api.Server
	grpcAPI          *api.GRPCServer
	rigctld          *rigctld.Server

	// startupWarnings collects non-fatal observations from
	// NewDaemon / preflight (missing talkgroup CSV, SDR enumeration
	// empty, etc.) so the launcher can render them above its menu
	// and the TUI can pin them as a one-shot dashboard banner.
	startupWarnings []string

	// ready is closed by Run once all spawned essential components
	// have started. Consumers use it to gate the launcher prompt so
	// it never lands against a half-dead daemon.
	ready     chan struct{}
	readyOnce sync.Once

	// fatalErr is set by an essential component that fails after
	// Run has begun spawning goroutines. Run's blocking select picks
	// it up and unwinds the daemon. Guarded by mu.
	mu       sync.Mutex
	fatalErr error
	cancel   context.CancelFunc
	// restartTo, when non-empty, is the config path the daemon should
	// re-exec into after Run unwinds — set by ActivateRestart when the
	// operator hot-swaps the config file with "restart" mode. Guarded
	// by mu and read by main after the run goroutine returns.
	restartTo string

	wg        sync.WaitGroup
	closeOnce sync.Once
}

// ConfigPath returns the absolute path of the config.yaml backing
// the daemon, or "" when the daemon was started without -config.
// The settings PATCH endpoint reads this to decide whether
// edit-and-write is supported.
func (d *Daemon) ConfigPath() string {
	if d.writer != nil {
		return d.writer.Path()
	}
	return d.cfgPath
}

// Writer returns the live config.yaml writer the daemon installed,
// or nil when no config file backs the daemon. Used by NewDaemon to
// expose the writer through ServerOptions.ConfigWriter.
func (d *Daemon) Writer() *config.Writer { return d.writer }

// Ready returns a channel that closes once every essential component
// has started successfully. Used by the launcher to wait for the HTTP
// API to bind before prompting the operator.
func (d *Daemon) Ready() <-chan struct{} {
	if d.ready == nil {
		// Conservative: a Daemon constructed by code that pre-dates
		// the Ready surface should still satisfy <-d.Ready() with
		// an already-closed channel.
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return d.ready
}

// StartupWarnings returns the non-fatal warnings collected during
// NewDaemon construction. Callers should treat the slice as read-only.
func (d *Daemon) StartupWarnings() []string {
	return append([]string(nil), d.startupWarnings...)
}

// addWarning records a non-fatal startup observation. Threaded into
// the launcher + TUI dashboard so silent degradations get an audible
// surface.
func (d *Daemon) addWarning(msg string) {
	d.startupWarnings = append(d.startupWarnings, msg)
}

// warnPagingNeedsStorage records a startup warning when a paging subsystem
// (POCSAG / FLEX / wideband) is configured but storage.path is empty.
// Without storage the receivers still start and consume live IQ, but decoded
// pages are never persisted and GET /api/v1/pager/messages returns 503 — so
// the operator sees the Pagers panel fail with a bare "pager/messages 503"
// and no hint that the missing piece is storage.path. The 503's own body
// carries that hint, but it never reaches an operator watching the log or the
// GUI status code. The reporter of issue #565 hit exactly this: POCSAG
// "not working" until they discovered on their own that adding storage: to
// the config fixed it. Surfacing it at load time — alongside the other
// startup warnings the launcher and TUI dashboard show — turns a silent
// misconfiguration into an actionable one.
func (d *Daemon) warnPagingNeedsStorage(cfg config.Config) {
	if cfg.Storage.Path != "" {
		return
	}
	if len(cfg.Paging.POCSAG)+len(cfg.Paging.FLEX)+len(cfg.Paging.Wideband) == 0 {
		return
	}
	d.addWarning("paging is configured but storage.path is not set — decoded " +
		"pages will not be persisted and the Pagers panel " +
		"(GET /api/v1/pager/messages) returns 503; set storage.path to keep " +
		"and view pager messages (issue #565)")
}

// newDiagCollector builds the error-diagnostics collector handed to the
// API/gRPC servers. When the SDR pool is up, it seeds the collector
// from the live pool snapshot so a banner never triggers a fresh USB
// enumeration that would race the running pool's device claim. With no
// pool it falls back to a lazy enumerator (used only if a banner is
// actually rendered).
func (d *Daemon) newDiagCollector() *gtdiag.Collector {
	if d.pool == nil {
		return gtdiag.NewCollector()
	}
	snap := d.pool.Snapshot()
	dongles := make([]gtdiag.DongleInfo, 0, len(snap))
	for _, st := range snap {
		dongles = append(dongles, gtdiag.DongleInfo{
			Driver:  st.Driver,
			Index:   st.Index,
			Serial:  st.Serial,
			Product: st.Product,
			Tuner:   st.TunerName,
		})
	}
	return gtdiag.NewCollectorWithDongles(dongles, nil)
}

// NewDaemon constructs the daemon from the loaded config. Components
// that are disabled by config (no API addr, no storage path, etc.) are
// simply not constructed and the daemon proceeds with the rest.
//
// version is stamped into Prometheus build_info and the API
// /api/v1/version response.
//
// Use NewDaemonWithPath to install a live config.yaml writer for the
// PATCH /api/v1/settings endpoint.
func NewDaemon(cfg config.Config, version string, log *slog.Logger) (*Daemon, error) {
	return NewDaemonWithPath(cfg, "", version, log)
}

// NewDaemonWithPath is the constructor used by main when a config
// file backs the daemon: the path is installed as a config.Writer
// so PATCH /api/v1/settings can re-write the file in place.
// resolveDMRInterleavedVoice turns the tri-state config.SystemConfig.
// DMRInterleavedVoice override into the concrete bool the trunking layer
// carries. nil (unset) takes the per-protocol default
// (trunking.DMRVoiceCadenceDetected): the cadence-detecting decoder for
// every DMR protocol — Tier III trunked and Tier II conventional are 2-slot
// TDMA repeater carriers whose outbound stream interleaves the two
// timeslots' bursts (the single-slot decoder slices straight through them
// and produces garbled, encrypted-sounding audio, issue #644), and Tier I
// direct-mode simplex transmits one burst per 60 ms frame, so its bursts
// sit 288 dibits apart just like same-slot repeater bursts (issue #836: the
// single-slot decoder sliced the reporter's voice out of the gaps and never
// decoded an embedded LC). Non-DMR protocols stay single-slot. An explicit
// value forces it on or off.
func resolveDMRInterleavedVoice(proto trunking.Protocol, override *bool) bool {
	if override != nil {
		return *override
	}
	return trunking.DMRVoiceCadenceDetected(proto)
}

// resolveFMDeEmphasis maps recordings.fm_deemphasis to the composer's
// post-demod de-emphasis stage. It defaults to ENABLED at 75 µs (issue #1184):
// analog FM transmitters pre-emphasize treble, so the conventional-scanner /
// analog voice chain must de-emphasize to match — the survey analog path
// already does. An operator disables it with fm_deemphasis: off. The token is
// validated in config.validateRecordings, so an unrecognised value never
// reaches here; if one somehow does, fall back to the 75 µs default rather
// than silently record flat (hissy) audio.
func resolveFMDeEmphasis(rec config.RecordingsConfig) composer.DeEmphasisConfig {
	tau, enabled, ok := config.ParseFMDeEmphasis(rec.FMDeEmphasis)
	if !ok {
		tau, enabled = config.FMDeEmphasis75us, true
	}
	return composer.DeEmphasisConfig{Enabled: enabled, TimeConstant: tau}
}

// resolveFMAudioLPF maps recordings.fm_audio_lowpass_hz to the composer's
// post-demod audio low-pass — band-limit plus the anti-alias filter ahead of
// the decimation to the PCM rate (issue #1184). It defaults to ENABLED at
// 3400 Hz; a negative value disables it (flat, aliased — diagnostic only).
func resolveFMAudioLPF(rec config.RecordingsConfig) composer.AudioLPFConfig {
	switch {
	case rec.FMAudioLowpassHz < 0:
		return composer.AudioLPFConfig{Enabled: false}
	case rec.FMAudioLowpassHz == 0:
		return composer.AudioLPFConfig{Enabled: true, CutoffHz: 3400}
	default:
		return composer.AudioLPFConfig{Enabled: true, CutoffHz: uint32(rec.FMAudioLowpassHz)}
	}
}

// resolveFMAudioHPF maps recordings.fm_audio_highpass_hz to the composer's
// post-demod audio high-pass (issue #1184). It removes the DC bias a residual
// carrier offset leaves after the FM discriminator and the sub-audible
// CTCSS/DCS squelch tones — the low hum de-emphasis would otherwise amplify.
// It defaults to ENABLED at 300 Hz; a negative value disables it.
func resolveFMAudioHPF(rec config.RecordingsConfig) composer.AudioHPFConfig {
	switch {
	case rec.FMAudioHighpassHz < 0:
		return composer.AudioHPFConfig{Enabled: false}
	case rec.FMAudioHighpassHz == 0:
		return composer.AudioHPFConfig{Enabled: true, CutoffHz: 300}
	default:
		return composer.AudioHPFConfig{Enabled: true, CutoffHz: uint32(rec.FMAudioHighpassHz)}
	}
}

// resolveFMChannelBandwidth maps recordings.fm_channel_bandwidth_hz to the
// composer's analog-FM front-end channel bandwidth (issue #1184). The value is
// the TOTAL channel width (the SDR#/SDR++ convention); the composer sizes the
// front-end complex low-pass to ±half of it. 0 (or unset) keeps the legacy
// 25 kHz front end. The 2500..50000 range is enforced in
// config.validateRecordings, so an out-of-range value never reaches here.
func resolveFMChannelBandwidth(rec config.RecordingsConfig) uint32 {
	if rec.FMChannelBandwidthHz <= 0 {
		return 0
	}
	return uint32(rec.FMChannelBandwidthHz)
}

// fmTrunkSquelchOff maps recordings.fm_trunk_squelch to the composer's
// TrunkSquelchOff (issue #1408). The carrier squelch on trunked analog voice
// is on unless the key is set to false.
func fmTrunkSquelchOff(rec config.RecordingsConfig) bool {
	return rec.FMTrunkSquelch != nil && !*rec.FMTrunkSquelch
}

func NewDaemonWithPath(cfg config.Config, cfgPath string, version string, log *slog.Logger) (*Daemon, error) {
	if log == nil {
		return nil, errors.New("daemon: logger is required")
	}
	// sdr.groups: build from a copy whose group members are plain wideband
	// devices (planned centre + their share of the channels), so every
	// wideband consumer below runs on them unchanged. d.cfg keeps the
	// operator's config as written (the API serves and writes it back).
	origCfg := cfg
	cfg, groupPlans, err := cfg.WithSDRGroupsExpanded()
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}

	d := &Daemon{
		cfg:       origCfg,
		sdrGroups: groupPlans,
		cfgPath:   cfgPath,
		log:       log,
		bus:       events.NewBus(64),
		ready:     make(chan struct{}),
		iqPrimary: make(map[string]bool),
		// Allocated here (before the composer's poolDevices captures it and
		// before the scanner populates it) so the reference the two share is
		// non-nil in both places — issue #1075.
		scannerBrokers:   make(map[string]*iqtap.Broker),
		scannerLOOffsets: make(map[string]float64),
		autotune:         autotune.NewRegistry(cfg.SDR.Autotune, log),
		clockCorr:        newClockCorrection(cfg, log),
	}
	d.logSDRGroupPlans()
	if cfg.SDR.Autotune {
		log.Info("autotune: enabled — tracking per-dongle carrier error and applying digital correction (P25 Phase 1 control + voice)")
	}
	if cfgPath != "" {
		w, err := config.NewWriter(cfgPath)
		if err != nil {
			return nil, fmt.Errorf("daemon: config writer: %w", err)
		}
		d.writer = w
	}

	// Surface Unix-style paths that lose their drive letter on Windows
	// (the shipped defaults are "/var/lib/gophertrunk/...").
	warnWindowsDriveRootPaths(log, cfg)

	keySystems, err := withKeyFileKeys(cfg.Trunking.Systems, log)
	if err != nil {
		return nil, fmt.Errorf("daemon: %w", err)
	}
	// Conventional scan-list channels' keys ride along as pseudo systems
	// named by frequency (daemon_conv_keys.go, issue #1261).
	keySystems = append(keySystems, conventionalKeySystems(cfg)...)
	d.keySystems = keySystems

	// Talkgroup DB — populated below from per-system CSVs.
	d.talkgroups = trunking.NewTalkgroupDB()
	// RID alias DB — populated below from per-system rid_alias_file
	// entries. Empty when no system has the key set; live observations
	// still flow through the affiliation tracker regardless.
	d.rids = trunking.NewRIDDB()

	// Systems pulled from config; talkgroup CSVs loaded eagerly so the
	// API can serve them immediately.
	for _, sys := range cfg.Trunking.Systems {
		proto, err := trunking.ParseProtocol(sys.Protocol)
		if err != nil {
			return nil, fmt.Errorf("daemon: %w", err)
		}
		var p25BandPlan []trunking.P25BandPlanEntry
		if len(sys.P25BandPlan) > 0 {
			p25BandPlan = make([]trunking.P25BandPlanEntry, 0, len(sys.P25BandPlan))
			for _, e := range sys.P25BandPlan {
				p25BandPlan = append(p25BandPlan, trunking.P25BandPlanEntry{
					ChannelID:       e.ChannelID,
					BaseHz:          e.BaseHz,
					SpacingHz:       e.SpacingHz,
					TxOffsetHz:      e.TxOffsetHz,
					BandwidthHz:     e.BandwidthHz,
					SlotsPerCarrier: e.SlotsPerCarrier,
				})
			}
		}
		var motorolaCustomBandPlan *trunking.MotorolaCustomBandPlan
		if bp := sys.MotorolaCustomBandPlan; bp != nil {
			motorolaCustomBandPlan = &trunking.MotorolaCustomBandPlan{
				BaseHz:    bp.BaseHz,
				HighHz:    bp.HighHz,
				SpacingHz: bp.SpacingHz,
				Offset:    bp.Offset,
			}
		}
		var dmrBandPlan *trunking.DMRBandPlan
		if bp := sys.DMRBandPlan; bp != nil {
			dmrBandPlan = &trunking.DMRBandPlan{}
			if bp.Linear != nil {
				dmrBandPlan.Linear = &trunking.DMRLinearBandPlan{
					BaseHz:    bp.Linear.BaseHz,
					SpacingHz: bp.Linear.SpacingHz,
					Offset:    bp.Linear.Offset,
				}
			}
			for _, e := range bp.Table {
				dmrBandPlan.Table = append(dmrBandPlan.Table, trunking.DMRBandPlanTableEntry{
					LCN:    e.LCN,
					FreqHz: e.FreqHz,
				})
			}
		} else if proto == trunking.ProtocolDMR {
			// Tier III grants reference channels by LCN; without a band
			// plan the decoder cannot resolve a downlink frequency and
			// every voice grant is dropped (decode.error stage=
			// no-bandplan). CC monitoring still works, so warn rather
			// than fail the load.
			log.Warn("daemon: dmr Tier III system has no dmr_band_plan; voice grants will be dropped (no-bandplan)",
				"system", sys.Name)
		}
		var nxdnBandPlan *trunking.NXDNBandPlan
		if bp := sys.NXDNBandPlan; bp != nil {
			nxdnBandPlan = &trunking.NXDNBandPlan{}
			if bp.Linear != nil {
				nxdnBandPlan.Linear = &trunking.NXDNLinearBandPlan{
					BaseHz:    bp.Linear.BaseHz,
					SpacingHz: bp.Linear.SpacingHz,
					Offset:    bp.Linear.Offset,
				}
			}
			for _, e := range bp.Table {
				nxdnBandPlan.Table = append(nxdnBandPlan.Table, trunking.NXDNBandPlanTableEntry{
					Channel: e.Channel,
					FreqHz:  e.FreqHz,
				})
			}
		} else if proto == trunking.ProtocolNXDN {
			// NXDN VCALL_ASSGN grants reference channels by number;
			// without a band plan the decoder cannot resolve a downlink
			// frequency and every voice grant is dropped. CC monitoring
			// still works, so warn rather than fail the load.
			log.Warn("daemon: nxdn system has no nxdn_band_plan; voice grants will be dropped (no-bandplan)",
				"system", sys.Name)
		}
		var sites []trunking.ConfiguredSite
		for _, sc := range sys.Sites {
			sites = append(sites, trunking.ConfiguredSite{
				RFSS: sc.RFSS, Site: sc.Site, Name: sc.Name,
				Latitude: sc.Latitude, Longitude: sc.Longitude,
			})
		}
		// Conventional DMR (Tier II / Tier I) has no real control channel —
		// the operator lists each repeater/simplex carrier in the
		// `role: wideband` device's `channels:` list, which is what the
		// widebandt2 engine actually decodes. trunking.System.Validate still
		// requires a non-empty ControlChannels list, so rather than forcing
		// the operator to repeat every frequency under `control_channels`,
		// derive it from the wideband channels assigned to this system. Each
		// carrier is then listed exactly once. Trunked protocols (dmr Tier III,
		// p25, …) keep requiring an explicit control_channels list. A non-empty
		// list is always honoured verbatim.
		// config.validateSystemControlChannels applies the same rule, so
		// `config validate` accepts exactly the systems this loop can start.
		ctrlChannels := sys.EffectiveControlChannels(cfg.SDR.Devices)
		s := trunking.System{
			Name:                    sys.Name,
			Protocol:                proto,
			ControlChannels:         ctrlChannels,
			Sites:                   sites,
			P25BandPlan:             p25BandPlan,
			DMRBandPlan:             dmrBandPlan,
			NXDNBandPlan:            nxdnBandPlan,
			DMRInterleavedVoice:     resolveDMRInterleavedVoice(proto, sys.DMRInterleavedVoice),
			DMRColorCode:            sys.DMRColorCode,
			TETRAColourCode:         sys.TETRAColourCode,
			TETRAMCC:                sys.TETRAMCC,
			TETRAMNC:                sys.TETRAMNC,
			TETRAChannel:            sys.TETRAChannel,
			TETRAChannelCoding:      sys.TETRAChannelCoding,
			TETRAClockMode:          sys.TETRAClockMode,
			TETRATrafficLMS:         sys.TETRATrafficLMS,
			TETRAStatusIntervalSecs: sys.TETRAStatusIntervalSecs,
			LTRFCSMode:              sys.LTRFCSMode,
			LTRManchesterMode:       sys.LTRManchesterMode,
			P25Phase1DemodMode:      sys.P25Phase1DemodMode,
			P25Phase1SoftDecision:   sys.P25Phase1SoftDecision,
			P25Phase1ChannelFilter:  sys.P25Phase1ChannelFilter,
			P25QuietNonControlDUID:  sys.P25QuietNonControlDUID,
			P25Phase2TrellisMode:    sys.P25Phase2TrellisMode,
			P25Phase2RSMode:         sys.P25Phase2RSMode,
			P25Phase2InterleaveMode: sys.P25Phase2InterleaveMode,
			P25Phase2ScramblerMode:  sys.P25Phase2ScramblerMode,
			P25Phase2SoftDecision:   sys.P25Phase2SoftDecision,
			P25Phase2Equalizer:      sys.P25Phase2Equalizer,
			P25Phase2DCBlock:        sys.P25Phase2DCBlock,
			P25Phase2ClockMode:      sys.P25Phase2ClockMode,
			NXDNViterbiMode:         sys.NXDNViterbiMode,
			NXDNSoftDecision:        sys.NXDNSoftDecision,
			NXDNAFC:                 sys.NXDNAFC,
			NXDNDeviationHz:         sys.NXDNDeviationHz,
			EDACSBCHMode:            sys.EDACSBCHMode,
			MPT1327BCHMode:          sys.MPT1327BCHMode,
			MPT1327CWSCTolerance:    sys.MPT1327CWSCTolerance,
			MotorolaBCHMode:         sys.MotorolaBCHMode,
			MotorolaBandPlan:        sys.MotorolaBandPlan,
			MotorolaCustomBandPlan:  motorolaCustomBandPlan,
			DStarFECMode:            sys.DStarFECMode,
		}
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("daemon: system %q: %w", sys.Name, err)
		}
		d.systems = append(d.systems, s)
		if sys.TalkgroupFile != "" {
			n, err := d.talkgroups.LoadCSVFile(sys.Name, sys.TalkgroupFile)
			if err != nil {
				log.Warn("daemon: talkgroup load failed",
					"system", sys.Name, "file", sys.TalkgroupFile, "err", err)
				d.addWarning(fmt.Sprintf(
					"talkgroup_file %q for system %q failed to load (%v) — calls on this system will have no alpha tags",
					sys.TalkgroupFile, sys.Name, err))
			} else {
				log.Info("daemon: talkgroups loaded", "system", sys.Name, "count", n)
			}
		}
		if sys.RIDAliasFile != "" {
			n, err := loadRIDFile(d.rids, sys.RIDAliasFile)
			if err != nil {
				log.Warn("daemon: rid alias load failed",
					"system", sys.Name, "file", sys.RIDAliasFile, "err", err)
				d.addWarning(fmt.Sprintf(
					"rid_alias_file %q for system %q failed to load (%v) — radios on this system will have no operator aliases",
					sys.RIDAliasFile, sys.Name, err))
			} else {
				log.Info("daemon: rids loaded", "system", sys.Name, "count", n)
			}
		}
	}

	// SDR pool — best-effort. Components that need a Voice device
	// fall through gracefully when the pool is empty. The pool is
	// also constructed when only baseband replay recordings are
	// configured, so an offline capture can be decoded with no radio.
	//
	// EVERY source list has to be named here: the network drivers are
	// registered INSIDE this block, so a source missing from the condition is
	// not merely unpooled, it is never registered at all — the daemon starts,
	// logs nothing, and finds no SDR.
	if len(cfg.SDR.Devices) > 0 || len(cfg.Baseband.Replay) > 0 ||
		len(cfg.SDR.RTLTCP) > 0 || len(cfg.SDR.SoapyRemote) > 0 ||
		len(cfg.SDR.Ka9qRadio) > 0 || len(cfg.SDR.Sidecar) > 0 ||
		len(cfg.SDR.IIO) > 0 || len(cfg.SDR.ESPSDR) > 0 {
		d.pool = sdr.NewPool(log)
		d.pool.SetBus(d.bus)
		var hints []sdr.Hint
		// An sdr.devices entry may be the PLAN of a network source (#1404):
		// the radio gets ONE pool hint, built here from the plan, taking gain
		// / ppm / bias_tee from the network entry when the plan leaves them
		// unset; the network block below then adds no hint of its own.
		planned := make(map[string]bool)
		for _, dev := range cfg.SDR.Devices {
			remote, isPlan := cfg.RemotePlan(dev)
			if isPlan {
				planned[config.SerialKey(dev.Serial)] = true
				if dev.Gain == "" {
					dev.Gain = remote.Gain
				}
				if dev.PPM == 0 {
					dev.PPM = remote.PPM
				}
				dev.BiasTee = dev.BiasTee || remote.BiasTee
				log.Info("daemon: sdr.devices entry is the plan for a network SDR",
					"serial", dev.Serial, "source", remote.Path, "role", dev.Role)
			}
			h := sdr.Hint{
				Serial:           dev.Serial,
				Role:             sdr.ParseRole(dev.Role),
				PPM:              dev.PPM,
				BiasTee:          dev.BiasTee,
				NarrowbandFilter: dev.NarrowbandFilter,
				FPGADCBlock:      dev.FPGADCBlock,
				RFAmp:            dev.RFAmp,
				ForceBlogV4:      dev.BlogV4,
				ForceBlogV4Lite:  dev.BlogV4Lite,
				SampleRateHz:     dev.SampleRate,
				GainElements:     dev.GainElements,
			}
			// Always resolve a gain hint so the pool applies it explicitly:
			// an empty/omitted `gain:` parses to -1 (auto/AGC), matching the
			// documented default. Without this the device was left at the
			// driver's raw post-init gain state — on the R82xx a ~17 dB-low
			// VGA that deafens every protocol (issue #264). warnGainUnits /
			// warnLowGain are no-ops for auto, so calling them is safe here.
			gain, ok := parseGain(dev.Gain)
			if !ok {
				log.Warn("daemon: ignoring unparseable gain",
					"serial", dev.Serial, "gain", dev.Gain)
			} else {
				warnGainUnits(log, dev.Serial, dev.Gain, gain)
				warnLowGain(log, dev.Serial, h.Role, dev.Gain, gain)
				warnFixedGainOnSharedWideband(log, dev.Serial, h.Role, dev.Gain, gain, len(dev.Channels)+len(dev.Conventional))
				h = h.WithGain(gain)
			}
			hints = append(hints, h)
		}
		// Mount baseband replay recordings as virtual tuners. The
		// FileDriver registers globally; the pool's Open then
		// enumerates it alongside any real drivers.
		if len(cfg.Baseband.Replay) > 0 {
			specs := make([]baseband.ReplaySpec, 0, len(cfg.Baseband.Replay))
			for _, r := range cfg.Baseband.Replay {
				loop := true
				if r.Loop != nil {
					loop = *r.Loop
				}
				specs = append(specs, baseband.ReplaySpec{Path: r.File, Serial: r.Serial, Loop: loop})
				if r.Serial != "" {
					hints = append(hints, sdr.Hint{Serial: r.Serial, Role: sdr.ParseRole(r.Role)})
				}
			}
			sdr.Register(baseband.NewFileDriver(specs))
			log.Info("baseband replay mounted", "recordings", len(specs))
		}
		// Mount rtl_tcp endpoints as virtual tuners. Each entry
		// becomes one pool device; the driver dials lazily inside
		// Pool.Open so misconfigured / down hosts surface as
		// "failed to open" warnings rather than blocking daemon
		// startup. Per-endpoint Hint carries role / ppm / gain /
		// bias-tee through the same hint-matcher local USB devices
		// use.
		if len(cfg.SDR.RTLTCP) > 0 {
			rspecs := make([]rtltcp.Spec, 0, len(cfg.SDR.RTLTCP))
			for _, r := range cfg.SDR.RTLTCP {
				if r.Addr == "" {
					log.Warn("daemon: rtl_tcp entry missing addr; skipping")
					continue
				}
				rspecs = append(rspecs, rtltcp.Spec{
					Addr:           r.Addr,
					Serial:         r.Serial,
					Role:           r.Role,
					ConnectTimeout: time.Duration(r.ConnectTimeoutMs) * time.Millisecond,
				})
				if r.Serial != "" && !planned[config.SerialKey(r.Serial)] {
					h := sdr.Hint{
						Serial:  r.Serial,
						Role:    sdr.ParseRole(r.Role),
						PPM:     r.PPM,
						BiasTee: r.BiasTee,
					}
					// Resolve a gain hint unconditionally: empty/omitted
					// `gain:` parses to -1 (auto/AGC), the documented default,
					// so the remote applies AGC explicitly rather than its
					// raw post-open gain state (parity with local devices).
					gain, ok := parseGain(r.Gain)
					if !ok {
						log.Warn("daemon: ignoring unparseable rtl_tcp gain",
							"serial", r.Serial, "gain", r.Gain)
					} else {
						warnGainUnits(log, r.Serial, r.Gain, gain)
						warnLowGain(log, r.Serial, h.Role, r.Gain, gain)
						h = h.WithGain(gain)
					}
					hints = append(hints, h)
				}
			}
			if len(rspecs) > 0 {
				sdr.Register(rtltcp.New(rspecs, log))
				log.Info("rtl_tcp endpoints mounted", "count", len(rspecs))
			}
		}
		// Mount SoapySDRServer endpoints as virtual tuners. Same lazy
		// pattern as rtl_tcp: the driver dials inside Pool.Open, so a
		// down/misconfigured server surfaces as a warning rather than
		// blocking startup. Per-endpoint Hint carries role / ppm / gain /
		// bias-tee through the shared hint matcher.
		if len(cfg.SDR.SoapyRemote) > 0 {
			sspecs := make([]soapyremote.Spec, 0, len(cfg.SDR.SoapyRemote))
			for _, s := range cfg.SDR.SoapyRemote {
				if s.Addr == "" {
					log.Warn("daemon: soapy_remote entry missing addr; skipping")
					continue
				}
				args, err := s.DeviceArgs()
				if err != nil {
					// Validated at config load; guard defensively.
					log.Warn("daemon: soapy_remote entry has invalid args; skipping",
						"addr", s.Addr, "err", err)
					continue
				}
				sspecs = append(sspecs, soapyremote.Spec{
					Addr:           s.Addr,
					Serial:         s.Serial,
					Role:           s.Role,
					DeviceArgs:     args,
					Format:         s.Format,
					StreamProtocol: s.StreamProtocol,
					StreamMTU:      s.StreamMTU,
					StreamWindow:   s.StreamWindow,
					ConnectTimeout: time.Duration(s.ConnectTimeoutMs) * time.Millisecond,
					Diversity:      s.Diversity,
					Antennas:       s.EffectiveAntennas(),

					DiversityCapture:        s.DiversityCapture,
					DiversityCaptureSeconds: s.DiversityCaptureSeconds,
					DiversityCaptureFormat:  s.DiversityCaptureFormat,
					VerboseDebug:            s.VerboseDebug,
				})
				if s.Serial != "" && !planned[config.SerialKey(s.Serial)] {
					h := sdr.Hint{
						Serial:  s.Serial,
						Role:    sdr.ParseRole(s.Role),
						PPM:     s.PPM,
						BiasTee: s.BiasTee,
					}
					if s.Gain != "" {
						gain, ok := parseGain(s.Gain)
						if !ok {
							log.Warn("daemon: ignoring unparseable soapy_remote gain",
								"serial", s.Serial, "gain", s.Gain)
						} else {
							warnGainUnits(log, s.Serial, s.Gain, gain)
							warnLowGain(log, s.Serial, h.Role, s.Gain, gain)
							h = h.WithGain(gain)
						}
					}
					hints = append(hints, h)
				}
			}
			if len(sspecs) > 0 {
				sdr.Register(soapyremote.New(sspecs, log))
				log.Info("soapy_remote endpoints mounted", "count", len(sspecs))
			}
		}
		// Mount ka9q-radio channels as virtual tuners. Same lazy pattern as
		// rtl_tcp / soapy_remote: the driver resolves the status group (mDNS)
		// and polls for the channel inside Pool.Open, so a down/misconfigured
		// radiod surfaces as a warning rather than blocking startup. radiod
		// owns the front-end gain/ppm, so only role is carried in the Hint.
		if len(cfg.SDR.Ka9qRadio) > 0 {
			kspecs := make([]ka9qradio.Spec, 0, len(cfg.SDR.Ka9qRadio))
			for _, k := range cfg.SDR.Ka9qRadio {
				if k.Addr == "" || k.SSRC == 0 {
					log.Warn("daemon: ka9q_radio entry missing addr/ssrc; skipping")
					continue
				}
				kspecs = append(kspecs, ka9qradio.Spec{
					Addr:           k.Addr,
					SSRC:           k.SSRC,
					Serial:         k.Serial,
					Role:           k.Role,
					DataAddr:       k.Data,
					SampleRate:     k.SampleRate,
					Encoding:       k.Encoding,
					Channels:       k.Channels,
					ConnectTimeout: time.Duration(k.ConnectTimeoutMs) * time.Millisecond,
				})
				if k.Serial != "" && !planned[config.SerialKey(k.Serial)] {
					hints = append(hints, sdr.Hint{
						Serial: k.Serial,
						Role:   sdr.ParseRole(k.Role),
					})
				}
			}
			if len(kspecs) > 0 {
				sdr.Register(ka9qradio.New(kspecs, log))
				log.Info("ka9q_radio channels mounted", "count", len(kspecs))
			}
		}
		// Mount Pluto-style AD936x boards over their own iiod daemon (#1329).
		// Same lazy pattern: the driver dials inside Pool.Open, so an
		// unreachable board is a warning, not a stalled startup. The AD9361
		// has no ppm trim here, so the Hint carries role and gain only.
		if len(cfg.SDR.IIO) > 0 {
			ispecs := make([]iio.Spec, 0, len(cfg.SDR.IIO))
			for _, b := range cfg.SDR.IIO {
				if b.Addr == "" {
					log.Warn("daemon: iio entry missing addr; skipping")
					continue
				}
				ispecs = append(ispecs, iio.Spec{
					Addr:           b.Addr,
					Serial:         b.Serial,
					Role:           b.Role,
					RFBandwidthHz:  b.RFBandwidthHz,
					RFPort:         b.RFPort,
					ConnectTimeout: time.Duration(b.ConnectTimeoutMs) * time.Millisecond,
				})
				if b.Serial != "" && !planned[config.SerialKey(b.Serial)] {
					h := sdr.Hint{Serial: b.Serial, Role: sdr.ParseRole(b.Role)}
					gain, ok := parseGain(b.Gain)
					if !ok {
						log.Warn("daemon: ignoring unparseable iio gain",
							"serial", b.Serial, "gain", b.Gain)
					} else {
						warnGainUnits(log, b.Serial, b.Gain, gain)
						warnLowGain(log, b.Serial, h.Role, b.Gain, gain)
						h = h.WithGain(gain)
					}
					hints = append(hints, h)
				}
			}
			if len(ispecs) > 0 {
				sdr.Register(iio.New(ispecs, log))
				log.Info("iio (Pluto) boards mounted", "count", len(ispecs))
			}
		}
		// ESP32 boards running the ESP-SDR firmware, over a serial port or
		// (an ESP32-S31) over Ethernet. A serial board delivers IQ in
		// bursts with gaps between them unless it streams (an S3 on its
		// native USB port), and every board covers one band near 2.4 GHz,
		// so no by-role decoder, scanner or hunt may take one: each opens
		// dedicated, a decoder that names its serial may use a streaming
		// board, and the Spectrum view and Signal Lab reach it through the
		// viewer pump. Not tested on hardware yet.
		if len(cfg.SDR.ESPSDR) > 0 {
			especs, ehints := espSDRSpecs(cfg.SDR.ESPSDR, log)
			hints = append(hints, ehints...)
			if len(especs) > 0 {
				sdr.Register(espsdr.New(especs, log).WithOpener(openESPSDR))
				log.Info("ESP-SDR boards mounted", "count", len(especs))
			}
		}
		if len(cfg.SDR.Sidecar) > 0 {
			var sdspecs []sidecar.Spec
			for _, sc := range cfg.SDR.Sidecar {
				if sc.DataAddr == "" {
					continue
				}
				sdspecs = append(sdspecs, sidecar.Spec{
					Transport:      sc.Transport,
					DataAddr:       sc.DataAddr,
					ControlAddr:    sc.ControlAddr,
					Format:         sc.Format,
					SampleRateHz:   sc.SampleRateHz,
					FreqMinHz:      sc.FreqMinHz,
					FreqMaxHz:      sc.FreqMaxHz,
					Serial:         sc.Serial,
					Role:           sc.Role,
					ConnectTimeout: time.Duration(sc.ConnectTimeoutMs) * time.Millisecond,
				})
				if sc.Serial != "" && !planned[config.SerialKey(sc.Serial)] {
					h := sdr.Hint{Serial: sc.Serial, Role: sdr.ParseRole(sc.Role)}
					if sc.Gain != "" {
						gain, ok := parseGain(sc.Gain)
						if !ok {
							log.Warn("daemon: ignoring unparseable sidecar gain",
								"serial", sc.Serial, "gain", sc.Gain)
						} else {
							warnGainUnits(log, sc.Serial, sc.Gain, gain)
							warnLowGain(log, sc.Serial, h.Role, sc.Gain, gain)
							h = h.WithGain(gain)
						}
					}
					hints = append(hints, h)
				}
			}
			if len(sdspecs) > 0 {
				sdr.Register(sidecar.New(sdspecs, log))
				log.Info("sidecar endpoints mounted", "count", len(sdspecs))
			}
		}
		// Serials the single-channel decoder sections pin open as
		// RoleDedicated so no by-role consumer can take them (#1316).
		hints = markDedicatedHints(hints, cfg.SingleChannelDecoderSerials(), log)
		if err := d.pool.OpenWith(sdr.PoolOpenOptions{
			SampleRateHz: cfg.SDR.SampleRate,
			WrapDevice:   sdrInputDecimator(cfg, log),
			Hints:        hints,
			// Strict mode: when the operator has listed devices in
			// sdr.devices, treat that list as an allowlist. Devices
			// that are physically connected but not named are left
			// alone — they may belong to another process on the
			// host (issue #264).
			// Every entry counts, including the plan of a network SDR
			// (#1404): listing devices is the signal that only the radios
			// named may be touched. Network sources are hinted by their own
			// sections, so they still open. Counting only local hints made
			// a plan-only list open every local dongle at sdr.sample_rate.
			Strict: len(cfg.SDR.Devices) > 0,
		}); err != nil {
			log.Warn("daemon: SDR pool open failed", "err", err)
			d.addWarning(fmt.Sprintf(
				"SDR pool failed to open (%v) — no radios will demodulate; check device permissions / cabling / kernel modules",
				err))
			d.pool = nil
		} else {
			d.wrapBasebandRecorders(cfg, log)
			d.wrapIQBrokers(cfg, log)
			d.tuneESPSDRBoards(cfg, log)
		}
	} else if len(cfg.Trunking.Systems) > 0 {
		// Trunked systems configured but no SDR devices listed —
		// the daemon will look healthy from a logs-only vantage but
		// can't actually decode anything.
		d.addWarning("trunking.systems configured but sdr.devices is empty — daemon has nothing to demodulate; add at least one device")
	}

	// Virtual voice taps on any `role: wideband` dongle, built before the
	// voice pool (below) and the composer's virtualVoiceMap so a wideband-
	// only topology actually has voice devices to follow grants with.
	// Building these after the voice pool was the cause of issue #422
	// (every grant dropped with "no voice SDR").
	if err := d.buildVirtualVoiceTuners(cfg, log); err != nil {
		return nil, err
	}
	d.buildWidebandSameCarrierVoiceTaps(cfg, log)
	d.buildWidebandConvSources(cfg, log)
	if err := d.buildP25P2SignallingFollower(cfg, log); err != nil {
		return nil, err
	}
	// Same-carrier voice tap: reuse the control decoder's own channelised IQ so
	// a grant on the control/decoded carrier is followed without a second SDR or a
	// retune. The control decoder is built below (after the voice pool), so resolve
	// it lazily. Registered for protocols whose voice rides the SAME carrier the
	// state machine decodes: a TETRA SCBS keeps voice on other timeslots of the
	// control carrier, and a conventional DMR (Tier II / Tier I) repeater keeps
	// voice on the same repeater carrier it emits Voice LC Headers on (issue #1036).
	// Trunked protocols (DMR Tier III, P25) whose voice hops to a different carrier
	// register nothing here — a same-carrier tap would never bind for them but
	// would mask the "no voice SDR" diagnostic. CCVoiceSource.CanTune binds only a
	// grant whose freq == the decoder's current carrier, so an off-carrier grant
	// (or a nil/idle decoder) still falls through to a real role:voice SDR.
	for _, sys := range cfg.Trunking.Systems {
		proto, perr := trunking.ParseProtocol(sys.Protocol)
		if perr != nil {
			continue
		}
		taps := sameCarrierVoiceTaps(proto)
		if taps == 0 {
			continue
		}
		for i := 1; i <= taps; i++ {
			src := ccdecoder.NewCCVoiceSource(
				func() *ccdecoder.Decoder { return d.ccDecoder },
				fmt.Sprintf("cc:same-carrier:%d", i))
			// The control SDR is chosen further down; a call's IQ loss
			// includes that SDR's driver drops (issue #1363).
			src.SetPhysicalSerial(func() string { return d.controlSerial })
			d.ccVoiceSources = append(d.ccVoiceSources, src)
		}
		break
	}

	// Metrics — constructed early so downstream components (notably
	// the cc decoder's IQ-power gauge) can publish into it. Run +
	// Close are still kicked off later from Daemon.Run / Daemon.Close
	// so the subscription does no work until the daemon is actually
	// running.
	if cfg.Metrics.Enabled {
		var pool metrics.Snapshotter
		if d.pool != nil {
			pool = d.pool
		}
		m, err := metrics.New(d.bus, pool, version, cfg.Metrics.DetailedFEC)
		if err != nil {
			return nil, fmt.Errorf("daemon: metrics: %w", err)
		}
		d.metrics = m
	}

	// Surface live IQ chunk drops (silent before issue #402): wire the
	// process-wide drop observer so an overrunning SDR reaper bumps
	// iq_underruns_total and logs a rate-limited warning. This is the
	// signal that distinguishes a live-path overrun (replay never drops)
	// from an RF problem.
	d.installIQDropObserver(log)

	// Build the per-voice-device DC-spike-avoidance offset tuners (dc_avoid on
	// a role:voice SDR) before the voice pool + composer wire, so both route a
	// granted call through the wrapper instead of the bare on-channel device.
	d.buildDCAvoidVoiceTuners(cfg, log)

	// Voice SDRs a scan-list channel names with `device:` belong to the
	// conventional scanner for the daemon's lifetime (issue #1260): settle
	// the set before the voice pool is built so no grant is ever bound to
	// one.
	if d.pool != nil {
		d.convDedicated = convDedicatedSerials(cfg.Scanner.Conventional, d.pool.FindBySerial)
	}
	// Voice device list from the pool; empty when no SDRs.
	d.voicePool = d.buildVoicePool(cfg)
	// Wire the voice pool's reacquire hook so a USB disconnect
	// that left a voice dongle's handle stale gets the device
	// re-opened from sdr.Pool on the next Bind, before the call
	// drops. Pool entries share the configured sdr.sample_rate;
	// per-role rate divergence isn't supported today, so the same
	// value used at pool.Open is correct for reacquire. Issue #345.
	if d.pool != nil {
		sampleRate := cfg.SDR.SampleRate
		d.voicePool.SetReacquire(func(serial string) (trunking.Tuner, error) {
			entry, err := d.pool.Reacquire(serial, sampleRate)
			if err != nil {
				return nil, err
			}
			return entry.Device, nil
		})
	}

	if err := d.buildEngine(cfg, log); err != nil {
		return nil, err
	}

	if err := d.buildRecorderAndVoiceDecoder(cfg, log); err != nil {
		return nil, err
	}

	// Displayed-timestamp timezone for human-facing output — the logs, the TUI,
	// and (per the operator's display.timezone opt-in) the API/webhook/rdioscanner
	// payloads. Local by default; "UTC" or any IANA name. A bad name degrades to
	// local with a warning rather than failing startup. Resolved before the
	// broadcast manager and the API server so every consumer shares one location.
	dispLoc, locErr := cfg.Display.LocationStrict()
	if locErr != nil {
		d.log.Warn("display: unknown timezone, falling back to local",
			"timezone", cfg.Display.Timezone, "err", locErr)
	}
	d.displayLoc = dispLoc

	if err := d.buildOutboundFeeds(cfg, log, dispLoc); err != nil {
		return nil, err
	}

	if err := d.buildLogsTrackersAndSinks(cfg, log, dispLoc); err != nil {
		return nil, err
	}

	if err := d.buildComposer(cfg, log); err != nil {
		return nil, err
	}

	// CC cache — JSON file used by the hunter to bias retunes toward
	// the last-known good control channel per system. Optional; nil
	// disables persistence (hunts still work, just without the cache
	// bias).
	if cfg.Storage.CCCacheFile != "" {
		cache, err := trunking.OpenCache(cfg.Storage.CCCacheFile)
		if err != nil {
			return nil, fmt.Errorf("daemon: cc cache: %w", err)
		}
		d.ccCache = cache
	}

	// CC hunter supervisor — opt-in via scanner.cc_hunt.enabled OR
	// by default when at least one trunked system is configured.
	// Constructs an IQ → CC decoder connector alongside (below) so
	// the supervisor's retunes drive a live demod pipeline. Every
	// trunked protocol the config accepts now has a wired live
	// pipeline (P25 Phase 1/2, DMR Tier II/III, NXDN, EDACS, Motorola,
	// LTR, MPT 1327, dPMR, TETRA, D-STAR, YSF) — see the factory map in
	// internal/scanner/ccdecoder/pipelines.go. A protocol with no
	// registered factory would leave its system in `state=hunting`
	// (the connector skips the retune) rather than emitting
	// `cchunt.failed`.
	//
	// Systems whose control channels live on a `role: wideband` device are
	// decoded in parallel by widebandt2; cchuntSystems strips those
	// frequencies so the single-tuner hunt doesn't redundantly (and serially)
	// fight the parallel path (issue #749). When every system is fully
	// wideband-hosted the filtered list is empty and the supervisor — along
	// with its ccdecoder connector — is not built at all.
	cchSystems := cchuntSystems(d.systems, cfg.SDR.Devices)
	if len(cchSystems) > 1 {
		// The single-tuner hunter is a TIME multiplexer: it hunts the systems
		// round-robin and parks on the first that locks until that lock is
		// lost — on a healthy site, never. An operator who lists two TETRA
		// systems whose CCs both sit inside one 200 kHz span sees "systems=2"
		// in the web UI and only one ever decoding (10 Sep report), with no
		// hint that concurrency needs the wideband path. Say so once.
		names := make([]string, 0, len(cchSystems))
		for _, s := range cchSystems {
			names = append(names, s.Name)
		}
		msg := fmt.Sprintf("daemon: %d systems (%s) share ONE control SDR: the single-tuner hunter decodes them one at a time and camps on the first that locks, so the others are hunted only after it loses lock. To decode them concurrently host every control channel on a `role: wideband` device with one `channels:` entry per system (`system:` names which) — see docs/guide-advanced.md \"Following multiple systems and sites\"",
			len(cchSystems), strings.Join(names, ", "))
		log.Warn(msg)
		d.addWarning(msg)
	}
	for _, dev := range cfg.SDR.Devices {
		if dev.Role == "wideband" {
			continue
		}
		if len(dev.Channels) > 0 || len(dev.Conventional) > 0 || dev.VoiceTaps > 0 || dev.TunerStrategy != "" {
			// channels: / voice_taps / tuner_strategy only mean something on a
			// role: wideband device; on any other role they are silently dead
			// config, which is how the 10 Sep two-system TETRA rig ended up with
			// a `channels:` plan that nothing read.
			msg := fmt.Sprintf("daemon: sdr.devices[%s] has role %q but sets channels:/conventional:/voice_taps/tuner_strategy — those keys only apply to role: wideband and are being IGNORED; set role: wideband (with a `system:` on each channel) to decode the listed carriers in parallel",
				dev.Serial, dev.Role)
			log.Warn(msg)
			d.addWarning(msg)
		}
	}
	if d.pool != nil && len(cchSystems) > 0 {
		cchEnabled := cfg.Scanner.CCHunt.Enabled || cfg.Scanner.CCHunt == (config.CCHuntConfig{})
		if cchEnabled {
			controlEntry := d.pool.FirstByRole(sdr.RoleControl)
			if controlEntry != nil {
				// Per-device front-end corrections + DC-spike-avoidance
				// opt-in for this control SDR (matched by serial).
				iqCorrect := false
				iqInvert := false
				dcAvoid := false
				dcAvoidOffsetHz := 0
				for _, dev := range cfg.SDR.Devices {
					if config.SerialKey(dev.Serial) == config.SerialKey(controlEntry.Info.Serial) {
						iqCorrect = dev.IQCorrect
						iqInvert = dev.IQInvert
						dcAvoid = dev.DCAvoid
						dcAvoidOffsetHz = dev.DCAvoidOffsetHz
						break
					}
				}
				// Build the down-converter from the rate the hardware
				// actually delivers, not the requested one (issue #402).
				// The control SDR may run at its own sample_rate (#1411).
				effectiveRate := effectiveStreamRate(log, controlEntry.Device, controlEntry.Info.Serial,
					controlEntry.SampleRateHz(cfg.SDR.SampleRate))
				// DC-spike-avoidance LO offset (issue #402). The same value
				// feeds the cchunt tuner wrapper (shifts the physical LO) and
				// the ccdecoder DDC (mixes the channel back to baseband); the
				// two MUST match. Zero when disabled / no room.
				loOffsetHz := controlLOOffsetHz(effectiveRate, minControlDDCTarget(d.systems), dcAvoid, dcAvoidOffsetHz)
				d.controlLOOffsetHz = loOffsetHz
				if dcAvoid && loOffsetHz == 0 {
					log.Warn("daemon: dc_avoid enabled but no LO offset applied — sample rate has no room above the channel rate, or the explicit dc_avoid_offset_hz exceeds Nyquist (issue #402)",
						"serial", controlEntry.Info.Serial,
						"effective_rate_hz", effectiveRate,
						"dc_avoid_offset_hz", dcAvoidOffsetHz)
				} else if loOffsetHz != 0 {
					log.Info("daemon: DC-spike-avoidance LO offset enabled on control SDR (issue #402)",
						"serial", controlEntry.Info.Serial,
						"lo_offset_hz", int(loOffsetHz))
				}

				// Route the supervisor's retunes through the broker
				// (when present) so SetCenterFreq follows the same
				// broker.SetInner swap path the ccdecoder uses after
				// pool.Reacquire — and so retunes during a future
				// spectrum subscription still hit whatever device the
				// pool now considers authoritative.
				var cchTuner cchunt.Tuner = controlEntry.Device
				if br := d.iqBrokers[controlEntry.Info.Serial]; br != nil {
					cchTuner = br
				}
				// Wrap the tuner so the physical LO lands loOffsetHz below
				// the logical control-channel frequency (issue #402). cchunt /
				// HuntProgress / the CC state machine stay in logical Hz.
				if loOffsetHz != 0 {
					cchTuner = offsetTuner{inner: cchTuner, offsetHz: uint32(loOffsetHz)}
				}
				sup, err := cchunt.New(cchunt.Options{
					Bus:            d.bus,
					Log:            log,
					Tuner:          cchTuner,
					Cache:          d.ccCache,
					Systems:        cchSystems,
					Dwell:          msToDuration(cfg.Scanner.CCHunt.DwellMs, 3*time.Second),
					InitialBackoff: msToDuration(cfg.Scanner.CCHunt.BackoffMs, 5*time.Second),
					MaxBackoff:     msToDuration(cfg.Scanner.CCHunt.MaxBackoffMs, 60*time.Second),
				})
				if err != nil {
					return nil, fmt.Errorf("daemon: cchunt: %w", err)
				}
				d.cchuntSup = sup

				// IQ → CC decoder connector. Owns one StreamIQ
				// loop on the control SDR, subscribes to
				// KindHuntProgress so it learns which system /
				// frequency the supervisor is currently attempting,
				// and pumps IQ through the matching per-protocol
				// pipeline so the CC state machine publishes
				// cc.locked / grant events on the bus. All trunked
				// protocols the config accepts are wired (see the
				// factory map in ccdecoder/pipelines.go); a protocol
				// with no factory logs a "no factory" debug message
				// when its HuntProgress lands and the supervisor
				// stays in `state=hunting`.
				// Avoid the typed-nil trap: a nil *metrics.Metrics
				// wrapped in IQPowerObserver still tests as non-nil
				// inside the decoder. Hand the interface only when
				// the concrete pointer is alive.
				var iqObs ccdecoder.IQPowerObserver
				if d.metrics != nil {
					iqObs = d.metrics
				}
				// Opt-in FEC correction-depth histogram: only wire the
				// observer when metrics.detailed_fec is set, so the decode
				// pipeline does no per-burst correction-depth work in the
				// default deployment. Same typed-nil guard as iqObs.
				var fecObs ccdecoder.FECObserver
				if d.metrics != nil && cfg.Metrics.DetailedFEC {
					fecObs = d.metrics
				}
				// Route the control SDR's IQ through the iqtap broker
				// so secondary observers (live spectrum, future paging /
				// AIS / ADS-B decoders) can Subscribe without disturbing
				// the CC decoder. Tuner goes through the same broker so
				// SetCenterFreq calls land on whichever inner the broker
				// currently wraps (kept in sync with pool.Reacquire via
				// broker.SetInner below).
				var iqSrc ccdecoder.IQSource = controlEntry.Device
				var tuner ccdecoder.Tuner = controlEntry.Device
				if br := d.iqBrokers[controlEntry.Info.Serial]; br != nil {
					iqSrc = br
					tuner = br
				}
				controlSerialForLoss := controlEntry.Info.Serial
				d.ccDecoderOpts = ccdecoder.Options{
					Bus:          d.bus,
					Log:          log,
					Tuner:        tuner,
					IQ:           iqSrc,
					Systems:      d.systems,
					SampleRateHz: float64(effectiveRate),
					Metrics:      iqObs,
					FEC:          fecObs,
					IQCorrect:    iqCorrect,
					Conjugate:    iqInvert,
					LOOffsetHz:   loOffsetHz,
					Autotune:     d.autotune.Get(controlEntry.Info.Serial),
					// 0 → ccdecoder's built-in default (issue #815).
					CarrierOffsetWarnHz: int(cfg.SDR.CarrierOffsetWarnHz),
					// The control SDR's driver drops: a lost chunk ends the
					// stretch the symbol-rate measurement is fitting (#1438).
					UpstreamIQLoss: func() uint64 { return sdr.IQDropCount(controlSerialForLoss) },
					// A baseband record entry with tap: ddc on this control
					// serial tees the narrowband channelized stream (the DDC
					// output the decoder sees) to WAV or FLAC — small,
					// shareable, and replayable with `replay -format wav|flac`.
					DDCRecordDir:    ddcRecordDirForSerial(cfg, controlEntry.Info.Serial),
					DDCRecordFormat: ddcRecordFormatForSerial(cfg, controlEntry.Info.Serial),
					// Same-carrier voice-tap buffer depth (issue #402); 0 → the
					// decoder's built-in default.
					VoiceTapBufferChunks: cfg.Recordings.VoiceTapBufferChunks,
				}
				d.controlSerial = controlEntry.Info.Serial
				// The CC decoder owns StreamIQ on this dongle's broker,
				// so single-channel decoders that share it must Subscribe
				// rather than open a conflicting second stream (#547).
				d.iqPrimary[controlEntry.Info.Serial] = true
				// Reacquire re-requests the configured rate (and re-quantizes
				// on the fresh handle); the decoder, by contrast, is built from
				// the delivered effectiveRate above.
				d.controlSampleRate = controlEntry.SampleRateHz(cfg.SDR.SampleRate)
				dec, err := ccdecoder.New(d.ccDecoderOpts)
				if err != nil {
					return nil, fmt.Errorf("daemon: ccdecoder: %w", err)
				}
				d.ccDecoder = dec
				// Let the supervisor enrich cchunt.failed with the
				// decoder's live IQ-health snapshot so field reports
				// of "constantly getting cchunt.failed" carry the
				// signal level / sample count / one-line cause.
				sup.SetIQHealthProvider(dec)
			} else {
				log.Warn("daemon: scanner.cc_hunt enabled but no control SDR in pool; skipping")
			}
		}
	}

	// Conventional FM scanner — constructed when:
	//   (a) scanner.conventional channels are configured, OR
	//   (b) scanner.manual_tune_enabled is explicitly true, OR
	//   (c) auto-detect finds a spare Voice SDR (>= 2 Voice SDRs
	//       in the pool) AND manual_tune_disabled is not set.
	//
	// Requires its own dedicated Voice SDR (carved out of the pool's
	// voice fleet) and a voice decoder to feed. The scanner
	// publishes synthetic CallStart/CallEnd events through
	// Engine.HandleSyntheticCall, so the recorder, call log, and
	// /api/v1/calls/active surfaces light up like any other call.
	var voiceEntries []*sdr.PoolEntry
	if d.pool != nil {
		voiceEntries = d.pool.AllByRole(sdr.RoleVoice)
	}
	hasConventional := len(cfg.Scanner.Conventional) > 0
	autoEnable := !cfg.Scanner.ManualTuneDisabled && len(voiceEntries) >= 2
	convWanted := hasConventional || cfg.Scanner.ManualTuneEnabled || autoEnable
	if convWanted && autoEnable && !cfg.Scanner.ManualTuneEnabled && !hasConventional {
		log.Info("daemon: scanner: auto-enabling manual tune (spare Voice SDR detected)",
			"voice_sdrs", len(voiceEntries))
	}
	// The scanner needs a voice decoder, not a file recorder: that is the
	// file recorder when recordings.dir is set and the decode-only recorder
	// otherwise, so scanning and its live audio do not require recordings.
	var convRec conventional.Recorder
	if d.voiceDecoder != nil {
		convRec = d.voiceDecoder
		if d.player != nil {
			convRec = convFanoutRecorder{d.voiceDecoder, playerSink{p: d.player, engine: d.engine}}
		}
	}
	if convWanted && d.pool != nil && (d.voiceDecoder == nil || d.engine == nil) {
		// Said aloud since #1329: a scan list that silently never ran was
		// indistinguishable from one hearing only noise.
		log.Warn("daemon: scanner.conventional / manual_tune_enabled configured but the scanner is not built: it needs a voice decoder and the trunking engine",
			"voice_decoder", d.voiceDecoder != nil, "engine", d.engine != nil)
	}
	if d.pool != nil && d.voiceDecoder != nil && d.engine != nil && convWanted {
		if len(voiceEntries) == 0 {
			log.Warn("daemon: scanner.conventional / manual_tune_enabled configured but no Voice SDRs in the pool; skipping")
		} else {
			// One scanner per SDR (issue #1260): channels naming a
			// `device:` scan on that SDR, in parallel with the others; the
			// rest share the scanner SDR the daemon has always used — the
			// last voice SDR, so the trunking engine keeps the first N-1.
			groups := planConvScanGroups(cfg.Scanner.Conventional, voiceEntries, d.pool.FindBySerial, !hasConventional, log)
			// Runtime lockouts persist by frequency when storage is
			// configured (a scanner's lockout memory); without storage
			// they stay runtime-only as before. Every scanner reads the
			// whole set and applies the frequencies on its own list.
			lockedOutHz, onLockout := convLockoutPersistence(d.convLockouts, log)
			for gi, g := range groups {
				cs, err := d.buildConvScanner(cfg, g, convRec, lockedOutHz, onLockout, gi == len(groups)-1, log)
				if err != nil {
					return nil, err
				}
				d.convScans = append(d.convScans, cs)
			}
			if len(groups) > 1 {
				log.Info("conv: scanning on several SDRs in parallel", "scanners", len(groups))
			}
		}
	}
	// Continuous conventional FM channels on wideband dongles (issue #1288).
	if len(d.wbConvChannels) > 0 {
		if d.voiceDecoder == nil || d.engine == nil {
			log.Warn("daemon: wideband conventional channels configured but no voice decoder / trunking engine; they will not run")
		} else if err := d.buildWidebandConvScanners(convRec, log); err != nil {
			return nil, err
		}
	}
	// Gate the composer's FM chain on the scanners' live squelch decision so
	// the hangtime tail records as silence instead of AGC-boosted receiver
	// noise (issue #1090). Set here (not in buildComposer's Options) because
	// the composer is built before the scanners exist.
	if all := append(append([]*conventional.Scanner(nil), d.convScans...), d.wbConvScans...); d.composer != nil && len(all) > 0 {
		d.composer.SetSquelchState(convSquelchMux(all))
	}

	// Wide-band DMR Tier II engines — one per dongle the operator
	// pinned to `role: wideband` in config. Each engine fans the
	// dongle's IQ stream out to N independent T2 receivers + state
	// machines via internal/dsp/tuner, letting a single SDR cover
	// every repeater inside its IQ bandwidth (typically a 2.4 MHz
	// cluster around a chosen centre frequency).
	if d.pool != nil {
		for _, devCfg := range cfg.SDR.Devices {
			if devCfg.Role != "wideband" {
				continue
			}
			entry := d.pool.FindBySerial(devCfg.Serial)
			if entry == nil {
				log.Warn("daemon: wideband: dongle with configured serial not in pool",
					"serial", devCfg.Serial)
				continue
			}
			channels := make([]widebandt2.ChannelConfig, 0, len(devCfg.Channels)+len(devCfg.Conventional))
			for _, ch := range devCfg.Channels {
				channels = append(channels, widebandt2.ChannelConfig{
					FrequencyHz:        ch.FrequencyHz,
					SystemName:         ch.System,
					P25Phase1DemodMode: ch.P25Phase1DemodMode,
				})
			}
			// Tap-only analog FM / AM channels; their scanners read the
			// taps through the sources buildWidebandConvSources registered.
			channels = append(channels, widebandConvTapChannels(devCfg.Conventional)...)
			// Route IQ + tuning through the iqtap broker so the live
			// spectrum view (and any other secondary observer) can
			// Subscribe to chunk copies. Without the broker indirection
			// the engine's StreamIQ would bypass the fan-out goroutine
			// and its SetCenterFreq would skip the broker's centerHz
			// cache, leaving spectrum frames empty and stamped at 0.
			// Mirrors the CC decoder wiring above.
			var iqDev sdr.Device = entry.Device
			if br := d.iqBrokers[entry.Info.Serial]; br != nil {
				iqDev = br
			}
			// Build the per-channel DDCs from the rate the dongle actually
			// streams, not the requested rate — otherwise every tap's symbol
			// clock drifts on non-exact-divisor rates (issue #402). Query the
			// raw entry.Device: the iqtap broker doesn't forward the optional
			// ActualSampleRate() extension. Mirrors the CC decoder above.
			// A wideband SDR may run at its own sample_rate (#1411).
			effectiveRate := effectiveStreamRate(log, entry.Device, entry.Info.Serial,
				entry.SampleRateHz(cfg.SDR.SampleRate))
			// Per-channel + whole-capture IQ-power diagnostics (issue #749).
			// Same typed-nil guard as the CC decoder above: a nil
			// *metrics.Metrics wrapped in the interface still tests non-nil
			// inside the engine, so hand it over only when the concrete
			// pointer is alive.
			var wbIQObs widebandt2.IQPowerObserver
			if d.metrics != nil {
				wbIQObs = d.metrics
			}
			eng, err := widebandt2.New(widebandt2.Options{
				Log:           log,
				Bus:           d.bus,
				Device:        iqDev,
				SampleRateHz:  effectiveRate,
				CenterFreqHz:  devCfg.CenterFreqHz,
				TunerStrategy: devCfg.TunerStrategy,
				Channels:      channels,
				Systems:       d.systems,
				Serial:        entry.Info.Serial,
				Metrics:       wbIQObs,
				Gain:          devCfg.Gain,
				// A group member may carry no channel (it is there for
				// voice-grant coverage / the stitched spectrum view); its
				// engine still owns the stream its broker fans out.
				// A voice-only device (voice_taps, no channels, #1411)
				// likewise: a separate control SDR decodes the grants
				// and this engine only streams IQ to the voice taps.
				AllowNoChannels: devCfg.Group != "" || devCfg.VoiceTaps > 0,
				Group:           devCfg.Group,
				// One retunable control tap walks the system's control
				// channels instead of a tap per candidate (#1412).
				// ControlHunts is the multi-system form: one tap per
				// listed system.
				ControlHunt:       devCfg.ControlHunt,
				ControlHuntSystem: devCfg.ControlSystem,
				ControlHuntDwell:  time.Duration(devCfg.ControlDwellMs) * time.Millisecond,
				ControlHunts:      widebandControlHuntSpecs(devCfg.ControlHunts),
			})
			if err != nil {
				return nil, fmt.Errorf("daemon: widebandt2 %q: %w", devCfg.Serial, err)
			}
			d.widebandT2 = append(d.widebandT2, eng)
			d.warnOLSFallback(devCfg.Serial, devCfg.TunerStrategy, effectiveRate, eng)
			d.bindWidebandSharedTaps(entry.Info.Serial, eng, log)
			// This engine owns StreamIQ on the dongle's broker; mark the
			// serial so a single-channel decoder pinned to the same dongle
			// Subscribes instead of opening a second stream (#547).
			d.iqPrimary[entry.Info.Serial] = true

			// DMR Tier III trunk autoconfiguration: for any control channel
			// whose system has no dmr_band_plan, attach a learner that
			// discovers the LCN→frequency plan from grants + RF onsets and
			// hot-swaps it into the running control channel. Requires the
			// dongle's iqtap broker (for onset detection + decode-confirmation
			// taps); without it the learner can't run.
			if br := d.iqBrokers[entry.Info.Serial]; br != nil {
				d.attachDMRLearners(devCfg, channels, eng, br, effectiveRate, log)
			}
			// Virtual voice taps for this dongle are built earlier by
			// buildVirtualVoiceTuners (before the voice pool and composer
			// are constructed) so trunked grants inside the IQ window have
			// a device to land on. See issue #422.
		}
	}

	d.buildPeripheralReceivers(cfg, log)

	if err := d.buildStorage(cfg, log); err != nil {
		return nil, err
	}
	// Speech-to-text backend — optional (transcription.enabled). Built after
	// storage so transcripts can be stored on the call rows; it subscribes to
	// the bus here, before Run, so no finished recording is missed.
	if tr, err := buildTranscriber(cfg.Transcription, d.bus, d.db, log); err != nil {
		return nil, fmt.Errorf("daemon: transcription: %w", err)
	} else if tr != nil {
		d.transcriber = tr
		log.Info("transcription enabled", "url", cfg.Transcription.URL, "model", cfg.Transcription.ModelOrDefault())
	}

	if err := d.buildAPIServer(cfg, version, log); err != nil {
		return nil, err
	}

	// rigctld TCP server — optional. Exposes the control SDR's
	// frequency to external Hamlib clients (loggers, sat trackers).
	// Wired only when an SDR is in the pool *and* the operator opted
	// in via api.rigctld in the YAML; otherwise stays off so a daemon
	// without a tuner doesn't pretend to be a controllable rig.
	if cfg.API.Rigctld != "" && d.pool != nil {
		ctrlEntry := d.pool.FirstByRole(sdr.RoleControl)
		if ctrlEntry == nil {
			log.Warn("daemon: rigctld configured but no control SDR in pool; skipping")
		} else {
			var rigCtrl rigctld.Controller
			if br := d.iqBrokers[ctrlEntry.Info.Serial]; br != nil {
				rigCtrl = brokerRigController{serial: ctrlEntry.Info.Serial, broker: br}
			} else {
				rigCtrl = &poolRigController{serial: ctrlEntry.Info.Serial, dev: ctrlEntry.Device}
			}
			rs, err := rigctld.New(cfg.API.Rigctld, rigCtrl, log)
			if err != nil {
				return nil, fmt.Errorf("daemon: rigctld: %w", err)
			}
			d.rigctld = rs
		}
	}

	// gRPC — optional.
	if cfg.API.GRPCAddr != "" {
		grpcOpts := api.GRPCServerOptions{
			Addr:          cfg.API.GRPCAddr,
			Systems:       d.systems,
			Talkgroups:    d.talkgroups,
			RIDs:          d.rids,
			Engine:        d.engine,
			Audio:         d.audioPub,
			Log:           log,
			Diagnostics:   d.newDiagCollector(),
			VerboseErrors: cfg.Diagnostics.VerboseErrors,
			TLSCert:       cfg.API.TLSCert,
			TLSKey:        cfg.API.TLSKey,
			DisplayLoc:    d.displayLoc,
		}
		if d.affiliations != nil {
			grpcOpts.Affiliations = affiliationProvider{d.affiliations}
		}
		if d.db != nil {
			grpcOpts.History = api.HistoryFromStorage(d.db)
		}
		gsrv, err := api.NewGRPCServer(grpcOpts)
		if err != nil {
			return nil, fmt.Errorf("daemon: grpc api: %w", err)
		}
		d.grpcAPI = gsrv
	}

	return d, nil
}

// Run starts every long-lived goroutine and blocks until ctx cancels
// (or an essential component fails). Each component returns its own
// error; non-essential errors land on the log, essential errors
// cancel the daemon's internal context so the launcher / TUI doesn't
// keep running against a half-dead daemon.
//
// Run also closes d.Ready() once the spawned components have settled.
// "Settled" today is conservative — a brief 250 ms timer after every
// spawn call has fired — but ensures the HTTP listener bound (so the
// launcher's TUI/web flow can reach it) before the prompt appears.
// enhancerConfigFromYAML projects the YAML recordings.enhance block into
// the runtime mbe.EnhancerConfig the recorder/decoders consume. Numeric
// zero values are left zero here and backfilled from
// mbe.DefaultEnhancerConfig downstream (WithDefaults), so an operator who
// only sets `enabled: true` gets the full default chain.

// buildLogsTrackersAndSinks constructs the optional message/power/event logs,
// the always-on affiliation/site/grant trackers, and the tone-out / live-player /
// audio-publisher PCM sinks. Extracted verbatim from NewDaemonWithPath so the
// constructor reads as a sequence of subsystem builders.
func (d *Daemon) buildLogsTrackersAndSinks(cfg config.Config, log *slog.Logger, dispLoc *time.Location) error {
	// Decoded-message log — optional. Subscribes to the bus and writes
	// a human-readable text log of every trunking event.
	if cfg.Log.MessageLog.Enabled && cfg.Log.MessageLog.Path != "" {
		ml, err := gtlog.NewMessageLog(gtlog.MessageLogOptions{
			Bus:       d.bus,
			Path:      cfg.Log.MessageLog.Path,
			MaxSizeMB: cfg.Log.MessageLog.MaxSizeMB,
			Loc:       dispLoc,
		})
		if err != nil {
			return fmt.Errorf("daemon: message log: %w", err)
		}
		d.messageLog = ml
	}

	// Power log — optional. Subscribes to the bus and writes a
	// decode-activity-gated, per-channel IQ-power log (low-power windows
	// only by default; every active window when all_windows is set).
	if cfg.Log.PowerLog.Enabled && cfg.Log.PowerLog.Path != "" {
		pl, err := gtlog.NewPowerLog(gtlog.PowerLogOptions{
			Bus:        d.bus,
			Path:       cfg.Log.PowerLog.Path,
			MaxSizeMB:  cfg.Log.PowerLog.MaxSizeMB,
			AllWindows: cfg.Log.PowerLog.AllWindows,
			Loc:        dispLoc,
		})
		if err != nil {
			return fmt.Errorf("daemon: power log: %w", err)
		}
		d.powerLog = pl
	}

	// Event log — optional. Subscribes to the bus and writes every event as
	// one JSON line (JSONL/NDJSON), using the same wire envelope as the SSE/WS
	// streams so a recorded session matches what the web UI consumes. Captures
	// ALL event kinds, so it's the artifact to hand to support when a decode
	// looks wrong but there's no raw IQ to replay.
	if cfg.Log.EventLog.Enabled && cfg.Log.EventLog.Path != "" {
		el, err := gtlog.NewEventLog(gtlog.EventLogOptions{
			Bus:       d.bus,
			Path:      cfg.Log.EventLog.Path,
			MaxSizeMB: cfg.Log.EventLog.MaxSizeMB,
			Encode: func(ev events.Event) ([]byte, error) {
				return json.Marshal(api.EventToDTO(ev))
			},
		})
		if err != nil {
			return fmt.Errorf("daemon: event log: %w", err)
		}
		d.eventLog = el
	}

	// Affiliation tracker — always on. Subscribes to the bus and
	// maintains the protocol-agnostic unit-activity table surfaced at
	// GET /api/v1/affiliations.
	{
		at, err := trunking.NewAffiliationTracker(trunking.AffiliationTrackerOptions{Bus: d.bus})
		if err != nil {
			return fmt.Errorf("daemon: affiliation tracker: %w", err)
		}
		d.affiliations = at
	}

	// Site tracker — always on. Subscribes to the bus and accumulates
	// the P25 sites discovered from the control channel, surfaced at
	// GET /api/v1/sites.
	{
		st, err := trunking.NewSiteTracker(trunking.SiteTrackerOptions{Bus: d.bus})
		if err != nil {
			return fmt.Errorf("daemon: site tracker: %w", err)
		}
		d.siteTracker = st
	}

	// Grant tracker — always on. Subscribes to the bus and retains a
	// bounded, most-recent-first log of decoded control-channel grants,
	// surfaced at GET /api/v1/grants (the pollable form of the KindGrant
	// SSE stream, issue #915).
	{
		gt, err := trunking.NewGrantTracker(trunking.GrantTrackerOptions{Bus: d.bus})
		if err != nil {
			return fmt.Errorf("daemon: grant tracker: %w", err)
		}
		d.grantTracker = gt
	}

	// Traffic tracker — always on, like the grant tracker: the runs of
	// traffic that no decoded grant accounts for (a TETRA cell that encrypts
	// its signalling shows its calls only this way), at GET /api/v1/traffic.
	{
		tt, err := trunking.NewTrafficTracker(trunking.TrafficTrackerOptions{Bus: d.bus})
		if err != nil {
			return fmt.Errorf("daemon: traffic tracker: %w", err)
		}
		d.trafficTracker = tt
	}

	// Tone-out detector — optional. Built before the composer so it can
	// share the composer's PCM sink via fanoutSink.
	if len(cfg.ToneOut.Profiles) > 0 {
		profiles, err := toneProfilesFromConfig(cfg.ToneOut.Profiles)
		if err != nil {
			return fmt.Errorf("daemon: tone-out: %w", err)
		}
		det, err := toneout.New(toneout.Options{
			Bus:        d.bus,
			Profiles:   profiles,
			SampleRate: cfg.Recordings.SampleRate,
			Log:        log,
		})
		if err != nil {
			return fmt.Errorf("daemon: tone-out: %w", err)
		}
		d.toneout = det
	}

	// Live audio player — optional. Independent of the composer; if
	// enabled, we feed it as one fan-out arm alongside the recorder.
	// Defaults to disabled so headless servers stay quiet.
	// The live rate: the web stream's WAV header reads it back from the
	// player, and wireLiveSinks converts every live feed into it.
	playerSampleRate := liveRatesFor(cfg).liveHz
	pl, err := player.New(player.Config{
		Enabled:    cfg.Audio.Enabled,
		Device:     cfg.Audio.Device,
		SampleRate: playerSampleRate,
		BufferMs:   cfg.Audio.BufferMs,
		Volume:     cfg.Audio.Volume,
		Muted:      cfg.Audio.Muted,
	}, log)
	if err != nil {
		return fmt.Errorf("daemon: player: %w", err)
	}
	d.player = pl

	// Audio publisher — fans decoded PCM out to gRPC StreamAudio
	// subscribers. Constructed unconditionally so the gRPC server
	// can register the RPC; if no composer is wired downstream
	// the publisher just sits idle (no producers, no consumers
	// matter). Run is spawned by Daemon.Run.
	audioPub, err := api.NewAudioPublisher(d.bus, log)
	if err != nil {
		return fmt.Errorf("daemon: audio publisher: %w", err)
	}
	d.audioPub = audioPub
	return nil
}

// buildEngine constructs the trunking engine and the per-system
// encryption-policy / configured-key maps it resolves grants against.
// Extracted verbatim from NewDaemonWithPath.
func (d *Daemon) buildEngine(cfg config.Config, log *slog.Logger) error {
	// Build the system -> configured key-ID set the engine uses to exempt
	// decryptable calls from the encrypted-call policy (issue #711). The
	// raw key material stays in config; only the presence of a matching
	// KeyID matters for the policy decision.
	configuredKeysBySystem := func(systems []config.SystemConfig) map[string]map[uint16]bool {
		var out map[string]map[uint16]bool
		for _, s := range systems {
			if len(s.EncryptionKeys) == 0 {
				continue
			}
			ids := make(map[uint16]bool, len(s.EncryptionKeys))
			for _, k := range s.EncryptionKeys {
				ids[k.KeyID] = true
			}
			if out == nil {
				out = make(map[string]map[uint16]bool)
			}
			out[s.Name] = ids
		}
		return out
	}

	// Build the per-system encrypted-call policy maps the engine resolves
	// by grant System name (trunking.systems[].encrypted_calls). A system
	// with no override is simply absent and defaults to follow / the engine
	// default window. Issue #711.
	encryptedModesBySystem := func(systems []config.SystemConfig) map[string]trunking.EncryptedMode {
		var out map[string]trunking.EncryptedMode
		for _, s := range systems {
			m := trunking.ParseEncryptedMode(s.EncryptedCalls.Mode)
			if m == trunking.EncryptedFollow {
				continue // default — no entry needed
			}
			if out == nil {
				out = make(map[string]trunking.EncryptedMode)
			}
			out[s.Name] = m
		}
		return out
	}
	// trunking.systems[].data_calls (#1429), the same shape.
	dataModesBySystem := func(systems []config.SystemConfig) map[string]trunking.DataMode {
		var out map[string]trunking.DataMode
		for _, s := range systems {
			m := trunking.ParseDataMode(s.DataCalls.Mode)
			if m == trunking.DataFollow {
				continue // default — no entry needed
			}
			if out == nil {
				out = make(map[string]trunking.DataMode)
			}
			out[s.Name] = m
		}
		return out
	}
	encryptedFollowsBySystem := func(systems []config.SystemConfig) map[string]time.Duration {
		var out map[string]time.Duration
		for _, s := range systems {
			if s.EncryptedCalls.MetadataFollowMs <= 0 {
				continue // use engine default
			}
			if out == nil {
				out = make(map[string]time.Duration)
			}
			out[s.Name] = time.Duration(s.EncryptedCalls.MetadataFollowMs) * time.Millisecond
		}
		return out
	}

	// trunking.systems[].scan_mode (issue #1476): a system with its own
	// scan mode is gated by it, every other system by scanner.scan_mode.
	// Said in the log, because "why is this talkgroup not followed" is
	// otherwise answered by the global mode alone.
	scanModes := scanModesBySystem(cfg.Trunking.Systems)
	if len(scanModes) > 0 {
		log.Info("engine: systems with their own scan_mode (the others use scanner.scan_mode)",
			"scanner_scan_mode", trunking.ParseScanMode(cfg.Scanner.ScanMode).String(),
			"systems", scanModeLogList(scanModes))
	}

	// encrypted_calls (issues #711, #1475): say which systems turn
	// encrypted calls away and for how long a transmission found encrypted
	// is left alone, because "why was this talkgroup not followed" is
	// otherwise answered only at debug level.
	if list := encryptedRecheckLogList(cfg.Trunking.Systems); len(list) > 0 {
		log.Info("engine: systems that turn encrypted calls away (P25: a transmission found encrypted is not followed again until its recheck time is up)",
			"systems", list)
	}

	engine, err := trunking.NewEngine(trunking.EngineOptions{
		Bus:               d.bus,
		Log:               log,
		VoicePool:         d.voicePool,
		Talkgroups:        d.talkgroups,
		ScanMode:          trunking.ParseScanMode(cfg.Scanner.ScanMode),
		ScanModes:         scanModes,
		CallTimeout:       engineCallTimeout(cfg.Trunking, log),
		EncryptedModes:    encryptedModesBySystem(cfg.Trunking.Systems),
		EncryptedFollows:  encryptedFollowsBySystem(cfg.Trunking.Systems),
		EncryptedRechecks: encryptedRechecksBySystem(cfg.Trunking.Systems),
		DataModes:         dataModesBySystem(cfg.Trunking.Systems),
		ConfiguredKeys:    configuredKeysBySystem(d.keySystems),
		// Same per-transmission grouping the voice composer uses (below): lets the
		// engine roll a TETRA recording on a talker change so each over is
		// attributed to its own source.
		SplitPerTransmission: cfg.Trunking.VoiceCallGrouping != "conversation",
	})
	if err != nil {
		return fmt.Errorf("daemon: engine: %w", err)
	}
	d.engine = engine
	return nil
}

// engineDefaultCallTimeout mirrors trunking.NewEngine's default for a zero
// CallTimeout.
const engineDefaultCallTimeout = 30 * time.Second

// engineWatchdogHangtimeMargin is how far the engine's inactivity watchdog
// runs past voice_hangtime_ms, so the composer's own hangtime end (polled
// every 200 ms) always fires first.
const engineWatchdogHangtimeMargin = 5 * time.Second

// engineCallTimeout resolves the engine's inactivity watchdog. The watchdog
// is a backstop: the composer ends a call voice_hangtime_ms after its last
// voice frame and only touches the engine while voice is arriving. A hangtime
// longer than the watchdog therefore never took effect — the watchdog reaped
// the held call first (#1242: voice_hangtime_ms 50000 with the default 30 s
// call timeout ended conversation-grouped calls ~30 s after their last voice,
// not 50 s). The watchdog is raised to cover the hangtime, with a WARN so the
// effective value is visible.
func engineCallTimeout(tc config.TrunkingConfig, log *slog.Logger) time.Duration {
	timeout := time.Duration(tc.CallTimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = engineDefaultCallTimeout
	}
	hangtime := time.Duration(tc.VoiceHangtimeMs) * time.Millisecond
	if need := hangtime + engineWatchdogHangtimeMargin; hangtime > 0 && timeout < need {
		if log != nil {
			log.Warn("trunking: call_timeout_ms is shorter than voice_hangtime_ms; raising the call watchdog so the hangtime takes effect",
				"call_timeout", timeout, "voice_hangtime", hangtime, "effective_call_timeout", need)
		}
		timeout = need
	}
	return timeout
}

// buildOutboundFeeds constructs the optional outbound call-streaming manager
// and the optional grant-webhook sinks. Extracted verbatim from NewDaemonWithPath.
func (d *Daemon) buildOutboundFeeds(cfg config.Config, log *slog.Logger, dispLoc *time.Location) error {
	// Outbound call-streaming manager — optional. Subscribes to the
	// bus at construction so calls completed before Run starts are
	// not lost. Built only when at least one feed is enabled.
	{
		bcastRate := int(cfg.Recordings.SampleRate)
		if bcastRate == 0 {
			bcastRate = 8000
		}
		mgr, err := buildBroadcastManager(cfg.Broadcast, cfg.Recordings.Normalize, bcastRate, d.bus, dispLoc, log)
		if err != nil {
			return fmt.Errorf("daemon: broadcast: %w", err)
		}
		if mgr != nil {
			d.broadcast = mgr
			log.Info("outbound call streaming enabled", "backends", mgr.Backends())
		}
	}

	// Push grant-webhook sinks — optional. Each POSTs one JSON object per
	// decoded control-channel grant (the push form of GET /api/v1/grants,
	// issue #915 / #268). Subscribes to the bus at construction so grants
	// decoded before Run starts are not lost. Built only when at least one
	// feed is enabled.
	{
		hooks, err := buildGrantWebhooks(cfg.Broadcast, d.bus, dispLoc, log)
		if err != nil {
			return fmt.Errorf("daemon: grant webhook: %w", err)
		}
		if len(hooks) > 0 {
			d.grantHooks = hooks
			log.Info("grant webhook sinks enabled", "count", len(hooks))
		}
	}

	// Alert rules + notification channels — optional. Built only when at
	// least one rule is enabled.
	{
		mgr, err := buildAlertsManager(cfg.Alerts, d.bus, d.rids, log)
		if err != nil {
			return fmt.Errorf("daemon: alerts: %w", err)
		}
		if mgr != nil {
			d.alerts = mgr
			log.Info("alert rules enabled", "rules", mgr.Rules(), "channels", mgr.Channels())
		}
	}
	return nil
}

// buildRecorderAndVoiceDecoder constructs the optional file recorder and the
// voice decoder (the file recorder when recording is configured, otherwise a
// decode-only recorder so digital voice still reaches the live stream).
// Extracted verbatim from NewDaemonWithPath.
func (d *Daemon) buildRecorderAndVoiceDecoder(cfg config.Config, log *slog.Logger) error {
	// recordings.voice_profile applied onto the explicit vocoder /
	// enhance knobs (a preset only fills defaults; explicit values win).
	voiceCal := cfg.Recordings.ResolveVoiceCalibration()
	// Recorder is optional; needs a target directory.
	if cfg.Recordings.Dir != "" {
		// Default protocol→vocoder map, optionally swapping DMR to the
		// opt-in "warm" decoder (gentle high-shelf, issue #644).
		var vocoderMap map[string]string
		if cfg.Recordings.WarmDMRAudio {
			vocoderMap = voice.DefaultVocoderForProtocol()
			for _, proto := range []string{"dmr-tier1", "dmr-tier2", "dmr-tier3"} {
				vocoderMap[proto] = ambe2.DMRWarmVocoderName
			}
		}
		rec, err := voice.NewRecorder(voice.RecorderOptions{
			Bus:           d.bus,
			Log:           log,
			OutDir:        cfg.Recordings.Dir,
			Format:        recordingsFormat(cfg),
			SampleRate:    cfg.Recordings.SampleRate,
			WriteRaw:      cfg.Recordings.WriteRaw,
			WriteMBE:      cfg.Recordings.MBEFiles,
			SkipEncrypted: cfg.Recordings.SkipEncrypted,
			MuteEncrypted: cfg.Recordings.MuteEncrypted,
			MinDuration:   time.Duration(cfg.Recordings.MinDurationMs) * time.Millisecond,
			Observer:      recorderObserver(d.metrics),
			KeyConfigured: buildKeyConfigured(d.keySystems),
			// Trunk-recorder .json sidecar per recording; tri-state, defaults ON.
			WriteCallJSON:      cfg.Recordings.WriteCallJSON == nil || *cfg.Recordings.WriteCallJSON,
			VocoderForProtocol: vocoderMap,
			// Same display timezone the logs/TUI/API use, so WAV filenames
			// carry the local wall-clock rather than UTC. Resolved here
			// directly (d.displayLoc is assigned a few lines below, after
			// this block) via the idempotent Location() helper.
			DisplayLoc:       cfg.Display.Location(),
			FilenameTemplate: cfg.Recordings.FilenameTemplate,
			PathTemplate:     cfg.Recordings.PathTemplate,
			Normalize: voice.NormalizeConfig{
				Enabled:      cfg.Recordings.Normalize.AppliesToRecording(),
				TargetLUFS:   cfg.Recordings.Normalize.TargetLUFS,
				TruePeakDBTP: cfg.Recordings.Normalize.TruePeakDBTP,
				MaxBoostDB:   cfg.Recordings.Normalize.MaxBoostDB,
			},
			// recordings.voice_profile resolves the reference-decoder preset
			// onto the explicit knobs (explicit values win).
			Enhance: enhancerConfigFromYAML(voiceCal.Enhance),
			// Spec-faithful §6.2 spectral-amplitude enhancement: tri-state,
			// defaults ON. Applies to the recorded WAV and the live fan-out.
			SpecAmplitudeEnhance: cfg.Recordings.SpecAmplitudeEnhance == nil || *cfg.Recordings.SpecAmplitudeEnhance,
			UnvoicedGain:         voiceCal.UnvoicedGain,
			Dedup: voice.DedupConfig{
				Enabled: cfg.Recordings.Dedup.Enabled,
				Window:  cfg.Recordings.Dedup.Window(),
			},
		})
		if err != nil {
			return fmt.Errorf("daemon: recorder: %w", err)
		}
		d.recorder = rec
	}

	// Voice decoder for live audio. When recording is configured the file
	// recorder above doubles as the decoder; otherwise — as long as there's a
	// pool to source voice from — build a decode-only recorder (empty OutDir,
	// writes no files) so digital calls are still decoded and fanned to the web
	// stream. Without this, live audio silently required recordings.dir: no
	// recorder meant no composer and no decoded PCM ever reached the browser.
	d.voiceDecoder = d.recorder
	if d.voiceDecoder == nil && d.pool != nil {
		var vocoderMap map[string]string
		if cfg.Recordings.WarmDMRAudio {
			vocoderMap = voice.DefaultVocoderForProtocol()
			for _, proto := range []string{"dmr-tier1", "dmr-tier2", "dmr-tier3"} {
				vocoderMap[proto] = ambe2.DMRWarmVocoderName
			}
		}
		dec, err := voice.NewRecorder(voice.RecorderOptions{
			Bus:                d.bus,
			Log:                log,
			OutDir:             "", // decode-only: decode + live tap, no files
			SampleRate:         cfg.Recordings.SampleRate,
			VocoderForProtocol: vocoderMap,
			DisplayLoc:         cfg.Display.Location(),
			// Voice enhancement operates on decoded PCM, so it applies to the
			// live stream too; loudness/normalize are file-only and omitted.
			Enhance: enhancerConfigFromYAML(voiceCal.Enhance),
			// Spec-faithful §6.2 spectral-amplitude enhancement: tri-state,
			// defaults ON. Live decode-only path (no files).
			SpecAmplitudeEnhance: cfg.Recordings.SpecAmplitudeEnhance == nil || *cfg.Recordings.SpecAmplitudeEnhance,
			UnvoicedGain:         voiceCal.UnvoicedGain,
		})
		if err != nil {
			return fmt.Errorf("daemon: voice decoder: %w", err)
		}
		d.voiceDecoder = dec
	}
	return nil
}

// buildComposer wires the voice composer when there is a device pool to
// source IQ from and a voice decoder to feed PCM into: it assembles the
// PCM/raw sink fan-out (recorder + tone-out + player + audio publisher, with
// the digital live-stream tap and optional live-loudness AGC) and the optional
// cryptolab capture sink. Extracted verbatim from NewDaemonWithPath.
func (d *Daemon) buildComposer(cfg config.Config, log *slog.Logger) error {
	// Composer is wired when we have a Voice device pool to source IQ
	// from + a voice decoder to feed PCM into. Without an SDR pool there's
	// nothing to demod. The decoder is the file recorder when recording is
	// configured, otherwise a decode-only recorder — either way it decodes
	// digital voice and taps PCM to the live stream.
	if d.pool != nil && d.voiceDecoder != nil {
		// Fan PCM to the decoder + tone-out (if configured) + live player + gRPC publisher.
		//
		// Digital protocols (P25, DMR, NXDN, …) reach the composer as
		// raw vocoder frames and fan out only to the recorder — the
		// lone decoder. Tap the PCM the recorder decodes and forward it
		// to the live STREAM consumers — the network publisher
		// (WebUI/gRPC) and the tone-out detector — so digital calls are
		// heard live, not just analog FM (issue #598).
		//
		// The host speaker player is deliberately EXCLUDED from this
		// tap: routing decoded digital PCM there plays the call on the
		// local speaker while the WebUI streams the same PCM, and on one
		// machine the two offset playbacks echo / comb-filter (issue
		// #598 follow-up). Analog FM still reaches the host player via
		// the composer's main `sinks` fanout below; digital
		// host-speaker playback is out of scope. The recorder itself is
		// also excluded (it already wrote the WAV from its own decode).
		//
		// The two feeds arrive at different rates (analog at
		// recordings.sample_rate, decoded digital always at 8 kHz), so
		// wireLiveSinks converts each to the rate its consumer runs at
		// (#1242).
		lr := liveRatesFor(cfg)
		d.audioPub.SetSampleRate(lr.liveHz)
		var tone, pl composer.PCMSink
		if d.toneout != nil {
			tone = d.toneout
		}
		if d.player != nil {
			pl = playerSink{p: d.player, engine: d.engine}
		}
		// Optionally level the decoded digital PCM before it reaches the
		// network stream so live loudness tracks the loudness-normalized
		// recordings (audio.live_loudness, default off). The tone-out
		// detector is left on the raw PCM — its Goertzel matched filters
		// key off absolute tone levels.
		var level func(composer.PCMSink) composer.PCMSink
		if cfg.Audio.LiveLoudness {
			level = func(next composer.PCMSink) composer.PCMSink {
				lls := newLiveLoudnessSink(next, decodedPCMHz, d.bus, log)
				d.liveLoudness = lls
				log.Info("audio: live-loudness AGC enabled for digital stream")
				return lls
			}
		}
		sinks, liveSinks := wireLiveSinks(lr, d.voiceDecoder, tone, pl, d.audioPub, level)
		d.voiceDecoder.SetDecodedPCMSink(fanoutSink(liveSinks))
		// Raw vocoder frames fan straight to the publisher (the only raw
		// consumer): include_raw subscribers get the un-decoded IMBE / AMBE
		// bytes. This path bypasses live-loudness — that AGC only makes sense
		// on decoded PCM, not on un-decoded codec frames.
		d.voiceDecoder.SetRawFrameSink(d.audioPub)

		var sink composer.PCMSink = d.voiceDecoder
		if len(sinks) > 1 {
			sink = fanoutSink(sinks)
			// Surface the fanout wiring at startup so operators can
			// confirm from logs that the raw-frame path is in place.
			// Before the fanoutSink.WriteRawFrame fix (issue #356), a
			// multi-sink config silently dropped every IMBE / AMBE
			// frame and there was nothing in the logs to tell the
			// operator the audio path was broken.
			log.Info("composer: sink fanout configured",
				"count", len(sinks), "raw_frames_supported", true)
		} else {
			log.Info("composer: sink direct configured")
		}
		// Optional cryptolab crypto-frame capture: when configured, the
		// composer hands each encrypted P25 Phase 1 superframe's MI +
		// encrypted voice frames to this sink (JSONL consumed by
		// `gophertrunk cryptolab ks`). Nil when unset, so the voice path
		// runs unchanged.
		var cryptoSink cryptocap.Sink
		if path := cfg.Recordings.CryptoCapturePath; path != "" {
			cw, err := cryptocap.NewFileWriter(path)
			if err != nil {
				return fmt.Errorf("daemon: crypto capture: %w", err)
			}
			d.cryptoCap = cw
			cryptoSink = cw
			log.Info("daemon: cryptolab crypto-frame capture enabled", "path", path)
		}
		// Operator-held decryption keys (trunking.systems[].encryption_keys):
		// the DMR voice chain descrambles Enhanced Privacy (RC4) calls whose
		// PI header names a configured key id. Nil when none are configured.
		keyResolver := buildKeyResolver(d.keySystems, log)
		if keyResolver != nil {
			log.Info("daemon: in-process decryption keys configured (DMR enhanced privacy / P25 ADP, DES, AES / NXDN scrambler)")
		}
		comp, err := composer.New(composer.Options{
			Bus:           d.bus,
			Devices:       &poolDevices{pool: d.pool, rateHz: cfg.SDR.SampleRate, virtualMap: d.virtualVoiceMap(), scannerBrokers: d.scannerBrokers, scannerLOOffsets: d.scannerLOOffsets},
			Sink:          sink,
			Engine:        d.engine,
			Autotune:      d.autotune,
			CryptoSink:    cryptoSink,
			KeyResolver:   keyResolver,
			Log:           log,
			IQSampleRate:  cfg.SDR.SampleRate,
			PCMSampleRate: cfg.Recordings.SampleRate,
			VoiceHangtime: time.Duration(cfg.Trunking.VoiceHangtimeMs) * time.Millisecond,
			// Default ("" / "transmission") splits one file per over;
			// "conversation" keeps same-talkgroup overs together.
			SplitPerTransmission: cfg.Trunking.VoiceCallGrouping != "conversation",
			Equalizer: composer.EqualizerConfig{
				Enabled:  cfg.Recordings.Equalizer.Enabled,
				Taps:     cfg.Recordings.Equalizer.Taps,
				StepSize: cfg.Recordings.Equalizer.StepSize,
			},
			// Analog-FM voice de-emphasis + anti-alias audio low-pass + a
			// sub-audible/DC high-pass. All default on so conventional-scanner /
			// analog voice recordings aren't harsh, hiss-ridden, or hum-ridden
			// (issue #1184); operators tune or disable via recordings.fm_deemphasis
			// / fm_audio_lowpass_hz / fm_audio_highpass_hz.
			DeEmphasis: resolveFMDeEmphasis(cfg.Recordings),
			AudioLPF:   resolveFMAudioLPF(cfg.Recordings),
			AudioHPF:   resolveFMAudioHPF(cfg.Recordings),
			// Analog-FM front-end channel bandwidth (recordings.
			// fm_channel_bandwidth_hz): narrow the IF filter to a tightly-
			// deviated NFM channel to reject adjacent-channel energy/noise a
			// wide filter passes (issue #1184). 0 keeps the legacy 25 kHz
			// front end; digital voice chains are unaffected.
			FMChannelBandwidthHz: resolveFMChannelBandwidth(cfg.Recordings),
			// Carrier squelch on trunked analog voice (recordings.
			// fm_trunk_squelch, issue #1408): on unless set false.
			TrunkSquelchOff: fmTrunkSquelchOff(cfg.Recordings),
			// Per-call voice diagnostic record (log.voice_diagnostics,
			// issue #1438); a reload switches it (reload.go).
			VoiceDiagnostics: cfg.Log.VoiceDiagnostics,
			// The sdr.ppm each SDR was opened with, printed beside the
			// carrier offset a voice chain measures (issue #1438).
			SDRPPM: d.sdrPPM,
			// And its driver, so the clock-error warning names a remedy
			// that works on it (some drivers ignore sdr.ppm).
			SDRDriver: d.sdrDriver,
			// The clock error established for each wideband SDR (issue
			// #1438). The composer only reads it, for the clock warning:
			// the taps get it from the daemon (clockErrorOf).
			ClockCorrection: d.clockCorr,
			VoiceIQDebug: composer.VoiceIQDebugConfig{
				Enabled:  cfg.Baseband.VoiceIQDebug.Enabled,
				Dir:      cfg.Baseband.VoiceIQDebug.Dir,
				Format:   voiceIQDebugFormat(cfg.Baseband.VoiceIQDebug.Format),
				MaxBytes: int64(cfg.Baseband.VoiceIQDebug.MaxMB) << 20,
			},
		})
		if err != nil {
			return fmt.Errorf("daemon: composer: %w", err)
		}
		d.composer = comp
	}
	return nil
}

// sdrPPM is the frequency correction (sdr.ppm) a pooled SDR was opened with,
// for the voice chains' carrier-offset report (issue #1438). ok is false for
// a serial the pool does not hold (a same-carrier tap's pseudo-serial, or no
// pool at all). The value is what was configured, not what took effect: some
// drivers (Airspy, AirspyHF, HackRF) do not apply a ppm correction at all.
func (d *Daemon) sdrPPM(serial string) (int, bool) {
	if d.pool == nil {
		return 0, false
	}
	e := d.pool.FindBySerial(serial)
	if e == nil {
		return 0, false
	}
	return e.Hint.PPM, true
}

// sdrDriver is the driver name of a pooled SDR ("" for a serial the pool
// does not hold), for the composer's clock-error warning (issue #1438).
func (d *Daemon) sdrDriver(serial string) string {
	if d.pool == nil {
		return ""
	}
	e := d.pool.FindBySerial(serial)
	if e == nil {
		return ""
	}
	return e.Info.Driver
}

// buildPeripheralReceivers constructs the auxiliary (non-trunking) protocol
// receivers — POCSAG/FLEX/wideband paging, M17, APRS, AIS, LoRa, DSC, MDC1200
// and ADS-B (BEAST upstreams + native PPM) — appending each to its
// index-aligned d.*Receivers/d.*Specs slices. Bad entries are skipped with a
// startup warning (never a hard error), so this returns nothing. Extracted
// verbatim from NewDaemonWithPath.
func (d *Daemon) buildPeripheralReceivers(cfg config.Config, log *slog.Logger) {
	// POCSAG paging receivers — one per configured paging.pocsag
	// entry. Constructed here; the run loop spawns them with the
	// iqtap broker subscription. Per-entry validation lives in
	// the receiver.New constructor; entries that fail validation
	// surface as a startup warning and are skipped (their slot
	// is preserved as nil to keep slice indexing simple).
	for _, pc := range cfg.Paging.POCSAG {
		spec := pocsagSpec{serial: pc.Serial, freq: pc.FrequencyHz}
		if pc.Serial == "" || pc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"paging.pocsag: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				pc.Serial, pc.FrequencyHz))
			d.pocsagReceivers = append(d.pocsagReceivers, nil)
			d.pocsagSpecs = append(d.pocsagSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, pc.Serial))
		rcv, err := pocsagrx.New(pocsagrx.Options{
			InputRateHz: spec.fe.OutRate(),
			BaudHz:      pc.BaudHz,
			SourceName:  pc.Serial,
			Bus:         d.bus,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("paging.pocsag[%s]: %v — skipped", pc.Serial, err))
			d.pocsagReceivers = append(d.pocsagReceivers, nil)
			d.pocsagSpecs = append(d.pocsagSpecs, spec)
			continue
		}
		d.pocsagReceivers = append(d.pocsagReceivers, rcv)
		d.pocsagSpecs = append(d.pocsagSpecs, spec)
	}

	// FLEX paging receivers — one per configured paging.flex entry.
	// Same construction shape as POCSAG above; decoded pages share the
	// pager_log table / panel, tagged protocol="flex".
	for _, fc := range cfg.Paging.FLEX {
		spec := flexSpec{serial: fc.Serial, freq: fc.FrequencyHz}
		if fc.Serial == "" || fc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"paging.flex: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				fc.Serial, fc.FrequencyHz))
			d.flexReceivers = append(d.flexReceivers, nil)
			d.flexSpecs = append(d.flexSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, fc.Serial))
		rcv, err := flexrx.New(flexrx.Options{
			InputRateHz: spec.fe.OutRate(),
			SourceName:  fc.Serial,
			Bus:         d.bus,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("paging.flex[%s]: %v — skipped", fc.Serial, err))
			d.flexReceivers = append(d.flexReceivers, nil)
			d.flexSpecs = append(d.flexSpecs, spec)
			continue
		}
		d.flexReceivers = append(d.flexReceivers, rcv)
		d.flexSpecs = append(d.flexSpecs, spec)
	}

	// Wideband paging groups — one DDC bank per configured
	// paging.wideband entry sharing a single SDR across several paging
	// channels. Constructed here; the Run loop tunes the dongle to the
	// group's center, builds the tuner.DDCBank, and feeds each tap into
	// the receiver built below. The bank is built for the rate the
	// group's own SDR streams at, which is not sdr.sample_rate when the
	// dongle sets its own (#1316). Same skip-with-warning policy as the
	// single-frequency paging loops: a bad group is logged and dropped
	// without disturbing the rest of the pipeline.
	for _, wg := range cfg.Paging.Wideband {
		if group := d.buildWidebandPagingGroup(wg, d.decoderSDRRate(cfg, wg.Serial), log); group != nil {
			d.pagingGroups = append(d.pagingGroups, *group)
		}
	}

	// Paging decodes only persist / surface via the API when storage is
	// wired; warn the operator at load time if they configured paging but
	// no storage.path (issue #565).
	d.warnPagingNeedsStorage(cfg)

	// M17 link-layer receivers — one per configured m17.channels entry.
	// Same construction shape as the paging receivers above; decoded
	// link metadata publishes on KindM17LinkSetup.
	for _, mc := range cfg.M17.Channels {
		spec := m17Spec{serial: mc.Serial, freq: mc.FrequencyHz}
		if mc.Serial == "" || mc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"m17.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				mc.Serial, mc.FrequencyHz))
			d.m17Receivers = append(d.m17Receivers, nil)
			d.m17Specs = append(d.m17Specs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, mc.Serial))
		rcv, err := m17rx.New(m17rx.Options{
			InputRateHz: spec.fe.OutRate(),
			SourceName:  mc.Serial,
			Bus:         d.bus,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("m17.channels[%s]: %v — skipped", mc.Serial, err))
			d.m17Receivers = append(d.m17Receivers, nil)
			d.m17Specs = append(d.m17Specs, spec)
			continue
		}
		d.m17Receivers = append(d.m17Receivers, rcv)
		d.m17Specs = append(d.m17Specs, spec)
	}

	// APRS / AX.25 Bell-202 AFSK receivers — one per configured
	// aprs.channels entry. Same construction shape as POCSAG above:
	// per-entry validation in the receiver, failures surface as a
	// startup warning and skip the entry (nil slot preserved for
	// stable indexing).
	for _, ac := range cfg.APRS.Channels {
		spec := aprsSpec{serial: ac.Serial, freq: ac.FrequencyHz}
		if ac.Serial == "" || ac.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"aprs.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				ac.Serial, ac.FrequencyHz))
			d.aprsReceivers = append(d.aprsReceivers, nil)
			d.aprsSpecs = append(d.aprsSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, ac.Serial))
		rcv, err := aprsafsk.New(aprsafsk.Options{
			InputRateHz: spec.fe.OutRate(),
			SourceName:  ac.Serial,
			Bus:         d.bus,
			DropBadFCS:  ac.DropBadFCS,
			DropNonUI:   ac.DropNonUI,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("aprs.channels[%s]: %v — skipped", ac.Serial, err))
			d.aprsReceivers = append(d.aprsReceivers, nil)
			d.aprsSpecs = append(d.aprsSpecs, spec)
			continue
		}
		d.aprsReceivers = append(d.aprsReceivers, rcv)
		d.aprsSpecs = append(d.aprsSpecs, spec)
	}

	// AIS GMSK receivers — one per configured ais.channels entry.
	// Same construction shape as POCSAG / APRS above: per-entry
	// validation in the receiver, failures surface as a startup
	// warning and skip the entry (nil slot preserved for stable
	// indexing).
	for _, ac := range cfg.AIS.Channels {
		spec := aisSpec{serial: ac.Serial, freq: ac.FrequencyHz}
		if ac.Serial == "" || ac.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"ais.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				ac.Serial, ac.FrequencyHz))
			d.aisReceivers = append(d.aisReceivers, nil)
			d.aisSpecs = append(d.aisSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, ac.Serial))
		rcv, err := aisgmsk.New(aisgmsk.Options{
			InputRateHz:     spec.fe.OutRate(),
			SourceName:      ac.Serial,
			Bus:             d.bus,
			DropBadFCS:      ac.DropBadFCS,
			DropNonPosition: ac.DropNonPosition,
			Log:             log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("ais.channels[%s]: %v — skipped", ac.Serial, err))
			d.aisReceivers = append(d.aisReceivers, nil)
			d.aisSpecs = append(d.aisSpecs, spec)
			continue
		}
		d.aisReceivers = append(d.aisReceivers, rcv)
		d.aisSpecs = append(d.aisSpecs, spec)
	}

	// LoRa wide-band receivers — one per configured lora.channels entry.
	// Each pins an SDR to a centre frequency and channelizes its IQ band
	// into parallel LoRa sub-channels (the receiver owns the tuner bank).
	// Per-entry validation: a malformed entry surfaces as a startup warning
	// and a nil slot keeps indexing stable.
	for _, lc := range cfg.LoRa.Channels {
		spec := loraSpec{serial: lc.Serial, freq: lc.CenterHz}
		if exact, rounded := lorapkg.Snap2G4(lorapkg.Bandwidth(lc.Bandwidth)); rounded {
			d.addWarning(fmt.Sprintf("lora.channels[%s]: bandwidth %d is the SX1280's %d Hz written rounded; decoding at %d (set it exactly to silence this)",
				lc.Serial, lc.Bandwidth, int(exact), int(exact)))
			lc.Bandwidth = uint32(exact)
		}
		// The SDR's own rate, not sdr.sample_rate: a dongle a decoder pins
		// may run its own sample_rate (#1316), as may an ESP-SDR board.
		rcv, err := buildLoRaReceiver(d.decoderSDRRate(cfg, lc.Serial), lc, d.bus, log)
		if err != nil {
			d.addWarning(fmt.Sprintf("lora.channels[%s]: %v — skipped", lc.Serial, err))
			d.loraReceivers = append(d.loraReceivers, nil)
			d.loraSpecs = append(d.loraSpecs, spec)
			continue
		}
		d.loraReceivers = append(d.loraReceivers, rcv)
		d.loraSpecs = append(d.loraSpecs, spec)
	}

	// DSC FFSK receivers — one per configured dsc.channels entry.
	// Same construction shape as AIS / MDC1200 above: per-entry
	// validation in the receiver, failures surface as a startup
	// warning and skip the entry (nil slot preserved for stable
	// indexing).
	for _, dc := range cfg.DSC.Channels {
		spec := dscSpec{serial: dc.Serial, freq: dc.FrequencyHz}
		if dc.Serial == "" || dc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"dsc.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				dc.Serial, dc.FrequencyHz))
			d.dscReceivers = append(d.dscReceivers, nil)
			d.dscSpecs = append(d.dscSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, dc.Serial))
		rcv, err := dscffsk.New(dscffsk.Options{
			InputRateHz: spec.fe.OutRate(),
			SourceName:  dc.Serial,
			Bus:         d.bus,
			DropBadFCS:  dc.DropBadFCS,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("dsc.channels[%s]: %v — skipped", dc.Serial, err))
			d.dscReceivers = append(d.dscReceivers, nil)
			d.dscSpecs = append(d.dscSpecs, spec)
			continue
		}
		d.dscReceivers = append(d.dscReceivers, rcv)
		d.dscSpecs = append(d.dscSpecs, spec)
	}

	// MDC1200 FFSK receivers — one per configured mdc1200.channels
	// entry. Same construction shape as APRS / AIS above: per-entry
	// validation in the receiver, failures surface as a startup
	// warning and skip the entry (nil slot preserved for stable
	// indexing).
	for _, mc := range cfg.MDC1200.Channels {
		spec := mdc1200Spec{serial: mc.Serial, freq: mc.FrequencyHz}
		if mc.Serial == "" || mc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"mdc1200.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				mc.Serial, mc.FrequencyHz))
			d.mdc1200Receivers = append(d.mdc1200Receivers, nil)
			d.mdc1200Specs = append(d.mdc1200Specs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, mc.Serial))
		rcv, err := mdc1200afsk.New(mdc1200afsk.Options{
			InputRateHz: spec.fe.OutRate(),
			SourceName:  mc.Serial,
			Bus:         d.bus,
			DropBadCRC:  mc.DropBadCRC,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("mdc1200.channels[%s]: %v — skipped", mc.Serial, err))
			d.mdc1200Receivers = append(d.mdc1200Receivers, nil)
			d.mdc1200Specs = append(d.mdc1200Specs, spec)
			continue
		}
		d.mdc1200Receivers = append(d.mdc1200Receivers, rcv)
		d.mdc1200Specs = append(d.mdc1200Specs, spec)
	}

	// FleetSync FFSK receivers — one per configured fleetsync.channels
	// entry. Same construction shape as MDC1200 above: per-entry
	// validation in the receiver, failures surface as a startup
	// warning and skip the entry (nil slot preserved for stable
	// indexing).
	for _, fc := range cfg.FleetSync.Channels {
		spec := fleetsyncSpec{serial: fc.Serial, freq: fc.FrequencyHz}
		if fc.Serial == "" || fc.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"fleetsync.channels: entry missing serial or frequency_hz (serial=%q freq=%d) — skipped",
				fc.Serial, fc.FrequencyHz))
			d.fleetsyncReceivers = append(d.fleetsyncReceivers, nil)
			d.fleetsyncSpecs = append(d.fleetsyncSpecs, spec)
			continue
		}
		spec.fe = newSingleChannelFrontEnd(d.decoderSDRRate(cfg, fc.Serial))
		rcv, err := fleetsyncafsk.New(fleetsyncafsk.Options{
			InputRateHz: spec.fe.OutRate(),
			BaudHz:      fc.BaudHz,
			SourceName:  fc.Serial,
			Serial:      fc.Serial,
			FrequencyHz: fc.FrequencyHz,
			Bus:         d.bus,
			DropBadCRC:  fc.DropBadCRC,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("fleetsync.channels[%s]: %v — skipped", fc.Serial, err))
			d.fleetsyncReceivers = append(d.fleetsyncReceivers, nil)
			d.fleetsyncSpecs = append(d.fleetsyncSpecs, spec)
			continue
		}
		d.fleetsyncReceivers = append(d.fleetsyncReceivers, rcv)
		d.fleetsyncSpecs = append(d.fleetsyncSpecs, spec)
	}

	// ADS-B BEAST upstreams — one client per configured
	// adsb.beast_upstreams entry. Each opens a TCP connection
	// to a dump1090 / readsb BEAST output port, decodes the
	// Mode-S frames, runs them through the CPR pair-tracker,
	// and publishes KindAircraftReport. Validation failures
	// surface as startup warnings.
	for _, bc := range cfg.ADSB.BeastUpstreams {
		if bc.Addr == "" {
			d.addWarning(fmt.Sprintf(
				"adsb.beast_upstreams: entry missing addr (name=%q) — skipped",
				bc.Name))
			continue
		}
		name := bc.Name
		if name == "" {
			name = bc.Addr
		}
		client, err := adsbbeast.New(adsbbeast.Options{
			Addr:       bc.Addr,
			Bus:        d.bus,
			SourceName: name,
			Log:        log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("adsb.beast_upstreams[%s]: %v — skipped", name, err))
			continue
		}
		d.adsbBeastClients = append(d.adsbBeastClients, client)
		d.adsbBeastNames = append(d.adsbBeastNames, name)
	}

	// ADS-B native PPM receivers — one per configured adsb.channels
	// entry. Each pins an SDR to 1090 MHz and demodulates Mode-S
	// straight off the air, publishing the same KindAircraftReport the
	// BEAST clients do. Same construction shape as the AIS receivers.
	for _, ac := range cfg.ADSB.Channels {
		freq := ac.FrequencyHz
		if freq == 0 {
			freq = 1_090_000_000 // 1090 MHz default
		}
		spec := adsbPPMSpec{serial: ac.Serial, freq: freq}
		if ac.Serial == "" {
			d.addWarning("adsb.channels: entry missing serial — skipped")
			d.adsbPPMReceivers = append(d.adsbPPMReceivers, nil)
			d.adsbPPMSpecs = append(d.adsbPPMSpecs, spec)
			continue
		}
		rcv, err := adsbppm.New(adsbppm.Options{
			InputRateHz: cfg.SDR.SampleRate,
			SourceName:  ac.Serial,
			Bus:         d.bus,
			Log:         log,
		})
		if err != nil {
			d.addWarning(fmt.Sprintf("adsb.channels[%s]: %v — skipped", ac.Serial, err))
			d.adsbPPMReceivers = append(d.adsbPPMReceivers, nil)
			d.adsbPPMSpecs = append(d.adsbPPMSpecs, spec)
			continue
		}
		d.adsbPPMReceivers = append(d.adsbPPMReceivers, rcv)
		d.adsbPPMSpecs = append(d.adsbPPMSpecs, spec)
	}
}

// buildAPIServer constructs the optional HTTP API server (auth, CORS, TLS,
// the diagnostics/spectrum/symbol/mixer/capture providers when IQ brokers
// exist, and the embedded config-builder). Extracted verbatim from
// NewDaemonWithPath.
func (d *Daemon) buildAPIServer(cfg config.Config, version string, log *slog.Logger) error {
	// HTTP API — optional.
	if cfg.API.HTTPAddr != "" {
		authMode, ok := api.ParseAuthMode(cfg.API.Auth.Mode)
		if !ok {
			return fmt.Errorf("daemon: api.auth.mode: unrecognised value %q (expected auto / required / disabled)", cfg.API.Auth.Mode)
		}
		opts := api.ServerOptions{
			Addr:           cfg.API.HTTPAddr,
			Bus:            d.bus,
			Engine:         d.engine,
			Mutator:        d.engine,
			Talkgroups:     d.talkgroups,
			RIDs:           d.rids,
			Systems:        d.systems,
			Log:            log,
			Version:        version,
			BundleRoot:     cfg.Recordings.Dir,
			Diagnostics:    d.newDiagCollector(),
			VerboseErrors:  cfg.Diagnostics.VerboseErrors,
			DisplayLoc:     d.displayLoc,
			AllowMutations: cfg.API.AllowMutations,
			Auth: api.AuthConfig{
				Mode:            authMode,
				Token:           cfg.API.Auth.Token,
				TokenFile:       cfg.API.Auth.TokenFile,
				TrustedNetworks: cfg.API.Auth.TrustedNetworks,
			},
			CORS: api.CORSConfig{
				AllowedOrigins: cfg.API.CORS.AllowedOrigins,
			},
			AudioPublisher: d.audioPub,
			TLSCert:        cfg.API.TLSCert,
			TLSKey:         cfg.API.TLSKey,
		}
		if d.composer != nil {
			// GET /api/v1/diag/voice: the per-call voice diagnostic
			// records (log.voice_diagnostics, issue #1438).
			opts.VoiceDiag = d.composer
		}
		if len(d.iqBrokers) > 0 {
			// Every live view goes through acquireViewerIQ so an SDR no
			// decoder streams still produces frames while it is watched.
			sp := newSpectrumProvider(d.pool, d.iqBrokers, d.systems, log)
			sp.groups = d.sdrGroups
			sp.viewerIQ = d.acquireViewerIQ
			// Let the symbol panels rest on the CC this SDR is decoding,
			// not merely the configured one nearest the tuner (#557
			// follow-up, #1384, #1495): the hunter's lock on the control
			// SDR and every wideband control tap on its own dongle. The
			// hunter and the engines are built before the API and never
			// replaced.
			sp.liveCCs = scannerCockpit{
				cchunt:        d.cchuntSup,
				wideband:      widebandHealthSources(d.widebandT2),
				controlSerial: d.controlSerial,
			}.LiveControlChannels
			opts.Spectrum = sp
			dp := newDiagProvider(d.pool, d.iqBrokers, cfg.SDR.SampleRate, log)
			dp.viewerIQ = d.acquireViewerIQ
			opts.Diag = dp
			syp := newSymbolProvider(d.pool, d.iqBrokers, cfg.SDR.SampleRate, log)
			syp.viewerIQ = d.acquireViewerIQ
			opts.Symbols = syp
			mp := newMixerProvider(d.pool, d.iqBrokers, cfg.SDR.SampleRate, log)
			mp.viewerIQ = d.acquireViewerIQ
			opts.Mixer = mp
			cp := newCaptureProvider(d.pool, d.iqBrokers, log)
			cp.sp.groups = d.sdrGroups
			cp.viewerIQ = d.acquireViewerIQ
			opts.Capture = cp
		}
		// Event-driven raw-IQ auto-recorder (baseband.auto_record). Constructed
		// here so the API server can expose a manual trigger; subscribed to the
		// bus now so it doesn't miss events before the run phase spawns Run.
		if cfg.Baseband.AutoRecord.Enabled && d.controlSerial != "" {
			if br := d.iqBrokers[d.controlSerial]; br != nil {
				sysName, proto := primaryControlSystem(cfg)
				// Lazy control-decoder accessor for the "ddc" tap (nil interface
				// until the decoder is built, mirroring the same-carrier voice tap).
				ddcTap := func() ddcVoiceTap {
					if d.ccDecoder == nil {
						return nil
					}
					return d.ccDecoder
				}
				d.iqAutoRec = newIQAutoRecorder(cfg.Baseband.AutoRecord, sysName, proto, d.controlSerial, br, ddcTap, log)
				if d.iqAutoRec != nil {
					d.iqAutoRecSub = d.bus.Subscribe()
					opts.AutoRecord = autoRecordTrigger{rec: d.iqAutoRec}
				}
			} else {
				log.Warn("daemon: baseband.auto_record enabled but no IQ broker for the control SDR; auto-record disabled",
					"control_serial", d.controlSerial)
			}
		} else if cfg.Baseband.AutoRecord.Enabled {
			// Previously this case was SILENT: auto_record enabled with no
			// single-channel control SDR (e.g. a wideband-engine-only rig, or
			// cc_hunt disabled) simply never wired the recorder, and the
			// operator's only evidence was the absence of capture files.
			log.Warn("daemon: baseband.auto_record enabled but no single-channel control SDR is configured; auto-record disabled " +
				"(it captures the control SDR's IQ, which requires the cc_hunt + control-role decode path)")
		}
		if d.bookmarks != nil {
			opts.Bookmarks = bookmarkProvider{store: d.bookmarks}
		}
		if d.labels != nil {
			opts.Labels = labelProvider{store: d.labels}
		}
		if d.pagerLog != nil {
			opts.Pager = pagerProvider{log: d.pagerLog}
		}
		if d.aprsLog != nil {
			opts.APRS = aprsProvider{log: d.aprsLog}
		}
		if d.vesselLog != nil {
			opts.AIS = aisProvider{log: d.vesselLog}
		}
		if d.dscLog != nil {
			opts.DSC = dscProvider{log: d.dscLog}
		}
		if d.m17Log != nil {
			opts.M17 = m17Provider{log: d.m17Log}
		}
		if d.loraLog != nil {
			opts.LoRa = loraProvider{log: d.loraLog}
		}
		if d.aircraftLog != nil {
			opts.ADSB = adsbProvider{log: d.aircraftLog}
		}
		if d.mdc1200Log != nil {
			opts.MDC1200 = mdc1200Provider{log: d.mdc1200Log}
		}
		if d.fleetsyncLog != nil {
			opts.FleetSync = fleetsyncProvider{log: d.fleetsyncLog}
		}
		if d.acarsLog != nil {
			opts.ACARS = acarsProvider{log: d.acarsLog}
		}
		if d.db != nil {
			opts.History = api.HistoryFromStorage(d.db)
		}
		if d.locationLog != nil {
			opts.Locations = api.LocationsFromStorage(d.locationLog, d.displayLoc)
		}
		if d.affiliations != nil {
			opts.Affiliations = affiliationProvider{d.affiliations}
		}
		if d.engine != nil {
			opts.Patches = d.engine
			opts.ScanControl = d.engine
		}
		if d.siteTracker != nil {
			opts.Sites = sitesProvider{d.siteTracker}
		}
		if d.grantTracker != nil {
			opts.Grants = grantsProvider{d.grantTracker}
		}
		if d.trafficTracker != nil {
			opts.Traffic = d.trafficTracker
		}
		if d.metrics != nil {
			opts.MetricsHandler = d.metrics.Handler()
			d.registerPullMetrics(log)
		}
		if d.retention != nil {
			opts.Retention = d.retention
		}
		if d.toneout != nil {
			opts.Tones = d.toneout
		}
		if d.pool != nil {
			opts.Devices = d.pool
		}
		opts.Scanner = d.newScannerCockpit()
		// Live system-discovery ("hunt") manager: operator-triggered blind
		// spectrum sweep that shares the radio via spare-SDR-else-borrow
		// acquisition. Constructed whenever an IQ broker exists so a live hunt
		// is possible; the REST/TUI/web cockpit drives it.
		if d.pool != nil && len(d.iqBrokers) > 0 {
			if mgr, err := hunt.NewManager(hunt.ManagerOptions{
				Acquire:   d.buildHuntAcquirer(),
				Bus:       d.bus,
				Log:       log,
				SurveyDir: huntSurveyDir(cfg.Storage.Path),
			}); err != nil {
				log.Warn("daemon: hunt manager not started", "err", err)
			} else {
				d.huntMgr = mgr
				opts.Hunt = huntCockpit{mgr: mgr, cfgPath: d.cfgPath, rrAuth: radioreference.ResolveAuth(radioreference.Auth{
					AppKey:   firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_KEY"), cfg.RadioReference.APIKey),
					Username: firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_USER"), cfg.RadioReference.Username),
					Password: firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_PASS"), cfg.RadioReference.Password),
				})}
			}
		}
		if d.player != nil || d.recorder != nil {
			opts.Audio = audioCockpit{player: d.player, recorder: d.recorder}
		}
		if d.broadcast != nil {
			opts.Broadcast = broadcastStatus{d.broadcast}
		}
		if d.alerts != nil {
			opts.Alerts = d.alerts
		}
		if d.transcriber != nil {
			opts.Transcription = d.transcriber
		}
		cfgCopy := cfg
		opts.Runtime = &runtimeSnapshot{
			cfg:     &cfgCopy,
			version: version,
			metrics: cfg.Metrics.Enabled,
			daemon:  d,
		}
		// Live settings editing — only enabled when the daemon was
		// started with a -config (otherwise there's no file to write
		// back to).
		if d.writer != nil {
			// Pass the daemon itself as the writer (not the concrete
			// d.writer) so a config hot-swap that re-points the writer is
			// reflected by later settings edits.
			opts.ConfigWriter = d
			opts.SettingsApplier = newDaemonSettingsApplier(d, version)
		}
		// PDF / CSV import. Wired whether or not a config file backs the
		// daemon (#1403): parsing an upload (the Config Builder's
		// POST /api/v1/config/parse, the import preview) writes nothing,
		// and a daemon started on built-in defaults is exactly where the
		// builder is used to make a first config. Only Commit needs a
		// file, and it reads the live path, so it works once the builder
		// has loaded one.
		opts.Importer = newDaemonImporter(d)
		// Config hot-swap (reload/restart) from the web Config Builder.
		// Wired unconditionally so a daemon started on built-in defaults
		// can still load a freshly-created config file (restart mode
		// re-execs with -config; reload mode installs the writer).
		opts.ConfigActivator = d
		// Embed the SPA when the build linked in real assets
		// (see web/embed.go). HasAssets is false for fresh
		// checkouts without `make web-build` — the launcher falls
		// back to filesystem discovery in that case.
		if gtweb.HasAssets() {
			opts.WebAssets = gtweb.Assets()
		}
		// Offline signal-analysis API (the siglab web console talks to
		// these routes). Enabled on the daemon too so an operator can
		// analyze captures without spinning up a separate `siglab serve`.
		// Mount the Signal Lab SPA at /siglab/ when it was bundled so the
		// console is reachable from the main UI (and so the Crypto Lab's
		// Signal Lab link resolves).
		siglabOpts := api.SiglabOptions{Enabled: true}
		if siglabweb.HasAssets() {
			siglabOpts.Assets = siglabweb.Assets()
		}
		opts.Siglab = siglabOpts
		// RF Scope — offline protocol-agnostic RF-analysis console. Wire the
		// /api/v1/rfscope/* routes and, when the SPA was bundled, the console
		// at /rfscope/ so it is reachable from the main UI in a new tab.
		rfscopeOpts := api.RFScopeOptions{Enabled: true}
		if rfscopeweb.HasAssets() {
			rfscopeOpts.Assets = rfscopeweb.Assets()
		}
		opts.RFScope = rfscopeOpts
		// Web Config Builder/Editor — link the editor SPA at /config/ and
		// the /api/v1/config/* routes so the operator can edit config from
		// the main web UI in a new tab. Saves are constrained to the live
		// config's directory (or the standard discovery dirs when started
		// without -config). RR credentials: env overrides config.
		cbOpts := api.ConfigBuilderOptions{
			Enabled: true,
			RadioReference: radioreference.ResolveAuth(radioreference.Auth{
				AppKey:   firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_KEY"), cfg.RadioReference.APIKey),
				Username: firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_USER"), cfg.RadioReference.Username),
				Password: firstNonEmptyStr(os.Getenv("GOPHERTRUNK_RR_PASS"), cfg.RadioReference.Password),
			}),
		}
		if d.cfgPath != "" {
			cbOpts.ConfigDir = filepath.Dir(d.cfgPath)
		}
		if configbuilderweb.HasAssets() {
			cbOpts.Assets = configbuilderweb.Assets()
		}
		opts.ConfigBuilder = cbOpts
		srv, err := api.NewServer(opts)
		if err != nil {
			return fmt.Errorf("daemon: http api: %w", err)
		}
		d.httpAPI = srv
	}
	return nil
}

// buildStorage opens the optional SQLite store and wires the call log (with
// RID-alias resolution), the per-domain event logs, the bookmark store and the
// retention manager. Extracted verbatim from NewDaemonWithPath.
func (d *Daemon) buildStorage(cfg config.Config, log *slog.Logger) error {
	// Storage / call log / retention — optional.
	if cfg.Storage.Path != "" {
		db, err := storage.Open(cfg.Storage.Path)
		if err != nil {
			return fmt.Errorf("daemon: storage: %w", err)
		}
		d.db = db
		if n, err := db.EncryptedRepair(); err != nil {
			log.Warn("storage: could not repair call history rows that ended as encrypted but are stored as clear (issue #1475); it is tried again at the next start",
				"err", err)
		} else if n > 0 {
			log.Info("storage: call history rows that ended as encrypted but were stored as clear are now marked encrypted (issue #1475)",
				"rows", n)
		}
		cl, err := storage.NewCallLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: call log: %w", err)
		}
		// Resolve the source radio's alias/name onto each call record so call
		// history shows "who was talking", not just the RID number. Prefer the
		// operator-curated RID catalogue (rid_alias_file); fall back to the
		// most-recently-decoded over-the-air talker alias.
		if d.rids != nil || d.affiliations != nil {
			cl.SetRIDResolver(func(id uint32) string {
				if d.rids != nil {
					if r := d.rids.Lookup(id); r != nil && r.Alias != "" {
						return r.Alias
					}
				}
				if d.affiliations != nil {
					if u, ok := d.affiliations.Lookup(id); ok {
						return u.TalkerAlias
					}
				}
				return ""
			})
		}
		d.callLog = cl

		ll, err := storage.NewLocationLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: location log: %w", err)
		}
		d.locationLog = ll

		bs, err := storage.NewBookmarkStore(db, d.bus)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: bookmarks: %w", err)
		}
		d.bookmarks = bs

		ls, err := storage.NewLabelStore(db, d.bus)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: labels: %w", err)
		}
		d.labels = ls
		// Layered over the alias files, which the per-system loop above has
		// already read, so an operator's name wins over the file's.
		applyCtx, applyCancel := context.WithTimeout(context.Background(), 5*time.Second)
		applied, created, err := applyLabels(applyCtx, ls, d.rids, d.talkgroups, log)
		applyCancel()
		if err != nil {
			// A label that cannot be read is not worth refusing to start over:
			// the alias files are still loaded and the daemon runs without the
			// operator's names, which is visible and recoverable.
			log.Warn("daemon: operator labels not applied", "err", err)
		} else if applied+created > 0 {
			log.Info("daemon: operator labels applied",
				"updated", applied, "created", created)
		}

		cls, err := storage.NewConvLockoutStore(db)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: conv lockouts: %w", err)
		}
		d.convLockouts = cls

		pl, err := storage.NewPagerLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: pager log: %w", err)
		}
		d.pagerLog = pl

		al, err := storage.NewAPRSLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: aprs log: %w", err)
		}
		d.aprsLog = al

		vl, err := storage.NewVesselLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: vessel log: %w", err)
		}
		d.vesselLog = vl

		dl, err := storage.NewDSCLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: dsc log: %w", err)
		}
		d.dscLog = dl

		ml, err := storage.NewM17Log(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: m17 log: %w", err)
		}
		d.m17Log = ml

		lrl, err := storage.NewLoRaLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: lora log: %w", err)
		}
		d.loraLog = lrl

		acl, err := storage.NewAircraftLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: aircraft log: %w", err)
		}
		d.aircraftLog = acl

		mdl, err := storage.NewMDC1200Log(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: mdc1200 log: %w", err)
		}
		d.mdc1200Log = mdl

		fsl, err := storage.NewFleetSyncLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: fleetsync log: %w", err)
		}
		d.fleetsyncLog = fsl

		acl2, err := storage.NewACARSLog(db, d.bus, log)
		if err != nil {
			db.Close()
			return fmt.Errorf("daemon: acars log: %w", err)
		}
		d.acarsLog = acl2

		if cfg.Retention.CallLogDays > 0 || cfg.Retention.LogDays > 0 || cfg.Retention.FilesDays > 0 {
			interval, err := retentionInterval(cfg.Retention.Interval)
			if err != nil {
				return fmt.Errorf("daemon: retention.interval: %w", err)
			}
			r, err := storage.NewRetention(storage.RetentionOptions{
				DB:            db,
				FilesRoot:     cfg.Recordings.Dir,
				CallRowMaxAge: time.Duration(cfg.Retention.CallLogDays) * 24 * time.Hour,
				FilesMaxAge:   time.Duration(cfg.Retention.FilesDays) * 24 * time.Hour,
				Interval:      interval,
				Log:           log,
			})
			if err != nil {
				return fmt.Errorf("daemon: retention: %w", err)
			}
			d.retention = r
		}
	}
	return nil
}
func enhancerConfigFromYAML(c config.EnhanceConfig) mbe.EnhancerConfig {
	return mbe.EnhancerConfig{
		Enabled:   c.Enabled,
		HPFHz:     c.HPFHz,
		TiltHz:    c.TiltHz,
		LPFHz:     c.LPFHz,
		ShelfHz:   c.ShelfHz,
		ShelfDB:   c.ShelfDB,
		AGCTarget: c.AGCTarget,
		Compress: mbe.CompressConfig{
			Enabled:     c.Compress.Enabled,
			ThresholdDB: c.Compress.ThresholdDB,
			Ratio:       c.Compress.Ratio,
			AttackMs:    c.Compress.AttackMs,
			ReleaseMs:   c.Compress.ReleaseMs,
			MakeupDB:    c.Compress.MakeupDB,
		},
	}
}

func (d *Daemon) Run(ctx context.Context) error {
	d.log.Info("gophertrunk starting",
		"http_addr", d.cfg.API.HTTPAddr,
		"grpc_addr", d.cfg.API.GRPCAddr,
		"systems", len(d.systems),
		"voice_devices", len(d.voicePool.Devices()),
	)
	// Effective decode-configuration snapshot so an operator can confirm at a
	// glance which enhancements (LMS/CMA equalizers, soft-decision, DC block,
	// AFC, interleaved voice, …) are actually engaged, instead of guessing from
	// a config.yaml full of "use the default" empty strings.
	d.logConfigSummary()
	// Catch the single-SDR-control-only setup early: trunking systems
	// declared but no `role: voice` SDR means every grant will drop at
	// HandleGrant. Warn once at startup so the operator sees it before
	// the first grant. Issue #379.
	if len(d.systems) > 0 && len(d.voicePool.Devices()) == 0 {
		d.log.Warn("no voice source configured but trunking systems are defined; voice grants will be dropped — no audio and no recordings — add a role: voice SDR, or a role: wideband dongle (voice taps auto-enable) (see docs/hardware.md)",
			"systems", len(d.systems))
	}

	// Wrap ctx so an essential component error can cancel siblings.
	runCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()
	defer cancel()

	d.spawn(runCtx, "engine", true, func(ctx context.Context) error {
		return d.engine.Run(ctx)
	})

	if d.callLog != nil {
		d.spawn(runCtx, "calllog", false, func(ctx context.Context) error {
			return d.callLog.Run(ctx)
		})
	}
	if d.locationLog != nil {
		d.spawn(runCtx, "locationlog", false, func(ctx context.Context) error {
			return d.locationLog.Run(ctx)
		})
	}
	if d.pagerLog != nil {
		d.spawn(runCtx, "pagerlog", false, func(ctx context.Context) error {
			return d.pagerLog.Run(ctx)
		})
	}
	if d.aprsLog != nil {
		d.spawn(runCtx, "aprslog", false, func(ctx context.Context) error {
			return d.aprsLog.Run(ctx)
		})
	}
	if d.vesselLog != nil {
		d.spawn(runCtx, "vessellog", false, func(ctx context.Context) error {
			return d.vesselLog.Run(ctx)
		})
	}
	if d.dscLog != nil {
		d.spawn(runCtx, "dsclog", false, func(ctx context.Context) error {
			return d.dscLog.Run(ctx)
		})
	}
	if d.m17Log != nil {
		d.spawn(runCtx, "m17log", false, func(ctx context.Context) error {
			return d.m17Log.Run(ctx)
		})
	}
	if d.loraLog != nil {
		d.spawn(runCtx, "loralog", false, func(ctx context.Context) error {
			return d.loraLog.Run(ctx)
		})
	}
	if d.aircraftLog != nil {
		d.spawn(runCtx, "aircraftlog", false, func(ctx context.Context) error {
			return d.aircraftLog.Run(ctx)
		})
	}
	if d.mdc1200Log != nil {
		d.spawn(runCtx, "mdc1200log", false, func(ctx context.Context) error {
			return d.mdc1200Log.Run(ctx)
		})
	}
	if d.fleetsyncLog != nil {
		d.spawn(runCtx, "fleetsynclog", false, func(ctx context.Context) error {
			return d.fleetsyncLog.Run(ctx)
		})
	}
	if d.acarsLog != nil {
		d.spawn(runCtx, "acarslog", false, func(ctx context.Context) error {
			return d.acarsLog.Run(ctx)
		})
	}
	if d.messageLog != nil {
		d.spawn(runCtx, "messagelog", false, func(ctx context.Context) error {
			return d.messageLog.Run(ctx)
		})
	}
	if d.powerLog != nil {
		d.spawn(runCtx, "powerlog", false, func(ctx context.Context) error {
			return d.powerLog.Run(ctx)
		})
	}
	if d.eventLog != nil {
		d.spawn(runCtx, "eventlog", false, func(ctx context.Context) error {
			return d.eventLog.Run(ctx)
		})
	}
	if d.affiliations != nil {
		d.spawn(runCtx, "affiliations", false, func(ctx context.Context) error {
			return d.affiliations.Run(ctx)
		})
	}
	if d.grantTracker != nil {
		d.spawn(runCtx, "grant-tracker", false, func(ctx context.Context) error {
			return d.grantTracker.Run(ctx)
		})
	}
	if d.trafficTracker != nil {
		d.spawn(runCtx, "traffic-tracker", false, func(ctx context.Context) error {
			return d.trafficTracker.Run(ctx)
		})
	}
	if d.p25p2Follower != nil {
		d.spawn(runCtx, "p25p2-sigfollow", false, func(ctx context.Context) error {
			return d.p25p2Follower.Run(ctx)
		})
	}
	if d.siteTracker != nil {
		d.spawn(runCtx, "sites", false, func(ctx context.Context) error {
			return d.siteTracker.Run(ctx)
		})
	}
	if d.retention != nil {
		d.spawn(runCtx, "retention", false, func(ctx context.Context) error {
			return d.retention.Run(ctx)
		})
	}
	// voiceDecoder equals recorder when recording, else the decode-only
	// recorder; running it covers both (they are never distinct non-nil
	// recorders) so the voice decode/tap loop is always driven.
	if d.voiceDecoder != nil {
		d.spawn(runCtx, "recorder", false, func(ctx context.Context) error {
			return d.voiceDecoder.Run(ctx)
		})
	}
	if d.iqAutoRec != nil && d.iqAutoRecSub != nil {
		d.spawn(runCtx, "iq-autorecord", false, func(ctx context.Context) error {
			return d.iqAutoRec.Run(ctx, d.iqAutoRecSub)
		})
	}
	if d.broadcast != nil {
		d.spawn(runCtx, "broadcast", false, func(ctx context.Context) error {
			return d.broadcast.Run(ctx)
		})
	}
	if d.alerts != nil {
		d.spawn(runCtx, "alerts", false, func(ctx context.Context) error {
			return d.alerts.Run(ctx)
		})
	}
	if d.transcriber != nil {
		d.spawn(runCtx, "transcription", false, func(ctx context.Context) error {
			return d.transcriber.Run(ctx)
		})
	}
	for _, h := range d.grantHooks {
		h := h
		d.spawn(runCtx, "grant-webhook", false, func(ctx context.Context) error {
			return h.Run(ctx)
		})
	}
	if d.composer != nil {
		d.spawn(runCtx, "composer", false, func(ctx context.Context) error {
			return d.composer.Run(ctx)
		})
	}
	if d.ccDecoder != nil || len(d.widebandT2) > 0 {
		// Log each locked control channel's carrier and feed the SDR
		// clock warning (cc_clock.go, issue #1438).
		d.spawn(runCtx, "control-carrier", false, func(ctx context.Context) error {
			return d.runControlCarrierWatch(ctx)
		})
	}
	if d.audioPub != nil {
		d.spawn(runCtx, "audio-publisher", false, func(ctx context.Context) error {
			return d.audioPub.Run(ctx)
		})
	}
	if d.liveLoudness != nil {
		d.spawn(runCtx, "live-loudness", false, func(ctx context.Context) error {
			return d.liveLoudness.Run(ctx)
		})
	}
	if d.metrics != nil {
		d.spawn(runCtx, "metrics", false, func(ctx context.Context) error {
			return d.metrics.Run(ctx)
		})
	}
	if d.cchuntSup != nil {
		d.spawn(runCtx, "cchunt", false, func(ctx context.Context) error {
			return d.cchuntSup.Run(ctx)
		})
	}
	if d.ccDecoder != nil {
		d.spawn(runCtx, "ccdecoder", false, d.runCCDecoderWithRetry)
	}
	for i, cs := range d.convScans {
		cs := cs
		name := "conv-scanner"
		if i > 0 {
			name = fmt.Sprintf("conv-scanner-%d", i)
		}
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return cs.Run(ctx)
		})
	}
	for i, cs := range d.wbConvScans {
		cs := cs
		d.spawn(runCtx, fmt.Sprintf("wb-conv-%d", i), false, func(ctx context.Context) error {
			return cs.Run(ctx)
		})
	}
	for i, eng := range d.widebandT2 {
		eng := eng
		name := fmt.Sprintf("widebandt2-%d", i)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runWidebandWithRetry(ctx, eng)
		})
	}
	// DMR Tier III autoconfig learners — one per wideband DMR control
	// channel without a configured band plan. Non-essential: a learner
	// failure must never bring down the trunking pipeline.
	for i, lr := range d.dmrLearners {
		lr := lr
		name := fmt.Sprintf("dmrlcn-%d", i)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return lr.Run(ctx)
		})
	}
	// POCSAG paging receivers — one per configured paging.pocsag
	// entry. Each subscribes to its assigned SDR's iqtap broker
	// and runs the FM-demod → bit-slicer → syncer pipeline,
	// publishing pages onto the events bus where the PagerLog
	// subscriber persists them and the web /pagers panel renders
	// them. Non-essential: a misconfigured paging frequency or a
	// missing SDR is logged but doesn't bring down the trunking
	// pipeline.
	for i, rcv := range d.pocsagReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.pocsagSpecs[i]
		name := fmt.Sprintf("pocsag-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "pocsag", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// FLEX paging receivers — same shape as POCSAG above. Each
	// subscribes to its assigned SDR's iqtap broker and runs the FLEX
	// pipeline (FM demod → resample → slicer → sync/FIW/de-interleave
	// → BCH → page assembly), publishing pages on KindPagerMessage.
	for i, rcv := range d.flexReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.flexSpecs[i]
		name := fmt.Sprintf("flex-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "flex", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// Wideband paging groups — one DDC bank per configured
	// paging.wideband group. The group's SDR tunes to the group center
	// and streams; a tuner.DDCBank splits its IQ into one narrow-band tap
	// per channel, each feeding the matching POCSAG / FLEX receiver. This
	// is what lets two pagers a few hundred kHz apart share one dongle.
	// Non-essential: a missing SDR is logged and skipped without bringing
	// down the rest of the pipeline.
	for _, g := range d.pagingGroups {
		g := g
		name := fmt.Sprintf("pager-wideband-%s-%d", g.serial, g.centerFreq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runWidebandPagingGroup(ctx, g)
		})
	}
	// M17 link-layer receivers — same shape as the paging receivers
	// above. Each subscribes to its SDR's iqtap broker and runs the
	// C4FM pipeline → LICH reassembly, publishing KindM17LinkSetup.
	for i, rcv := range d.m17Receivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.m17Specs[i]
		name := fmt.Sprintf("m17-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "m17", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// APRS receivers — same shape as POCSAG above. Each subscribes
	// to its assigned SDR's iqtap broker and runs the AFSK pipeline
	// (FM demod → FFSK discriminator → symbol-timing recovery →
	// NRZI → HDLC framer → AX.25 + APRS parsing), publishing packets
	// onto the events bus where the APRSLog subscriber persists them
	// and the /aprs panel renders them. Non-essential: a missing SDR
	// or misconfigured frequency is logged but doesn't bring down the
	// trunking pipeline.
	for i, rcv := range d.aprsReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.aprsSpecs[i]
		name := fmt.Sprintf("aprs-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "aprs", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// AIS receivers — same shape as APRS / POCSAG above. Each
	// subscribes to its assigned SDR's iqtap broker and runs the
	// GMSK pipeline (FM demod → GFSK matched filter → symbol-
	// timing recovery → NRZI → HDLC framer → CRC validation →
	// AIS message parser), publishing messages onto the events
	// bus where the VesselLog subscriber persists them and the
	// /ais panel renders them. Non-essential: a missing SDR or
	// misconfigured frequency is logged but doesn't bring down
	// the trunking pipeline.
	for i, rcv := range d.aisReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.aisSpecs[i]
		name := fmt.Sprintf("ais-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "ais", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// LoRa receivers — same shape as AIS above, but the receiver owns its
	// tuner bank: it consumes the full IQ stream and channelizes it into
	// the configured sub-channels internally, publishing KindLoRaFrame.
	for i, rcv := range d.loraReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.loraSpecs[i]
		name := fmt.Sprintf("lora-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "lora", spec.serial, spec.freq, nil, rcv.Process)
		})
	}
	// DSC receivers — same shape as AIS above. Each subscribes to its
	// assigned SDR's iqtap broker and runs the FFSK pipeline (FM demod
	// → FFSK discriminator at 1300/2100 Hz → symbol-timing recovery →
	// direct-FSK slicer → BCH character sync → ITU-R M.493 parser),
	// publishing sequences onto the events bus where the DSCLog
	// subscriber persists them and the /dsc panel renders them.
	// Non-essential: a missing SDR or misconfigured frequency is
	// logged but doesn't bring down the trunking pipeline.
	for i, rcv := range d.dscReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.dscSpecs[i]
		name := fmt.Sprintf("dsc-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "dsc", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// MDC1200 receivers — same shape as APRS / AIS above. Each
	// subscribes to its assigned SDR's iqtap broker and runs the FFSK
	// pipeline (FM demod → FFSK discriminator → symbol-timing recovery
	// → NRZ slicer → sync framer → op/arg/unit-ID parser), publishing
	// bursts onto the events bus where the MDC1200Log subscriber
	// persists them and the /mdc1200 panel renders them. Non-essential:
	// a missing SDR or misconfigured frequency is logged but doesn't
	// bring down the trunking pipeline.
	for i, rcv := range d.mdc1200Receivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.mdc1200Specs[i]
		name := fmt.Sprintf("mdc1200-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "mdc1200", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// FleetSync receivers — same shape as MDC1200 above. Each subscribes
	// to its assigned SDR's iqtap broker and runs the FFSK pipeline (FM
	// demod → FFSK discriminator → symbol-timing recovery → zero-threshold
	// slicer → preamble+sync framer → FleetSync I / II ANI decode),
	// publishing bursts onto the events bus where the FleetSyncLog
	// subscriber persists them and the /fleetsync panel renders them.
	// Non-essential: a missing SDR is logged but doesn't bring down the
	// trunking pipeline; a failed tune / stream open / dead pump is
	// retried for the daemon's lifetime (runSingleChannelDecoder, #1184).
	for i, rcv := range d.fleetsyncReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.fleetsyncSpecs[i]
		name := fmt.Sprintf("fleetsync-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "fleetsync", spec.serial, spec.freq, spec.fe, rcv.Process)
		})
	}
	// ADS-B BEAST upstream clients — each consumes Mode-S
	// frames from a separately-running dump1090 / readsb /
	// commercial hub. Reconnect-with-backoff on disconnects;
	// the embedded CPR tracker pairs even+odd position halves
	// so the resulting AircraftReport rows carry decoded
	// lat/lon.
	for i, client := range d.adsbBeastClients {
		client := client
		name := fmt.Sprintf("adsb-beast-%s", d.adsbBeastNames[i])
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return client.Run(ctx)
		})
	}
	// ADS-B native PPM receivers — same shape as the AIS receivers.
	// Each subscribes to its assigned SDR's iqtap broker (pinned to
	// 1090 MHz) and demodulates Mode-S frames off the air, publishing
	// KindAircraftReport. Non-essential: a missing SDR is logged but
	// doesn't bring down the pipeline.
	for i, rcv := range d.adsbPPMReceivers {
		if rcv == nil {
			continue // skipped at construction; warning already logged
		}
		rcv := rcv
		spec := d.adsbPPMSpecs[i]
		name := fmt.Sprintf("adsb-ppm-%s-%d", spec.serial, spec.freq)
		d.spawn(runCtx, name, false, func(ctx context.Context) error {
			return d.runSingleChannelDecoder(ctx, "adsb/ppm", spec.serial, spec.freq, nil, rcv.Process)
		})
	}
	if d.pool != nil {
		// Periodic USB-disconnect watchdog. Catches dongles that
		// vanish while idle (between calls / hunts) and re-acquires
		// them by serial as soon as they come back, so the next
		// consumer doesn't pay the reacquire round-trip mid-call.
		// Negative interval disables; zero falls back to
		// sdr.DefaultWatchdogInterval (30s). Issue #345.
		interval := watchdogInterval(d.cfg.SDR.WatchdogIntervalMs)
		if interval > 0 {
			sampleRate := d.cfg.SDR.SampleRate
			d.spawn(runCtx, "sdr-watchdog", false, func(ctx context.Context) error {
				return d.pool.RunWatchdog(ctx, interval, sampleRate)
			})
		}
	}
	if d.httpAPI != nil {
		// HTTP is essential — the launcher's TUI / web paths need
		// it bound, and bind failures (port in use, permission
		// denied) used to be demoted to a warning while the daemon
		// kept running. Now they abort cleanly.
		d.spawn(runCtx, "http", true, func(ctx context.Context) error {
			return d.httpAPI.Run(ctx)
		})
	}
	if d.grpcAPI != nil {
		d.spawn(runCtx, "grpc", true, func(ctx context.Context) error {
			return d.grpcAPI.Run(ctx)
		})
	}
	if d.rigctld != nil {
		// Non-essential: external loggers / sat-trackers consume
		// this, but a bind failure (port 4532 already taken by a
		// real Hamlib daemon, for instance) shouldn't bring down
		// the trunking pipeline. Log + continue.
		d.spawn(runCtx, "rigctld", false, func(ctx context.Context) error {
			return d.rigctld.Run(ctx)
		})
	}

	// Periodic runtime health log so a stop is never silent and a leak /
	// hang / pre-kill footprint is visible in the timeline (issue #492).
	if hb := heartbeatInterval(d.cfg.Diagnostics.HeartbeatSeconds); hb > 0 {
		d.spawn(runCtx, "heartbeat", false, func(ctx context.Context) error {
			return d.runHeartbeat(ctx, hb)
		})
	}

	// Conservative readiness: give every spawn a brief grace window
	// so the HTTP listener has time to bind. Components without an
	// explicit "ready" hook share this same gate.
	go d.markReadyAfter(runCtx, 250*time.Millisecond)

	<-runCtx.Done()
	d.log.Info("gophertrunk shutdown initiated")
	d.Close()
	d.wg.Wait()
	d.log.Info("gophertrunk shutdown complete")
	if err := d.takeFatal(); err != nil {
		return err
	}
	return ctx.Err()
}

// markReadyAfter waits the supplied grace window and then closes the
// Ready channel. Cancellation aborts the wait but still closes the
// channel so blocked consumers don't deadlock.
func (d *Daemon) markReadyAfter(ctx context.Context, grace time.Duration) {
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
	d.readyOnce.Do(func() { close(d.ready) })
}

// recordFatal stores an essential-component error (first wins) and
// cancels the daemon's run context so siblings unwind. Safe to call
// from any goroutine.
func (d *Daemon) recordFatal(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fatalErr == nil {
		d.fatalErr = err
	}
	if d.cancel != nil {
		d.cancel()
	}
}

// takeFatal returns the captured essential-component error (if any).
func (d *Daemon) takeFatal() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fatalErr
}

// Close releases every component. Idempotent and safe to call
// concurrently with Run.
// slowCloseStage is how long a single teardown stage may take before it is
// worth naming in the log. Everything here should finish in milliseconds; a
// stage that doesn't is the reason a stop looks hung, and an operator
// otherwise sees only a silent gap between "shutdown initiated" and
// "shutdown complete".
const slowCloseStage = time.Second

// closeStage runs one teardown step and logs it when it drags. Applied to the
// stages that own goroutines, sockets or hardware — the plain file-backed log
// writers below flush and return, and wrapping them would be noise.
func (d *Daemon) closeStage(name string, fn func()) {
	start := time.Now()
	fn()
	if elapsed := time.Since(start); elapsed >= slowCloseStage {
		d.log.Warn("daemon: slow shutdown stage", "stage", name,
			"took", elapsed.Round(time.Millisecond))
	}
}

func (d *Daemon) Close() {
	d.closeOnce.Do(func() {
		if d.httpAPI != nil {
			d.closeStage("http", func() { _ = d.httpAPI.Close() })
		}
		// Live-view IQ pumps hold their SDR's stream; stop them before the
		// decoders and the pool tear down.
		d.closeStage("viewer-iq", d.stopViewerPumps)
		if d.rigctld != nil {
			d.closeStage("rigctld", func() { _ = d.rigctld.Close() })
		}
		if d.grpcAPI != nil {
			d.closeStage("grpc", d.grpcAPI.Stop)
		}
		if d.ccDecoder != nil {
			d.closeStage("ccdecoder", func() { _ = d.ccDecoder.Close() })
		}
		if d.composer != nil {
			d.closeStage("composer", func() { _ = d.composer.Close() })
		}
		if d.cryptoCap != nil {
			_ = d.cryptoCap.Close()
		}
		if d.audioPub != nil {
			d.closeStage("audio-publisher", func() { _ = d.audioPub.Close() })
		}
		if d.liveLoudness != nil {
			_ = d.liveLoudness.Close()
		}
		if d.player != nil {
			d.closeStage("audio-player", func() { _ = d.player.Close() })
		}
		if d.broadcast != nil {
			d.closeStage("broadcast", func() { _ = d.broadcast.Close() })
		}
		if d.alerts != nil {
			d.closeStage("alerts", func() { _ = d.alerts.Close() })
		}
		if d.transcriber != nil {
			d.closeStage("transcription", func() { _ = d.transcriber.Close() })
		}
		for _, h := range d.grantHooks {
			d.closeStage("grant-hook", func() { _ = h.Close() })
		}
		// Closes the file recorder or the decode-only recorder (same object
		// when recording; voiceDecoder is a superset of recorder).
		if d.voiceDecoder != nil {
			d.closeStage("voice-decoder", func() { _ = d.voiceDecoder.Close() })
		}
		if d.callLog != nil {
			_ = d.callLog.Close()
		}
		if d.locationLog != nil {
			_ = d.locationLog.Close()
		}
		if d.pagerLog != nil {
			_ = d.pagerLog.Close()
		}
		if d.aprsLog != nil {
			_ = d.aprsLog.Close()
		}
		if d.vesselLog != nil {
			_ = d.vesselLog.Close()
		}
		if d.dscLog != nil {
			_ = d.dscLog.Close()
		}
		if d.m17Log != nil {
			_ = d.m17Log.Close()
		}
		if d.loraLog != nil {
			_ = d.loraLog.Close()
		}
		if d.aircraftLog != nil {
			_ = d.aircraftLog.Close()
		}
		if d.mdc1200Log != nil {
			_ = d.mdc1200Log.Close()
		}
		if d.acarsLog != nil {
			_ = d.acarsLog.Close()
		}
		if d.fleetsyncLog != nil {
			_ = d.fleetsyncLog.Close()
		}
		if d.messageLog != nil {
			_ = d.messageLog.Close()
		}
		if d.powerLog != nil {
			_ = d.powerLog.Close()
		}
		if d.eventLog != nil {
			_ = d.eventLog.Close()
		}
		if d.affiliations != nil {
			_ = d.affiliations.Close()
		}
		if d.grantTracker != nil {
			_ = d.grantTracker.Close()
		}
		if d.trafficTracker != nil {
			_ = d.trafficTracker.Close()
		}
		if d.siteTracker != nil {
			_ = d.siteTracker.Close()
		}
		if d.metrics != nil {
			_ = d.metrics.Close()
		}
		if d.engine != nil {
			d.closeStage("engine", d.engine.Close)
		}
		if d.db != nil {
			d.closeStage("storage", func() { _ = d.db.Close() })
		}
		if d.pool != nil {
			d.closeStage("sdr-pool", func() { _ = d.pool.Close() })
		}
		d.closeStage("bus", d.bus.Close)
	})
}

// Cfg returns a snapshot of the daemon's current in-memory config
// under an RLock. Callers that need to observe values that might
// race against a SIGHUP / PATCH reload should use this getter
// instead of reading d.cfg directly.
func (d *Daemon) Cfg() config.Config {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.cfg
}

// HTTPListenAddr returns the resolved address of the HTTP API
// (helpful for tests using an ephemeral ":0" port). Returns "" if no
// API server is configured. Prefers the listener's actually-bound
// address once the API server has called net.Listen — important for
// configurations that use ":0" / "127.0.0.1:0" so callers see the
// kernel-assigned port instead of "0".
func (d *Daemon) HTTPListenAddr() string {
	if d.httpAPI == nil {
		return ""
	}
	if bound := d.httpAPI.BoundAddr(); bound != "" {
		return bound
	}
	return d.cfg.API.HTTPAddr
}

// Bus returns the daemon's events bus. Tests use it to inject
// synthetic events.
func (d *Daemon) Bus() *events.Bus { return d.bus }

// installIQDropObserver wires the process-wide SDR drop observer
// (sdr.SetIQDropObserver) so every IQ chunk a backend discards on overrun
// bumps the iq_underruns_total metric and emits a rate-limited warning.
// Before issue #402 these drops were silent, leaving live IQ loss
// indistinguishable from RF problems; the metric/log let an operator
// confirm a live-path overrun (replay never drops) and correlate it with
// downstream TSBK CRC failures. The warning is throttled to one line per
// second per dropping device, carrying the count accumulated since the
// last line so a steady overrun doesn't flood the log.
func (d *Daemon) installIQDropObserver(log *slog.Logger) {
	type dropState struct {
		lastLogNanos atomic.Int64
		sinceLog     atomic.Uint64
		// rt is the runtime snapshot taken at this SDR's previous drop
		// WARN; only the goroutine that wins the log slot touches it.
		rtMu sync.Mutex
		rt   iqDropRuntime
	}
	var states sync.Map // serial -> *dropState
	sdr.SetIQDropObserver(func(info sdr.Info) {
		if d.metrics != nil {
			d.metrics.RecordIQUnderrun(info.Driver, info.Serial)
		}
		v, _ := states.LoadOrStore(info.Serial, &dropState{})
		st := v.(*dropState)
		st.sinceLog.Add(1)
		now := time.Now().UnixNano()
		prev := st.lastLogNanos.Load()
		if now-prev < int64(time.Second) {
			return
		}
		if !st.lastLogNanos.CompareAndSwap(prev, now) {
			return // another drop won this second's log slot
		}
		cur := readIQDropRuntime()
		st.rtMu.Lock()
		rt := cur.since(st.rt)
		st.rt = cur
		st.rtMu.Unlock()
		// The runtime fields cover the window since this SDR's previous drop
		// WARN (none on the first one). cpu_busy_pct near 100 or a large
		// sched_wait_p99_ms means the process was short of CPU; a large
		// gc_cpu_pct or gc_pause_max_ms means the GC stalled the stream;
		// neither means the decode work itself is too slow (#1321).
		log.Warn("sdr: dropping live IQ chunks; consumer can't keep up",
			"driver", info.Driver, "serial", info.Serial,
			"dropped_since_last", st.sinceLog.Swap(0),
			"window_s", round1(rt.WindowSeconds),
			"cpu_busy_pct", round1(rt.CPUBusyPct),
			"gc_cpu_pct", round1(rt.GCCPUPct),
			"gc_cycles", rt.GCCycles,
			"gc_pause_max_ms", round1(rt.GCPauseMaxMs),
			"sched_wait_p99_ms", round1(rt.SchedP99Ms),
			"sched_wait_max_ms", round1(rt.SchedMaxMs))
	})
}

// IQBroker returns the iqtap.Broker for the SDR with the given serial,
// or nil when no such SDR is in the pool. Used by the --iq-capture
// flag in main.go to attach a raw-IQ file writer to a live control
// SDR (issue #402 diagnostic).
func (d *Daemon) IQBroker(serial string) *iqtap.Broker { return d.iqBrokers[serial] }

// IQBrokerSerials returns the serials of every SDR currently wired
// through an iqtap.Broker. Used by --iq-capture to validate the
// requested serial and to print a friendly hint on a miss.
func (d *Daemon) IQBrokerSerials() []string {
	out := make([]string, 0, len(d.iqBrokers))
	for s := range d.iqBrokers {
		out = append(out, s)
	}
	return out
}

// spawn runs fn in a goroutine. essential=true means a non-context
// error from fn aborts the whole daemon (the launcher / TUI rely on
// these components — silently demoting their failures to log warnings
// produces a half-dead daemon that frustrates the operator).
// essential=false retains the legacy behaviour: warn-and-continue.
// ccDecoderRetryBackoffs is the per-attempt sleep schedule used after
// an IQ-stream death. After the schedule is exhausted, the daemon
// escalates to a fatal error so an external supervisor (systemd,
// docker, the launcher) restarts a clean process. See issue #345.
var ccDecoderRetryBackoffs = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
}

// ccDecoderHealthyRunDuration is how long a successful Run must last
// before the retry counter resets in full. A run this long is treated as
// "definitely recovered" — a fresh failure stretch gets the whole budget.
var ccDecoderHealthyRunDuration = 60 * time.Second

// ccDecoderHealthyProgressDuration is the shorter window that counts as
// "made real progress": a Run that streamed live IQ for at least this long
// before dying clearly reacquired and decoded, it did not immediately re-die
// on reopen. Such a run *decays* the retry counter by one instead of only
// resetting at the full 60 s mark.
//
// This exists because an Airspy that flaps — dies, self-heals, streams for a
// handful of seconds, dies again — never sustains a single 60 s Run, so under
// the reset-only rule `attempt` climbed monotonically and the daemon escalated
// to a process-killing fatal after ~30 s even though every restart succeeded
// (the 9-Jul captures). With the decay, a genuinely-recovering stream holds at
// a low attempt count and self-heals indefinitely, while a device that re-dies
// in under this window on every reopen (truly gone / unplugged) still climbs to
// fatal for an external supervisor to restart. The per-death cause is logged on
// every retry regardless, so a flapping device is loud, not silent.
var ccDecoderHealthyProgressDuration = 10 * time.Second

// runCCDecoderWithRetry drives the ccdecoder under a small restart
// loop. On ErrIQStreamClosed (the USB reaper died, the consumer
// channel closed — see issue #345) it sleeps with backoff, rebuilds
// the decoder against the same SDR, and retries. When the backoff
// schedule is exhausted it records a fatal error so the daemon's
// supervisor restarts a clean process. ctx cancel and any other Run
// error end the loop without escalation.
func (d *Daemon) runCCDecoderWithRetry(ctx context.Context) error {
	dec := d.ccDecoder
	var attempt int
	for {
		started := time.Now()
		err := dec.Run(ctx)
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if !errors.Is(err, ccdecoder.ErrIQStreamClosed) {
			return err
		}
		// Credit the retry budget for how long the just-ended Run survived:
		// a full-length healthy run resets it, and a run that at least made
		// real progress (streamed for the shorter window) decays it by one so
		// a stream that keeps recovering never accumulates to a fatal.
		switch ran := time.Since(started); {
		case ran >= ccDecoderHealthyRunDuration:
			attempt = 0
		case ran >= ccDecoderHealthyProgressDuration && attempt > 0:
			attempt--
		}
		if attempt >= len(ccDecoderRetryBackoffs) {
			d.log.Error("daemon: ccdecoder: IQ stream died and retries exhausted; escalating to fatal",
				"attempts", attempt, "err", err)
			// err already carries the "ccdecoder:" prefix (ErrIQStreamClosed);
			// re-wrapping it here printed "ccdecoder: ccdecoder: IQ stream closed
			// unexpectedly: ...". Record it as-is.
			d.recordFatal(err)
			return err
		}
		wait := ccDecoderRetryBackoffs[attempt]
		attempt++
		d.log.Warn("daemon: ccdecoder: IQ stream died; retrying",
			"attempt", attempt, "max_attempts", len(ccDecoderRetryBackoffs),
			"backoff", wait, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		// Attempt to re-acquire the control SDR by serial before
		// rebuilding the decoder. The retry's whole point is to
		// recover from a USB disconnect/re-enumerate; without
		// swapping in a freshly-opened Device, the rebuild will
		// stream against the same dead handle and fail again. If the
		// pool is missing (test scaffolding) or the serial wasn't
		// captured, skip re-acquire and rebuild against whatever the
		// captured opts hold — restores legacy behaviour for callers
		// that drive the loop with a logical IQSource.
		var reopened cchunt.Tuner
		if d.pool != nil && d.controlSerial != "" {
			if newEntry, rerr := d.pool.Reacquire(d.controlSerial, d.controlSampleRate); rerr != nil {
				// Failure to re-acquire is *not* terminal — the
				// next backoff iteration retries. Log and fall
				// through to the rebuild attempt below; the
				// rebuilt decoder against the stale handle will
				// itself return ErrIQStreamClosed on the next
				// Run, queuing another retry.
				d.log.Warn("daemon: ccdecoder: control SDR reacquire failed; will retry",
					"serial", d.controlSerial, "err", rerr)
			} else {
				d.log.Info("daemon: ccdecoder: control SDR reacquired",
					"serial", d.controlSerial)
				// Keep the broker pointed at the fresh handle so
				// secondary subscribers (spectrum, paging, ...)
				// resume streaming on the next StreamIQ. If no
				// broker exists (pool wired without iqBrokers),
				// fall back to the raw new device.
				var iqSrc ccdecoder.IQSource = newEntry.Device
				var tuner ccdecoder.Tuner = newEntry.Device
				if br := d.iqBrokers[d.controlSerial]; br != nil {
					br.SetInner(newEntry.Device)
					iqSrc = br
					tuner = br
				}
				d.ccDecoderOpts.IQ = iqSrc
				d.ccDecoderOpts.Tuner = tuner
				// Re-wrap with the DC-spike-avoidance offset so the
				// reacquired handle keeps tuning the LO off-channel
				// (issue #402); the decoder's DDC offset is preserved in
				// d.ccDecoderOpts.LOOffsetHz, untouched here.
				reopened = tuner
				if d.controlLOOffsetHz != 0 {
					reopened = offsetTuner{inner: tuner, offsetHz: uint32(d.controlLOOffsetHz)}
				}
			}
		}
		// Rebuild the decoder so it gets a fresh bus subscription —
		// Decoder.Run defers Close on its subscription, so reusing
		// the existing instance would see an immediately-closed
		// channel and exit on the first event.
		next, nerr := ccdecoder.New(d.ccDecoderOpts)
		if nerr != nil {
			d.log.Error("daemon: ccdecoder: rebuild failed; escalating to fatal", "err", nerr)
			fatal := fmt.Errorf("ccdecoder rebuild: %w", nerr)
			d.recordFatal(fatal)
			return fatal
		}
		dec = next
		d.mu.Lock()
		d.ccDecoder = dec
		d.mu.Unlock()
		// Hand the hunt the reopened SDR only now that the rebuilt decoder
		// is subscribed to the bus. A reopened SDR is tuned to nothing and
		// the rebuilt decoder has no pipeline; both come from a hunt round
		// (the hunter tunes, its HuntProgress builds the pipeline). The swap
		// starts that round, so a decoder that subscribed after it would
		// miss the round's HuntProgress (#1487).
		if reopened != nil && d.cchuntSup != nil {
			d.cchuntSup.SetIQHealthProvider(dec)
			wasLocked, serr := d.cchuntSup.SwapTuner(reopened)
			if serr != nil {
				d.log.Warn("daemon: cchunt: SwapTuner failed", "err", serr)
			} else if len(wasLocked) > 0 {
				d.armControlRelock(ctx, wasLocked)
			}
		}
	}
}

// ccRelockDeadline is how long the control SDR may go without a control-
// channel lock after it was reopened while a system was locked on it. Past
// it the daemon escalates to a fatal, like an exhausted retry budget, so an
// external supervisor starts a clean process.
//
// The hunt tries the last known control channel first, and a lock on a
// control channel that is still there takes a dwell or less (3 s by
// default), so two minutes is many rounds. It is not reached by a system
// that was never locked: only a lock the reopen interrupted arms it.
var ccRelockDeadline = 2 * time.Minute

// ccRelockPoll is how often the pending relock check reads the hunt state.
var ccRelockPoll = 500 * time.Millisecond

// armControlRelock starts the one pending check that a control channel
// locks again after the control SDR was reopened under the named, formerly
// locked systems (#1487). A reopen that leaves the SDR streaming and nothing
// decoding is otherwise silent: the retry loop sees a healthy stream, and no
// later event tells the operator the control path is gone. A check that is
// already pending keeps its deadline, so an SDR that keeps dropping without
// ever locking between drops does not push the deadline out each time.
//
// A lock on ANY system of the hunt satisfies it (two systems sharing the
// control SDR are time-multiplexed, and the hunt may settle on the other).
// A formerly locked system the operator has since put on hold excuses it.
func (d *Daemon) armControlRelock(ctx context.Context, wasLocked []string) {
	sup := d.cchuntSup
	if sup == nil {
		return
	}
	d.mu.Lock()
	if d.ccRelockPending {
		d.mu.Unlock()
		return
	}
	d.ccRelockPending = true
	d.mu.Unlock()

	deadline, poll := ccRelockDeadline, ccRelockPoll
	go func() {
		defer gtlog.Recover(d.log, "control-relock", nil)
		defer func() {
			d.mu.Lock()
			d.ccRelockPending = false
			d.mu.Unlock()
		}()
		expire := time.NewTimer(deadline)
		defer expire.Stop()
		tick := time.NewTicker(poll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if controlRelockSettled(sup.Snapshot(), wasLocked) {
					return
				}
			case <-expire.C:
				if controlRelockSettled(sup.Snapshot(), wasLocked) {
					return
				}
				d.log.Error("daemon: ccdecoder: the control SDR was reopened and no control channel has locked since; escalating to fatal",
					"serial", d.controlSerial, "was_locked", wasLocked, "waited", deadline)
				d.recordFatal(fmt.Errorf("ccdecoder: no control channel locked within %s of reopening control SDR %s (was locked: %s)",
					deadline, d.controlSerial, strings.Join(wasLocked, ", ")))
				return
			}
		}
	}()
}

// controlRelockSettled reports whether the hunt has a lock again, or the
// operator holds one of the systems the reopen interrupted (a held system is
// not hunted, so no lock is owed).
func controlRelockSettled(snap []cchunt.SystemStatus, wasLocked []string) bool {
	for _, st := range snap {
		if st.State == cchunt.StateLocked {
			return true
		}
		if st.State == cchunt.StateHeld {
			for _, name := range wasLocked {
				if st.Name == name {
					return true
				}
			}
		}
	}
	return false
}

// runWidebandWithRetry drives one widebandt2 engine under the same
// restart loop the ccdecoder uses (runCCDecoderWithRetry). The wideband
// engine has no in-stream retry of its own, so a dead IQ stream — a USB
// disconnect, or the macOS stall watchdog aborting a silently-frozen
// Airspy endpoint (usb.ErrStreamStalled → widebandt2.ErrIQStreamClosed) —
// would otherwise stop decoding for that dongle with no recovery until a
// process restart. On the sentinel it backs off, reacquires the dongle by
// serial, re-points the engine's iqtap broker at the fresh handle, and
// restarts Run. A reacquire that fails (the dongle has not re-enumerated
// yet) is retried on the same backoff schedule, and so is a restarted Run
// that fails for any reason; backoff exhaustion escalates to a fatal so an
// external supervisor restarts a clean process. ctx cancel, and an error
// from the very first Run (an SDR that cannot start at all), end the loop
// without escalation. See issues #345 and #1487.
func (d *Daemon) runWidebandWithRetry(ctx context.Context, eng *widebandt2.Engine) error {
	serial := eng.Serial()
	var attempt int
	// restarted is set once the engine has been run again after a stream
	// death. From then on ANY failure of Run is part of the recovery: the
	// engine tunes the SDR before it streams, and on a handle that is
	// closed, or was reopened a moment ago on a flaky port, that tune fails
	// with an error that is not ErrIQStreamClosed. Returning it would end
	// the component for good while the daemon runs on with no voice path
	// and nothing looking for the SDR (#1487). The first Run keeps the
	// old rule: an SDR that cannot start at all is a start-up condition
	// reported once, not a reason to exit.
	restarted := false
	for {
		started := time.Now()
		err := eng.Run(ctx)
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if !errors.Is(err, widebandt2.ErrIQStreamClosed) && !restarted {
			return err
		}
		// Credit the retry budget for how long the just-ended Run survived
		// (see runCCDecoderWithRetry): a full-length healthy run resets it, a
		// run that made real progress decays it by one. A flapping-but-
		// recovering Airspy therefore self-heals indefinitely instead of
		// escalating the whole daemon to a fatal after a handful of deaths.
		// The time a run spent waiting on a stream that delivered nothing
		// (widebandt2.ErrIQStreamStalled) is not time it survived: counted,
		// an SDR whose every reopened stream stalls would look like one that
		// keeps recovering, and the loop would reopen it for ever.
		ran := time.Since(started)
		if errors.Is(err, widebandt2.ErrIQStreamStalled) {
			ran -= eng.StreamStallTimeout()
		}
		switch {
		case ran >= ccDecoderHealthyRunDuration:
			attempt = 0
		case ran >= ccDecoderHealthyProgressDuration && attempt > 0:
			attempt--
		}
		// Wait, then reopen the SDR; a reopen that fails is waited out and
		// tried again, each try spending one attempt of the budget. The
		// engine is run again only on a handle that opened (or when there
		// is no pool to reopen through). It used to be run after a FAILED
		// reopen too, straight into a tune on the closed handle: an SDR
		// that took three seconds to re-enumerate lost its voice path
		// until the daemon was restarted by hand.
		why := "daemon: widebandt2: IQ stream died; retrying"
		if !errors.Is(err, widebandt2.ErrIQStreamClosed) {
			why = "daemon: widebandt2: the engine did not start on the reopened SDR; retrying"
		}
		var reopenErr error
		for first := true; ; first = false {
			if attempt >= len(ccDecoderRetryBackoffs) {
				// err already carries the "widebandt2:" prefix (ErrIQStreamClosed);
				// re-wrapping it here printed "widebandt2: widebandt2: IQ stream
				// closed unexpectedly: ...". Record it as-is, with the reason the
				// SDR could not be reopened when that is what used the budget up.
				fatal := err
				if reopenErr != nil {
					fatal = fmt.Errorf("%w (the SDR did not come back: %v)", err, reopenErr)
				}
				d.log.Error("daemon: widebandt2: IQ stream died and retries exhausted; escalating to fatal",
					"serial", serial, "attempts", attempt, "err", fatal)
				d.recordFatal(fatal)
				return fatal
			}
			wait := ccDecoderRetryBackoffs[attempt]
			attempt++
			if attempt == 1 {
				d.warnSDRGroupMemberLost(serial, err)
			}
			if first {
				d.log.Warn(why,
					"serial", serial, "attempt", attempt, "max_attempts", len(ccDecoderRetryBackoffs),
					"backoff", wait, "err", err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			// Reacquire the dongle by serial and re-point the broker the
			// engine streams through, so the restarted Run subscribes to a
			// live handle instead of the dead one. When no broker exists for
			// this serial the engine still holds the stale device; the
			// escalate-to-fatal path then restarts a clean process. Mirrors
			// the ccdecoder reacquire above.
			if d.pool == nil || serial == "" {
				break
			}
			rate := d.cfg.SDR.SampleRate
			if e := d.pool.FindBySerial(serial); e != nil {
				rate = e.SampleRateHz(rate) // its own sample_rate (#1411) wins
			}
			newEntry, rerr := d.pool.Reacquire(serial, rate)
			if rerr == nil {
				d.log.Info("daemon: widebandt2: SDR reacquired", "serial", serial)
				if br := d.iqBrokers[serial]; br != nil {
					br.SetInner(newEntry.Device)
				}
				break
			}
			reopenErr = rerr
			next := "none left"
			if attempt < len(ccDecoderRetryBackoffs) {
				next = ccDecoderRetryBackoffs[attempt].String()
			}
			d.log.Warn("daemon: widebandt2: SDR reacquire failed; will retry",
				"serial", serial, "attempt", attempt, "max_attempts", len(ccDecoderRetryBackoffs),
				"next_backoff", next, "err", rerr)
		}
		restarted = true
	}
}

func (d *Daemon) spawn(ctx context.Context, name string, essential bool, fn func(context.Context) error) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		// A panic in any component goroutine would otherwise crash the
		// whole process with only a stderr stack — the silent "log just
		// stops" failure mode in issue #492. Recover it into a logged
		// fatal + clean shutdown instead (a panic is never expected, so
		// it escalates regardless of the essential flag).
		defer gtlog.Recover(d.log, "spawn:"+name, d.recordFatal)
		err := fn(ctx)
		if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		if essential {
			d.log.Error("daemon: essential component failed",
				"component", name, "err", err)
			d.recordFatal(fmt.Errorf("%s: %w", name, err))
			return
		}
		d.log.Warn("daemon: component exited with error", "component", name, "err", err)
	}()
}

// attachDMRLearners constructs a dmrlcn.Learner for each DMR Tier III
// control channel on a wideband dongle whose system ships without a
// dmr_band_plan. Each learner gets the dongle's iqtap broker (onset
// detection + decode-confirmation taps), the bus, and a hot-swap binding
// to the running control channel. When the daemon owns a config writer,
// the learned plan is persisted so it survives a restart. Systems that
// already carry a band plan are skipped — the operator's plan wins.
func (d *Daemon) attachDMRLearners(devCfg config.DeviceConfig, channels []widebandt2.ChannelConfig, eng *widebandt2.Engine, br *iqtap.Broker, sampleRate uint32, log *slog.Logger) {
	systemsByName := make(map[string]trunking.System, len(d.systems))
	for _, s := range d.systems {
		systemsByName[s.Name] = s
	}

	// Control-channel carriers are always on, so exclude them from onset
	// detection to avoid phantom edges.
	var exclude []uint32
	for _, ch := range channels {
		if sys, ok := systemsByName[ch.SystemName]; ok && isControlChannel(sys, ch.FrequencyHz) {
			exclude = append(exclude, ch.FrequencyHz)
		}
	}

	for _, ch := range channels {
		sys, ok := systemsByName[ch.SystemName]
		if !ok || sys.Protocol != trunking.ProtocolDMR {
			continue
		}
		if sys.DMRBandPlan != nil {
			continue // operator-configured plan is authoritative
		}
		if !isControlChannel(sys, ch.FrequencyHz) {
			continue
		}
		cc := eng.DMRTier3ControlChannel(ch.FrequencyHz)
		if cc == nil {
			continue
		}
		sysName := sys.Name
		persist := func(res dmrlcn.FitResult) {
			if res.Linear == nil || d.writer == nil {
				return
			}
			err := d.writer.WriteDMRLearnedBandPlan(sysName, config.DMRLinearBandPlanConfig{
				BaseHz:    res.Linear.BaseHz,
				SpacingHz: res.Linear.SpacingHz,
				Offset:    res.Linear.Offset,
			})
			if err != nil {
				log.Warn("dmrlcn: persisting learned band plan failed", "system", sysName, "err", err)
				return
			}
			log.Info("dmrlcn: learned band plan written to config", "system", sysName)
		}
		learner := dmrlcn.New(dmrlcn.Options{
			Log:          log,
			Bus:          d.bus,
			Broker:       br,
			CenterHz:     devCfg.CenterFreqHz,
			SampleRateHz: sampleRate,
			System:       sysName,
			SetResolver:  cc.SetResolver,
			Persist:      persist,
			ExcludeHz:    exclude,
		})
		d.dmrLearners = append(d.dmrLearners, learner)
		log.Info("dmrlcn: DMR Tier III autoconfiguration enabled (no dmr_band_plan configured)",
			"system", sysName, "cc_freq_hz", ch.FrequencyHz)
	}
}

// isControlChannel reports whether freqHz is one of the system's declared
// control_channels.
func isControlChannel(sys trunking.System, freqHz uint32) bool {
	for _, cc := range sys.ControlChannels {
		if cc == freqHz {
			return true
		}
	}
	return false
}

// widebandChannelsForSystem returns the de-duplicated, config-order union of
// every `role: wideband` channel frequency assigned to the named system across
// all devices. It backfills ControlChannels for conventional DMR (Tier II /
// Tier I) systems that omit `control_channels`, so each repeater carrier is
// listed exactly once (in sdr.devices[].channels). The returned slice is freshly
// allocated and never aliases the config's backing arrays.
func widebandChannelsForSystem(devices []config.DeviceConfig, system string) []uint32 {
	return config.WidebandChannelsForSystem(devices, system)
}

// cchuntSystems returns the systems the sequential cchunt supervisor should
// hunt, with any control-channel frequency that is already hosted on a
// `role: wideband` device's `channels:` list removed (issue #749).
//
// A wideband dongle decodes every one of its configured channels in parallel
// (internal/scanner/widebandt2), so a P25 system whose sites each have their
// own wideband-hosted control channel is already covered simultaneously. The
// single-tuner cchunt hunt, by contrast, treats a system's control_channels as
// one-CC-per-system ALTERNATES — it locks the first that works and parks,
// sticky to the last lock via cc-cache.json. Letting it also hunt those
// frequencies makes a multi-site wideband config behave like single-site
// hunting (sites "take turns", one never wins). Filtering them out hands those
// sites exclusively to the parallel widebandt2 path.
//
// Control channels NOT hosted on a wideband device (true alternates, or systems
// with no wideband coverage) are left for cchunt to hunt as before. A system
// whose control channels are ALL wideband-hosted is dropped entirely — passing
// it with an empty ControlChannels slice would fail trunking.System.Validate in
// the per-round Hunter and mark the system failed forever.
func widebandControlHuntSpecs(hunts []config.ControlHuntConfig) []widebandt2.ControlHuntSpec {
	if len(hunts) == 0 {
		return nil
	}
	out := make([]widebandt2.ControlHuntSpec, 0, len(hunts))
	for _, h := range hunts {
		out = append(out, widebandt2.ControlHuntSpec{
			System: h.System,
			Dwell:  time.Duration(h.DwellMs) * time.Millisecond,
		})
	}
	return out
}

func cchuntSystems(systems []trunking.System, devices []config.DeviceConfig) []trunking.System {
	// Wideband-hosted (system, frequency) pairs. Pairing by system name (not
	// frequency alone) avoids filtering a coincidentally-equal frequency that
	// belongs to a different, non-wideband system. Unions across every
	// wideband device so split-across-dongles topologies are handled.
	wb := make(map[string]map[uint32]bool)
	for _, dev := range devices {
		if dev.Role != "wideband" {
			continue
		}
		for _, ch := range dev.Channels {
			if wb[ch.System] == nil {
				wb[ch.System] = make(map[uint32]bool)
			}
			wb[ch.System][ch.FrequencyHz] = true
		}
		// A control_hunt device (#1412) hosts every control channel of its
		// system; control_hunts hosts one such tap per listed system.
		var hunted []string
		if dev.ControlHunt {
			name := dev.ControlSystem
			if name == "" && len(systems) == 1 {
				name = systems[0].Name
			}
			if name != "" {
				hunted = append(hunted, name)
			}
		}
		for _, h := range dev.ControlHunts {
			if name := strings.TrimSpace(h.System); name != "" {
				hunted = append(hunted, name)
			}
		}
		for _, name := range hunted {
			for _, sys := range systems {
				if sys.Name != name {
					continue
				}
				if wb[name] == nil {
					wb[name] = make(map[uint32]bool)
				}
				for _, cc := range sys.ControlChannels {
					wb[name][cc] = true
				}
			}
		}
	}
	if len(wb) == 0 {
		return systems
	}
	out := make([]trunking.System, 0, len(systems))
	for _, sys := range systems {
		hosted := wb[sys.Name]
		if len(hosted) == 0 {
			out = append(out, sys)
			continue
		}
		// Allocate a fresh slice: d.systems[i].ControlChannels aliases the
		// config's backing array (daemon.go assigns sys.ControlChannels
		// directly), and that slice is read by the trunking engine, spectrum
		// provider, and /api/v1/sites. Mutating it in place would corrupt them.
		filtered := make([]uint32, 0, len(sys.ControlChannels))
		for _, cc := range sys.ControlChannels {
			if !hosted[cc] {
				filtered = append(filtered, cc)
			}
		}
		if len(filtered) == 0 {
			// Every control channel is wideband-hosted — widebandt2 owns this
			// system. Drop it from the cchunt set entirely.
			continue
		}
		cp := sys
		cp.ControlChannels = filtered
		out = append(out, cp)
	}
	return out
}

// autoVoiceTaps is how many virtual voice taps buildVirtualVoiceTuners
// enables on a wideband dongle that has no explicit voice_taps and no
// physical role: voice SDR to fall back on. Two lets a typical single-dongle
// setup follow a couple of concurrent calls without pegging a core; operators
// who want more (or none) set voice_taps explicitly.
const autoVoiceTaps = 2

// noteWidebandVoiceParent records which physical wideband SDR a
// wideband-derived voice tap (a VirtualTuner or a same-carrier TETRA source)
// reads, so collectVoiceDevices can stamp it onto VoiceDevice.ParentSerial.
func (d *Daemon) noteWidebandVoiceParent(tapSerial, parentSerial string) {
	if tapSerial == "" || parentSerial == "" {
		return
	}
	if d.wbTapParent == nil {
		d.wbTapParent = make(map[string]string)
	}
	d.wbTapParent[tapSerial] = parentSerial
}

// buildVoicePool builds the trunking voice pool from collectVoiceDevices and
// installs the soft system → wideband SDR preference (#1602): a grant takes a
// voice tap on the wideband SDR that decodes its system's control channel
// before a tap on another wideband SDR whose span also covers the channel.
func (d *Daemon) buildVoicePool(cfg config.Config) *trunking.VoicePool {
	vp := trunking.NewVoicePool(d.collectVoiceDevices())
	vp.SetSystemAffinity(voiceSDRPreferences(cfg, d.openSDRSerial))
	return vp
}

// openSDRSerial returns the serial an open SDR reports (sdr.Info.Serial) for
// a serial as sdr.devices writes it, or "" when no open SDR matches. The two
// differ in form: the pool matches "637862DC2E490BD7" to an Airspy that
// reports "AIRSPY SN:637862DC2E490BD7", ignoring case, and the voice taps
// carry the reported form.
func (d *Daemon) openSDRSerial(configured string) string {
	if d.pool == nil {
		return ""
	}
	if e := d.pool.FindBySerial(configured); e != nil {
		return e.Info.Serial
	}
	return ""
}

// voiceSDRPreferences returns system name -> wideband SDR serial for every
// trunking system whose control channel is decoded on a `role: wideband` SDR
// (control_hunt / control_system, control_hunts[], or fixed channels[]). The
// serial is the one the open SDR reports, through resolve, because that is
// the form VoiceDevice.ParentSerial carries; an SDR resolve cannot find is
// left out. It feeds VoicePool.SetSystemAffinity, a soft preference: a
// system not listed keeps the first-fit order. When a system's control
// channels are on more than one SDR, the first in sdr.devices order wins.
func voiceSDRPreferences(cfg config.Config, resolve func(configured string) string) map[string]string {
	out := make(map[string]string)
	add := func(system, serial string) {
		system = strings.TrimSpace(system)
		if system == "" || serial == "" {
			return
		}
		if _, exists := out[system]; !exists {
			out[system] = serial
		}
	}
	for _, dev := range cfg.SDR.Devices {
		if dev.Role != "wideband" {
			continue
		}
		serial := resolve(dev.Serial)
		if serial == "" {
			continue
		}
		if dev.ControlHunt {
			name := strings.TrimSpace(dev.ControlSystem)
			if name == "" && len(cfg.Trunking.Systems) == 1 {
				name = cfg.Trunking.Systems[0].Name
			}
			add(name, serial)
		}
		for _, h := range dev.ControlHunts {
			add(h.System, serial)
		}
		for _, ch := range dev.Channels {
			add(ch.System, serial)
		}
	}
	return out
}

// buildVirtualVoiceTuners spins up one wbvoice.VirtualTuner per voice tap
// on every `role: wideband` dongle. The taps subscribe to the dongle's
// iqtap broker on each StreamIQ call, run a single-tap DDC, and emit
// 48 kHz IQ to the composer. Out-of-window grants surface ErrOutOfBand
// and fall back to a physical voice SDR (when present) via the voice
// pool's bind retry.
//
// This must run before the voice pool (collectVoiceDevices) and the
// composer's virtualVoiceMap are built — otherwise a wideband-only
// topology yields an empty voice pool and every grant is dropped with
// "no voice SDR" (issue #422).
func (d *Daemon) buildVirtualVoiceTuners(cfg config.Config, log *slog.Logger) error {
	if d.pool == nil {
		return nil
	}
	// A wideband dongle decodes control metadata (grants → TG/RID) fine with no
	// voice taps, but every voice grant is then dropped for lack of a voice
	// device — no audio and no recordings, while calls still appear "active".
	// When trunking is configured and there's no physical role: voice SDR to
	// carry those grants, auto-enable a couple of virtual voice taps on each
	// wideband dongle so voice decodes out of the box. An explicit voice_taps
	// (including 0 alongside a physical voice SDR) is always honoured.
	autoEnableVoiceTaps := len(cfg.Trunking.Systems) > 0 &&
		len(d.pool.AllByRole(sdr.RoleVoice)) == 0
	for _, devCfg := range cfg.SDR.Devices {
		if devCfg.Role != "wideband" {
			continue
		}
		entry := d.pool.FindBySerial(devCfg.Serial)
		if entry == nil {
			// The wideband engine loop logs the missing-dongle warning;
			// stay quiet here to avoid duplicating it.
			continue
		}
		taps := devCfg.VoiceTaps
		if taps < 0 {
			taps = 0
		}
		if taps == 0 && autoEnableVoiceTaps {
			taps = autoVoiceTaps
			log.Info("daemon: wideband: no role: voice SDR and voice_taps unset; auto-enabling virtual voice taps so trunked voice decodes on this dongle — set voice_taps to change concurrency",
				"serial", devCfg.Serial, "voice_taps", taps)
		}
		br := d.iqBrokers[entry.Info.Serial]
		if br == nil && taps > 0 {
			log.Warn("daemon: wideband: voice_taps requested but no iqtap broker; virtual voice disabled",
				"serial", devCfg.Serial, "voice_taps", taps)
			taps = 0
		}
		// Each tap runs its own DDC, so CPU scales ~linearly per tap.
		// There's no hard cap, but flag a high count so an accidental
		// large value doesn't quietly peg a core.
		if taps > 16 {
			log.Warn("daemon: wideband: high voice_taps count; CPU scales ~linearly per tap (each is an independent DDC)",
				"serial", devCfg.Serial, "voice_taps", taps)
		}
		// Size every tap's DDC from the rate the dongle actually streams, not
		// the requested rate, so the voice symbol clock stays aligned on
		// non-exact-divisor rates (issue #402). Same fix as the wideband
		// engine and CC decoder; query the raw device since the broker doesn't
		// forward ActualSampleRate().
		effectiveRate := effectiveStreamRate(log, entry.Device, entry.Info.Serial,
			entry.SampleRateHz(cfg.SDR.SampleRate)) // its own sample_rate (#1411) wins
		for i := 0; i < taps; i++ {
			vt, err := wbvoice.New(wbvoice.Options{
				Serial:           fmt.Sprintf("wb:%s:tap-%d", entry.Info.Serial, i),
				Broker:           br,
				WidebandCenterHz: devCfg.CenterFreqHz,
				SDRSampleRateHz:  effectiveRate,
				ClockErrorPPM:    d.clockErrorOf(entry.Info.Serial),
				Log:              log,
			})
			if err != nil {
				return fmt.Errorf("daemon: wbvoice %q tap %d: %w", devCfg.Serial, i, err)
			}
			d.virtualVoiceTuners = append(d.virtualVoiceTuners, vt)
			d.noteWidebandTap(entry.Info.Serial, vt)
			d.noteWidebandVoiceParent(vt.Serial(), entry.Info.Serial)
			log.Info("daemon: wideband: virtual voice tap registered",
				"wideband_serial", entry.Info.Serial,
				"tap_serial", vt.Serial())
		}
	}
	return nil
}

// buildWidebandSameCarrierVoiceTaps registers one widebandt2.ChannelVoiceSource
// per TDMA timeslot for every TETRA control channel hosted on a `role:
// wideband` device — the wideband twin of the ccVoiceSources registered
// above for the single-tuner control decoder. TETRA only: its voice rides
// other timeslots of the SAME carrier and needs the composer's shared
// per-carrier demux; conventional DMR on a wideband dongle keeps using the
// wbvoice VirtualTuner path (its own DDC from the raw stream, on-air-verified
// on the 10 Sep IPSC captures), so nothing changes there.
func (d *Daemon) buildWidebandSameCarrierVoiceTaps(cfg config.Config, log *slog.Logger) {
	if d.pool == nil {
		return
	}
	protoByName := make(map[string]trunking.Protocol, len(cfg.Trunking.Systems))
	for _, sys := range cfg.Trunking.Systems {
		if proto, err := trunking.ParseProtocol(sys.Protocol); err == nil {
			protoByName[sys.Name] = proto
		}
	}
	for _, devCfg := range cfg.SDR.Devices {
		if devCfg.Role != "wideband" {
			continue
		}
		entry := d.pool.FindBySerial(devCfg.Serial)
		if entry == nil {
			continue // the wideband engine loop logs the missing dongle
		}
		serial := entry.Info.Serial
		get := func() *widebandt2.Engine { return d.widebandEngineForSerial(serial) }
		for _, ch := range devCfg.Channels {
			if protoByName[ch.System] != trunking.ProtocolTETRA {
				continue
			}
			taps := sameCarrierVoiceTaps(trunking.ProtocolTETRA)
			for i := 1; i <= taps; i++ {
				src := widebandt2.NewChannelVoiceSource(
					get, ch.FrequencyHz,
					fmt.Sprintf("wb:%s:same-carrier:%d:%d", serial, ch.FrequencyHz, i))
				d.wbVoiceSources = append(d.wbVoiceSources, src)
				d.noteWidebandVoiceParent(src.Serial(), serial)
			}
			log.Info("daemon: wideband: same-carrier TETRA voice taps registered — grants on this control carrier follow on its own 144 kHz tap",
				"wideband_serial", serial, "system", ch.System, "freq_hz", ch.FrequencyHz, "taps", taps)
		}
	}
}

// widebandEngineForSerial returns the running wideband engine on the dongle
// with the given serial, or nil before it is built.
func (d *Daemon) widebandEngineForSerial(serial string) *widebandt2.Engine {
	for _, eng := range d.widebandT2 {
		if eng != nil && eng.Serial() == serial {
			return eng
		}
	}
	return nil
}

// buildP25P2SignallingFollower spins up one standalone wbvoice.VirtualTuner
// per `signalling_taps` slot on every `role: wideband` dongle and assembles
// the sigfollow.Manager that drives them. These taps are NOT registered in
// the voice pool: they decode the traffic channel's FACCH-S MAC signalling
// to harvest P25 Phase 2 talker aliases independent of voice-following, so
// an alias surfaces even when no voice tuner is free or the call is
// encrypted and torn down before hangtime (issue #376).
//
// Leaves d.p25p2Follower nil when no dongle configures signalling_taps.
func (d *Daemon) buildP25P2SignallingFollower(cfg config.Config, log *slog.Logger) error {
	if d.pool == nil {
		return nil
	}
	var tuners []*wbvoice.VirtualTuner
	for _, devCfg := range cfg.SDR.Devices {
		if devCfg.Role != "wideband" {
			continue
		}
		taps := devCfg.SignallingTaps
		if taps <= 0 {
			continue
		}
		entry := d.pool.FindBySerial(devCfg.Serial)
		if entry == nil {
			continue
		}
		br := d.iqBrokers[entry.Info.Serial]
		if br == nil {
			log.Warn("daemon: wideband: signalling_taps requested but no iqtap broker; signalling follower disabled",
				"serial", devCfg.Serial, "signalling_taps", taps)
			continue
		}
		if taps > 16 {
			log.Warn("daemon: wideband: high signalling_taps count; CPU scales ~linearly per tap (each is an independent DDC)",
				"serial", devCfg.Serial, "signalling_taps", taps)
		}
		effectiveRate := effectiveStreamRate(log, entry.Device, entry.Info.Serial,
			entry.SampleRateHz(cfg.SDR.SampleRate)) // its own sample_rate (#1411) wins
		for i := 0; i < taps; i++ {
			vt, err := wbvoice.New(wbvoice.Options{
				Serial:           fmt.Sprintf("sig:%s:tap-%d", entry.Info.Serial, i),
				Broker:           br,
				WidebandCenterHz: devCfg.CenterFreqHz,
				SDRSampleRateHz:  effectiveRate,
				ClockErrorPPM:    d.clockErrorOf(entry.Info.Serial),
				Log:              log,
			})
			if err != nil {
				return fmt.Errorf("daemon: sigfollow %q tap %d: %w", devCfg.Serial, i, err)
			}
			tuners = append(tuners, vt)
			d.noteWidebandTap(entry.Info.Serial, vt)
			log.Info("daemon: wideband: P25 Phase 2 signalling tap registered",
				"wideband_serial", entry.Info.Serial, "tap_serial", vt.Serial())
		}
	}
	if len(tuners) == 0 {
		return nil
	}
	mgr, err := sigfollow.New(sigfollow.Options{
		Bus:    d.bus,
		Log:    log,
		Tuners: tuners,
	})
	if err != nil {
		return fmt.Errorf("daemon: sigfollow manager: %w", err)
	}
	d.p25p2Follower = mgr
	return nil
}

func (d *Daemon) collectVoiceDevices() []*trunking.VoiceDevice {
	var voices []*trunking.VoiceDevice
	if d.pool != nil {
		for _, e := range d.pool.AllByRole(sdr.RoleVoice) {
			if d.convDedicated[e.Info.Serial] {
				continue // a conventional scanner's own SDR (#1260)
			}
			// Route through the DC-spike-avoidance wrapper when dc_avoid is set
			// on this voice device; otherwise tune the bare SDR on-channel.
			var tuner trunking.Tuner = e.Device
			if w := d.dcAvoidVoiceTuners[e.Info.Serial]; w != nil {
				tuner = w
			}
			voices = append(voices, &trunking.VoiceDevice{
				Tuner:  tuner,
				Serial: e.Info.Serial,
			})
		}
	}
	// Wideband same-carrier TETRA taps come BEFORE the wideband virtual
	// tuners: a VirtualTuner's CanTune accepts any frequency inside the
	// dongle's IQ window — the CC carrier included — so listed first it
	// would take a TETRA grant on the wideband-hosted CC into its 48 kHz
	// solo chain instead of the shared per-carrier demux. Each same-carrier
	// tap binds only its own channel's exact frequency, so it never steals a
	// grant on any other carrier from the taps below.
	for _, wb := range d.wbVoiceSources {
		voices = append(voices, &trunking.VoiceDevice{
			Tuner:        wb,
			Serial:       wb.Serial(),
			ParentSerial: d.wbTapParent[wb.Serial()],
		})
	}
	// Append virtual voice tuners after physical ones so the engine's
	// FindFree prefers a physical SDR when both are free. Out-of-
	// window grants still surface ErrOutOfBand on virtual tuners and
	// fall through to the next free device via the engine's bind
	// retry — see engine.HandleGrant.
	for _, vt := range d.virtualVoiceTuners {
		voices = append(voices, &trunking.VoiceDevice{
			Tuner:        vt,
			Serial:       vt.Serial(),
			ParentSerial: d.wbTapParent[vt.Serial()],
		})
	}
	// The same-carrier CC taps go last so a physical role:voice SDR or a
	// wideband tap is preferred; each binds only a grant on the CC's own carrier
	// and the engine keys concurrent calls by timeslot, so up to four slots bind
	// their own tap.
	for _, cc := range d.ccVoiceSources {
		voices = append(voices, &trunking.VoiceDevice{
			Tuner:  cc,
			Serial: cc.Serial(),
		})
	}
	return voices
}

// buildConvScanner constructs the conventional scanner for one SDR's share of
// the scan list (issue #1260). shared marks the manual-tune scanner, which is
// always the last one built.
func (d *Daemon) buildConvScanner(cfg config.Config, g convScanGroup, convRec conventional.Recorder,
	lockedOutHz []uint32, onLockout func(conventional.Channel, bool), shared bool, log *slog.Logger) (*conventional.Scanner, error) {
	convEntry := g.entry
	channels := make([]conventional.Channel, 0, len(g.channels))
	for _, i := range g.channels {
		ch := cfg.Scanner.Conventional[i]
		gainTenthDB, gainSet := convChannelGain(ch, log)
		// The positional talkgroup ID follows the channel's place in the
		// whole scan list, not in this SDR's share of it, so splitting the
		// list across SDRs keeps every channel's ID (and config
		// validation's collision check stays exact).
		tgid := ch.TalkgroupID
		if tgid == 0 {
			tgid = 0x80000000 | uint32(i)
		}
		c := convChannelFromConfig(ch, tgid) // nac and demod included
		c.GainTenthDB, c.GainSet = gainTenthDB, gainSet
		channels = append(channels, c)
	}
	// Manual-tune temporary channels are appended to the shared scanner's
	// list; offset their positional IDs past the whole scan list so one can
	// never collide with a configured channel's.
	idOffset := 0
	if shared {
		idOffset = len(cfg.Scanner.Conventional) - len(channels)
	}
	// Drive the scanner through the device's iqtap broker (not the raw
	// device) so it becomes the broker's primary StreamIQ consumer. A
	// conventional (fm-conv) call's FM voice chain then Subscribes to
	// the same broker via convScanVoiceSource instead of opening a
	// second StreamIQ on the underlying device — the collision that
	// produced "composer: StreamIQ failed … stream already active" and
	// no recorded audio (issue #1075). Register the serial so the
	// composer's poolDevices resolves it to the Subscribe source. Fall
	// back to the bare device if no broker exists (defensive — every
	// pool entry is wrapped by wrapIQBrokers, so this is unreachable
	// while d.pool != nil).
	var convInner convTunerIQ = convEntry.Device
	if br := d.iqBrokers[convEntry.Info.Serial]; br != nil {
		convInner = br
		d.scannerBrokers[convEntry.Info.Serial] = br
	}
	// Tune the LO off-channel and mix back (issue #1184): on-channel
	// (zero-IF) tuning parks the DC spur, the I/Q image and — on an
	// overloaded ADC — the per-axis clipping products inside the
	// analog FM channel, audible as a whistle/tone at 4x the carrier
	// offset. The FM voice chain reads the same offset through
	// scannerLOOffsets (poolDevices → convScanVoiceSource).
	// The scanner runs at its SDR's own rate: sdr.sample_rate, or the
	// device's sample_rate override when it is a dedicated scanner SDR that
	// cannot reach the shared rate (issue #1260, e.g. an AirspyHF).
	scanRate := convEntry.SampleRateHz(cfg.SDR.SampleRate)
	loOffset, loReason := convScannerLOOffsetHz(scanRate, cfg.Scanner.LOOffsetHz)
	d.scannerLOOffsets[convEntry.Info.Serial] = loOffset
	log.Info("conv: scanner LO offset tuning",
		"serial", convEntry.Info.Serial, "lo_offset_hz", int(loOffset), "mode", loReason,
		"sample_rate_hz", scanRate)
	if g.dedicated {
		log.Info("conv: scanner SDR reserved for its scan-list channels (not used for trunking voice)",
			"serial", convEntry.Info.Serial, "channels", len(channels))
	}
	convFE := newConvScannerFrontEnd(convInner, loOffset, scanRate, convEntry.Info.Serial, log)
	cs, err := conventional.New(conventional.Options{
		Log:                log,
		Tuner:              convFE,
		IQ:                 convFE,
		Engine:             d.engine,
		Recorder:           convRec,
		DeviceSerial:       convEntry.Info.Serial,
		SystemName:         "scanner",
		Channels:           channels,
		SampleRateHz:       float64(scanRate),
		LockedOutHz:        lockedOutHz,
		OnLockoutChange:    onLockout,
		PriorityInterleave: cfg.Scanner.PriorityInterleave,
		PositionalIDOffset: idOffset,
		// MDC1200 / FleetSync on the scan list's own channels
		// (issue #1220): decoded bursts publish on the same bus
		// kinds as the dedicated-SDR receivers, stamped with this
		// scanner's serial and the channel's frequency.
		DataDecoders: convDataDecoderFactory(d.bus, convEntry.Info.Serial, log),
		// Per-channel gain (#1239) goes to the device itself — the
		// broker has no gain control — and a channel without one
		// returns to the device's configured gain.
		Gain:               convEntry.Device,
		DefaultGainTenthDB: convDeviceGain(convEntry),
	})
	if err != nil {
		return nil, fmt.Errorf("daemon: conv scanner %q: %w", convEntry.Info.Serial, err)
	}
	return cs, nil
}

// virtualVoiceMap builds the serial → IQSource map the composer's
// poolDevices uses to resolve a virtual tuner. Returns nil when no
// virtual tuners are configured so the lookup is a no-op.
func (d *Daemon) virtualVoiceMap() map[string]composer.IQSource {
	if len(d.virtualVoiceTuners) == 0 && len(d.ccVoiceSources) == 0 && len(d.dcAvoidVoiceTuners) == 0 && len(d.wbVoiceSources) == 0 && len(d.wbConvChannels) == 0 {
		return nil
	}
	out := make(map[string]composer.IQSource, len(d.virtualVoiceTuners)+len(d.ccVoiceSources)+len(d.dcAvoidVoiceTuners)+len(d.wbVoiceSources)+len(d.wbConvChannels))
	for _, vt := range d.virtualVoiceTuners {
		out[vt.Serial()] = vt
	}
	// Wideband conventional channels (issue #1288): each call's FM chain
	// reads the same tap its scanner's squelch measured.
	for _, c := range d.wbConvChannels {
		out[c.source.Serial()] = c.source
	}
	for _, wb := range d.wbVoiceSources {
		out[wb.Serial()] = wb
	}
	for _, cc := range d.ccVoiceSources {
		out[cc.Serial()] = cc
	}
	// Physical voice devices with dc_avoid: the composer must read their
	// offset-mixed stream (not the bare on-channel device), so register the
	// wrapper here — poolDevices.FindBySerial consults this map first.
	for serial, w := range d.dcAvoidVoiceTuners {
		out[serial] = w
	}
	return out
}

func retentionInterval(s string) (time.Duration, error) {
	if s == "" {
		return time.Hour, nil
	}
	return time.ParseDuration(s)
}

// msToDuration converts a config milliseconds field to a Duration,
// falling back to fallback when the field is zero or negative.
func msToDuration(ms int, fallback time.Duration) time.Duration {
	if ms <= 0 {
		return fallback
	}
	return time.Duration(ms) * time.Millisecond
}

// watchdogInterval maps the YAML knob (sdr.watchdog_interval_ms) onto
// the duration the SDR pool's USB-disconnect watchdog ticks at.
// Negative explicitly disables (returns 0, which the watchdog treats
// as "park on ctx and exit"). Zero (the default) selects the package
// default (sdr.DefaultWatchdogInterval).
func watchdogInterval(ms int) time.Duration {
	if ms < 0 {
		return 0
	}
	if ms == 0 {
		return sdr.DefaultWatchdogInterval
	}
	return time.Duration(ms) * time.Millisecond
}

// fanoutSink writes the same PCM frame to several composer.PCMSink
// downstreams. Used to feed both the recorder and the tone-out
// detector from one composer.
type fanoutSink []composer.PCMSink

func (f fanoutSink) WritePCM(serial string, samples []int16) error {
	var errs []error
	for _, s := range f {
		if err := s.WritePCM(serial, samples); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// WritePCMForCall fans decoded PCM plus the call's CallID out to the contained
// sinks. Call-aware sinks (the audio publisher) use the CallID to fence a stale
// frame from the call that previously held a reused voice-tap serial — the
// live-stream complement of the recorder's WAV fence (voice-tap mix-up). Sinks
// that don't implement it (tone-out) still get the plain PCM. The recorder
// selects this path via the voice.DecodedPCMCallSink assertion on its decoded
// tap; without it the live fan-out would drop back to serial-only WritePCM and
// the bleed guard would be inert in the daemon.
//
// Only the digital tap path needs this: it reuses a fixed pool of voice-tap
// serials across calls. The analog/conventional FM chains feed plain WritePCM
// (composer.runFMChain) on a stable per-channel serial that is never reused
// across calls, so the tone-out/analog path is correct-by-construction without
// a CallID and intentionally stays on WritePCM.
func (f fanoutSink) WritePCMForCall(serial string, callID uint64, samples []int16) error {
	var errs []error
	for _, s := range f {
		if cs, ok := s.(interface {
			WritePCMForCall(string, uint64, []int16) error
		}); ok {
			if err := cs.WritePCMForCall(serial, callID, samples); err != nil {
				errs = append(errs, err)
			}
		} else if err := s.WritePCM(serial, samples); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// WriteRawFrame fans raw IMBE / AMBE frames out to every contained
// sink that implements the rawFrameSink shape — currently just the
// recorder. Sinks that don't (tone-out, live player, audio publisher)
// are silently skipped. Without this the voice composer chains'
// `rs, _ := c.sink.(rawFrameSink)` type assertion fails against a
// fanoutSink, rs stays nil, and every IMBE / AMBE frame is dropped
// before reaching disk while the activity counter still bumps —
// producing healthy-looking call lifecycle logs alongside 0-byte
// .raw and 44-byte (header-only) .wav files. Issue #356 root cause.
func (f fanoutSink) WriteRawFrame(serial string, frame []byte) error {
	var errs []error
	for _, s := range f {
		if rs, ok := s.(interface {
			WriteRawFrame(string, []byte) error
		}); ok {
			if err := rs.WriteRawFrame(serial, frame); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// WriteRawFrameWithErrors fans a raw frame plus its channel-FEC
// corrected-bit count out to the contained sinks. Error-aware sinks (the
// recorder, which forwards the count to the IMBE decoder's adaptive
// smoothing) get the richer call; sinks that only speak plain
// WriteRawFrame still get the frame, just without the count.
//
// fanoutSink MUST implement this: the P25 Phase 1 / DMR voice chains
// select the error-aware path via `c.sink.(errAwareRawSink)`, and the
// daemon hands them a fanoutSink. Without this method that assertion
// fails, the chains silently fall back to the plain WriteRawFrame, and
// the decoder's adaptive smoothing never sees a non-zero error rate — so
// it stays inert in the daemon (high-error frames squeak through) even
// though the unit tests, which call the recorder directly, exercise it.
func (f fanoutSink) WriteRawFrameWithErrors(serial string, frame []byte, correctedBits int) error {
	var errs []error
	for _, s := range f {
		switch rs := s.(type) {
		case interface {
			WriteRawFrameWithErrors(string, []byte, int) error
		}:
			if err := rs.WriteRawFrameWithErrors(serial, frame, correctedBits); err != nil {
				errs = append(errs, err)
			}
		case interface {
			WriteRawFrame(string, []byte) error
		}:
			if err := rs.WriteRawFrame(serial, frame); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// WriteRawFrameForCall fans a raw frame plus its FEC corrected-bit count
// AND the call's CallID out to the contained sinks. The recorder uses the
// CallID to fence a stale frame from the call that previously held the tap
// serial (voice-tap mix-up). fanoutSink MUST implement this: the P25 Phase 1
// voice chain selects it via `c.sink.(callAwareRawSink)`; without it the
// chain falls back to WriteRawFrameWithErrors and the fence is inert in the
// daemon. Sinks that only speak the older shapes still get the frame, just
// without the CallID guard.
func (f fanoutSink) WriteRawFrameForCall(serial string, callID uint64, frame []byte, correctedBits int) error {
	var errs []error
	for _, s := range f {
		switch rs := s.(type) {
		case interface {
			WriteRawFrameForCall(string, uint64, []byte, int) error
		}:
			if err := rs.WriteRawFrameForCall(serial, callID, frame, correctedBits); err != nil {
				errs = append(errs, err)
			}
		case interface {
			WriteRawFrameWithErrors(string, []byte, int) error
		}:
			if err := rs.WriteRawFrameWithErrors(serial, frame, correctedBits); err != nil {
				errs = append(errs, err)
			}
		case interface {
			WriteRawFrame(string, []byte) error
		}:
			if err := rs.WriteRawFrame(serial, frame); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// EnableDrainCoordination and NotifyDrainComplete forward the composer's voice-
// chain drain coordination to the contained recorder. fanoutSink MUST implement
// these: the composer discovers coordination via `c.sink.(drainCoordinator)` and
// the daemon hands it a fanoutSink whenever more than one sink is configured
// (tone-out, live player, audio publisher). Without forwarding, the assertion
// fails against the fanoutSink, the recorder finalizes on CallEnd as before, and
// the transmission-tail frames the chain writes during teardown are dropped in
// the daemon even though the unit tests (which call the recorder directly) pass.
func (f fanoutSink) EnableDrainCoordination() {
	for _, s := range f {
		if dc, ok := s.(interface{ EnableDrainCoordination() }); ok {
			dc.EnableDrainCoordination()
		}
	}
}

func (f fanoutSink) NotifyDrainComplete(serial string) {
	for _, s := range f {
		if dc, ok := s.(interface{ NotifyDrainComplete(string) }); ok {
			dc.NotifyDrainComplete(serial)
		}
	}
}

// NotifyDrainCompleteForCall forwards the call-aware drain signal (the composer
// prefers it so a re-keyed serial's late drain is matched to its own call);
// sinks that only know the plain form get that.
func (f fanoutSink) NotifyDrainCompleteForCall(serial string, callID uint64) {
	for _, s := range f {
		switch dc := s.(type) {
		case interface{ NotifyDrainCompleteForCall(string, uint64) }:
			dc.NotifyDrainCompleteForCall(serial, callID)
		case interface{ NotifyDrainComplete(string) }:
			dc.NotifyDrainComplete(serial)
		}
	}
}

// NotifyIQLoss forwards a call's IQ-loss count (issue #1288) to the sinks
// that use it (the recorder). Like the drain signals it MUST be forwarded: the
// composer finds it by asserting on its sink, which is this fanoutSink whenever
// more than one sink is configured, and an unforwarded count would leave every
// partial recording marked complete in the daemon while the recorder's own
// tests pass.
func (f fanoutSink) NotifyIQLoss(serial string, callID uint64, lostChunks uint64) {
	for _, s := range f {
		if ls, ok := s.(interface {
			NotifyIQLoss(string, uint64, uint64)
		}); ok {
			ls.NotifyIQLoss(serial, callID, lostChunks)
		}
	}
}

// TrackIQLoss forwards a call's live IQ-loss reader (issue #1288) to the sinks
// that charge each recording file with its own loss (the recorder). It must be
// forwarded for the same reason as NotifyIQLoss: the composer asserts on this
// fanoutSink, and because the fanoutSink has the method the composer no longer
// sends the end-of-call total either, so an unforwarded reader would leave
// every recording marked complete.
func (f fanoutSink) TrackIQLoss(serial string, callID uint64, read func() uint64) {
	for _, s := range f {
		if lt, ok := s.(interface {
			TrackIQLoss(string, uint64, func() uint64)
		}); ok {
			lt.TrackIQLoss(serial, callID, read)
		}
	}
}

// toneProfilesFromConfig converts the YAML config shape into the
// internal toneout.Profile shape, parsing duration strings.
func toneProfilesFromConfig(in []config.ToneProfileConfig) ([]toneout.Profile, error) {
	out := make([]toneout.Profile, 0, len(in))
	for _, p := range in {
		tones := make([]toneout.Tone, 0, len(p.Tones))
		for ti, t := range p.Tones {
			minD, err := time.ParseDuration(t.MinDuration)
			if err != nil {
				return nil, fmt.Errorf("profile %q tone[%d] min_duration: %w", p.Name, ti, err)
			}
			maxD := time.Duration(0)
			if t.MaxDuration != "" {
				maxD, err = time.ParseDuration(t.MaxDuration)
				if err != nil {
					return nil, fmt.Errorf("profile %q tone[%d] max_duration: %w", p.Name, ti, err)
				}
			}
			tones = append(tones, toneout.Tone{
				FrequencyHz: t.FrequencyHz,
				MinDuration: minD,
				MaxDuration: maxD,
			})
		}
		var maxGap, cooldown time.Duration
		if p.MaxGap != "" {
			d, err := time.ParseDuration(p.MaxGap)
			if err != nil {
				return nil, fmt.Errorf("profile %q max_gap: %w", p.Name, err)
			}
			maxGap = d
		}
		if p.Cooldown != "" {
			d, err := time.ParseDuration(p.Cooldown)
			if err != nil {
				return nil, fmt.Errorf("profile %q cooldown: %w", p.Name, err)
			}
			cooldown = d
		}
		out = append(out, toneout.Profile{
			Name:               p.Name,
			AlphaTag:           p.AlphaTag,
			Tones:              tones,
			ToleranceHz:        p.ToleranceHz,
			MagnitudeThreshold: p.MagnitudeThreshold,
			MaxGap:             maxGap,
			Cooldown:           cooldown,
			System:             p.System,
			GroupID:            p.GroupID,
		})
	}
	return out, nil
}

// playerSink adapts *player.Player to composer.PCMSink. When engine is
// non-nil it also honours the per-talkgroup Mute flag: PCM for a call
// whose talkgroup is muted is dropped before reaching the speakers
// (the call is still recorded and streamed).
type playerSink struct {
	p      *player.Player
	engine *trunking.Engine
}

func (s playerSink) WritePCM(serial string, samples []int16) error {
	if s.engine != nil {
		if tg := s.engine.TalkgroupForDevice(serial); tg != nil && tg.Mute {
			return nil
		}
	}
	return s.p.WritePCM(serial, samples)
}

// broadcastStatus adapts the broadcast.Manager into the
// api.BroadcastStatusProvider interface, keeping the api package free
// of a compile-time dependency on internal/broadcast.
type broadcastStatus struct{ mgr *broadcast.Manager }

func (b broadcastStatus) BroadcastStats() any { return b.mgr.Stats() }

// affiliationProvider adapts the AffiliationTracker into the
// api.AffiliationProvider interface.
type affiliationProvider struct{ t *trunking.AffiliationTracker }

func (a affiliationProvider) Affiliations() []trunking.UnitActivity { return a.t.Snapshot() }

// grantsProvider adapts the GrantTracker into the api.GrantsProvider
// interface (GET /api/v1/grants, issue #915).
type grantsProvider struct{ t *trunking.GrantTracker }

func (g grantsProvider) RecentGrants(limit int) []trunking.Grant { return g.t.Snapshot(limit) }

// sitesProvider adapts the SiteTracker into the api.SitesProvider
// interface.
type sitesProvider struct{ t *trunking.SiteTracker }

func (s sitesProvider) Sites() []trunking.SiteInfo { return s.t.Snapshot() }

// Report forwards the SiteTracker's live network-configuration report so the
// API's optional api.NetworkReporter capability resolves through the adapter
// (GET /api/v1/systems/{name}/report).
func (s sitesProvider) Report(system string) (string, bool) { return s.t.Report(system) }

// Topology forwards the SiteTracker's live topology snapshot so the API's
// optional api.NetworkTopologyProvider capability resolves through the adapter —
// this is what overlays the decoded neighbour list onto a system's DTO.
func (s sitesProvider) Topology(system string) (*trunking.TopologySnapshot, bool) {
	return s.t.Topology(system)
}

// recordingsFormat normalises recordings.format ("" → wav) for the voice
// recorder's container dispatch.
func recordingsFormat(cfg config.Config) string {
	f := strings.ToLower(strings.TrimSpace(cfg.Recordings.Format))
	if f == "" {
		return "wav"
	}
	return f
}

// ddcRecordForSerial returns the recording directory and container format
// for a baseband record entry with tap: ddc on the given serial, or ("", "")
// if none is configured. This drives ccdecoder.Options.DDCRecordDir/Format so
// the narrowband DDC output is teed at the decoder rather than by wrapping
// the raw device.
func ddcRecordForSerial(cfg config.Config, serial string) (dir, format string) {
	for _, r := range cfg.Baseband.Record {
		if r.Serial == serial && r.TapDDC() {
			return r.Dir, r.RecordFormat()
		}
	}
	return "", ""
}

// ddcRecordDirForSerial / ddcRecordFormatForSerial are struct-literal-friendly
// accessors over ddcRecordForSerial.
func ddcRecordDirForSerial(cfg config.Config, serial string) string {
	dir, _ := ddcRecordForSerial(cfg, serial)
	return dir
}

func ddcRecordFormatForSerial(cfg config.Config, serial string) string {
	_, format := ddcRecordForSerial(cfg, serial)
	return format
}

// wrapBasebandRecorders replaces the Device of every pool entry whose
// serial appears in baseband.record (tap: wideband) with a RecordingDevice,
// teeing its live IQ to a WAV recording. Runs once at construction, before
// any streaming starts, so mutating the entry's Device pointer is safe.
func (d *Daemon) wrapBasebandRecorders(cfg config.Config, log *slog.Logger) {
	if len(cfg.Baseband.Record) == 0 || d.pool == nil {
		return
	}
	// A record entry naming an sdr.groups entry records every member; the
	// group's plan goes beside the files so they can be lined up.
	d.writeSDRGroupRecordPlans(cfg, log)
	entries := cfg.BasebandRecordEntries()
	recBySerial := make(map[string]config.BasebandRecordConfig, len(entries))
	for _, r := range entries {
		if r.TapDDC() {
			// Narrowband DDC-output recording is teed at the control-channel
			// decoder (ccDecoderOpts.DDCRecordDir), not by wrapping the raw
			// device — the device only ever sees the wideband SDR stream.
			continue
		}
		recBySerial[r.Serial] = r
	}
	if len(recBySerial) == 0 {
		return
	}
	rate := cfg.SDR.SampleRate
	if rate == 0 {
		rate = sdr.DefaultSampleRateHz
	}
	for _, e := range d.pool.Entries() {
		rc, ok := recBySerial[e.Info.Serial]
		if !ok {
			continue
		}
		if _, burst := sdr.IsBurstDevice(e.Device); burst {
			// Bursts with gaps between them written as one stream would
			// replay as a continuous signal that never was.
			log.Warn("baseband recording is not available on a board that delivers IQ in bursts; use Signal Lab capture instead",
				"serial", e.Info.Serial)
			d.addWarning("baseband.record names " + e.Info.Serial +
				", which delivers IQ in bursts with gaps between them; it is not recorded (use Signal Lab capture)")
			continue
		}
		rec := baseband.NewRecordingDevice(e.Device, rc.Dir, rc.RecordFormat(), log)
		// Re-programs the device through the recorder so it learns the
		// rate: the device's own sample_rate when set (#1260, #1411), or
		// the global one would silently replace it.
		_ = rec.SetSampleRate(e.SampleRateHz(rate))
		e.Device = rec
		log.Info("baseband recording enabled", "serial", e.Info.Serial,
			"dir", rc.Dir, "format", rc.RecordFormat())
	}
}

// wrapIQBrokers creates one iqtap.Broker per pool entry, keyed by
// serial, wrapping whatever entry.Device currently points at (the raw
// driver Device, or a baseband.RecordingDevice if wrapBasebandRecorders
// already wrapped it). Brokers live in d.iqBrokers as a parallel map
// to the pool — entry.Device itself is left untouched so the existing
// Pool.Reacquire contract (which mutates entry.Device in place) keeps
// working unchanged. Primary consumers that want fan-out wire
// d.iqBrokers[serial] in as their IQSource + Tuner; the broker
// forwards every Device method to its inner.
//
// After a successful pool.Reacquire the serial's broker has to wrap the new
// handle (broker.SetInner), so that the next StreamIQ session streams from
// it. followPoolReacquires does that for every reopen, whoever asked for it;
// the retry loops also do it themselves, which is the same call again. Note:
// Reacquire returns the raw new device, not a RecordingDevice — baseband
// recording stops across a USB-disconnect cycle, which is an existing
// behavior the broker inherits rather than fixes.
func (d *Daemon) wrapIQBrokers(cfg config.Config, log *slog.Logger) {
	if d.pool == nil {
		return
	}
	rate := cfg.SDR.SampleRate
	if rate == 0 {
		rate = sdr.DefaultSampleRateHz
	}
	d.iqBrokers = make(map[string]*iqtap.Broker, len(d.pool.Entries()))
	for _, e := range d.pool.Entries() {
		br := iqtap.New(e.Device, 0, log)
		// pool.Open already programmed cfg.SDR.SampleRate on the raw
		// device before we wrapped it, so Broker.SetSampleRate's cache
		// path never ran. Seed it directly so spectrum frame stamps
		// (and any other SampleRateHz reader) anchor at the right rate
		// from the first frame instead of 0.
		br.Seed(0, e.SampleRateHz(rate)) // a per-device sample_rate (#1260) wins
		d.iqBrokers[e.Info.Serial] = br
	}
	d.followPoolReacquires()
}

// followPoolReacquires points an SDR's IQ broker at each handle the pool
// reopens it on. Each consumer's retry loop did this for its own Reacquire;
// the pool's USB watchdog reopens SDRs too and had no way to, so after a
// watchdog reopen the broker still wrapped the handle that had just been
// closed and everything streaming through it was reading a dead device
// (#1613). Call it once, after d.iqBrokers is final: the map is read from the
// reacquiring goroutine.
func (d *Daemon) followPoolReacquires() {
	if d.pool == nil {
		return
	}
	d.pool.OnReacquire(func(serial string, dev sdr.Device) {
		if br := d.iqBrokers[serial]; br != nil {
			br.SetInner(dev)
		}
	})
}

// singleChannelRetryBackoff is the wait before the (attempt+1)th retry of
// a single-channel decoder's tune, stream open or restart: 500 ms doubling
// to a 30 s ceiling. A var so tests can shrink it.
var singleChannelRetryBackoff = func(attempt int) time.Duration {
	if attempt > 6 {
		attempt = 6
	}
	d := 500 * time.Millisecond << uint(attempt)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	return d
}

// centerTuner is the one method tuneWithRetry needs of a device or broker.
type centerTuner interface {
	SetCenterFreq(hz uint32) error
}

// tuneWithRetry programs freq on t and, when the tune fails, retries with
// singleChannelRetryBackoff until it succeeds or ctx ends (returning
// ctx.Err()). The single-channel decoders used to give up for the daemon's
// whole lifetime on ONE failed SetCenterFreq — on the #1184 rig the
// FleetSync dongle's first PLL write after start-up came back EPIPE (an
// RTL-SDR control-pipe stall the driver recovers from in-place a moment
// later), so a receiver that was fine on the next attempt never ran.
func tuneWithRetry(ctx context.Context, log *slog.Logger, name string, t centerTuner, freq uint32) error {
	return tuneOrReopen(ctx, log, name, t, freq, nil)
}

// singleChannelReopenAfter is how many SetCenterFreq failures in a row make a
// single-channel decoder reopen its SDR (the reopen argument of tuneOrReopen).
// The #1184 start-up stall recovers in place on the second attempt, so it
// never gets this far; a handle that has gone with the USB device fails every
// call and does, 1.5 s in at the production backoff (0.5 s, then 1 s).
const singleChannelReopenAfter = 3

// tuneOrReopen is tuneWithRetry with a way out for a dead handle: reopen,
// when non-nil, is called after every singleChannelReopenAfter consecutive
// failures, and the retries go on against whatever device the tuner wraps
// afterwards.
func tuneOrReopen(ctx context.Context, log *slog.Logger, name string, t centerTuner, freq uint32, reopen func()) error {
	for attempt := 0; ; attempt++ {
		err := t.SetCenterFreq(freq)
		if err == nil {
			if attempt > 0 {
				log.Info(name+": SetCenterFreq recovered", "freq_hz", freq, "attempts", attempt+1)
			}
			return nil
		}
		if reopen != nil && (attempt+1)%singleChannelReopenAfter == 0 {
			reopen()
		}
		wait := singleChannelRetryBackoff(attempt)
		if attempt == 0 {
			log.Warn(name+": SetCenterFreq failed — retrying",
				"freq_hz", freq, "err", err, "retry_in", wait)
		} else {
			log.Debug(name+": SetCenterFreq still failing",
				"freq_hz", freq, "err", err, "attempt", attempt+1, "retry_in", wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// runSingleChannelDecoder drives one single-channel decoder (POCSAG, FLEX,
// M17, APRS, AIS, LoRa, DSC, MDC1200, FleetSync, ADS-B/PPM) pinned to
// serial for the daemon's lifetime: tune the dongle, open its IQ stream,
// run decode until the stream ends — and then do it again. Every failure
// is retried with singleChannelRetryBackoff rather than abandoning the
// receiver: a tune that stalls at start-up, a stream that cannot open, or
// a decode that returns because the pump died (a USB reacquire replaces
// the broker's device underneath it) all come back on the next pass. Only
// a serial with no broker at all is a permanent skip, logged once. Returns
// nil when ctx ends.
//
// A dongle that drops off USB leaves a handle that can never stream again,
// so retrying on it was not a recovery: the decoder that drives the stream
// reopens the SDR (reopenSingleChannelSDR) when its stream ends while ctx is
// live, and any decoder on an unstreamed serial does after
// singleChannelReopenAfter failed tunes in a row. The control and wideband
// paths have done this since #345 / #1487.
//
// fe, when non-nil, is the channel front end (#1316): the dongle is tuned
// fe.OffsetHz() BELOW the channel so the tuner's DC spur lands outside it,
// and the stream is mixed back, decimated and channel-filtered before the
// decoder sees it — the decoder must have been built for fe.OutRate().
// nil keeps the decoder on the raw stream at the channel frequency (ADS-B,
// LoRa: wideband signals that channelize themselves).
func (d *Daemon) runSingleChannelDecoder(ctx context.Context, name, serial string, freq uint32,
	fe *narrowband.FrontEnd, decode func(context.Context, <-chan []complex64) error) error {
	br := d.iqBrokers[serial]
	if br == nil {
		d.log.Warn(name+": SDR not found, skipping receiver: "+sdrNotFoundHint(d.openSDRSerials()),
			"serial", serial, "freq_hz", freq, "open_sdrs", d.openSDRSerials())
		return nil
	}
	loHz := freq
	if fe != nil && fe.OffsetHz() != 0 {
		loHz = singleChannelLOHz(freq, fe)
		d.log.Info(name+": tuning the SDR off-channel so its DC spur misses the channel",
			"serial", serial, "channel_hz", freq, "lo_hz", loHz, "offset_hz", int64(fe.OffsetHz()),
			"channel_rate_hz", fe.OutRate(), "decimation", fe.Decimation())
	} else if fe != nil {
		d.log.Info(name+": channel front end", "serial", serial, "channel_hz", freq,
			"channel_rate_hz", fe.OutRate(), "decimation", fe.Decimation())
	}
	wait := func(attempt int) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(singleChannelRetryBackoff(attempt)):
			return true
		}
	}
	receiving := false
	// stale is the device the broker wrapped when this decoder last found
	// it dead, or about to be tried: a reopen is skipped when the broker
	// already wraps another (a sibling decoder on the serial reopened it).
	stale := br.Inner()
	reopen := false // the handle is dead: reopen the SDR before the next pass
	openFails := 0  // StreamIQ failures in a row while driving the stream
	tuneStuck := func() {
		// A tune that keeps failing is a dead handle only when nothing is
		// streaming the serial: a sibling decoder that is would have seen
		// its stream end and reopened the SDR itself, and a reopen here
		// would cut a stream that works.
		d.iqPrimaryMu.Lock()
		owned := d.iqPrimary[serial]
		d.iqPrimaryMu.Unlock()
		if owned {
			return
		}
		if _, err := d.reopenSingleChannelSDR(name, serial, br, stale); err != nil {
			d.log.Warn(name+": SDR reopen after failed tunes did not work — retrying",
				"serial", serial, "err", err)
		}
		stale = br.Inner()
	}
	for attempt := 0; ctx.Err() == nil; attempt++ {
		if reopen {
			if _, err := d.reopenSingleChannelSDR(name, serial, br, stale); err != nil {
				d.log.Warn(name+": SDR reopen failed — retrying",
					"serial", serial, "freq_hz", freq, "err", err, "retry_in", singleChannelRetryBackoff(attempt))
				if !wait(attempt) {
					return nil
				}
				continue
			}
			reopen = false
			stale = br.Inner()
		}
		// An ESP-SDR board delivers bursts unless it took a stream rate
		// (an ESP32-S3 on its native USB port): a decoder fed bursts
		// would decode across the gaps between them. Config validation
		// refuses a decoder on a board at a burst rate, and the pool
		// leaves out a board that refuses its stream rate, so this is
		// the last guard.
		if n, burst := sdr.IsBurstDevice(br.Inner()); burst {
			msg := fmt.Sprintf("%s: %s delivers IQ in bursts of %d samples with gaps between them, which a decoder cannot use; "+
				"an ESP32-S3 on its native USB port streams continuous IQ with sdr.esp_sdr sample_rate 15625 to 250000, and an ESP32-S31 on the network (sdr.esp_sdr host) always streams", name, serial, n)
			d.log.Warn(msg+" — receiver not started", "serial", serial, "freq_hz", freq)
			return nil
		}
		if err := tuneOrReopen(ctx, d.log, name, br, loHz, tuneStuck); err != nil {
			return nil // ctx ended
		}
		// The stream runs on its own context so this pass can be sure it
		// has stopped before cleanup gives the SDR up for the next one.
		streamCtx, stopStream := context.WithCancel(ctx)
		inner := br.Inner()
		iqCh, primary, cleanup, err := d.openSingleChannelIQ(streamCtx, br, serial)
		if err != nil {
			stopStream()
			// A handle that cannot open a stream again and again is dead
			// in the same way as one that cannot tune.
			if primary {
				if openFails++; openFails%singleChannelReopenAfter == 0 {
					reopen = true
					stale = inner
				}
			}
			d.log.Warn(name+": open IQ failed — retrying",
				"serial", serial, "freq_hz", freq, "err", err, "retry_in", singleChannelRetryBackoff(attempt))
			if !wait(attempt) {
				return nil
			}
			continue
		}
		// The one line every decoder gets when its stream opens. ADS-B and
		// LoRa have no channel front end to announce, and used to start
		// with no line at all, so a log could not show whether they ran
		// (#1329).
		msg := name + ": receiving"
		if receiving {
			msg = name + ": receiving again"
		}
		receiving = true
		openFails = 0
		d.log.Info(msg, "serial", serial, "freq_hz", freq, "tuned_hz", loHz, "sample_rate_hz", br.SampleRateHz())
		started := time.Now()
		in := iqCh
		if fe != nil {
			in = fe.Pump(ctx, iqCh)
		}
		err = decode(ctx, in)
		// The stream ended on its own when its channel is closed now:
		// decode drained it to the close (the front end's pump closes its
		// output only after its input closed), while a decoder that
		// stopped for its own reason leaves it open. Only the decoder that
		// drives the stream can see this; a subscriber's channel stays
		// open across the primary's restarts.
		died := false
		if primary && ctx.Err() == nil {
			select {
			case _, ok := <-iqCh:
				died = !ok
			default:
			}
		}
		stopStream()
		cleanup()
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > time.Minute {
			attempt = 0 // it ran: a fresh failure starts the backoff over
		}
		if died {
			reopen = true
			stale = inner
		}
		d.log.Warn(name+": decoder stopped — restarting",
			"serial", serial, "freq_hz", freq, "err", err, "ran_for", time.Since(started).Round(time.Millisecond),
			"stream_ended", died, "retry_in", singleChannelRetryBackoff(attempt))
		if !wait(attempt) {
			return nil
		}
	}
	return nil
}

// reopenSingleChannelSDR re-opens a single-channel decoder's SDR after its
// handle went with the USB device (pool.Reacquire: close, re-enumerate by
// serial, open, re-apply the sample rate, ppm, gain and bias-tee, and the
// pool's Device wrapper such as the input_sample_rate decimator) and points
// the serial's broker at the fresh handle, so every decoder on the serial
// streams from it. As on the control and wideband paths, a baseband
// recording wrapper is not put back (see wrapIQBrokers).
//
// It reopens only an SDR the pool reserved for single-channel decoders
// (role: dedicated); every other role has an owner that reopens it itself
// (the control and wideband retry loops, the voice pool), and a pool-less
// daemon (tests) keeps the old handle. stale is the device the caller found
// dead: when the broker already wraps another, a sibling decoder reopened it
// first and nothing is done. Reports whether it reopened the SDR.
func (d *Daemon) reopenSingleChannelSDR(name, serial string, br *iqtap.Broker, stale sdr.Device) (bool, error) {
	if d.pool == nil {
		return false, nil
	}
	e := d.pool.FindBySerial(serial)
	if e == nil || e.Role != sdr.RoleDedicated {
		return false, nil
	}
	d.singleChannelReopenMu.Lock()
	defer d.singleChannelReopenMu.Unlock()
	if br.Inner() != stale {
		return false, nil
	}
	newEntry, err := d.pool.Reacquire(serial, e.SampleRateHz(d.cfg.SDR.SampleRate))
	if err != nil {
		return false, err
	}
	br.SetInner(newEntry.Device)
	d.log.Info(name+": SDR reopened", "serial", serial)
	return true, nil
}

// openSingleChannelIQ returns an IQ channel for a single-channel decoder
// (POCSAG, FLEX, M17, APRS, AIS, DSC, MDC1200, FleetSync, ADS-B/PPM) pinned to serial.
//
// An iqtap.Broker only fans IQ out to Subscribe() consumers while a primary
// StreamIQ session is running. Trunking / wideband dongles get that primary
// from the CC decoder or wideband engine, but a dongle dedicated to a
// single-channel decoder has none — so the first such decoder per serial must
// drive StreamIQ itself. Doing so also feeds every other Subscribe() consumer
// on that dongle (capture / spectrum / diagnostics), which previously starved
// too (issue #547).
//
// The first caller per serial (when no trunking/wideband primary already owns
// the broker) becomes the primary and gets StreamIQ; later callers on the same
// serial Subscribe. The returned cleanup must be called once the caller is
// done with the channel, and for the primary only after its stream has ended
// (StreamIQ self-terminates when ctx is cancelled): it gives the serial up,
// so the caller's next open — or another decoder's — drives StreamIQ again.
// Without that a decoder restarting after its stream died found the serial
// still "owned", only Subscribed, and waited for ever on a broker nothing
// was streaming. primary reports which of the two the caller got.
func (d *Daemon) openSingleChannelIQ(ctx context.Context, br *iqtap.Broker, serial string) (<-chan []complex64, bool, func(), error) {
	d.iqPrimaryMu.Lock()
	primary := !d.iqPrimary[serial]
	var pump *viewerPump
	if primary {
		d.iqPrimary[serial] = true
		// A live view may be streaming this idle dongle on its own
		// (acquireViewerIQ); the decoder takes the stream over and the
		// view keeps receiving the decoder's fan-out.
		pump = d.takeViewerPumpLocked(serial)
	}
	d.iqPrimaryMu.Unlock()

	if primary {
		var ch <-chan []complex64
		var err error
		if pump != nil {
			waitViewerPump(pump)
			ch, err = streamIQAfterPreempt(ctx, br)
		} else {
			ch, err = br.StreamIQ(ctx)
		}
		if err != nil {
			// Release the claim so a retry (or another decoder) can drive
			// the pump instead of wedging the serial on a dead primary.
			d.iqPrimaryMu.Lock()
			delete(d.iqPrimary, serial)
			d.iqPrimaryMu.Unlock()
			return nil, true, func() {}, err
		}
		return ch, true, func() {
			d.iqPrimaryMu.Lock()
			delete(d.iqPrimary, serial)
			d.iqPrimaryMu.Unlock()
		}, nil
	}
	sub := br.Subscribe()
	return sub.C, false, sub.Close, nil
}

// convFanoutRecorder lets the conventional scanner drive both the
// WAV recorder and the live player. The conventional.Recorder
// interface only requires WritePCM, matching what both downstreams
// implement.
type convFanoutRecorder []conventional.Recorder

func (f convFanoutRecorder) WritePCM(serial string, samples []int16) error {
	for _, r := range f {
		_ = r.WritePCM(serial, samples)
	}
	return nil
}

// audioCockpit aggregates the live-audio Player and the WAV
// Recorder into the api.AudioController interface so GET / PATCH
// /api/v1/audio can drive volume, mute, and recording from one
// place. A nil Player (audio.enabled=false in config) collapses
// the playback side to no-ops while the recorder gate still works.
type audioCockpit struct {
	player   *player.Player
	recorder *voice.Recorder
}

func (a audioCockpit) Volume() float32 {
	if a.player == nil {
		return 0
	}
	return a.player.Volume()
}

func (a audioCockpit) SetVolume(v float32) {
	if a.player == nil {
		return
	}
	a.player.SetVolume(v)
}

func (a audioCockpit) Muted() bool {
	if a.player == nil {
		return true
	}
	return a.player.Muted()
}

func (a audioCockpit) SetMuted(m bool) {
	if a.player == nil {
		return
	}
	a.player.SetMuted(m)
}

func (a audioCockpit) RecordingEnabled() bool {
	if a.recorder == nil {
		return false
	}
	return a.recorder.RecordingEnabled()
}

func (a audioCockpit) SetRecordingEnabled(enabled bool) {
	if a.recorder == nil {
		return
	}
	a.recorder.SetRecordingEnabled(enabled)
}

func (a audioCockpit) DropsTotal() uint64 {
	if a.player == nil {
		return 0
	}
	return a.player.Stats().DropsTotal
}

func (a audioCockpit) SampleRate() uint32 {
	if a.player == nil {
		return 0
	}
	return a.player.Stats().SampleRate
}

func (a audioCockpit) BackendEnabled() bool {
	if a.player == nil {
		return false
	}
	return a.player.Stats().Enabled
}

func (a audioCockpit) BackendError() string {
	if a.player == nil {
		return ""
	}
	return a.player.Stats().BackendError
}

// poolDevices adapts *sdr.Pool to composer.Devices. The composer
// needs StreamIQ + SampleRateHz; sdr.Device only satisfies the
// former, so physical entries are wrapped in deviceWithRate that
// reports the daemon-wide rate. Virtual voice tuners (wideband-
// derived) already implement both interface methods directly and
// take precedence — that's how a P25 grant on the same SDR as the
// wideband CC tap gets followed without retuning a physical voice
// SDR.
type poolDevices struct {
	pool       *sdr.Pool
	rateHz     uint32
	virtualMap map[string]composer.IQSource
	// scannerBrokers is the daemon's live serial → iqtap.Broker map for
	// conventional-scanner voice SDRs. Shared by reference with the daemon
	// and read here at call time. A serial present in it resolves to a
	// Subscribe-based source (convScanVoiceSource) so the FM voice chain
	// fans out from the scanner's stream rather than opening a colliding
	// second StreamIQ on the same physical device (issue #1075).
	scannerBrokers map[string]*iqtap.Broker
	// scannerLOOffsets carries each scanner SDR's LO offset so the FM
	// voice chain mixes the fan-out back to the channel (issue #1184).
	scannerLOOffsets map[string]float64
}

func (p *poolDevices) FindBySerial(serial string) composer.IQSource {
	if src, ok := p.virtualMap[serial]; ok {
		return src
	}
	// A conventional-scanner voice SDR: the scanner is the broker's primary
	// StreamIQ consumer (it holds the stream open for the whole dwell/call),
	// so the composer must Subscribe to the fan-out — a second StreamIQ on the
	// underlying device fails with "stream already active" (issue #1075).
	if br := p.scannerBrokers[serial]; br != nil {
		return &convScanVoiceSource{broker: br, serial: serial, rate: p.deviceRate(serial), offsetHz: p.scannerLOOffsets[serial]}
	}
	if p.pool == nil {
		return nil
	}
	e := p.pool.FindBySerial(serial)
	if e == nil {
		return nil
	}
	return deviceWithRate{Device: e.Device, rate: e.SampleRateHz(p.rateHz)}
}

// deviceRate is the IQ rate of the pool SDR with this serial: its own
// sample_rate override (issue #1260) or the shared rateHz. The composer sizes
// a call's decimator from it, so a scanner SDR running at its own rate gets a
// voice chain built for that rate.
func (p *poolDevices) deviceRate(serial string) uint32 {
	if p.pool == nil {
		return p.rateHz
	}
	return p.pool.FindBySerial(serial).SampleRateHz(p.rateHz)
}

// convScanVoiceSource adapts a conventional-scanner SDR's iqtap broker into a
// composer.IQSource by Subscribing to the broker's fan-out. The scanner drives
// the broker's single primary StreamIQ for the entire dwell — including the
// synthetic call — so during a conventional (fm-conv) call the fan-out is live
// and delivers copies of the exact IQ the scanner is already reading. Opening a
// second StreamIQ on the same physical device instead (the pre-fix behaviour)
// fails with "stream already active" and no audio is ever produced (issue
// #1075). The subscription self-closes on ctx cancel, ending the chain's read
// loop when the call ends.
type convScanVoiceSource struct {
	broker *iqtap.Broker
	serial string
	rate   uint32
	// offsetHz is the scanner front end's LO offset: the broker delivers
	// the channel at +offsetHz, so the subscription is mixed back to DC
	// before the FM chain sees it (issue #1184). 0 = on-channel.
	offsetHz float64
}

func (s *convScanVoiceSource) SampleRateHz() uint32 { return s.rate }

func (s *convScanVoiceSource) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	ch, _, err := s.StreamIQWithLoss(ctx)
	return ch, err
}

// StreamIQWithLoss is StreamIQ plus a func reporting the IQ chunks the call
// lost: chunks the broker dropped to this subscription, plus chunks the
// scanner SDR's driver dropped since the call began. The composer reads it at
// call end to mark the recording partial (issue #1288).
func (s *convScanVoiceSource) StreamIQWithLoss(ctx context.Context) (<-chan []complex64, func() uint64, error) {
	physical := s.broker.Info().Serial
	base := sdr.IQDropCount(physical)
	sub := s.broker.Subscribe()
	go func() {
		<-ctx.Done()
		sub.Close() // closes sub.C, ending the composer's read loop
	}()
	lost := func() uint64 { return sub.Dropped() + (sdr.IQDropCount(physical) - base) }
	return mixToChannel(ctx, sub.C, s.offsetHz, s.rate, nil), lost, nil
}

// deviceWithRate makes an sdr.Device satisfy composer.IQSource by
// stamping its configured sample rate onto it: cfg.SDR.SampleRate, or the
// device's own sample_rate override (issue #1260). The composer uses it to
// size each call's decimator.
type deviceWithRate struct {
	sdr.Device
	rate uint32
}

func (d deviceWithRate) SampleRateHz() uint32 { return d.rate }

// brokerRigController adapts an iqtap.Broker into the rigctld
// Controller interface. Routing through the broker means SetFreq
// goes through the same path the ccdecoder uses (so the broker's
// CenterHz / SampleRateHz stay in sync) AND survives pool.Reacquire
// because the broker keeps its inner pointer.
type brokerRigController struct {
	serial string
	broker *iqtap.Broker
}

func (b brokerRigController) Serial() string { return b.serial }
func (b brokerRigController) Freq() (uint32, error) {
	return b.broker.CenterHz(), nil
}
func (b brokerRigController) SetFreq(hz uint32) error {
	return b.broker.SetCenterFreq(hz)
}

// poolRigController is the fallback for tests / scaffolding paths
// where the broker isn't wired. Talks directly to an sdr.Device. The
// device interface doesn't expose a CenterFreq getter, so Freq
// returns the last SetFreq value cached locally (0 before any set).
type poolRigController struct {
	serial string
	dev    sdr.Device

	mu sync.Mutex
	hz uint32
}

func (p *poolRigController) Serial() string { return p.serial }
func (p *poolRigController) Freq() (uint32, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hz, nil
}
func (p *poolRigController) SetFreq(hz uint32) error {
	if err := p.dev.SetCenterFreq(hz); err != nil {
		return err
	}
	p.mu.Lock()
	p.hz = hz
	p.mu.Unlock()
	return nil
}

// bookmarkProvider adapts the storage.BookmarkStore into the
// api.BookmarkProvider interface, attaching a fresh request-scoped
// context to each call. The handlers don't carry a context all the
// way through today (the existing patterns use background-scoped
// queries with their own timeouts); a 5-second cap keeps a wedged
// DB write from pinning a handler forever.
type bookmarkProvider struct{ store *storage.BookmarkStore }

func (p bookmarkProvider) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func (p bookmarkProvider) ListBookmarks() ([]storage.Bookmark, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.List(ctx)
}

func (p bookmarkProvider) GetBookmark(id int64) (storage.Bookmark, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Get(ctx, id)
}

func (p bookmarkProvider) CreateBookmark(b storage.Bookmark) (storage.Bookmark, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Create(ctx, b)
}

func (p bookmarkProvider) UpdateBookmark(b storage.Bookmark) (storage.Bookmark, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Update(ctx, b)
}

func (p bookmarkProvider) DeleteBookmark(id int64) error {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Delete(ctx, id)
}

// labelProvider adapts storage.LabelStore into api.LabelProvider, on the same
// request-scoped-context pattern as bookmarkProvider.
type labelProvider struct{ store *storage.LabelStore }

func (p labelProvider) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func (p labelProvider) ListLabels(kind storage.LabelKind, system string) ([]storage.Label, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.List(ctx, kind, system)
}

func (p labelProvider) UpsertLabel(l storage.Label) (storage.Label, error) {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Upsert(ctx, l)
}

func (p labelProvider) DeleteLabel(kind storage.LabelKind, system string, id uint32) error {
	ctx, cancel := p.ctx()
	defer cancel()
	return p.store.Delete(ctx, kind, system, id)
}

// applyLabels layers the persisted operator names over the file-loaded
// catalogues. The label wins over the alias file: it is the operator's most
// recent explicit act, and the only one they can perform without a restart.
//
// An id with no catalogue entry is CREATED with the CSV loaders' defaults —
// that is the whole point, since a radio worth naming is usually one that
// showed up on the air and is in no file yet. A synthesised talkgroup is
// deliberately not tagged Discovered, or DeleteDiscovered would silently
// retract the operator's name.
func applyLabels(ctx context.Context, store *storage.LabelStore,
	rids *trunking.RIDDB, tgs *trunking.TalkgroupDB, log *slog.Logger) (applied, created int, err error) {
	if store == nil {
		return 0, 0, nil
	}
	rows, err := store.List(ctx, "", "")
	if err != nil {
		return 0, 0, fmt.Errorf("daemon: load operator labels: %w", err)
	}
	// Names saved for every system go on first and a system's own names
	// after (issue #1510), so a system's name wins on its record whatever
	// order the store returns the rows in.
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].System == "" && rows[j].System != ""
	})
	for _, l := range rows {
		switch l.Kind {
		case storage.LabelKindRID:
			if rids == nil {
				continue
			}
			if existing := rids.Lookup(l.TargetID); existing != nil {
				warnLabelDivergence(log, "rid", l, existing.Alias)
				rids.UpdateFields(l.TargetID, func(r *trunking.RID) { applyRIDLabel(r, l) })
				applied++
				continue
			}
			r := &trunking.RID{ID: l.TargetID, Watch: true}
			applyRIDLabel(r, l)
			rids.Add(r)
			created++
		case storage.LabelKindTalkgroup:
			if tgs == nil {
				continue
			}
			a, c := applyTalkgroupLabelRow(tgs, l, log)
			applied += a
			created += c
		}
	}
	return applied, created, nil
}

// applyTalkgroupLabelRow layers one persisted talkgroup label over the
// catalogue, which keeps one record per system and id (issue #1510):
//
//   - a label for a named system goes on that system's record, which is
//     created (from what the system sees for the id, else the loaders'
//     defaults) when the system has none, so it never renames another
//     system's talkgroup;
//   - a label that names no system means "wherever the id is seen", as the
//     API has always documented: it goes on every record with the id, or on
//     a new record that applies to every system when there is none. Labels
//     saved before the catalogue was split by system are of this kind.
func applyTalkgroupLabelRow(tgs *trunking.TalkgroupDB, l storage.Label, log *slog.Logger) (applied, created int) {
	apply := func(tg *trunking.TalkGroup) { applyTalkgroupLabel(tg, l) }
	if l.System == "" {
		found := tgs.Matching(l.TargetID)
		if len(found) == 0 {
			tg := &trunking.TalkGroup{ID: l.TargetID, Scan: true, Stream: true, Record: true}
			apply(tg)
			tgs.Add(tg)
			return 0, 1
		}
		for _, tg := range found {
			warnLabelDivergence(log, "talkgroup", l, tg.AlphaTag)
			tgs.UpdateFields(tg.System, tg.ID, apply)
		}
		return len(found), 0
	}
	if existing := tgs.Lookup(l.System, l.TargetID); existing != nil {
		warnLabelDivergence(log, "talkgroup", l, existing.AlphaTag)
	}
	hadOwn := false
	for _, tg := range tgs.Matching(l.TargetID) {
		if tg.System == l.System {
			hadOwn = true
		}
	}
	if _, err := tgs.Edit(l.System, l.TargetID, apply); err != nil {
		return 0, 0 // a named system is never ambiguous
	}
	if hadOwn {
		return 1, 0
	}
	return 0, 1
}

// warnLabelDivergence flags a stored name that disagrees with the alias file's,
// so an operator who later folds labels back into their CSV is not surprised by
// which one the daemon has been using.
func warnLabelDivergence(log *slog.Logger, kind string, l storage.Label, fileName string) {
	if log == nil || l.Name == "" || fileName == "" || l.Name == fileName {
		return
	}
	log.Warn("daemon: operator label overrides the alias file's name",
		"kind", kind, "id", l.TargetID, "file", fileName, "label", l.Name)
}

// applyRIDLabel copies the non-empty label fields onto a radio record. Empty
// fields are left alone so a label that only sets a name does not blank out an
// owner or tag the alias file supplied.
func applyRIDLabel(r *trunking.RID, l storage.Label) {
	setIfNotEmpty(&r.Alias, l.Name)
	setIfNotEmpty(&r.Description, l.Description)
	setIfNotEmpty(&r.Tag, l.Tag)
	setIfNotEmpty(&r.Group, l.Group)
	setIfNotEmpty(&r.Owner, l.Owner)
	setIfNotEmpty(&r.Icon, l.Icon)
}

func applyTalkgroupLabel(tg *trunking.TalkGroup, l storage.Label) {
	setIfNotEmpty(&tg.AlphaTag, l.Name)
	setIfNotEmpty(&tg.Description, l.Description)
	setIfNotEmpty(&tg.Tag, l.Tag)
	setIfNotEmpty(&tg.Group, l.Group)
	setIfNotEmpty(&tg.Icon, l.Icon)
}

func setIfNotEmpty(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}

// pagerProvider adapts storage.PagerLog into the api.PagerProvider
// interface so the api package can stay free of the storage import
// dependency. Read-only — the decoder writes via the events bus.
type pagerProvider struct{ log *storage.PagerLog }

func (p pagerProvider) RecentPagerMessages(limit int) ([]storage.PagerMessage, error) {
	return p.log.Recent(limit)
}

// pocsagSpec captures the broker-side wiring info for one configured
// POCSAG paging channel. Index-aligned with Daemon.pocsagReceivers so
// the Run loop can spawn each receiver without re-walking the YAML.
type pocsagSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// flexSpec captures the broker-side wiring info for one configured
// FLEX paging channel. Index-aligned with Daemon.flexReceivers so the
// Run loop can spawn each receiver without re-walking the YAML.
type flexSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// m17Spec captures the broker-side wiring info for one configured M17
// channel. Index-aligned with Daemon.m17Receivers so the Run loop can
// spawn each receiver without re-walking the YAML.
type m17Spec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// widebandPagingGroup captures the broker-side wiring for one configured
// paging.wideband group: a single SDR tuned to centerFreq, fanned through
// a DDC bank into per-channel receivers. runWidebandPagingGroup streams
// the SDR, builds the bank, adds one tap per channel at
// (freq - centerFreq), and pumps the IQ through it.
type widebandPagingGroup struct {
	serial     string
	centerFreq uint32
	// sampleRateHz is the IQ rate the group's SDR streams at; the DDC bank
	// is built for it.
	sampleRateHz uint32
	channels     []widebandPagingChannel
}

// widebandPagingChannel binds one DDC tap to its decoder. Exactly one of
// pocsag / flex is non-nil; the offset is the channel frequency relative
// to the group's center.
type widebandPagingChannel struct {
	freq     uint32
	offsetHz float64
	pocsag   *pocsagrx.Receiver
	flex     *flexrx.Receiver
}

// pagingWidebandRateHz is the per-tap narrow-band IQ rate the DDC bank
// produces for wideband paging groups. 48 kHz matches the rest of the
// tuner conventions and comfortably covers a paging channel's bandwidth;
// each receiver resamples from here down to baud × oversample.
const pagingWidebandRateHz = 48_000

// buildWidebandPagingGroup constructs the receiver set for one
// paging.wideband config entry on an SDR streaming at sampleRateHz. It
// resolves the group center (auto-computed as the channel-frequency
// midpoint when CenterFreqHz is 0), builds one POCSAG / FLEX receiver per
// channel at the DDC output rate, and records each channel's offset from
// center. Invalid groups / channels — a channel outside the SDR's IQ
// window included — are logged via addWarning and dropped; returns nil
// when no usable channel remains.
func (d *Daemon) buildWidebandPagingGroup(wg config.PagingWidebandConfig, sampleRateHz uint32, log *slog.Logger) *widebandPagingGroup {
	if wg.Serial == "" || len(wg.Channels) == 0 {
		d.addWarning(fmt.Sprintf(
			"paging.wideband: entry missing serial or channels (serial=%q channels=%d) — skipped",
			wg.Serial, len(wg.Channels)))
		return nil
	}

	if sampleRateHz == 0 {
		sampleRateHz = sdr.DefaultSampleRateHz
	}
	// The bank the run loop builds per stream session; used here only to
	// tell which channels the IQ window reaches, so a group never starts
	// (and restarts) with nothing it can decode.
	bank := newWidebandPagingBank(sampleRateHz)

	var freqs []uint32
	for _, ch := range wg.Channels {
		if ch.FrequencyHz != 0 {
			freqs = append(freqs, ch.FrequencyHz)
		}
	}
	if len(freqs) == 0 {
		d.addWarning(fmt.Sprintf(
			"paging.wideband[%s]: no channel has frequency_hz — skipped", wg.Serial))
		return nil
	}
	// Resolve the center frequency. When unset, pick one near the
	// channels' midpoint that keeps every channel clear of the tuner's
	// DC spike (pagingAutoCenter).
	center := wg.CenterFreqHz
	if center == 0 {
		var clear bool
		center, clear = pagingAutoCenter(freqs, bank.OffsetInBand)
		if !clear {
			d.addWarning(fmt.Sprintf(
				"paging.wideband[%s]: no centre frequency within the SDR's IQ window at %d S/s keeps every channel %d kHz "+
					"from the tuner's DC spike; centred on %d Hz, and a channel near it may decode poorly. "+
					"A higher sample rate, or splitting the group across two SDRs, avoids it",
				wg.Serial, sampleRateHz, pagingDCGuardHz/1000, center))
		}
	} else if f, distHz, ok := pagingChannelOnDC(freqs, center); ok {
		d.addWarning(fmt.Sprintf(
			"paging.wideband[%s]: channel %d Hz is %.1f kHz from center_freq_hz %d Hz, inside the band the tuner's DC "+
				"spike reaches (%d kHz): it may decode poorly. Leave center_freq_hz at 0 to have a centre picked clear of every channel",
			wg.Serial, f, distHz/1e3, center, pagingDCGuardHz/1000))
	}

	group := &widebandPagingGroup{serial: wg.Serial, centerFreq: center, sampleRateHz: sampleRateHz}
	for _, ch := range wg.Channels {
		if ch.FrequencyHz == 0 {
			d.addWarning(fmt.Sprintf(
				"paging.wideband[%s]: channel missing frequency_hz — skipped", wg.Serial))
			continue
		}
		offset := float64(ch.FrequencyHz) - float64(center)
		if !bank.OffsetInBand(offset) {
			d.addWarning(fmt.Sprintf(
				"paging.wideband[%s]: channel %d Hz is %.1f kHz from the group center %d Hz, outside the SDR's IQ window "+
					"at %d S/s (center ± sample_rate/2, minus a 5%% guard) — skipped; move center_freq_hz or put it on another SDR",
				wg.Serial, ch.FrequencyHz, offset/1e3, center, sampleRateHz))
			continue
		}
		wbc := widebandPagingChannel{freq: ch.FrequencyHz, offsetHz: offset}
		switch strings.ToLower(ch.Protocol) {
		case "pocsag":
			rcv, err := pocsagrx.New(pocsagrx.Options{
				InputRateHz: pagingWidebandRateHz,
				BaudHz:      ch.BaudHz,
				SourceName:  wg.Serial,
				Bus:         d.bus,
				Log:         log,
			})
			if err != nil {
				d.addWarning(fmt.Sprintf(
					"paging.wideband[%s] pocsag %d Hz: %v — skipped", wg.Serial, ch.FrequencyHz, err))
				continue
			}
			wbc.pocsag = rcv
		case "flex":
			rcv, err := flexrx.New(flexrx.Options{
				InputRateHz: pagingWidebandRateHz,
				SourceName:  wg.Serial,
				Bus:         d.bus,
				Log:         log,
			})
			if err != nil {
				d.addWarning(fmt.Sprintf(
					"paging.wideband[%s] flex %d Hz: %v — skipped", wg.Serial, ch.FrequencyHz, err))
				continue
			}
			wbc.flex = rcv
		default:
			d.addWarning(fmt.Sprintf(
				"paging.wideband[%s]: channel %d Hz has unknown protocol %q (want pocsag|flex) — skipped",
				wg.Serial, ch.FrequencyHz, ch.Protocol))
			continue
		}
		group.channels = append(group.channels, wbc)
	}

	if len(group.channels) == 0 {
		return nil
	}
	return group
}

// aprsProvider adapts storage.APRSLog into api.APRSProvider so the
// api package stays free of the storage import dependency. Read-only
// — the decoder writes via the events bus.
type aprsProvider struct{ log *storage.APRSLog }

func (a aprsProvider) RecentAPRSPackets(limit int) ([]storage.APRSPacket, error) {
	return a.log.Recent(limit)
}

// aisProvider adapts storage.VesselLog into api.AISProvider so the
// api package stays free of the storage import dependency. Read-only
// — the decoder writes via the events bus.
type aisProvider struct{ log *storage.VesselLog }

func (a aisProvider) RecentAISMessages(limit int) ([]storage.AISMessage, error) {
	return a.log.Recent(limit)
}

// dscProvider adapts storage.DSCLog into api.DSCProvider so the
// api package stays free of the storage import dependency. Read-only
// — the decoder writes via the events bus.
type dscProvider struct{ log *storage.DSCLog }

func (d dscProvider) RecentDSCMessages(limit int) ([]storage.DSCMessage, error) {
	return d.log.Recent(limit)
}

// m17Provider adapts storage.M17Log into api.M17Provider so the api
// package stays free of the storage import dependency. Read-only — the
// decoder writes via the events bus.
type m17Provider struct{ log *storage.M17Log }

func (m m17Provider) RecentM17LinkSetups(limit int) ([]storage.M17LinkSetup, error) {
	return m.log.Recent(limit)
}

// loraProvider adapts storage.LoRaLog into api.LoRaProvider so the api
// package stays free of the storage import dependency. Read-only — the
// decoder writes via the events bus.
type loraProvider struct{ log *storage.LoRaLog }

func (p loraProvider) RecentLoRaFrames(limit int) ([]storage.LoRaFrame, error) {
	return p.log.Recent(limit)
}

// adsbProvider adapts storage.AircraftLog into api.ADSBProvider so
// the api package stays free of the storage import dependency.
// Read-only — the decoder writes via the events bus.
type adsbProvider struct{ log *storage.AircraftLog }

func (a adsbProvider) RecentAircraftReports(limit int) ([]storage.AircraftReport, error) {
	return a.log.Recent(limit)
}

func (a adsbProvider) CurrentAircraft(maxAge time.Duration) ([]storage.AircraftReport, error) {
	return a.log.CurrentAircraft(maxAge)
}

// mdc1200Provider adapts storage.MDC1200Log into api.MDC1200Provider
// so the api package stays free of the storage import dependency.
// Read-only — the decoder writes via the events bus.
type mdc1200Provider struct{ log *storage.MDC1200Log }

func (m mdc1200Provider) RecentMDC1200Messages(limit int) ([]storage.MDC1200Message, error) {
	return m.log.Recent(limit)
}

// fleetsyncProvider adapts storage.FleetSyncLog into api.FleetSyncProvider
// so the api package stays free of the storage import dependency.
// Read-only — the decoder writes via the events bus.
type fleetsyncProvider struct{ log *storage.FleetSyncLog }

func (f fleetsyncProvider) RecentFleetSyncMessages(limit int) ([]storage.FleetSyncMessage, error) {
	return f.log.Recent(limit)
}

// acarsProvider adapts storage.ACARSLog into api.ACARSProvider (#1231).
type acarsProvider struct{ log *storage.ACARSLog }

func (a acarsProvider) RecentACARSMessages(limit int) ([]storage.ACARSMessage, error) {
	return a.log.Recent(limit)
}

// aprsSpec captures the broker-side wiring info for one configured
// APRS channel. Index-aligned with Daemon.aprsReceivers so the Run
// loop can spawn each receiver without re-walking the YAML. Mirrors
// pocsagSpec.
type aprsSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// aisSpec captures the broker-side wiring info for one configured
// AIS channel. Index-aligned with Daemon.aisReceivers so the Run
// loop can spawn each receiver without re-walking the YAML. Mirrors
// aprsSpec / pocsagSpec.
type aisSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// loraSpec captures the broker-side wiring info for one configured LoRa
// channel. Index-aligned with Daemon.loraReceivers so the Run loop can
// spawn each receiver without re-walking the YAML. Mirrors aisSpec.
type loraSpec struct {
	serial string
	freq   uint32
}

// buildLoRaReceiver validates one lora.channels entry and constructs its
// wide-band receiver, translating the YAML sub-channels and LoRaWAN keys
// into the receiver's option types.
func buildLoRaReceiver(sampleRate uint32, lc config.LoRaChannelConfig, bus *events.Bus, log *slog.Logger) (*lorarx.Receiver, error) {
	if lc.Serial == "" || lc.CenterHz == 0 {
		return nil, fmt.Errorf("entry missing serial or center_hz (serial=%q center=%d)", lc.Serial, lc.CenterHz)
	}
	if len(lc.SubChannels) == 0 {
		return nil, fmt.Errorf("no sub_channels configured")
	}
	chans := make([]lorarx.ChannelConfig, 0, len(lc.SubChannels))
	for _, sc := range lc.SubChannels {
		sw := sc.SyncWord
		if sw == 0 {
			sw = 0x12 // default private-network sync word
		}
		ldro, ok := lorapkg.ParseLDROMode(sc.LowDataRateOptimize)
		if !ok {
			log.Warn("lora: unrecognised low_data_rate_optimize; falling back to auto",
				"serial", lc.Serial, "offset_hz", sc.OffsetHz, "value", sc.LowDataRateOptimize)
		}
		chans = append(chans, lorarx.ChannelConfig{
			OffsetHz:    float64(sc.OffsetHz),
			FrequencyHz: uint32(int64(lc.CenterHz) + int64(sc.OffsetHz)),
			SF:          sc.SpreadingFactor,
			SyncWord:    sw,
			LDRO:        ldro,
		})
	}

	var keys *lorawan.KeyStore
	for _, k := range lc.LoRaWANKeys {
		devAddr, nwk, app, err := parseLoRaWANKey(k)
		if err != nil {
			return nil, fmt.Errorf("lorawan_keys: %w", err)
		}
		if keys == nil {
			keys = lorawan.NewKeyStore()
		}
		keys.Add(devAddr, lorawan.SessionKeys{NwkSKey: nwk, AppSKey: app})
	}

	return lorarx.New(lorarx.Options{
		InputRateHz: sampleRate,
		BW:          lorapkg.Bandwidth(lc.Bandwidth),
		Oversample:  lc.Oversample,
		Channels:    chans,
		Bus:         bus,
		Log:         log,
		Keys:        keys,
	})
}

// parseLoRaWANKey parses one hex DevAddr (8 digits) + NwkSKey/AppSKey (32
// digits each), tolerating "0x" prefixes and internal whitespace.
func parseLoRaWANKey(k config.LoRaWANKeyConfig) (devAddr uint32, nwk, app [16]byte, err error) {
	clean := func(s string) string {
		s = strings.TrimPrefix(strings.TrimSpace(s), "0x")
		s = strings.TrimPrefix(s, "0X")
		return strings.ReplaceAll(s, " ", "")
	}
	da, err := hex.DecodeString(clean(k.DevAddr))
	if err != nil || len(da) != 4 {
		return 0, nwk, app, fmt.Errorf("dev_addr %q: want 8 hex digits", k.DevAddr)
	}
	devAddr = binary.BigEndian.Uint32(da)
	nb, err := hex.DecodeString(clean(k.NwkSKey))
	if err != nil || len(nb) != 16 {
		return 0, nwk, app, fmt.Errorf("nwk_skey for %s: want 32 hex digits", k.DevAddr)
	}
	ab, err := hex.DecodeString(clean(k.AppSKey))
	if err != nil || len(ab) != 16 {
		return 0, nwk, app, fmt.Errorf("app_skey for %s: want 32 hex digits", k.DevAddr)
	}
	copy(nwk[:], nb)
	copy(app[:], ab)
	return devAddr, nwk, app, nil
}

// dscSpec captures the broker-side wiring info for one configured DSC
// channel. Index-aligned with Daemon.dscReceivers so the Run loop can
// spawn each receiver without re-walking the YAML. Mirrors aisSpec /
// mdc1200Spec.
type dscSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// adsbPPMSpec captures the broker-side wiring info for one configured
// native ADS-B PPM channel. Index-aligned with Daemon.adsbPPMReceivers
// so the Run loop can spawn each receiver without re-walking the YAML.
type adsbPPMSpec struct {
	serial string
	freq   uint32
}

// mdc1200Spec captures the broker-side wiring info for one configured
// MDC1200 channel. Index-aligned with Daemon.mdc1200Receivers so the
// Run loop can spawn each receiver without re-walking the YAML.
// Mirrors aprsSpec / aisSpec.
type mdc1200Spec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// fleetsyncSpec captures the broker-side wiring info for one configured
// FleetSync channel. Index-aligned with Daemon.fleetsyncReceivers so the
// Run loop can spawn each receiver without re-walking the YAML.
// Mirrors mdc1200Spec.
type fleetsyncSpec struct {
	serial string
	freq   uint32
	// fe conditions the SDR stream into the channel (#1316); the
	// receiver is built for fe.OutRate(), not the SDR's rate.
	fe *narrowband.FrontEnd
}

// loadRIDFile dispatches a per-system rid_alias_file load to the JSON
// or CSV reader based on extension. JSON if the path ends in ".json"
// (case-insensitive), CSV otherwise — matches the talkgroup loader's
// expectation that the operator already knows the file format.
func loadRIDFile(db *trunking.RIDDB, path string) (int, error) {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return db.LoadJSONFile(path)
	}
	return db.LoadCSVFile(path)
}
