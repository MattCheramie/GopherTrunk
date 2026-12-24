package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
)

// Retune settle defaults for `gophertrunk power`. A local dongle's samples
// follow a retune within a few USB transfers. An rtl_tcp server keeps
// streaming while the retune command crosses the network, so the samples
// already in its queue and the socket buffers still belong to the old
// frequency and need a longer discard.
const (
	powerSettleLocal  = 50 * time.Millisecond
	powerSettleRTLTCP = 250 * time.Millisecond
)

// runPower is `gophertrunk power` (issue #1230): an rtl_power-style sweep
// logger. It steps a live SDR — local USB, or a remote dongle behind an
// rtl_tcp server — across a frequency range and writes the averaged power
// spectrum in rtl_power's CSV layout.
func runPower(args []string) {
	fs := flag.NewFlagSet("power", flag.ExitOnError)
	freqRange := fs.String("f", "", "frequency range lower:upper:bin_size, with k/M/G suffixes (e.g. 88M:108M:10k); required")
	interval := fs.String("i", "10s", "integration interval: one sweep per interval, split across its hops (seconds, or a duration like 500ms / 1m)")
	exitAfter := fs.String("e", "", "stop after this long (seconds or a duration); empty runs until Ctrl-C")
	single := fs.Bool("1", false, "one sweep, then exit")
	out := fs.String("out", "", "CSV output path (default: stdout; a trailing positional argument works too, as with rtl_power)")
	rate := fs.Uint("rate", 2_400_000, "sample rate in S/s; each hop covers rate·(1−crop) Hz")
	crop := fs.Float64("crop", 0.25, "fraction of each FFT dropped at the band edges, where the tuner filter rolls off (0..0.9)")
	gain := fs.String("gain", "auto", `tuner gain: "auto", or tenths of a dB ("280" = 28 dB; "28.0" also reads as 28 dB)`)
	ppm := fs.Float64("ppm", 0, "frequency correction in ppm (a fraction only on a driver that takes one, such as an ESP-SDR board)")
	biasTee := fs.Bool("bias-tee", false, "enable the bias-tee (local dongles and rtl_tcp servers that support it)")
	serial := fs.String("serial", "", "local SDR serial (required when more than one is attached)")
	rtlTCP := fs.String("rtltcp", "", "host:port of an rtl_tcp server to sweep instead of a local SDR")
	iioAddr := fs.String("iio", "", "address of a Pluto / PlutoSky board's iiod (e.g. 192.168.2.1) to sweep instead of a local SDR")
	espsdrPort := fs.String("espsdr", "", espsdrFlagHelp)
	espsdrGPIO := fs.String("gpio", "", espsdrGPIOFlagHelp)
	settle := fs.Duration("settle", 0, "samples discarded after each retune (default 50ms local, 250ms rtl_tcp)")
	keepDC := fs.Bool("keep-dc", false, "leave the tuner's own DC line in the output: a spike at the centre of every hop that is not on the air, removed by default (which also takes out an unmodulated carrier within a sixteenth of a bin of a hop's centre)")
	fillDC := fs.Bool("fill-dc", false, "when a line like the tuner's DC line is still at a hop's centre after its removal (the tuner's offset moved during the hop, e.g. an AGC stepping its gain), fill those three bins in from the bins beside them, as rtl_power does; this also hides a narrowband signal that sits exactly on a hop's centre")
	checkDC := fs.Bool("dc-check", false, "settle whether what sits at a hop's centre is on the air or the tuner's own: every hop with something there is measured a second time with the tuner moved a quarter of a hop (a signal stays at its frequency, the tuner's line moves with the tuner), power says which it was, and the hop's three centre bins are then the second measurement's; takes a fifth of each hop's integration time and needs hops of 64 bins or more")
	dcReport := fs.Bool("dc-report", false, "print what each hop measured of the tuner's DC line (on stderr, every sweep)")
	verboseFlag := fs.Bool("verbose-errors", false, "print full error chain + stack on failures")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk power — rtl_power-style sweep logger (CSV) for a local or rtl_tcp SDR.

USAGE:
  gophertrunk power -f lower:upper:bin [-i interval] [-e duration | -1]
                    [-rtltcp host:port | -iio addr | -espsdr port|addr | -serial S] [-gain G] [-ppm N]
                    [-rate S/s] [-crop F] [-out file.csv | file.csv]

OUTPUT (rtl_power's CSV layout, one line per hop):
  date, time, Hz low, Hz high, Hz step, samples, dB, dB, ...
  Bin k of a line is at Hz low + k·Hz step. Levels are uncalibrated dBFS.
  The tuner's own DC line, which would show as a carrier at the centre of
  every hop, is removed (-keep-dc leaves it in). If the tuner's offset moves
  while a hop is measured, part of the line stays: power says so, and
  -fill-dc fills it in. A narrowband signal exactly on a hop's centre looks
  the same; -dc-check measures such hops again with the tuner moved and
  says which it is.

EXAMPLES:
  # FM broadcast band in 10 kHz bins, one sweep every 10 s, to a file
  gophertrunk power -f 88M:108M:10k -out fm.csv

  # Same, from a dongle shared by an rtl_tcp server (e.g. on an Android phone)
  gophertrunk power -rtltcp 127.0.0.1:1234 -f 88M:108M:10k -i 30s -out fm.csv

  # From an ADALM-Pluto / PlutoSky over its iiod (no SoapySDR or libiio needed)
  gophertrunk power -iio 192.168.2.1 -f 88M:108M:10k -gain 400 -out fm.csv

  # The 2.4 GHz band from an ESP32 board running the ESP-SDR firmware, in
  # 100 kHz bins (it captures bursts; not tested on hardware yet)
  gophertrunk power -espsdr /dev/ttyACM0 -f 2400M:2484M:100k -i 10 -out ism.csv

  # One quick sweep of the 2 m band to the terminal
  gophertrunk power -f 144M:148M:5k -i 1 -1

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	resolveVerbose(*verboseFlag, false)
	rep := newReporter("power")

	if *out == "" && fs.NArg() == 1 {
		*out = fs.Arg(0)
	} else if fs.NArg() > 0 {
		fs.Usage()
		rep.Fatalf(2, "unexpected arguments %q", fs.Args())
	}
	if *freqRange == "" {
		fs.Usage()
		rep.Fatalf(2, "-f is required")
	}
	r, err := powersweep.ParseRange(*freqRange)
	if err != nil {
		rep.Fatal(2, err)
	}
	if *crop < 0 || *crop > 0.9 {
		rep.Fatalf(2, "-crop must be in 0..0.9")
	}
	if *checkDC && *keepDC {
		rep.Fatalf(2, "-dc-check looks again at what the DC line's removal found; it cannot be combined with -keep-dc")
	}
	plan, err := powersweep.NewPlan(r, float64(*rate), *crop)
	if err != nil {
		rep.Fatal(2, err)
	}
	every, err := parsePowerDuration(*interval)
	if err != nil || every <= 0 {
		rep.Fatalf(2, "-i: want a positive number of seconds or a duration, got %q", *interval)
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
	if *espsdrPort == "" && gainLooksLikeDBMistake(*gain, gainTenthDB) {
		fmt.Fprintf(os.Stderr, "power: note — -gain %s is %.1f dB (gain is tenths of a dB; write %s0 or %s.0 for %s dB)\n",
			*gain, float64(gainTenthDB)/10, *gain, *gain, *gain)
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	dev, name, err := openSourceDevice(sdrSource{rtlTCP: *rtlTCP, iio: *iioAddr, espsdr: *espsdrPort, serial: *serial, gpio: *espsdrGPIO}, log)
	if err != nil {
		rep.Fatal(1, noSDRWithConfigHint("power", err))
	}
	defer closeSDRBounded(dev, sdrCloseTimeout, os.Stderr, "power")
	burst, isESP, isBurst, err := espSourceAt(dev, explicitFlags(fs)["rate"], uint32(*rate))
	if err != nil {
		rep.Fatal(1, err)
	}
	if isESP {
		fmt.Fprint(os.Stderr, burstGainNote("power", gainTenthDB))
	}
	if before := *rate; isESP && !isBurst {
		// An ESP32-S31 on the network streams at a handful of rates.
		espNetRate(dev, explicitFlags(fs)["rate"], rate)
		if *rate != before {
			if plan, err = powersweep.NewPlan(r, float64(*rate), *crop); err != nil {
				rep.Fatal(2, err)
			}
		}
	}
	if isBurst {
		// A burst board has a handful of rates; without -rate, take the
		// one it opened at.
		if !explicitFlags(fs)["rate"] {
			if hw, err := burst.ActualSampleRate(); err == nil {
				*rate = uint(hw)
				if plan, err = powersweep.NewPlan(r, float64(hw), *crop); err != nil {
					rep.Fatal(2, err)
				}
			}
		}
		if err := burstFFTCheck(plan, burst.BurstSamples()); err != nil {
			rep.Fatal(2, err)
		}
	}
	if err := dev.SetSampleRate(uint32(*rate)); err != nil {
		rep.Fatal(1, fmt.Errorf("set sample rate: %w", err))
	}
	// The plan's bin frequencies come from the sample rate, so lay it out at
	// the rate the hardware actually delivers.
	if hw, note := captureEffectiveRate(dev, uint32(*rate)); note != "" {
		fmt.Fprintln(os.Stderr, strings.Replace(note, "capture:", "power:", 1))
		*rate = uint(hw)
		if plan, err = powersweep.NewPlan(r, float64(hw), *crop); err != nil {
			rep.Fatal(2, err)
		}
	}
	if *ppm != 0 {
		if err := setToolPPM(dev, *ppm); err != nil {
			rep.Fatal(1, fmt.Errorf("set ppm: %w", err))
		}
	}
	if err := dev.SetGain(gainTenthDB); err != nil {
		rep.Fatal(1, fmt.Errorf("set gain: %w", err))
	}
	if *biasTee {
		if err := dev.SetBiasTee(true); err != nil {
			rep.Fatal(1, fmt.Errorf("set bias-tee: %w", err))
		}
	}
	if err := powerRangeCheck(dev, plan); err != nil {
		rep.Fatal(2, err)
	}
	if err := sdr.TuneHz(dev, plan.Hops[0].CenterHz); err != nil {
		rep.Fatal(1, fmt.Errorf("tune %d Hz: %w", plan.Hops[0].CenterHz, err))
	}

	ctx, stop := sdrStopContext("power", os.Stderr)
	defer stop()
	settleFor := *settle
	if settleFor <= 0 {
		settleFor = powerSettleLocal
		if isBurst {
			settleFor = powerSettleBurst
		} else if *rtlTCP != "" || *iioAddr != "" {
			// A network radio: the retune and the first samples both
			// cross a socket.
			settleFor = powerSettleRTLTCP
		}
		// An ESP32-S31 on the network keeps the local settle: its packets
		// carry the epoch of the settings they were taken with, and the
		// driver drops every packet of an earlier epoch, so nothing from
		// the old frequency reaches the sweep after a retune.
	}
	src, err := newPowerIQSource(ctx, dev, uint32(*rate), settleFor, log)
	if err != nil {
		rep.Fatal(1, fmt.Errorf("start IQ stream: %w", err))
	}
	// With -gain auto on a tuner that can hold its AGC's gain (the AD9361),
	// each hop's gain is the AGC's, held while the hop integrates (#1230).
	sweepSrc, hold := powerSweepSource(src, dev, gainTenthDB, settleFor, os.Stderr)
	deadTime := settleFor
	if hold != nil {
		deadTime += hold.flushFor
		fmt.Fprintln(os.Stderr, "power: -gain auto: the tuner's AGC sets each hop's gain after the retune, and that gain is held while the hop is measured, so the tuner's DC line stands still and is removed")
	}

	w := io.Writer(os.Stdout)
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			rep.Fatal(1, err)
		}
		defer f.Close()
		w = f
	}
	bw := bufio.NewWriter(w)
	defer bw.Flush()

	integ := powerIntegration(every, uint32(*rate), len(plan.Hops), deadTime)
	integ.KeepDC = *keepDC
	integ.FillDC = *fillDC
	integ.Retuned = powerRetunedNote(os.Stderr)
	integ.MaxTuneHz = powerTuneTop(dev)
	if *checkDC {
		if plan.CanCheckDC() {
			integ = powerReserveSecondLook(integ, uint32(*rate), settleFor)
		} else {
			fmt.Fprint(os.Stderr, powerNoSecondLookNote(plan))
		}
	}
	fmt.Fprint(os.Stderr, powerPlanSummary(name, r, plan, every))
	if isBurst {
		fmt.Fprint(os.Stderr, burstBanner("power", burst.BurstSamples(), uint32(*rate)))
	}

	// IQ dropped anywhere between the dongle and the FFT: by the driver (its
	// queue full) or by the source's slack queue (the FFT behind). It tells
	// a slow CPU from a dongle that delivered too few samples.
	driverDrops := &captureDropCounter{serial: dev.Info().Serial}
	sdr.SetIQDropObserver(driverDrops.observe)
	defer sdr.SetIQDropObserver(nil)
	drops := func() uint64 { return driverDrops.count() + src.dropped.Load() }

	sched := powerSchedule{every: every, stopAfter: stopAfter, single: *single, dcReport: *dcReport, fixedGain: gainTenthDB >= 0,
		link: powerLinkFor(*rtlTCP, *iioAddr)}
	if espsdrOnNetwork(*espsdrPort) {
		sched.link = powerLink{network: true, wireBits: espsdr.S31LinkMbps(1_000_000)}
	}
	if isBurst {
		sched.link.burstSamples = burst.BurstSamples()
	}
	if hold != nil {
		sched.fixedGain = true
		sched.heldGain = hold.gainAt
	}
	err = runPowerSweeps(ctx, sweepSrc, plan, integ, sched, bw, os.Stderr, time.Now, sleepCtx, drops)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = iqStreamEnded(dev, err)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		_ = bw.Flush()
		rep.Fatal(1, err)
	}
}

