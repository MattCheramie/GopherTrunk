// Package composer bridges the trunking engine's CallStart events to
// the per-call demod chain that turns IQ samples on a freshly-tuned
// Voice device into 16-bit PCM the recorder can write.
//
// One Composer subscribes to events.KindCallStart / events.KindCallEnd
// from the bus. On a CallStart it looks up the Voice device by serial,
// opens its IQ stream, and starts a goroutine that runs an FM
// passthrough chain (LPF → decimate → quadrature FM demod → optional
// post-demod de-emphasis → optional Kaiser audio LPF → optional
// audio AGC → optional polyphase resample (or coarse decimate) →
// int16 PCM → recorder.WritePCM). The
// chain also calls Engine.Touch on a one-second cadence so the
// engine's silent-call watchdog doesn't kill the call
// mid-conversation.
//
// DMR voice grants run a dedicated chain (see dmr_voice.go): IQ →
// DMR receiver → voice superframe decoder → on-air AMBE frames
// appended to the recorder's .raw sidecar. P25 Phase 1 / Phase 2 have
// their own chains; TETRA follows the traffic channel and lays down a
// raw full-slot sidecar (see tetra_voice.go — TCH/S FEC + ACELP are
// follow-ups). The remaining digital protocols (NXDN, dPMR, YSF,
// D-STAR, EDACS ProVoice) have no composer chain yet — their grants
// are logged and bypassed.
package composer

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/autotune"
	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/equalizer"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	p25p2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"github.com/MattCheramie/GopherTrunk/internal/voice/cryptocap"
)

// EqualizerConfig opts an adaptive blind equalizer (CMA) into the
// post-decimation, pre-FM-demod stage of the per-call analog chain.
// The win is simulcast-distortion mitigation: when multiple
// transmitters cover the same frequency at slightly different arrival
// delays, CMA drives the complex baseband back toward a constant
// modulus and unblurs the FM signal. Defaults are conservative — eight
// taps and a small step size — chosen so the equalizer behaves close
// to a pass-through on a clean signal and converges within a few
// hundred samples on a degraded one.
//
// FM voice has constant envelope on air, so the LMS variant (which
// needs a known training symbol stream) isn't useful here; the LMS
// type is exported from internal/dsp/equalizer for protocol decoders
// (P25 C4FM with a known FSW preamble) that need a directed update.
type EqualizerConfig struct {
	Enabled  bool
	Taps     int     // default 8
	StepSize float32 // default 1e-4
}

// IQSource is the subset of sdr.Device the composer needs. Decoupling
// keeps the package free of a hard import on internal/sdr and makes
// testing trivial with an in-memory channel.
//
// SampleRateHz reports the chunk rate this source delivers. The
// composer reads it once when a call starts so per-source rates
// (a wideband-derived virtual voice tuner emits 48 kHz while a
// physical SDR emits the daemon-wide 2.4 MS/s) drive the right
// decimation factor. Sources that return 0 fall back to the
// daemon-wide rate the Composer was constructed with.
type IQSource interface {
	StreamIQ(ctx context.Context) (<-chan []complex64, error)
	SampleRateHz() uint32
}

// iqLossSource is an optional capability: a source that can say how many IQ
// chunks a call's stream lost (dropped to a lagging consumer, or by the SDR
// driver upstream). The returned func reports the count so far. A source
// without it falls back to the driver-drop counter of its own serial, which
// covers a physical voice SDR.
type iqLossSource interface {
	StreamIQWithLoss(ctx context.Context) (<-chan []complex64, func() uint64, error)
}

// iqLossSink is the recorder side: told, before the drain signal, how many
// IQ chunks the named call's stream lost, so the finalized recording can be
// marked partial instead of passing as complete (issue #1288).
type iqLossSink interface {
	NotifyIQLoss(deviceSerial string, callID uint64, lostChunks uint64)
}

// iqLossTrackerSink is the preferred recorder side: handed the call's live
// loss reader when the stream opens, it charges each file of the call (every
// per-over segment as well as the last) with the loss since the previous file
// (issue #1288). A sink with it is never also sent the end-of-call
// NotifyIQLoss total, which would count the loss twice.
type iqLossTrackerSink interface {
	TrackIQLoss(deviceSerial string, callID uint64, read func() uint64)
}

// streamWithLoss opens src's IQ stream for a call and returns a loss reader
// for it (see iqLossSource).
func streamWithLoss(ctx context.Context, src IQSource, serial string) (<-chan []complex64, func() uint64, error) {
	if ls, ok := src.(iqLossSource); ok {
		return ls.StreamIQWithLoss(ctx)
	}
	base := sdr.IQDropCount(serial)
	ch, err := src.StreamIQ(ctx)
	if err != nil {
		return nil, nil, err
	}
	return ch, func() uint64 { return sdr.IQDropCount(serial) - base }, nil
}

// exactRateSource is an optional capability an IQSource may implement to
// report its delivered rate with the fractional part preserved. A
// wideband-derived virtual voice tuner's DDC resampler does not always
// land exactly on 48 kHz; the integer SampleRateHz rounds that away, but a
// symbol-recovery loop clocked at the rounded rate drifts off the true
// symbol phase and periodically slips, surfacing as voice spikes/glitches.
// Sources that know their exact rate implement this so the digital voice
// chains clock their receivers at the true rate. Physical SDRs (exact
// integer rates) need not implement it — the composer falls back to
// SampleRateHz. Mirrors the control-channel fix in widebandt2 (issue #550).
type exactRateSource interface {
	SampleRateExactHz() float64
}

// dmoColourSource is the optional capability a voice IQ source implements when
// it can report the DM traffic colour code the control-side TETRA DMO pipeline
// has recovered (ccdecoder.CCVoiceSource delegates to the decoder's atomic).
// A DMO grant structurally fires before the pipeline finishes recovering the
// colour (grant at 4 qualified DNBs, recovery needs 20), so the grant's colour
// hint is almost always 0; the running voice chain polls this instead, adopting
// the pipeline's answer the moment it lands rather than brute-forcing 64
// colours on its own IQ goroutine. A dedicated voice SDR has no CC decoder and
// simply lacks the capability.
type dmoColourSource interface {
	TETRADMOColour() (colour uint32, known bool)
}

// Devices resolves a Voice-role IQ source by its serial. The daemon
// supplies a wrapper around sdr.Pool; tests use a map.
type Devices interface {
	FindBySerial(serial string) IQSource
}

// SquelchState is the optional live squelch feed the conventional
// scanner exposes (issue #1090). The analog FM chain polls it per IQ
// chunk: while the scanner reports the channel squelch-closed (the
// hangtime tail — carrier gone, countdown running) the chain freezes
// the audio AGC and mutes its PCM output, instead of demodulating pure
// receiver noise and AGC-boosting it into the recording as a loud
// multi-second squelch crash.
type SquelchState interface {
	// SquelchOpen reports the current squelch decision for deviceSerial.
	// ok=false means the provider has no live decision for this serial
	// (not a conventional-scanner dwell); the chain must then not take
	// it as "closed". Analog-trunk voice channels (Motorola / LTR /
	// MPT 1327 / EDACS) share runFMChain but have no scanner-side
	// squelch: they run their own carrier squelch instead
	// (fm_trunk_squelch.go, issue #1408).
	SquelchOpen(deviceSerial string) (open, ok bool)
}

// PCMSink is the subset of voice.Recorder we touch. Recorder.WritePCM
// matches this signature exactly.
type PCMSink interface {
	WritePCM(deviceSerial string, samples []int16) error
}

// EngineHooks exposes the Touch / EndCall / UpdateSignal calls the chain
// uses to keep the engine in sync with what the chain hears. Stubbing this
// interface lets tests assert Touch fires on a real cadence.
type EngineHooks interface {
	Touch(deviceSerial string)
	EndCall(deviceSerial string, reason trunking.EndReason) bool
	// UpdateSignal stamps the call's measured received channel power
	// (dBFS) onto the bound ActiveCall so the engine carries it into
	// CallEnd. Called once at end-of-call, before EndCall.
	UpdateSignal(deviceSerial string, dbfs float64)
	// UpdateDemod stamps the call's measured demod quality — RMS EVM (%) and
	// estimated SNR (dB) — onto the bound ActiveCall so the engine carries it
	// into CallEnd. Called once at end-of-call, before EndCall, and only for a
	// call whose chain fed the receiver soft/symbol taps (P25 Phase 1).
	UpdateDemod(deviceSerial string, evmPct, snrDB float64)
}

