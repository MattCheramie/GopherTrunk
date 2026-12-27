package trunking

import (
	"sync"
	"testing"
	"time"
)

type fakeVoiceTuner struct {
	mu     sync.Mutex
	freqs  []uint32
	failOn uint32
}

func (f *fakeVoiceTuner) SetCenterFreq(hz uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freqs = append(f.freqs, hz)
	if f.failOn != 0 && hz == f.failOn {
		return tuneError("forced failure")
	}
	return nil
}

// tuned returns a copy of the recorded center-frequency calls. Tests must
// use this rather than reading the field directly to stay race-free.
func (f *fakeVoiceTuner) tuned() []uint32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint32(nil), f.freqs...)
}

type tuneError string

func (e tuneError) Error() string { return string(e) }

func mkPool(n int) (*VoicePool, []*fakeVoiceTuner) {
	tuners := make([]*fakeVoiceTuner, n)
	devs := make([]*VoiceDevice, n)
	for i := 0; i < n; i++ {
		t := &fakeVoiceTuner{}
		tuners[i] = t
		devs[i] = &VoiceDevice{Tuner: t, Serial: serial(i)}
	}
	return NewVoicePool(devs), tuners
}

func serial(i int) string {
	return string(rune('A'+i)) + "-voice"
}

func TestPoolFindFreeAndBind(t *testing.T) {
	p, _ := mkPool(2)
	now := time.Now()
	if free := p.FindFree(); free == nil || free.Serial != "A-voice" {
		t.Fatalf("FindFree = %+v", free)
	}
	d := p.FindFree()
	ac, err := p.Bind(d, Grant{FrequencyHz: 851_000_000}, nil, now)
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if ac.Device != d {
		t.Errorf("ac.Device != d")
	}
	if free := p.FindFree(); free == nil || free.Serial != "B-voice" {
		t.Fatalf("after binding A, FindFree should return B; got %+v", free)
	}
}

