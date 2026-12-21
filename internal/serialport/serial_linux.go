//go:build linux

package serialport

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const ioctlGetTermios = unix.TCGETS

// linuxBaud maps a rate to its termios speed constant. Linux has a constant
// for every rate a USB-UART bridge on an ESP32 board runs at, so the BOTHER
// path for arbitrary rates is not needed.
var linuxBaud = map[int]uint32{
	9600:    unix.B9600,
	19200:   unix.B19200,
	38400:   unix.B38400,
	57600:   unix.B57600,
	115200:  unix.B115200,
	230400:  unix.B230400,
	460800:  unix.B460800,
	500000:  unix.B500000,
	576000:  unix.B576000,
	921600:  unix.B921600,
	1000000: unix.B1000000,
	1152000: unix.B1152000,
	1500000: unix.B1500000,
	2000000: unix.B2000000,
	2500000: unix.B2500000,
	3000000: unix.B3000000,
}

func (s *sysPort) applySpeed(t *unix.Termios, baud int) error {
	speed, ok := linuxBaud[baud]
	if !ok {
		return fmt.Errorf("baud rate %d is not a standard Linux rate", baud)
	}
	t.Cflag &^= unix.CBAUD
	t.Cflag |= speed
	t.Ispeed = speed
	t.Ospeed = speed
	return unix.IoctlSetTermios(s.fd, unix.TCSETS, t)
}

func (s *sysPort) discardInput() error {
	return unix.IoctlSetInt(s.fd, unix.TCFLSH, unix.TCIFLUSH)
}

// identify reads the USB IDs of the device behind a tty from sysfs:
// /sys/class/tty/<name>/device is the USB interface (ttyACM) or the
// usb-serial port under it (ttyUSB), and the USB device holding idVendor and
// idProduct is a few directories up.
func identify(name string) Info {
	info := Info{Name: name}
	base := filepath.Base(name)
	if dev, err := filepath.EvalSymlinks("/dev/" + base); err == nil {
		base = filepath.Base(dev)
	}
	dir, err := filepath.EvalSymlinks(filepath.Join("/sys/class/tty", base, "device"))
	if err != nil {
		return info
	}
	for range 5 {
		vid, verr := readHex16(filepath.Join(dir, "idVendor"))
		pid, perr := readHex16(filepath.Join(dir, "idProduct"))
		if verr == nil && perr == nil {
			info.USB, info.VID, info.PID = true, vid, pid
			info.Kind = KindFromUSB(vid, pid)
			if info.Kind == KindUnknown && strings.HasPrefix(base, "ttyACM") {
				info.Kind = KindNativeUSB
			}
			return info
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return info
}

func readHex16(path string) (uint16, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 16, 16)
	return uint16(v), err
}

func list() ([]Info, error) {
	var names []string
	for _, pat := range []string{"/dev/ttyACM*", "/dev/ttyUSB*"} {
		m, err := filepath.Glob(pat)
		if err != nil {
			return nil, err
		}
		names = append(names, m...)
	}
	sort.Strings(names)
	out := make([]Info, 0, len(names))
	for _, n := range names {
		out = append(out, identify(n))
	}
	return out, nil
}