// powerRetunedNote returns the Integration.Retuned callback `power` uses: the
// first time a hop is measured again because the radio was found tuned
// elsewhere, it says why, once per run (#1230: two `power` runs on one
// PlutoSky each filed the other's frequencies under their own).
func powerRetunedNote(notes io.Writer) func(wantHz, gotHz float64) {
	noted := false
	return func(wantHz, gotHz float64) {
		if noted || notes == nil {
			return
		}
		noted = true
		fmt.Fprintf(notes, "power: note — the radio was tuned to %.0f Hz, not %.0f Hz, when a hop ended: another program "+
			"connected to this board retuned it. A hop this happens to is measured again. A board served over the "+
			"network (iiod) takes a retune from every program using it, so give each program its own board\n",
			gotHz, wantHz)
	}
}

// powerPlanSummary is the banner `power` prints before sweeping. The first
// line is the layout; when the bins come out narrower than -f asked for, a
// second line shows where the numbers come from (#1230: "10k" gave 192 ×
// 9375 Hz bins per line, where a reader expected 180 × 10 kHz). Like
// rtl_power, the requested bin size is a maximum: the FFT is the smallest
// power of two whose bins are no wider, and each hop keeps the centre
// (1 − crop) of it.
func powerPlanSummary(name string, r powersweep.Range, plan powersweep.Plan, every time.Duration) string {
	s := fmt.Sprintf("power: %s, %.0f–%.0f Hz in %d hops of %d × %.1f Hz bins (%d-point FFT), %s per sweep\n",
		name, r.LowHz, r.HighHz, len(plan.Hops), plan.HopBins, plan.BinHz, plan.FFTSize, every)
	if plan.BinHz < r.BinHz {
		hopHz := float64(plan.HopBins) * plan.BinHz
		s += fmt.Sprintf("power: bins are %.0f S/s ÷ %d = %.1f Hz (the largest width not over the %.0f Hz asked for); "+
			"each hop keeps the centre %d of %d bins (%.1f kHz, -crop %.2f), so a CSV line has %d values\n",
			plan.SampleRateHz, plan.FFTSize, plan.BinHz, r.BinHz,
			plan.HopBins, plan.FFTSize, hopHz/1e3, 1-float64(plan.HopBins)/float64(plan.FFTSize), plan.HopBins)
	}
	return s
}

