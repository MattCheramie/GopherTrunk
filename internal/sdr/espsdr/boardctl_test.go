package espsdr

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

func pin(n int, state string) sdr.GPIOPin { return sdr.GPIOPin{Pin: n, State: state} }

// TestParseGPIO reads GPIO? replies: the example docs/rx-controls.md gives,
// the empty list, and lines that are not one.
func TestParseGPIO(t *testing.T) {
	got, err := ParseGPIO("GPIO 0:Z 1:Z 2:Z 3:0 4:Z 14:1")
	if err != nil {
		t.Fatal(err)
	}
	want := []sdr.GPIOPin{pin(0, "Z"), pin(1, "Z"), pin(2, "Z"), pin(3, "0"), pin(4, "Z"), pin(14, "1")}
	if !slices.Equal(got, want) {
		t.Errorf("pins %v, want %v", got, want)
	}
	if got, err := ParseGPIO("GPIO"); err != nil || len(got) != 0 {
		t.Errorf("an empty list: %v, %v", got, err)
	}
	for _, bad := range []string{"GPIO 4", "GPIO 4:X", "GPIO 4:z", "GPIO 64:Z", "GPIO -1:Z", "GPIOS 1:Z", "OK", ""} {
		if _, err := ParseGPIO(bad); err == nil {
			t.Errorf("%q was read as a GPIO? reply", bad)
		}
	}
}

// TestGPIOCommandForm: the firmware compares a set with its canonical
// rendering (burst_gpio.c), so the driver writes exactly that.
func TestGPIOCommandForm(t *testing.T) {
	for _, c := range []struct {
		pin   int
		state string
		want  string
	}{{4, "Z", "GPIO 4 Z"}, {0, "1", "GPIO 0 1"}, {14, "0", "GPIO 14 0"}} {
		if got := gpioCommand(c.pin, c.state); got != c.want {
			t.Errorf("gpioCommand(%d, %q) = %q, want %q", c.pin, c.state, got, c.want)
		}
	}
}