func TestPoolBindFailsWhenBusy(t *testing.T) {
	p, _ := mkPool(1)
	d := p.FindFree()
	if _, err := p.Bind(d, Grant{FrequencyHz: 1}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Bind(d, Grant{FrequencyHz: 2}, nil, time.Now()); err == nil {
		t.Error("expected busy error on second Bind")
	}
}

func TestPoolBindRetunesDevice(t *testing.T) {
	p, tuners := mkPool(1)
	d := p.FindFree()
	const freq = 853_000_000
	if _, err := p.Bind(d, Grant{FrequencyHz: freq}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := tuners[0].tuned(); len(got) != 1 || got[0] != freq {
		t.Errorf("tune sequence = %v, want [%d]", got, freq)
	}
}

func TestPoolBindAssignsUniqueCallIDRetunePreserves(t *testing.T) {
	p, _ := mkPool(2)
	a := p.Devices()[0]
	b := p.Devices()[1]
	ac1, err := p.Bind(a, Grant{FrequencyHz: 1}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ac2, err := p.Bind(b, Grant{FrequencyHz: 2}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ac1.Grant.CallID == 0 || ac2.Grant.CallID == 0 {
		t.Fatalf("Bind must assign a non-zero CallID: %d, %d", ac1.Grant.CallID, ac2.Grant.CallID)
	}
	if ac1.Grant.CallID == ac2.Grant.CallID {
		t.Errorf("two binds shared CallID %d; must be unique", ac1.Grant.CallID)
	}
	// A handoff (Retune) continues the same call: the new grant carries no
	// CallID, but the call's identity must be preserved.
	want := ac1.Grant.CallID
	if err := p.Retune(a.Serial, Grant{FrequencyHz: 3}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ac1.Grant.CallID != want {
		t.Errorf("Retune changed CallID to %d, want preserved %d", ac1.Grant.CallID, want)
	}
}

func TestPoolReleaseReturnsActiveCall(t *testing.T) {
	p, _ := mkPool(1)
	d := p.FindFree()
	p.Bind(d, Grant{FrequencyHz: 1}, nil, time.Now())
	if ac := p.Release(d.Serial); ac == nil {
		t.Error("Release should return the freed ActiveCall")
	}
	if ac := p.Release(d.Serial); ac != nil {
		t.Error("second Release should return nil")
	}
	if free := p.FindFree(); free == nil {
		t.Error("after Release, device should be free again")
	}
}

// constrainedTuner implements FrequencyChecker by rejecting any
// frequency outside [lo, hi]. Used to verify FindFreeForFrequency
// skips it when an out-of-range grant arrives.
type constrainedTuner struct {
	lo, hi uint32
	freqs  []uint32
}

func (c *constrainedTuner) SetCenterFreq(hz uint32) error {
	c.freqs = append(c.freqs, hz)
	return nil
}

func (c *constrainedTuner) CanTune(hz uint32) bool {
	return hz >= c.lo && hz <= c.hi
}

func TestFindFreeForFrequencySkipsConstrainedTuner(t *testing.T) {
	// Two devices: one constrained (only serves 851 MHz band), one
	// universal (physical SDR — no FrequencyChecker). For a 900 MHz
	// grant, FindFreeForFrequency must return the universal one.
	constrained := &constrainedTuner{lo: 851_000_000, hi: 852_000_000}
	universal := &fakeVoiceTuner{}
	p := NewVoicePool([]*VoiceDevice{
		{Tuner: constrained, Serial: "wb-tap"},
		{Tuner: universal, Serial: "phys"},
	})
	got := p.FindFreeForFrequency(900_000_000)
	if got == nil || got.Serial != "phys" {
		t.Errorf("FindFreeForFrequency(900 MHz) = %+v, want phys", got)
	}
	// In-range grant takes the first free device (constrained,
	// because it's listed first).
	got = p.FindFreeForFrequency(851_500_000)
	if got == nil || got.Serial != "wb-tap" {
		t.Errorf("FindFreeForFrequency(851.5 MHz) = %+v, want wb-tap", got)
	}
}

func TestFindFreeForFrequencyReturnsNilWhenAllReject(t *testing.T) {
	constrained := &constrainedTuner{lo: 851_000_000, hi: 852_000_000}
	p := NewVoicePool([]*VoiceDevice{{Tuner: constrained, Serial: "wb-tap"}})
	if got := p.FindFreeForFrequency(900_000_000); got != nil {
		t.Errorf("FindFreeForFrequency on lone out-of-range tuner = %+v, want nil", got)
	}
}

func TestLowestPriorityActiveSelectsLeastImportant(t *testing.T) {
	p, _ := mkPool(3)
	for i, prio := range []int{2, 7, 5} {
		d := p.Devices()[i]
		_, _ = p.Bind(d, Grant{FrequencyHz: uint32(100 + i)}, &TalkGroup{Priority: prio}, time.Now())
	}
	got := p.LowestPriorityActive()
	if got == nil || got.Talkgroup.Priority != 7 {
		t.Errorf("LowestPriorityActive = %+v, want talkgroup priority=7", got)
	}
}

func TestTouchUpdatesLastHeard(t *testing.T) {
	p, _ := mkPool(1)
	d := p.FindFree()
	start := time.Unix(1000, 0)
	p.Bind(d, Grant{FrequencyHz: 1}, nil, start)
	later := start.Add(5 * time.Second)
	p.Touch(d.Serial, later)
	for _, ac := range p.Active() {
		if !ac.LastHeardAt.Equal(later) {
			t.Errorf("LastHeardAt = %v, want %v", ac.LastHeardAt, later)
		}
	}
}

func TestBindFailsWhenTuneFails(t *testing.T) {
	p, tuners := mkPool(1)
	tuners[0].failOn = 999_999_999
	d := p.FindFree()
	_, err := p.Bind(d, Grant{FrequencyHz: 999_999_999}, nil, time.Now())
	if err == nil {
		t.Fatal("expected tune failure to propagate")
	}
	if free := p.FindFree(); free == nil {
		t.Error("device should remain free after tune failure")
	}
}

// TestBindReacquiresOnTuneFailure pins the issue-#345 voice-side
// recovery: a stale Tuner handle (USB disconnected while the device
// was idle between calls) fails SetCenterFreq; the pool's reacquire
// callback supplies a fresh handle and Bind retries once. Without
// the reacquire path, the call would drop with the original error.
func TestBindReacquiresOnTuneFailure(t *testing.T) {
	p, tuners := mkPool(1)
	tuners[0].failOn = 851_000_000 // first SetCenterFreq blows up
	d := p.FindFree()

	// Fresh handle the reacquire callback hands back — its failOn is
	// zero so the retry succeeds.
	fresh := &fakeVoiceTuner{}
	var reacquireCalls int
	p.SetReacquire(func(serial string) (Tuner, error) {
		reacquireCalls++
		if serial != d.Serial {
			t.Errorf("reacquire serial = %q, want %q", serial, d.Serial)
		}
		return fresh, nil
	})

	ac, err := p.Bind(d, Grant{FrequencyHz: 851_000_000}, nil, time.Now())
	if err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if ac == nil {
		t.Fatal("Bind returned nil ActiveCall on success")
	}
	if reacquireCalls != 1 {
		t.Errorf("reacquire called %d times, want 1", reacquireCalls)
	}
	if d.Tuner != fresh {
		t.Error("VoiceDevice.Tuner was not swapped to fresh handle")
	}
	if got := fresh.tuned(); len(got) != 1 || got[0] != 851_000_000 {
		t.Errorf("fresh tuner saw %v, want [851000000]", got)
	}
}

// TestBindReacquireSurfaceFailureWhenReacquireFails: if the SDR pool
// can't re-open the device (still missing from USB), Bind returns
// the original tune error joined with the reacquire error so the
// caller gets the full story.
func TestBindReacquireSurfaceFailureWhenReacquireFails(t *testing.T) {
	p, tuners := mkPool(1)
	tuners[0].failOn = 851_000_000
	d := p.FindFree()
	p.SetReacquire(func(serial string) (Tuner, error) {
		return nil, tuneError("device still gone")
	})
	_, err := p.Bind(d, Grant{FrequencyHz: 851_000_000}, nil, time.Now())
	if err == nil {
		t.Fatal("expected error when reacquire fails")
	}
	msg := err.Error()
	if !contains(msg, "forced failure") || !contains(msg, "device still gone") {
		t.Errorf("error %q must surface both original tune error and reacquire failure", msg)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestFindFreeForFrequencyForSystemPrefersParentSerial(t *testing.T) {
	p := NewVoicePool([]*VoiceDevice{
		{Tuner: &fakeVoiceTuner{}, Serial: "a-tap", ParentSerial: "sdr-a"},
		{Tuner: &fakeVoiceTuner{}, Serial: "b-tap", ParentSerial: "sdr-b"},
	})
	p.SetSystemAffinity(map[string]string{"Beta": "sdr-b"})

	got := p.FindFreeForFrequencyForSystem(851_000_000, "Beta")
	if got == nil || got.Serial != "b-tap" {
		t.Fatalf("Beta allocation = %+v, want b-tap (parent sdr-b)", got)
	}
	// An unmapped system, and the legacy helper with no system, keep first-fit.
	if got := p.FindFreeForFrequencyForSystem(851_000_000, "Alpha"); got == nil || got.Serial != "a-tap" {
		t.Errorf("Alpha allocation = %+v, want a-tap (first-fit)", got)
	}
	if got := p.FindFreeForFrequency(851_000_000); got == nil || got.Serial != "a-tap" {
		t.Errorf("legacy FindFreeForFrequency = %+v, want a-tap", got)
	}

	// Clearing the preference restores plain first-fit for the mapped system.
	p.SetSystemAffinity(nil)
	if got := p.FindFreeForFrequencyForSystem(851_000_000, "Beta"); got == nil || got.Serial != "a-tap" {
		t.Errorf("after clearing affinity Beta = %+v, want a-tap", got)
	}
}

func TestFindFreeForFrequencyForSystemFallsBackWhenPreferredUnavailable(t *testing.T) {
	preferred := &constrainedTuner{lo: 851_000_000, hi: 852_000_000}
	p := NewVoicePool([]*VoiceDevice{
		{Tuner: &fakeVoiceTuner{}, Serial: "fallback", ParentSerial: "sdr-a"},
		{Tuner: preferred, Serial: "preferred", ParentSerial: "sdr-b"},
	})
	p.SetSystemAffinity(map[string]string{"Beta": "sdr-b"})

	// In range: preferred parent wins even though it is second in pool order.
	if got := p.FindFreeForFrequencyForSystem(851_500_000, "Beta"); got == nil || got.Serial != "preferred" {
		t.Fatalf("in-band Beta = %+v, want preferred", got)
	}
	// Out of the preferred tap's IQ window: fall back to the first capable
	// device instead of dropping the grant.
	if got := p.FindFreeForFrequencyForSystem(900_000_000, "Beta"); got == nil || got.Serial != "fallback" {
		t.Errorf("out-of-window Beta = %+v, want fallback", got)
	}
	// Preferred busy: fall back to the free device in pool order.
	if _, err := p.Bind(p.Devices()[1], Grant{FrequencyHz: 851_500_000}, nil, time.Now()); err != nil {
		t.Fatalf("bind preferred: %v", err)
	}
	if got := p.FindFreeForFrequencyForSystem(851_500_000, "Beta"); got == nil || got.Serial != "fallback" {
		t.Errorf("preferred busy Beta = %+v, want fallback", got)
	}
	// All applicable devices busy: still nil.
	if _, err := p.Bind(p.Devices()[0], Grant{FrequencyHz: 851_500_000}, nil, time.Now()); err != nil {
		t.Fatalf("bind fallback: %v", err)
	}
	if got := p.FindFreeForFrequencyForSystem(851_500_000, "Beta"); got != nil {
		t.Errorf("all busy Beta = %+v, want nil", got)
	}
}

// TestFindFreeForFrequencyForSystemKeepsPhysicalVoiceSDRFirst: the system
// preference only chooses between wideband SDRs (#1602). A free role: voice
// SDR, which the daemon lists ahead of every wideband tap, still takes the
// grant; once it is busy the grant goes to the tap on the system's own
// wideband SDR, not the first-listed tap.
func TestFindFreeForFrequencyForSystemKeepsPhysicalVoiceSDRFirst(t *testing.T) {
	p := NewVoicePool([]*VoiceDevice{
		{Tuner: &fakeVoiceTuner{}, Serial: "voice-sdr"},
		{Tuner: &fakeVoiceTuner{}, Serial: "a-tap", ParentSerial: "sdr-a"},
		{Tuner: &fakeVoiceTuner{}, Serial: "b-tap", ParentSerial: "sdr-b"},
	})
	p.SetSystemAffinity(map[string]string{"Beta": "sdr-b"})

	if got := p.FindFreeForFrequencyForSystem(851_000_000, "Beta"); got == nil || got.Serial != "voice-sdr" {
		t.Fatalf("Beta with the voice SDR free = %+v, want voice-sdr", got)
	}
	if _, err := p.Bind(p.Devices()[0], Grant{FrequencyHz: 851_000_000}, nil, time.Now()); err != nil {
		t.Fatalf("bind voice-sdr: %v", err)
	}
	if got := p.FindFreeForFrequencyForSystem(851_000_000, "Beta"); got == nil || got.Serial != "b-tap" {
		t.Fatalf("Beta with the voice SDR busy = %+v, want b-tap", got)
	}
}