// Options configure a Composer.
type Options struct {
	Bus     *events.Bus
	Devices Devices
	Sink    PCMSink     // typically *voice.Recorder
	Engine  EngineHooks // typically *trunking.Engine
	Log     *slog.Logger
	// IQSampleRate is the per-second sample rate the SDR pool delivers
	// (typically 2.4e6). Required.
	IQSampleRate uint32
	// PCMSampleRate is the rate the recorder expects (default 8000).
	PCMSampleRate uint32
	// VoiceBandwidthHz is the cutoff of the front-end LPF (default
	// 12_500 — wide enough for analog FM voice with some margin).
	VoiceBandwidthHz uint32
	// TouchInterval is how often the chain pings Engine.Touch while
	// audio is flowing (default 1 s).
	TouchInterval time.Duration
	// VoiceIQDebug enables per-call voice-channel IQ debug captures (the
	// diagnostic-container workflow, see voice_iq_debug.go). Off by
	// default; zero cost when disabled.
	VoiceIQDebug VoiceIQDebugConfig
	// VoiceHangtime is the universal end-of-transmission window applied
	// to every voice chain: once voice has been decoding, the chain ends
	// the call this long after the last decoded voice frame (rather than
	// waiting out the engine's much longer call-timeout watchdog).
	// Default 3.5 s.
	VoiceHangtime time.Duration
	// SplitPerTransmission selects the recording-boundary mode for every
	// voice chain. True (default) rolls the recording to a new file at
	// each end-of-transmission boundary (one file per over). False
	// ("conversation") keeps consecutive same-talkgroup overs in one
	// file, splitting only on a talkgroup change or VoiceHangtime idle.
	SplitPerTransmission bool
	// Equalizer optionally enables a CMA blind equalizer between the
	// front-end LPF and the FM demod. Off by default; flip Enabled
	// to true and tune Taps / StepSize per site.
	Equalizer EqualizerConfig
	// DeEmphasis configures the post-demod single-pole IIR that
	// recovers the pre-emphasized treble curve broadcast FM
	// transmitters apply for SNR. Off by default — set Enabled and
	// pick TimeConstant (75µs in NA, 50µs in EU). Filter runs at the
	// intermediate ~48 kHz rate, before the second decimation.
	DeEmphasis DeEmphasisConfig
	// AudioLPF configures a Kaiser-windowed FIR low-pass on the real
	// audio after de-emphasis and before the decimation to PCM. The
	// point is two-fold: band-limit voice to roughly 3.4 kHz (telephony
	// quality, kills hiss + sub-carriers), and act as the
	// anti-aliasing filter for the second decimation. Off by default;
	// callers tune CutoffHz (typical 3400) and Taps (default 81).
	AudioLPF AudioLPFConfig
	// AudioHPF configures a post-demod audio high-pass (a Butterworth
	// biquad) applied right after the FM discriminator, before
	// de-emphasis. It removes the DC bias a residual carrier offset
	// leaves and the sub-audible CTCSS/DCS squelch tones, the low
	// hum that de-emphasis otherwise amplifies. Off by default; callers
	// tune CutoffHz (typical 300).
	AudioHPF AudioHPFConfig
	// FMChannelBandwidthHz sets the analog-FM chain's front-end channel
	// filter to a TOTAL width of this many Hz — the complex low-pass cutoff
	// is ±half of it, the "bandwidth" SDR#/SDR++ expose for NFM (issue
	// #1184). It affects ONLY the analog FM chain (runFMChain); the digital
	// voice chains size their own channel-select filter from
	// VoiceBandwidthHz and are untouched. 0 keeps the legacy analog front
	// end (VoiceBandwidthHz as the cutoff, i.e. a 25 kHz channel), so
	// existing analog recordings are byte-for-byte unchanged.
	FMChannelBandwidthHz uint32
	// TrunkSquelchOff switches off the carrier squelch a trunked analog
	// voice call runs on its own IQ (fm_trunk_squelch.go, issue #1408):
	// the chain then records whatever is on the frequency for as long as
	// the call lasts, as it did before. The zero value keeps it on.
	TrunkSquelchOff bool
	// AudioAGC configures a real-valued envelope-follower-based AGC
	// applied after the audio LPF (so the envelope follower sees a
	// clean band-limited signal). The point is to level out the
	// loudness difference between weak and strong transmitters on
	// the same talkgroup so recordings don't whiplash. Off by
	// default; analog FM systems opt in via daemon config.
	AudioAGC AudioAGCConfig
	// AudioResampler swaps the naive integer decimation that hands
	// audio to the recorder for a polyphase L/M resampler with
	// proper anti-aliasing built into the prototype filter. The
	// resampler is sized from the intermediate-rate / PCM-rate ratio
	// the chain already computes, so the caller only opts in
	// (Enabled) and optionally tunes TapsPerBranch / Beta. Off by
	// default; the existing AudioLPF + naive decimation produces
	// equivalent audio when the two rates are integer multiples.
	AudioResampler AudioResamplerConfig
	// Autotune, when non-nil, is the shared per-dongle carrier-error
	// registry (sdr.autotune). The P25 Phase 1 voice chain pre-rotates its
	// IQ by the voice dongle's running-average correction so the receiver's
	// AFC starts near lock, and folds the residual offset back into the
	// average at end-of-call. Nil disables autotune on the voice path at
	// zero cost. See internal/autotune.
	Autotune *autotune.Registry
	// ClockCorrection, when non-nil, is the tracker whose per-SDR clock
	// error the daemon gives its wideband voice taps (issue #1438). The
	// composer only reads it, to say in the clock warning that an SDR's
	// taps are already being corrected.
	ClockCorrection *ClockCorrection
	// CryptoSink, when non-nil, opts into the cryptolab crypto-frame bridge:
	// the P25 Phase 1 voice chain hands it each encrypted superframe's
	// Message Indicator + encrypted voice frames for offline keystream-reuse
	// analysis. Nil (default) disables the capture at zero cost — no frame
	// extraction runs for it. See internal/voice/cryptocap.
	CryptoSink cryptocap.Sink
	// KeyResolver, when non-nil, resolves an operator-configured decryption
	// key for (system, algorithm, key ID) — the RC4-family keys under
	// trunking.systems[].encryption_keys (issue #1187): DMR "Enhanced
	// Privacy" (the DMR voice chain consults it when a Privacy Indicator
	// header names a key) and P25 ADP (the Phase 1 chain, from the LDU2
	// Encryption Sync). Nil (default) leaves an encrypted call recorded as
	// ciphertext, exactly as before.
	KeyResolver KeyResolver
	// Squelch, when non-nil, gates the analog FM chain's audio on the
	// conventional scanner's live squelch decision (issue #1090). The
	// daemon builds the composer before the scanner, so it wires this
	// via SetSquelchState instead; the option exists for callers (and
	// tests) that have the provider up front. Nil leaves scan-list
	// chains ungated; a trunked analog call still gets its own carrier
	// squelch (TrunkSquelchOff).
	Squelch SquelchState
	// VoiceDiagnostics turns on the per-call voice diagnostic record
	// (log.voice_diagnostics, issue #1438): one line at the end of every
	// voice call with the grant, what the IQ source delivered, the chain's
	// decode counters and how the call ended, also kept for
	// GET /api/v1/diag/voice. SetVoiceDiagnostics changes it at run time.
	VoiceDiagnostics bool
	// SDRPPM returns the frequency correction (sdr.ppm) configured for a
	// physical SDR, by serial, so a call's carrier offset can be read
	// against it (issue #1438). Nil, or ok false, leaves it out.
	SDRPPM func(serial string) (ppm int, ok bool)
	// SDRDriver returns the driver name of an SDR by serial ("" when
	// unknown), so the clock-error warning names a remedy that works on
	// it: some drivers ignore sdr.ppm (issue #1438).
	SDRDriver func(serial string) string
}

// DeEmphasisConfig holds runtime knobs for the post-FM-demod
// de-emphasis filter.
type DeEmphasisConfig struct {
	Enabled      bool
	TimeConstant time.Duration // typically 75µs (NA) or 50µs (EU)
}

// AudioLPFConfig holds runtime knobs for the post-demod audio
// low-pass. CutoffHz is in Hz (relative to the intermediate rate the
// FM demod emits). Taps controls the FIR length; longer = sharper
// transition at the cost of latency. Both fall back to sane defaults
// when zero.
type AudioLPFConfig struct {
	Enabled  bool
	CutoffHz uint32
	Taps     int
}

// AudioHPFConfig holds runtime knobs for the post-demod audio
// high-pass. It removes the DC bias a residual carrier-frequency offset
// leaves after the FM discriminator and the sub-audible CTCSS/DCS squelch
// tones (67–250 Hz) that ride under the voice — the low hum real NFM
// receivers (rtl_tcp / SDR# / openwebrx) strip with the same stage. It is
// the companion to de-emphasis: de-emphasis is a low-pass that boosts the
// low end, so without a high-pass it makes that DC/tone louder, not softer.
// CutoffHz is in Hz relative to the intermediate rate the FM demod emits.
type AudioHPFConfig struct {
	Enabled  bool
	CutoffHz uint32
}

// AudioResamplerConfig holds runtime knobs for the polyphase audio
// resampler. TapsPerBranch (default 16) controls the prototype
// filter's per-branch length; Beta (default 8.6) is the Kaiser
// window shape parameter — higher β = steeper transition, more
// stopband rejection, longer impulse.
type AudioResamplerConfig struct {
	Enabled       bool
	TapsPerBranch int
	Beta          float64
}

