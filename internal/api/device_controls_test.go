package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// fakePool is a DevicesProvider that hands over its devices by serial, as
// the daemon's *sdr.Pool does.
type fakePool struct {
	entries map[string]*sdr.PoolEntry
}

func (f *fakePool) Snapshot() []sdr.SDRStatus { return nil }

func (f *fakePool) FindBySerial(serial string) *sdr.PoolEntry { return f.entries[serial] }

// boardDevice is a device with GPIO outputs and a status of its own.
type boardDevice struct {
	*sdr.MockDevice
	mu   sync.Mutex
	pins []sdr.GPIOPin
}

func (b *boardDevice) GPIOPins() []sdr.GPIOPin {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]sdr.GPIOPin(nil), b.pins...)
}

func (b *boardDevice) SetGPIO(pin int, state string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if state != "Z" && state != "0" && state != "1" {
		return errors.New("bad state")
	}
	for i := range b.pins {
		if b.pins[i].Pin == pin {
			b.pins[i].State = state
			return nil
		}
	}
	return fmt.Errorf("the board offers no GPIO %d", pin)
}

func (b *boardDevice) DeviceStatus(context.Context) (any, error) {
	return map[string]any{"chip": "ESP32-S3", "gpio": b.GPIOPins()}, nil
}

// predecimator wraps a device as the daemon's input pre-decimator does.
type predecimator struct{ sdr.Device }

func (p predecimator) Inner() sdr.Device { return p.Device }

func controlsServer(t *testing.T, opts ServerOptions) (string, *boardDevice) {
	t.Helper()
	board := &boardDevice{MockDevice: &sdr.MockDevice{}, pins: []sdr.GPIOPin{{Pin: 4, State: "Z"}, {Pin: 14, State: "Z"}}}
	pool := &fakePool{entries: map[string]*sdr.PoolEntry{
		"espsdr:ttyACM0": {Device: predecimator{board}, Info: sdr.Info{Driver: "espsdr", Serial: "espsdr:ttyACM0"}},
		"00000001":       {Device: &sdr.MockDevice{}, Info: sdr.Info{Driver: "rtlsdr", Serial: "00000001"}},
		"gone":           {Info: sdr.Info{Driver: "rtlsdr", Serial: "gone"}},
	}}
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	opts.Bus, opts.Devices = bus, pool
	base, teardown := mkServer(t, opts)
	t.Cleanup(teardown)
	return base, board
}

// TestDeviceStatus serves a board's own status, looked up through the
// pre-decimator, and says why for a device with none.
func TestDeviceStatus(t *testing.T) {
	base, _ := controlsServer(t, ServerOptions{})
	resp := mustGet(t, base+"/api/v1/devices/espsdr:ttyACM0/status")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var body struct {
		Serial string `json:"serial"`
		Driver string `json:"driver"`
		Status struct {
			Chip string        `json:"chip"`
			GPIO []sdr.GPIOPin `json:"gpio"`
		} `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Serial != "espsdr:ttyACM0" || body.Driver != "espsdr" || body.Status.Chip != "ESP32-S3" || len(body.Status.GPIO) != 2 {
		t.Errorf("body %+v", body)
	}
	for path, want := range map[string]int{
		"/api/v1/devices/00000001/status": http.StatusNotImplemented,
		"/api/v1/devices/nobody/status":   http.StatusNotFound,
		"/api/v1/devices/gone/status":     http.StatusServiceUnavailable,
	} {
		r := mustGet(t, base+path)
		r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s: status %d, want %d", path, r.StatusCode, want)
		}
	}
}

func postGPIO(t *testing.T, base, serial, body string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := http.Post(base+"/api/v1/devices/"+serial+"/gpio", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

// TestDeviceGPIO drives a pin and answers with every pin; refusals keep
// their reasons.
func TestDeviceGPIO(t *testing.T) {
	base, board := controlsServer(t, ServerOptions{})
	resp, out := postGPIO(t, base, "espsdr:ttyACM0", `{"pin":14,"state":"1"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %v", resp.StatusCode, out)
	}
	if got := board.GPIOPins(); got[1].State != "1" || got[0].State != "Z" {
		t.Errorf("board pins %v", got)
	}
	if pins, _ := out["gpio"].([]any); len(pins) != 2 {
		t.Errorf("reply %v", out)
	}
	for _, c := range []struct {
		serial, body string
		want         int
		why          string
	}{
		{"espsdr:ttyACM0", `{"pin":9,"state":"1"}`, http.StatusBadRequest, "no GPIO 9"},
		{"espsdr:ttyACM0", `{"state":"1"}`, http.StatusBadRequest, "pin and state"},
		{"espsdr:ttyACM0", `{"pin":4}`, http.StatusBadRequest, "pin and state"},
		{"espsdr:ttyACM0", `not json`, http.StatusBadRequest, "invalid JSON"},
		{"00000001", `{"pin":4,"state":"1"}`, http.StatusNotImplemented, "no GPIO outputs"},
		{"nobody", `{"pin":4,"state":"1"}`, http.StatusNotFound, "no SDR"},
	} {
		resp, out := postGPIO(t, base, c.serial, c.body)
		if resp.StatusCode != c.want || !strings.Contains(fmt.Sprint(out["error"]), c.why) {
			t.Errorf("%s %s: status %d %v, want %d %q", c.serial, c.body, resp.StatusCode, out, c.want, c.why)
		}
	}
}

// TestDeviceGPIOIsGated: driving a pin is a mutation; reading the status
// is not.
func TestDeviceGPIOIsGated(t *testing.T) {
	base, board := controlsServer(t, ServerOptions{Auth: AuthConfig{Mode: AuthModeRequired, Token: "test-token"}})
	resp, _ := postGPIO(t, base, "espsdr:ttyACM0", `{"pin":4,"state":"1"}`)
	if resp.StatusCode != http.StatusUnauthorized || board.GPIOPins()[0].State != "Z" {
		t.Errorf("status %d, pins %v", resp.StatusCode, board.GPIOPins())
	}
	r := mustGet(t, base+"/api/v1/devices/espsdr:ttyACM0/status")
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Errorf("status read: %d, want 200 like GET /api/v1/devices", r.StatusCode)
	}
}
