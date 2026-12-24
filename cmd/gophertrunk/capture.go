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
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/gtbundle"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/ccdecoder"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/siglab"
)

// runCapture is the entry point for `gophertrunk capture`. It opens a live
// SDR directly (not through the daemon's pool), records the requested number
// of seconds of raw IQ to a GNU Radio cfile (interleaved little-endian
// float32) or the rtl_sdr-native unsigned-8-bit shape, and writes a siglab
// metadata sidecar so the capture is a drop-in fixture for the
// replay/analyze/test subcommands and the samples/ acceptance harness.
//
// Unlike the daemon's --iq-capture flag — which taps a control SDR already in
// the running pool (issue #402) — this is a standalone one-shot for grabbing a
// capture off a dedicated dongle without bringing the whole daemon up. Both
// paths stream chunk-by-chunk through siglab's shared capture encoder.
func runCapture(args []string) {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	verboseFlag := fs.Bool("verbose-errors", false, "print full error chain + stack on failures")
	serial := fs.String("serial", "", "SDR serial to capture from (default: the sole enumerated device)")
	rtlTCP := fs.String("rtltcp", "", "host:port of an rtl_tcp server to capture from instead of a local SDR (e.g. an rtl_tcp driver app on a phone)")
	iioAddr := fs.String("iio", "", "address of a Pluto / PlutoSky board's iiod (e.g. 192.168.2.1) to capture from instead of a local SDR")
	espsdrPort := fs.String("espsdr", "", espsdrFlagHelp)
	espsdrGPIO := fs.String("gpio", "", espsdrGPIOFlagHelp)
	freq := fs.Uint64("freq", 0, "centre frequency in Hz (required); above 4294967295 only on an SDR that tunes there (a HackRF, an ESP32-C5)")
	sampleRate := fs.Uint("sample-rate", 2_400_000, "sample rate in Hz")
	gain := fs.Int("gain", -1, "tuner gain in tenths of a dB (-1 selects automatic gain control)")
	ppm := fs.Float64("ppm", 0, "frequency-correction in PPM (a fraction only on a driver that takes one, such as an ESP-SDR board)")
	seconds := fs.Float64("seconds", 10, "capture length in seconds (required, > 0)")
	out := fs.String("out", "capture.cfile", "output capture path")
	format := fs.String("format", "f32", "capture sample format: u8 | f32 | cs16 | wav | flac (f32 = GNU Radio cfile; cs16 = headerless 16-bit raw; wav = cs16 body in a RIFF container; flac = lossless compressed cs16, typically 30-50% smaller)")
	centerHz := fs.Uint64("center", 0, "narrowband slice centre in Hz (default: -freq); with -bandwidth, carves a channel from the captured wideband without retuning")
	bandwidthHz := fs.Uint("bandwidth", 0, "narrowband slice bandwidth in Hz; when > 0 the capture is decimated to ~this rate around -center (must fit inside -freq ± sample-rate/2)")
	centersList := fs.String("centers", "", "comma-separated narrowband slice centres in Hz; with -bandwidth, records one SAMPLE-SYNCHRONOUS slice per centre from the same stream (two IPSC repeaters, a P25 control channel + voice channels): -out names the files with a -<MHz>MHz suffix each, and the sidecars share a capture_group. Mutually exclusive with -center / -decimate / -bundle")
	decimate := fs.Uint("decimate", 0, "integer software-decimation factor: record the full band anti-alias decimated to sample-rate/decimate (a manageable long capture off a source like the USRP B210 whose hardware rate floor is ~1 MS/s). Mutually exclusive with -bandwidth")
	protocol := fs.String("protocol", "", "protocol name written to the metadata sidecar (enables `test`; see `gophertrunk gen -list`)")
	source := fs.String("source", "", "free-text provenance written to the metadata sidecar")
	tune := fs.Float64("tune", 0, "fine software tune offset in Hz written to the metadata sidecar")
	autoTune := fs.Bool("auto-tune", false, "set auto_tune in the metadata sidecar")
	conjugate := fs.Bool("conjugate", false, "set conjugate (spectrum-inverted / I-Q-swapped front end) in the metadata sidecar")
	metaOut := fs.String("meta", "", "metadata sidecar path (default: <out stem>.metadata.json; \"none\" skips it)")
	bundleOut := fs.String("bundle", "", "also package the capture (+ metadata + a carved narrowband slice) into a GopherTrunk Bundle (.gtb.tar.gz) at this path")
	bundleIntent := fs.String("intent", "general", "bundle capture intent: cc-map | crypto | survey | general (sets the slice length)")
	bundleSigMF := fs.Bool("sigmf", false, "with -bundle, also emit a SigMF .sigmf-meta sidecar for the capture (interop with SigMF tooling)")
	listDevices := fs.Bool("list", false, "list the SDRs available to capture from and exit")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk capture — record raw IQ off a live SDR to a .cfile + metadata sidecar.

USAGE:
  gophertrunk capture -freq <hz> [-serial <s> | -rtltcp <host:port> | -iio <addr> | -espsdr <port|addr>] [-sample-rate <hz>] -seconds <n> -out <path>

EXAMPLES:
  # 30 s of P25 control-channel IQ at 2.4 MS/s → cfile + sidecar
  gophertrunk capture -freq 460000000 -sample-rate 2400000 -seconds 30 \
    -protocol p25 -out p25-cc.cfile

  # rtl_sdr-native u8 capture from a specific dongle
  gophertrunk capture -serial 00000001 -freq 453000000 -seconds 10 \
    -format u8 -out dmr.bin

  # Small 16-bit narrowband slice: carve a 50 kHz channel at 467.913 MHz out of
  # a 2.4 MS/s grab centred there — a shareable .raw a fraction of the full size
  gophertrunk capture -freq 467913000 -sample-rate 2400000 -seconds 30 \
    -center 467913000 -bandwidth 50000 -format cs16 -out cc.raw

  # Two IPSC repeaters as two small, sample-synchronous flac slices from one grab
  gophertrunk capture -freq 442800000 -sample-rate 2400000 -seconds 600 \
    -centers 442387500,443237500 -bandwidth 25000 -format flac -out ipsc.flac

  # USRP B210 (hardware rate floor ~1 MS/s): record the full band but software-
  # decimate ×5 → an alias-free 200 kS/s file, a fifth the size, still replayable
  gophertrunk capture -freq 467913000 -sample-rate 1000000 -seconds 60 \
    -decimate 5 -format cs16 -protocol tetra -out cc.raw

  # Through an rtl_tcp server, e.g. an rtl_tcp driver app on an Android phone
  gophertrunk capture -rtltcp 127.0.0.1:1234 -freq 868950000 -sample-rate 1600000 \
    -seconds 30 -format u8 -out meters.cu8

  # 64 bursts at 2440 MHz from an ESP32 board running the ESP-SDR firmware: the
  # file holds the bursts back to back, not a continuous recording (the sidecar's
  # burst_samples says how long each is; not tested on hardware yet)
  gophertrunk capture -espsdr /dev/ttyACM0 -freq 2440000000 -format cs16 -out ism.raw

  # List the SDRs this binary can capture from
  gophertrunk capture -list

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	resolveVerbose(*verboseFlag, false)
	rep := newReporter("capture")

	if *listDevices {
		infos, errs := sdr.EnumerateAll()
		for _, in := range infos {
			fmt.Printf("%s\t%s\t%s\n", in.Serial, in.Driver, in.Product)
		}
		if len(infos) == 0 {
			fmt.Fprintln(os.Stderr, "capture: no SDRs found")
			for _, e := range errs {
				fmt.Fprintf(os.Stderr, "  driver error: %v\n", e)
			}
		}
		return
	}

	if *freq == 0 {
		fs.Usage()
		rep.Fatalf(2, "-freq is required")
	}
	if *seconds <= 0 {
		fs.Usage()
		rep.Fatalf(2, "-seconds must be > 0")
	}
	sampleFormat, err := siglab.ParseSampleFormat(*format)
	if err != nil {
		rep.Fatal(2, err)
	}

	var (
		dev  sdr.Device
		info sdr.Info
	)
	if *rtlTCP != "" || *iioAddr != "" || *espsdrPort != "" || *espsdrGPIO != "" {
		// Same opener as `power` / `wmbus`: on a phone the dongle is only
		// reachable through an rtl_tcp driver app (#1256), a Pluto /
		// PlutoSky only through its own iiod (#1329), an ESP-SDR board
		// through its serial port.
		log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
		dev, _, err = openSourceDevice(sdrSource{rtlTCP: *rtlTCP, iio: *iioAddr, espsdr: *espsdrPort, serial: *serial, gpio: *espsdrGPIO}, log)
		if err == nil {
			info = dev.Info()
		}
	} else {
		dev, info, err = openCaptureDevice(*serial)
		err = noSDRWithConfigHint("capture", err)
	}
	if err != nil {
		rep.Fatal(1, err)
	}
	defer closeSDRBounded(dev, sdrCloseTimeout, os.Stderr, "capture")

	burst, isESP, isBurst, err := espSourceAt(dev, explicitFlags(fs)["sample-rate"], uint32(*sampleRate))
	if err != nil {
		rep.Fatal(1, err)
	}
	if isBurst {
		if err := burstCaptureSettings(explicitFlags(fs), burst, sampleRate, seconds,
			*bandwidthHz > 0 || *decimate > 1 || *centersList != "" || *bundleOut != ""); err != nil {
			rep.Fatal(2, err)
		}
		fmt.Fprint(os.Stderr, burstBanner("capture", burst.BurstSamples(), uint32(*sampleRate)))
	}
	if isESP {
		fmt.Fprint(os.Stderr, burstGainNote("capture", *gain))
	}
	if isESP && !isBurst {
		// An ESP32-S31 on the network streams at a handful of rates.
		espNetRate(dev, explicitFlags(fs)["sample-rate"], sampleRate)
	}

	if err := dev.SetSampleRate(uint32(*sampleRate)); err != nil {
		rep.Fatal(1, fmt.Errorf("set sample rate: %w", err))
	}
	// Some backends quantize the requested rate to what the hardware can do.
	// Record (and sidecar-stamp) the ACTUAL delivered rate, mirroring the
	// daemon's effectiveStreamRate — a capture labeled with the wrong rate
	// replays with a shifted symbol clock and every offset/ppm figure is off.
	hwRate, rateNote := captureEffectiveRate(dev, uint32(*sampleRate))
	if rateNote != "" {
		fmt.Fprintln(os.Stderr, rateNote)
	}
	if err := sdr.TuneHz(dev, *freq); err != nil {
		rep.Fatal(1, fmt.Errorf("set centre frequency: %w", err))
	}
	if *ppm != 0 {
		if err := setToolPPM(dev, *ppm); err != nil {
			rep.Fatal(1, fmt.Errorf("set ppm: %w", err))
		}
	}
	if err := dev.SetGain(*gain); err != nil {
		rep.Fatal(1, fmt.Errorf("set gain: %w", err))
	}

	// Ctrl-C ends the capture early but keeps whatever was written.
	ctx, stop := sdrStopContext("capture", os.Stderr)
	defer stop()

	// Count IQ chunks the driver drops while this capture runs. A dropped
	// chunk is a contiguous time gap in the recording — enough to slip a
	// downstream decoder's symbol clock and make the carrier appear to
	// "jump". The daemon's --iq-capture path already surfaces its drops
	// (iqcapture.go); this standalone path did not, so a corrupt capture was
	// silent to the operator. Install a device-scoped counter and warn at the
	// end if any dropped.
	drops := &captureDropCounter{serial: info.Serial}
	sdr.SetIQDropObserver(drops.observe)
	defer sdr.SetIQDropObserver(nil)

	stream, err := dev.StreamIQ(ctx)
	if err != nil {
		rep.Fatal(1, fmt.Errorf("start IQ stream: %w", err))
	}

	fmt.Printf("capture: %s[%s] @ %d Hz, %g MS/s → %s for %gs…\n",
		info.Driver, info.Serial, *freq, float64(hwRate)/1e6, *out, *seconds)

	if hint := captureSampleRateHint(hwRate, *protocol); hint != "" {
		fmt.Fprintln(os.Stderr, hint)
	}

	// Optional narrowband slice: decimate the captured wideband to a channel at
	// -center ± -bandwidth without retuning the SDR (the same DDC the daemon and
	// replay path use). The recorded rate + centre become the channel's.
	var ddc *ccdecoder.Downconverter
	recRate := float64(hwRate)
	recCenter := *freq
	if *bandwidthHz > 0 && *decimate > 1 {
		rep.Fatalf(2, "-bandwidth and -decimate are mutually exclusive (both decimate; pick one)")
	}
	if *decimate > 1 {
		// Full-band integer decimation: keep the whole captured span, just at
		// a lower rate. Same down-converter as the -bandwidth slice, targeted
		// at sample-rate/decimate with no tuning offset (centre stays -freq).
		ddc = ccdecoder.NewDownconverter(float64(hwRate), float64(hwRate)/float64(*decimate))
		recRate = ddc.OutRateHz()
		fmt.Printf("capture: software decimation ×%d → %.1f kHz effective rate\n",
			*decimate, recRate/1e3)
	} else if *bandwidthHz > 0 {
		center := *centerHz
		if center == 0 {
			center = *freq
		}
		offsetHz := int64(center) - int64(*freq)
		half := int64(hwRate) / 2
		if absInt64(offsetHz)+int64(*bandwidthHz)/2 > half {
			rep.Fatalf(2, "-center %d + -bandwidth %d falls outside the captured span %d ± %d Hz",
				center, *bandwidthHz, *freq, half)
		}
		ddc = ccdecoder.NewDownconverterWithOffset(float64(hwRate), float64(*bandwidthHz), float64(offsetHz))
		recRate = ddc.OutRateHz()
		recCenter = center
		fmt.Printf("capture: narrowband slice → centre %.4f MHz, %.1f kHz channel rate\n",
			float64(recCenter)/1e6, recRate/1e3)
	}

	// Several sample-synchronous slices (-centers): one DDC per centre, all
	// fed the same chunks, one file each. The single-output path above is the
	// one-slice case of this.
	slices := []captureCLISlice{{path: *out, center: recCenter, ddc: ddc}}
	if *centersList != "" {
		if *bandwidthHz == 0 || *centerHz != 0 || *decimate > 1 || *bundleOut != "" {
			rep.Fatalf(2, "-centers needs -bandwidth and excludes -center, -decimate and -bundle")
		}
		cs, err := parseCaptureCenters(*centersList)
		if err != nil {
			rep.Fatal(2, err)
		}
		slices = slices[:0]
		for _, c := range cs {
			offsetHz := int64(c) - int64(*freq)
			half := int64(hwRate) / 2
			if absInt64(offsetHz)+int64(*bandwidthHz)/2 > half {
				rep.Fatalf(2, "-centers %d + -bandwidth %d falls outside the captured span %d ± %d Hz",
					c, *bandwidthHz, *freq, half)
			}
			d := ccdecoder.NewDownconverterWithOffset(float64(hwRate), float64(*bandwidthHz), float64(offsetHz))
			recRate = d.OutRateHz()
			slices = append(slices, captureCLISlice{
				path:   captureSlicePath(*out, c),
				center: c,
				ddc:    d,
			})
		}
		recCenter = slices[0].center
		fmt.Printf("capture: %d sample-synchronous slices, %.1f kHz channel rate each:\n", len(slices), recRate/1e3)
		for _, sl := range slices {
			fmt.Printf("  %.4f MHz → %s\n", float64(sl.center)/1e6, sl.path)
		}
	}
	paths := make([]string, len(slices))
	ddcs := make([]*ccdecoder.Downconverter, len(slices))
	for i, sl := range slices {
		paths[i], ddcs[i] = sl.path, sl.ddc
	}
	started := time.Now()
	var idle time.Duration
	if isBurst {
		idle = captureBurstStall
	}
	writtenAll, probe, capErr := captureToFilesIdle(ctx, paths, sampleFormat, stream, hwRate, *seconds, ddcs, idle)
	written := writtenAll[0]
	if errors.Is(capErr, errCaptureStreamEnded) {
		if se := sdr.StreamErr(dev); se != nil {
			capErr = fmt.Errorf("%w: %w", capErr, se)
		}
	}
	if capErr != nil && !errors.Is(capErr, context.Canceled) {
		rep.Fatal(1, fmt.Errorf("capture: %w (wrote %d samples to %s)", capErr, written, *out))
	}
	if note := captureDeliveredNote(written, time.Since(started), recRate); note != "" && !isBurst {
		fmt.Fprintln(os.Stderr, note)
	}
	// Report the measured carrier offset (a ppm-measurement instrument in its
	// own right — issue #836), and warn if a corroborated offset is large
	// enough to prevent decode — the other half of the "capture won't lock"
	// story alongside dropped chunks. A carrier seen in only one probe window
	// is called out as transient instead of reported as a tuner error (#1143).
	consensus := carrierOffsetConsensus(probe.Windows(), recRate)
	if m := carrierOffsetMeasurement(consensus, recCenter); m != "" {
		fmt.Println(m)
	}
	if note := carrierOffsetInconclusiveNote(consensus); note != "" {
		fmt.Fprintln(os.Stderr, note)
	}
	if consensus.OK && math.Abs(consensus.OffsetHz) >= carrierOffsetWarnHz {
		fmt.Fprintln(os.Stderr, formatCarrierOffsetWarning(consensus.OffsetHz, offsetPPM(consensus.OffsetHz, recCenter)))
	}
	// Front-end overload (issue #836): a capture whose samples sit at the ADC
	// rail looks fine on disk and even "strong", but no receiver can decode a
	// clipped burst — say so here, where the operator can still fix the gain
	// and re-capture, rather than after a replay that "did NOT lock".
	if w := formatClipWarning(probe.ClipRatio(), *gain); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}
	// A slice keeps part of the span; say where the span's strongest signal
	// was, and warn when the slice missed it (#1261).
	var kept []spanSlice
	var span spanResult
	if *bandwidthHz > 0 {
		for _, sl := range slices {
			kept = append(kept, spanSlice{offsetHz: float64(int64(sl.center) - int64(*freq)), widthHz: float64(*bandwidthHz)})
		}
		span = probe.span.result(kept)
		info, warning := spanReport(span, *freq, kept)
		if info != "" {
			fmt.Println(info)
		}
		if warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
	}
	if d := drops.count(); d > 0 {
		// Loud + actionable: a dropped-chunk capture looks fine on disk but
		// decodes as a clock-slipping, carrier-jumping mess. The bottleneck is
		// almost always the drain not keeping up with the native rate — the DDC
		// (-bandwidth) decimation cost or slow storage — so the driver sheds
		// whole chunks.
		fmt.Fprintf(os.Stderr,
			"capture: WARNING — the SDR dropped %d IQ chunk(s) during this capture. "+
				"Each is a time gap that corrupts downstream decode (symbol-clock slip / carrier jumps). "+
				"Remedy: lower -sample-rate, drop or widen -bandwidth (the DDC decimation is CPU-heavy), "+
				"or write to faster storage; then re-capture.\n", d)
		if note := captureUSBPacketNote(dev); note != "" {
			fmt.Fprintln(os.Stderr, note)
		}
	}

	// Another program on a shared board (an iio board: iiod takes a retune
	// from any client) moved the tuner while the capture ran; the device
	// tuned it back, but the IQ in between is from the other frequency.
	var foreignRetunes uint64
	if w, ok := dev.(sdr.RetuneWatcher); ok {
		foreignRetunes = w.ForeignRetunes()
	}
	if foreignRetunes > 0 {
		fmt.Fprintf(os.Stderr,
			"capture: WARNING — another program retuned the SDR %d time(s) during this capture. "+
				"GopherTrunk tuned it back each time, but up to a few seconds of IQ before each was "+
				"received on the other program's frequency. Stop the other program and capture again. issue #1230\n",
			foreignRetunes)
	}

	var meta *siglab.Metadata
	var metaPath string
	group := ""
	if len(slices) > 1 {
		group = fmt.Sprintf("%x", started.UnixNano())
	}
	for i, sl := range slices {
		m := &siglab.Metadata{
			Protocol:     *protocol,
			Source:       *source,
			SampleRateHz: recRate,
			CenterFreqHz: sl.center,
			Format:       sampleFormat.String(),
			TuneHz:       *tune,
			AutoTune:     *autoTune,
			Conjugate:    *conjugate,
		}
		if isBurst {
			m.BurstSamples = burst.BurstSamples()
		}
		if *bandwidthHz > 0 {
			// The slice cannot show these, so the sidecar carries them
			// to whoever the file is sent to (#1261).
			m.Check = captureCheckFor(probe, span, *freq)
		}
		if foreignRetunes > 0 {
			if m.Check == nil {
				m.Check = captureCheckFor(probe, spanResult{}, *freq)
			}
			m.Check.ForeignRetunes = foreignRetunes
		}
		if group != "" {
			m.CaptureGroup = group
			m.CaptureGroupIndex = i
			m.CaptureGroupSize = len(slices)
			m.CaptureStartedAt = started.UTC().Format(time.RFC3339Nano)
		}
		mp := *metaOut
		switch {
		case strings.EqualFold(mp, "none"):
			mp = ""
		case mp == "" || len(slices) > 1:
			// A multi-slice grab always writes one sidecar per file; a
			// custom -meta path would name only one of them.
			mp = strings.TrimSuffix(sl.path, ext(sl.path)) + ".metadata.json"
		}
		if mp != "" {
			if err := siglab.WriteMetadata(mp, m); err != nil {
				rep.Fatal(1, fmt.Errorf("write metadata: %w", err))
			}
		}
		if mp != "" {
			fmt.Printf("capture: wrote %d samples → %s  (metadata → %s)\n", writtenAll[i], sl.path, mp)
		} else {
			fmt.Printf("capture: wrote %d samples → %s\n", writtenAll[i], sl.path)
		}
		if i == 0 {
			meta, metaPath = m, mp
		}
	}
	if *protocol == "" && metaPath != "" {
		fmt.Fprintln(os.Stderr, "capture: note — no -protocol set; sidecar is informational only (the `test` harness needs a protocol).")
	}

	if *bundleOut != "" {
		name := strings.TrimSuffix(baseName(*bundleOut), gtbundle.Ext)
		name = strings.TrimSuffix(strings.TrimSuffix(name, ".tar.gz"), ".gtb")
		if err := writeCaptureBundle(captureBundleParams{
			bundlePath:   *bundleOut,
			name:         name,
			intent:       gtbundle.CaptureIntent(*bundleIntent),
			capturePath:  *out,
			format:       sampleFormat,
			sampleRateHz: recRate,
			centerHz:     recCenter,
			tuneHz:       *tune,
			protocol:     *protocol,
			source:       *source,
			meta:         meta,
			emitSigMF:    *bundleSigMF,
		}); err != nil {
			rep.Fatal(1, fmt.Errorf("write bundle: %w", err))
		}
		fmt.Printf("capture: packaged → %s\n", *bundleOut)
	}
}

