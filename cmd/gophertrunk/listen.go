package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/voice/player"
)

// `gophertrunk listen` (issue #1483) is the console half of the Spectrum
// panel's Listen control: tune an SDR to one frequency, demodulate it, and
// send the audio to the speakers, a file or a pipe. It is rtl_fm's job done
// with the demodulators the web console already has (internal/listen), and
// like `power` and `capture` it opens the SDR itself and reads no config
// file.
//
// The SDR is the command's own, so unlike the web control it tunes it, and
// it tunes it BESIDE the wanted frequency: a zero-IF tuner puts its DC line
// (and, on an overloaded ADC, its clipping products) at the centre of what
// it delivers, which is exactly where a channel tuned head-on would sit
// (#1184). The receiver mixes the channel back down.

const (
	// listenCmdBlock is how much audio one block handed to the output
	// carries: short enough to be heard at once, long enough that a pipe
	// is not written to once per IQ chunk.
	listenCmdBlock = 20 * time.Millisecond
	// listenCmdQueue is how much audio may wait for the output before
	// blocks are dropped. The demodulator never waits for the output: a
	// player paced by a sound card's clock, or a stalled pipe, would
	// otherwise stop it reading IQ and the SDR driver would shed that
	// instead.
	listenCmdQueue = time.Second
	// listenCmdStall is how long the SDR may deliver nothing before the
	// command gives up. A stream that stops without closing would otherwise
	// leave it silent for ever.
	listenCmdStall = 5 * time.Second
	// listenCmdDrain bounds the wait for the output to take what is queued
	// when the command stops.
	listenCmdDrain = 2 * time.Second
	// listenCmdDCGuardHz is the least distance kept between the tuner's
	// centre and the edge of the channel, so the DC line is in the stopband
	// of the receiver's decimator.
	listenCmdDCGuardHz = 70_000
	// listenCmdMinAudioHz and listenCmdMaxAudioHz bound -r.
	listenCmdMinAudioHz = 8_000
	listenCmdMaxAudioHz = 192_000
)

var (
	// errListenCmdStreamEnded is the stream loop's error when the SDR's IQ
	// stream closes on its own.
	errListenCmdStreamEnded = errors.New("the SDR's IQ stream ended")
	// errListenCmdReaderGone is its error when the pipe the audio goes into
	// has no reader any more: the player was closed.
	errListenCmdReaderGone = errors.New("the program reading the audio has gone away")
)

// listenCmdESPRate is the rate `listen -espsdr` runs at without -rate: the
// ESP32-S3 stream's highest.
const listenCmdESPRate = 250_000

// listenCmdS31Rate is the rate `listen` runs an ESP32-S31 on the network
// at without -rate: filtered down from 16 MS/s on a Gigabit link, and the
// board's own (unfiltered) 4 MS/s on a 100 Mbit/s one, which carries no
// more.
const listenCmdS31Rate = 4_000_000

// listenCmdESPCheck refuses an ESP-SDR board that would deliver bursts at
// rate: a demodulator needs continuous IQ, which a serial board sends only
// as an ESP32-S3 on its native USB port at its stream rates (an ESP32-S31
// on the network always streams, and refuses only a rate it cannot give).
func listenCmdESPCheck(dev sdr.Device, rate uint32) error {
	_, _, burst, err := espSourceAt(dev, true, rate)
	if _, net := dev.(*espsdr.NetDevice); net && err != nil {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w (listen needs continuous IQ: an ESP32-S3 on its native USB port, at %s S/s)", err, listenCmdStreamRates())
	}
	if burst {
		return fmt.Errorf("-rate %d is one of the board's burst rates, with gaps between bursts that a demodulator cannot run across: use one of its stream rates, %s S/s", rate, listenCmdStreamRates())
	}
	return nil
}

func listenCmdStreamRates() string {
	var s []string
	for _, r := range espsdr.StreamRates() {
		s = append(s, strconv.FormatUint(uint64(r), 10))
	}
	return strings.Join(s, ", ")
}