// AudioAGCConfig holds runtime knobs for the post-demod audio AGC.
// Reference, Attack, Release, and MaxGain default to sane voice
// values when zero.
type AudioAGCConfig struct {
	Enabled   bool
	Reference float32       // target |output| (default 0.3)
	Attack    time.Duration // ramp-up time constant (default 5 ms)
	Release   time.Duration // ramp-down time constant (default 200 ms)
	MaxGain   float32       // ceiling on adaptive gain (default 64.0)
}

// Composer is the long-lived event-driven bridge.
type Composer struct {
	// p25IDs is the latest P25 site identity per system, from
	// KindSiteUpdate: a Phase 2 voice chain granted before its site's
	// identity was known takes its descramble seed from it (issue #1364).
	p25IDs p25p2.SiteSeeds

	bus    *events.Bus
	dev    Devices
	sink   PCMSink
	engine EngineHooks
	log    *slog.Logger

	iqHz          uint32
	voiceIQDebug  VoiceIQDebugConfig
	pcmHz         uint32
	bw            uint32
	touchEvery    time.Duration
	hangtime      time.Duration
	splitTx       bool
	eqCfg         EqualizerConfig
	deemphCfg     DeEmphasisConfig
	lpfCfg        AudioLPFConfig
	hpfCfg        AudioHPFConfig
	fmChannelBWHz uint32
	trunkSqOff    bool // Options.TrunkSquelchOff
	agcCfg        AudioAGCConfig
	resampCfg     AudioResamplerConfig
	autotune      *autotune.Registry
	clockCorr     *ClockCorrection
	cryptoSink    cryptocap.Sink
	keyResolver   KeyResolver
	// voiceDiagOn gates the per-call voice diagnostic record (issue
	// #1438); voiceDiags keeps the finished records for the API, and diags
	// holds the running ones by device serial (guarded by mu) so a call's
	// boundary tracker can find its own.
	voiceDiagOn atomic.Bool
	voiceDiags  voiceDiagStore
	diags       map[string]*callDiag
	// iqWatch follows the voice calls that received no IQ at all, per SDR
	// (voice_iq_watch.go). Its own lock; the zero value is ready.
	iqWatch voiceIQWatch
	sdrPPM  func(serial string) (int, bool)
	// sdrDriver names an SDR's driver for the clock-error warning, and
	// clock keeps each SDR's recent carrier measurements (clock_error.go).
	sdrDriver func(serial string) string
	clock     clockWatch
	// squelch is the optional conventional-scanner squelch feed for the
	// FM chain (issue #1090). Guarded by mu: the daemon sets it after
	// construction (SetSquelchState) and each chain reads it once at
	// start.
	squelch SquelchState

	// drainCoord, when the sink supports it (the recorder does), lets the
	// composer tell the recorder that a call's voice chain has fully drained
	// its buffered audio, so the recorder finalizes the recording only AFTER
	// the transmission-tail frames have been written. Cached once at New so the
	// hot teardown path does no type-assert. nil for sinks that don't support
	// coordination (test stubs, analog-only callers) — the recorder then
	// finalizes on CallEnd as before.
	drainCoord drainCoordinator

	sub       *events.Subscription
	runDone   chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	chains map[string]*chain
	// tetraDemuxes holds one shared voice demultiplexer per same-carrier TETRA
	// control carrier (keyed by sameCarrierSource.CarrierKey). It decodes the
	// carrier once and routes each burst to the single call that owns its AACH
	// usage marker, so concurrent same-carrier calls decode independently without
	// the per-call pre-anchor / hangtime-reuse cross-slot leaks. See tetra_voice.go.
	tetraDemuxes map[string]*tetraSlotDemux
}

// sameCarrierSource is the optional capability a voice IQ source implements when
// it is a shared same-carrier tap: several such taps on one control carrier
// deliver the same post-DDC stream, so they must share ONE TETRA voice demux
// rather than each running its own receiver. CarrierKey groups the taps that
// belong to the same physical carrier. Implemented by ccdecoder.CCVoiceSource.
type sameCarrierSource interface {
	CarrierKey() string
}

type chain struct {
	cancel context.CancelFunc
	done   chan struct{}
	// lost reports the IQ chunks this call's stream has lost so far (nil
	// when the source cannot say). Read once the chain has drained, so a
	// recording made across a hole is announced as partial (issue #1288).
	lost func() uint64
	// iqDebug is the call's voice_iq_debug capture (nil when off), so
	// publishCallSource can carry decoded radio IDs into its sidecar.
	iqDebug *voiceIQDebugWriter
	// diag is the call's voice diagnostic record (nil when off, issue
	// #1438), finished by handleEnd once the chain has drained.
	diag *callDiag
	// carrier is what the call's boundary tracker needs to put a measured
	// carrier offset in context: the grant frequency and the physical SDR.
	// reading is where the tracker leaves the chain's latest measurement,
	// read by handleEnd for the SDR clock-error warning.
	carrier callCarrier
	reading *carrierReading
	// iq counts the IQ samples the chain was handed (nil for a chain that
	// reads no stream of its own, such as a same-carrier TETRA owner).
	// handleEnd reads it for the no-IQ warning (voice_iq_watch.go).
	iq *iqSeen
}

// New validates options and constructs a Composer. The bus subscription
// is created at construction time so callers can publish events before
// Run starts without losing them.
func New(opts Options) (*Composer, error) {
	if opts.Bus == nil {
		return nil, errors.New("composer: events.Bus is required")
	}
	if opts.Devices == nil {
		return nil, errors.New("composer: Devices is required")
	}
	if opts.IQSampleRate == 0 {
		return nil, errors.New("composer: IQSampleRate is required")
	}
	if opts.PCMSampleRate == 0 {
		opts.PCMSampleRate = 8000
	}
	if opts.VoiceBandwidthHz == 0 {
		opts.VoiceBandwidthHz = 12_500
	}
	if opts.TouchInterval <= 0 {
		opts.TouchInterval = time.Second
	}
	if opts.VoiceHangtime <= 0 {
		opts.VoiceHangtime = 3500 * time.Millisecond
	}
	if opts.Equalizer.Enabled {
		if opts.Equalizer.Taps <= 0 {
			opts.Equalizer.Taps = 8
		}
		if opts.Equalizer.StepSize <= 0 {
			opts.Equalizer.StepSize = 1e-4
		}
	}
	if opts.DeEmphasis.Enabled && opts.DeEmphasis.TimeConstant <= 0 {
		opts.DeEmphasis.TimeConstant = filter.DeEmphasis75us
	}
	if opts.AudioLPF.Enabled {
		if opts.AudioLPF.CutoffHz == 0 {
			opts.AudioLPF.CutoffHz = 3_400
		}
		if opts.AudioLPF.Taps <= 0 {
			opts.AudioLPF.Taps = 81
		}
	}
	// AudioAGC defaults are applied inside dsp.NewAudioAGC, so the
	// composer doesn't need to materialize them here.
	if opts.AudioResampler.Enabled {
		if opts.AudioResampler.TapsPerBranch <= 0 {
			opts.AudioResampler.TapsPerBranch = 16
		}
		if opts.AudioResampler.Beta <= 0 {
			opts.AudioResampler.Beta = 8.6
		}
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	c := &Composer{
		bus:           opts.Bus,
		dev:           opts.Devices,
		sink:          opts.Sink,
		engine:        opts.Engine,
		log:           log,
		iqHz:          opts.IQSampleRate,
		voiceIQDebug:  opts.VoiceIQDebug,
		pcmHz:         opts.PCMSampleRate,
		bw:            opts.VoiceBandwidthHz,
		touchEvery:    opts.TouchInterval,
		hangtime:      opts.VoiceHangtime,
		splitTx:       opts.SplitPerTransmission,
		eqCfg:         opts.Equalizer,
		deemphCfg:     opts.DeEmphasis,
		lpfCfg:        opts.AudioLPF,
		hpfCfg:        opts.AudioHPF,
		fmChannelBWHz: opts.FMChannelBandwidthHz,
		trunkSqOff:    opts.TrunkSquelchOff,
		agcCfg:        opts.AudioAGC,
		resampCfg:     opts.AudioResampler,
		autotune:      opts.Autotune,
		clockCorr:     opts.ClockCorrection,
		cryptoSink:    opts.CryptoSink,
		keyResolver:   opts.KeyResolver,
		squelch:       opts.Squelch,
		chains:        make(map[string]*chain),
		tetraDemuxes:  make(map[string]*tetraSlotDemux),
		diags:         make(map[string]*callDiag),
		sdrPPM:        opts.SDRPPM,
		sdrDriver:     opts.SDRDriver,
		runDone:       make(chan struct{}),
	}
	c.voiceDiagOn.Store(opts.VoiceDiagnostics)
	// Enable drain coordination when the sink (the recorder) supports it: the
	// composer will signal NotifyDrainComplete once each call's chain has
	// drained, and the recorder defers finalize until that signal (or a safety
	// timeout) so the transmission tail is not dropped by the finalize race.
	if dc, ok := c.sink.(drainCoordinator); ok && dc != nil {
		c.drainCoord = dc
		dc.EnableDrainCoordination()
	}
	c.sub = opts.Bus.Subscribe()
	return c, nil
}

// SetSquelchState wires the conventional scanner's live squelch
// decision into the analog FM chain after construction (issue #1090) —
// the daemon builds the composer before the scanner, so it cannot pass
// the provider through Options. Each chain reads the provider once at
// start, so calls made before the chain's CallStart take effect;
// in the daemon both happen during single-threaded construction,
// before Run delivers any event. A nil provider (or one reporting
// ok=false for a serial) leaves the chain without a scanner decision:
// ungated, unless it is a trunked analog call with its own carrier
// squelch (fm_trunk_squelch.go).
func (c *Composer) SetSquelchState(sq SquelchState) {
	c.mu.Lock()
	c.squelch = sq
	c.mu.Unlock()
}

// Run drains CallStart / CallEnd events until ctx cancels, spawning /
// reaping per-call demod goroutines. Every active chain is cancelled
// on context cancel so Close drains cleanly.
func (c *Composer) Run(ctx context.Context) error {
	defer close(c.runDone)
	for {
		select {
		case <-ctx.Done():
			c.cancelAll()
			return ctx.Err()
		case ev, ok := <-c.sub.C:
			if !ok {
				c.cancelAll()
				return nil
			}
			switch ev.Kind {
			case events.KindCallStart:
				if cs, ok := ev.Payload.(trunking.CallStart); ok {
					c.handleStart(ctx, cs)
				}
			case events.KindCallEnd:
				if ce, ok := ev.Payload.(trunking.CallEnd); ok {
					c.handleEnd(ce)
				}
			case events.KindSiteUpdate:
				if su, ok := ev.Payload.(trunking.SiteUpdate); ok {
					c.p25IDs.Note(su)
				}
			}
		}
	}
}

// Close releases the bus subscription and waits for Run to drain. It
// also cancels every active chain. Idempotent.
func (c *Composer) Close() error {
	c.closeOnce.Do(func() {
		c.sub.Close()
		select {
		case <-c.runDone:
		case <-time.After(time.Second):
		}
		c.cancelAll()
	})
	return nil
}

// ActiveChains returns the device serials with running chains. Test
// helper; takes the lock so it's race-free.
func (c *Composer) ActiveChains() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.chains))
	for k := range c.chains {
		out = append(out, k)
	}
	return out
}

