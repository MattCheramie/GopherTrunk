package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// deviceFinder is the DevicesProvider that can also hand over an open
// device by serial (the daemon's *sdr.Pool).
type deviceFinder interface {
	FindBySerial(serial string) *sdr.PoolEntry
}

// The daemon hands the server its *sdr.Pool as the DevicesProvider; the
// device endpoints need it to be a deviceFinder as well.
var _ deviceFinder = (*sdr.Pool)(nil)

// deviceStatusTimeout bounds a driver's status report: an ESP32-S31 is
// asked over HTTP.
const deviceStatusTimeout = 5 * time.Second

// findDevice resolves the {serial} path value to an open device, answering
// the request itself (and returning ok false) when it cannot.
func (s *Server) findDevice(w http.ResponseWriter, r *http.Request) (sdr.Device, sdr.Info, bool) {
	serial := r.PathValue("serial")
	if serial == "" {
		s.writeError(w, http.StatusBadRequest, "serial required")
		return nil, sdr.Info{}, false
	}
	f, ok := s.devices.(deviceFinder)
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "the SDR pool is not wired")
		return nil, sdr.Info{}, false
	}
	e := f.FindBySerial(serial)
	if e == nil {
		s.writeError(w, http.StatusNotFound, "no SDR with serial "+serial)
		return nil, sdr.Info{}, false
	}
	if e.Device == nil {
		s.writeError(w, http.StatusServiceUnavailable, serial+" is not open")
		return nil, sdr.Info{}, false
	}
	return e.Device, e.Info, true
}

// handleDeviceStatus answers GET /api/v1/devices/{serial}/status with what
// the device's driver reports about it beyond the pool's own fields (an
// ESP-SDR board's firmware, gain, GPIO outputs and drop counters):
// {"serial", "driver", "status"}. 501 for a driver that reports nothing.
func (s *Server) handleDeviceStatus(w http.ResponseWriter, r *http.Request) {
	dev, info, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	rep, ok := sdr.Extension[sdr.StatusReporter](dev)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "the "+info.Driver+" driver reports no board status")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), deviceStatusTimeout)
	defer cancel()
	st, err := rep.DeviceStatus(ctx)
	if err != nil {
		s.writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"serial": info.Serial, "driver": info.Driver, "status": st})
}

// GPIORequest is the body of POST /api/v1/devices/{serial}/gpio: drive
// one pin to State, "Z" (off, high impedance), "0" or "1".
type GPIORequest struct {
	Pin   *int   `json:"pin"`
	State string `json:"state"`
}

// handleDeviceGPIO answers POST /api/v1/devices/{serial}/gpio: it drives
// one of the device's spare outputs (an ESP-SDR board's antenna switch)
// and returns every pin as the driver now has it. The setting lasts until
// the device is next opened, when the configured states are set again.
func (s *Server) handleDeviceGPIO(w http.ResponseWriter, r *http.Request) {
	dev, info, ok := s.findDevice(w, r)
	if !ok {
		return
	}
	var body GPIORequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Pin == nil || body.State == "" {
		s.writeError(w, http.StatusBadRequest, "pin and state are required (state: Z, 0 or 1)")
		return
	}
	ctl, ok := sdr.Extension[sdr.GPIOController](dev)
	if !ok || ctl.GPIOPins() == nil {
		s.writeError(w, http.StatusNotImplemented, info.Serial+" has no GPIO outputs")
		return
	}
	if err := ctl.SetGPIO(*body.Pin, body.State); err != nil {
		s.log.Debug("api: device gpio", "serial", info.Serial, "pin", *body.Pin, "state", body.State, "err", err)
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Info("api: device gpio set", "serial", info.Serial, "pin", *body.Pin, "state", body.State)
	writeJSON(w, http.StatusOK, map[string]any{"serial": info.Serial, "gpio": ctl.GPIOPins()})
}
