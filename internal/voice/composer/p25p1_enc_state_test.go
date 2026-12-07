package composer

import "testing"

// TestP25p1EncTrackerRules pins the per-transmission state rules: the
// first ES after a reset is trusted at once, a mid-transmission change
// needs two consecutive agreeing ES, one stray ES changes nothing, and the
// publish follows the confirmed state: the call's first, each change, and
// with per-transmission recording every transmission's first.
func TestP25p1EncTrackerRules(t *testing.T) {
	clear := p25p1EncState{}
	adp3 := p25p1EncState{encrypted: true, alg: 0xAA, key: 3}
	adp4 := p25p1EncState{encrypted: true, alg: 0xAA, key: 4}

	type step struct {
		reset   bool
		es      p25p1EncState
		publish bool
		cur     p25p1EncState
	}
	cases := []struct {
		name  string
		perTx bool
		steps []step
	}{
		{"clear call publishes its state once", false, []step{
			{es: clear, publish: true, cur: clear}, {es: clear, cur: clear}, {reset: true, es: clear, cur: clear},
		}},
		{"per-transmission files: every transmission's first ES", true, []step{
			{es: clear, publish: true, cur: clear}, {es: clear, cur: clear},
			{reset: true, es: clear, publish: true, cur: clear}, {es: clear, cur: clear},
			{reset: true, es: adp3, publish: true, cur: adp3}, {es: adp3, cur: adp3},
		}},
		{"terminator: next over trusted at once", false, []step{
			{es: adp3, publish: true, cur: adp3},
			{reset: true, es: clear, publish: true, cur: clear},
			{reset: true, es: clear, cur: clear},
			{reset: true, es: adp3, publish: true, cur: adp3},
			{reset: true, es: adp3, cur: adp3},
		}},
		{"missed terminator: two agreeing ES", false, []step{
			{es: adp3, publish: true, cur: adp3},
			{es: clear, cur: adp3},
			{es: clear, publish: true, cur: clear},
			{es: adp3, cur: clear},
			{es: adp4, cur: clear},
			{es: adp4, publish: true, cur: adp4},
		}},
		{"stray ES between agreeing ones", true, []step{
			{es: adp3, publish: true, cur: adp3},
			{es: clear, cur: adp3},
			{es: adp3, cur: adp3},
			{es: clear, cur: adp3},
			{es: adp3, cur: adp3},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := newP25p1EncTracker(tc.perTx)
			for i, st := range tc.steps {
				if st.reset {
					tr.reset()
				}
				if got := tr.observe(st.es); got != st.publish {
					t.Fatalf("step %d: publish = %v, want %v", i, got, st.publish)
				}
				if !tr.current().same(st.cur) {
					t.Fatalf("step %d: current = %+v, want %+v", i, tr.current(), st.cur)
				}
			}
		})
	}
}
