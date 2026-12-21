package espsdr

import (
	"strings"
	"testing"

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