// powerSchedule is when sweeps run: one per every, until stopAfter has
// elapsed (0 = never) or after one sweep when single is set.
type powerSchedule struct {
	every     time.Duration
	stopAfter time.Duration
	single    bool
	// dcReport prints every hop's DC line measurements (-dc-report).
	dcReport bool
	// fixedGain says the tuner's gain does not change during a hop (a fixed
	// -gain, or the AGC's gain held per hop), so a DC line left after the
	// removal is not put down to an AGC.
	fixedGain bool
	// heldGain, when set, reports the gain (tenths of a dB) held for the hop
	// tuned to centerHz, for -dc-report.
	heldGain func(centerHz uint64) (tenthDB int, ok bool)
	// link says how IQ reaches `power` from the SDR, for the note on a
	// sweep the SDR could not deliver in full (#1230).
	link powerLink
}

// powerLink is how IQ reaches `power`: over the network (iiod, rtl_tcp) at
// wireBits per complex sample, or from a local USB SDR (wireBits 0), or as
// separate bursts of burstSamples (an ESP-SDR board).
type powerLink struct {
	network      bool
	wireBits     float64
	burstSamples int
}

// powerLinkFor names the link for the source flags: iiod sends two 16-bit
// words per sample, rtl_tcp two bytes. (An ESP32-S31 sends about 17.2 bits
// a sample on the wire: two bytes and its packets' headers.)
func powerLinkFor(rtlTCP, iioAddr string) powerLink {
	switch {
	case iioAddr != "":
		return powerLink{network: true, wireBits: 32}
	case rtlTCP != "":
		return powerLink{network: true, wireBits: 16}
	}
	return powerLink{}
}

