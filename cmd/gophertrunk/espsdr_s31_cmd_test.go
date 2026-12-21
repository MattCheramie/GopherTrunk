package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/listen"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// TestOpenSourceDeviceOpensAnS31: -espsdr with a network address opens an
// ESP32-S31 over Ethernet, named by its address; it streams (no bursts) and
// a tool without an explicit rate takes the board's own.
func TestOpenSourceDeviceOpensAnS31(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	dev, name, err := openSourceDevice(sdrSource{espsdr: b.Host}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if _, ok := dev.(*espsdr.NetDevice); !ok {
		t.Fatalf("%T, want *espsdr.NetDevice", dev)
	}
	if name != "ESP32-S31 at "+b.Host {
		t.Errorf("name %q", name)
	}
	_, esp, burst, err := espSourceAt(dev, false, 2_400_000)
	if err != nil || !esp || burst {
		t.Fatalf("esp %v burst %v (%v), want a streaming ESP-SDR source", esp, burst, err)
	}
	rate := uint(2_400_000)
	espNetRate(dev, false, &rate)
	if rate != 16_000_000 {
		t.Errorf("rate %d without -rate, want the board's 16 MS/s", rate)
	}
	rate = 2_400_000
	espNetRate(dev, true, &rate)
	if rate != 2_400_000 {
		t.Errorf("an explicit rate was changed to %d", rate)
	}
	// A serial port is still a serial port.
	for _, v := range []string{"/dev/ttyACM0", "COM5", "/dev/cu.usbmodem1101"} {
		if espsdrOnNetwork(v) {
			t.Errorf("%q read as a network address", v)
		}
	}
}

// TestListenOverAnS31: `listen -espsdr <address>` runs the board's stream
// at 4 MS/s (filtered down from 16 on a Gigabit link), tuned beside the
// channel, and a carrier 1 kHz above the
// frequency comes out of USB as a 1 kHz tone; a rate the firmware does not
// stream is refused with the ones it does.
func TestListenOverAnS31(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) { b.ToneHz, b.ToneAmp = 2_350_501_000, 60 })
	dev, _, err := openSourceDevice(sdrSource{espsdr: b.Host}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if err := listenCmdESPCheck(dev, 2_400_000); err == nil || !strings.Contains(err.Error(), "streams at") {
		t.Errorf("2.4 MS/s on an S31: %v, want the firmware's rates named", err)
	}
	if err := listenCmdESPCheck(dev, listenCmdS31Rate); err != nil {
		t.Fatal(err)
	}
	ses, err := prepareListenCmd(dev, listenCmdOptions{
		freqHz: 2_350_500_000, mode: listen.ModeUSB, sdrRateHz: listenCmdS31Rate, offset: "auto", gainTenthDB: 300,
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	sink := &memSink{}
	cfg := listenTestConfig(ses, 0.5)
	if _, err := listenCmdStream(t.Context(), dev, ses.rx, ses.rs, cfg, sink); err != nil {
		t.Fatal(err)
	}
	if level := tailToneLevel(t, sink.samples(), ses.audioRateHz); level < 0.05 {
		t.Errorf("1 kHz tone at %.3f of full scale: the carrier did not come through", level)
	}
	// 4 MS/s on a Gigabit link is filtered down from the board's 16.
	_, rate, gain, agc, _ := b.Settings()
	if rate != 16_000_000 || gain != 30 || agc {
		t.Errorf("board at %d S/s gain %d agc %v, want 16 MS/s, manual gain 30", rate, gain, agc)
	}
}

// TestESPSDRProbeHost: `espsdr probe -host` prints the board's status and
// a test stream's counts, and refuses a frequency the firmware cannot tune.
func TestESPSDRProbeHost(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	var w, errw bytes.Buffer
	code := espsdrProbeNet(&w, &errw, b.Host, 2412, 4_000_000, 300, 500*time.Millisecond, true, quietLog())
	if code != 0 {
		t.Fatalf("exit %d: %s%s", code, errw.String(), w.String())
	}
	for _, want := range []string{"ESP-SDR RX", "4 MS/s (the board at 16 MS/s, filtered down on this host)", "2412", "not judged"} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, w.String())
		}
	}
	w.Reset()
	if code := espsdrProbeNet(&w, &errw, b.Host, 900, 0, -1, 0, true, quietLog()); code != 2 || !strings.Contains(errw.String(), "2150") {
		t.Errorf("900 MHz: exit %d, %q", code, errw.String())
	}
	errw.Reset()
	if code := espsdrProbeNet(&w, &errw, "/dev/ttyACM0", 2412, 0, -1, 0, true, quietLog()); code != 2 || !strings.Contains(errw.String(), "not an IPv4") {
		t.Errorf("a serial port as -host: exit %d, %q", code, errw.String())
	}
}