func TestParseGPIOSettings(t *testing.T) {
	got, err := ParseGPIOSettings("4=1, 14=z", "5=off", "6=high", "7=low")
	if err != nil {
		t.Fatal(err)
	}
	want := []sdr.GPIOPin{pin(4, "1"), pin(14, "Z"), pin(5, "Z"), pin(6, "1"), pin(7, "0")}
	if !slices.Equal(got, want) {
		t.Errorf("settings %v, want %v", got, want)
	}
	for _, bad := range []string{"4", "x=1", "4=2", "64=1", "-1=0", "4=1,4=0"} {
		if _, err := ParseGPIOSettings(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// TestOpenDrivesConfiguredGPIO: a board opened with GPIO settings has them
// driven, and lists every pin it offers.
func TestOpenDrivesConfiguredGPIO(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{GPIO: []sdr.GPIOPin{pin(4, "1"), pin(14, "0")}})
	if got := b.GPIO(); got[4] != "1" || got[14] != "0" || got[5] != "Z" {
		t.Errorf("board pins %v", got)
	}
	want := []sdr.GPIOPin{pin(1, "Z"), pin(2, "Z"), pin(4, "1"), pin(5, "Z"), pin(14, "0"), pin(21, "Z")}
	if got := d.GPIOPins(); !slices.Equal(got, want) {
		t.Errorf("GPIOPins %v, want %v", got, want)
	}
	cmds := b.Commands()
	gpio := slices.Index(cmds, "GPIO?")
	if gpio < 0 || slices.Index(cmds, "GPIO 4 1") < gpio || slices.Index(cmds, "GPIO 14 0") < gpio {
		t.Errorf("commands %q: the pins were not read before they were set", cmds)
	}
}

// TestOpenDrivesGPIOAgainAfterAReboot: a board that resets when its port
// opens comes up with every pin at Z; the next open sets them again.
func TestOpenDrivesGPIOAgainAfterAReboot(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	spec := Spec{GPIO: []sdr.GPIOPin{pin(21, "1")}}
	d := openFake(t, b, spec)
	_ = d.Close()
	b.Reboot()
	if b.GPIO()[21] != "Z" {
		t.Fatal("the fake board kept its pin through a reboot")
	}
	openFake(t, b, spec)
	if b.GPIO()[21] != "1" {
		t.Errorf("pin 21 is %s after the second open", b.GPIO()[21])
	}
}

// TestOpenRefusesAPinTheBoardDoesNotOffer names the pins it does offer.
func TestOpenRefusesAPinTheBoardDoesNotOffer(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	_, err := Open(Spec{Port: "/dev/ttyACM9", GPIO: []sdr.GPIOPin{pin(9, "1")}}, quiet)
	if err == nil || !strings.Contains(err.Error(), "no GPIO 9") || !strings.Contains(err.Error(), "1, 2, 4, 5, 14, 21") {
		t.Fatalf("err %v", err)
	}
	if slices.ContainsFunc(b.Commands(), func(c string) bool { return strings.HasPrefix(c, "GPIO 9") }) {
		t.Error("the driver sent a pin the board does not offer")
	}
}

// TestGPIOWithoutTheCapability: firmware without GPIO is asked nothing; a
// setting for it is refused.
func TestGPIOWithoutTheCapability(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.Caps = strings.Replace(b.Caps, " GPIO", "", 1)
	d := openFake(t, b, Spec{})
	if d.GPIOPins() != nil || slices.Contains(b.Commands(), "GPIO?") {
		t.Errorf("pins %v, commands %q", d.GPIOPins(), b.Commands())
	}
	if err := d.SetGPIO(4, "1"); err == nil || !strings.Contains(err.Error(), "no GPIO outputs") {
		t.Errorf("SetGPIO: %v", err)
	}
	if st := d.Report(); st.HasGPIO || st.GPIO == nil || len(st.GPIO) != 0 {
		t.Errorf("report has_gpio %v, gpio %v", st.HasGPIO, st.GPIO)
	}
	_ = d.Close()
	withBoard(t, b, serialport.KindUSBSerialJTAG)
	if _, err := Open(Spec{Port: "/dev/ttyACM9", GPIO: []sdr.GPIOPin{pin(4, "1")}}, quiet); err == nil || !strings.Contains(err.Error(), "no GPIO outputs") {
		t.Errorf("open with a setting: %v", err)
	}
}

// TestSetGPIOFailure: the board could not drive the pin; the state the
// driver reports does not change.
func TestSetGPIOFailure(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{})
	b.GPIOFailIO = 1
	if err := d.SetGPIO(4, "1"); err == nil || !strings.Contains(err.Error(), "could not drive") {
		t.Fatalf("err %v", err)
	}
	if i := slices.IndexFunc(d.GPIOPins(), func(g sdr.GPIOPin) bool { return g.Pin == 4 }); d.GPIOPins()[i].State != "Z" {
		t.Errorf("pin 4 reported %s after a failed set", d.GPIOPins()[i].State)
	}
	if err := d.SetGPIO(4, "x"); err == nil {
		t.Error("state x accepted")
	}
	if err := d.SetGPIO(4, "high"); err != nil || b.GPIO()[4] != "1" {
		t.Errorf("SetGPIO high: %v, pin %s", err, b.GPIO()[4])
	}
}

// TestSetGPIOWhileStreaming: the command takes the continuous stream off
// the wire and puts it back; samples go on arriving.
func TestSetGPIOWhileStreaming(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	b.IQSGain = 37
	d, ch := streamFake(t, b, Spec{}, 250_000, 2_440_000_000)
	collect(t, ch, 20_000)
	if err := d.SetGPIO(5, "1"); err != nil {
		t.Fatal(err)
	}
	if b.GPIO()[5] != "1" {
		t.Errorf("pin 5 is %s", b.GPIO()[5])
	}
	collect(t, ch, 20_000)
	st := d.Report()
	if st.Mode != "stream" || st.Stream == nil || st.Stream.Samples == 0 || st.Bursts != nil {
		t.Errorf("report mode %s, stream %+v, bursts %+v", st.Mode, st.Stream, st.Bursts)
	}
	if st.Gain.FrameIndex == nil || *st.Gain.FrameIndex != 37 {
		t.Errorf("frame gain %v, want 37", st.Gain.FrameIndex)
	}
}

// TestReportSerial is what a burst board's report says after open.
func TestReportSerial(t *testing.T) {
	b := espsdrtest.NewBoard(t)
	d := openFake(t, b, Spec{PPM: 1.5})
	if err := d.SetGain(400); err != nil {
		t.Fatal(err)
	}
	st := d.Report()
	if st.Kind != "serial" || st.Chip != "ESP32-S3" || st.Connection != "/dev/ttyACM9 (native USB)" || st.Mode != "idle" {
		t.Errorf("report %+v", st)
	}
	if st.Firmware == nil || !st.Firmware.Current || st.Firmware.Revision != "3ab3b65" || st.Firmware.Profile != "esp32s3" || st.Firmware.Protocol != 6 {
		t.Errorf("firmware %+v", st.Firmware)
	}
	if st.SampleRateHz != 16_000_000 || st.BandwidthMHz != 16 || st.Bits != 10 || st.PPM != 1.5 || st.CenterHz != 0 {
		t.Errorf("settings %+v", st)
	}
	if st.Gain.Mode != "manual" || st.Gain.Index == nil || *st.Gain.Index != 40 || st.Gain.Max != 82 || st.Gain.FrameIndex != nil {
		t.Errorf("gain %+v", st.Gain)
	}
	if !st.HasGPIO || len(st.GPIO) != 6 || st.Bursts == nil || st.Bursts.Samples != 8192 || st.Stream != nil {
		t.Errorf("gpio %v, bursts %+v, stream %+v", st.GPIO, st.Bursts, st.Stream)
	}
	// The JSON the daemon serves.
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"kind":"serial"`, `"has_gpio":true`, `"gpio":[{"pin":1,"state":"Z"}`, `"gain":{"mode":"manual","index":40,"max":82}`, `"firmware":{"protocol":6`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("JSON %s lacks %s", raw, key)
		}
	}
}

// TestS31DCCorrection: the setting goes out with the start, and is put
// back when another client changes it.
func TestS31DCCorrection(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	off := false
	d := openS31(t, b, Spec{DCCorrection: &off})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 20_000)
	if b.DCCorrection() {
		t.Fatal("dc_correction is still on")
	}
	if got := b.RequestKeys("start"); !slices.Equal(got, []string{"dc_correction,frequency,op,port,rate"}) {
		t.Errorf("start carried %v", got)
	}
	b.ChangeByOther(map[string]uint32{"dc_correction": 1})
	drainAll(ch)
	eventually(t, "dc_correction put back", func() bool { return !b.DCCorrection() && slices.Contains(b.Ops(), "configure") })
}

// TestS31RefusesGPIO: the streaming firmware has no GPIO outputs.
func TestS31RefusesGPIO(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	_, err := OpenNet(Spec{Host: b.Host, GPIO: []sdr.GPIOPin{pin(4, "1")}}, quiet)
	if err == nil || !strings.Contains(err.Error(), "no GPIO outputs") {
		t.Fatalf("err %v", err)
	}
}

// TestReportS31 is what an ESP32-S31's report says while it streams, and
// when it stops answering.
func TestReportS31(t *testing.T) {
	b := espsdrtest.NewS31Board(t)
	d := openS31(t, b, Spec{})
	ch := streamS31(t, d, 4_000_000, 2_412_000_000)
	collect(t, ch, 40_000)
	st := d.Report(context.Background())
	if st.Kind != "ethernet" || st.Chip != "ESP32-S31" || st.Mode != "stream" || st.SampleRateHz != 4_000_000 || st.BoardRateHz != 16_000_000 {
		t.Errorf("report %+v", st)
	}
	if st.HasGPIO || st.GPIO == nil || st.Firmware != nil || st.TunedMHz != 2412 || st.BoardError != "" {
		t.Errorf("report %+v", st)
	}
	bs := st.Board
	if bs == nil || bs.Transport != "ethernet" || !bs.DCCorrection || bs.DCBefore != [2]float64{1.5, -0.5} || bs.DCAfter != [2]float64{0.25, 0.125} || bs.DCSteps != 3 || bs.EthernetMbps != 1000 {
		t.Errorf("board %+v", bs)
	}
	if st.Stream == nil || st.Stream.Samples == 0 || st.StreamCheck == "" {
		t.Errorf("stream %+v, check %q", st.Stream, st.StreamCheck)
	}
	b.Unreachable()
	st = d.Report(context.Background())
	if st.Board != nil || st.BoardError == "" || st.Chip != "ESP32-S31" {
		t.Errorf("report of a board that stopped answering: %+v", st)
	}
}