// captureEffectiveRate returns the sample rate the device will actually
// deliver, via the optional ActualSampleRate() extension (backends that model
// hardware rate quantization), plus an operator-facing note when it differs
// from the request. Backends without the extension deliver exactly the
// configured rate. The capture command never checked this, so a quantizing
// backend produced a file (and metadata sidecar) labeled with the wrong rate.
func captureEffectiveRate(dev sdr.Device, requested uint32) (uint32, string) {
	ar, ok := dev.(interface{ ActualSampleRate() (uint32, error) })
	if !ok {
		return requested, ""
	}
	actual, err := ar.ActualSampleRate()
	if err != nil || actual == 0 || actual == requested {
		return requested, ""
	}
	return actual, fmt.Sprintf("capture: note — the SDR quantized the sample rate to %d Hz (requested %d); "+
		"the recording and its metadata sidecar use the actual hardware rate.", actual, requested)
}

// openCaptureDevice enumerates the registered drivers and opens the device
// matching serial (or the sole device when serial is empty). Returns the open
// handle plus the chosen Info so the caller can report what it grabbed.
func openCaptureDevice(serial string) (sdr.Device, sdr.Info, error) {
	infos, errs := sdr.EnumerateAll()
	if len(infos) == 0 {
		if len(errs) > 0 {
			return nil, sdr.Info{}, fmt.Errorf("capture: no SDRs found (%v)", errs[0])
		}
		return nil, sdr.Info{}, errors.New("capture: no SDRs found")
	}
	var chosen sdr.Info
	if serial == "" {
		if len(infos) > 1 {
			return nil, sdr.Info{}, fmt.Errorf("capture: %d SDRs present; specify -serial (have: %s)", len(infos), serialsOf(infos))
		}
		chosen = infos[0]
	} else {
		found := false
		for _, in := range infos {
			if in.Serial == serial {
				chosen, found = in, true
				break
			}
		}
		if !found {
			return nil, sdr.Info{}, fmt.Errorf("capture: no SDR with serial %q (have: %s)", serial, serialsOf(infos))
		}
	}
	drv, err := sdr.DriverByName(chosen.Driver)
	if err != nil {
		return nil, sdr.Info{}, err
	}
	dev, err := drv.Open(chosen.Index)
	if err != nil {
		return nil, sdr.Info{}, fmt.Errorf("capture: open %s[%d]: %w", chosen.Driver, chosen.Index, err)
	}
	return dev, chosen, nil
}

