package receiver

import "math"

// Sync-burst carrier stepping.
//
// The AFC's per-block estimate (afc.go) is coarse + fine, and the fine stage is
// unambiguous only within ±f_sym/8. When the smoothed estimate sits k whole
// f_sym/4 buckets (k × 4500 Hz) off the carrier, every differential symbol is
// turned by k × 90°. The control channel decodes the BSCH under all four
// rotations and finds it at rotation k, but decodes SCH at rotation 0 only, so
// the channel looks locked while every SCH block fails: the 19 Aug "locked but
// deaf" state. A CRC-valid sync burst at a non-zero rotation is therefore exact
// evidence of the bucket error, and it is the only evidence this file acts on.
//
// Mapping (pinned from the demodulator's physics by
// TestSyncRotationFollowsAFCBucketError): an estimate one bucket HIGH
// derotates the carrier one bucket too far, the differentials come out turned
// −90°, and the BSCH decodes at rotation 1; one bucket LOW gives rotation 3;
// two buckets either way give rotation 2.

// syncStepConfirmBursts is how many CRC-valid sync bursts, all starting after
// the last step's fence and all at the same non-zero rotation, must agree
// before the AFC is stepped. A random 60-dibit block passes the BSCH CRC and
// the SYNC PDU parse with probability ~6.5e-5, most of those at a non-zero
// rotation; one such false candidate must not move the AFC on a healthy
// channel, and a real rotation-0 burst between two candidates resets the run.
const syncStepConfirmBursts = 2

// syncStepMultiframeDibits is one TETRA multiframe (18 frames × 4 slots × 255
// dibits, ~1.02 s). A cell may send as few as one sync burst per multiframe.
const syncStepMultiframeDibits = 18 * 4 * 255

// syncStepMaxGapDibits bounds the spacing of two agreeing bursts: a run whose
// previous burst is older than this restarts, so a stale candidate cannot pair
// with an unrelated one minutes later. Three multiframes leaves room for one
// missed sync burst on a one-SB-per-multiframe cell.
const syncStepMaxGapDibits = 3 * syncStepMultiframeDibits

// syncStepProofDibits is how long a rotation-0 sync burst (or a step) keeps
// the AFC's bucket marked proven (carrierAFC.bucketProven). Three multiframes,
// for the same reason as syncStepMaxGapDibits.
const syncStepProofDibits = 3 * syncStepMultiframeDibits

// syncStepDupDibits: two reports whose burst starts lie closer than half a
// timeslot are the same sync burst (the correlator can hit it at neighboring
// indices); only the first counts.
const syncStepDupDibits = 128

// syncStepFenceMarginDibits covers the symbols already past the AFC but still
// inside the timing loop, the equalizer's delay line and the differential
// decoder when a step lands.
const syncStepFenceMarginDibits = 64

// syncStepper turns CRC-valid sync-burst rotations into whole-bucket AFC
// steps. It works in the receiver's absolute dibit numbering, so it is reset
// with the receiver (Reset restarts that numbering at 0).
type syncStepper struct {
	// fence is the first dibit the current carrier estimate can have shaped
	// (set by a step). A burst starting before it was demodulated with the
	// previous estimate and is ignored, or the bursts already in flight when
	// a step lands would trigger a second one.
	fence int

	lastStart int // start of the last counted burst (duplicate filter)
	haveLast  bool

	runRot  uint8 // rotation of the current agreeing run (non-zero)
	runN    int   // bursts in that run
	runLast int   // start of the run's last burst

	// proofUntil is the dibit index up to which the AFC's bucket counts as
	// proven: extended by each rotation-0 burst and by a step, cleared by a
	// post-fence burst at a non-zero rotation.
	proofUntil int
}

func (s *syncStepper) reset() { *s = syncStepper{} }

// observe folds one CRC-valid sync burst in. It returns the rotation of a run
// that just reached syncStepConfirmBursts (0 when no step is due).
func (s *syncStepper) observe(rot uint8, start int) uint8 {
	rot &= 3
	if start < s.fence {
		return 0
	}
	if s.haveLast && absInt(start-s.lastStart) < syncStepDupDibits {
		return 0
	}
	s.lastStart, s.haveLast = start, true
	if rot == 0 {
		s.runN = 0
		if end := start + syncStepProofDibits; end > s.proofUntil {
			s.proofUntil = end
		}
		return 0
	}
	s.proofUntil = 0
	if s.runN > 0 && rot == s.runRot && start-s.runLast <= syncStepMaxGapDibits {
		s.runN++
	} else {
		s.runRot, s.runN = rot, 1
	}
	s.runLast = start
	if s.runN < syncStepConfirmBursts {
		return 0
	}
	s.runN = 0
	return rot
}