// runListen is `gophertrunk listen`.
func runListen(args []string) {
	fs := flag.NewFlagSet("listen", flag.ExitOnError)
	freq := fs.String("f", "", "frequency to listen to, with k/M/G suffixes (e.g. 96.3M, 446.00625M, 145500k); required")
	var mode string
	const modeHelp = "demodulator: fm (narrow FM, also nfm), wbfm (broadcast FM, also wfm), am, usb or lsb"
	fs.StringVar(&mode, "M", "fm", modeHelp)
	fs.StringVar(&mode, "mode", "fm", "same as -M")
	out := fs.String("out", "", `where the audio goes: empty plays it on this computer's default audio output, "-" writes it to stdout, anything else is a file (a trailing positional argument works too, as with rtl_fm)`)
	format := fs.String("format", "", `"raw" (headerless signed 16-bit little-endian mono, what rtl_fm writes) or "wav"; default: wav for a file named *.wav, raw otherwise`)
	audioRate := fs.Uint("r", 0, "audio sample rate in Hz to resample the output to (8000 to 192000); default: the demodulator's own, 16000, or 32000 for wbfm")
	deemph := fs.Int("deemp", 50, "broadcast FM de-emphasis in microseconds: 50 (most of the world) or 75 (the Americas, South Korea)")
	volume := fs.Float64("volume", 0.8, "playback volume, 0 to 1 (only when playing on this computer)")
	exitAfter := fs.String("e", "", "stop after this much audio (seconds or a duration like 30s / 5m); empty runs until Ctrl-C")
	rate := fs.Uint("rate", 2_400_000, "SDR sample rate in S/s; a lower rate costs less CPU")
	offset := fs.String("offset", "auto", `how far below the wanted frequency the tuner is centred, so its DC line misses the channel: "auto", 0 (tune straight onto it), or a frequency with k/M suffixes (negative puts the tuner above)`)
	gain := fs.String("gain", "auto", `tuner gain: "auto", or tenths of a dB ("280" = 28 dB; "28.0" also reads as 28 dB)`)
	ppm := fs.Float64("ppm", 0, "frequency correction in ppm (a fraction only on a driver that takes one, such as an ESP-SDR board)")
	biasTee := fs.Bool("bias-tee", false, "enable the bias-tee (local dongles and rtl_tcp servers that support it)")
	serial := fs.String("serial", "", "local SDR serial (required when more than one is attached)")
	rtlTCP := fs.String("rtltcp", "", "host:port of an rtl_tcp server to listen through instead of a local SDR")
	iioAddr := fs.String("iio", "", "address of a Pluto / PlutoSky board's iiod (e.g. 192.168.2.1) to listen through instead of a local SDR")
	espsdrPort := fs.String("espsdr", "", espsdrFlagHelp+"; listen needs a continuous stream: an ESP32-S3's at 250 kS/s unless -rate names another of its stream rates, or an ESP32-S31's at 4 MS/s unless -rate names another it streams")
	espsdrGPIO := fs.String("gpio", "", espsdrGPIOFlagHelp)
	verboseFlag := fs.Bool("verbose-errors", false, "print full error chain + stack on failures")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk listen — tune an SDR to one frequency and hear it (rtl_fm-style).

USAGE:
  gophertrunk listen -f frequency [-M fm|wbfm|am|usb|lsb] [-e duration]
                     [-out file.wav | -out - | file | -] [-format raw|wav] [-r Hz]
                     [-rtltcp host:port | -iio addr | -espsdr port|addr | -serial S] [-gain G] [-ppm N] [-rate S/s]

OUTPUT:
  With no -out the audio plays on this computer's default audio output.
  -out - (or a trailing "-") writes it to stdout for another program, as
  headerless signed 16-bit little-endian mono samples unless -format wav.
  The audio rate is 16000 Hz, or 32000 Hz for wbfm; -r resamples it.
  There is no squelch: an empty frequency plays noise.

EXAMPLES:
  # A broadcast FM station on the speakers
  gophertrunk listen -f 96.3M -M wbfm

  # A PMR446 channel through an rtl_tcp server, into a player
  gophertrunk listen -rtltcp 127.0.0.1:1234 -f 446.00625M - | aplay -t raw -f S16_LE -c 1 -r 16000

  # Thirty seconds of the air band to a WAV file
  gophertrunk listen -f 118.1M -M am -e 30 -out tower.wav

  # From an ADALM-Pluto / PlutoSky over its iiod, at 48 kHz for a fixed-rate consumer
  gophertrunk listen -iio 192.168.2.1 -rate 1200000 -gain 400 -f 145.5M -r 48000 - | play -t raw -e s -b 16 -c 1 -r 48000 -

  # A 13 cm amateur FM channel from an ESP32-S3 running the ESP-SDR firmware,
  # streaming continuous IQ over its native USB port (not tested on hardware yet)
  gophertrunk listen -espsdr /dev/ttyACM0 -gain 600 -f 2350.5M

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	resolveVerbose(*verboseFlag, false)
	rep := newReporter("listen")

	if *out == "" && fs.NArg() == 1 {
		*out = fs.Arg(0)
	} else if fs.NArg() > 0 {
		fs.Usage()
		rep.Fatalf(2, "unexpected arguments %q", fs.Args())
	}
	if *freq == "" {
		fs.Usage()
		rep.Fatalf(2, "-f is required")
	}
	freqHz, err := powersweep.ParseHz(*freq)
	if err != nil || freqHz <= 0 {
		rep.Fatalf(2, "-f: want a frequency such as 96.3M or 446006250, got %q", *freq)
	}
	m, err := parseListenCmdMode(mode)
	if err != nil {
		rep.Fatal(2, err)
	}
	if *deemph != 50 && *deemph != 75 {
		rep.Fatalf(2, "-deemp must be 50 or 75")
	}
	if *volume < 0 || *volume > 1 {
		rep.Fatalf(2, "-volume must be in 0..1")
	}
	if *audioRate != 0 && (*audioRate < listenCmdMinAudioHz || *audioRate > listenCmdMaxAudioHz) {
		rep.Fatalf(2, "-r must be in %d..%d", listenCmdMinAudioHz, listenCmdMaxAudioHz)
	}
	wav, err := listenCmdWantsWAV(*format, *out)
	if err != nil {
		rep.Fatal(2, err)
	}
	var stopAfter time.Duration
	if *exitAfter != "" {
		if stopAfter, err = parsePowerDuration(*exitAfter); err != nil || stopAfter <= 0 {
			rep.Fatalf(2, "-e: want a positive number of seconds or a duration, got %q", *exitAfter)
		}
	}
	gainTenthDB, ok := parseGain(*gain)
	if !ok {
		rep.Fatalf(2, `-gain: want "auto" or tenths of a dB, got %q`, *gain)
	}
	if gainLooksLikeDBMistake(*gain, gainTenthDB) {
		fmt.Fprintf(os.Stderr, "listen: note — -gain %s is %.1f dB (gain is tenths of a dB; write %s0 or %s.0 for %s dB)\n",
			*gain, float64(gainTenthDB)/10, *gain, *gain, *gain)
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	dev, name, err := openSourceDevice(sdrSource{rtlTCP: *rtlTCP, iio: *iioAddr, espsdr: *espsdrPort, serial: *serial, gpio: *espsdrGPIO}, log)
	if err != nil {
		rep.Fatal(1, noSDRWithConfigHint("listen", err))
	}
	// fatal closes the SDR first: os.Exit skips the deferred close, and a
	// dongle left streaming is the next run's "device busy".
	fatal := func(code int, err error) {
		closeSDRBounded(dev, sdrCloseTimeout, os.Stderr, "listen")
		rep.Fatal(code, err)
	}
	if *espsdrPort != "" {
		if !explicitFlags(fs)["rate"] {
			*rate = listenCmdESPRate
			if espsdrOnNetwork(*espsdrPort) {
				*rate = listenCmdS31Rate
			}
		}
		if err := listenCmdESPCheck(dev, uint32(*rate)); err != nil {
			fatal(2, err)
		}
		fmt.Fprint(os.Stderr, burstGainNote("listen", gainTenthDB))
	}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: freqHz, mode: m, deemphUs: *deemph, sdrRateHz: uint32(*rate), offset: *offset,
		audioRateHz: uint32(*audioRate), gainTenthDB: gainTenthDB, ppm: *ppm, biasTee: *biasTee,
	}, os.Stderr)
	if err != nil {
		code := 1
		if errors.As(err, new(listenCmdUsageError)) {
			code = 2
		}
		fatal(code, err)
	}
	sink, where, err := openListenCmdSink(*out, wav, ses.audioRateHz, float32(*volume), log)
	if err != nil {
		fatal(1, err)
	}
	fmt.Fprint(os.Stderr, listenCmdBanner(name, freqHz, m, ses.tunerHz, ses.offsetHz, ses.sdrRateHz, ses.audioRateHz, where))

	ctx, stop := sdrStopContext("listen", os.Stderr)
	defer stop()
	settle := powerSettleLocal
	if *rtlTCP != "" || *iioAddr != "" {
		// A network radio: the retune and the first samples both cross a
		// socket, and what is already queued belongs to the old frequency.
		settle = powerSettleRTLTCP
	}
	driverDrops := &captureDropCounter{serial: dev.Info().Serial}
	sdr.SetIQDropObserver(driverDrops.observe)
	defer sdr.SetIQDropObserver(nil)

	st, runErr := listenCmdStream(ctx, dev, ses.rx, ses.rs, listenCmdRunConfig{
		rateHz: ses.sdrRateHz, offsetHz: ses.offsetHz, audioRateHz: ses.audioRateHz,
		settle: settle, stopAfter: stopAfter, stall: listenCmdStall,
	}, sink)
	if cerr := sink.Close(); cerr != nil && runErr == nil {
		runErr = fmt.Errorf("close the output: %w", cerr)
	}
	if d, ok := sink.(interface{ droppedSamples() uint64 }); ok {
		st.sinkDroppedSamples = d.droppedSamples()
	}
	fmt.Fprint(os.Stderr, listenCmdSummary(st, ses.audioRateHz, driverDrops.count()))
	closeSDRBounded(dev, sdrCloseTimeout, os.Stderr, "listen")
	switch {
	case runErr == nil, errors.Is(runErr, context.Canceled):
	case errors.Is(runErr, errListenCmdReaderGone):
		// Closing the player is an ordinary way to stop.
		fmt.Fprintln(os.Stderr, "listen: the program reading the audio has gone away; stopped")
	default:
		rep.Fatal(1, runErr)
	}
}