// powerGainDevice is a tuner `power` can hand back to its AGC (SetGain(-1))
// and freeze at the AGC's gain (sdr.GainHolder).
type powerGainDevice interface {
	SetGain(tenthDB int) error
	sdr.GainHolder
}

// gainHoldSource holds a tuner's automatic gain still for each hop of a sweep
// (#1230). A zero-IF tuner's DC offset moves when its gain does, and the
// sweep removes only an offset that stands still. On the reporter's PlutoSky
// (AD9361) the AGC kept stepping in hops with two stations of nearly equal
// strength, and those hops kept the line; the same sweep at a fixed -gain 400
// came out clean in every hop. A fixed gain is one gain for the whole band,
// though: here the AGC picks each hop's gain after the retune, as before, and
// that gain is then held while the hop integrates.
//
// Tune hands the gain back to the AGC, retunes (the source's settle discards
// the transient while the AGC converges), holds the AGC's gain, and discards
// flushFor more of the stream: the samples that straddled the switch.
type gainHoldSource struct {
	src      *powerIQSource
	dev      powerGainDevice
	flushFor time.Duration
	notes    io.Writer

	off  bool // holding failed once; the sweep runs with the AGC
	held map[uint64]int
}

func (g *gainHoldSource) Tune(centerHz uint64) error {
	if !g.off {
		if err := g.dev.SetGain(-1); err != nil {
			g.giveUp(err)
		}
	}
	if err := g.src.Tune(centerHz); err != nil {
		return err
	}
	if g.off {
		return nil
	}
	t, err := g.dev.HoldGain()
	if err != nil {
		g.giveUp(err)
		_ = g.dev.SetGain(-1)
		return nil
	}
	g.held[centerHz] = t
	g.src.flush(g.flushFor)
	return nil
}

// TuneSameGain retunes for a hop's second look (-dc-check) and leaves the
// gain held for the hop where it is, so both are measured at one gain.
func (g *gainHoldSource) TuneSameGain(centerHz uint64) error {
	return g.src.Tune(centerHz)
}

func (g *gainHoldSource) Capture(ctx context.Context, n int) ([]complex64, error) {
	return g.src.Capture(ctx, n)
}

func (g *gainHoldSource) TunedFrequency() (float64, error) {
	return g.src.TunedFrequency()
}

// gainAt is the gain held for the hop tuned to centerHz, for -dc-report.
func (g *gainHoldSource) gainAt(centerHz uint64) (int, bool) {
	t, ok := g.held[centerHz]
	return t, ok && !g.off
}

func (g *gainHoldSource) giveUp(err error) {
	if g.off {
		return
	}
	g.off = true
	if g.notes != nil {
		fmt.Fprintf(g.notes, "power: note — could not hold the AGC's gain for each hop (%v); sweeping with the AGC running, so its gain steps can leave the tuner's DC line in a hop (a fixed -gain avoids that)\n", err)
	}
}

// powerSweepSource is the source a sweep drives: src itself, or, with an
// automatic gain (gainTenthDB < 0) on a tuner that can hold it, src behind a
// gainHoldSource (returned too, nil otherwise).
func powerSweepSource(src *powerIQSource, dev sdr.Device, gainTenthDB int, settle time.Duration, notes io.Writer) (powersweep.Source, *gainHoldSource) {
	if gainTenthDB >= 0 {
		return src, nil
	}
	gd, ok := dev.(powerGainDevice)
	if !ok {
		return src, nil
	}
	g := &gainHoldSource{src: src, dev: gd, flushFor: settle, notes: notes, held: map[uint64]int{}}
	return g, g
}

