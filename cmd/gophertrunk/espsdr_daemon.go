package main

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// espSDRSpecs turns the sdr.esp_sdr entries into driver specs and pool hints.
//
// Every board opens dedicated: a burst board's IQ arrives with gaps between
// the bursts, which no decoder, scanner or hunt can use, and a streaming
// board (an S3's stream, an S31 on the network) covers one band near
// 2.4 GHz, so no by-role consumer may take it; a decoder that names its
// serial may. A board with no sample_rate keeps the rate it opened at (a
// serial board: the lowest of 16 MS/s or more its chip offers; an S31: the
// rate the board is set to, 20 MS/s for one at 40) instead of
// sdr.sample_rate, which no chip need have. An empty gain leaves the
// board's own setting: a chip without a hardware AGC refuses "auto".
func espSDRSpecs(entries []config.ESPSDRConfig, log *slog.Logger) ([]espsdr.Spec, []sdr.Hint) {
	specs := make([]espsdr.Spec, 0, len(entries))
	hints := make([]sdr.Hint, 0, len(entries))
	for i, b := range entries {
		if strings.TrimSpace(b.Host) != "" {
			serial := config.ESPSDRSerial(b)
			specs = append(specs, espsdr.Spec{
				Host:         strings.TrimSpace(b.Host),
				Serial:       serial,
				Role:         "dedicated",
				BandwidthMHz: b.BandwidthMHz,
				BoardRate:    b.BoardRate,
				PPM:          b.PPM,
				DCCorrection: b.DCCorrection,
			})
			hints = append(hints, espSDRHint(serial, b, log))
			continue
		}
		if strings.TrimSpace(b.Port) == "" {
			log.Warn("daemon: sdr.esp_sdr entry has no port or host; skipping", "index", i)
			continue
		}
		reset, err := espsdr.ParseReset(b.Reset)
		if err != nil {
			log.Warn("daemon: sdr.esp_sdr entry has an unknown reset; using auto", "index", i, "err", err)
			reset = espsdr.ResetAuto
		}
		gpio, err := espsdr.ParseGPIOSettings(b.GPIO...)
		if err != nil {
			// Validate refused this already; a hand-built config gets
			// the board with its pins as they are.
			log.Warn("daemon: sdr.esp_sdr entry has a gpio setting the driver cannot read; leaving the pins as they are", "index", i, "err", err)
			gpio = nil
		}
		serial := config.ESPSDRSerial(b)
		specs = append(specs, espsdr.Spec{
			Port:             b.Port,
			GPIO:             gpio,
			Serial:           serial,
			Role:             "dedicated",
			Baud:             b.Baud,
			Reset:            reset,
			BandwidthMHz:     b.BandwidthMHz,
			BurstSpectraOnly: strings.EqualFold(strings.TrimSpace(b.Spectrum), "bursts"),
			// The correction rides the spec, not the hint: the pool
			// applies a hint's ppm in whole ppm, and at 2.4 GHz a
			// fraction of one is kilohertz.
			PPM: b.PPM,
		})
		hints = append(hints, espSDRHint(serial, b, log))
	}
	return specs, hints
}

// espSDRHint is the pool hint for one board: dedicated, at its own rate
// when it has no sample_rate, with its gain when it has one.
func espSDRHint(serial string, b config.ESPSDRConfig, log *slog.Logger) sdr.Hint {
	h := sdr.Hint{
		Serial:       serial,
		Role:         sdr.RoleDedicated,
		Dedicated:    true,
		SampleRateHz: b.SampleRate,
		OwnRate:      b.SampleRate == 0,
	}
	if g := strings.TrimSpace(b.Gain); g != "" {
		gain, ok := parseGain(g)
		if !ok {
			log.Warn("daemon: ignoring unparseable sdr.esp_sdr gain", "serial", serial, "gain", b.Gain)
		} else {
			h = h.WithGain(gain)
		}
	}
	return h
}

// tuneESPSDRBoards tunes each board with a center_freq_hz to it at start-up,
// through its broker so the Spectrum view reads the frequency back. A board
// that refuses it (out of its range, absent) is a warning: the view can
// still tune it.
func (d *Daemon) tuneESPSDRBoards(cfg config.Config, log *slog.Logger) {
	for _, b := range cfg.SDR.ESPSDR {
		if b.CenterFreqHz == 0 {
			continue
		}
		serial := config.ESPSDRSerial(b)
		br := d.iqBrokers[serial]
		if br == nil {
			continue
		}
		if err := br.SetCenterFreqHz(b.CenterFreqHz); err != nil {
			log.Warn("daemon: ESP-SDR board did not take its center_freq_hz", "serial", serial,
				"center_freq_hz", b.CenterFreqHz, "err", err)
			continue
		}
		log.Info("ESP-SDR board tuned", "serial", serial, "center_freq_hz", b.CenterFreqHz)
	}
}

// burstIQRefusal says why a view that needs IQ without gaps (what: "listening",
// "demodulating audio") cannot use serial, or "" when it can: a board that
// delivers its IQ in bursts has a gap between every two of them.
func burstIQRefusal(serial string, br *iqtap.Broker, what string) string {
	n, burst := sdr.IsBurstDevice(br.Inner())
	if !burst {
		return ""
	}
	return fmt.Sprintf("%s delivers IQ in bursts of %d samples with gaps between them; %s needs a continuous stream (the board serves the Spectrum view and Signal Lab)", serial, n, what)
}