// voiceKind classifies a grant's protocol into the composer voice chain that
// decodes it. It is computed once per call in handleStart, replacing the fan of
// per-protocol booleans (isFM/isDMRVoice/…) that used to be recomputed for the
// bypass check, the same-carrier TETRA special-case, and the dispatch switch.
type voiceKind int

const (
	// voiceKindUnsupported has no composer voice chain yet (YSF, EDACS
	// ProVoice) — its voice bursts are not decoded into PCM here.
	voiceKindUnsupported voiceKind = iota
	// voiceKindFM is analog narrowband FM: conventional channels ("", fm,
	// fm-conv, analog) and the analog-trunk voice channels (Motorola/LTR/
	// MPT 1327, and EDACS unless it is digital ProVoice), which all decode
	// through runFMChain.
	voiceKindFM
	// voiceKindAM is analog AM (conventional "am-conv" channels, the VHF
	// air band, issue #1219): the same chain as FM with an envelope
	// detector in place of the discriminator (runFMChain's am flag).
	voiceKindAM
	voiceKindDMR      // dmr-tier1/2/3
	voiceKindP25P1    // p25
	voiceKindP25P2    // p25-phase2
	voiceKindTETRA    // tetra
	voiceKindTETRADMO // tetra-dmo (Direct Mode)
	voiceKindNXDN     // nxdn
	voiceKindDPMR     // dpmr (Mode 3) — experimental, unverified on air
	voiceKindDSTAR    // dstar — experimental, unverified on air
	voiceKindYSF      // ysf — V/D mode 2 only, experimental, unverified on air (#1261)
)

// classifyVoiceKind maps a grant to its voiceKind. Digital protocols are matched
// first; everything analog (incl. the analog-trunk protocols, and EDACS when it
// is not ProVoice) is voiceKindFM; anything else is voiceKindUnsupported.
func classifyVoiceKind(cs trunking.CallStart) voiceKind {
	switch cs.Grant.Protocol {
	case "dmr-tier1", "dmr-tier2", "dmr-tier3":
		return voiceKindDMR
	case "p25":
		return voiceKindP25P1
	case "p25-phase2":
		return voiceKindP25P2
	case "tetra":
		return voiceKindTETRA
	case "tetra-dmo":
		return voiceKindTETRADMO
	case "nxdn", "nxdn48":
		return voiceKindNXDN
	case "dpmr":
		return voiceKindDPMR
	case "dstar":
		return voiceKindDSTAR
	case "ysf":
		return voiceKindYSF
	case "am-conv":
		return voiceKindAM
	}
	proto := cs.Grant.Protocol
	if proto == "" || proto == "fm" || proto == "fm-conv" || proto == "analog" || analogTrunkGrant(cs.Grant) {
		return voiceKindFM
	}
	return voiceKindUnsupported
}

// analogTrunkGrant reports whether g is a trunked call whose voice channel is
// analog FM: the control channel starts the call and the FM chain records it,
// with no scanner squelch in front (see fm_trunk_squelch.go).
func analogTrunkGrant(g trunking.Grant) bool {
	switch g.Protocol {
	case "motorola", "ltr", "mpt1327":
		return true
	case "edacs":
		return !g.ProVoice
	}
	return false
}

// voiceGateTalkgroup is the talkgroup a digital voice chain gates its audio
// on: the grant's GroupID for a trunked call, 0 (gating off) for a
// conventional scan-list channel, whose GroupID is a synthetic channel ID
// that no on-air link control ever carries — gating on it would drop every
// frame of a P25 conventional call as a foreign talkgroup (issue #1239), and
// would route no DMR timeslot at all (issue #1261).
func voiceGateTalkgroup(g trunking.Grant) uint32 {
	if g.Conventional {
		return 0
	}
	return g.GroupID
}