// listenCmdOptions is what the flags ask of the SDR and the receiver.
type listenCmdOptions struct {
	freqHz      float64
	mode        listen.Mode
	deemphUs    int
	sdrRateHz   uint32
	offset      string // -offset as given
	audioRateHz uint32 // -r; 0 = the demodulator's own
	gainTenthDB int
	ppm         float64
	biasTee     bool
}

// listenCmdSession is an SDR set up and tuned for one frequency, with the
// receiver built for the stream it delivers.
type listenCmdSession struct {
	rx          *listen.Receiver
	rs          *listenCmdResampler // nil unless -r changes the rate
	sdrRateHz   uint32              // as the hardware delivers it
	audioRateHz uint32              // of the audio handed to the sink
	offsetHz    float64             // the wanted frequency, relative to the tuner's centre
	tunerHz     uint64
}

// listenCmdUsageError marks a request the flags got wrong (exit status 2),
// as opposed to an SDR that failed (1).
type listenCmdUsageError struct{ error }

// prepareListenCmd sets dev's sample rate, builds the receiver for the rate
// it really delivers, picks where the tuner sits beside the wanted
// frequency, and applies ppm, gain, bias-tee and the frequency. Notes for
// the operator go to notes.
func prepareListenCmd(dev sdr.Device, o listenCmdOptions, notes io.Writer) (*listenCmdSession, error) {
	if err := dev.SetSampleRate(o.sdrRateHz); err != nil {
		return nil, fmt.Errorf("set sample rate: %w", err)
	}
	ses := &listenCmdSession{sdrRateHz: o.sdrRateHz}
	if hw, note := captureEffectiveRate(dev, o.sdrRateHz); note != "" {
		fmt.Fprintf(notes, "listen: note — the SDR quantized the sample rate to %d Hz (requested %d)\n", hw, o.sdrRateHz)
		ses.sdrRateHz = hw
	}
	rx, err := listen.New(listen.Options{SampleRateHz: float64(ses.sdrRateHz), Mode: o.mode, DeemphasisUs: o.deemphUs})
	if err != nil {
		return nil, listenCmdUsageError{fmt.Errorf("%s (-rate sets the SDR's sample rate)", strings.TrimPrefix(err.Error(), "listen: "))}
	}
	ses.rx, ses.audioRateHz = rx, rx.AudioRateHz()
	if ses.offsetHz, err = listenCmdOffsetHz(o.offset, float64(ses.sdrRateHz), o.mode); err != nil {
		return nil, listenCmdUsageError{err}
	}
	if ses.tunerHz, err = listenCmdTunerHz(o.freqHz, ses.offsetHz); err != nil {
		return nil, listenCmdUsageError{err}
	}
	if o.audioRateHz != 0 && o.audioRateHz != ses.audioRateHz {
		if ses.rs, err = newListenCmdResampler(ses.audioRateHz, o.audioRateHz); err != nil {
			return nil, listenCmdUsageError{err}
		}
		ses.audioRateHz = o.audioRateHz
	}
	if o.ppm != 0 {
		if err := setToolPPM(dev, o.ppm); err != nil {
			return nil, fmt.Errorf("set ppm: %w", err)
		}
	}
	if err := dev.SetGain(o.gainTenthDB); err != nil {
		return nil, fmt.Errorf("set gain: %w", err)
	}
	if o.biasTee {
		if err := dev.SetBiasTee(true); err != nil {
			return nil, fmt.Errorf("set bias-tee: %w", err)
		}
	}
	if err := sdr.TuneHz(dev, ses.tunerHz); err != nil {
		return nil, fmt.Errorf("tune %d Hz: %w", ses.tunerHz, err)
	}
	return ses, nil
}

