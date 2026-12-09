package iio

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// What iiod does with a client that vanishes is read from libiio v0.25
// iiod/ops.c (the version on the #1230 reporter's board; v0.26's is the same file):
//
//   - rw_thd sends a READBUF's samples to each client with the device's
//     thdlist_lock held, and its write waits for the socket to become
//     writable with no timeout (send_data → write_all → writefd_io).
//   - open_dev_helper takes that same lock for a device that is already
//     open, with the global devlist_lock held.
//
// So a client that goes away in the middle of a READBUF, and whose reset
// never reaches the board, leaves the board unable to answer any OPEN until
// its TCP gives up on the dead connection. The driver used to end EVERY
// stream that way: it closed the socket under the transfer in flight and
// never sent CLOSE. These tests pin the orderly ending instead.

// streamingBoard makes the fake serve every READBUF with one whole buffer.
func streamingBoard(f *fakeIIOD) {
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, _ int) {
		writeChunk(w, make([]byte, n), true)
	}
	f.mu.Unlock()
}

// streamCommands is what the stream's own connection sent: everything from
// the OPEN on. The control connection is silent while a stream runs.
func streamCommands(f *fakeIIOD) []string {
	cmds := f.commands()
	for i, c := range cmds {
		if strings.HasPrefix(c, "OPEN ") {
			return cmds[i:]
		}
	}
	return nil
}

func waitForCommand(t *testing.T, f *fakeIIOD, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		for _, c := range streamCommands(f) {
			if c == want {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the board never received %q within %v; the stream's connection sent %q", want, within, streamCommands(f))
}

// A stream that is stopped hands its buffer back: the transfer in flight is
// read to its end, and CLOSE is the last thing the board hears.
func TestStreamIQStopClosesTheBuffer(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	streamingBoard(f)

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		select {
		case _, ok := <-ch:
			if !ok {
				t.Fatalf("stream closed early: %v", dev.StreamErr())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no IQ in 5 s")
		}
	}
	cancel()
	// The literal is libiio's client format (iiod-client.c, "CLOSE %s\r\n").
	waitForCommand(t, f, "CLOSE iio:device3\r\n", 2*time.Second)

	cmds := streamCommands(f)
	if last := cmds[len(cmds)-1]; last != "CLOSE iio:device3\r\n" {
		t.Errorf("last command on the stream's connection = %q, want the CLOSE", last)
	}
	for _, c := range cmds[1 : len(cmds)-1] {
		if !strings.HasPrefix(c, "READBUF iio:device3 ") {
			t.Errorf("unexpected command between OPEN and CLOSE: %q", c)
		}
	}
	if err := dev.StreamErr(); err != nil {
		t.Errorf("StreamErr after an orderly stop = %v, want nil", err)
	}
}

// The consumer's channel still ends at once on cancel: the orderly ending
// runs behind it and must not hold a caller up (the shutdown-stall lesson).
func TestStreamIQStopEndsTheChannelAtOnce(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	// One READBUF is answered, the next never is, so the stop finds a
	// transfer in flight that will not finish.
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, call int) {
		if call == 0 {
			writeChunk(w, make([]byte, n), true)
			return
		}
		time.Sleep(time.Hour)
	}
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no IQ in 5 s")
	}
	start := time.Now()
	cancel()
	for {
		select {
		case _, ok := <-ch:
			if ok {
				continue
			}
		case <-time.After(2 * time.Second):
			t.Fatal("channel still open 2 s after cancel")
		}
		break
	}
	if el := time.Since(start); el > 100*time.Millisecond {
		t.Errorf("channel closed %v after cancel; it must not wait for the board", el)
	}
}

// A board that never finishes the transfer in flight cannot be sent a CLOSE
// (the reply to the READBUF is still owed on that connection), so the driver
// gives up after a short grace and drops the connection, as it always did.
func TestStreamIQStopOnASilentBoardGivesUp(t *testing.T) {
	f := newFakeIIOD(t) // readbuf nil: the board never fills a buffer
	dev := openFake(t, f, Spec{})
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := dev.StreamIQ(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	cancel()
	start := time.Now()
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("Close took %v on a silent board", el)
	}
	for _, c := range streamCommands(f) {
		if strings.HasPrefix(c, "CLOSE") {
			t.Errorf("CLOSE sent in the middle of an unanswered READBUF: %q", streamCommands(f))
		}
	}
}

// Closing the device ends a stream nobody cancelled, the same orderly way,
// and has it done by the time Close returns: a one-shot tool exits right
// after, and a process that exits takes its sockets with it.
func TestDeviceCloseReleasesARunningStream(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	streamingBoard(f)

	ch, err := dev.StreamIQ(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no IQ in 5 s")
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cmds := streamCommands(f)
	if len(cmds) == 0 || cmds[len(cmds)-1] != "CLOSE iio:device3\r\n" {
		t.Fatalf("when Close returned the board had not been sent CLOSE; the stream's connection sent %q", cmds)
	}
	select {
	case _, ok := <-ch:
		for ok {
			_, ok = <-ch
		}
	case <-time.After(time.Second):
		t.Fatal("channel still open after Close")
	}
}

// An OPEN the board accepts and never answers is what a held lock looks like
// from here. The error has to say so: "i/o timeout" sent the #1230 reporter
// to a reboot.
func TestStreamIQExplainsAnOpenThatIsNeverAnswered(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{ConnectTimeout: 300 * time.Millisecond})
	f.mu.Lock()
	f.hang["OPEN"] = true
	f.mu.Unlock()

	start := time.Now()
	_, err := dev.StreamIQ(context.Background())
	if err == nil {
		t.Fatal("StreamIQ succeeded against a board that never answers OPEN")
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("gave up after %v, want about the 300 ms timeout", el)
	}
	msg := err.Error()
	for _, want := range []string{
		"open RX buffer",
		"did not answer",
		"another client",
		"power-cycle",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error does not say %q:\n%s", want, msg)
		}
	}
}

// -EBUSY is iiod's answer when another client holds the buffer in cyclic
// mode (open_dev_helper); the plain errno text does not say who is busy.
func TestStreamIQExplainsABusyBuffer(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	f.mu.Lock()
	f.failWith["OPEN"] = -16
	f.mu.Unlock()
	_, err := dev.StreamIQ(context.Background())
	if err == nil {
		t.Fatal("StreamIQ succeeded against EBUSY")
	}
	if msg := err.Error(); !strings.Contains(msg, "errno 16") || !strings.Contains(msg, "another program") {
		t.Errorf("error = %s", msg)
	}
}