func (c *Composer) handleStart(parent context.Context, cs trunking.CallStart) {
	proto := cs.Grant.Protocol
	kind := classifyVoiceKind(cs)
	if kind == voiceKindUnsupported {
		c.log.Info("composer: digital protocol not yet decoded; chain bypassed",
			"device", cs.DeviceSerial, "protocol", proto,
			"group", cs.Grant.GroupID)
		return
	}
	src := c.dev.FindBySerial(cs.DeviceSerial)
	if src == nil {
		c.log.Warn("composer: no device for serial", "serial", cs.DeviceSerial)
		return
	}
	c.mu.Lock()
	if existing := c.chains[cs.DeviceSerial]; existing != nil {
		// Engine should have ended the prior call first; defensive.
		existing.cancel()
		<-existing.done
		delete(c.chains, cs.DeviceSerial)
		// No CallEnd will finish the replaced call's record.
		delete(c.diags, cs.DeviceSerial)
	}
	c.mu.Unlock()

	// Same-carrier TETRA: route through the shared per-carrier voice demux instead
	// of opening a per-call IQ subscription + receiver. One demux decodes the
	// carrier and delivers each burst only to the call that currently owns that
	// burst's AACH usage marker, eliminating the per-call pre-anchor accept-all and
	// hangtime marker-reuse leaks. Non-same-carrier TETRA (a dedicated retuned voice
	// SDR — one call per tap) and every other protocol fall through to the per-call
	// StreamIQ path below.
	if kind == voiceKindTETRA {
		if scs, ok := src.(sameCarrierSource); ok {
			if key := scs.CarrierKey(); key != "" {
				c.followTETRASameCarrier(parent, src, key, cs)
				return
			}
		}
	}

	chainCtx, cancel := context.WithCancel(parent)
	iqCh, lost, err := streamWithLoss(chainCtx, src, cs.DeviceSerial)
	if err != nil {
		cancel()
		c.log.Warn("composer: StreamIQ failed", "serial", cs.DeviceSerial, "err", err)
		return
	}
	// Per-source rate lets a virtual voice tuner (wideband-derived,
	// emits 48 kHz IQ) coexist with physical SDRs (daemon-wide
	// rate, typically 2.4 MS/s) in the same composer — the chain
	// resolves its decimator off this value instead of a fixed
	// daemon-wide constant. Sources that don't yet know their
	// rate (return 0) fall back to the daemon-wide setting.
	rateHz := src.SampleRateHz()
	if rateHz == 0 {
		rateHz = c.iqHz
	}
	// Prefer the source's exact (fractional) rate when it exposes one, so
	// the digital voice chains clock their symbol-recovery loop at the true
	// rate rather than a rounded nominal — a nominal-rate clock drifts and
	// slips, which the listener hears as spikes/glitches (issue #550 parity
	// for the voice path). Physical SDRs don't implement this and fall back
	// to the exact integer rate above.
	rateHzF := float64(rateHz)
	if exact, ok := src.(exactRateSource); ok {
		if r := exact.SampleRateExactHz(); r > 0 {
			rateHzF = r
		}
	}
	// Diagnostic-container voice capture: tee the exact IQ stream this
	// call's chain will decode into a per-call file (voice_iq_debug.go).
	// Lossless toward the chain; disk side is best-effort.
	var iqDebug *voiceIQDebugWriter
	if c.voiceIQDebug.Enabled {
		iqCh, iqDebug = c.teeVoiceIQ(chainCtx, iqCh, cs, rateHzF)
	}
	ch := &chain{cancel: cancel, done: make(chan struct{}), iqDebug: iqDebug, lost: lost,
		carrier: c.callCarrierFor(cs, src), reading: &carrierReading{}, iq: new(iqSeen)}
	// Opened before the chain starts so its boundary tracker finds it.
	ch.diag = c.startCallDiag(cs, src, rateHzF, false, ch.carrier)
	if lt, ok := c.sink.(iqLossTrackerSink); ok && lost != nil {
		lt.TrackIQLoss(cs.DeviceSerial, cs.Grant.CallID, lost)
	}
	c.mu.Lock()
	c.chains[cs.DeviceSerial] = ch
	c.mu.Unlock()

	switch kind {
	case voiceKindDMR:
		if cs.Grant.Encrypted {
			// Surface encryption clearly. The traffic channel's Privacy
			// Indicator header names the algorithm and key; a configured
			// encryption_keys entry for that key ID descrambles in-process
			// (dmr_ep.go), otherwise the .raw sidecar holds encrypted AMBE+2
			// frames and the WAV is unintelligible (docs/dmr-encryption.md).
			c.log.Info("composer: DMR voice call is encrypted; decrypting in-process if a configured key matches the PI header's key id, else the .raw sidecar holds encrypted AMBE+2 frames",
				"device", cs.DeviceSerial, "system", cs.Grant.System,
				"group", cs.Grant.GroupID, "keys_configured", c.keyResolver != nil)
		}
		go c.runDMRVoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, iqCh, rateHzF, cs.Grant.GroupID, cs.Grant.DMRInterleavedVoice, cs.Grant.Encrypted, cs.Grant.Conventional, ch.done)
	case voiceKindP25P2:
		macCfg := p25p2.MACDecodeConfig{
			Trellis:      p25p2.TrellisMode(cs.Grant.P25Phase2Decode.Trellis),
			RS:           p25p2.RSMode(cs.Grant.P25Phase2Decode.RS),
			Interleave:   p25p2.InterleaveMode(cs.Grant.P25Phase2Decode.Interleave),
			Scrambler:    p25p2.ScramblerMode(cs.Grant.P25Phase2Decode.Scrambler),
			Seed:         cs.Grant.P25Phase2Decode.Seed,
			SoftDecision: cs.Grant.P25Phase2Decode.SoftDecision,
			Equalizer:    cs.Grant.P25Phase2Decode.Equalizer,
			DCBlock:      cs.Grant.P25Phase2Decode.DCBlock,
		}
		go c.runP25Phase2VoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, macCfg, cs.Grant.Timeslot, cs.Grant.NAC, iqCh, rateHzF, ch.done)
	case voiceKindP25P1:
		go c.runP25Phase1VoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, iqCh, rateHzF, cs.Grant.P25Phase1DemodMode, voiceGateTalkgroup(cs.Grant), cs.Grant.CallID, cs.Grant.PatchedGroups, ch.done)
	case voiceKindTETRA:
		go c.runTETRAVoiceChain(chainCtx, cs.DeviceSerial, iqCh, rateHzF, cs.Grant.GroupID, cs.Grant.Timeslot, cs.Grant.TETRAColourExt, cs.Grant.TETRAUsageMarker, cs.Grant.TETRATrafficLMS, ch.done)
	case voiceKindTETRADMO:
		var liveColour func() (uint32, bool)
		if dcs, ok := src.(dmoColourSource); ok {
			liveColour = dcs.TETRADMOColour
		}
		go c.runTETRADMOVoiceChain(chainCtx, cs.DeviceSerial, iqCh, rateHzF, cs.Grant.TETRAColourExt, liveColour, ch.done)
	case voiceKindNXDN:
		go c.runNXDNVoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, cs.Grant.FrequencyHz, iqCh, rateHzF, nxdnSymbolRate(cs.Grant.Protocol), cs.Grant.GroupID, ch.done)
	case voiceKindDPMR:
		go c.runDPMRVoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, iqCh, rateHzF, cs.Grant.GroupID, ch.done)
	case voiceKindDSTAR:
		go c.runDStarVoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, iqCh, rateHzF, cs.Grant.GroupID, ch.done)
	case voiceKindYSF:
		go c.runYSFVoiceChain(chainCtx, cs.DeviceSerial, cs.Grant.System, iqCh, rateHzF, cs.Grant.GroupID, ch.done)
	case voiceKindAM:
		go c.runFMChain(chainCtx, cs.DeviceSerial, iqCh, uint32(math.Round(rateHzF)), true, false, cs.Grant.AudioGainDB, ch.done)
	default:
		// Analog FM has no symbol clock to drift, so the rounded integer
		// rate is fine; keep its uint32 signature unchanged.
		go c.runFMChain(chainCtx, cs.DeviceSerial, iqCh, uint32(math.Round(rateHzF)), false, analogTrunkGrant(cs.Grant), cs.Grant.AudioGainDB, ch.done)
	}
}

func (c *Composer) handleEnd(ce trunking.CallEnd) {
	c.mu.Lock()
	ch := c.chains[ce.DeviceSerial]
	delete(c.chains, ce.DeviceSerial)
	c.mu.Unlock()
	if ch != nil {
		ch.cancel()
		// Block until the chain goroutine has fully drained and written every
		// tail frame (drainTETRAIQ / the same-carrier owner worker for TETRA,
		// the in-line teardown for DMR/P25/FM). Only after this returns are all
		// of the call's frames guaranteed written to the recorder.
		<-ch.done
		// Report the call's IQ loss BEFORE the drain signal, which is what
		// lets the recorder finalize: the count has to be on the session by
		// then to reach the call.complete event and the sidecar.
		// A tracking sink reads the loss itself at each file boundary.
		if _, tracks := c.sink.(iqLossTrackerSink); !tracks && ch.lost != nil {
			if n := ch.lost(); n > 0 {
				if ls, ok := c.sink.(iqLossSink); ok {
					ls.NotifyIQLoss(ce.DeviceSerial, ce.Grant.CallID, n)
				}
			}
		}
		// The chain has drained, so its last carrier measurement is final:
		// one more call for the SDR's clock-error verdict. A scan-list
		// call has no voice-pool call id and may be one handheld.
		measured := ch.reading.values()
		if measured.have {
			c.noteCallClock(ch.carrier, measured, ce.Grant.CallID != 0)
		}
		c.finishCallDiag(ch.diag, ce, ch.lost, measured)
		if ch.iq != nil {
			c.noteVoiceIQ(ch, ce, ch.iq.Load())
		}
	}
	// Tell the recorder the drain is complete so it can finalize the recording.
	// Fired for EVERY CallEnd — including calls with no chain — so a
	// drain-coordinated recorder never blocks waiting for a signal that will
	// not come. Ordering (this vs the recorder's own CallEnd handling) is
	// arbitrary; the recorder finalizes once both have arrived.
	if c.drainCoord != nil {
		// Name the call when the recorder can use it: after a re-key on the
		// same serial this drain may be the previous call's, arriving with
		// the next over's session already open, and the recorder must not
		// take it as that session's.
		if dc, ok := c.drainCoord.(interface{ NotifyDrainCompleteForCall(string, uint64) }); ok {
			dc.NotifyDrainCompleteForCall(ce.DeviceSerial, ce.Grant.CallID)
		} else {
			c.drainCoord.NotifyDrainComplete(ce.DeviceSerial)
		}
	}
}

func (c *Composer) cancelAll() {
	c.mu.Lock()
	chains := c.chains
	c.chains = make(map[string]*chain)
	c.diags = make(map[string]*callDiag)
	demuxes := c.tetraDemuxes
	c.tetraDemuxes = make(map[string]*tetraSlotDemux)
	c.mu.Unlock()
	// Cancel the per-call chains first so their owners unregister from the
	// demuxes, then tear the demuxes down.
	for _, ch := range chains {
		ch.cancel()
		<-ch.done
	}
	for _, d := range demuxes {
		d.cancel()
		<-d.done
	}
}

