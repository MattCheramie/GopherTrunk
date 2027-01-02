package sdr

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// The tests in this file are about a pass of the watchdog on which a driver
// could not list its devices at all. That says nothing about where its devices
// are. The watchdog used to read it as every one of them having left the bus:
// it announced them detached, and on the next pass that listed them again it
// reopened each one, closing handles that had been streaming the whole time.

// unlistedRig is one fake driver with one open SDR, a bus to watch for
// detach / attach events, and the pool's log.
type unlistedRig struct {
	drv  *reacquireDriver
	p    *Pool
	w    *Watchdog
	sub  *events.Subscription
	logs *bytes.Buffer
	live *fakeDevice
}

func newUnlistedRig(t *testing.T, name, serial string) *unlistedRig {
	t.Helper()
	r := &unlistedRig{
		drv:  &reacquireDriver{name: name, infos: []Info{{Driver: name, Index: 0, Serial: serial}}},
		logs: &bytes.Buffer{},
	}
	registerDriver(t, name, r.drv)
	bus := events.NewBus(16)
	t.Cleanup(bus.Close)
	r.sub = bus.Subscribe()
	t.Cleanup(r.sub.Close)
	r.p = NewPool(slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	r.p.SetBus(bus)
	if err := r.p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.p.Close() })
	r.drainEvents()
	r.w = r.p.NewWatchdog(0)
	r.live = r.p.FindBySerial(serial).Device.(*fakeDevice)
	return r
}

// drainEvents returns the kinds of the events published so far.
func (r *unlistedRig) drainEvents() []events.Kind {
	var kinds []events.Kind
	for {
		select {
		case ev := <-r.sub.C:
			kinds = append(kinds, ev.Kind)
		case <-time.After(50 * time.Millisecond):
			return kinds
		}
	}
}

// TestWatchdogDoesNotReopenAfterAFailedListing: the driver's listing fails on
// one pass and works on the next, with the SDR on the bus throughout. Nothing
// may be announced, closed or reopened.
func TestWatchdogDoesNotReopenAfterAFailedListing(t *testing.T) {
	r := newUnlistedRig(t, "fake-wd-unlisted", "UL1")
	opens := len(r.drv.opens)

	r.drv.enumErr = errors.New("usb: bus busy")
	r.w.Tick()
	if r.w.missing["UL1"] {
		t.Error("a pass that could not list the driver's devices marked its SDR missing")
	}
	if kinds := r.drainEvents(); len(kinds) != 0 {
		t.Errorf("events after the failed listing = %v, want none (the SDR never left)", kinds)
	}

	r.drv.enumErr = nil
	r.w.Tick()
	if got := len(r.drv.opens); got != opens {
		t.Errorf("the watchdog opened the SDR %d more time(s) after a listing that failed once", got-opens)
	}
	if r.live.closed {
		t.Error("the watchdog closed a handle that was in use the whole time")
	}
	if r.p.FindBySerial("UL1").Device != Device(r.live) {
		t.Error("the pool no longer holds the handle it had")
	}
	if kinds := r.drainEvents(); len(kinds) != 0 {
		t.Errorf("events after the listing worked again = %v, want none", kinds)
	}
	if strings.Contains(r.logs.String(), "device missing from USB enumerate") {
		t.Errorf("the log calls the SDR missing:\n%s", r.logs.String())
	}
}

// TestWatchdogKeepsARealDropAcrossAFailedListing: a failed listing must not
// hide a drop or forget one. The SDR leaves, is seen missing, a pass fails to
// list, and the SDR comes back: one detach, then a reopen, as without the
// failed pass.
func TestWatchdogKeepsARealDropAcrossAFailedListing(t *testing.T) {
	r := newUnlistedRig(t, "fake-wd-unlisted-drop", "UL2")
	present := r.drv.infos

	r.drv.enumErr = errors.New("usb: bus busy")
	r.w.Tick() // cannot say
	r.drv.enumErr = nil
	r.drv.infos = nil
	r.w.Tick() // gone
	if !r.w.missing["UL2"] {
		t.Fatal("the SDR left the bus and was not marked missing")
	}
	if kinds := r.drainEvents(); len(kinds) != 1 || kinds[0] != events.KindSDRDetached {
		t.Fatalf("events after the drop = %v, want one sdr.detached", kinds)
	}

	r.drv.enumErr = errors.New("usb: bus busy")
	r.w.Tick() // cannot say: still counted as missing, nothing announced again
	if !r.w.missing["UL2"] {
		t.Error("a failed listing made the watchdog forget that the SDR is missing")
	}
	if kinds := r.drainEvents(); len(kinds) != 0 {
		t.Errorf("events after a failed listing while missing = %v, want none", kinds)
	}

	r.drv.enumErr = nil
	r.drv.infos = present
	opens := len(r.drv.opens)
	r.w.Tick() // back
	if got := len(r.drv.opens) - opens; got != 1 {
		t.Errorf("opens after the SDR came back = %d, want 1", got)
	}
	if !r.live.closed {
		t.Error("the handle that was open while the SDR was off the bus was not closed")
	}
	if r.w.missing["UL2"] {
		t.Error("the SDR is back and still marked missing")
	}
}

