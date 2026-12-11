package trunking

import (
	"math"
	"testing"
	"time"
)

// TestEngineDropsNonFiniteCallMetrics: the engine is the last stop before a
// call's measured level and demod quality go out on the bus in CallEnd, to the
// call log and to every JSON encoder downstream. A NaN or an infinite value is
// not a measurement and must not be stamped (issue #1492: a +Inf EVM from a
// receiver whose symbols had gone NaN emptied the History response). Covers
// both a pool-bound trunked call and a scanner's synthetic call, and checks
// that a finite value beside a non-finite one is kept.
func TestEngineDropsNonFiniteCallMetrics(t *testing.T) {
	t.Run("trunked call", func(t *testing.T) {
		e, _, bus, _ := mkEngine(t, 1)
		defer bus.Close()
		sub := bus.Subscribe()
		defer sub.Close()

		e.HandleGrant(Grant{System: "X", Protocol: "p25", GroupID: 100, FrequencyHz: 851_000_000})
		const dev = "A-voice"
		e.UpdateSignal(dev, math.Inf(-1))
		e.UpdateDemod(dev, math.Inf(1), 12.5)
		if !e.EndCall(dev, EndReasonNormal) {
			t.Fatal("EndCall found no call to end")
		}
		end := drainCallEnd(t, sub, 500*time.Millisecond)
		if end.SignalDbFS != nil {
			t.Errorf("CallEnd.SignalDbFS = %v, want nil for -Inf", *end.SignalDbFS)
		}
		if end.EVMPct != nil {
			t.Errorf("CallEnd.EVMPct = %v, want nil for +Inf", *end.EVMPct)
		}
		if end.SNRDb == nil || *end.SNRDb != 12.5 {
			t.Errorf("CallEnd.SNRDb = %v, want the finite 12.5 kept", end.SNRDb)
		}
	})

	t.Run("synthetic call", func(t *testing.T) {
		e, _, bus, _ := mkEngine(t, 1)
		defer bus.Close()
		sub := bus.Subscribe()
		defer sub.Close()

		const dev = "scanner-0"
		e.HandleSyntheticCall(Grant{System: "scanner", Protocol: "p25", GroupID: 1, FrequencyHz: 155_752_500}, dev)
		e.UpdateSignal(dev, math.NaN())
		e.UpdateDemod(dev, 3.5, math.NaN())
		if !e.EndSyntheticCall(dev, EndReasonNormal) {
			t.Fatal("EndSyntheticCall found no call to end")
		}
		end := drainCallEnd(t, sub, 500*time.Millisecond)
		if end.SignalDbFS != nil {
			t.Errorf("CallEnd.SignalDbFS = %v, want nil for NaN", *end.SignalDbFS)
		}
		if end.EVMPct == nil || *end.EVMPct != 3.5 {
			t.Errorf("CallEnd.EVMPct = %v, want the finite 3.5 kept", end.EVMPct)
		}
		if end.SNRDb != nil {
			t.Errorf("CallEnd.SNRDb = %v, want nil for NaN", *end.SNRDb)
		}
	})
}