// s31CmdHelperEnv carries a command line (fields joined by \x1f) to the
// child process TestS31CommandHelper runs it in: `capture` and `power` end
// with os.Exit, so they run in a child.
const s31CmdHelperEnv = "GT_S31_CMD_ARGS"

// TestS31CommandHelper is not a test: it runs one command for
// runS31Command in a child process.
func TestS31CommandHelper(t *testing.T) {
	v := os.Getenv(s31CmdHelperEnv)
	if v == "" {
		t.Skip("runs only as runS31Command's child")
	}
	args := strings.Split(v, "\x1f")
	switch args[0] {
	case "capture":
		runCapture(args[1:])
	case "power":
		runPower(args[1:])
	default:
		t.Fatalf("unknown command %q", args[0])
	}
	os.Exit(0)
}

// runS31Command runs a gophertrunk command against the fake board in a
// child process and returns its exit error and what it printed.
func runS31Command(t *testing.T, args ...string) (error, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestS31CommandHelper$")
	cmd.Env = append(os.Environ(), s31CmdHelperEnv+"="+strings.Join(args, "\x1f"))
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err, out.String()
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("%v did not finish:\n%s", args, out.String())
	}
	return nil, ""
}

// TestCaptureFromAnS31: `capture -espsdr <address>` records the board's
// stream at the rate asked for (4 MS/s, filtered down from the board's 16
// on a Gigabit link), as long as asked for, and the sidecar carries that
// rate and frequency.
func TestCaptureFromAnS31(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	path := filepath.Join(t.TempDir(), "s31.cs16")
	err, out := runS31Command(t, "capture", "-espsdr", b.Host, "-freq", "2412000000", "-sample-rate", "4000000",
		"-seconds", "0.25", "-format", "cs16", "-gain", "300", "-out", path)
	if err != nil {
		t.Fatalf("capture: %v\n%s", err, out)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(4_000_000 * 0.25 * 4); st.Size() != want {
		t.Errorf("%d bytes, want %d (0.25 s of cs16 at 4 MS/s)\n%s", st.Size(), want, out)
	}
	meta, err := os.ReadFile(strings.TrimSuffix(path, ".cs16") + ".metadata.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		t.Fatal(err)
	}
	if m["sample_rate_hz"] != 4e6 || m["center_freq_hz"] != 2.412e9 {
		t.Errorf("sidecar %s", meta)
	}
	if freq, rate, gain, _, _ := b.Settings(); freq != 2_412_000_000 || rate != 16_000_000 || gain != 30 {
		t.Errorf("board at %d Hz, %d S/s, gain %d; want 2412 MHz, 16 MS/s (filtered to 4 on the host), gain 30", freq, rate, gain)
	}
}

// TestPowerSweepOverAnS31: `power -espsdr <address>` sweeps the board hop
// by hop (each retune a new epoch of the board's stream) and the tone lands
// in its bin, and only there: at the firmware's own unfiltered 4 MS/s it
// also showed 4 MHz away, folded in from the next hop's band.
func TestPowerSweepOverAnS31(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	path := filepath.Join(t.TempDir(), "s31.csv")
	err, out := runS31Command(t, "power", "-espsdr", b.Host, "-f", "2405M:2420M:50k", "-rate", "4000000",
		"-gain", "300", "-i", "2", "-1", "-out", path)
	if err != nil {
		t.Fatalf("power: %v\n%s", err, out)
	}
	csv, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(csv)), "\n")
	if len(lines) < 5 {
		t.Fatalf("%d CSV lines, want a hop each of 15 MHz in 3 MHz hops:\n%s\n%s", len(lines), csv, out)
	}
	bestDB, bestHz := -999.0, 0.0
	for _, line := range lines {
		f := strings.Split(line, ", ")
		low, _ := strconv.ParseFloat(f[2], 64)
		step, _ := strconv.ParseFloat(f[4], 64)
		for j, v := range f[6:] {
			db, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatalf("bad dB %q in %q", v, line)
			}
			if db > bestDB {
				bestDB, bestHz = db, low+float64(j)*step
			}
		}
	}
	if math.Abs(bestHz-2_412_300_000) > 50_000 {
		t.Fatalf("loudest bin %.1f dBFS at %.0f Hz, want the tone at 2412.3 MHz\n%s", bestDB, bestHz, out)
	}
	if b.Epoch() < uint32(len(lines)) {
		t.Errorf("board epoch %d after %d hops: each hop should have retuned it", b.Epoch(), len(lines))
	}
}