// newPowerIQSource opens the device's IQ stream for `power`. Falling behind
// real time is expected there on a slow CPU (each hop integrates what it can
// within its time budget, and runPowerSweeps says so once), so the stream's
// per-second "hunt: decode falling behind" WARN is silenced (#1230).
func newPowerIQSource(ctx context.Context, dev sdr.Device, rate uint32, settle time.Duration, log *slog.Logger) (*powerIQSource, error) {
	// power reads the tuning back after each hop and measures a moved hop
	// again (powersweep.TuneReader). A device that tuned itself back while
	// streaming would hide the move, and the measurement of the other
	// program's frequency would be kept: turn that off here.
	if w, ok := dev.(sdr.RetuneWatcher); ok {
		w.WatchRetunes(false)
	}
	src, err := newDeviceIQSource(ctx, dev, rate, log)
	if err != nil {
		return nil, err
	}
	src.settle = settle
	src.quietDrops = true
	if tr, ok := dev.(sdr.TuneReader); ok {
		src.readTune = tr.TunedFrequency
	}
	return &powerIQSource{src}, nil
}

// powerIQSource is the IQ source `power` sweeps: a streamIQSource whose Tune
// takes 64-bit Hz (powersweep.Source), so a hop above 4.29 GHz reaches a
// receiver that tunes there (a HackRF, an ESP32-C5).
type powerIQSource struct{ *streamIQSource }

// Tune retunes to centerHz and discards what was captured before.
func (s *powerIQSource) Tune(centerHz uint64) error { return s.tuneHz(centerHz) }

// powerTuneTop is the highest frequency power may tune dev to: the top of its
// 64-bit range (sdr.WideFreqRanger), else 4294.967295 MHz for a driver
// tuned only through SetCenterFreq, else no limit (0).
func powerTuneTop(dev sdr.Device) uint64 {
	if w, ok := dev.(sdr.WideFreqRanger); ok {
		_, hi := w.FreqRangeHz()
		return hi
	}
	if _, ok := dev.(sdr.WideTuner); !ok {
		return sdr.MaxNarrowTuneHz
	}
	return 0
}

// powerRangeCheck refuses, before the first tune, a plan with a hop above
// what the SDR can be tuned to, or below the bottom of a 64-bit range. A
// 32-bit FreqRange is not checked: sweeps near its edges ran before this
// check existed, and the driver refuses a tune it cannot make.
func powerRangeCheck(dev sdr.Device, plan powersweep.Plan) error {
	if len(plan.Hops) == 0 {
		return nil
	}
	first, last := plan.Hops[0].CenterHz, plan.Hops[len(plan.Hops)-1].CenterHz
	lo := uint64(0)
	if w, ok := dev.(sdr.WideFreqRanger); ok {
		lo, _ = w.FreqRangeHz()
	}
	hi := powerTuneTop(dev)
	if first >= lo && (hi == 0 || last <= hi) {
		return nil
	}
	if hi == sdr.MaxNarrowTuneHz && lo == 0 {
		return fmt.Errorf("-f needs the SDR tuned up to %.6f MHz, but the %s driver tunes only up to 4294.967295 MHz in GopherTrunk",
			float64(last)/1e6, dev.Info().Driver)
	}
	return fmt.Errorf("-f needs the SDR tuned from %.6f to %.6f MHz, but it tunes %.6f to %.6f MHz",
		float64(first)/1e6, float64(last)/1e6, float64(lo)/1e6, float64(hi)/1e6)
}

// powerIntegration splits one sweep interval across its hops: each hop may
// spend its share of the interval, less the retune settle, integrating, and
// asks for the samples real time delivers in that time. On a CPU that cannot
// FFT every sample in real time the budget ends the hop first, so sweeps keep
// to the interval instead of stretching (#1230).
//
// The request must leave the settle out too. It used to ask for the whole
// share (every/hops × rate) while the settle had already spent 50 ms of it, so
// no hop could ever fill it: an idle PC integrated 98 % (rtl_tcp's 250 ms
// settle: 90 %) and runPowerSweeps blamed the CPU.
func powerIntegration(every time.Duration, rate uint32, hops int, settle time.Duration) powersweep.Integration {
	window := every / time.Duration(hops)
	in := powersweep.Integration{Samples: int(window.Seconds() * float64(rate))}
	if b := window - settle; b > 0 {
		in.Budget = b
		in.Samples = int(b.Seconds() * float64(rate))
	}
	return in
}

// powerSecondLookShare is the second look's integration as a fraction of
// the hop's own (powersweep's secondLookShare).
const powerSecondLookShare = 4

// powerReserveSecondLook makes room in each hop's share of the interval
// for a second look (-dc-check): one more retune settle, and an
// integration a quarter as long as the hop's own. The hop's own budget
// becomes four fifths of what is left, so a sweep in which every hop is
// looked at twice still keeps to -i.
func powerReserveSecondLook(in powersweep.Integration, rate uint32, settle time.Duration) powersweep.Integration {
	in.CheckDC = true
	if b := (in.Budget - settle) * powerSecondLookShare / (powerSecondLookShare + 1); b > 0 {
		in.Budget = b
		in.Samples = int(b.Seconds() * float64(rate))
	}
	return in
}

// powerNoSecondLookNote says why -dc-check does nothing on a plan whose
// hops are too narrow for it.
func powerNoSecondLookNote(plan powersweep.Plan) string {
	return fmt.Sprintf("power: note — -dc-check is not taken: a second look needs hops of 64 bins or more and these have %d "+
		"(a smaller bin size in -f, or a higher -rate, gives more).\n", plan.HopBins)
}

