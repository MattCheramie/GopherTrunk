package espsdr

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Port is the serial connection the client talks over: *serialport.Port,
// or a fake board in tests.
type Port interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
	// SetBaud changes the host's baud rate (ignored by a native USB port).
	SetBaud(int) error
	// SetDTR and SetRTS drive the control lines, which a UART bridge wires
	// to the chip's boot (GPIO0) and reset (EN) pins.
	SetDTR(bool) error
	SetRTS(bool) error
	// DiscardInput drops what has arrived and not been read.
	DiscardInput() error
}

// Timeouts the client waits for the board.
const (
	// replyTimeout bounds a reply line. FREQ runs the board's receive
	// calibration before it answers, which takes up to a few hundred ms.
	replyTimeout = 3 * time.Second
	// syncTimeout is how long one SYNC attempt waits for its echo,
	// discarding whatever the board sends first (boot messages after a
	// reset, the rest of an interrupted capture).
	syncTimeout = 2 * time.Second
	// payloadIdle is how long a capture's binary block may stall before
	// the transfer is taken as broken.
	payloadIdle = time.Second
	// maxReplyLine bounds a reply line. CAPS, LIMITS and VERSION are under
	// 200 bytes; SPECINFO lists every (rate, FFT size) profile and runs to
	// about 1 KiB on a chip with six rates.
	maxReplyLine = 8192
)

// errLineTooLong is a reply line longer than any the firmware sends: the
// port is reading something else.
var errLineTooLong = errors.New("espsdr: reply line too long")

// client speaks the line protocol on one port.
type client struct {
	port Port
	r    *bufio.Reader

	// timeouts, shortened by tests.
	reply, idle time.Duration
}

func newClient(p Port) *client {
	return &client{port: p, r: bufio.NewReaderSize(p, 64<<10), reply: replyTimeout, idle: payloadIdle}
}

// send writes one command line.
func (c *client) send(cmd string) error {
	_ = c.port.SetWriteDeadline(time.Now().Add(c.reply))
	if _, err := io.WriteString(c.port, cmd+"\n"); err != nil {
		return fmt.Errorf("espsdr: send %s: %w", firstWord(cmd), err)
	}
	return nil
}

// readLine reads one reply line by deadline, without its line ending.
func (c *client) readLine(deadline time.Time) (string, error) {
	_ = c.port.SetReadDeadline(deadline)
	var b []byte
	for {
		frag, err := c.r.ReadSlice('\n')
		b = append(b, frag...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
		if len(b) > maxReplyLine {
			return "", errLineTooLong
		}
	}
	if len(b) > maxReplyLine {
		return "", errLineTooLong
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// command sends cmd and returns its reply line; an ERR reply is a
// *ReplyError.
func (c *client) command(cmd string) (string, error) {
	if err := c.send(cmd); err != nil {
		return "", err
	}
	line, err := c.readLine(time.Now().Add(c.reply))
	if err != nil {
		return "", fmt.Errorf("espsdr: %s: no reply: %w", firstWord(cmd), err)
	}
	if strings.HasPrefix(line, "ERR") {
		return line, &ReplyError{Command: firstWord(cmd), Reply: line}
	}
	return line, nil
}

// expect sends cmd and checks its reply is want.
func (c *client) expect(cmd, want string) error {
	line, err := c.command(cmd)
	if err != nil {
		return err
	}
	if line != want {
		return fmt.Errorf("espsdr: %s replied %q, want %q", firstWord(cmd), line, want)
	}
	return nil
}

// sync sends SYNC with nonce and discards what arrives until the board echoes
// it, for up to wait. The newline ahead of SYNC ends any half-written line
// on the board (an empty line is ignored there).
func (c *client) sync(nonce uint64, wait time.Duration) error {
	marker := "SYNC " + strconv.FormatUint(nonce, 10) + "\n"
	_ = c.port.SetWriteDeadline(time.Now().Add(wait))
	if _, err := io.WriteString(c.port, "\n"+marker); err != nil {
		return fmt.Errorf("espsdr: send SYNC: %w", err)
	}
	deadline := time.Now().Add(wait)
	_ = c.port.SetReadDeadline(deadline)
	window := make([]byte, 0, len(marker))
	for {
		b, err := c.r.ReadByte()
		if err != nil {
			return fmt.Errorf("espsdr: no SYNC echo: %w", err)
		}
		if len(window) == len(marker) {
			copy(window, window[1:])
			window = window[:len(marker)-1]
		}
		window = append(window, b)
		if string(window) == marker {
			return nil
		}
	}
}

// capture runs one CAP16 / CAP20 capture of n samples at rate code code and
// returns its checked payload and header. A damaged transfer (short, or a
// CRC that does not match) is errDamaged: the caller resynchronizes before
// sending anything else.
func (c *client) capture(n, code, bits int) ([]byte, DataHeader, error) {
	cmd := fmt.Sprintf("CAP%d %d %d", bits*2, n, code)
	line, err := c.command(cmd)
	if err != nil {
		var re *ReplyError
		if errors.As(err, &re) {
			return nil, DataHeader{}, err
		}
		return nil, DataHeader{}, damaged(err)
	}
	h, err := ParseDataHeader(line)
	if err != nil {
		return nil, DataHeader{}, damaged(err)
	}
	if h.Samples != n {
		return nil, DataHeader{}, damaged(fmt.Errorf("espsdr: %s answered with %d samples", cmd, h.Samples))
	}
	payload := make([]byte, PayloadBytes(n, bits))
	if err := c.readFull(payload); err != nil {
		return nil, h, damaged(fmt.Errorf("espsdr: %s: payload: %w", cmd, err))
	}
	if !CheckCRC(payload, h.CRC) {
		return nil, h, damaged(fmt.Errorf("espsdr: %s: CRC mismatch", cmd))
	}
	return payload, h, nil
}

// readFull fills b, giving up when nothing arrives for the idle timeout.
func (c *client) readFull(b []byte) error {
	got := 0
	for got < len(b) {
		_ = c.port.SetReadDeadline(time.Now().Add(c.idle))
		n, err := c.r.Read(b[got:])
		got += n
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return fmt.Errorf("stalled after %d of %d bytes: %w", got, len(b), err)
			}
			return err
		}
	}
	return nil
}

// errDamaged marks a capture whose transfer went wrong in a way a SYNC
// recovers from.
var errDamaged = errors.New("espsdr: capture transfer damaged")

func damaged(err error) error { return errors.Join(errDamaged, err) }

func firstWord(cmd string) string {
	if i := strings.IndexByte(cmd, ' '); i > 0 {
		return cmd[:i]
	}
	return cmd
}
