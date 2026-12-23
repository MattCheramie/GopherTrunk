package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iio"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtltcp"
)

// sdrSource names where a one-shot tool takes its IQ from: an rtl_tcp
// server, a Pluto-style board's iiod, an ESP-SDR board's serial port, or a
// local SDR by serial. At most one is set.
type sdrSource struct {
	rtlTCP, iio, espsdr, serial string
	// gpio is the -gpio flag: pin=state settings for an ESP-SDR board's
	// spare outputs, driven when it opens.
	gpio string
}

// espsdrGPIOFlagHelp is the -gpio flag's text on `power`, `capture` and
// `listen`.
const espsdrGPIOFlagHelp = "with -espsdr on a serial port, GPIO outputs to drive when the board opens, as pin=state pairs separated by commas (state Z, 0 or 1, e.g. 4=1,14=0), for an antenna switch; the pins a board offers are listed by `gophertrunk espsdr gpio -port <port>` (not tested on hardware yet)"

// espsdrFlagHelp is the -espsdr flag's text on `power`, `capture` and
// `listen`.
const espsdrFlagHelp = "serial port of an ESP32 board running the ESP-SDR firmware (e.g. /dev/ttyACM0, /dev/cu.usbmodem1101, COM5) to use instead of a local SDR; around 1.85-2.95 GHz it captures gapped bursts, or on an ESP32-S3 over native USB streams continuous IQ at 15.625-250 kS/s. " +
	"Or the network address of an ESP32-S31 running the esp32s31-stream firmware (an IPv4 address such as 192.168.1.50, or http:// and a host name), which streams continuous 8-bit IQ over Ethernet at up to 20 MS/s (16 or 20 MS/s, or a whole fraction of either filtered on the host), tuning 2150-2800 MHz (not tested on hardware yet)"

// openESPSDR opens an ESP-SDR board; tests replace it with a fake board.
var openESPSDR = espsdr.Open

// openSourceDevice opens the source and returns it with a name for the
// banner.
func openSourceDevice(src sdrSource, log *slog.Logger) (sdr.Device, string, error) {
	n := 0
	for _, s := range []string{src.rtlTCP, src.iio, src.espsdr, src.serial} {
		if s != "" {
			n++
		}
	}
	if n > 1 {
		return nil, "", errors.New("-rtltcp, -iio, -espsdr and -serial are mutually exclusive")
	}
	var gpio []sdr.GPIOPin
	if src.gpio != "" {
		if src.espsdr == "" || espsdrOnNetwork(src.espsdr) {
			return nil, "", errors.New("-gpio drives the outputs of an ESP-SDR board on a serial port (-espsdr <port>); the ESP32-S31 streaming firmware has none")
		}
		var err error
		if gpio, err = espsdr.ParseGPIOSettings(src.gpio); err != nil {
			return nil, "", fmt.Errorf("-gpio: %w", err)
		}
	}
	switch {
	case src.rtlTCP != "":
		dev, err := rtltcp.New([]rtltcp.Spec{{Addr: src.rtlTCP}}, log).Open(0)
		if err != nil {
			return nil, "", fmt.Errorf("rtl_tcp %s: %w", src.rtlTCP, err)
		}
		return dev, "rtl_tcp " + src.rtlTCP, nil
	case src.iio != "":
		dev, err := iio.New([]iio.Spec{{Addr: src.iio}}, log).Open(0)
		if err != nil {
			return nil, "", err
		}
		return dev, "iio " + iio.NormalizeAddr(src.iio), nil
	case src.espsdr != "":
		if espsdrOnNetwork(src.espsdr) {
			dev, err := espsdr.OpenNet(espsdr.Spec{Host: src.espsdr}, log)
			if err != nil {
				return nil, "", err
			}
			return dev, "ESP32-S31 at " + dev.Address(), nil
		}
		dev, err := openESPSDR(espsdr.Spec{Port: src.espsdr, GPIO: gpio}, log)
		if err != nil {
			return nil, "", err
		}
		return dev, fmt.Sprintf("%s on %s", dev.Board().Identity.Chip(), src.espsdr), nil
	}
	dev, info, err := openCaptureDevice(src.serial)
	if err != nil {
		return nil, "", err
	}
	return dev, fmt.Sprintf("%s[%s]", info.Driver, info.Serial), nil
}

// espsdrOnNetwork reports whether an -espsdr value names an ESP32-S31 on
// the network rather than a serial port.
func espsdrOnNetwork(v string) bool {
	_, _, ok := espsdr.S31Address(v)
	return ok
}

// espNetRate fits a one-shot tool's rate to an ESP32-S31 on the network:
// without an explicit rate it takes the rate the board opened at, since
// the board streams at a handful of rates and the tools' defaults are
// none of them.
func espNetRate(dev sdr.Device, explicit bool, rate *uint) {
	nd, ok := dev.(*espsdr.NetDevice)
	if !ok || explicit {
		return
	}
	if hw, err := nd.ActualSampleRate(); err == nil {
		*rate = uint(hw)
	}
}

// burstSource is a device whose StreamIQ chunks may be separate bursts
// with gaps between them (an ESP-SDR board); BurstSamples is 0 while it
// streams continuously.
type burstSource interface {
	BurstSamples() int
	ActualSampleRate() (uint32, error)
}

