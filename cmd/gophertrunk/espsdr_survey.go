package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
)

// runESPSDRSurvey maps where a board receives: see espsdr.Survey.
func runESPSDRSurvey(args []string) int {
	fs := flag.NewFlagSet("espsdr survey", flag.ExitOnError)
	port := fs.String("port", "", "the board's serial port (see `gophertrunk espsdr list`)")
	baud := fs.Int("baud", espsdr.DefaultBaud, "UART rate for a board behind a USB-UART bridge; a native USB port ignores it")
	reset := fs.String("reset", "auto", "what to do with DTR/RTS on open: auto | none | bridge | s2 | jtag")
	from := fs.Int("from", 0, "first step in MHz (default: the lowest frequency the firmware tunes)")
	to := fs.Int("to", 0, "last step in MHz (default: the highest)")
	step := fs.Int("step", 10, "MHz between steps")
	shift := fs.Int("shift", 0, "MHz between a step's two looks (default: an eighth of the sample rate, at least 1)")
	rate := fs.Uint("rate", 0, "sample rate in S/s (default: the board's lowest rate of 16 MS/s or more)")
	gain := fs.Int("gain", -1, "-1 for the chip's AGC, else a manual gain index ×10 (indices are not dB)")
	bursts := fs.Int("bursts", 2, "bursts averaged per look")
	out := fs.String("out", "", "write every step to this CSV file as well")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk espsdr survey — map where an ESP-SDR board receives.

The firmware accepts any tune from 100 to 6000 MHz but reports no PLL
lock, and each chip receives only part of that (upstream measured about
1850–2950 MHz, depending on the chip, plus 5180–5800 MHz on the ESP32-C5,
one board per chip). At each step the survey looks at the spectrum twice,
the second time tuned a little higher, and checks whether what is on the
air moved with the tune:

  follows  it moved: the board receives here
  stuck    it stayed put: the LO did not follow the tune
  quiet    nothing stood above the noise, so the step says nothing
  unclear  something was there but moved neither way
  refused  the firmware refused the tune or the capture

A quiet band needs a signal source near the board (a Wi-Fi router, a
signal generator) to be judged. A spur of the board's own that outweighs
everything on the air reads as stuck: the peak offset and the two
agreement figures in the CSV tell the two apart. Ctrl-C stops the survey
and keeps the steps measured so far. Not tested on hardware yet.

USAGE:
  gophertrunk espsdr survey -port /dev/ttyACM0 [-from 1700 -to 3100] [-out survey.csv]

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *port == "" {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "espsdr survey: -port is required (gophertrunk espsdr list shows the candidates)")
		return 2
	}
	r, err := espsdr.ParseReset(*reset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr survey: %v\n", err)
		return 2
	}
	if *step <= 0 || *bursts <= 0 || *shift < 0 {
		fmt.Fprintln(os.Stderr, "espsdr survey: -step and -bursts must be positive and -shift not negative")
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	d, err := openESPSDR(espsdr.Spec{Port: *port, Baud: *baud, Reset: r}, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr survey: %v\n", err)
		return 1
	}
	defer closeSDRBounded(d, 5*time.Second, os.Stderr, "espsdr survey")
	ctx, stop := sdrStopContext("espsdr survey", os.Stderr)
	defer stop()
	return espsdrSurvey(ctx, d, surveyRun{
		opts: espsdr.SurveyOptions{
			FromMHz: *from, ToMHz: *to, StepMHz: *step, ShiftMHz: *shift, Bursts: *bursts,
		},
		rate: uint32(*rate), gain: *gain, out: *out,
	}, os.Stdout, os.Stderr)
}

type surveyRun struct {
	opts espsdr.SurveyOptions
	rate uint32
	gain int
	out  string
}