// followTETRASameCarrier binds one same-carrier TETRA call to the carrier's
// shared voice demux: it ensures the demux exists, then spawns a thin chain
// goroutine that registers this call as the owner of its granted AACH usage
// marker and unregisters on call end. The chain does no IQ work of its own — the
// demux delivers its marker's decoded speech frames.
func (c *Composer) followTETRASameCarrier(parent context.Context, src IQSource, key string, cs trunking.CallStart) {
	d := c.ensureTETRADemux(parent, key, src, cs.DeviceSerial, cs.Grant.TETRAColourExt, cs.Grant.TETRATrafficLMS)
	if d == nil {
		c.log.Warn("composer: could not start TETRA voice demux", "serial", cs.DeviceSerial, "key", key)
		return
	}
	chainCtx, cancel := context.WithCancel(parent)
	ch := &chain{cancel: cancel, done: make(chan struct{}), carrier: c.callCarrierFor(cs, src), reading: &carrierReading{}}
	// The call's IQ is the carrier's shared stream: its record meters that
	// stream for as long as the call lasts.
	ch.diag = c.startCallDiag(cs, src, sourceRateHz(src, c.iqHz), true, ch.carrier)
	// The call has no stream of its own, so its IQ loss is the shared demux
	// stream's loss since the call began (issue #1363).
	if demuxLost := d.lost; demuxLost != nil {
		base := demuxLost()
		ch.lost = func() uint64 { return demuxLost() - base }
		if lt, ok := c.sink.(iqLossTrackerSink); ok {
			lt.TrackIQLoss(cs.DeviceSerial, cs.Grant.CallID, ch.lost)
		}
	}
	c.mu.Lock()
	c.chains[cs.DeviceSerial] = ch
	c.mu.Unlock()
	go c.runTETRASameCarrierChain(chainCtx, d, cs.DeviceSerial, cs.Grant.GroupID, cs.Grant.Timeslot, cs.Grant.TETRAUsageMarker, ch.done)
}

// sourceRateHz is the rate src delivers, exact when it can say, else its
// integer rate, else the daemon-wide rate.
func sourceRateHz(src IQSource, fallback uint32) float64 {
	if exact, ok := src.(exactRateSource); ok {
		if r := exact.SampleRateExactHz(); r > 0 {
			return r
		}
	}
	if r := src.SampleRateHz(); r != 0 {
		return float64(r)
	}
	return float64(fallback)
}

// ensureTETRADemux returns the shared voice demux for a control carrier, creating
// and starting it on first use. The demux lives for the composer's lifetime (its
// SB anchor + AACH state stay warm across calls, so a new call never re-anchors
// from scratch) until Close/cancelAll or the control decoder's IQ stream closes.
// Only ever called from the single Run goroutine, so the create is race-free.
func (c *Composer) ensureTETRADemux(parent context.Context, key string, src IQSource, serial string, colourExt uint32, trafficLMS bool) *tetraSlotDemux {
	c.mu.Lock()
	if d := c.tetraDemuxes[key]; d != nil {
		c.mu.Unlock()
		return d
	}
	d := &tetraSlotDemux{
		c:          c,
		key:        key,
		colour:     colourExt,
		trafficLMS: trafficLMS,
		owners:     make(map[uint8]*tetraSlotOwner),
		done:       make(chan struct{}),
	}
	c.tetraDemuxes[key] = d
	c.mu.Unlock()

	demuxCtx, cancel := context.WithCancel(parent)
	d.cancel = cancel
	// Opened with a loss reader (issue #1363): a chunk the shared stream
	// loses is missing for every call on the carrier at that moment, so each
	// call charges its recording with the loss during its own span.
	iqCh, lost, err := streamWithLoss(demuxCtx, src, serial)
	d.lost = lost
	if err != nil {
		cancel()
		c.mu.Lock()
		delete(c.tetraDemuxes, key)
		c.mu.Unlock()
		close(d.done)
		c.log.Warn("composer: TETRA voice demux StreamIQ failed", "key", key, "err", err)
		return nil
	}
	rateHzF := float64(src.SampleRateHz())
	if rateHzF == 0 {
		rateHzF = float64(c.iqHz)
	}
	if exact, ok := src.(exactRateSource); ok {
		if r := exact.SampleRateExactHz(); r > 0 {
			rateHzF = r
		}
	}
	go d.run(demuxCtx, iqCh, rateHzF)
	return d
}

// removeTETRADemux drops a demux from the registry once its IQ stream has ended
// (self-called from the demux goroutine), so the next same-carrier grant builds a
// fresh one (e.g. after a control-SDR reacquire swaps the decoder).
func (c *Composer) removeTETRADemux(key string, d *tetraSlotDemux) {
	c.mu.Lock()
	if c.tetraDemuxes[key] == d {
		delete(c.tetraDemuxes, key)
	}
	c.mu.Unlock()
}

// runFMChain consumes IQ for one call. The chain is intentionally
// straightforward: LPF the IQ to voice bandwidth, naive-decimate to
// roughly 48 kHz, quadrature-FM-demod, naive-decimate again to the
// recorder's PCM rate, and convert to int16. A higher-fidelity version
// (proper polyphase resamplers, de-emphasis, post-demod LPF) is a
// follow-up; this is honest passthrough quality good enough to verify
// the wiring end-to-end and to land the operator-visible plumbing.
// newFMChannelFilter builds the optional analog-FM channel-select filter — a
// DC-centred complex low-pass, run at the intermediate rate (intermediateHzf,
// ~48 kHz), that band-limits the IQ to ±half of fm_channel_bandwidth_hz before
// the FM discriminator (issue #1184). It returns nil when the knob is unset, so
// the legacy FM chain is byte-for-byte unchanged.
//
// It is deliberately a SECOND filter at the intermediate rate rather than a
// narrower front-end (decimating) FIR: the front end runs at the SDR rate
// (~2.4 MS/s) where an 81-tap FIR has a ~100 kHz transition band, far too wide
// to separate a 12.5 kHz NFM channel from its neighbour. At 48 kHz the same
// short FIR IS sharp (transition ≈ 2–3 kHz), so this is where a selectable
// "bandwidth" (the control SDR#/SDR++ expose) can actually reject the
// adjacent-channel FM energy and out-of-channel noise a wide filter passes —
// the Kenwood NFM hiss/tone in issue #1184. The complex FIR uses real,
// symmetric taps, so its passband is centred on DC (the tuned carrier).
func (c *Composer) newFMChannelFilter(intermediateHzf float64) *filter.FIR {
	if c.fmChannelBWHz == 0 {
		return nil
	}
	fc := (float64(c.fmChannelBWHz) / 2) / intermediateHzf
	if fc > 0.45 {
		fc = 0.45 // keep below Nyquist even at the widest configured channel
	}
	return filter.NewFIR(filter.LowpassKaiser(81, fc, 8.6))
}