// espSourceAt reports whether dev is an ESP-SDR board (espsdr) and, if so,
// whether it delivers bursts at the rate the tool will run (burst). An
// explicit rate is set first, since an ESP32-S3 streams continuously at
// its stream rates (15.625 to 250 kS/s) and captures bursts at the others.
func espSourceAt(dev sdr.Device, explicitRate bool, rate uint32) (src burstSource, espsdr, burst bool, err error) {
	src, espsdr = dev.(burstSource)
	if !espsdr {
		return nil, false, false, nil
	}
	if explicitRate {
		if err := dev.SetSampleRate(rate); err != nil {
			return nil, true, false, fmt.Errorf("set sample rate: %w", err)
		}
	}
	return src, true, src.BurstSamples() > 0, nil
}

// fractionalPPM is a device that takes a fractional ppm correction (an
// ESP-SDR board, whose crystal error at 2.4 GHz is 2.4 kHz per ppm).
type fractionalPPM interface {
	SetPPMFloat(ppm float64) error
}

// setToolPPM applies a one-shot tool's -ppm. A device whose driver takes
// whole ppm only refuses a fraction rather than rounding it.
func setToolPPM(dev sdr.Device, ppm float64) error {
	if f, ok := dev.(fractionalPPM); ok {
		return f.SetPPMFloat(ppm)
	}
	if ppm != math.Trunc(ppm) {
		return fmt.Errorf("-ppm %g: this SDR's driver takes whole ppm", ppm)
	}
	return dev.SetPPM(int(ppm))
}

// explicitFlags is the set of flags given on the command line.
func explicitFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// powerSettleBurst is the retune discard for a burst source: the device
// drops every burst captured before a retune itself, so this only empties
// what was already queued.
const powerSettleBurst = 10 * time.Millisecond

// burstFFTCheck refuses a plan whose FFT frames are longer than the
// device's bursts: a frame would span the gap between two of them.
func burstFFTCheck(plan powersweep.Plan, burstSamples int) error {
	if plan.FFTSize <= burstSamples {
		return nil
	}
	return fmt.Errorf("-f asks for %.1f Hz bins, a %d-point FFT, but the board captures bursts of %d samples and a frame cannot span "+
		"the gap between two of them: ask for bins of at least %.0f Hz, or a lower -rate",
		plan.BinHz, plan.FFTSize, burstSamples, plan.SampleRateHz/float64(burstSamples))
}

// burstBanner says what a burst source's samples are.
func burstBanner(tool string, burstSamples int, rate uint32) string {
	return fmt.Sprintf("%s: the ESP-SDR board captures bursts of %d samples (%.0f µs at %.4g MS/s) and sends each to the host before "+
		"taking the next, so its samples cover a small share of the time, with gaps between bursts\n",
		tool, burstSamples, float64(burstSamples)/float64(rate)*1e6, float64(rate)/1e6)
}

// burstGainNote says what -gain means for an ESP-SDR board.
func burstGainNote(tool string, gainTenth int) string {
	if gainTenth < 0 {
		return fmt.Sprintf("%s: gain is the chip's AGC, which does not protect the converter from a strong continuous signal; a manual -gain (an index ×10) avoids clipping\n", tool)
	}
	return fmt.Sprintf("%s: -gain %d selects the board's gain index %d: an entry in the chip's gain table, not dB\n", tool, gainTenth, (gainTenth+5)/10)
}

// powerBurstNote replaces the short-source note for a burst source: a sweep
// that integrated far fewer samples than real time gives is what bursts are.
func powerBurstNote(sweep int, pct float64, plan powersweep.Plan, burstSamples int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "power: note — each hop of sweep %d averaged %.1f%% of the samples real time gives at %.0f S/s: ", sweep, pct, plan.SampleRateHz)
	fmt.Fprintf(&b, "the board sends one %d-sample burst at a time over its serial link. ", burstSamples)
	b.WriteString("The levels are not affected; each hop averaged fewer FFT frames, and a signal on the air only between bursts is missed. ")
	b.WriteString("A longer -i gives each hop more bursts. The CSV's samples column has each hop's count.\n")
	return b.String()
}

// captureDefaultBursts is how many bursts `capture` records from a burst
// source when -seconds is not given.
const captureDefaultBursts = 64

// burstCaptureSettings fits `capture`'s flags to a burst source: without
// -sample-rate it takes the rate the board opened at, and without -seconds
// it records captureDefaultBursts bursts. Filtering (-bandwidth, -decimate,
// -centers, -bundle's slice) is refused: a filter run across the gap
// between two bursts smears one into the next.
func burstCaptureSettings(explicit map[string]bool, src burstSource, rate *uint, seconds *float64, filters bool) error {
	if filters {
		return errors.New("-bandwidth, -decimate, -centers and -bundle filter the stream, and a filter run across the gaps between an ESP-SDR board's bursts smears each burst into the next: record the bursts as they are")
	}
	if !explicit["sample-rate"] {
		hw, err := src.ActualSampleRate()
		if err != nil {
			return err
		}
		*rate = uint(hw)
	}
	if !explicit["seconds"] {
		*seconds = float64(captureDefaultBursts*src.BurstSamples()) / float64(*rate)
	}
	return nil
}

// captureBurstStall is how long `capture` waits for a burst source's next
// burst before it ends the recording with errCaptureStalled: far longer
// than one burst takes over a 1 Mbaud UART (about 0.2 s), and longer than
// the driver's own retries of one burst (four attempts of at most a 3 s
// reply, a 1 s payload stall and a 2 s resynchronization), after which it
// ends the stream itself.
const captureBurstStall = 30 * time.Second

// errCaptureStalled ends a burst source's recording when it stops sending.
var errCaptureStalled = errors.New("the board stopped sending bursts")