// parseListenCmdMode reads -M. It takes rtl_fm's names (fm is narrow FM
// there, wbfm broadcast) as well as the web control's.
func parseListenCmdMode(s string) (listen.Mode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "fm", "nfm", "nbfm":
		return listen.ModeNFM, nil
	case "wbfm", "wfm":
		return listen.ModeWFM, nil
	case "am":
		return listen.ModeAM, nil
	case "usb":
		return listen.ModeUSB, nil
	case "lsb":
		return listen.ModeLSB, nil
	case "raw":
		return "", errors.New(`-M raw: listen has no undemodulated mode; "gophertrunk capture" records IQ`)
	}
	return "", fmt.Errorf("-M: unknown mode %q (want fm, wbfm, am, usb or lsb)", s)
}

// listenCmdWantsWAV decides between a WAV header and bare samples: what
// -format says, else WAV for a file named like one.
func listenCmdWantsWAV(format, out string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "":
		return strings.HasSuffix(strings.ToLower(out), ".wav"), nil
	case "wav":
		return true, nil
	case "raw", "s16", "s16le":
		return false, nil
	}
	return false, fmt.Errorf(`-format: want "raw" or "wav", got %q`, format)
}

// listenCmdChannelHalfHz is half the width of what a mode takes out of the
// stream, its filter's skirt included.
func listenCmdChannelHalfHz(m listen.Mode) float64 {
	switch m {
	case listen.ModeWFM:
		return 130_000
	case listen.ModeNFM:
		return 12_500
	case listen.ModeAM:
		return 7_500
	}
	return 4_000 // one sideband, tuned to its middle
}

