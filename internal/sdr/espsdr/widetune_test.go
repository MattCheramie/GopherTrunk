package espsdr

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// c5Board is the fake board as an ESP32-C5: its INFO, its six rates and its
// 11–48 MHz filter.
func c5Board(t *testing.T) *espsdrtest.Board {
	b := espsdrtest.NewBoard(t)
	b.Info = "C5SDR 6 burst 16380"
	b.Limits = `LIMITS {"gain":[0,82,1],"bandwidth":[11,48,1,0],"rates":[80000000,40000000,20000000,10000000,8000000,4000000],"bits":[8,10]}`
	b.Version = `VERSION {"revision":"3ab3b65","build_date":"2026-11-16","build_timestamp":"2026-11-16T21:13:26Z","profile":"esp32c5"}`
	b.BandwidthMin, b.BandwidthMax = 11, 48
	return b
}

// TestC5TunesIntoItsFiveGHzBand: 5805.25 MHz is above what SetCenterFreq
// can carry. Through sdr.TuneHz the board is sent FREQ 5805 and the host
// mixes the 250 kHz left over, so a tone there lands at DC.
func TestC5TunesIntoItsFiveGHzBand(t *testing.T) {
	b := c5Board(t)
	b.ToneHz = 5_805_250_000
	d := openFake(t, b, Spec{})
	if lo, hi, ok := sdr.TuneRangeHz(d); !ok || lo != 100_000_000 || hi != 6_000_000_000 {
		t.Fatalf("range %d–%d (%v), want the accepted 100–6000 MHz", lo, hi, ok)
	}
	if err := sdr.TuneHz(d, 5_805_250_000); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(b.Commands(), "FREQ 5805") {
		t.Fatalf("commands = %q, want FREQ 5805", b.Commands())
	}
	ch, err := d.StreamIQ(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	iq := nextBurst(t, ch)
	if p := toneAt(iq, 0); p < 0.95 {
		t.Fatalf("power at DC = %.3f of the burst, want the 5805.25 MHz tone there", p)
	}
	if err := d.SetCenterFreqHz(6_020_000_000); err == nil {
		t.Fatal("a frequency the firmware does not accept was tuned")
	}
}

// warnLog keeps the warnings a test's device logs.
type warnLog struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnLog) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (w *warnLog) Handle(_ context.Context, r slog.Record) error {
	w.mu.Lock()
	w.msgs = append(w.msgs, r.Message)
	w.mu.Unlock()
	return nil
}
func (w *warnLog) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnLog) WithGroup(string) slog.Handler      { return w }

func (w *warnLog) matching(s string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, m := range w.msgs {
		if strings.Contains(m, s) {
			out = append(out, m)
		}
	}
	return out
}

// TestWarnsOutsideExpectedReception: tuning an S3 outside 1850–2750 MHz
// works (the firmware takes it) and warns once each time the tuning leaves
// that range, not on every retune of a sweep.
func TestWarnsOutsideExpectedReception(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	withBoard(t, b, 0)
	w := &warnLog{}
	d, err := Open(Spec{Port: "/dev/ttyACM9"}, slog.New(w))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, mhz := range []uint64{2440, 3100, 3200, 2440, 3100} {
		if err := d.SetCenterFreqHz(mhz * 1_000_000); err != nil {
			t.Fatalf("%d MHz: %v", mhz, err)
		}
	}
	got := w.matching("outside 1850–2750 MHz")
	if len(got) != 2 || !strings.Contains(got[0], "3100.000 MHz") {
		t.Fatalf("warnings %q, want two (one each time the tuning left the range), the first at 3100 MHz", got)
	}
}
