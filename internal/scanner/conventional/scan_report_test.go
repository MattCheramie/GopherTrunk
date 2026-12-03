package conventional

import (
	"context"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The #1329 reporter's 2 Dec run (v1.4.6, the noise-squelch build, gain
// automatic) opened no call in a minute on their PMR446 scan list, and the
// log said nothing from the scanner at all: there was no way to tell a
// scanner that ran and heard nothing from one that never ran, nor where the
// empty channels sat against squelch_dbfs at that gain. A quiet run now
// says it is scanning and, after one pass, what every channel read.

func pmrList(n int) []Channel {
	out := make([]Channel, n)
	for i := range out {
		out[i] = Channel{Label: "PMR446 ch" + strconv.Itoa(i+1), FrequencyHz: uint32(446_006_250 + 12_500*i),
			Mode: "nfm", SquelchDbFS: -60}
	}
	return out
}

func newReportTestScanner(t *testing.T, chans []Channel, locked []uint32, src *scriptedIQ, logs *syncBuffer) (*Scanner, *posEngine) {
	t.Helper()
	eng := &posEngine{src: src}
	s, err := New(Options{
		Log:   slog.New(slog.NewTextHandler(logs, nil)),
		Tuner: &fakeTuner{}, IQ: src, Engine: eng, Recorder: fakeRecorder{},
		DeviceSerial: "plutosky", SystemName: "scanner",
		Channels:           chans,
		LockedOutHz:        locked,
		SampleRateHz:       mmrRate,
		MinDwellPerChannel: 300 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, eng
}

func logField(t *testing.T, line, key string) string {
	t.Helper()
	m := regexp.MustCompile(`\b` + key + `=("[^"]*"|\S+)`).FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("%s missing from %q", key, line)
	}
	return strings.Trim(m[1], `"`)
}

func logFloat(t *testing.T, line, key string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(logField(t, line, key), 64)
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	return v
}

func onlyLine(t *testing.T, out, marker string) string {
	t.Helper()
	var hits []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, marker) {
			hits = append(hits, l)
		}
	}
	if len(hits) != 1 {
		t.Fatalf("%d lines with %q, want 1:\n%s", len(hits), marker, out)
	}
	return hits[0]
}

func TestScannerReportsFirstPassLevels(t *testing.T) {
	for _, tc := range []struct {
		name      string
		gain      float64 // on the real-noise capture: 6 = -37 dBFS in the channel
		wantLevel float64
		above     int
	}{
		// The AGC case of 17 Nov: noise 23 dB over squelch_dbfs, screened
		// only by the noise squelch, which reads it as noise.
		{"noise above squelch_dbfs", 6, -37, 3},
		// A quiet front end: the level squelch alone keeps it shut.
		{"noise below squelch_dbfs", 6 / math.Pow(10, 30.0/20), -67, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &scriptedIQ{chunks: noiseChunks(shiftHz(loadCF32(t, mmrCapture), -500_000, mmrRate, tc.gain))}
			var logs syncBuffer
			s, eng := newReportTestScanner(t, pmrList(3), nil, src, &logs)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.Run(ctx)
			if n := eng.startCount(); n != 0 {
				t.Fatalf("%d calls opened on noise", n)
			}
			out := logs.String()

			start := onlyLine(t, out, `msg="conv: scanning"`)
			if got := logField(t, start, "channels"); got != "3" {
				t.Errorf("scanning line channels=%s, want 3", got)
			}
			if strings.Contains(start, "locked_out") {
				t.Errorf("scanning line names lockouts with none set: %s", start)
			}

			pass := onlyLine(t, out, "conv: first scan pass")
			if got := logField(t, pass, "channels"); got != "3" {
				t.Errorf("first pass channels=%s, want 3", got)
			}
			if got := logField(t, pass, "opened"); got != "0" {
				t.Errorf("first pass opened=%s, want 0", got)
			}
			for _, k := range []string{"quietest_level_dbfs", "loudest_level_dbfs"} {
				if v := logFloat(t, pass, k); math.Abs(v-tc.wantLevel) > 4 {
					t.Errorf("%s = %.1f, want about %.0f (the noise at this gain)", k, v, tc.wantLevel)
				}
			}
			if got := logField(t, pass, "loudest_squelch_dbfs"); got != "-60" {
				t.Errorf("loudest_squelch_dbfs=%s, want -60", got)
			}
			if got := logField(t, pass, "above_squelch"); got != strconv.Itoa(tc.above) {
				t.Errorf("above_squelch=%s, want %d", got, tc.above)
			}
			if tc.above > 0 {
				if q := logFloat(t, pass, "loudest_quieting_db"); math.Abs(q) > 3 {
					t.Errorf("loudest_quieting_db = %.1f, want about 0 on noise", q)
				}
			}
		})
	}
}

