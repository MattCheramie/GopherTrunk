package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
)

// TestGPIOSettingsAgreeWithConfig: the config check and the driver's parser
// are two readings of one setting, so a gpio entry that passes the config
// must reach the board as written, and one the driver refuses must not
// pass the config.
func TestGPIOSettingsAgreeWithConfig(t *testing.T) {
	for _, s := range []string{
		"4=1", "14=0", "0=z", "63=Z", "4=off", "4=low", "4=high", " 4 = 1 ",
		"64=1", "-1=1", "4=2", "4=", "=1", "4", "a=1", "04=1", "4=hi", "",
	} {
		_, cfgErr := config.ESPSDRGPIOSetting(s)
		pins, drvErr := espsdr.ParseGPIOSettings(s)
		if s == "" {
			// An empty list is no setting to the driver; the config never
			// sees one (a YAML list has no empty entries that mean nothing).
			continue
		}
		if (cfgErr == nil) != (drvErr == nil) {
			t.Errorf("%q: config says %v, driver says %v", s, cfgErr, drvErr)
			continue
		}
		if cfgErr == nil {
			pin, _ := config.ESPSDRGPIOSetting(s)
			if len(pins) != 1 || pins[0].Pin != pin {
				t.Errorf("%q: config pin %d, driver %v", s, pin, pins)
			}
		}
	}
}

// TestOpenSourceDeviceDrivesGPIO: -gpio reaches the board on open, and is
// refused where it cannot apply rather than ignored.
func TestOpenSourceDeviceDrivesGPIO(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	dev, _, err := openSourceDevice(sdrSource{espsdr: "/dev/ttyFAKE0", gpio: "4=1, 14=0"}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	if got := b.GPIO(); got[4] != "1" || got[14] != "0" || got[5] != "Z" {
		t.Errorf("board pins %v, want 4=1 14=0 and the rest Z", got)
	}

	for _, c := range []struct {
		src sdrSource
		why string
	}{
		{sdrSource{gpio: "4=1"}, "-espsdr <port>"},
		{sdrSource{serial: "00000001", gpio: "4=1"}, "-espsdr <port>"},
		{sdrSource{espsdr: "192.168.1.50", gpio: "4=1"}, "has none"},
		{sdrSource{espsdr: "/dev/ttyFAKE0", gpio: "4=on"}, "-gpio"},
		{sdrSource{espsdr: "/dev/ttyFAKE0", gpio: "9=1"}, "GPIO 9"},
	} {
		dev, _, err := openSourceDevice(c.src, quietLog())
		if err == nil {
			dev.Close()
		}
		if err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%+v: err = %v, want one naming %q", c.src, err, c.why)
		}
	}
}

// TestFormatBoardStatus prints a serial board's status after a stream, and
// an S31's after its DC calibration ran.
func TestFormatBoardStatus(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	d, err := openESPSDR(espsdr.Spec{Port: "/dev/ttyFAKE0", GPIO: []sdr.GPIOPin{{Pin: 14, State: "1"}}}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	out := formatBoardStatus(d.Report())
	for _, want := range []string{
		"board:         ESP32-S3 on ",
		"mode:          idle at 16 MS/s, 10-bit",
		"tuned:         not yet",
		"gain:          AGC (max ",
		"GPIO:          1=Z 2=Z 4=Z 5=Z 14=1 21=Z",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	var w bytes.Buffer
	if code := espsdrGPIOReport(&w, d.Report()); code != 0 || !strings.Contains(w.String(), "GPIO 14\t1\tdriven high\n") {
		t.Errorf("gpio report (%d):\n%s", code, w.String())
	}

	s31 := espsdrtest.NewS31Board(t)
	nd, err := espsdr.OpenNet(espsdr.Spec{Host: s31.Host}, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	defer nd.Close()
	st := nd.Report(context.Background())
	out = formatBoardStatus(st)
	for _, want := range []string{
		"board:         ESP32-S31 on ",
		"link:          ",
		"board drops:   0 capture overruns, 0 ring, 0 transport",
		"DC correction: on",
		"GPIO:          none (the firmware has no GPIO outputs)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	w.Reset()
	if code := espsdrGPIOReport(&w, st); code != 1 || !strings.Contains(w.String(), "no GPIO outputs") {
		t.Errorf("gpio report on the S31 (%d): %s", code, w.String())
	}
}

// TestDaemonDrivesAnESPSDRBoardsGPIO: sdr.esp_sdr gpio is driven when the
// daemon opens the board, and the API's device endpoints find the board's
// status and GPIO through the pool entry, whatever wraps it.
func TestDaemonDrivesAnESPSDRBoardsGPIO(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	useFakeESPSDR(t, b)
	cfg := espSDRDaemonConfig(config.ESPSDRConfig{Port: "/dev/ttyFAKE0", GPIO: []string{"4=1", "21=off"}})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	d, err := NewDaemon(cfg, "espsdr-gpio-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	if got := b.GPIO(); got[4] != "1" || got[21] != "Z" {
		t.Errorf("board pins %v, want 4=1 21=Z", got)
	}
	e := d.pool.FindBySerial("espsdr:ttyFAKE0")
	if e == nil {
		t.Fatal("no pool entry")
	}
	ctl, ok := sdr.Extension[sdr.GPIOController](e.Device)
	if !ok {
		t.Fatalf("%T offers no GPIO control", e.Device)
	}
	if err := ctl.SetGPIO(14, "1"); err != nil {
		t.Fatal(err)
	}
	if got := b.GPIO(); got[14] != "1" {
		t.Errorf("board pins %v after SetGPIO(14, 1)", got)
	}
	rep, ok := sdr.Extension[sdr.StatusReporter](e.Device)
	if !ok {
		t.Fatalf("%T reports no status", e.Device)
	}
	st, err := rep.DeviceStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(st.(espsdr.Status).GPIO); !strings.Contains(got, "{14 1}") || !strings.Contains(got, "{4 1}") {
		t.Errorf("status GPIO %s", got)
	}
}

// TestDaemonSetsAnS31sDCCorrection: sdr.esp_sdr dc_correction reaches the
// board when the daemon starts its stream.
func TestDaemonSetsAnS31sDCCorrection(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	off := false
	entry := config.ESPSDRConfig{Host: b.Host, SampleRate: 4_000_000, CenterFreqHz: 2_412_000_000, DCCorrection: &off}
	cfg := espSDRDaemonConfig(entry)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !b.DCCorrection() {
		t.Fatal("the fake board starts with DC correction off; the test proves nothing")
	}
	d, err := NewDaemon(cfg, "espsdr-s31-dc-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	serial := config.ESPSDRSerial(entry)
	c := &counter{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.runSingleChannelDecoder(ctx, "m17", serial, 2_412_300_000, newSingleChannelFrontEnd(4_000_000), c.decode)
	}()
	eventually(t, "IQ to reach the decoder", func() bool { return c.chunks.Load() > 10 })
	cancel()
	<-done
	if b.DCCorrection() {
		t.Error("the board still has DC correction on: dc_correction: false did not reach it")
	}
}
