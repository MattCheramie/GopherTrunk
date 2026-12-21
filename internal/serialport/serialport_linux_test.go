//go:build linux

package serialport

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openPTY returns the master side of a new pseudo-terminal and the path of
// its slave, which Open treats as any other tty. The master plays the
// device. Skips when the system has no /dev/ptmx (a minimal container).
func openPTY(t *testing.T) (*os.File, string) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(fd)
		t.Skipf("unlockpt: %v", err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		_ = unix.Close(fd)
		t.Skipf("ptsname: %v", err)
	}
	master := os.NewFile(uintptr(fd), "ptmx")
	t.Cleanup(func() { _ = master.Close() })
	return master, "/dev/pts/" + strconv.Itoa(n)
}

// Every byte value must pass both ways unchanged: a CR must not become an
// LF (ICRNL), an LF must not grow a CR (OPOST/ONLCR), and 0x03, 0x11, 0x13
// must not be taken as a signal or XON/XOFF. A capture's binary payload
// carries all of them.
func TestPortIsRaw(t *testing.T) {
	master, slave := openPTY(t)
	p, err := Open(slave, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	if _, err := master.Write(all); err != nil {
		t.Fatal(err)
	}
	_ = p.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(all))
	if _, err := io.ReadFull(p, got); err != nil {
		t.Fatalf("read from the device: %v", err)
	}
	if !bytes.Equal(got, all) {
		t.Fatalf("device → host changed bytes:\n got %x\nwant %x", got, all)
	}

	_ = p.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if n, err := p.Write(all); err != nil || n != len(all) {
		t.Fatalf("write = %d, %v", n, err)
	}
	back := make([]byte, len(all))
	if _, err := io.ReadFull(master, back); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(back, all) {
		t.Fatalf("host → device changed bytes:\n got %x\nwant %x", back, all)
	}
}

func TestReadDeadline(t *testing.T) {
	_, slave := openPTY(t)
	p, err := Open(slave, 115200)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	start := time.Now()
	_ = p.SetReadDeadline(start.Add(150 * time.Millisecond))
	n, err := p.Read(make([]byte, 16))
	if n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read = %d, %v; want 0, deadline exceeded", n, err)
	}
	if took := time.Since(start); took < 140*time.Millisecond || took > 2*time.Second {
		t.Fatalf("read gave up after %v, want about 150 ms", took)
	}
}

func TestCloseEndsRead(t *testing.T) {
	_, slave := openPTY(t)
	p, err := Open(slave, 115200)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Read(make([]byte, 16)) // no deadline
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatalf("read after close = %v, want os.ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not end the read")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Close took %v", took)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// A board that is unplugged hangs up its tty; the pty's master closing does
// the same to the slave.
func TestHangUpIsErrGone(t *testing.T) {
	master, slave := openPTY(t)
	p, err := Open(slave, 115200)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	_ = master.Close()
	_ = p.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err = p.Read(make([]byte, 16))
	if !errors.Is(err, ErrGone) {
		t.Fatalf("read after hang-up = %v, want ErrGone", err)
	}
}

func TestSetBaud(t *testing.T) {
	_, slave := openPTY(t)
	p, err := Open(slave, 115200)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, b := range []int{2_000_000, 1_000_000, 115200} {
		if err := p.SetBaud(b); err != nil {
			t.Errorf("SetBaud(%d): %v", b, err)
		}
		tio, err := unix.IoctlGetTermios(p.sys.fd, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if got := tio.Cflag & unix.CBAUD; got != linuxBaud[b] {
			t.Errorf("after SetBaud(%d) the line runs at speed code %#x, want %#x", b, got, linuxBaud[b])
		}
	}
	if err := p.SetBaud(1234); err == nil {
		t.Error("SetBaud(1234) accepted a rate Linux has no constant for")
	}
	if _, err := Open(slave, 0); err == nil {
		t.Error("Open with baud 0 succeeded")
	}
}