// A lap is one window per UNLOCKED channel: a locked channel is never
// visited, so it must not hold the report back.
func TestScannerFirstPassSkipsLockedChannels(t *testing.T) {
	src := &scriptedIQ{chunks: noiseChunks(agcNoise(t, -500_000))}
	var logs syncBuffer
	chans := pmrList(3)
	s, _ := newReportTestScanner(t, chans, []uint32{chans[1].FrequencyHz}, src, &logs)
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	_ = s.Run(ctx)
	out := logs.String()
	start := onlyLine(t, out, `msg="conv: scanning"`)
	if got := logField(t, start, "locked_out"); got != "1" {
		t.Errorf("scanning line locked_out=%s, want 1", got)
	}
	if !strings.Contains(start, "446018750") {
		t.Errorf("scanning line does not name the locked channel: %s", start)
	}
	pass := onlyLine(t, out, "conv: first scan pass")
	if got := logField(t, pass, "channels"); got != "2" {
		t.Errorf("first pass channels=%s, want the 2 unlocked", got)
	}
}

// A lockout is kept across restarts. With every channel locked out the
// scanner idled for good and said nothing; the 18 Nov run had locked out
// 446.00625 MHz. Now it warns once, and again only after a channel was
// scanned in between.
func TestScannerWarnsWhenEveryChannelIsLockedOut(t *testing.T) {
	src := &scriptedIQ{chunks: noiseChunks(agcNoise(t, -500_000))}
	var logs syncBuffer
	chans := pmrList(2)
	s, eng := newReportTestScanner(t, chans, []uint32{chans[0].FrequencyHz, chans[1].FrequencyHz}, src, &logs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()

	time.Sleep(400 * time.Millisecond)
	if n := strings.Count(logs.String(), "every channel on the scan list is locked out"); n != 1 {
		t.Fatalf("%d all-locked-out warnings in 400 ms, want 1:\n%s", n, logs.String())
	}
	if src.taken() != 0 {
		t.Fatalf("the scanner read %d chunks with every channel locked out", src.taken())
	}

	// Unlock one channel: the scanner scans it, then lock it again.
	s.UnlockoutChannel(0)
	deadline := time.Now().Add(2 * time.Second)
	for src.taken() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if src.taken() == 0 {
		t.Fatal("the scanner never scanned the unlocked channel")
	}
	s.LockoutChannel(0)
	deadline = time.Now().Add(2 * time.Second)
	for strings.Count(logs.String(), "every channel on the scan list is locked out") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if n := strings.Count(logs.String(), "every channel on the scan list is locked out"); n != 2 {
		t.Errorf("%d all-locked-out warnings, want 2 (once per time it happens)", n)
	}
	if n := eng.startCount(); n != 0 {
		t.Errorf("%d calls opened on noise", n)
	}
}

// A call that opens during the first lap counts toward it.
func TestFirstPassCountsAnOpenedChannel(t *testing.T) {
	var logs syncBuffer
	s := &Scanner{log: slog.New(slog.NewTextHandler(&logs, nil)), channels: pmrList(2),
		lockedOut: map[int]bool{}, opts: Options{DeviceSerial: "plutosky"}}
	s.noteLapWindow(0, s.channels[0], -30, nil, true)
	if strings.Contains(logs.String(), "first scan pass") {
		t.Fatal("reported before every channel had a window")
	}
	s.noteLapWindow(1, s.channels[1], math.Inf(-1), nil, false) // no stream: does not count
	if strings.Contains(logs.String(), "first scan pass") {
		t.Fatal("a window that measured nothing completed the pass")
	}
	s.noteLapWindow(1, s.channels[1], -70, nil, false)
	pass := onlyLine(t, logs.String(), "conv: first scan pass")
	if got := logField(t, pass, "opened"); got != "1" {
		t.Errorf("opened=%s, want 1", got)
	}
	if got := logField(t, pass, "above_squelch_hz"); !strings.Contains(got, "446006250") {
		t.Errorf("above_squelch_hz=%s, want 446006250", got)
	}
	s.noteLapWindow(0, s.channels[0], -20, nil, false)
	if n := strings.Count(logs.String(), "first scan pass"); n != 1 {
		t.Errorf("%d first-pass lines, want 1 per run", n)
	}
}