// runFMChain is the analog voice chain. am selects AM (issue #1219): a fixed
// ±amChannelCutoffHz channel filter, the carrier-referenced envelope detector
// (demod.AM) instead of the FM discriminator, a fixed amAudioCutoffHz audio
// low-pass, and no FM-only stages — no de-emphasis (AM is not pre-emphasised)
// and no CMA equalizer (its constant-modulus target is wrong for AM, whose
// envelope IS the audio). Everything else — decimation, the tone high-pass,
// AGC, resampling, squelch-tail mute, PCM delivery — is shared.
//
// audioGainDB is the call's Grant.AudioGainDB (a conventional channel's
// audio_gain_db, #1239), applied to the demodulated audio just before PCM
// conversion so the recording, live stream and tone-out all hear it.
//
// trunked marks a trunked analog voice call (analogTrunkGrant). No scanner
// squelches it, so the chain runs its own carrier squelch and writes, and
// counts as voice, only what a carrier covers (fm_trunk_squelch.go, #1408).
func (c *Composer) runFMChain(ctx context.Context, serial string, iqCh <-chan []complex64, iqHz uint32, am, trunked bool, audioGainDB float64, done chan<- struct{}) {
	defer close(done)
	defer gtlog.Recover(c.log, "voice-chain-fm:"+serial, nil)

	// Shared boundary controller: Touch heartbeat + hangtime end-of-call,
	// uniform with the digital chains. Analog FM has no in-band talkgroup
	// (grantTG 0 → gating disabled). A scan-list call emits PCM
	// continuously, so the scanner's own hangtime bounds it and the tracker
	// only keeps the engine's LastHeardAt fresh; a carrier-squelched trunked
	// call counts as voice only while its carrier is up, so the tracker's
	// hangtime ends it once the carrier is gone.
	bt := c.newBoundaryTracker(serial, 0, nil)
	go bt.run(ctx)

	// Carrier squelch for a trunked analog call. nil leaves the chain
	// ungated: not a trunked call, switched off (recordings.fm_trunk_squelch:
	// false), or a rate too low for the measurement.
	var carrierSq *conventional.CarrierSquelch
	var gated *gatedPCM
	if trunked && !am && !c.trunkSqOff {
		if carrierSq = conventional.NewCarrierSquelch(float64(iqHz)); carrierSq != nil {
			gated = newGatedPCM(c.pcmHz)
		}
	}
	var carrierChunks, chunks, carrierOpens uint64
	// peakQuietingDb is the squelch's best reading of the call (0 dB on
	// noise, 3 where it opens) and peakLevelDbFS the channel power with it:
	// what tells "nothing was there" from "something too weak to open on".
	peakQuietingDb, peakLevelDbFS := math.Inf(-1), math.Inf(-1)
	started := time.Now()
	if carrierSq != nil {
		defer func() {
			// One line a call that never had a carrier: it wrote no audio,
			// so no recording says what happened. Otherwise DEBUG.
			lvl, msg := slog.LevelDebug, "composer: analog trunked call carrier squelch"
			if carrierOpens == 0 && time.Since(started) > time.Second {
				lvl, msg = slog.LevelInfo, "composer: no carrier on the analog voice channel for the whole call, nothing recorded (the grant outlived the transmission, or the voice SDR is off the channel; recordings.fm_trunk_squelch: false records the channel regardless)"
			}
			pct := 0.0
			if chunks > 0 {
				pct = math.Round(1000*float64(carrierChunks)/float64(chunks)) / 10
			}
			attrs := []any{"device", serial, "carrier_pct", pct, "carrier_opens", carrierOpens,
				"seconds", math.Round(time.Since(started).Seconds()*10) / 10}
			if !math.IsInf(peakQuietingDb, -1) {
				attrs = append(attrs, "peak_quieting_db", math.Round(peakQuietingDb*10)/10,
					"level_dbfs", math.Round(peakLevelDbFS*10)/10)
			}
			c.log.Log(ctx, lvl, msg, attrs...)
			bt.recordDecode(attrs)
		}()
	}

	// The PCM conversion clamps at full scale, so a boost that overshoots
	// saturates rather than wrapping.
	audioGain := float32(1)
	if audioGainDB != 0 {
		audioGain = float32(math.Pow(10, audioGainDB/20))
	}

	// Front-end decimator: an 81-tap anti-alias FIR that convolves ONLY at
	// the output positions, replacing the old full-rate FIR + every-Nth-
	// sample decimation that filtered every input sample and discarded most
	// of the result (~194M MACs/sec at 2.4 MS/s). Same filter and same kept
	// samples, so the demodulated audio is byte-for-byte unchanged. Unlike
	// the digital chains, FM band-limits even when not decimating, so
	// filterAtUnity is true.
	const intermediateHz = 48_000
	fe := newDecimatingFIR(float64(iqHz), intermediateHz, float64(c.bw), true)

	// Second-stage decimation to PCM. Still naive; resampling-quality audio
	// lands with the opt-in polyphase resampler below.
	decim2 := intermediateHz / int(c.pcmHz)
	if decim2 < 1 {
		decim2 = 1
	}

	fm := demod.NewFM()
	var amDet *demod.AM
	if am {
		amDet = demod.NewAM(fe.OutRateHz())
	}

	// Optional CMA blind equalizer for simulcast-distortion mitigation.
	// Sits between the front-end LPF (decimated) and the FM demod so it
	// operates at the intermediate rate (~48 kHz) rather than 2.4 MS/s.
	// R^2 = 1 because FM has unit-magnitude carrier on air.
	var eq *equalizer.CMA
	if c.eqCfg.Enabled && !am {
		eq = equalizer.NewCMA(c.eqCfg.Taps, c.eqCfg.StepSize, 1.0)
	}

	// Optional post-demod de-emphasis. The transmitter pre-emphasized
	// treble for SNR; without the matching low-pass the recording
	// sounds harsh. Filter runs on the real audio at the intermediate
	// rate (~48 kHz) before the second naive decimation to PCM.
	intermediateHzf := fe.OutRateHz()

	// Optional front-end channel-select filter (recordings.fm_channel_bandwidth_hz,
	// issue #1184). Runs at the intermediate rate, right after the decimator and
	// before the equalizer/discriminator, to band-limit the IQ to the configured
	// NFM channel. nil (the default) leaves the chain byte-for-byte unchanged.
	chanFilter := c.newFMChannelFilter(intermediateHzf)
	var amAudioLPF *filter.RealFIR
	var amAFC *amCarrierAFC
	if am {
		// Centre the channel filter on the carrier, not the tuned
		// frequency (am_afc.go): a few kHz of ppm / tuning error otherwise
		// cuts the far sideband.
		amAFC = newAMCarrierAFC(intermediateHzf)
		defer func() {
			if off, ok := amAFC.OffsetHz(); ok && math.Abs(off) >= amAFCReportHz {
				c.log.Info("composer: AM carrier found off the tuned frequency; tracked and recentred, but set the channel's frequency_hz (or sdr.ppm) closer to it",
					"device", serial, "carrier_offset_hz", int(math.Round(off)))
			}
		}()
		chanFilter = newAMChannelFilter(intermediateHzf)
		amAudioLPF = filter.NewRealFIR(filter.LowpassKaiser(127, amAudioCutoffHz/intermediateHzf, 8.6))
	}
	var chanScratch []complex64

	var deemph *filter.DeEmphasis
	if c.deemphCfg.Enabled && !am {
		deemph = filter.NewDeEmphasis(c.deemphCfg.TimeConstant, intermediateHzf)
	}

	// Optional post-demod audio high-pass. A residual carrier-frequency
	// offset becomes a constant DC bias out of the FM discriminator, and
	// the sub-audible CTCSS/DCS squelch tones (67–250 Hz) ride under the
	// voice as a low hum; a ~300 Hz high-pass strips both, the same stage
	// rtl_tcp / SDR# / openwebrx apply. It runs first, before de-emphasis,
	// so the DC never reaches the de-emphasis integrator or the AGC — and
	// because de-emphasis boosts the low end, without this the tone/DC is
	// louder, not softer (issue #1184). Two cascaded Butterworth sections
	// (4th order, ~24 dB/oct) give real rejection of a CTCSS tone that
	// sits just under the corner (241.8 Hz is a standard tone); a single
	// 2nd-order section only trims it ~6 dB.
	var audioHP []*filter.Biquad
	if c.hpfCfg.Enabled && c.hpfCfg.CutoffHz > 0 {
		audioHP = []*filter.Biquad{
			filter.NewHighPass(intermediateHzf, float64(c.hpfCfg.CutoffHz)),
			filter.NewHighPass(intermediateHzf, float64(c.hpfCfg.CutoffHz)),
		}
	}

	// Optional post-demod audio LPF. Two jobs: band-limit voice to
	// ~3.4 kHz (telephony grade, kills hiss + sub-carriers like the
	// 19 kHz pilot tone on broadcast FM if any leaks through) and
	// act as the anti-aliasing filter for the decimation that
	// follows. Cutoff is normalized against the intermediate rate.
	var audioLPF *filter.RealFIR
	if c.lpfCfg.Enabled {
		fc := float64(c.lpfCfg.CutoffHz) / intermediateHzf
		if fc >= 0.5 {
			fc = 0.45
		}
		audioLPF = filter.NewRealFIR(filter.LowpassKaiser(c.lpfCfg.Taps, fc, 8.6))
	}

	// Optional audio AGC. Sits after the LPF so the envelope
	// follower sees a clean band-limited signal — pre-emphasis is
	// already undone, hiss + sub-carriers already trimmed — which
	// keeps the level estimate stable and prevents the AGC from
	// chasing high-frequency garbage. Operates at the intermediate
	// rate so attack/release time constants line up with what the
	// caller configured.
	var agc *dsp.AudioAGC
	if c.agcCfg.Enabled {
		agc = dsp.NewAudioAGC(dsp.AudioAGCConfig{
			Reference:  c.agcCfg.Reference,
			Attack:     c.agcCfg.Attack,
			Release:    c.agcCfg.Release,
			MaxGain:    c.agcCfg.MaxGain,
			SampleRate: intermediateHzf,
		})
	}

	// Optional polyphase audio resampler. Replaces the naive
	// decimateAndConvert audio decimation with an L/M polyphase
	// resampler whose prototype filter doubles as the anti-aliasing
	// LPF. L and M come from the intermediate-rate / PCM-rate ratio
	// the chain already computed (decim2 = M with L = 1 for the
	// integer-multiple case), so callers only opt in.
	var resamp *dsp.RealResampler
	if c.resampCfg.Enabled {
		resamp = dsp.NewRealResampler(1, decim2, c.resampCfg.TapsPerBranch, c.resampCfg.Beta)
	}

	touchTicker := time.NewTicker(c.touchEvery)
	defer touchTicker.Stop()
	// pcmWrites counts PCM batches successfully handed to the sink —
	// i.e. real audio delivery. The touch ticker (below) only refreshes
	// the engine's LastHeardAt when this counter has advanced since
	// the previous tick. Without this gate a stalled IQ source still
	// kept the call alive forever via an unconditional 1 s heartbeat
	// (issue #356).
	var pcmWrites atomic.Uint64

	// lastSample tracks the most recent PCM sample written so we
	// can ramp it down to zero when the chain ends. Without this
	// the audio sink hears an abrupt cut from carrier-active audio
	// to silence — a 'click' that's the analog-scanner equivalent
	// of a squelch tail. A 10 ms linear fade-out covers most call
	// ends inaudibly.
	var lastSample int16
	emitTail := func() {
		if c.sink == nil {
			return
		}
		// 10 ms at the PCM rate; integer division is fine here
		// because the cadence is forgiving.
		n := int(c.pcmHz / 100)
		if n < 8 {
			n = 8
		}
		tail := make([]int16, n)
		startF := float32(lastSample)
		for i := range n {
			ramp := 1.0 - float32(i)/float32(n)
			tail[i] = int16(startF * ramp)
		}
		_ = c.sink.WritePCM(serial, tail)
	}

	// Reusable equalizer scratch — the equalized slice is fully consumed by
	// fm.Process within the same iteration, so a single grow-and-reslice
	// buffer per chain avoids a per-chunk allocation for the whole call
	// (issue #492 footprint reduction).
	var eqScratch []complex64

	// Squelch-tail gate (issue #1090). While the conventional scanner
	// reports the channel squelch-closed (hangtime countdown running,
	// only receiver noise on the air), the chain keeps running — the
	// decimators/filters stay warm and the PCM timeline stays continuous
	// for the recorder and live stream — but the audio AGC is frozen
	// (adapting on demodulated noise is what rode the gain up to the
	// loud audible tail) and the written PCM is replaced by a short
	// fade-out into silence. muteFade/muteStep carry the fade across
	// chunk boundaries: PCM chunks here are ~a dozen samples, well
	// under the ~10 ms ramp.
	c.mu.Lock()
	squelch := c.squelch
	c.mu.Unlock()
	var muteFade, muteStep float32
	squelchWasOpen := true
	carrierWasOpen := false

	for {
		select {
		case <-ctx.Done():
			emitTail()
			return
		case <-touchTicker.C:
			// Touch + hangtime end-of-call handled by the shared boundary
			// tracker (bt.run).
		case iq, ok := <-iqCh:
			if !ok {
				emitTail()
				return
			}
			squelchOpen := true
			scannerDecides := false
			if squelch != nil {
				if open, ok := squelch.SquelchOpen(serial); ok {
					squelchOpen = open
					scannerDecides = true
				}
			}
			// A trunked call has no scanner decision; its own carrier
			// squelch gates it. Closed until the first measurement.
			carrierGated := carrierSq != nil && !scannerDecides
			if carrierGated {
				open, ok := carrierSq.Process(iq)
				open = open && ok
				chunks++
				if open {
					carrierChunks++
					if !carrierWasOpen {
						carrierOpens++
					}
				}
				carrierWasOpen = open
				squelchOpen = open
				if q, ok := carrierSq.QuietingDb(); ok && q > peakQuietingDb {
					peakQuietingDb, peakLevelDbFS = q, carrierSq.LevelDbFS()
				}
			}
			bt.observe(iq)
			decimated := fe.Process(nil, iq)
			if amAFC != nil {
				decimated = amAFC.Process(decimated, decimated)
			}
			if chanFilter != nil {
				// Band-limit to the configured NFM channel before the
				// discriminator. Reuses chanScratch across chunks so the
				// per-call allocation cost stays flat.
				chanScratch = chanFilter.Process(chanScratch[:0], decimated)
				decimated = chanScratch
			}
			if eq != nil {
				if cap(eqScratch) < len(decimated) {
					eqScratch = make([]complex64, len(decimated))
				}
				eqScratch = eqScratch[:len(decimated)]
				for i, x := range decimated {
					y, _ := eq.Process(x)
					eqScratch[i] = y
				}
				decimated = eqScratch
			}
			var audio []float32
			if amDet != nil {
				audio = amDet.Process(nil, decimated)
				audio = amAudioLPF.Process(audio, audio)
				for i := range audio {
					audio[i] *= amAudioScale
				}
			} else {
				audio = fm.Process(nil, decimated)
			}
			for _, hp := range audioHP {
				hp.ProcessFloat32(audio)
			}
			if deemph != nil {
				audio = deemph.Process(audio, audio)
			}
			if audioLPF != nil {
				audio = audioLPF.Process(audio, audio)
			}
			// Freeze the AGC while squelch-closed: its output is about
			// to be muted anyway, and letting the envelope follower
			// adapt on demodulated noise poisons the level estimate for
			// the next over inside the hangtime window.
			if agc != nil && squelchOpen {
				audio = agc.Process(audio, audio)
			}
			if audioGain != 1 {
				for i := range audio {
					audio[i] *= audioGain
				}
			}
			var pcm []int16
			if resamp != nil {
				// Polyphase rate-conversion already emits at the
				// PCM rate; convert in place without further
				// decimation.
				pcm = convertToPCM(resamp.Process(nil, audio))
			} else {
				pcm = decimateAndConvert(audio, decim2)
			}
			if carrierGated {
				// Held back by the look-ahead and written only where a
				// carrier covers it; fades are the gate's own.
				pcm = gated.push(pcm, squelchOpen)
			} else if !squelchOpen {
				if squelchWasOpen {
					// Entering the tail: fade from the last written
					// sample to zero over ~10 ms — an abrupt mute
					// clicks just like the chain-end cut emitTail
					// covers.
					muteFade = float32(lastSample)
					n := int(c.pcmHz / 100)
					if n < 8 {
						n = 8
					}
					muteStep = muteFade / float32(n)
				}
				for i := range pcm {
					muteFade -= muteStep
					if muteFade*muteStep <= 0 {
						// Reached (or crossed) zero: hold silence.
						muteFade, muteStep = 0, 0
					}
					pcm[i] = int16(muteFade)
				}
			}
			squelchWasOpen = squelchOpen
			if c.sink != nil && len(pcm) > 0 {
				// Plain WritePCM (no CallID fence) is correct here: an
				// analog FM chain keys on a stable per-channel physical
				// device serial, never the reused wb:<serial>:tap-N pool
				// the wideband engine drives (and which it restricts to
				// digital protocols). With one chain per serial, torn down
				// on CallEnd before the next CallStart, there is no
				// cross-call serial reuse — so the WritePCMForCall fence the
				// digital tap path needs would be guarding a condition that
				// can't occur on this path.
				_ = c.sink.WritePCM(serial, pcm)
				lastSample = pcm[len(pcm)-1]
				pcmWrites.Add(1)
				if !carrierGated {
					bt.onVoice(0)
				}
			}
			if carrierGated && squelchOpen {
				// Voice is the carrier, not the PCM: the open channel
				// after it must not keep the call alive.
				bt.onVoice(0)
			}
		}
	}
}

