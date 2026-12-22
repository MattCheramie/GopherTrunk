package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
)

// runESPSDRStatus is `gophertrunk espsdr status`: open a board, print what
// it reports and the settings it is at, and close it.
func runESPSDRStatus(args []string) int {
	fs := flag.NewFlagSet("espsdr status", flag.ExitOnError)
	port := fs.String("port", "", "the board's serial port (see `gophertrunk espsdr list`)")
	host := fs.String("host", "", "instead of -port, the network address of an ESP32-S31 running the esp32s31-stream firmware")
	baud := fs.Int("baud", espsdr.DefaultBaud, "UART rate for a board behind a USB-UART bridge; a native USB port ignores it")
	reset := fs.String("reset", "auto", "what to do with DTR/RTS on open: auto | none | bridge | s2 | jtag")
	asJSON := fs.Bool("json", false, "print the status as JSON (the shape GET /api/v1/devices/{serial}/status serves)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk espsdr status — show an ESP-SDR board's status.

It opens the board, prints what it reports about itself (chip, firmware
build, gain, GPIO outputs; an ESP32-S31 also its link, drop counters and
DC calibration) and closes it. A board the daemon has open is busy here:
see it on the web console's Devices page or at
GET /api/v1/devices/{serial}/status instead. Opening the serial port of a
board behind a USB-UART bridge restarts it. Asking an ESP32-S31 changes
nothing on it. Not tested on hardware yet.

USAGE:
  gophertrunk espsdr status -port /dev/ttyACM0 [-json]
  gophertrunk espsdr status -host 192.168.1.50 [-json]

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if (*port == "") == (*host == "") {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "espsdr status: give -port or -host")
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var st espsdr.Status
	if *host != "" {
		if _, _, ok := espsdr.S31Address(*host); !ok {
			fmt.Fprintf(os.Stderr, "espsdr status: -host %q is not an IPv4 address or http:// and a host name\n", *host)
			return 2
		}
		d, err := espsdr.OpenNet(espsdr.Spec{Host: *host}, log)
		if err != nil {
			fmt.Fprintf(os.Stderr, "espsdr status: %v\n", err)
			return 1
		}
		defer closeSDRBounded(d, 5*time.Second, os.Stderr, "espsdr status")
		st = d.Report(ctx)
	} else {
		r, err := espsdr.ParseReset(*reset)
		if err != nil {
			fmt.Fprintf(os.Stderr, "espsdr status: %v\n", err)
			return 2
		}
		d, err := openESPSDR(espsdr.Spec{Port: *port, Baud: *baud, Reset: r}, log)
		if err != nil {
			fmt.Fprintf(os.Stderr, "espsdr status: %v\n", err)
			return 1
		}
		defer closeSDRBounded(d, 5*time.Second, os.Stderr, "espsdr status")
		st = d.Report()
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
		return 0
	}
	fmt.Fprint(os.Stdout, formatBoardStatus(st))
	if st.BoardError != "" {
		return 1
	}
	return 0
}

// formatBoardStatus is a board's status for the terminal.
func formatBoardStatus(st espsdr.Status) string {
	var b strings.Builder
	line := func(label, format string, a ...any) {
		fmt.Fprintf(&b, "%-14s %s\n", label+":", fmt.Sprintf(format, a...))
	}
	line("board", "%s on %s", st.Chip, st.Connection)
	if f := st.Firmware; f != nil {
		build := fmt.Sprintf("protocol %d", f.Protocol)
		if f.Revision != "" {
			build += ", revision " + f.Revision
		}
		if f.BuildTimestamp != "" {
			build += ", built " + f.BuildTimestamp
		}
		if !f.Current {
			build += " (OUT OF DATE: " + f.Note + ")"
		}
		line("firmware", "%s", build)
	}
	rate := fmt.Sprintf("%.6g MS/s, %d-bit", float64(st.SampleRateHz)/1e6, st.Bits)
	if st.BoardRateHz != 0 {
		rate += fmt.Sprintf(" (the board at %.6g MS/s, filtered on the host)", float64(st.BoardRateHz)/1e6)
	}
	line("mode", "%s at %s", st.Mode, rate)
	if st.CenterHz != 0 {
		line("tuned", "%.6f MHz (ppm %g)", float64(st.CenterHz)/1e6, st.PPM)
	} else {
		line("tuned", "not yet")
	}
	gain := "AGC"
	if st.Gain.Index != nil {
		gain = fmt.Sprintf("index %d", *st.Gain.Index)
	}
	gain += fmt.Sprintf(" (max %d; indices are not dB)", st.Gain.Max)
	if st.Gain.FrameIndex != nil {
		gain += fmt.Sprintf(", the last frame at index %d", *st.Gain.FrameIndex)
	}
	line("gain", "%s", gain)
	if st.BandwidthMHz != 0 {
		line("bandwidth", "%g MHz", st.BandwidthMHz)
	}
	if c := st.Bursts; c != nil {
		line("bursts", "%d of %d samples, %d captured again, %.1f%% of the last at the rail",
			c.Delivered, c.Samples, c.Damaged, c.ClipFraction*100)
	}
	if c := st.Stream; c != nil {
		s := fmt.Sprintf("%d samples, %d lost in %d gaps, %d dropped on the host, %d restarts",
			c.Samples, c.LostSamples, c.Gaps, c.HostDropped, c.Restarts)
		if c.CRCErrors != 0 {
			s += fmt.Sprintf(", %d frames failed their check", c.CRCErrors)
		}
		if c.RailFraction != 0 {
			s += fmt.Sprintf(", %.2f%% at the rail", c.RailFraction*100)
		}
		line("stream", "%s", s)
	}
	if st.StreamCheck != "" {
		line("stream check", "%s", st.StreamCheck)
	}
	if bs := st.Board; bs != nil {
		link := "no link"
		if bs.EthernetMbps > 0 {
			link = fmt.Sprintf("%d Mbit/s", bs.EthernetMbps)
		}
		line("link", "%s, %s; the stream is the %s client's (epoch %d)", bs.IP, link, bs.Transport, bs.Epoch)
		line("board drops", "%d capture overruns, %d ring, %d transport", bs.CaptureOverruns, bs.RingDrops, bs.TransportDrops)
		dc := "off"
		switch {
		case bs.DCCorrection && bs.DCSteps == 0:
			dc = "on (not run: it runs when a stream starts under a manual gain)"
		case bs.DCCorrection:
			dc = fmt.Sprintf("on; offset I %.2f Q %.2f before, I %.2f Q %.2f after, %d steps",
				bs.DCBefore[0], bs.DCBefore[1], bs.DCAfter[0], bs.DCAfter[1], bs.DCSteps)
		}
		line("DC correction", "%s", dc)
	}
	if st.BoardError != "" {
		line("board status", "not read: %s", st.BoardError)
	}
	switch {
	case !st.HasGPIO:
		line("GPIO", "none (the firmware has no GPIO outputs)")
	case len(st.GPIO) == 0:
		line("GPIO", "none offered on this chip")
	default:
		line("GPIO", "%s", formatGPIOPins(st.GPIO))
	}
	return b.String()
}

// formatGPIOPins is "4=Z 14=1".
func formatGPIOPins(pins []sdr.GPIOPin) string {
	parts := make([]string, len(pins))
	for i, p := range pins {
		parts[i] = fmt.Sprintf("%d=%s", p.Pin, p.State)
	}
	return strings.Join(parts, " ")
}

// runESPSDRGPIO is `gophertrunk espsdr gpio`: list a serial board's GPIO
// outputs, or drive some.
func runESPSDRGPIO(args []string) int {
	fs := flag.NewFlagSet("espsdr gpio", flag.ExitOnError)
	port := fs.String("port", "", "the board's serial port (see `gophertrunk espsdr list`)")
	baud := fs.Int("baud", espsdr.DefaultBaud, "UART rate for a board behind a USB-UART bridge; a native USB port ignores it")
	reset := fs.String("reset", "auto", "what to do with DTR/RTS on open: auto | none | bridge | s2 | jtag")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), `gophertrunk espsdr gpio — list or drive an ESP-SDR board's GPIO outputs.

The burst firmware lets a host drive the board's spare GPIO pins, for an
antenna switch or a filter: each is Z (off, high impedance), 0 (low) or 1
(high), and every pin is Z after the board starts. With no settings this
lists the pins the board offers and how each is driven; with settings
(pin=state, e.g. 4=1 14=0) it drives them and lists them again.

The board keeps a setting until it restarts, and a board behind a
USB-UART bridge restarts when a program opens its serial port. So set
the pins where the board is used: the gpio key in sdr.esp_sdr for the
daemon, or -gpio on power, capture and listen, which drive them each
time the board opens. The ESP32-S31 streaming firmware has no GPIO
outputs. Not tested on hardware yet.

USAGE:
  gophertrunk espsdr gpio -port /dev/ttyACM0
  gophertrunk espsdr gpio -port /dev/ttyACM0 4=1 14=0

FLAGS:`)
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if *port == "" {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "espsdr gpio: -port is required")
		return 2
	}
	want, err := espsdr.ParseGPIOSettings(fs.Args()...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr gpio: %v\n", err)
		return 2
	}
	r, err := espsdr.ParseReset(*reset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr gpio: %v\n", err)
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	d, err := openESPSDR(espsdr.Spec{Port: *port, Baud: *baud, Reset: r, GPIO: want}, log)
	if err != nil {
		fmt.Fprintf(os.Stderr, "espsdr gpio: %v\n", err)
		return 1
	}
	defer closeSDRBounded(d, 5*time.Second, os.Stderr, "espsdr gpio")
	return espsdrGPIOReport(os.Stdout, d.Report())
}

// espsdrGPIOReport prints the pins an open board offers.
func espsdrGPIOReport(w io.Writer, st espsdr.Status) int {
	switch {
	case !st.HasGPIO:
		fmt.Fprintf(w, "%s: the firmware has no GPIO outputs\n", st.Chip)
		return 1
	case len(st.GPIO) == 0:
		fmt.Fprintf(w, "%s: the firmware offers no spare pin on this chip\n", st.Chip)
		return 0
	}
	for _, p := range st.GPIO {
		fmt.Fprintf(w, "GPIO %d\t%s\t%s\n", p.Pin, p.State, gpioStateWords[p.State])
	}
	return 0
}

// gpioStateWords says what each output state is.
var gpioStateWords = map[string]string{
	espsdr.GPIOOff:  "off (high impedance)",
	espsdr.GPIOLow:  "driven low",
	espsdr.GPIOHigh: "driven high",
}