// listenCmdAutoOffsetHz is how far below the wanted frequency the tuner is
// centred when -offset is auto: the conventional scanner's clip-safe offset
// (#1184; 518 kHz at 2.4 MS/s), pulled in where the channel would otherwise
// leave the span the receiver accepts (broadcast FM on a slow stream). It
// returns 0, tune straight onto the channel, when the stream is too narrow
// to put the tuner's DC line clear of the channel.
func listenCmdAutoOffsetHz(rateHz float64, m listen.Mode) float64 {
	off := pickClipSafeLOOffsetHz(rateHz)
	half := listenCmdChannelHalfHz(m)
	if maxOff := listen.SpanFraction*rateHz - half; off > maxOff {
		off = math.Floor(maxOff/convOffsetStepHz) * convOffsetStepHz
	}
	if off < half+listenCmdDCGuardHz {
		return 0
	}
	return off
}

// listenCmdOffsetHz resolves -offset for a stream at rateHz: the distance
// from the tuner's centre up to the wanted frequency.
func listenCmdOffsetHz(flagVal string, rateHz float64, m listen.Mode) (float64, error) {
	s := strings.TrimSpace(flagVal)
	if s == "" || strings.EqualFold(s, "auto") {
		return listenCmdAutoOffsetHz(rateHz, m), nil
	}
	sign := 1.0
	if strings.HasPrefix(s, "-") {
		sign, s = -1, s[1:]
	} else {
		s = strings.TrimPrefix(s, "+")
	}
	off, err := powersweep.ParseHz(s)
	if err != nil || off < 0 {
		return 0, fmt.Errorf(`-offset: want "auto", 0 or a frequency such as 250k, got %q`, flagVal)
	}
	if maxOff := listen.SpanFraction*rateHz - listenCmdChannelHalfHz(m); off > maxOff {
		return 0, fmt.Errorf("-offset %s puts the channel outside what the SDR delivers at %.0f S/s: at most %.0f Hz for %s",
			flagVal, rateHz, math.Max(maxOff, 0), m)
	}
	return sign * off, nil
}

// listenCmdTunerHz is where the tuner goes for a wanted frequency and an
// offset.
func listenCmdTunerHz(freqHz, offsetHz float64) (uint64, error) {
	hz := math.Round(freqHz - offsetHz)
	if hz < 1 || hz > powersweep.MaxRangeHz {
		return 0, fmt.Errorf("-f %.0f Hz needs the tuner at %.0f Hz, which is out of range", freqHz, hz)
	}
	return uint64(hz), nil
}

// listenCmdBanner is what `listen` prints before the audio starts.
func listenCmdBanner(name string, freqHz float64, m listen.Mode, tunerHz uint64, offsetHz float64, sdrRate, audioRate uint32, where string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "listen: %s, %.4f MHz %s, %d S/s", name, freqHz/1e6, m, sdrRate)
	switch {
	case offsetHz > 0:
		fmt.Fprintf(&b, "; tuner at %.4f MHz, %.0f kHz below, so its DC line misses the channel", float64(tunerHz)/1e6, offsetHz/1e3)
	case offsetHz < 0:
		fmt.Fprintf(&b, "; tuner at %.4f MHz, %.0f kHz above, so its DC line misses the channel", float64(tunerHz)/1e6, -offsetHz/1e3)
	default:
		b.WriteString("; tuner on the channel itself")
	}
	fmt.Fprintf(&b, "\nlisten: audio %d Hz 16-bit mono → %s; no squelch, an empty frequency plays noise\n", audioRate, where)
	return b.String()
}

// listenCmdSummary is the line `listen` ends with.
func listenCmdSummary(st listenCmdStats, audioRate uint32, driverDrops uint64) string {
	var b strings.Builder
	dropped := float64(st.droppedBlocks)*listenCmdBlock.Seconds() + float64(st.sinkDroppedSamples)/float64(audioRate)
	fmt.Fprintf(&b, "listen: stopped after %s: %.1f s of audio", st.elapsed.Round(100*time.Millisecond),
		float64(st.audioSamples)/float64(audioRate)-float64(st.sinkDroppedSamples)/float64(audioRate))
	if dropped > 0 {
		fmt.Fprintf(&b, ", %.1f s more dropped because the output did not take it in time", dropped)
	}
	b.WriteString("\n")
	if driverDrops > 0 {
		fmt.Fprintf(&b, "listen: the SDR driver dropped %d IQ chunks: this computer did not demodulate as fast as the SDR delivers, "+
			"so the audio has gaps; a lower -rate costs less CPU\n", driverDrops)
	}
	return b.String()
}

