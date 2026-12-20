//go:build windows

package serialport

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// sysPort is a synchronous COM-port handle. Every read and write is one
// ReadFile / WriteFile bounded by COMMTIMEOUTS, so none outlasts its wait.
// A synchronous handle runs one I/O call at a time anyway; ioMu makes that
// explicit and keeps a timeout change from landing under the other call.
type sysPort struct {
	h windows.Handle

	ioMu     sync.Mutex
	timeouts windows.CommTimeouts
	setOnce  bool
}

// dcbFlags: fBinary, DTR and RTS asserted (as a Unix port is on open), no
// handshake, no XON/XOFF, no error replacement, no abort on error.
const dcbFlags = 0x1 | windows.DTR_CONTROL_ENABLE | windows.RTS_CONTROL_ENABLE

func openSys(name string, baud int) (*sysPort, error) {
	path := name
	if !strings.HasPrefix(path, `\\.\`) {
		path = `\\.\` + path
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	s := &sysPort{h: h}
	// Large driver queues: a 2 Mbaud burst arrives faster than a scheduler
	// tick, and a USB CDC device sends faster still.
	_ = windows.SetupComm(h, 1<<17, 1<<12)
	if err := s.setBaud(baud); err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	_ = s.discardInput()
	return s, nil
}

func (s *sysPort) setBaud(baud int) error {
	var dcb windows.DCB
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if err := windows.GetCommState(s.h, &dcb); err != nil {
		return err
	}
	dcb.BaudRate = uint32(baud)
	dcb.Flags = dcbFlags
	dcb.ByteSize = 8
	dcb.Parity = windows.NOPARITY
	dcb.StopBits = windows.ONESTOPBIT
	return windows.SetCommState(s.h, &dcb)
}

// setTimeouts installs the COMMTIMEOUTS for one call when they differ from
// what is installed. A read returns as soon as one byte is there, or after
// waitMs with none (the MAXDWORD/MAXDWORD/constant form); a write gives up
// after waitMs.
func (s *sysPort) setTimeouts(read bool, waitMs uint32) error {
	t := s.timeouts
	if read {
		t.ReadIntervalTimeout = windows.INFINITE
		t.ReadTotalTimeoutMultiplier = windows.INFINITE
		t.ReadTotalTimeoutConstant = waitMs
	} else {
		t.WriteTotalTimeoutMultiplier = 0
		t.WriteTotalTimeoutConstant = waitMs
	}
	if s.setOnce && t == s.timeouts {
		return nil
	}
	if err := windows.SetCommTimeouts(s.h, &t); err != nil {
		return err
	}
	s.timeouts, s.setOnce = t, true
	return nil
}

func waitMs(d time.Duration) uint32 {
	ms := d / time.Millisecond
	if ms < 1 {
		ms = 1
	}
	return uint32(ms)
}

func (s *sysPort) read(b []byte, wait time.Duration) (int, error) {
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	if err := s.setTimeouts(true, waitMs(wait)); err != nil {
		return 0, gone(err)
	}
	var n uint32
	if err := windows.ReadFile(s.h, b, &n, nil); err != nil {
		return int(n), gone(err)
	}
	return int(n), nil
}

func (s *sysPort) write(b []byte, wait time.Duration) (int, error) {
	s.ioMu.Lock()
	defer s.ioMu.Unlock()
	if err := s.setTimeouts(false, waitMs(wait)); err != nil {
		return 0, gone(err)
	}
	var n uint32
	if err := windows.WriteFile(s.h, b, &n, nil); err != nil {
		return int(n), gone(err)
	}
	return int(n), nil
}

// gone maps the errors a vanished USB serial device gives to ErrGone.
func gone(err error) error {
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED),
		errors.Is(err, windows.ERROR_BAD_COMMAND),
		errors.Is(err, windows.ERROR_GEN_FAILURE),
		errors.Is(err, windows.ERROR_DEVICE_NOT_CONNECTED),
		errors.Is(err, windows.ERROR_OPERATION_ABORTED),
		errors.Is(err, windows.ERROR_INVALID_HANDLE):
		return errors.Join(ErrGone, err)
	}
	return err
}

func (s *sysPort) setLines(dtr, rts *bool) error {
	if dtr != nil {
		f := uint32(windows.CLRDTR)
		if *dtr {
			f = windows.SETDTR
		}
		if err := windows.EscapeCommFunction(s.h, f); err != nil {
			return err
		}
	}
	if rts != nil {
		f := uint32(windows.CLRRTS)
		if *rts {
			f = windows.SETRTS
		}
		if err := windows.EscapeCommFunction(s.h, f); err != nil {
			return err
		}
	}
	return nil
}

func (s *sysPort) discardInput() error {
	return windows.PurgeComm(s.h, windows.PURGE_RXCLEAR|windows.PURGE_RXABORT)
}

func (s *sysPort) close() error {
	return windows.CloseHandle(s.h)
}

// identify finds the USB device that registered the COM port: under
// HKLM\SYSTEM\CurrentControlSet\Enum\USB (usbser, CP210x, CH34x) and
// \Enum\FTDIBUS (FTDI's own bus driver), each instance's
// "Device Parameters" key names its PortName, and the key above names the
// IDs (VID_303A&PID_1001, or VID_0403+PID_6001+serial for FTDI).
func identify(name string) Info {
	info := Info{Name: name}
	want := strings.ToUpper(strings.TrimPrefix(name, `\\.\`))
	for _, bus := range []string{`SYSTEM\CurrentControlSet\Enum\USB`, `SYSTEM\CurrentControlSet\Enum\FTDIBUS`} {
		if vid, pid, ok := findPortUSBIDs(bus, want); ok {
			info.USB, info.VID, info.PID = true, vid, pid
			info.Kind = KindFromUSB(vid, pid)
			if info.Kind == KindUnknown {
				info.Kind = KindNativeUSB
			}
			return info
		}
	}
	return info
}

func findPortUSBIDs(bus, port string) (vid, pid uint16, ok bool) {
	root, err := registry.OpenKey(registry.LOCAL_MACHINE, bus, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return 0, 0, false
	}
	defer root.Close()
	devices, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return 0, 0, false
	}
	for _, d := range devices {
		v, p, idOK := parseUSBIDs(d)
		if !idOK {
			continue
		}
		dk, err := registry.OpenKey(root, d, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		instances, _ := dk.ReadSubKeyNames(-1)
		dk.Close()
		for _, inst := range instances {
			if portNameUnder(root, d+`\`+inst, port) {
				return v, p, true
			}
		}
	}
	return 0, 0, false
}

// portNameUnder looks for PortName in key\Device Parameters, and for FTDI's
// layout one level further down (key\0000\Device Parameters).
func portNameUnder(root registry.Key, key, port string) bool {
	for _, sub := range []string{`\Device Parameters`, `\0000\Device Parameters`} {
		k, err := registry.OpenKey(root, key+sub, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := k.GetStringValue("PortName")
		k.Close()
		if err == nil && strings.EqualFold(v, port) {
			return true
		}
	}
	return false
}

// list reads the COM ports the system has registered
// (HKLM\HARDWARE\DEVICEMAP\SERIALCOMM) and leaves out the built-in UARTs
// (\Device\Serial*), which cannot be a USB board.
func list() ([]Info, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DEVICEMAP\SERIALCOMM`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer k.Close()
	values, err := k.ReadValueNames(-1)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, v := range values {
		if strings.HasPrefix(strings.ToLower(v), `\device\serial`) {
			continue
		}
		if port, _, err := k.GetStringValue(v); err == nil && port != "" {
			names = append(names, port)
		}
	}
	sort.Strings(names)
	out := make([]Info, 0, len(names))
	for _, n := range names {
		out = append(out, identify(n))
	}
	return out, nil
}
