package airspyhf

import (
	"context"
	"testing"
	"time"
)

// TestStreamIQChannelClosesWhenDeviceClosedMidStream: #1613, found on an
// Airspy; this driver's Close had the same shape. The pool's Reacquire closes
// the handle it replaces, possibly under a consumer that is streaming from it
// with a context that outlives the device. Close stopped the bulk-IN ring
// itself, which keeps the transport from reporting the stream dead, and
// nothing else woke the stream's teardown: the consumer's channel neither
// closed nor delivered again.
func TestStreamIQChannelClosesWhenDeviceClosedMidStream(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = streamScript()
	mt.BulkPackets = [][]byte{make([]byte, 64)}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatalf("StreamIQ: %v", err)
	}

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
				return
			}
		case <-deadline:
			t.Fatal("the stream's channel neither closed nor delivered after Close: its consumer waits forever")
		}
	}
}

// TestCloseAfterStreamEndedByItsContext: the usual shutdown order (the
// consumer's context ends, then the pool closes the device) still closes the
// transport and does not hang.
func TestCloseAfterStreamEndedByItsContext(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = streamScript()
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
	deadline := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-ch:
		case <-deadline:
			t.Fatal("the stream's channel did not close")
		}
	}
	if !mt.Closed {
		t.Error("the transport was left open")
	}
}