// listenCmdRunConfig is what the stream loop needs to know.
type listenCmdRunConfig struct {
	// rateHz is the SDR's sample rate as delivered.
	rateHz uint32
	// offsetHz is where the wanted frequency sits in the stream, relative
	// to its centre.
	offsetHz float64
	// audioRateHz is the rate of the audio handed to the sink.
	audioRateHz uint32
	// settle is how much IQ is discarded after the stream starts: the
	// tuner's retune transient, and on a network radio the samples that
	// were queued before the retune.
	settle time.Duration
	// stopAfter ends the run after this much signal (0 = never). It is
	// counted in IQ delivered, so the audio written is this long whatever
	// the start-up took.
	stopAfter time.Duration
	// stall ends the run with an error when the SDR delivers nothing for
	// this long.
	stall time.Duration
}

// listenCmdStats is what a run did.
type listenCmdStats struct {
	// audioSamples went to the sink; droppedBlocks did not, because the
	// sink had not taken what was already queued.
	audioSamples  uint64
	droppedBlocks uint64
	// sinkDroppedSamples is what the sink took and then dropped itself: the
	// audio output's own queue, when its device fell behind.
	sinkDroppedSamples uint64
	elapsed            time.Duration
}

// listenCmdSink takes the demodulated audio. Write may block for as long as
// the device, file or pipe behind it does: only the output goroutine calls
// it, never the demodulator.
type listenCmdSink interface {
	Write(pcm []int16) error
	Close() error
}

// listenCmdStream demodulates one frequency off dev until ctx ends, the
// configured duration has been demodulated, the output fails or the SDR
// stops delivering, and hands the audio to sink in listenCmdBlock blocks.
// It does not close sink.
func listenCmdStream(ctx context.Context, dev sdr.Device, rx *listen.Receiver, rs *listenCmdResampler, cfg listenCmdRunConfig, sink listenCmdSink) (listenCmdStats, error) {
	started := time.Now()
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch, err := dev.StreamIQ(streamCtx)
	if err != nil {
		return listenCmdStats{}, fmt.Errorf("start IQ stream: %w", err)
	}

	blockLen := max(int(listenCmdBlock.Seconds()*float64(cfg.audioRateHz)), 1)
	out := newListenCmdOutput(sink, int(listenCmdQueue/listenCmdBlock))
	skip := int64(cfg.settle.Seconds() * float64(cfg.rateHz))
	limit := int64(cfg.stopAfter.Seconds() * float64(cfg.rateHz))
	stall := time.NewTimer(cfg.stall)
	defer stall.Stop()

	var (
		st     listenCmdStats
		runErr error
		done   int64
		pcm    []int16
		block  = make([]int16, 0, blockLen)
	)
loop:
	for {
		select {
		case <-ctx.Done():
			runErr = ctx.Err()
			break loop
		case <-out.failed:
			break loop
		case <-stall.C:
			runErr = fmt.Errorf("the SDR delivered no IQ for %s", cfg.stall)
			break loop
		case chunk, ok := <-ch:
			if !ok {
				if ctx.Err() != nil {
					runErr = ctx.Err()
				} else {
					runErr = iqStreamEnded(dev, errListenCmdStreamEnded)
				}
				break loop
			}
			stall.Reset(cfg.stall)
			if skip > 0 {
				n := min(skip, int64(len(chunk)))
				skip -= n
				chunk = chunk[n:]
			}
			last := false
			if limit > 0 && done+int64(len(chunk)) >= limit {
				chunk, last = chunk[:limit-done], true
			}
			done += int64(len(chunk))
			if len(chunk) > 0 {
				pcm = rx.Process(pcm, chunk, cfg.offsetHz)
				audio := pcm
				if rs != nil {
					audio = rs.process(pcm)
				}
				for len(audio) > 0 {
					n := min(blockLen-len(block), len(audio))
					block = append(block, audio[:n]...)
					audio = audio[n:]
					if len(block) == blockLen {
						out.push(block)
						block = make([]int16, 0, blockLen)
					}
				}
			}
			if last {
				break loop
			}
		}
	}
	cancel()
	if len(block) > 0 {
		out.push(block)
	}
	werr := out.close(listenCmdDrain)
	st.audioSamples, st.droppedBlocks = out.written.Load(), out.dropped.Load()
	st.elapsed = time.Since(started)
	if werr != nil {
		// The output failing is why the loop left, whatever else it saw.
		return st, werr
	}
	return st, runErr
}