// stepped records a step whose fence is fence: the run restarts behind it and
// the new bucket counts as proven (the agreeing bursts proved it).
func (s *syncStepper) stepped(fence int) {
	s.fence = fence
	s.runN = 0
	s.haveLast = false
	s.proofUntil = fence + syncStepProofDibits
}

// reprimed records that the AFC re-primed its estimate on its own (the
// clustered-reject escape in carrierAFC.track), fence being the first dibit
// the new estimate can have shaped. The sync bursts that start before it were
// demodulated with the previous estimate: counting them would step an
// estimate the re-prime has already corrected, a second correction for one
// error (measured on the real-air capture: a fresh track seeded one bucket off
// was re-primed onto the carrier and then stepped a bucket past it by two
// bursts from before the re-prime). The run restarts behind the fence, and
// the proof is withdrawn: it was given for the previous estimate.
func (s *syncStepper) reprimed(fence int) {
	s.fence = fence
	s.runN = 0
	s.haveLast = false
	s.proofUntil = 0
}

// proven reports whether the bucket is proven at dibit index at.
func (s *syncStepper) proven(at int) bool { return at < s.proofUntil }

// bucketsForRotation returns the whole-bucket step k (estimate += k × f_sym/4)
// that undoes a BSCH decoded at rotation rot. Rotation 2 is ±2 buckets alike
// (±9000 Hz give the same 180° turn); the step goes whichever way leaves the
// smaller estimate, offsetHz being the current one.
func bucketsForRotation(rot uint8, offsetHz float64) int {
	switch rot & 3 {
	case 1:
		return -1
	case 3:
		return 1
	case 2:
		if offsetHz > 0 {
			return -2
		}
		return 2
	}
	return 0
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// CarrierStep describes one sync-burst AFC step, for the caller's log line.
type CarrierStep struct {
	Rotation uint8   // rotation the agreeing sync bursts decoded at
	Buckets  int     // whole f_sym/4 buckets the estimate moved (signed)
	FromHz   float64 // carrier estimate before the step
	ToHz     float64 // carrier estimate after the step
	Steps    int     // steps taken by this receiver so far, this one included
}

// StepLogMessage is the message both control-channel owners log a step under.
const StepLogMessage = "tetra AFC stepped out of a wrong alias bucket (sync bursts decoded at a non-zero rotation)"

// LogAttrs returns the step as slog key/value pairs, carrier figures rounded
// to the hertz.
func (s CarrierStep) LogAttrs() []any {
	return []any{
		"rotation", s.Rotation,
		"step_hz", float64(s.Buckets) * BucketHz,
		"from_hz", math.Round(s.FromHz),
		"to_hz", math.Round(s.ToHz),
		"afc_bucket_steps", s.Steps,
	}
}

// BucketHz is one AFC alias bucket, f_sym/4.
const BucketHz = SymbolRate / 4

// ObserveSyncBurst feeds the AFC the evidence of one CRC-valid TETRA sync
// burst: the differential rotation its BSCH decoded under and the absolute
// dibit index at which the burst starts (wire it to
// tetra.Options.SyncRotationSink). Rotation-0 bursts mark the AFC's alias
// bucket proven for syncStepProofDibits; syncStepConfirmBursts agreeing
// bursts at a non-zero rotation, all starting after the previous step's
// fence, step the estimate by the whole number of buckets that rotation
// names. It reports the step when one was taken. A no-op without the AFC.
//
// Must be called on the Process goroutine (from inside the DibitSink, as the
// control channel does): the fence is the end of the dibits being delivered.
func (r *Receiver) ObserveSyncBurst(rot uint8, burstStart int) (CarrierStep, bool) {
	if r.afc == nil {
		return CarrierStep{}, false
	}
	stepRot := r.step.observe(rot, burstStart)
	if stepRot == 0 {
		return CarrierStep{}, false
	}
	from := r.afc.OffsetHz(SymbolRate)
	k := bucketsForRotation(stepRot, from)
	if !r.afc.stepBuckets(k) {
		return CarrierStep{}, false
	}
	r.step.stepped(r.emitEnd + syncStepFenceMarginDibits)
	return CarrierStep{
		Rotation: stepRot,
		Buckets:  k,
		FromHz:   from,
		ToHz:     r.afc.OffsetHz(SymbolRate),
		Steps:    r.afc.bucketSteps,
	}, true
}

// CarrierBucketSteps reports how many whole-bucket AFC steps sync-burst
// evidence has taken on this receiver (cumulative across Reset). Zero without
// the AFC.
func (r *Receiver) CarrierBucketSteps() int {
	if r.afc == nil {
		return 0
	}
	return r.afc.bucketSteps
}
