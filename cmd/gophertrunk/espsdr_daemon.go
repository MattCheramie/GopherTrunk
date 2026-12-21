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
// Every board opens dedicated: its IQ arrives in bursts with gaps between
// them, which no decoder, scanner or hunt can use, so no by-role consumer
// may take it. A board with no sample_rate keeps the rate it opened at (the
// lowest of 16 MS/s or more its chip offers) instead of sdr.sample_rate,
// which no chip has. An empty gain leaves the board's own setting: a chip
// without a hardware AGC refuses "auto".
func espSDRSpecs(entries []config.ESPSDRConfig, log *slog.Logger) ([]espsdr.Spec, []sdr.Hint) {
	specs := make([]espsdr.Spec, 0, len(entries))
	hints := make([]sdr.Hint, 0, len(entries))
	for i, b := range entries {
		if strings.TrimSpace(b.Port) == "" {
			log.Warn("daemon: sdr.esp_sdr entry has no port; skipping", "index", i)
			continue
		}
		reset, err := espsdr.ParseReset(b.Reset)
		if err != nil {
			log.Warn("daemon: sdr.esp_sdr entry has an unknown reset; using auto", "index", i, "err", err)
			reset = espsdr.ResetAuto
		}
		serial := config.ESPSDRSerial(b)
		specs = append(specs, espsdr.Spec{
			Port:             b.Port,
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
		hints = append(hints, h)
	}
	return specs, hints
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
