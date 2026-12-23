package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// runESPSDR dispatches `gophertrunk espsdr <subcommand>`.
func runESPSDR(args []string) {
	if len(args) > 0 {
		switch args[0] {
		case "list":
			os.Exit(runESPSDRList(os.Stdout))
		case "probe":
			os.Exit(runESPSDRProbe(args[1:]))
		case "survey":
			os.Exit(runESPSDRSurvey(args[1:]))
		case "ppm":
			os.Exit(runESPSDRPPM(args[1:]))
		case "status":
			os.Exit(runESPSDRStatus(args[1:]))
		case "gpio":
			os.Exit(runESPSDRGPIO(args[1:]))
		}
	}
	fmt.Fprintln(os.Stderr, "usage: gophertrunk espsdr list | gophertrunk espsdr probe -port <serial port> | -host <address> [flags] | gophertrunk espsdr survey -port <serial port> [flags] | gophertrunk espsdr ppm -port <serial port> -carrier <frequency> [flags] | gophertrunk espsdr status -port <serial port> | -host <address> | gophertrunk espsdr gpio -port <serial port> [pin=state ...]")
	os.Exit(2)
}

// runESPSDRList prints the serial ports an ESP-SDR board could be on,
// without opening any: opening a port behind a USB-UART bridge can reset
// whatever board is on it.
func runESPSDRList(w io.Writer) int {
	ports, err := serialport.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr list: %v\n", err)
		return 1
	}
	if len(ports) == 0 {
		fmt.Fprintln(w, "no USB serial ports found")
		return 0
	}
	for _, p := range ports {
		ids := "-"
		if p.USB {
			ids = fmt.Sprintf("%04x:%04x", p.VID, p.PID)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, ids, p.Kind)
	}
	fmt.Fprintln(w, "(none of these was opened; check one with: gophertrunk espsdr probe -port <port>)")
	return 0
}