// captureWriterDepth is how many sample chunks captureStreamSink buffers
// between the IQ-drain goroutine and the disk-writer goroutine. A
// storage-latency spike up to this many chunks is absorbed here instead of
// stalling the drain — which, on a live SDR, would make the driver shed whole
// IQ chunks (NotifyIQDrop), punching time gaps into the capture that slip a
// downstream decoder's symbol clock. Each entry is one post-DDC chunk (tens
// of KB for a narrowband slice), so this is trivial memory.
const captureWriterDepth = 256

// captureBufWriter is the disk write-buffer size. Batching many small chunk
// writes into one syscall keeps the writer goroutine from falling behind.
const captureBufWriter = 1 << 20 // 1 MiB

// captureToFile streams complex64 chunks from src, optionally decimates each
// chunk to a narrowband channel through ddc (nil = full band), encodes the
// result in the requested on-disk format with siglab's shared capture encoder,
// and writes to path until it has collected seconds*rate
// INPUT samples, the stream ends, ctx cancels, or a wall-clock safety deadline
// elapses. Returns the number of IQ samples written (post-decimation when ddc
// is set).
// captureToFile returns the samples written plus the carrier probe: the
// recorded (post-DDC) probe windows spread across the capture, which the
// caller FFTs for the carrier-offset consensus estimate, and the whole-capture
// ADC-rail clip count.
func captureToFile(ctx context.Context, path string, format siglab.SampleFormat, src <-chan []complex64, rate uint32, seconds float64, ddc *ccdecoder.Downconverter) (int64, *carrierProbe, error) {
	written, probe, err := captureToFiles(ctx, []string{path}, format, src, rate, seconds, []*ccdecoder.Downconverter{ddc})
	return written[0], probe, err
}

