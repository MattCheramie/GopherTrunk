//go:build linux || darwin

package serialport

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// sysPort is a non-blocking tty descriptor in raw mode. Waits are poll(2)
// calls of at most pollSlice, so no call blocks past its deadline and the
// descriptor is never closed under a poll that is using it (Port.Close takes
// the write lock first).
type sysPort struct {
	fd int
}

func openSys(name string, baud int) (*sysPort, error) {
	// O_NONBLOCK: never wait for carrier detect on open (a macOS tty.*
	// device would), and let poll(2) do all the waiting.
	fd, err := unix.Open(name, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	s := &sysPort{fd: fd}
	if err := s.makeRaw(baud); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	// Exclusive use: a second program opening the board would take its
	// serial lease or read half of a capture. Best effort: a pty, or a
	// driver without it, refuses and the port still works.
	_ = unix.IoctlSetInt(fd, unix.TIOCEXCL, 0)
	_ = s.discardInput()
	return s, nil
}

// makeRaw puts the line in raw 8N1 mode with no flow control (cfmakeraw,
// plus CLOCAL so modem-status lines do not matter and CREAD so the line
// receives), then sets the speed.
func (s *sysPort) makeRaw(baud int) error {
	t, err := unix.IoctlGetTermios(s.fd, ioctlGetTermios)
	if err != nil {
		return err
	}
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF | unix.IXANY
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag &^= unix.CSIZE | unix.PARENB | unix.CSTOPB | unix.CRTSCTS
	t.Cflag |= unix.CS8 | unix.CLOCAL | unix.CREAD
	t.Cc[unix.VMIN] = 1
	t.Cc[unix.VTIME] = 0
	return s.applySpeed(t, baud)
}

func (s *sysPort) setBaud(baud int) error {
	t, err := unix.IoctlGetTermios(s.fd, ioctlGetTermios)
	if err != nil {
		return err
	}
	return s.applySpeed(t, baud)
}

func (s *sysPort) read(b []byte, wait time.Duration) (int, error) {
	ready, hup, err := s.poll(unix.POLLIN, wait)
	if err != nil || !ready {
		return 0, err
	}
	for {
		n, err := unix.Read(s.fd, b)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN:
			if hup {
				return 0, ErrGone
			}
			return 0, nil
		case err != nil:
			return 0, gone(err)
		case n == 0:
			// Readable with nothing to read: the device hung up.
			return 0, ErrGone
		}
		return n, nil
	}
}

func (s *sysPort) write(b []byte, wait time.Duration) (int, error) {
	ready, hup, err := s.poll(unix.POLLOUT, wait)
	if err != nil || !ready {
		return 0, err
	}
	if hup {
		return 0, ErrGone
	}
	for {
		n, err := unix.Write(s.fd, b)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN:
			return 0, nil
		case err != nil:
			return max(n, 0), gone(err)
		}
		return n, nil
	}
}

// poll waits up to wait for events on the descriptor. ready is false when
// the wait ended with nothing to do; hup reports a hang-up seen with them.
func (s *sysPort) poll(events int16, wait time.Duration) (ready, hup bool, err error) {
	fds := []unix.PollFd{{Fd: int32(s.fd), Events: events}}
	ms := int(wait / time.Millisecond)
	if ms <= 0 && wait > 0 {
		ms = 1
	}
	for {
		n, err := unix.Poll(fds, ms)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false, false, err
		}
		if n == 0 {
			return false, false, nil
		}
		re := fds[0].Revents
		if re&unix.POLLNVAL != 0 {
			return false, false, ErrGone
		}
		hup = re&(unix.POLLHUP|unix.POLLERR) != 0
		if re&events == 0 {
			if hup {
				return false, true, ErrGone
			}
			return false, false, nil
		}
		return true, hup, nil
	}
}

// gone maps the errors a vanished USB serial device gives to ErrGone.
func gone(err error) error {
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ENXIO) || errors.Is(err, unix.ENODEV) {
		return errors.Join(ErrGone, err)
	}
	return err
}

func (s *sysPort) setLines(dtr, rts *bool) error {
	var set, clear int
	if dtr != nil {
		if *dtr {
			set |= unix.TIOCM_DTR
		} else {
			clear |= unix.TIOCM_DTR
		}
	}
	if rts != nil {
		if *rts {
			set |= unix.TIOCM_RTS
		} else {
			clear |= unix.TIOCM_RTS
		}
	}
	if set != 0 {
		if err := unix.IoctlSetPointerInt(s.fd, unix.TIOCMBIS, set); err != nil {
			return err
		}
	}
	if clear != 0 {
		if err := unix.IoctlSetPointerInt(s.fd, unix.TIOCMBIC, clear); err != nil {
			return err
		}
	}
	return nil
}

func (s *sysPort) close() error {
	return unix.Close(s.fd)
}