// listenCmdOutput carries audio blocks from the demodulator to the sink on
// a goroutine of its own, through a bounded queue.
type listenCmdOutput struct {
	blocks  chan []int16
	done    chan struct{}
	failed  chan struct{} // closed when a Write fails
	err     error         // the failed Write's error; read after done or failed
	written atomic.Uint64 // samples the sink took
	dropped atomic.Uint64 // blocks that found the queue full
}

func newListenCmdOutput(sink listenCmdSink, queue int) *listenCmdOutput {
	o := &listenCmdOutput{
		blocks: make(chan []int16, max(queue, 1)),
		done:   make(chan struct{}),
		failed: make(chan struct{}),
	}
	go func() {
		defer close(o.done)
		for b := range o.blocks {
			if o.err != nil {
				continue // drain, so close never waits on a full queue
			}
			if err := sink.Write(b); err != nil {
				o.err = listenCmdWriteError(err)
				close(o.failed)
				continue
			}
			o.written.Add(uint64(len(b)))
		}
	}()
	return o
}

// push queues a block without waiting; a block that finds the queue full is
// counted and dropped.
func (o *listenCmdOutput) push(b []int16) {
	select {
	case o.blocks <- b:
	default:
		o.dropped.Add(1)
	}
}

// close stops the output and waits up to wait for it to take what is
// queued, returning the error of a Write that failed.
func (o *listenCmdOutput) close(wait time.Duration) error {
	close(o.blocks)
	select {
	case <-o.done:
		return o.err
	case <-time.After(wait):
	}
	select {
	case <-o.failed:
		return o.err
	default:
		return nil
	}
}

// listenCmdWriteError words a failed write. A closed pipe is the usual one:
// the player the audio was piped into has exited.
func listenCmdWriteError(err error) error {
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrClosedPipe) {
		return errListenCmdReaderGone
	}
	return fmt.Errorf("write audio: %w", err)
}

// listenCmdResampler takes the receiver's audio to the rate -r asked for.
type listenCmdResampler struct {
	rs      *dsp.RealResampler
	in, out []float32
	pcm     []int16
}

// listenCmdResampleTerm bounds both terms of the -r ratio: 441/320 takes
// 16 kHz to 22.05 kHz, 441/640 takes 32 kHz there.
const listenCmdResampleTerm = 1024

func newListenCmdResampler(fromHz, toHz uint32) (*listenCmdResampler, error) {
	want := float64(toHz) / float64(fromHz)
	l, m := dsp.NearRatio(want, listenCmdResampleTerm)
	if l < 1 || m < 1 || math.Abs(float64(l)/float64(m)-want) > 1e-9*want {
		return nil, fmt.Errorf("-r %d: no simple ratio takes the demodulator's %d Hz there; "+
			"8000, 11025, 16000, 22050, 24000, 32000, 44100, 48000 and 96000 all work", toHz, fromHz)
	}
	// 32 taps per branch: a transition about a sixth of the input rate wide
	// around the lower of the two Nyquist frequencies.
	return &listenCmdResampler{rs: dsp.NewRealResampler(l, m, 32, 8.6)}, nil
}

func (r *listenCmdResampler) process(pcm []int16) []int16 {
	if cap(r.in) < len(pcm) {
		r.in = make([]float32, len(pcm))
	}
	r.in = r.in[:len(pcm)]
	for i, s := range pcm {
		r.in[i] = float32(s)
	}
	r.out = r.rs.Process(r.out, r.in)
	r.pcm = r.pcm[:0]
	for _, v := range r.out {
		switch {
		case v > math.MaxInt16:
			v = math.MaxInt16
		case v < math.MinInt16:
			v = math.MinInt16
		}
		r.pcm = append(r.pcm, int16(math.Round(float64(v))))
	}
	return r.pcm
}

// listenCmdNewPlayer opens the computer's audio output. A variable so a
// test can put a loopback in its place.
var listenCmdNewPlayer = func(rateHz uint32, volume float32, log *slog.Logger) (*player.Player, error) {
	return player.New(player.Config{Enabled: true, SampleRate: rateHz, Volume: volume}, log)
}

