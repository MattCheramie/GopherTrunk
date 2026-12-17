package trunking

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// patchClock is a clock a test moves by hand.
type patchClock struct {
	mu sync.Mutex
	t  time.Time
}

func newPatchClock() *patchClock {
	return &patchClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (c *patchClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *patchClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func motAdd(super uint32, members ...uint32) PatchGroup {
	return PatchGroup{System: "S", Protocol: "p25", SuperGroup: super, Members: members, Vendor: "motorola"}
}

// A patch whose MOT_GRG_ADD_CMD stops repeating expires (#1532): TIA-102.AABH
// §3.2.1 has the RFSS repeat the add more often than Tgrp_rgrp, so silence
// means the radios have left the supergroup too. GT kept the patch until
// restart.
func TestPatchRegistryExpiresWhenAddsStop(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	var expired []PatchExpiry
	r.OnExpire = func(x PatchExpiry) { expired = append(expired, x) }
	for range 3 { // an add every 10 s
		r.Apply(motAdd(3202, 201, 202))
		clk.advance(10 * time.Second)
	}
	// Last add 10 s ago; the patch lives patchMinTTL after it.
	clk.advance(patchMinTTL - 10*time.Second)
	if got := r.MembersOf(3202); !slices.Equal(got, []uint32{201, 202}) {
		t.Fatalf("MembersOf at the end of the TTL = %v, want [201 202]", got)
	}
	clk.advance(time.Second)
	if got := r.MembersOf(3202); got != nil {
		t.Fatalf("MembersOf after the adds stopped = %v, want nil", got)
	}
	if a := r.Active(); len(a) != 0 {
		t.Fatalf("Active after the adds stopped = %+v, want none", a)
	}
	if len(expired) != 1 || expired[0].Group.SuperGroup != 3202 || !slices.Equal(expired[0].Group.Members, []uint32{201, 202}) {
		t.Fatalf("OnExpire calls = %+v, want one for 3202 [201 202]", expired)
	}
	if expired[0].Silent != patchMinTTL+time.Second {
		t.Errorf("expiry Silent = %v, want %v", expired[0].Silent, patchMinTTL+time.Second)
	}
	// Reading again reports nothing new.
	r.MembersOf(3202)
	if len(expired) != 1 {
		t.Errorf("OnExpire called %d times, want once", len(expired))
	}
}

// MOT_GRG_ADD_CMD carries at most three members, so a bigger patch comes as
// several adds. Each add used to replace the member list, so the patch
// flipped between the parts.
func TestPatchRegistryMergesMembersAcrossAdds(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	for range 2 {
		r.Apply(motAdd(500, 11, 12, 13))
		clk.advance(2 * time.Second)
		if got := r.MembersOf(500); !slices.Equal(got, []uint32{11, 12, 13}) && !slices.Equal(got, []uint32{11, 12, 13, 14, 15}) {
			t.Fatalf("MembersOf after the first part = %v", got)
		}
		r.Apply(motAdd(500, 14, 15))
		clk.advance(2 * time.Second)
		if got := r.MembersOf(500); !slices.Equal(got, []uint32{11, 12, 13, 14, 15}) {
			t.Fatalf("MembersOf after both parts = %v, want [11 12 13 14 15]", got)
		}
	}
	a := r.Active()
	if len(a) != 1 || !slices.Equal(a[0].Members, []uint32{11, 12, 13, 14, 15}) {
		t.Fatalf("Active = %+v, want one patch with all five members", a)
	}
}

// A member the adds stop naming leaves the patch while the rest stay.
func TestPatchRegistryDropsAMemberTheAddsStopNaming(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	for range 3 {
		r.Apply(motAdd(500, 11, 12, 13))
		clk.advance(10 * time.Second)
	}
	for range 7 { // 13 is no longer named
		r.Apply(motAdd(500, 11, 12))
		clk.advance(10 * time.Second)
	}
	if got := r.MembersOf(500); !slices.Equal(got, []uint32{11, 12}) {
		t.Fatalf("MembersOf = %v, want [11 12]", got)
	}
	// Named again: back in.
	r.Apply(motAdd(500, 13))
	if got := r.MembersOf(500); !slices.Equal(got, []uint32{11, 12, 13}) {
		t.Fatalf("MembersOf after 13 is named again = %v, want [11 12 13]", got)
	}
}

// A system that repeats the add less often than patchMinTTL loses the patch
// once, then keeps it: the interval across the expiry is learned.
func TestPatchRegistryLearnsASlowRepeat(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	expiries := 0
	r.OnExpire = func(PatchExpiry) { expiries++ }
	const every = 90 * time.Second
	for i := range 10 {
		r.Apply(motAdd(700, 71))
		for step := time.Duration(0); step < every; step += 5 * time.Second {
			clk.advance(5 * time.Second)
			got := r.MembersOf(700)
			if i > 0 && step+5*time.Second < every && got == nil {
				t.Fatalf("add %d: patch gone %v after an add, with the 90 s repeat learned", i, step+5*time.Second)
			}
		}
	}
	if expiries != 1 {
		t.Errorf("expired %d times, want once (before the 90 s repeat was learned)", expiries)
	}
	// The adds stop: gone after patchGapFactor intervals.
	clk.advance(patchGapFactor*every - every)
	if r.MembersOf(700) == nil {
		t.Fatal("patch gone before patchGapFactor repeat intervals")
	}
	clk.advance(time.Second)
	if got := r.MembersOf(700); got != nil {
		t.Fatalf("patch still there %v after the adds stopped: %v", patchGapFactor*every+time.Second, got)
	}
}

// A gap longer than patchMaxLearnGap (a control channel that went unheard)
// is not taken as the repeat interval: the patch comes back with its adds,
// and still expires patchMinTTL after they stop.
func TestPatchRegistryDoesNotLearnAnOutage(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	r.Apply(motAdd(800, 81))
	clk.advance(patchMaxLearnGap + time.Minute)
	if r.MembersOf(800) != nil {
		t.Fatal("patch survived the outage")
	}
	r.Apply(motAdd(800, 81))
	if got := r.MembersOf(800); !slices.Equal(got, []uint32{81}) {
		t.Fatalf("MembersOf after the adds came back = %v, want [81]", got)
	}
	clk.advance(patchMinTTL + time.Second)
	if got := r.MembersOf(800); got != nil {
		t.Fatalf("patch kept %v after the outage was taken as its repeat interval", got)
	}
}

// MOT_GRG_DEL_CMD still ends a patch at once, and a later add of the
// supergroup is a new patch with nothing learned.
func TestPatchRegistryDeleteForgets(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	for range 3 {
		r.Apply(motAdd(900, 91))
		clk.advance(4 * time.Minute)
	}
	r.Delete(900)
	if r.MembersOf(900) != nil || len(r.Active()) != 0 {
		t.Fatal("patch still there after a delete")
	}
	r.Apply(motAdd(900, 92))
	if got := r.MembersOf(900); !slices.Equal(got, []uint32{92}) {
		t.Fatalf("MembersOf after a new add = %v, want [92] (no member of the deleted patch)", got)
	}
	clk.advance(patchMinTTL + time.Second)
	if r.MembersOf(900) != nil {
		t.Fatal("the new patch kept the deleted one's 4-minute repeat interval")
	}
}

// A patch announced with no members (a Harris regroup) expires the same way.
func TestPatchRegistryExpiresAMemberlessPatch(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	r.Apply(PatchGroup{SuperGroup: 40, Vendor: "harris"})
	if len(r.Active()) != 1 {
		t.Fatal("memberless patch not listed")
	}
	clk.advance(patchMinTTL + time.Second)
	if a := r.Active(); len(a) != 0 {
		t.Fatalf("memberless patch still listed after its adds stopped: %+v", a)
	}
}

// Through the engine: once the adds stop, a grant on the old supergroup is no
// longer attributed to its members (and so no longer passes the scan-list
// gate on them).
func TestEngineStopsAttributingAnExpiredPatch(t *testing.T) {
	clk := newPatchClock()
	bus := events.NewBus(32)
	defer bus.Close()
	pool, _ := mkPool(1)
	e, err := NewEngine(EngineOptions{Bus: bus, VoicePool: pool, Talkgroups: NewTalkgroupDB(), CallTimeout: time.Hour, Now: clk.now})
	if err != nil {
		t.Fatal(err)
	}
	e.SetScanMode(ScanModeList)
	e.talkgroups.Add(&TalkGroup{ID: 3202, AlphaTag: "SUPER", Scan: false})
	e.talkgroups.Add(&TalkGroup{ID: 201, AlphaTag: "MEMBER", Scan: true})
	e.handlePatch(Patch{System: "S", Protocol: "p25", SuperGroup: 3202, Members: []uint32{201}, Vendor: "motorola", Add: true})

	clk.advance(patchMinTTL + time.Second)
	sub := bus.Subscribe()
	defer sub.Close()
	e.HandleGrant(Grant{System: "S", Protocol: "p25", GroupID: 3202, FrequencyHz: 851_000_000})
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind == events.KindCallStart {
				t.Fatalf("a grant on an expired patch's supergroup started a call: %+v", ev.Payload)
			}
		case <-deadline:
			if len(e.Patches()) != 0 {
				t.Errorf("Patches() = %+v, want none", e.Patches())
			}
			return
		}
	}
}

// An add naming no members does not bring back (or expire a second time) a
// patch whose members have all expired.
func TestPatchRegistryEmptyAddDoesNotReviveExpiredMembers(t *testing.T) {
	clk := newPatchClock()
	r := NewPatchRegistryClock(clk.now)
	expiries := 0
	r.OnExpire = func(PatchExpiry) { expiries++ }
	r.Apply(motAdd(600, 61))
	clk.advance(patchMinTTL + time.Second)
	if r.MembersOf(600) != nil {
		t.Fatal("patch did not expire")
	}
	r.Apply(motAdd(600))
	if got := r.MembersOf(600); got != nil {
		t.Fatalf("MembersOf after an empty add = %v, want nil", got)
	}
	if a := r.Active(); len(a) != 0 {
		t.Fatalf("Active after an empty add = %+v, want none", a)
	}
	if expiries != 1 {
		t.Errorf("expired %d times, want once", expiries)
	}
}