// espsdrSurvey runs a survey on an open board, printing each step to w and
// the summary at the end (also after a stop).
func espsdrSurvey(ctx context.Context, d *espsdr.Device, run surveyRun, w, errw io.Writer) int {
	b := d.Board()
	if run.rate != 0 {
		if err := d.SetSampleRate(run.rate); err != nil {
			fmt.Fprintf(errw, "espsdr survey: %v\n", err)
			return 2
		}
	}
	if err := d.SetGain(run.gain); err != nil {
		fmt.Fprintf(errw, "espsdr survey: %v\n", err)
		return 2
	}
	rate, _ := d.ActualSampleRate()
	opts := run.opts
	if opts.FromMHz == 0 {
		opts.FromMHz = b.RangeLoMHz
	}
	if opts.ToMHz == 0 {
		opts.ToMHz = b.RangeHiMHz
	}
	var csvw *csv.Writer
	if run.out != "" {
		f, err := os.Create(run.out)
		if err != nil {
			fmt.Fprintf(errw, "espsdr survey: %v\n", err)
			return 1
		}
		defer f.Close()
		csvw = csv.NewWriter(f)
		_ = csvw.Write([]string{"mhz", "verdict", "floor_dbfs", "peak_db", "peak_offset_hz", "best_shift_hz", "follow_corr", "still_corr", "clip_pct", "error"})
		defer csvw.Flush()
	}
	total := (opts.ToMHz-opts.FromMHz)/max(1, opts.StepMHz) + 1
	fmt.Fprintf(w, "espsdr survey: %s, %d steps from %d to %d MHz, %g MS/s; Ctrl-C stops and keeps what is measured\n",
		b.Identity.Chip(), total, opts.FromMHz, opts.ToMHz, float64(rate)/1e6)
	start := time.Now()
	done := 0
	opts.Progress = func(s espsdr.SurveyStep) {
		done++
		left := time.Duration(float64(time.Since(start)) / float64(done) * float64(total-done)).Round(time.Second)
		line := fmt.Sprintf("%5d MHz  %-8s", s.MHz, s.Verdict)
		if s.Verdict == espsdr.VerdictRefused {
			line += "  " + s.Err
		} else {
			line += fmt.Sprintf("  peak %5.1f dB at %+8.3f MHz, follow %.2f, still %.2f, floor %6.1f dBFS",
				s.PeakDB, s.PeakOffsetHz/1e6, s.FollowCorr, s.StillCorr, s.FloorDBFS)
			if s.ClipPct > 0.1 {
				line += fmt.Sprintf(", %.1f%% clipped", s.ClipPct)
			}
		}
		fmt.Fprintf(w, "%s  (%d/%d, about %s left)\n", line, done, total, left)
		if csvw != nil {
			_ = csvw.Write(surveyCSVRow(s))
			csvw.Flush()
		}
	}
	steps, err := espsdr.Survey(ctx, d, opts)
	fmt.Fprint(w, espsdr.SurveySummary(b.Identity.Chip(), b.Identity.Family, steps, opts.StepMHz))
	switch {
	case err == nil:
		return 0
	case errors.Is(err, context.Canceled):
		fmt.Fprintf(errw, "espsdr survey: stopped after %d of %d steps\n", len(steps), total)
		return 0
	default:
		fmt.Fprintf(errw, "espsdr survey: %v\n", err)
		return 1
	}
}

func surveyCSVRow(s espsdr.SurveyStep) []string {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	if s.Verdict == espsdr.VerdictRefused {
		return []string{strconv.Itoa(s.MHz), s.Verdict.String(), "", "", "", "", "", "", "", s.Err}
	}
	return []string{strconv.Itoa(s.MHz), s.Verdict.String(), f(s.FloorDBFS), f(s.PeakDB),
		strconv.FormatFloat(s.PeakOffsetHz, 'f', 0, 64), strconv.FormatFloat(s.BestShiftHz, 'f', 0, 64),
		f(s.FollowCorr), f(s.StillCorr), f(s.ClipPct), ""}
}
