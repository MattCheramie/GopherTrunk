package tetra

import (
	"strings"
	"testing"
	"time"
)

func flapWarnings(log string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "tetra cc lock keeps dropping") {
			out = append(out, l)
		}
	}
	return out
}

// #1321: the reporter's weakest cell locked and lost its lock nine times in
// ten minutes, and nothing in the log said the cell was too weak: the
// "iq power very low" WARN stays quiet for a channel that decodes at all, and
// the lock / lost INFO pairs read like ordinary churn. Repeated losses must
// raise one WARN that says so, and that the cell's broadcasts never decoded.
func TestRepeatedLockLossWarns(t *testing.T) {
	now := time.Unix(1_000, 0)
	cc, bus, buf := lockLogCC(t, &now)
	defer bus.Close()
	id := LockState{FrequencyHz: 412_000_000, MCC: 222, MNC: 1}

	cycle := func() {
		cc.maybeLock(id)
		now = now.Add(6 * time.Second)
		cc.CheckStale(now, 5*time.Second)
		now = now.Add(54 * time.Second) // ~1 minute per lock / loss
	}
	cycle()
	cycle()
	if w := flapWarnings(buf.String()); len(w) != 0 {
		t.Fatalf("warned after 2 losses: %v", w)
	}
	cycle()
	w := flapWarnings(buf.String())
	if len(w) != 1 {
		t.Fatalf("%d lock-dropping warnings after 3 losses in 3 minutes, want 1:\n%s", len(w), buf.String())
	}
	for _, want := range []string{"level=WARN", "losses=3", "sysinfo_decoded=false", "mcc=222", "location area is unknown"} {
		if !strings.Contains(w[0], want) {
			t.Errorf("warning missing %q: %s", want, w[0])
		}
	}

	// It keeps dropping: no second warning inside the repeat interval.
	for i := 0; i < 6; i++ {
		cycle()
	}
	if n := len(flapWarnings(buf.String())); n != 1 {
		t.Fatalf("%d warnings after 9 losses in 9 minutes, want 1 (rate-limited)", n)
	}
}

// Losses far apart are ordinary (a fade, a restart of the transmitter): no
// warning. And a cell whose SYSINFO decodes gets the shorter hint.
func TestSparseLockLossesDoNotWarn(t *testing.T) {
	now := time.Unix(1_000, 0)
	cc, bus, buf := lockLogCC(t, &now)
	defer bus.Close()
	id := LockState{FrequencyHz: 412_000_000, MCC: 222, MNC: 1}
	for i := 0; i < 5; i++ {
		cc.maybeLock(id)
		now = now.Add(6 * time.Second)
		cc.CheckStale(now, 5*time.Second)
		now = now.Add(6 * time.Minute)
	}
	if w := flapWarnings(buf.String()); len(w) != 0 {
		t.Fatalf("warned on losses 6 minutes apart: %v", w)
	}

	// Now three quick losses on a cell whose broadcasts have decoded.
	cc.mu.Lock()
	cc.sysInfoExtSet = true
	cc.mu.Unlock()
	now = now.Add(time.Hour)
	for i := 0; i < 3; i++ {
		cc.maybeLock(id)
		now = now.Add(6 * time.Second)
		cc.CheckStale(now, 5*time.Second)
	}
	w := flapWarnings(buf.String())
	if len(w) != 1 || !strings.Contains(w[0], "sysinfo_decoded=true") || strings.Contains(w[0], "location area is unknown") {
		t.Fatalf("want one warning without the SYSINFO hint, got: %v", w)
	}
}