// AM chain constants (issue #1219).
const (
	// amChannelCutoffHz is the AM channel filter's one-sided cutoff. Air-band
	// voice is DSB with ~3 kHz audio, and the carrier may sit a kHz or two off
	// the tuned frequency; ±4.5 kHz keeps that while rejecting an 8.33 kHz
	// neighbour, whose nearest sideband starts ~5.3 kHz away.
	amChannelCutoffHz = 4_500
	// amAudioCutoffHz band-limits the detected audio to voice.
	amAudioCutoffHz = 3_000
	// amAudioScale maps the detector's modulation depth (±1 at 100 %) onto
	// the FM discriminator's scale, so an AM channel records at the level of
	// a ±3 kHz NFM one (±0.39 rad/sample at 48 kHz) before any AGC.
	amAudioScale = 0.4
)

// newAMChannelFilter is the AM channel-select filter at the chain's
// intermediate rate: 181 Kaiser taps give a ~1.5 kHz skirt at 48 kHz.
func newAMChannelFilter(intermediateHzf float64) *filter.FIR {
	fc := amChannelCutoffHz / intermediateHzf
	if fc > 0.45 {
		fc = 0.45
	}
	return filter.NewFIR(filter.LowpassKaiser(181, fc, 8.6))
}

func decimateComplex(in []complex64, factor int) []complex64 {
	if factor <= 1 {
		return in
	}
	out := make([]complex64, 0, len(in)/factor+1)
	for i := 0; i < len(in); i += factor {
		out = append(out, in[i])
	}
	return out
}

// decimateAndConvert decimates a real audio stream and converts to
// 16-bit signed PCM. The FM demodulator emits radians/sample in
// roughly [-π, +π]; we scale by ~10 000 to fill the int16 range for
// reasonable deviation, then clamp.
func decimateAndConvert(in []float32, factor int) []int16 {
	if factor < 1 {
		factor = 1
	}
	out := make([]int16, 0, len(in)/factor+1)
	for i := 0; i < len(in); i += factor {
		v := float64(in[i]) * 10_000
		if v > math.MaxInt16 {
			v = math.MaxInt16
		}
		if v < math.MinInt16 {
			v = math.MinInt16
		}
		out = append(out, int16(v))
	}
	return out
}

// convertToPCM converts a float32 audio stream that's already at the
// PCM sample rate (i.e. handed back from RealResampler) to 16-bit
// signed PCM with the same scale + clamp decimateAndConvert uses.
func convertToPCM(in []float32) []int16 {
	out := make([]int16, len(in))
	for i, x := range in {
		v := float64(x) * 10_000
		if v > math.MaxInt16 {
			v = math.MaxInt16
		}
		if v < math.MinInt16 {
			v = math.MinInt16
		}
		out[i] = int16(v)
	}
	return out
}
