package iio

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// What iiod does with a client that vanishes is read from libiio v0.25
// iiod/ops.c (the #1230 reporter's board has reported iiod 0.25 and, on newer
// firmware, 0.26; the file is the same in both):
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

// wholeBuffer is one READBUF reply in a single write: the length, the mask,
// the samples. (writeChunk sends 7 bytes at a time to exercise reassembly;
// for a 256 KiB buffer that is 37 000 writes, which took longer than
// streamStopGrace on a loaded CI runner and failed these tests there.)
func wholeBuffer(n int) []byte {
	head := fmt.Sprintf("%d\n00000003\n", n)
	return append([]byte(head), make([]byte, n)...)
}

// streamingBoard makes the fake serve every READBUF with one whole buffer.
func streamingBoard(f *fakeIIOD) {
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, _ int) {
		w.Write(wholeBuffer(n))
	}
	f.mu.Unlock()
}

// patientStop gives a stop far longer than any test machine needs, so a test
// of what an orderly stop SENDS does not also measure how fast the machine
// is. The production times are pinned by the tests that name them.
func patientStop(d *device) {
	d.stopGrace, d.stopMax = 5*time.Second, 10*time.Second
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
	patientStop(dev)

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
	waitForCommand(t, f, "CLOSE iio:device3\r\n", 5*time.Second)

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
	// The stop waits 3 s for the board here, so "at once" can be told from
	// "after the wait" on a slow machine: the channel has to close in a
	// third of that.
	dev.stopGrace, dev.stopMax = 3*time.Second, 3*time.Second
	// One READBUF is answered, the next never is, so the stop finds a
	// transfer in flight that will not finish. The board hangs up when the
	// test is over, which ends the stream's wait before the device closes.
	hangUp := make(chan struct{})
	t.Cleanup(func() { close(hangUp) })
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, call int) {
		if call == 0 {
			w.Write(wholeBuffer(n))
			return
		}
		<-hangUp
		w.(io.Closer).Close()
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
		case <-time.After(5 * time.Second):
			t.Fatal("channel still open 5 s after cancel")
		}
		break
	}
	if el := time.Since(start); el > time.Second {
		t.Errorf("channel closed %v after cancel; it must not wait for the board (3 s here)", el)
	}
}

// A board that is still sending is waited for, however long the buffer takes:
// over a slow link (WLAN, USB 2) one buffer can need longer than the grace,
// and a fixed allowance would drop the connection in the middle of it, which
// is the ending this driver is trying not to make. The grace is how long the
// stop waits with NOTHING arriving.
func TestStreamIQStopWaitsForABoardThatIsStillSending(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	// The second buffer takes 1.5 s to arrive, three times the grace, in
	// pieces 25 ms apart.
	dev.stopGrace, dev.stopMax = 500*time.Millisecond, 30*time.Second
	const pieces = 60
	slowStarted := make(chan struct{})
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, call int) {
		reply := wholeBuffer(n)
		if call != 1 {
			w.Write(reply)
			return
		}
		close(slowStarted)
		step := len(reply) / pieces
		for len(reply) > 0 {
			k := step
			if k > len(reply) || len(reply)-k < step {
				k = len(reply)
			}
			if _, err := w.Write(reply[:k]); err != nil {
				return
			}
			reply = reply[k:]
			time.Sleep(25 * time.Millisecond)
		}
	}
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := dev.StreamIQ(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("the second READBUF never came")
	}
	// Stop with the whole slow buffer still to come.
	stopped := time.Now()
	cancel()
	waitForCommand(t, f, "CLOSE iio:device3\r\n", 10*time.Second)
	if el := time.Since(stopped); el < time.Second {
		t.Errorf("CLOSE came %v after the stop, before the 1.5 s buffer can have arrived", el)
	}
	if cmds := streamCommands(f); cmds[len(cmds)-1] != "CLOSE iio:device3\r\n" {
		t.Errorf("last command on the stream's connection = %q, want the CLOSE", cmds[len(cmds)-1])
	}
}

// The wait has an end all the same: a board that only trickles must not hold
// a shutdown. After stopMax the connection is dropped, as on a silent board.
func TestStreamIQStopGivesUpOnABoardThatOnlyTrickles(t *testing.T) {
	f := newFakeIIOD(t)
	dev := openFake(t, f, Spec{})
	// A byte every 10 ms keeps the grace from ever running out.
	dev.stopGrace, dev.stopMax = 2*time.Second, 600*time.Millisecond
	trickling := make(chan struct{})
	dropped := make(chan struct{})
	testOver := make(chan struct{})
	t.Cleanup(func() { close(testOver) })
	f.mu.Lock()
	f.readbuf = func(w io.Writer, _ string, n int, call int) {
		if call == 0 {
			w.Write(wholeBuffer(n))
			return
		}
		fmt.Fprintf(w, "%d\n00000003\n", n)
		close(trickling)
		for {
			select {
			case <-testOver:
				return
			default:
			}
			if _, err := w.Write([]byte{0}); err != nil {
				close(dropped)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := dev.StreamIQ(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-trickling:
	case <-time.After(5 * time.Second):
		t.Fatal("the second READBUF never came")
	}
	cancel()
	select {
	case <-dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was still reading a trickling board 5 s after the stop (stopMax is 600 ms)")
	}
	for _, c := range streamCommands(f) {
		if strings.HasPrefix(c, "CLOSE") {
			t.Errorf("CLOSE sent in the middle of an unfinished READBUF: %q", streamCommands(f))
		}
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
	patientStop(dev)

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
