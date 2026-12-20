//go:build darwin

package serialport

import (
	"path/filepath"
	"sort"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const ioctlGetTermios = unix.TIOCGETA

// ioIOSSIOSPEED is IOKit's IOSSIOSPEED, _IOW('T', 2, speed_t) with an 8-byte
// speed_t: it sets any rate, where termios on macOS takes only the
// traditional ones (2,000,000 baud is not among them).
const ioIOSSIOSPEED = 0x80085402

// macStandardBaud are the rates termios takes on macOS.
var macStandardBaud = map[int]bool{
	9600: true, 19200: true, 38400: true, 57600: true, 115200: true, 230400: true,
}

func (s *sysPort) applySpeed(t *unix.Termios, baud int) error {
	if macStandardBaud[baud] {
		t.Ispeed = uint64(baud)
		t.Ospeed = uint64(baud)
		return unix.IoctlSetTermios(s.fd, unix.TIOCSETA, t)
	}
	// Set the rest of the termios at a standard rate, then the real rate.
	t.Ispeed, t.Ospeed = 115200, 115200
	if err := unix.IoctlSetTermios(s.fd, unix.TIOCSETA, t); err != nil {
		return err
	}
	speed := uint64(baud)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(s.fd), ioIOSSIOSPEED, uintptr(unsafe.Pointer(&speed))); errno != 0 {
		return errno
	}
	return nil
}

func (s *sysPort) discardInput() error {
	const fread = 0x1 // FREAD in <sys/fcntl.h>
	return unix.IoctlSetPointerInt(s.fd, unix.TIOCFLUSH, fread)
}

// identify goes by the port's name, which macOS derives from the driver: the
// IOKit search that would give the USB IDs is not done here. cu.usbmodem*
// is the CDC-ACM driver (an Espressif native USB port, USB Serial/JTAG or
// USB-OTG, cannot be told apart by name), cu.usbserial* the FTDI and
// Prolific bridges, cu.SLAB_USBtoUART* Silicon Labs and cu.wchusbserial*
// WCH's own drivers.
func identify(name string) Info {
	info := Info{Name: name}
	base := filepath.Base(name)
	base = strings.TrimPrefix(strings.TrimPrefix(base, "cu."), "tty.")
	switch {
	case strings.HasPrefix(base, "usbmodem"):
		info.Kind = KindNativeUSB
	case strings.HasPrefix(base, "usbserial"),
		strings.HasPrefix(base, "SLAB_USBtoUART"),
		strings.HasPrefix(base, "wchusbserial"):
		info.Kind = KindUARTBridge
	}
	return info
}

func list() ([]Info, error) {
	var names []string
	for _, pat := range []string{"/dev/cu.usbmodem*", "/dev/cu.usbserial*", "/dev/cu.SLAB_USBtoUART*", "/dev/cu.wchusbserial*"} {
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
