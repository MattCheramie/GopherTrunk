package composer

import (
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"
)

// corrTestCC is a 770 MHz control channel, the band of issue #1438, where
// 4.4 ppm is 3.4 kHz.
const corrTestCC = 770_106_250

func hzAt(freqHz uint32, ppm float64) float64 { return float64(freqHz) * ppm * 1e-6 }

// settled is a symbol timing reading long and tight enough to judge by.
func settled(ppm float64) *ControlSymbolTiming {
	return &ControlSymbolTiming{PPM: ppm, SpanSeconds: 30, ErrPPM: 0.3}
}

func newCorrUnderTest() (*ClockCorrection, *syncBuffer) {
	logs := &syncBuffer{}
	return NewClockCorrection(slog.New(slog.NewTextHandler(logs, nil))), logs
}

// A control channel's carrier offset moves the voice taps only when its
// symbol rate is off by the same ppm: that is what an SDR's one reference
// does and what a control channel typed off its frequency does not. Every
// reading short of that leaves the taps on their nominal frequencies.
func TestClockCorrectionNeedsBothWitnesses(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name   string
		ppm    float64
		sym    *ControlSymbolTiming
		wantOn bool
	}{
		{"no symbol timing (a receiver that does not measure it)", 4.4, nil, false},
		{"symbol timing over too short a stretch", 4.4, &ControlSymbolTiming{PPM: 4.4, SpanSeconds: 5, ErrPPM: 0.3}, false},
		{"symbol timing too loose to judge 4.4 ppm by", 4.4, &ControlSymbolTiming{PPM: 4.4, SpanSeconds: 30, ErrPPM: 3}, false},
		{"symbol rate on the nominal one: the frequency is wrong, not the clock", 4.4, settled(0.1), false},
		{"symbol rate off by something else", 9, settled(4.5), false},
		{"carrier too close to zero to tell the two apart", 2, settled(2), false},
		{"more than any crystal is off", 80, settled(80), false},
		{"carrier and symbol rate off together", 4.4, settled(4.2), true},
		{"the same, the other way", -7.5, settled(-7.1), true},
	} {
		c, logs := newCorrUnderTest()
		c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, tc.ppm), tc.sym, now)
		got, on := c.PPM("AIRSPY-1")
		if on != tc.wantOn {
			t.Errorf("%s: established = %v, want %v", tc.name, on, tc.wantOn)
			continue
		}
		said := strings.Contains(logs.String(), "its voice taps now follow")
		if said != tc.wantOn {
			t.Errorf("%s: the line that says the taps moved was logged = %v, want %v", tc.name, said, tc.wantOn)
		}
		if on && math.Abs(got-tc.ppm) > 1e-6 {
			t.Errorf("%s: estimate %.3f ppm, want the carrier's %.3f", tc.name, got, tc.ppm)
		}
	}
}

// Once established the estimate follows its control channel, including back
// toward zero (an SDR warming up), where the verdict alone could no longer
// tell a clock error from a wrong frequency. Readings with no usable symbol
// timing leave it where it is.
func TestClockCorrectionFollowsItsControlChannel(t *testing.T) {
	c, logs := newCorrUnderTest()
	now := time.Unix(1_800_000_000, 0)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 6), settled(6), now)

	// One reading that sits elsewhere moves nothing (the carrier estimate
	// can jump for a block or two while the carrier stays put); the second
	// reading that agrees with it does.
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 9), settled(8), now)
	if got, _ := c.PPM("AIRSPY-1"); got != 6 {
		t.Fatalf("one reading of 9 ppm moved the estimate from 6 to %.3f", got)
	}
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 6), settled(6), now)
	if got, _ := c.PPM("AIRSPY-1"); got != 6 {
		t.Fatalf("the estimate is %.3f after the carrier estimate came back to 6", got)
	}
	for _, ppm := range []float64{5, 5} {
		now = now.Add(5 * time.Second)
		c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, ppm), settled(ppm), now)
	}
	if got, _ := c.PPM("AIRSPY-1"); math.Abs(got-5) > 1e-6 {
		t.Fatalf("after two readings of 5 ppm the estimate is %.3f, want 5", got)
	}
	// An SDR warming up: the error walks down, and the estimate with it,
	// one reading behind.
	for _, ppm := range []float64{4, 3, 2, 1.2, 1, 1} {
		now = now.Add(5 * time.Second)
		c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, ppm), settled(ppm), now)
	}
	got, on := c.PPM("AIRSPY-1")
	if !on || math.Abs(got-1) > 1e-6 {
		t.Fatalf("after the SDR drifted from 6 to 1 ppm the estimate is %.3f (established %v), want 1 and still established", got, on)
	}
	if !strings.Contains(logs.String(), "clock error has moved") {
		t.Errorf("no line said the estimate moved:\n%s", logs.String())
	}

	// The control channel stops decoding, or its symbol timing is being
	// measured afresh: nothing to go by, so the estimate is held.
	for _, sym := range []*ControlSymbolTiming{nil, {PPM: 9, SpanSeconds: 2, ErrPPM: 0.2}, {PPM: 9, SpanSeconds: 30, ErrPPM: 6}} {
		now = now.Add(5 * time.Second)
		c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 9), sym, now)
	}
	if after, on := c.PPM("AIRSPY-1"); !on || after != got {
		t.Errorf("readings with no usable symbol timing moved the estimate from %.3f to %.3f (established %v)", got, after, on)
	}
}