// powerSlowCPUFraction is how much of its request a sweep must integrate
// before runPowerSweeps says it fell short. A hop that keeps up with real
// time still ends a little short of it: the budget is checked once per capture
// block (~27 ms at 2.4 MS/s) and the clock starts after a retune that costs a
// few ms of USB or network I/O. A CPU that genuinely falls behind (the #1230
// phones FFT at about half real time) lands far below.
const powerSlowCPUFraction = 0.9

// runPowerSweeps runs sweeps on sched, writing (and flushing) each one's rows
// as it completes so a long log can be tailed and a Ctrl-C loses at most the
// sweep in progress. A sweep that integrates clearly fewer samples than asked
// (under powerSlowCPUFraction) prints a note to notes, once per cause.
//
// drops, when non-nil, counts the IQ chunks dropped between the dongle and the
// FFT so far, and settles the cause. A hop's source queue is emptied on every
// retune and holds about 0.2 s of IQ, so an FFT under 90 % of real time falls
// further behind than that within a hop and drops chunks: a short sweep with
// drops is the CPU. One with none got every sample the dongle delivered, so
// the dongle (its USB link or driver) delivered fewer than its rate. Without
// that split, the S5 in #1230 was told its CPU could not keep up when only
// the first three hops of its first sweep came up short and every later hop
// filled. Without drops (nil) a short sweep is put down to the CPU, as before.
func runPowerSweeps(ctx context.Context, src powersweep.Source, plan powersweep.Plan, in powersweep.Integration,
	sched powerSchedule, w *bufio.Writer, notes io.Writer, now func() time.Time, sleep func(context.Context, time.Duration) error,
	drops func() uint64) error {
	if in.Now == nil {
		in.Now = now
	}
	start := now()
	var notedCPU, notedSource, notedDC, notedCheck bool
	var lastDrops uint64
	if drops != nil {
		lastDrops = drops()
	}
	for sweep := 1; ; sweep++ {
		t0 := now()
		rows, err := powersweep.Sweep(ctx, src, plan, in, t0)
		if err != nil {
			return err
		}
		var dropped uint64
		if drops != nil {
			d := drops()
			dropped, lastDrops = d-lastDrops, d
		}
		if notes != nil {
			got, want := sweepSamples(rows), len(rows)*in.Samples
			if pct := 100 * float64(got) / float64(want); float64(got) < powerSlowCPUFraction*float64(want) {
				switch {
				case drops == nil || dropped > 0:
					if !notedCPU {
						notedCPU = true
						fmt.Fprintf(notes, "power: note — the FFT can't keep up with %.0f S/s on this CPU, so each hop of sweep %d averaged "+
							"%.0f%% of the samples real time delivers, to keep sweeps on the -i schedule%s. The CSV's samples column has each hop's "+
							"count. A lower -rate (e.g. 1024000) needs less CPU.\n",
							plan.SampleRateHz, sweep, pct, droppedClause(dropped))
					}
				default:
					if !notedSource {
						notedSource = true
						if sched.link.burstSamples > 0 {
							fmt.Fprint(notes, powerBurstNote(sweep, pct, plan, sched.link.burstSamples))
						} else {
							fmt.Fprint(notes, powerShortSourceNote(sweep, pct, plan, sched.link))
						}
					}
				}
			}
		}
		if notes != nil {
			if sched.dcReport {
				for i, row := range rows {
					line := powerDCReportLine(row, plan)
					if sched.heldGain != nil && i < len(plan.Hops) {
						if g, ok := sched.heldGain(plan.Hops[i].CenterHz); ok {
							line += fmt.Sprintf("; gain held at %.0f dB", float64(g)/10)
						}
					}
					fmt.Fprintln(notes, line)
				}
			}
			if note := powerDCLineNote(sweep, rows, plan, sched.fixedGain); note != "" && !notedDC {
				notedDC = true
				fmt.Fprint(notes, note)
			}
			if note := powerDCCheckNote(sweep, rows, plan); note != "" && !notedCheck {
				notedCheck = true
				fmt.Fprint(notes, note)
			}
		}
		if err := powersweep.WriteCSV(w, rows); err != nil {
			return err
		}
		if err := w.Flush(); err != nil {
			return err
		}
		if sched.single {
			return nil
		}
		next := t0.Add(sched.every)
		if sched.stopAfter > 0 && !next.Before(start.Add(sched.stopAfter)) {
			return nil
		}
		if err := sleep(ctx, next.Sub(now())); err != nil {
			return err
		}
	}
}

// powerHopCentreHz is the frequency a row's hop was tuned to: the bin
// HopBins/2 of the row, whether or not a short last row reaches it.
func powerHopCentreHz(row powersweep.Row, plan powersweep.Plan) float64 {
	return row.LowHz + float64(plan.HopBins/2)*row.StepHz
}