// captureCLISlice is one output of a `capture` run: its file, its RF centre
// and the down-converter that carves it (nil for the full band).
type captureCLISlice struct {
	path   string
	center uint64
	ddc    *ccdecoder.Downconverter
}

// parseCaptureCenters parses the -centers list (comma-separated Hz).
func parseCaptureCenters(list string) ([]uint64, error) {
	var out []uint64
	seen := map[uint64]bool{}
	for _, tok := range strings.Split(list, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		v, err := strconv.ParseUint(tok, 10, 64)
		if err != nil || v == 0 {
			return nil, fmt.Errorf("-centers: %q is not a frequency in Hz", tok)
		}
		if seen[v] {
			return nil, fmt.Errorf("-centers lists %d Hz twice", v)
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("-centers: no frequencies given")
	}
	return out, nil
}

// captureSlicePath names one slice of a multi-centre grab from the -out path:
// <stem>-<MHz>MHz<ext>, four decimals like every other frequency-bearing name
// in the tree (442.3875, 443.2375).
func captureSlicePath(out string, centerHz uint64) string {
	e := ext(out)
	return fmt.Sprintf("%s-%.4fMHz%s", strings.TrimSuffix(out, e), float64(centerHz)/1e6, e)
}

// captureToFiles records one file per (path, ddc) pair from ONE stream: every
// chunk is pushed through every down-converter in order, so the outputs are
// sample-synchronous (same chunks, identical DDCs ⇒ identical group delay).
// Container formats (wav, flac) stream through siglab.IQContainer, which
// owns the header and the finalize step (RIFF length patch / FLAC
// STREAMINFO), so a `capture -format wav|flac` file is a real container
// rather than a mislabeled headerless body; the headerless formats keep the
// historical byte-stream path. Returns the samples written per output.
func captureToFiles(ctx context.Context, paths []string, format siglab.SampleFormat, src <-chan []complex64, rate uint32, seconds float64, ddcs []*ccdecoder.Downconverter) ([]int64, *carrierProbe, error) {
	return captureToFilesIdle(ctx, paths, format, src, rate, seconds, ddcs, 0)
}

// captureToFilesIdle is captureToFiles with a stall timeout in place of the
// overall deadline when idle > 0 (see captureStreamSinks).
func captureToFilesIdle(ctx context.Context, paths []string, format siglab.SampleFormat, src <-chan []complex64, rate uint32, seconds float64, ddcs []*ccdecoder.Downconverter, idle time.Duration) ([]int64, *carrierProbe, error) {
	isContainer := format == siglab.FormatWAV || format == siglab.FormatFLAC
	outs := make([]captureOutput, len(paths))
	files := make([]*os.File, len(paths))
	finish := make([]func() error, len(paths))
	closeAll := func() error {
		var first error
		for i := range files {
			if files[i] == nil {
				continue
			}
			if finish[i] != nil {
				if err := finish[i](); err != nil && first == nil {
					first = err
				}
			}
			if err := files[i].Close(); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	for i, path := range paths {
		f, err := os.Create(path)
		if err != nil {
			_ = closeAll()
			return make([]int64, len(paths)), nil, fmt.Errorf("create %s: %w", path, err)
		}
		files[i] = f
		outs[i].ddc = ddcs[i]
		if isContainer {
			// The container header carries the ON-DISK rate: the decimated
			// slice rate when a DDC is set, the full input rate otherwise.
			diskRate := rate
			if ddcs[i] != nil {
				diskRate = uint32(ddcs[i].OutRateHz() + 0.5)
			}
			cont, err := siglab.NewIQContainer(f, format, int(diskRate))
			if err != nil {
				_ = closeAll()
				return make([]int64, len(paths)), nil, fmt.Errorf("container %s: %w", path, err)
			}
			outs[i].sink = cont.Write
			finish[i] = func() error {
				if err := cont.Finalize(); err != nil {
					return fmt.Errorf("finalize: %w", err)
				}
				return nil
			}
		} else {
			bw := bufio.NewWriterSize(f, captureBufWriter)
			outs[i].sink = func(samples []complex64) error {
				_, err := bw.Write(siglab.EncodeCapture(samples, format))
				return err
			}
			finish[i] = func() error {
				if err := bw.Flush(); err != nil {
					return fmt.Errorf("flush: %w", err)
				}
				return nil
			}
		}
	}
	written, probe, loopErr := captureStreamSinks(ctx, outs, src, rate, seconds, idle)
	// captureStreamSinks has joined its writer goroutine before returning, so
	// the writers are no longer touched concurrently — flush + close here.
	if err := closeAll(); err != nil && loopErr == nil {
		loopErr = err
	}
	return written, probe, loopErr
}

// captureStream is the format-encode + write loop behind captureToFile,
// decoupled from the file so it is testable with any io.Writer.
//
// The disk write runs on its own goroutine fed by a deep buffered channel, so
// a slow/stalling writer never stalls the goroutine draining src. That
// matters because src is the SDR driver's bounded delivery channel: if this
// goroutine blocks on a disk write, the driver's channel backs up and the
// driver drops whole IQ chunks (non-blocking, silent), corrupting the capture.
// Decoupling keeps the drain running so a transient stall costs latency, not
// samples. The stateful DDC stays on the drain goroutine (it must run in
// order); only copied sample chunks cross to the writer, which encodes them.
func captureStream(ctx context.Context, w io.Writer, format siglab.SampleFormat, src <-chan []complex64, rate uint32, seconds float64, ddc *ccdecoder.Downconverter) (int64, *carrierProbe, error) {
	return captureStreamSink(ctx, func(samples []complex64) error {
		_, err := w.Write(siglab.EncodeCapture(samples, format))
		return err
	}, src, rate, seconds, ddc)
}

// captureStreamSink is the drain/write loop behind captureStream and the
// container path: the writer goroutine consumes copied sample chunks and
// hands them to sink (a byte encoder + io.Writer, or an IQContainer), so a
// stalled sink costs latency, never samples.
func captureStreamSink(ctx context.Context, sink func([]complex64) error, src <-chan []complex64, rate uint32, seconds float64, ddc *ccdecoder.Downconverter) (int64, *carrierProbe, error) {
	written, probe, err := captureStreamSinks(ctx, []captureOutput{{ddc: ddc, sink: sink}}, src, rate, seconds, 0)
	return written[0], probe, err
}

// captureOutput is one drain target of captureStreamSinks: the (optional)
// down-converter that carves it from the input stream and the sink that
// encodes/writes what comes out.
type captureOutput struct {
	ddc  *ccdecoder.Downconverter
	sink func([]complex64) error
}

// captureChunk is one decimated chunk on its way to the writer goroutine,
// tagged with the output it belongs to.
type captureChunk struct {
	idx int
	buf []complex64
}

// captureStreamSinks is captureStreamSink over several outputs fed from the
// same input chunks: every chunk goes through every output's DDC in order on
// the drain goroutine, so the outputs stay sample-synchronous. The carrier
// probe (offset consensus / clip ratio) is taken from the FIRST output.
func captureStreamSinks(ctx context.Context, outs []captureOutput, src <-chan []complex64, rate uint32, seconds float64, idle time.Duration) ([]int64, *carrierProbe, error) {
	written := make([]int64, len(outs))
	ddc := outs[0].ddc
	// Stop once seconds worth of INPUT samples have been read; the written
	// count may be far smaller when ddc decimates to a narrow channel.
	target := int64(seconds * float64(rate))

	// Carrier-probe windows are spread across the whole expected recording,
	// not just its first milliseconds — a real ppm offset persists for the
	// entire file, and one startup window is where settling transients and
	// momentarily-keyed neighbours live (#1143's false 550 ppm warning).
	expected := target
	if ddc != nil && rate > 0 {
		expected = int64(float64(target) * ddc.OutRateHz() / float64(rate))
	}
	probe := newCarrierProbe(expected)
	for _, out := range outs {
		if out.ddc != nil {
			// The file keeps only part of what the SDR delivers: watch the
			// rest, so a transmitter outside the slice is named (#1261).
			probe.span = newSpanProbe(float64(rate))
			break
		}
	}
	// Safety deadline so a stalled/under-delivering device doesn't hang the
	// command forever waiting to reach the sample target. The timer is an
	// explicit select arm (not a post-receive check) so a source that never
	// delivers a chunk can't block the receive forever.
	// A burst source (an ESP-SDR board) delivers far less than real time by
	// design, so for it (idle > 0) the deadline is a stall: idle with no
	// chunk at all.
	wait := time.Duration(seconds*float64(time.Second)) + 5*time.Second
	if idle > 0 {
		wait = idle
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()

	writerCh := make(chan captureChunk, captureWriterDepth)
	writeErrCh := make(chan error, 1)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for b := range writerCh {
			if werr := outs[b.idx].sink(b.buf); werr != nil {
				select {
				case writeErrCh <- werr:
				default:
				}
				// Keep draining so the producer never blocks on a full channel
				// after a write failure; stop writing.
				for range writerCh {
				}
				return
			}
		}
	}()

	ddcBufs := make([][]complex64, len(outs))
	var inputRead int64
	var loopErr error
loop:
	for inputRead < target {
		select {
		case <-ctx.Done():
			loopErr = ctx.Err()
			break loop
		case <-timer.C:
			if idle > 0 {
				loopErr = fmt.Errorf("%w: nothing for %s", errCaptureStalled, idle)
			}
			break loop
		case werr := <-writeErrCh:
			loopErr = fmt.Errorf("write: %w", werr)
			break loop
		case chunk, ok := <-src:
			if !ok {
				loopErr = errCaptureStreamEnded
				break loop
			}
			inputRead += int64(len(chunk))
			if idle > 0 {
				timer.Reset(idle)
			}
			probe.feedRaw(chunk)
			for i, out := range outs {
				samples := chunk
				if out.ddc != nil {
					ddcBufs[i] = out.ddc.Process(ddcBufs[i], chunk)
					samples = ddcBufs[i]
				}
				if len(samples) == 0 {
					continue
				}
				if i == 0 {
					// Collect recorded samples into the spread probe windows
					// for the caller's carrier-offset consensus (append
					// copies, so it's safe against the reused DDC buffer /
					// the src-owned chunk).
					probe.feed(samples)
				}
				// Fresh buffer per chunk: it is handed to the writer
				// goroutine, so it must not alias the reused DDC buffer or
				// the src-owned chunk. Encoding happens on the writer
				// goroutine (sink), keeping the drain to a copy.
				buf := append([]complex64(nil), samples...)
				select {
				case writerCh <- captureChunk{idx: i, buf: buf}:
				case werr := <-writeErrCh:
					loopErr = fmt.Errorf("write: %w", werr)
					break loop
				case <-ctx.Done():
					loopErr = ctx.Err()
					break loop
				}
				written[i] += int64(len(samples))
			}
		}
	}

	close(writerCh)
	<-writerDone
	// A write error that landed as the loop was exiting (or during the final
	// drain) still counts.
	if loopErr == nil {
		select {
		case werr := <-writeErrCh:
			loopErr = fmt.Errorf("write: %w", werr)
		default:
		}
	}
	return written, probe, loopErr
}

// captureDeliveredNote compares the IQ a capture recorded with the wall
// time it took. The capture stops on a sample count, so a source that cannot
// sustain the requested rate (an rtl_tcp driver app or a phone that falls
// behind and drops samples, a dongle above its stable rate) makes it run
// long: the delivered rate is the measure of what the setup sustains (#1256:
// "how can the maximum sample rate be determined?"). Returns "" when the
// capture kept up within 3 %, or is too short to judge.
func captureDeliveredNote(samples int64, elapsed time.Duration, rate float64) string {
	if elapsed < time.Second || samples <= 0 || rate <= 0 {
		return ""
	}
	got := float64(samples) / elapsed.Seconds()
	if got >= 0.97*rate {
		return ""
	}
	return fmt.Sprintf("capture: note — only %.0f S/s of the requested %.0f S/s arrived (%d samples in %.1f s): "+
		"the source cannot sustain this rate, and the gaps are samples it dropped. Try a lower -sample-rate "+
		"(1024000 is safe on most phones and dongles) until this note goes away.",
		got, rate, samples, elapsed.Seconds())
}

// usbPacketStatser is the optional driver extension (the pure-Go RTL-SDR
// driver) that reports how many bulk-IN packets it received and their bytes.
type usbPacketStatser interface {
	USBPacketStats() (packets, bytes uint64)
}

// captureUSBPacketNote explains dropped chunks that come with short USB
// packets (#1256): when the kernel completes RTL-SDR URBs well below their
// 16 KiB size, the driver's delivery queue holds far less time than it was
// sized for. Returns "" for a device without the stats or full-size packets.
func captureUSBPacketNote(dev any) string {
	s, ok := dev.(usbPacketStatser)
	if !ok {
		return ""
	}
	return formatUSBPacketNote(s.USBPacketStats())
}

// formatUSBPacketNote is captureUSBPacketNote's message, testable alone.
func formatUSBPacketNote(packets, bytes uint64) string {
	const fullPacket = 16 * 1024
	if packets == 0 {
		return ""
	}
	mean := bytes / packets
	if mean >= fullPacket/2 {
		return ""
	}
	return fmt.Sprintf("capture: note — the USB host delivered IQ in short packets (mean %d bytes, %d packets; "+
		"a desktop delivers %d). This build packs them back into full chunks; if drops persist, "+
		"please report this line with the drop count.", mean, packets, fullPacket)
}

// errCaptureStreamEnded is the capture loop's error when the IQ stream closes
// before -seconds of IQ were recorded.
var errCaptureStreamEnded = errors.New("IQ stream ended before capture finished")

// captureDropCounter counts SDR IQ-chunk drops for one device during a
// capture, via the process-wide sdr IQ-drop observer. It turns a silently
// corrupt capture (dropped chunks = time gaps) into a count the command can
// warn about.
type captureDropCounter struct {
	serial string
	n      atomic.Uint64
}

// observe is the sdr.SetIQDropObserver callback; it counts drops for the
// capture's device and ignores any other device's.
func (c *captureDropCounter) observe(info sdr.Info) {
	if info.Serial == c.serial {
		c.n.Add(1)
	}
}

// count returns the number of dropped chunks observed so far.
func (c *captureDropCounter) count() uint64 { return c.n.Load() }

// absInt64 is the absolute value of a signed 64-bit integer.
func absInt64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// serialsOf renders the serials of the discovered devices for a friendly hint.
// captureSampleRateHint returns a one-line front-end guidance note when the
// requested rate is far higher than a single narrowband trunking channel needs,
// or "" when no hint applies. Very high native rates on a wideband front-end
// (e.g. Airspy R2 at 10 MS/s) can raise the in-channel noise floor via clock
// phase noise / reciprocal mixing and degrade decode even without clipping
// (issue #771). The decoder down-converts one channel to 48 kHz regardless of
// capture rate, so a few MS/s is already generous for the narrowband
// (P25/DMR/NXDN/dPMR/YSF/D-STAR) family.
//
// The hint fires when the rate is high AND the capture is for a narrowband
// protocol (or none was declared — the common case, and the one in the #771
// repro). An explicit non-narrowband protocol is a deliberate wide grab, so it
// is left alone.
func captureSampleRateHint(sampleRateHz uint32, protocol string) string {
	// 4 MS/s sits above the 2.4 MS/s flag default and the recommended
	// ~2.5 MS/s while staying below the common 6/10 MSPS Airspy slots that
	// trip #771 — generous headroom for a single ~12.5 kHz channel.
	const highRateThresholdHz = 4_000_000

	if sampleRateHz <= highRateThresholdHz {
		return ""
	}
	if p := strings.ToLower(strings.TrimSpace(protocol)); p != "" && !isNarrowbandTrunkingProtocol(p) {
		return ""
	}
	return fmt.Sprintf(
		"capture: note — %.1f MS/s is a high native rate for a single narrowband channel "+
			"(the downconverter normalises to 48 kHz, so the extra bandwidth buys nothing). "+
			"On wideband front-ends (e.g. Airspy R2) the top native clock can degrade in-channel "+
			"SNR via phase noise / reciprocal mixing (issue #771); prefer ~2.4-2.5 MS/s for "+
			"control-channel captures. See docs/hardware.md \"Choosing a sample rate\".",
		float64(sampleRateHz)/1e6)
}

// isNarrowbandTrunkingProtocol reports whether p (case-insensitive, already
// trimmed/lowered by the caller) names a trunking protocol whose channels are
// narrow enough that a few hundred kHz of capture bandwidth is ample. Used to
// gate captureSampleRateHint so deliberate wideband IQ grabs aren't nagged.
func isNarrowbandTrunkingProtocol(p string) bool {
	switch p {
	case "p25", "p25p1", "p25-phase1", "p25p2", "p25-phase2",
		"dmr", "dmr-tier1", "dmr-tier2", "dmr-tier3",
		"nxdn", "nxdn48", "nxdn96", "dpmr", "dstar", "d-star", "ysf",
		"tetra", "mpt1327", "mpt-1327", "ltr", "edacs":
		return true
	default:
		return false
	}
}

func serialsOf(infos []sdr.Info) string {
	out := make([]string, 0, len(infos))
	for _, in := range infos {
		out = append(out, in.Serial)
	}
	return strings.Join(out, ", ")
}