// runESPSDRProbe checks one board: what it reports about itself, whether its
// firmware is new enough, and one test burst.
func runESPSDRProbe(args []string) int {
	fs := flag.NewFlagSet("espsdr probe", flag.ExitOnError)
	port := fs.String("port", "", "the board's serial port: /dev/ttyACM0, /dev/cu.usbmodem1101, COM5 (see `gophertrunk espsdr list`)")
	host := fs.String("host", "", "instead of -port, the network address of an ESP32-S31 running the esp32s31-stream firmware: an IPv4 address (192.168.1.50, 192.168.1.50:8080) or http:// and a host name")
	baud := fs.Int("baud", espsdr.DefaultBaud, "UART rate for a board behind a USB-UART bridge (1000000 is tried as well); a native USB port ignores it")
	reset := fs.String("reset", "auto", "what to do with DTR/RTS on open: auto | none | bridge | s2 | jtag")
	freqMHz := fs.Float64("freq", 2440, "test-burst frequency in MHz (0 skips the burst)")
	rate := fs.Uint("rate", 0, "test-burst sample rate in S/s (default: the board's lowest rate of 16 MS/s or more)")
	gain := fs.Int("gain", -1, "test gain: -1 for the chip's AGC, else a manual gain index ×10 (400 = index 40; indices are not dB)")
	stream := fs.Duration("stream", 0, "after the burst, run an ESP32-S3's continuous stream this long (e.g. 5s) and count what arrived and what was lost; 0 runs none (with -host: 2s unless given, and -stream 0 runs none)")
	streamRate := fs.Uint("stream-rate", 250_000, "the stream run's sample rate in S/s: 15625, 31250, 62500, 125000 or 250000 (with -host: -rate sets it)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk espsdr probe — check an ESP32 board running the ESP-SDR burst firmware.

It connects over the board's serial port, prints what the board reports
(chip, firmware build, capabilities, tuning range, rates, bandwidth, gain),
says whether the firmware is new enough for GopherTrunk, and takes one
test burst: how long it took over the link, its level and whether the
converter clipped. It says whether the board can stream continuous IQ
(an ESP32-S3 on its native USB port), and with -stream runs the stream
for a while and reports the samples that arrived, those lost on the board
or the line, and damaged frames. Not tested on hardware yet.

With -host it checks an ESP32-S31 running the esp32s31-stream firmware on
the network instead: its status (link speed, rate, tuning, gain, the
board's drop counters), then a test stream (2 s by default, at 16 MS/s
on a Gigabit link or 4 MS/s on a slower one, -rate to choose) with what
arrived and what was lost, its level, and a check for the firmware
built before 8 November 2026 that misplaced samples (the firmware
reports no version). It exits 1 when that check finds the old build.

USAGE:
  gophertrunk espsdr probe -port /dev/ttyACM0 [-freq 2440] [-gain -1] [-stream 5s]
  gophertrunk espsdr probe -host 192.168.1.50 [-freq 2440] [-rate 16000000] [-stream 2s]

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *host != "" {
		if *port != "" {
			fmt.Fprintln(os.Stderr, "espsdr probe: give -port or -host, not both")
			return 2
		}
		return espsdrProbeNet(os.Stdout, os.Stderr, *host, *freqMHz, uint32(*rate), *gain, *stream, explicitFlags(fs)["stream"], log0())
	}
	if *port == "" {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "espsdr probe: -port is required (gophertrunk espsdr list shows the candidates), or -host for an ESP32-S31 on the network")
		return 2
	}
	r, err := espsdr.ParseReset(*reset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr probe: %v\n", err)
		return 2
	}
	if *freqMHz < 0 || *freqMHz > 1e6 {
		fmt.Fprintf(os.Stderr, "espsdr probe: -freq %g MHz is out of range\n", *freqMHz)
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if *stream < 0 {
		fmt.Fprintf(os.Stderr, "espsdr probe: -stream %v is negative\n", *stream)
		return 2
	}
	if *stream > 0 && *freqMHz == 0 {
		fmt.Fprintln(os.Stderr, "espsdr probe: -stream needs a frequency (-freq is 0)")
		return 2
	}
	rep, err := espsdr.ProbeWith(espsdr.Spec{Port: *port, Baud: *baud, Reset: r}, espsdr.ProbeOptions{
		FreqHz: uint64(*freqMHz*1e6 + 0.5), RateHz: uint32(*rate), GainTenth: *gain,
		StreamFor: *stream, StreamRateHz: uint32(*streamRate),
	}, log)
	if rep != nil {
		fmt.Print(rep.String())
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr probe: %v\n", err)
		return 1
	}
	if !rep.FirmwareCurrent {
		return 1
	}
	if *stream > 0 && !rep.StreamOK {
		fmt.Fprintf(os.Stderr, "espsdr probe: no stream run: %s\n", rep.StreamWhy)
		return 1
	}
	return 0
}

// log0 is the probe's logger: warnings only, on stderr.
func log0() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// espsdrProbeNet is `espsdr probe -host`: the report goes to w, refusals
// to errw.
func espsdrProbeNet(w, errw io.Writer, host string, freqMHz float64, rate uint32, gain int, stream time.Duration, streamGiven bool, log *slog.Logger) int {
	if !streamGiven {
		stream = 2 * time.Second
	}
	if stream < 0 {
		fmt.Fprintf(errw, "espsdr probe: -stream %v is negative\n", stream)
		return 2
	}
	if freqMHz != 0 && (freqMHz < espsdr.S31LoMHz-1 || freqMHz > espsdr.S31HiMHz+1) {
		fmt.Fprintf(errw, "espsdr probe: -freq %g MHz is outside what the ESP32-S31 streaming firmware tunes (%d–%d MHz)\n", freqMHz, espsdr.S31LoMHz, espsdr.S31HiMHz)
		return 2
	}
	if _, _, ok := espsdr.S31Address(host); !ok {
		fmt.Fprintf(errw, "espsdr probe: -host %q is not an IPv4 address or http:// and a host name\n", host)
		return 2
	}
	rep, err := espsdr.ProbeNet(espsdr.Spec{Host: host}, espsdr.NetProbeOptions{
		FreqHz: uint64(freqMHz*1e6 + 0.5), RateHz: rate, GainTenth: gain, StreamFor: stream,
	}, log)
	if err != nil {
		fmt.Fprintf(errw, "espsdr probe: %v\n", err)
		return 1
	}
	fmt.Fprint(w, rep.String())
	if t := rep.Stream; t != nil {
		if t.Err != nil && t.Stats.Samples == 0 {
			return 1
		}
		if t.Check.Verdict == espsdr.StreamCheckOldFirmware {
			return 1
		}
	}
	return 0
}