// TestWatchdogFailedListingOfOneDriverLeavesTheOthers: drivers are judged one
// by one. While one driver cannot list, another driver's SDR that really left
// is still seen missing, and its SDR that stayed is left alone.
func TestWatchdogFailedListingOfOneDriverLeavesTheOthers(t *testing.T) {
	blind := &reacquireDriver{name: "fake-wd-two-a", infos: []Info{{Driver: "fake-wd-two-a", Index: 0, Serial: "TWO-A"}}}
	seen := &reacquireDriver{name: "fake-wd-two-b", infos: []Info{
		{Driver: "fake-wd-two-b", Index: 0, Serial: "TWO-B0"},
		{Driver: "fake-wd-two-b", Index: 1, Serial: "TWO-B1"},
	}}
	registerDriver(t, blind.name, blind)
	registerDriver(t, seen.name, seen)
	p := NewPool(nil)
	if err := p.Open(0, nil); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, s := range []string{"TWO-A", "TWO-B0", "TWO-B1"} {
		if p.FindBySerial(s) == nil {
			t.Fatalf("%s is not in the pool", s)
		}
	}
	w := p.NewWatchdog(0)

	blind.enumErr = errors.New("usb: bus busy")
	seen.infos = seen.infos[:1] // TWO-B1 really leaves
	w.Tick()
	if w.missing["TWO-A"] {
		t.Error("the SDR of the driver that could not list was marked missing")
	}
	if w.missing["TWO-B0"] {
		t.Error("an SDR that is on the bus was marked missing")
	}
	if !w.missing["TWO-B1"] {
		t.Error("an SDR that left the bus was not marked missing because another driver could not list")
	}
}

// TestWatchdogWarnsWhenADriverStaysUnlisted: one failed listing is routine and
// stays out of the log at the default level. A driver that cannot list for
// several passes in a row means the watchdog is not checking its SDRs at all,
// and that is said once, and once more when it ends.
func TestWatchdogWarnsWhenADriverStaysUnlisted(t *testing.T) {
	r := newUnlistedRig(t, "fake-wd-unlisted-warn", "UL3")
	const warn = "cannot list this driver's devices"
	const back = "lists its devices again"

	r.drv.enumErr = errors.New("usb: bus busy")
	for pass := 1; pass < watchdogUnlistedWarnPasses; pass++ {
		r.w.Tick()
		if strings.Contains(r.logs.String(), warn) {
			t.Fatalf("warned after %d failed pass(es), want %d:\n%s", pass, watchdogUnlistedWarnPasses, r.logs.String())
		}
	}
	r.w.Tick()
	if got := strings.Count(r.logs.String(), warn); got != 1 {
		t.Fatalf("warnings after %d failed passes = %d, want 1:\n%s", watchdogUnlistedWarnPasses, got, r.logs.String())
	}
	if !strings.Contains(r.logs.String(), "fake-wd-unlisted-warn") || !strings.Contains(r.logs.String(), "bus busy") {
		t.Errorf("the warning names neither the driver nor the error:\n%s", r.logs.String())
	}
	for i := 0; i < 5; i++ {
		r.w.Tick()
	}
	if got := strings.Count(r.logs.String(), warn); got != 1 {
		t.Errorf("warnings after 5 more failed passes = %d, want still 1", got)
	}
	if strings.Contains(r.logs.String(), back) {
		t.Error("the log says the driver lists again while it still fails")
	}

	r.drv.enumErr = nil
	r.w.Tick()
	if got := strings.Count(r.logs.String(), back); got != 1 {
		t.Errorf("recovery lines = %d, want 1:\n%s", got, r.logs.String())
	}
	if r.live.closed || len(r.drv.opens) != 1 {
		t.Errorf("the SDR was reopened after the listing came back (opens %d, closed %v)", len(r.drv.opens), r.live.closed)
	}
}

// TestWatchdogStaysQuietAboutADriverWithNoSDRInThePool: a driver whose
// listing fails for ever but which has no SDR in the pool (hardware the
// machine does not have, a backend without permission) is nobody's problem.
func TestWatchdogStaysQuietAboutADriverWithNoSDRInThePool(t *testing.T) {
	r := newUnlistedRig(t, "fake-wd-unlisted-quiet", "UL4")
	other := &reacquireDriver{name: "fake-wd-unlisted-absent", enumErr: errors.New("no permission")}
	registerDriver(t, other.name, other)
	for i := 0; i < 2*watchdogUnlistedWarnPasses; i++ {
		r.w.Tick()
	}
	if strings.Contains(r.logs.String(), "cannot list this driver's devices") {
		t.Errorf("warned about a driver with no SDR in the pool:\n%s", r.logs.String())
	}
	// And when it lists again, there is nothing to take back.
	other.enumErr = nil
	r.w.Tick()
	if strings.Contains(r.logs.String(), "lists its devices again") {
		t.Errorf("announced the end of a warning that was never given:\n%s", r.logs.String())
	}
}
