package sdr

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The tests in this file are the pool's half of #1613. A wideband Airspy left
// the bus for six seconds. Its engine's retry loop reopened it and was
// decoding again 23 s before the watchdog's next tick, which had seen the
// serial missing on the tick before, found it back, and reopened it once more:
// that closed the handle the engine was streaming from and put a second one in
// the pool that nothing ever read.

// TestWatchdogLeavesAnSDRItsConsumerReopened: missing on one tick, reopened by
// its consumer, present on the next tick. The watchdog must not reopen it.
func TestWatchdogLeavesAnSDRItsConsumerReopened(t *testing.T) {
	drv := &reacquireDriver{name: "fake-wd-owner", infos: []Info{
		{Driver: "fake-wd-owner", Index: 0, Serial: "OWN1"},
	}}
	registerDriver(t, drv.name, drv)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	w := p.NewWatchdog(0)

	present := drv.infos
	drv.infos = nil
	w.Tick() // the device is off the bus
	drv.infos = present

	// The consumer whose stream died reopens it, as runWidebandWithRetry does.
	entry, err := p.Reacquire("OWN1", 0)
	if err != nil {
		t.Fatalf("the consumer's Reacquire: %v", err)
	}
	live := entry.Device.(*fakeDevice)
	opens := len(drv.opens)

	w.Tick() // the device is back
	if got := len(drv.opens); got != opens {
		t.Errorf("the watchdog opened the SDR %d more time(s) after its consumer had reopened it", got-opens)
	}
	if live.closed {
		t.Error("the watchdog closed the handle the consumer is streaming from")
	}
	if p.FindBySerial("OWN1").Device != Device(live) {
		t.Error("the pool no longer holds the consumer's handle")
	}
}

// TestWatchdogReopensAnIdleSDR: with no consumer to reopen it, the watchdog
// still does. That is what it is for, and it must survive the rule above.
func TestWatchdogReopensAnIdleSDR(t *testing.T) {
	drv := &reacquireDriver{name: "fake-wd-idle", infos: []Info{
		{Driver: "fake-wd-idle", Index: 0, Serial: "IDLE1"},
	}}
	registerDriver(t, drv.name, drv)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	w := p.NewWatchdog(0)
	old := p.FindBySerial("IDLE1").Device.(*fakeDevice)

	present := drv.infos
	drv.infos = nil
	w.Tick()
	w.Tick() // still gone: nothing to do yet
	drv.infos = present
	w.Tick()

	if !old.closed {
		t.Error("the handle that went with the device was not closed")
	}
	if p.FindBySerial("IDLE1").Device == Device(old) {
		t.Error("the watchdog did not reopen an SDR that came back with no consumer to reopen it")
	}
}

// TestWatchdogReopensAfterASecondDrop: the consumer reopened the SDR, and then
// it left the bus again while the watchdog was still counting it missing. The
// consumer's handle is dead too; the watchdog may not take "somebody reopened
// it once" as "it is fine now".
func TestWatchdogReopensAfterASecondDrop(t *testing.T) {
	drv := &reacquireDriver{name: "fake-wd-twice", infos: []Info{
		{Driver: "fake-wd-twice", Index: 0, Serial: "TWICE1"},
	}}
	registerDriver(t, drv.name, drv)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	w := p.NewWatchdog(0)

	present := drv.infos
	drv.infos = nil
	w.Tick() // first drop seen
	drv.infos = present
	entry, err := p.Reacquire("TWICE1", 0)
	if err != nil {
		t.Fatal(err)
	}
	second := entry.Device.(*fakeDevice)
	drv.infos = nil
	w.Tick() // gone again, with the consumer's handle open across it
	drv.infos = present
	w.Tick()

	if !second.closed || p.FindBySerial("TWICE1").Device == Device(second) {
		t.Error("the watchdog left a handle that was open while the device was off the bus")
	}
}

// TestReacquireTellsItsListeners: whoever reopens an SDR, the pool's listeners
// get the new handle. The daemon points the serial's IQ broker at it from
// there; the watchdog had no way to, and left the broker on the handle it had
// closed.
func TestReacquireTellsItsListeners(t *testing.T) {
	drv := &reacquireDriver{name: "fake-wd-listen", infos: []Info{
		{Driver: "fake-wd-listen", Index: 0, Serial: "LSN1"},
	}}
	registerDriver(t, drv.name, drv)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	var got []Device
	p.OnReacquire(func(serial string, dev Device) {
		if serial != "LSN1" {
			t.Errorf("listener called for serial %q", serial)
		}
		got = append(got, dev)
	})

	// The watchdog's reopen of an idle SDR.
	w := p.NewWatchdog(0)
	present := drv.infos
	drv.infos = nil
	w.Tick()
	drv.infos = present
	w.Tick()
	if len(got) != 1 || got[0] != p.FindBySerial("LSN1").Device {
		t.Fatalf("after the watchdog's reopen the listener has %d handle(s), want the pool's new one", len(got))
	}

	// A consumer's.
	if _, err := p.Reacquire("LSN1", 0); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1] != p.FindBySerial("LSN1").Device {
		t.Fatalf("after a consumer's reopen the listener has %d handle(s), want the pool's new one last", len(got))
	}

	// A reopen that fails puts no handle in the pool and tells nobody.
	drv.infos = nil
	if _, err := p.Reacquire("LSN1", 0); err == nil {
		t.Fatal("Reacquire of an absent device succeeded")
	}
	if len(got) != 2 {
		t.Errorf("a failed reopen called the listener")
	}
}

// slowOpenDriver's Open takes a while, counts how many run at once, and keeps
// every handle it hands out.
type slowOpenDriver struct {
	name, serial string
	inOpen, peak atomic.Int32

	mu      sync.Mutex
	handles []*fakeDevice
}

func (d *slowOpenDriver) Name() string { return d.name }
func (d *slowOpenDriver) Enumerate() ([]Info, error) {
	return []Info{{Driver: d.name, Index: 0, Serial: d.serial}}, nil
}
func (d *slowOpenDriver) Open(idx int) (Device, error) {
	n := d.inOpen.Add(1)
	for {
		peak := d.peak.Load()
		if n <= peak || d.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	d.inOpen.Add(-1)
	dev := &fakeDevice{info: Info{Driver: d.name, Index: idx, Serial: d.serial}}
	d.mu.Lock()
	d.handles = append(d.handles, dev)
	d.mu.Unlock()
	return dev, nil
}

// TestReacquireIsOneAtATimePerSDR: a consumer's retry loop and the watchdog can
// ask for the same SDR at the same moment. Run together, each closed the
// handle it had read from the pool and opened its own; the later write won and
// the other handle stayed open with nothing holding it.
func TestReacquireIsOneAtATimePerSDR(t *testing.T) {
	drv := &slowOpenDriver{name: "fake-reacq-serial", serial: "SER1"}
	registerDriver(t, drv.name, drv)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	drv.peak.Store(0)

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.Reacquire("SER1", 0); err != nil {
				t.Errorf("Reacquire: %v", err)
			}
		}()
	}
	wg.Wait()
	if peak := drv.peak.Load(); peak != 1 {
		t.Errorf("%d opens of one SDR ran at the same time, want 1", peak)
	}
	// Every handle but the pool's has been closed by the reopen that replaced it.
	held := p.FindBySerial("SER1").Device
	drv.mu.Lock()
	defer drv.mu.Unlock()
	for i, h := range drv.handles {
		if Device(h) != held && !h.closed {
			t.Errorf("handle %d of %d is open and nothing holds it", i, len(drv.handles))
		}
	}
}
