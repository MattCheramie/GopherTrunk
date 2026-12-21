package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
)

// runESPSDRPPM measures a board's crystal error against a known carrier:
// see espsdr.MeasurePPM.
func runESPSDRPPM(args []string) int {
	fs := flag.NewFlagSet("espsdr ppm", flag.ExitOnError)
	port := fs.String("port", "", "the board's serial port (see `gophertrunk espsdr list`)")
	baud := fs.Int("baud", espsdr.DefaultBaud, "UART rate for a board behind a USB-UART bridge; a native USB port ignores it")
	reset := fs.String("reset", "auto", "what to do with DTR/RTS on open: auto | none | bridge | s2 | jtag")
	carrier := fs.String("carrier", "", "the reference carrier's frequency, with k/M/G suffixes (e.g. 2412.5M); required")
	ppm := fs.Float64("ppm", 0, "the correction the board has now (its sdr.esp_sdr ppm), if any: the result is the board's whole error either way")
	gain := fs.Int("gain", -1, "-1 for the chip's AGC, else a manual gain index ×10 (indices are not dB); a strong carrier under the AGC can drive the converter to its rail")
	dur := fs.Duration("for", 4*time.Second, "how long to measure")
	bursts := fs.Bool("bursts", false, "measure on bursts even on an ESP32-S3 that streams")
	maxPPM := fs.Float64("max-ppm", 30, "how far, in ppm, from where it should be the carrier is looked for")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk espsdr ppm — measure an ESP-SDR board's crystal error.

The firmware has no frequency correction of its own, and the chips'
crystals are specified to ±10 ppm: ±24 kHz at 2.4 GHz, enough to put a
narrowband channel off its filter. This command tunes the board beside a
carrier whose frequency you know (a signal generator, or another radio
whose own clock has been corrected), measures where the carrier lands,
and prints the board's error and the line for its sdr.esp_sdr entry.

An ESP32-S3 on its native USB port is measured on its continuous stream
(250 kS/s, the carrier 31.25 kHz above the centre), to a few hundredths
of a ppm; every other board on bursts, with the carrier 1 MHz above the
centre. The measurement is only as good as the carrier's own frequency.
Not tested on hardware yet.

USAGE:
  gophertrunk espsdr ppm -port /dev/ttyACM0 -carrier 2412.5M [-gain 300] [-for 4s]

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *port == "" || *carrier == "" {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "espsdr ppm: -port and -carrier are required")
		return 2
	}
	r, err := espsdr.ParseReset(*reset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr ppm: %v\n", err)
		return 2
	}
	hz, err := powersweep.ParseHz(*carrier)
	if err != nil || hz <= 0 {
		fmt.Fprintf(os.Stderr, "espsdr ppm: -carrier %q: want a frequency such as 2412.5M\n", *carrier)
		return 2
	}
	if *dur <= 0 || *maxPPM <= 0 || math.Abs(*ppm) > 200 {
		fmt.Fprintln(os.Stderr, "espsdr ppm: -for and -max-ppm must be positive, and -ppm within ±200")
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	d, err := openESPSDR(espsdr.Spec{Port: *port, Baud: *baud, Reset: r, PPM: *ppm}, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr ppm: %v\n", err)
		return 1
	}
	defer closeSDRBounded(d, 5*time.Second, os.Stderr, "espsdr ppm")
	ctx, stop := sdrStopContext("espsdr ppm", os.Stderr)
	defer stop()
	return espsdrPPM(ctx, d, espsdr.PPMOptions{
		CarrierHz: uint64(hz + 0.5), GainTenth: *gain, For: *dur, Bursts: *bursts, MaxPPM: *maxPPM,
	}, os.Stdout, os.Stderr)
}

// espsdrPPM measures an open board and prints the result.
func espsdrPPM(ctx context.Context, d *espsdr.Device, o espsdr.PPMOptions, w, errw io.Writer) int {
	how := "bursts"
	if d.CanStream() && !o.Bursts {
		how = "the continuous stream"
	}
	fmt.Fprintf(errw, "espsdr ppm: %s, measuring against %.6f MHz on %s for %v\n",
		d.Board().Identity.Chip(), float64(o.CarrierHz)/1e6, how, o.For)
	res, err := espsdr.MeasurePPM(ctx, d, o)
	if res != nil && res.Estimates > 0 {
		fmt.Fprint(w, formatPPMResult(res))
	}
	if err != nil {
		fmt.Fprintf(errw, "espsdr ppm: %v\n", err)
		return 1
	}
	return 0
}

// formatPPMResult is the measurement for the terminal.
func formatPPMResult(r *espsdr.PPMResult) string {
	mode := fmt.Sprintf("bursts at %.4g MS/s", float64(r.RateHz)/1e6)
	if r.Stream {
		mode = fmt.Sprintf("stream at %.4g kS/s", float64(r.RateHz)/1e3)
	}
	s := fmt.Sprintf("carrier:    %.6f MHz; board tuned to %.6f MHz (%s)\n", float64(r.CarrierHz)/1e6, float64(r.TunedHz)/1e6, mode)
	s += fmt.Sprintf("found at:   %+.2f Hz from the centre, where %+.2f Hz was expected; %.1f dB over the noise, %d estimates\n",
		r.MeasuredHz, r.ExpectedHz, r.SNRdB, r.Estimates)
	if r.SNRdB < 15 {
		return s
	}
	s += fmt.Sprintf("crystal:    %+.3f ppm (± %.3f; measured with %+.3f configured), %+.0f Hz at this carrier\n",
		r.PPM, r.Uncertainty, r.Configured, r.PPM*float64(r.CarrierHz)/1e6)
	s += fmt.Sprintf("config:     ppm: %.2f   (in this board's sdr.esp_sdr entry; or -ppm %.2f on power, capture and listen)\n", r.PPM, r.PPM)
	return s
}
