package espsdr

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// TestProbeReportsOldFirmware: probe opens a board Open refuses, says why,
// and still takes its test burst, so an owner can see the board works
// before updating it.
func TestProbeReportsOldFirmware(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Version = `VERSION {"revision":"0df9857","build_date":"2026-11-09","build_timestamp":"2026-11-09T10:00:00Z","profile":"esp32s3"}`
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	rep, err := Probe(Spec{Port: "/dev/ttyACM9"}, 2_440_000_000, 0, 200, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if rep.FirmwareCurrent {
		t.Fatal("a build of 9 Nov 2026 was reported current")
	}
	if rep.Burst == nil {
		t.Fatal("no test burst")
	}
	if rep.Burst.Samples != 8192 || rep.Burst.Bits != 10 || rep.Burst.RateHz != 16_000_000 || rep.Burst.Gain != 20 {
		t.Errorf("burst %+v, want 8192 10-bit samples at 16 MS/s, gain index 20", *rep.Burst)
	}
	s := rep.String()
	for _, want := range []string{"ESP32-S3", "TOO OLD for GopherTrunk", "accepted is not received", "test burst: 8192 samples at 2440.0000 MHz", "CRC good"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q:\n%s", want, s)
		}
	}
	if !containsLine(b.Commands(), "GAIN MANUAL 20") || !containsLine(b.Commands(), "FREQ 2440") {
		t.Errorf("board saw %v, want GAIN MANUAL 20 and FREQ 2440", b.Commands())
	}
}

// TestProbeWithoutBurst: -freq 0 reports the board and takes no burst.
func TestProbeWithoutBurst(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	rep, err := Probe(Spec{Port: "/dev/ttyACM9"}, 0, 0, -1, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.FirmwareCurrent || rep.Burst != nil {
		t.Fatalf("current %v, burst %v: want a current board and no burst", rep.FirmwareCurrent, rep.Burst)
	}
	for _, c := range b.Commands() {
		if strings.HasPrefix(c, "CAP16") || strings.HasPrefix(c, "CAP20") {
			t.Fatalf("board saw %q", c)
		}
	}
}

func containsLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// TestProbeRunsTheStream: on an S3 over native USB, probe says the board
// streams and, when asked, runs the stream and reports what arrived and
// what was lost.
func TestProbeRunsTheStream(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.ToneHz, b.ToneAmp = 2_440_040_000, 0.5
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	// Drop a frame once the run is going (a drop before its first frame
	// has no index to be measured against).
	go func() {
		for i := 0; i < 400 && b.IQSFrames() < 10; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		b.SetIQSDropFrames(1)
	}()
	rep, err := ProbeWith(Spec{Port: "/dev/ttyACM9"}, ProbeOptions{
		FreqHz: 2_440_000_000, GainTenth: 300, StreamFor: 600 * time.Millisecond,
	}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.StreamOK || rep.Stream == nil {
		t.Fatalf("stream ok %v, run %v", rep.StreamOK, rep.Stream)
	}
	st := rep.Stream
	if st.RateHz != 250_000 || st.Bits != 8 {
		t.Errorf("run at %d S/s, %d-bit; want 250 kS/s, 8-bit", st.RateHz, st.Bits)
	}
	if st.Stats.Samples < 50_000 {
		t.Errorf("%d samples in 0.6 s at 250 kS/s", st.Stats.Samples)
	}
	if st.Stats.Gaps != 1 || st.Stats.LostSamples == 0 {
		t.Errorf("stats %+v, want the dropped frame as one gap", st.Stats)
	}
	// A 0.5 tone is -6 dBFS.
	if math.Abs(st.LevelDBFS+6) > 1 {
		t.Errorf("level %.1f dBFS, want about -6", st.LevelDBFS)
	}
	s := rep.String()
	for _, want := range []string{"stream:     continuous IQ at 15.625 kS/s", "test stream: 600ms at 2440.0000 MHz, 250 kS/s, 8-bit", "in 1 gaps", "the stream lost IQ"} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q:\n%s", want, s)
		}
	}
	if !slices.Contains(b.Commands(), "IQS 0 64 8 6 7 2") {
		t.Errorf("no IQS run in %q", b.Commands())
	}
}

// TestProbeSaysWhyNoStream: a board that cannot stream says why, and
// asking for a run is not an error.
func TestProbeSaysWhyNoStream(t *testing.T) {
	for _, c := range []struct {
		name, info, transport string
		kind                  serialport.Kind
		want                  string
	}{
		{"C6", "C6SDR 6 burst 16380", "TRANSPORT USB 0", serialport.KindUSBSerialJTAG, "only the ESP32-S3 firmware streams; this is an ESP32-C6"},
		{"S3 on a UART", "S3SDR 6 burst 16380", "TRANSPORT UART 2000000", serialport.KindUARTBridge, "the ESP32-S3 streams only over its native USB port; this board is on its UART"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := espsdrtest.NewBoard(t)
			b.Info, b.Transport = c.info, c.transport
			withBoard(t, b, c.kind)
			rep, err := ProbeWith(Spec{Port: "/dev/ttyACM9"}, ProbeOptions{FreqHz: 2_440_000_000, GainTenth: -1, StreamFor: time.Second}, quiet)
			if err != nil {
				t.Fatal(err)
			}
			if rep.StreamOK || rep.Stream != nil {
				t.Fatalf("stream ok %v, run %v", rep.StreamOK, rep.Stream)
			}
			if s := rep.String(); !strings.Contains(s, "stream:     no continuous IQ: "+c.want) {
				t.Errorf("report lacks %q:\n%s", c.want, s)
			}
			for _, cmd := range b.Commands() {
				if strings.HasPrefix(cmd, "IQS") {
					t.Errorf("board saw %q", cmd)
				}
			}
		})
	}
}
