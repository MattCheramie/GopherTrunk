package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// TestESPSDRSurveyCommand: the command prints a line per step and the
// summary, and the CSV holds every step, on a fake board whose PLL locks
// only at 2400–2460 MHz.
func TestESPSDRSurveyCommand(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Lock = [][2]int{{2400, 2460}}
	b.ToneAmp, b.Noise = 0, 0.01
	for _, f := range []float64{2383.1e6, 2391.7e6, 2397.2e6, 2404.9e6, 2411.3e6, 2415.8e6, 2423.4e6, 2428.1e6,
		2436.6e6, 2441.2e6, 2449.9e6, 2454.3e6, 2461.7e6, 2468.2e6, 2474.6e6, 2481.0e6, 2489.4e6} {
		b.Tones = append(b.Tones, espsdrtest.Tone{Hz: f, Amp: 0.05})
	}
	useFakeESPSDR(t, b)
	d, err := openESPSDR(espsdr.Spec{Port: "/dev/ttyFAKE0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	out := filepath.Join(t.TempDir(), "survey.csv")
	var w, errw bytes.Buffer
	code := espsdrSurvey(context.Background(), d, surveyRun{
		opts: espsdr.SurveyOptions{FromMHz: 2380, ToMHz: 2480, StepMHz: 20},
		rate: 16_000_000, gain: -1, out: out,
	}, &w, &errw)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errw.String())
	}
	text := w.String()
	for _, s := range []string{"ESP32-S3, 6 steps from 2380 to 2480 MHz, 16 MS/s", " 2420 MHz  follows",
		" 2380 MHz  stuck", " 2480 MHz  stuck", "followed the tune at 2400–2440 MHz"} {
		if !strings.Contains(text, s) {
			t.Errorf("output lacks %q:\n%s", s, text)
		}
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 7 || rows[0][0] != "mhz" || rows[1][0] != "2380" || rows[3][1] != "follows" {
		t.Fatalf("csv rows %q", rows)
	}
}