// openListenCmdSink opens where the audio goes and returns it with a few
// words for the banner. out is "" for the audio output, "-" for stdout,
// else a file.
func openListenCmdSink(out string, wav bool, rateHz uint32, volume float32, log *slog.Logger) (listenCmdSink, string, error) {
	switch out {
	case "":
		if volume <= 0 {
			// player.New reads a zero volume as "unset" and plays at its
			// default.
			return nil, "", errors.New("-volume 0 would play nothing; give a volume above 0, or -out a file")
		}
		p, err := listenCmdNewPlayer(rateHz, volume, log)
		if err != nil {
			return nil, "", fmt.Errorf("open the audio output: %w", err)
		}
		if st := p.Stats(); !st.Enabled {
			_ = p.Close()
			why := st.BackendError
			if why == "" {
				why = "this build has no audio output"
			}
			return nil, "", fmt.Errorf("no audio output on this computer (%s). Write the audio to a file (-out file.wav) "+
				"or pipe it into a player (-out - | aplay -t raw -f S16_LE -c 1 -r %d)", why, rateHz)
		}
		return &listenCmdPlayerSink{p: p}, "this computer's audio output (Ctrl-C stops)", nil
	case "-":
		// A reader that exits (the player was closed) must end the command
		// through a failed write, not kill it with SIGPIPE before it has
		// closed the SDR.
		signal.Ignore(syscall.SIGPIPE)
		s, err := newListenCmdPCMSink(os.Stdout, nil, wav, true, rateHz)
		if err != nil {
			return nil, "", err
		}
		if wav {
			return s, "stdout as a WAV stream", nil
		}
		return s, fmt.Sprintf("stdout as raw samples (e.g. | aplay -t raw -f S16_LE -c 1 -r %d)", rateHz), nil
	}
	f, err := os.Create(out)
	if err != nil {
		return nil, "", err
	}
	s, err := newListenCmdPCMSink(f, f, wav, false, rateHz)
	if err != nil {
		_ = f.Close()
		return nil, "", err
	}
	kind := "raw samples"
	if wav {
		kind = "WAV"
	}
	return s, fmt.Sprintf("%s (%s)", out, kind), nil
}

// listenCmdPlayerSink plays the audio on the computer's audio output. The
// player has a queue of its own and drops what its device does not take.
type listenCmdPlayerSink struct{ p *player.Player }

func (s *listenCmdPlayerSink) Write(pcm []int16) error { return s.p.WritePCM("", pcm) }
func (s *listenCmdPlayerSink) Close() error            { return s.p.Close() }

// droppedSamples is what the player's queue dropped.
func (s *listenCmdPlayerSink) droppedSamples() uint64 { return s.p.Stats().DropsTotal }

// listenCmdWAVStreamBytes is the data size written into a WAV header whose
// length is not known yet: the largest a reader accepts, so one reading a
// pipe plays until the pipe closes. A file's header is corrected when the
// file is closed.
const listenCmdWAVStreamBytes = 0x7FFFF000

// listenCmdPCMSink writes signed 16-bit little-endian mono samples, bare or
// behind a WAV header.
type listenCmdPCMSink struct {
	w    *bufio.Writer
	file *os.File // nil for stdout
	wav  bool
	live bool // a pipe to a player: flush every block
	n    int64
	buf  []byte
}

func newListenCmdPCMSink(w io.Writer, file *os.File, wav, live bool, rateHz uint32) (*listenCmdPCMSink, error) {
	s := &listenCmdPCMSink{w: bufio.NewWriterSize(w, 64<<10), file: file, wav: wav, live: live}
	if wav {
		if _, err := s.w.Write(listenCmdWAVHeader(rateHz, listenCmdWAVStreamBytes)); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *listenCmdPCMSink) Write(pcm []int16) error {
	if need := 2 * len(pcm); cap(s.buf) < need {
		s.buf = make([]byte, need)
	}
	s.buf = s.buf[:2*len(pcm)]
	for i, v := range pcm {
		binary.LittleEndian.PutUint16(s.buf[2*i:], uint16(v))
	}
	if _, err := s.w.Write(s.buf); err != nil {
		return err
	}
	s.n += int64(len(s.buf))
	if s.live {
		return s.w.Flush()
	}
	return nil
}

// Close flushes, and for a WAV file writes the real sizes into the header.
func (s *listenCmdPCMSink) Close() error {
	err := s.w.Flush()
	if s.file == nil {
		return err
	}
	if err == nil && s.wav && s.n <= math.MaxUint32-36 {
		hdr := listenCmdWAVHeader(0, uint32(s.n))
		if _, err = s.file.WriteAt(hdr[4:8], 4); err == nil {
			_, err = s.file.WriteAt(hdr[40:44], 40)
		}
	}
	if cerr := s.file.Close(); err == nil {
		err = cerr
	}
	return err
}

// listenCmdWAVHeader is the 44-byte header of a 16-bit mono PCM WAV with
// dataBytes of samples.
func listenCmdWAVHeader(rateHz, dataBytes uint32) []byte {
	b := make([]byte, 44)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], dataBytes+36)
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1) // PCM
	binary.LittleEndian.PutUint16(b[22:], 1) // mono
	binary.LittleEndian.PutUint32(b[24:], rateHz)
	binary.LittleEndian.PutUint32(b[28:], rateHz*2)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], dataBytes)
	return b
}