// powerDCLineNote is what `power` says, once per run, when the removal of
// the tuner's DC line left a line of its shape at the centre of some hops
// (#1230: the v1.4.1 retest on a PlutoSky still showed it in the busy hops,
// with nothing to say why). It is empty when no hop of the sweep has one.
//
// The removal takes out what stands still from frame to frame. A line is
// left when the tuner's offset moved during the hop (an AGC stepping its
// gain moves it), and also when a narrowband signal sits exactly on the
// hop's centre; the spectrum cannot tell which, so the note names both and
// what to do about each.
func powerDCLineNote(sweep int, rows []powersweep.Row, plan powersweep.Plan, fixedGain bool) string {
	var at []string
	var worst float64
	filled := false
	for _, row := range rows {
		// A hop that was looked at a second time has its answer.
		if row.DC.Finding != powersweep.DCLineLeft || row.DC.Second != powersweep.DCSecondNone {
			continue
		}
		at = append(at, fmt.Sprintf("%.4f", powerHopCentreHz(row, plan)/1e6))
		worst = math.Max(worst, row.DC.LeftDB)
		filled = filled || row.DC.Filled
	}
	if len(at) == 0 {
		return ""
	}
	where := strings.Join(at, ", ")
	if len(at) > 4 {
		where = strings.Join(at[:4], ", ") + ", …"
	}
	if filled {
		return fmt.Sprintf("power: note — sweep %d: a line the shape of the tuner's DC line was left at the centre of %d of %d hops "+
			"(%s MHz; up to %.1f dB over the bins beside it) and is filled in from those bins (-fill-dc). "+
			"A narrowband signal exactly on a hop's centre is filled in with it: -dc-check measures those hops a second time "+
			"with the tuner moved, and keeps what is on the air. -dc-report prints what each hop measured.\n",
			sweep, len(at), len(rows), where, worst)
	}
	agc := " (an AGC changing its gain does that: a fixed -gain keeps it still)"
	if fixedGain {
		agc = ""
	}
	return fmt.Sprintf("power: note — sweep %d: after the tuner's DC line was removed, a line of its shape is still at the centre of "+
		"%d of %d hops (%s MHz; up to %.1f dB over the bins beside it). Either the tuner's offset moved while those hops were measured%s, "+
		"or a narrowband signal sits exactly on a hop's centre. "+
		"-dc-check measures those hops a second time with the tuner moved and says which it is. "+
		"-fill-dc fills those three bins in from the bins beside them, as rtl_power does. -dc-report prints what each hop measured.\n",
		sweep, len(at), len(rows), where, worst, agc)
}

// powerDCCheckNote is what `power` says, once per run, about the second
// looks of a sweep (-dc-check): which hop centres hold something that is
// on the air, and which held only the tuner's own line. It is empty when
// no hop of the sweep was looked at twice.
//
// The #1230 reporter had no way to check a "signal on the centre" verdict
// but another receiver and his ears, and weak stations a few dB over the
// floor are not heard that way. This puts the measurement next to the
// verdict.
func powerDCCheckNote(sweep int, rows []powersweep.Row, plan powersweep.Plan) string {
	var onAir, tuner []string
	looked := 0
	for _, row := range rows {
		d := row.DC
		if d.Second == powersweep.DCSecondNone {
			continue
		}
		looked++
		mhz := powerHopCentreHz(row, plan) / 1e6
		switch {
		case d.Second == powersweep.DCSecondOnAir:
			onAir = append(onAir, fmt.Sprintf("%.4f MHz (%+.1f dB)", mhz, d.SecondOverDB))
		case d.Finding != powersweep.DCClean:
			// A line that was removed outright with nothing on the air
			// under it is every hop of an ordinary sweep: not listed.
			tuner = append(tuner, fmt.Sprintf("%.4f MHz", mhz))
		}
	}
	if looked == 0 {
		return ""
	}
	list := func(at []string) string {
		if len(at) > 8 {
			return strings.Join(at[:8], ", ") + ", …"
		}
		return strings.Join(at, ", ")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "power: note — sweep %d: %d of %d hops had something at their centre and were measured a second time with the tuner %.4f MHz away (-dc-check).",
		sweep, looked, len(rows), plan.SecondLookShiftHz()/1e6)
	if len(onAir) > 0 {
		fmt.Fprintf(&b, " On the air (by how far it stands over the bins around it): %s.", list(onAir))
	} else {
		b.WriteString(" Nothing on the air was found at any of them.")
	}
	if len(tuner) > 0 {
		fmt.Fprintf(&b, " The tuner's own, not on the air: %s.", list(tuner))
	}
	if len(onAir)+len(tuner) > 0 {
		b.WriteString(" The centre bins of those hops are the second measurement's.")
	}
	b.WriteString(" -dc-report prints every sweep's.\n")
	return b.String()
}

// powerDCReportLine is one hop's line of -dc-report: what was removed as
// the tuner's DC line, what was left at the centre, and how that behaves
// from one FFT frame to the next. Posted back from a field run, it tells a
// moving offset (alike from frame to frame, no turn) from a carrier off the
// centre (a steady turn) without a capture.
func powerDCReportLine(row powersweep.Row, plan powersweep.Plan) string {
	head := fmt.Sprintf("power: dc %.4f–%.4f MHz (centre %.4f):", row.LowHz/1e6, row.HighHz/1e6, powerHopCentreHz(row, plan)/1e6)
	d := row.DC
	if !d.Measured {
		return head + " not measured"
	}
	still := "nothing stood still"
	if !math.IsInf(d.StillDB, -1) {
		still = fmt.Sprintf("%.1f dBFS stood still and was removed", d.StillDB)
	}
	turnHz := d.PhaseRad / (2 * math.Pi) * plan.SampleRateHz / float64(plan.FFTSize)
	s := fmt.Sprintf("%s %s; centre %+.1f dB over the bins beside it, shape %.2f, alike %.2f, turn %+.1f° a frame (%+.0f Hz): %s",
		head, still, d.LeftDB, d.Shape, d.Coherence, d.PhaseRad*180/math.Pi, turnHz, d.Finding)
	if d.Filled {
		s += ", filled in"
	}
	if d.Second != powersweep.DCSecondNone {
		dir := "higher"
		if d.SecondShiftHz < 0 {
			dir = "lower"
		}
		verdict := "nothing stands there, so what the centre held was the tuner's"
		if d.Second == powersweep.DCSecondOnAir {
			verdict = "it stands there too, so it is on the air"
		}
		s += fmt.Sprintf("; second look, tuned %.4f MHz %s: %+.1f dB over the bins around it: %s",
			math.Abs(d.SecondShiftHz)/1e6, dir, d.SecondOverDB, verdict)
	}
	return s
}

