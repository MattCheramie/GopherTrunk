package sdr

import (
	"context"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// DefaultWatchdogInterval is the polling cadence used when the caller
// doesn't override it. 30s is short enough to catch a transient USB
// drop within a single failure cycle but long enough that the periodic
// USB re-enumerate doesn't show up as background load on slow hubs.
const DefaultWatchdogInterval = 30 * time.Second

// RunWatchdog ticks every interval, re-enumerates every registered
// driver, and acts on serial-level state changes against the pool:
//
//   - A serial that the pool holds but the enumerate does NOT see
//     transitions to "missing" and surfaces a KindSDRDetached event
//     (the pool's API/TUI/web snapshot consumers see the gap).
//   - A serial that was missing in the previous tick and is now back
//     in the enumerate triggers Pool.Reacquire so the freshly re-
//     enumerated USB handle replaces the dead one before the next
//     consumer touches it.
//
// The watchdog only acts on the *transition*: a device that was always
// present and is still present is left alone (no spurious reacquires
// on healthy hardware), and a device that's been missing for many
// ticks waits for the actual reappear before any work happens.
//
// It reopens a device that came back only when nothing else has reopened
// it since the watchdog last found it missing. A consumer whose stream
// died with the device (the ccdecoder and wideband retry loops, a
// single-channel decoder, VoicePool.Bind) reopens it itself and is
// streaming from the new handle by the next tick; a second reopen closed
// that handle under it, and the wideband engine then waited for hours on
// a stream that neither ended nor delivered (issue #1613). What is left
// for the watchdog is the SDR nobody was streaming, which is what it is
// for: keeping idle voice / control SDRs warm across flaky USB cycles
// without waiting for the next consumer to surface the failure. See
// issue #345.
//
// Returns ctx.Err() on shutdown. Pass interval <= 0 to disable the
// watchdog entirely (returns ctx.Err() after ctx cancels, no ticks).
func (p *Pool) RunWatchdog(ctx context.Context, interval time.Duration, sampleRateHz uint32) error {
	if interval <= 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()

	w := p.NewWatchdog(sampleRateHz)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			w.Tick()
		}
	}
}

// Watchdog is the pool's USB presence check, one pass per Tick. RunWatchdog
// drives one from a ticker; it is its own type so that a test can run the
// passes at the moments it chooses.
type Watchdog struct {
	p            *Pool
	sampleRateHz uint32
	// missing tracks serials the watchdog has seen as absent from the
	// latest enumerate. Membership flips to true on the first missing
	// tick and back to false (delete) on a reappear. Owned by the
	// goroutine that calls Tick.
	missing map[string]bool
}

// NewWatchdog returns a watchdog over the pool's devices. sampleRateHz is the
// rate a reopened device is programmed to when it has none of its own.
func (p *Pool) NewWatchdog(sampleRateHz uint32) *Watchdog {
	return &Watchdog{p: p, sampleRateHz: sampleRateHz, missing: map[string]bool{}}
}

// Tick runs one pass: enumerate, note what left the bus, reopen what came
// back and nobody else has reopened. Not safe for concurrent use.
func (w *Watchdog) Tick() { w.p.watchdogTick(w.missing, w.sampleRateHz) }

func (p *Pool) watchdogTick(missing map[string]bool, sampleRateHz uint32) {
	infos, errs := EnumerateAll()
	for _, err := range errs {
		// Enumerate failures are usually transient (permissions
		// race, USB bus busy); log and move on so a single bad
		// driver doesn't stall the watchdog.
		p.log.Debug("sdr: watchdog enumerate error", "err", err)
	}
	present := make(map[string]struct{}, len(infos))
	for _, info := range infos {
		present[info.Serial] = struct{}{}
	}

	// Snapshot the pool's expected serials under the read lock so we
	// don't race with concurrent Open / Close / Reacquire.
	p.mu.RLock()
	expected := make([]string, 0, len(p.entries))
	for _, e := range p.entries {
		expected = append(expected, e.Info.Serial)
	}
	p.mu.RUnlock()

	for _, serial := range expected {
		_, here := present[serial]
		if !here {
			// Pool expects this serial, enumerate doesn't see it. Every
			// pass that finds it missing notes how many times its handle
			// has been replaced so far: a handle no newer than that was
			// open while the device was off the bus, and is dead.
			p.noteAbsent(serial)
			if !missing[serial] {
				missing[serial] = true
				p.log.Warn("sdr: watchdog: device missing from USB enumerate",
					"serial", serial)
				if entry := p.FindBySerial(serial); entry != nil {
					p.publish(events.KindSDRDetached, entry.Snapshot(false))
				}
			}
			continue
		}
		if missing[serial] {
			// Was gone, now back. Reopen it, unless its consumer already
			// has: that handle is live and in use.
			delete(missing, serial)
			if !p.staleSinceAbsent(serial) {
				p.log.Info("sdr: watchdog: device reappeared; its consumer has already reopened it",
					"serial", serial)
				continue
			}
			p.log.Info("sdr: watchdog: device reappeared; reacquiring",
				"serial", serial)
			_, reopened, err := p.reacquire(serial, sampleRateHz, true)
			switch {
			case err != nil:
				// Reacquire is also fired by the in-stream retry
				// paths and by the next consumer; a watchdog
				// failure here is not terminal — log and move on
				// so the next tick or consumer retries.
				p.log.Warn("sdr: watchdog: reacquire failed",
					"serial", serial, "err", err)
			case !reopened:
				// Its consumer reopened it between the check above
				// and this pass's turn at the device.
				p.log.Info("sdr: watchdog: left alone; its consumer reopened it first",
					"serial", serial)
			}
		}
	}
}

// noteAbsent records, for the watchdog, that serial was missing from the bus
// at this moment: see PoolEntry.absentGen.
func (p *Pool) noteAbsent(serial string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.entries {
		if e.Info.Serial == serial {
			e.absentGen = e.generation
			return
		}
	}
}

// staleSinceAbsent reports whether serial's handle is the one the pool held
// when the watchdog last found the device missing, i.e. nothing has reopened
// it since.
func (p *Pool) staleSinceAbsent(serial string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, e := range p.entries {
		if e.Info.Serial == serial {
			return e.generation == e.absentGen
		}
	}
	return false
}
