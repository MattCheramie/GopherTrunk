package airspy

import (
	"context"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// TestStreamIQChannelClosesWhenDeviceClosedMidStream is the #1613 regression
// (the test is the reporter's). The pool's Reacquire closes the handle it is
// about to replace, and it may do so while a consumer is streaming from it:
// the wideband engine, with its long-lived run context. Close stopped the
// bulk-IN ring itself, which keeps the transport from reporting the stream
// dead, and nothing else woke the stream's teardown, so the consumer's channel
// neither closed nor delivered again. The wideband engine waited on it for
// hours with the daemon up and nothing in the log.
//
// The mock transport has the real transports' contract here: StopBulkIn ends
// delivery without calling onStreamDead.
func TestStreamIQChannelClosesWhenDeviceClosedMidStream(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
	}
	mt.BulkPackets = [][]byte{make([]byte, 64)}

	// A caller context that outlives the device, as the engine's does.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatalf("StreamIQ: %v", err)
	}

	// What Pool.Reacquire does to the handle it replaces.
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				if !mt.Closed {
					t.Error("the stream ended but the transport was left open")
				}
				return // the consumer sees the end of the stream and can retry
			}
		case <-deadline:
			t.Fatal("the stream's channel neither closed nor delivered after Close: its consumer waits forever")
		}
	}
}

// TestCloseMidStreamNamesTheCause: the consumer's log line reads the stream's
// death cause. A stream ended by Close has no USB error to report, and with
// nothing recorded the line read "IQ stream closed unexpectedly" with no
// reason at all.
func TestCloseMidStreamNamesTheCause(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
	}
	mt.BulkPackets = [][]byte{make([]byte, 64)}

	ch, err := dev.StreamIQ(context.Background())
	if err != nil {
		t.Fatalf("StreamIQ: %v", err)
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	drainUntilClosed(t, ch)
	if cause := dev.StreamDeadCause(); cause == nil {
		t.Error("StreamDeadCause is nil after the device was closed under its stream")
	}
}

// TestCloseAfterStreamEndedByItsContext: the usual shutdown order (the
// consumer's context ends, then the pool closes the device) still releases the
// transport once, records no stream death, and does not hang.
func TestCloseAfterStreamEndedByItsContext(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
	}
	mt.BulkPackets = [][]byte{make([]byte, 64)}

	ctx, cancel := context.WithCancel(context.Background())
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatalf("StreamIQ: %v", err)
	}
	cancel()
	closed := make(chan error, 1)
	go func() { closed <- dev.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return after the stream's context ended")
	}
	drainUntilClosed(t, ch)
	if !mt.Closed {
		t.Error("the transport was left open")
	}
	if cause := dev.StreamDeadCause(); cause != nil {
		t.Errorf("StreamDeadCause = %v after a stream its own context ended, want nil", cause)
	}
}

func drainUntilClosed(t *testing.T, ch <-chan []complex64) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the stream's channel did not close")
		}
	}
}