// droppedClause names the IQ chunks a short sweep dropped, for the slow-CPU
// note; it is empty when the count is unknown.
func droppedClause(n uint64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d IQ chunks dropped)", n)
}

// sweepSamples is the number of IQ samples a sweep's rows integrated.
func sweepSamples(rows []powersweep.Row) int {
	n := 0
	for _, r := range rows {
		n += r.Samples
	}
	return n
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// parsePowerDuration reads a bare number as seconds (rtl_power's -i / -e)
// and anything else as a Go duration ("500ms", "1m30s").
func parsePowerDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		return time.Duration(f * float64(time.Second)), nil
	}
	return time.ParseDuration(s)
}

// iqStreamEnded explains an IQ stream that stopped before the command was
// done. A closed channel says only that it ended, so `power` printed a bare
// "unexpected EOF" and `wmbus` exited silently when the reporter's rtl_tcp
// driver app dropped the session (#1230, #1256); the device's own reason
// (sdr.StreamErr: the server hung up, after how long and how much IQ) is
// what the operator can act on. Without one, fallback is returned as is.
func iqStreamEnded(dev sdr.Device, fallback error) error {
	if err := sdr.StreamErr(dev); err != nil {
		return fmt.Errorf("IQ stream ended: %w", err)
	}
	return fallback
}

// openPowerDevice opens the rtl_tcp server at addr when given, the Pluto-style
// board whose iiod is at iioAddr when given (issue #1329; the #1230 reporter's
// `sdr.iio` config does nothing here, since the one-shot tools read no config
// file), else the local SDR matching serial. It returns the device and a name
// for the banner. openSourceDevice also takes an ESP-SDR board.
func openPowerDevice(addr, iioAddr, serial string, log *slog.Logger) (sdr.Device, string, error) {
	return openSourceDevice(sdrSource{rtlTCP: addr, iio: iioAddr, serial: serial}, log)
}

// powerShortSourceNote explains a sweep that integrated fewer samples than
// real time delivers while the FFT kept up: the SDR delivered less than its
// rate. The #1230 reporter's PlutoSky over iiod delivered 48-51 % of
// 4.8 MS/s in every run, which is a link carrying ~74 Mbit/s of 16-bit IQ
// where 154 are needed; the old note blamed "a USB link or driver" on a
// board reached over the network, and did not say that the levels are
// unaffected or which rate fits.
func powerShortSourceNote(sweep int, pct float64, plan powersweep.Plan, link powerLink) string {
	delivered := plan.SampleRateHz * pct / 100
	var b strings.Builder
	fmt.Fprintf(&b, "power: note — sweep %d integrated %.0f%% of the samples real time delivers at %.0f S/s, "+
		"but no IQ was dropped on the way to the FFT, so the CPU kept up: the SDR delivered about %.2f MS/s. ",
		sweep, pct, plan.SampleRateHz, delivered/1e6)
	if link.network && link.wireBits > 0 {
		fmt.Fprintf(&b, "Over the network that is %.0f Mbit/s of IQ, and %.2f MS/s needs %.0f Mbit/s: the link to the SDR "+
			"(Wi-Fi, 100 Mbit Ethernet, a USB network link) is the usual limit, and the samples it could not carry are lost at the SDR. ",
			delivered*float64(link.wireBits)/1e6, plan.SampleRateHz/1e6, plan.SampleRateHz*float64(link.wireBits)/1e6)
	} else {
		b.WriteString("Its USB link or driver delivered fewer samples than its rate. ")
	}
	b.WriteString("The levels are not affected: each hop averaged fewer FFT frames. ")
	fmt.Fprintf(&b, "Any -rate up to about %.1f MS/s fits", delivered/1e6)
	if r, n := powerFittingRate(plan, delivered); r > 0 && n >= powersweep.MinFFTSize {
		fmt.Fprintf(&b, "; -rate %.0f keeps the same %.1f Hz bins (%d-point FFT) over %.0f× as many hops",
			r, plan.BinHz, n, plan.SampleRateHz/r)
	}
	b.WriteString(". ")
	b.WriteString("The CSV's samples column has each hop's count.\n")
	return b.String()
}

// powerFittingRate halves the plan's rate until it is no more than what the
// SDR delivered, and returns it with the FFT size that keeps the plan's bin
// width at that rate; 0 when no halving above powerMinSuggestedRate fits.
func powerFittingRate(plan powersweep.Plan, delivered float64) (rate float64, fftSize int) {
	r, n := plan.SampleRateHz, plan.FFTSize
	for r > delivered {
		r, n = r/2, n/2
		if r < powerMinSuggestedRate {
			return 0, 0
		}
	}
	return r, n
}

// powerMinSuggestedRate is the lowest rate the note suggests; below it a
// sweep needs so many hops that suggesting a rate stops being useful.
const powerMinSuggestedRate = 250_000