// Usable symbol timing that contradicts the carrier takes the correction
// away: whatever moved the carrier, it is not this SDR's clock. It takes two
// readings in a row, because one can be the carrier estimate jumping for a
// block while the carrier stays put.
func TestClockCorrectionReleasesWhenSymbolTimingDisagrees(t *testing.T) {
	c, logs := newCorrUnderTest()
	now := time.Unix(1_800_000_000, 0)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4), settled(4.4), now)
	if _, on := c.PPM("AIRSPY-1"); !on {
		t.Fatal("not established")
	}
	// One reading 6 kHz away with the symbol timing where it was (a carrier
	// estimate that jumped), then back: nothing changes.
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4)+6000, settled(4.4), now)
	if ppm, on := c.PPM("AIRSPY-1"); !on || ppm != 4.4 {
		t.Fatalf("one contradicting reading left the estimate at %.2f (established %v), want 4.4 held", ppm, on)
	}
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4), settled(4.4), now)
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4), settled(0.2), now)
	if _, on := c.PPM("AIRSPY-1"); !on {
		t.Fatal("dropped on the first contradicting reading after an agreeing one")
	}
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4), settled(0.2), now)
	if ppm, on := c.PPM("AIRSPY-1"); on {
		t.Fatalf("still correcting by %.2f ppm after the symbol rate twice read 0.2 ppm against a 4.4 ppm carrier", ppm)
	}
	if !strings.Contains(logs.String(), "back on their nominal frequencies") {
		t.Errorf("no line said the taps went back:\n%s", logs.String())
	}
	// And it can be established again by the next reading that qualifies.
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 4.4), settled(4.3), now)
	if _, on := c.PPM("AIRSPY-1"); !on {
		t.Error("not established again by a reading with both witnesses")
	}
}

// Two control channels on one SDR (control_hunts, or two fixed channels)
// each carry their own small frequency error. The estimate follows the one
// it came from while that one reports, and moves to another only once the
// first has been quiet for clockCorrSourceStale.
func TestClockCorrectionKeepsToOneControlChannel(t *testing.T) {
	const ccA, ccB = corrTestCC, 773_031_250
	c, _ := newCorrUnderTest()
	now := time.Unix(1_800_000_000, 0)
	c.NoteControl("AIRSPY-1", ccA, hzAt(ccA, 5), settled(5), now)

	// B reads something else, and then something that is no clock error at
	// all, while A is fresh: neither is its turn.
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", ccB, hzAt(ccB, 8), settled(8), now)
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", ccB, hzAt(ccB, 8), settled(0), now)
	if got, on := c.PPM("AIRSPY-1"); !on || got != 5 {
		t.Fatalf("estimate %.3f (established %v) after another control channel's readings, want A's 5", got, on)
	}

	// A goes quiet (its hunt moved on). B's next reading is taken whole.
	now = now.Add(clockCorrSourceStale + time.Second)
	c.NoteControl("AIRSPY-1", ccB, hzAt(ccB, 8), settled(8), now)
	if got, on := c.PPM("AIRSPY-1"); !on || math.Abs(got-8) > 1e-6 {
		t.Fatalf("estimate %.3f (established %v) once A had been quiet for over %v, want B's 8", got, on, clockCorrSourceStale)
	}
	// Now A is the other one.
	now = now.Add(5 * time.Second)
	c.NoteControl("AIRSPY-1", ccA, hzAt(ccA, 5), settled(5), now)
	if got, _ := c.PPM("AIRSPY-1"); math.Abs(got-8) > 1e-6 {
		t.Errorf("estimate %.3f after A came back while B was fresh, want B's 8", got)
	}
}

// One SDR's clock says nothing about another's.
func TestClockCorrectionIsPerSDR(t *testing.T) {
	c, _ := newCorrUnderTest()
	now := time.Unix(1_800_000_000, 0)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 5), settled(5), now)
	if ppm, on := c.PPM("AIRSPY-2"); on {
		t.Errorf("AIRSPY-2 corrects by %.2f ppm from AIRSPY-1's control channel", ppm)
	}
	if _, on := c.PPM(""); on {
		t.Error("an SDR with no serial has an estimate")
	}
}

// sdr.clock_correction: false forgets what was established and establishes
// nothing; switching it back on starts from the next reading. A nil tracker
// (a build that wires none) behaves as one switched off.
func TestClockCorrectionSwitchedOff(t *testing.T) {
	c, _ := newCorrUnderTest()
	now := time.Unix(1_800_000_000, 0)
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 5), settled(5), now)
	c.SetEnabled(false)
	if ppm, on := c.PPM("AIRSPY-1"); on {
		t.Fatalf("switched off, still correcting by %.2f ppm", ppm)
	}
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 5), settled(5), now.Add(5*time.Second))
	if _, on := c.PPM("AIRSPY-1"); on {
		t.Fatal("switched off, a reading established a correction")
	}
	c.SetEnabled(true)
	if _, on := c.PPM("AIRSPY-1"); on {
		t.Fatal("switched back on, the old estimate came back without a reading")
	}
	c.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 5), settled(5), now.Add(10*time.Second))
	if _, on := c.PPM("AIRSPY-1"); !on {
		t.Fatal("switched back on, a reading with both witnesses established nothing")
	}

	var none *ClockCorrection
	none.SetEnabled(true)
	none.NoteControl("AIRSPY-1", corrTestCC, hzAt(corrTestCC, 5), settled(5), now)
	if _, on := none.PPM("AIRSPY-1"); on {
		t.Error("a nil tracker has an estimate")
	}
}
