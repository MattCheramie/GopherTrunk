package tetra

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// LockState is the payload of cc.locked / cc.lost events emitted by
// the TETRA TMO control-channel state machine.
type LockState struct {
	FrequencyHz  uint32
	MCC          uint16 // first MLE-SYSINFO MCC, when seen
	MNC          uint16 // first MLE-SYSINFO MNC, when seen
	LocationArea uint16
}

// LockedFrequencyHz / LockedNAC make LockState satisfy
// trunking.LockedPayload so the cchunt supervisor's state machine
// recognises TETRA lock events alongside the protocol-neutral P25 /
// DMR / NXDN payloads. TETRA doesn't have a P25-style NAC; the
// LocationArea is the closest per-cell identifier and gets plumbed
// into the NAC slot. Without these methods, the supervisor's
// type-assertion on cc.locked silently drops the event and
// /api/v1/scanner never surfaces state=locked.
func (s LockState) LockedFrequencyHz() uint32 { return s.FrequencyHz }
func (s LockState) LockedNAC() uint16         { return s.LocationArea }

// ControlChannel ingests TETRA Layer-3 PDUs from a single control
// channel, emits cc.locked the first time a valid MLE-SYSINFO (or
// any non-idle CMCE PDU) arrives on a freshly-tuned device, and
// republishes voice grants as events.KindGrant carrying a
// `trunking.Grant` payload with `Protocol = "tetra"`. Same shape as
// the other trunked-protocol control channels.
type ControlChannel struct {
	bus        *events.Bus
	log        *slog.Logger
	systemName string
	freqHz     uint32
	resolver   Resolver
	now        func() time.Time

	// fecObserver, when non-nil, receives the Viterbi/FEC correction
	// depth (the number of channel bits the §8.3.1 decode chain
	// corrected) each time a signalling burst is recovered CRC-clean.
	// It is the hook the metrics layer wires the
	// gophertrunk_tetra_viterbi_corrections histogram onto; nil ⇒ no
	// computation and zero overhead (the production default unless
	// metrics.detailed_fec is enabled).
	fecObserver func(channel string, corrections int)

	// trafficLMS mirrors Options.TrafficLMS: stamped onto every published
	// voice grant so the composer's traffic chain enables the
	// midamble-trained SnapshotLMS equalizer (tetra_traffic_lms, opt-in).
	trafficLMS bool

	// syncRotationSink mirrors Options.SyncRotationSink; nil ⇒ not called.
	syncRotationSink func(rot uint8, burstStart int)

	// proc is the cross-call dibit / sync state the Process
	// adapter uses (see process.go). Lazily constructed on the
	// first Process call.
	proc *processState

	// debug is set once in New when the logger is at debug level. It gates
	// the decode-health counter accumulation (bumpStat) so a production
	// (info-level) decode carries no counter overhead — same nil-guard
	// spirit as fecObserver above.
	debug bool
	// statsMu guards stats independently of mu: the counters are bumped
	// from the decode path (dispatchSlice / decodeSB / publishGrant), some
	// of which run outside mu or call methods that take mu, so a separate
	// lock avoids any re-entrancy. DrainStats reads and resets under it.
	statsMu sync.Mutex
	stats   Stats
	// bschOKTotal / bschFailTotal are always-on cumulative BSCH decode counters
	// (unlike stats, which is debug-gated and drained). They give a lightweight,
	// lock-free BSCH frame-error rate — the TETRA analogue of the P25 TSBK error
	// rate — for the live signal-quality indicator, without depending on the debug
	// logger being on. Two atomic adds per sync-burst candidate; never reset.
	bschOKTotal   atomic.Int64
	bschFailTotal atomic.Int64

	mu               sync.Mutex
	locked           bool
	last             LockState
	strictValidation bool
	channelCoding    ChannelCodingMode
	channelType      ChannelType
	colourCode       uint32
	colourLearned    bool
	// colourConfirmed marks the learned colour code as corroborated by more
	// than one BSCH (or set by the operator), after which it is authoritative
	// and a single mis-decoded sync burst can no longer change it. colourTally
	// counts how many BSCHs agreed on each candidate extended colour code until
	// one crosses colourConfirmThreshold. See LearnColourCode.
	colourConfirmed bool
	colourTally     map[uint32]int
	// pendingLock/pendingLockVotes gate an identity CHANGE on an already-locked
	// channel behind lockIdentityConfirmThreshold consecutive agreeing BSCH
	// decodes, exactly like the colour code's confirmation above: BSCH FEC can
	// mis-correct a marginal burst to a valid-but-wrong codeword, and a single
	// such burst used to rewrite MCC/MNC/LA wholesale, publish cc.locked and
	// push a bogus site identity (19 Aug field log: four one-burst flaps to
	// mcc=996/mnc=3941 and friends). See maybeLock.
	pendingLock      LockState
	pendingLockVotes int
	// sysLA is the cell's location area as broadcast in D-MLE-SYSINFO (the
	// real-air source — a BSCH carries MCC/MNC but no location area, and the
	// sync burst's BNCH almost never parses as a byte-aligned broadcast on air).
	// It is folded into the lock identity so the lock line, cc.locked / cc.lost
	// payloads and the topology snapshot carry the real LA instead of 0 (#1321).
	// pendingLA/pendingLAVotes confirm it over lockIdentityConfirmThreshold
	// consecutive agreeing SYSINFOs, like pendingLock: one CRC-passing but
	// mis-corrected block must not rewrite the site identity.
	sysLA          uint16
	sysLAKnown     bool
	pendingLA      uint16
	pendingLAVotes int
	// lossTimes holds the times of this cell's recent lock losses (within
	// lockFlapWindow) and flapWarnedAt when the "lock keeps dropping" WARN
	// last fired; see noteLossLocked.
	lossTimes    []time.Time
	flapWarnedAt time.Time
	// mainCarrier is the cell's own carrier number, learned from the
	// broadcast SYSINFO. With the tuned control-channel frequency it lets a
	// grant's carrier number resolve to Hz relative to this carrier, without a
	// configured band plan (see publishGrant).
	mainCarrier    uint16
	mainCarrierSet bool

	// sysInfo holds the cell's full SYSINFO frequency parameters (band, offset,
	// duplex spacing, reverse operation) once a SYSINFO broadcast is decoded.
	// With these the cell's carriers resolve to their *absolute* frequency
	// including the ±6.25/12.5 kHz offset field — a carrier a cell broadcasts as
	// 469.875 MHz actually sits at 469.88125 MHz. sysInfoSet gates the absolute
	// path; without it carrierFrequency falls back to 25 kHz spacing relative to
	// the tuned control frequency (see carrierFrequency).
	sysInfo    SysInfo
	sysInfoSet bool

	// sysInfoExt holds the cell's extended SYSINFO parameters (SCCH allocation,
	// power/access parameters, D-MLE-SYSINFO LA + subscriber class + BS service
	// details) once a full 124-bit SYSINFO block is decoded. Logged on change
	// (hyperframe counter excluded — it advances every cycle).
	sysInfoExt    SysInfoExt
	sysInfoExtSet bool
	// cckID is the last common cipher key identifier the cell broadcast in
	// SYSINFO (cckKnown once one has decoded). It is remembered across the
	// hyperframe-number broadcasts an encrypted cell interleaves with it, so
	// the change gate compares CCK id against CCK id (#1350).
	cckID    uint16
	cckKnown bool

	// individuals is the set of SSIs observed acting as a CMCE calling /
	// transmitting party (msg.PartySSI). A party is always an individual radio, so
	// this lets classifyParties recognise a grant addressed to a subscriber ISSI
	// (e.g. a D-CONNECT to the calling party, which carries no party field of its
	// own) and flag it Individual instead of surfacing it as a talkgroup. Bounded
	// by individualsCap; guarded by mu.
	individuals map[uint32]struct{}

	// callGroups maps a CMCE 14-bit call identifier to the group SSI (GSSI) the
	// call is addressed to, learned from D-SETUP/D-CONNECT. A D-RELEASE /
	// D-TX-GRANTED carries only the call identifier, so this resolves it back to
	// the talkgroup the engine keys active calls by. Lazily built; entries are
	// dropped on release. Guarded by mu.
	callGroups map[uint16]uint32

	// callSrc maps a CMCE 14-bit call identifier to the calling / transmitting
	// party ISSI (the source radio), learned from any PDU that carries a party
	// element (D-SETUP's calling party, D-TX-GRANTED's transmitting party). ETSI
	// aggressively compresses the traffic-channel and mid-call signalling: a
	// D-CONNECT, a follow-on grant, or a MAC-RESOURCE addressed only by call
	// identifier carries NO party field, so the source would otherwise be blank
	// after the setup burst (the individual-call "missing SRC" symptom). This is
	// the persistent CallIdentifier ↔ Source-ISSI binding that lets classifyParties
	// restore the caller across the whole call. Lazily built; dropped on release.
	// Guarded by mu.
	callSrc map[uint16]uint32

	// lastTalker records the last-logged transmitting party (src SSI) per group
	// (GSSI). D-TX-GRANTED is rebroadcast every few seconds for the same talker —
	// and keeps coming after GT's voice-follow drops on hangtime while the group
	// is still live on air — so the "tetra: call talker" debug line otherwise
	// repeats for an unchanged talker (the "hanging call talker" a field report
	// flagged). The KindCallTalker event still fires every time (the engine's
	// backfill is idempotent and its split-tx roll is guarded on a source change),
	// so this only dedups the LOG: a line is emitted when the talker changes, not
	// on every rebroadcast. Cleared for a group on release. Lazily built; mu.
	lastTalker map[uint32]uint32

	// grantSeen deduplicates the voice grants TETRA rebroadcasts on the control
	// channel every multiframe while a call is up. publishGrant fires one
	// KindGrant (and a debug line) per decoded grant PDU, so a single call emitted
	// ~3-4 grant events — the "CC spam" a field report flagged. An entry records
	// the last-published grant content for a given (group, carrier, timeslot); an
	// IDENTICAL re-publish within grantDedupWindow is suppressed, but a grant that
	// carries new information (a source SSI backfilled from a reassembled fragment,
	// an emergency flag, a changed frequency) still publishes. Entries are dropped
	// on the call's release and pruned by age. Lazily built; guarded by mu.
	grantSeen map[grantKey]grantSnapshot

	// neighbours accumulates the cells advertised by D-NWRK-BROADCAST (EN 300
	// 392-2 §18.4.1.4.1), keyed by the 5-bit cell identifier — the TETRA
	// analogue of the P25 adjacent-status list, surfaced through
	// TopologySnapshot into the systems report's "Neighbor sites". A cell is
	// surfaced only once the SAME content has been decoded twice
	// (neighboursPending): the PD+type gate is just 6 bits, so a rare
	// corrupted-but-CRC-passing TL-SDU can parse as a plausible-looking
	// broadcast — on a real 120 s capture the one-shot version surfaced 18
	// "neighbours" of which only the 4 repeating ones were real. The genuine
	// broadcast repeats every few seconds with identical content; bit garbage
	// does not (mirrors the BSCH identity/colour confirm-twice rule).
	// Inherently bounded (32 ids each). Lazily built; guarded by mu.
	// neighboursSeen stamps when each cell id last appeared in an ACCEPTED
	// broadcast; cells the BS stops advertising for neighbourExpiry are pruned
	// (see learnNeighbourCells) so a long session's report tracks the live
	// neighbour list instead of accumulating every cell ever seen.
	neighbours        map[uint8]NeighbourCell
	neighboursPending map[uint8]NeighbourCell
	neighboursSeen    map[uint8]time.Time

	// releaseSeen records when a KindCallRelease was last published per group
	// (GSSI). The SwMI retransmits D-RELEASE / D-DISCONNECT — once per addressed
	// party and again for reliability — so a single call teardown otherwise emits
	// a burst of identical release events into the bus/SSE feed (the "release
	// spam" field report; same family as grantSeen and lastTalker above). Only
	// the first release per window publishes; the entry is cleared when a new
	// grant for the group publishes, so a rapid grant→release→grant→release
	// sequence still announces every real teardown. Pruned by age; guarded by mu.
	releaseSeen map[uint32]time.Time

	// fragChains holds the TM-SDUs being reassembled, one per control
	// channel: a TM-SDU that spans a start-fragment MAC-RESOURCE and one or
	// more following MAC-FRAG / MAC-END PDUs (§21.4.3.3/.4) is rebuilt only
	// from pieces on "this control channel" (§23.4.3.1.1), i.e. its own
	// timeslot, so a carrier with common SCCHs beside the MCCH runs up to
	// four chains side by side (see fragChain, fragChainAtLocked). Guarded by
	// mu.
	fragChains [4]fragChain
	// traffic follows the usage markers of the slots' access-assignment
	// channel to report traffic no decoded grant accounts for (activity.go,
	// issue #1607). It has its own lock.
	traffic trafficActivity
	// alReassembly rebuilds advanced-link TL-SDUs from their segments
	// (llc_advanced.go). Guarded by mu.
	alReassembly alReassembler
	// curSlotPos is the absolute dibit stream position of the NCDB slot
	// currently being decoded (stamped by decodeDownlinkSlot). Successive
	// pieces of one fragmented TM-SDU must be stream-adjacent (within
	// fragMaxGapDibits) — see appendFragment. Guarded by mu.
	curSlotPos int
	// seenSlots holds the NCDB-equivalent stream positions (see
	// noteSlotSeenLocked) of the downlink bursts recently received — every
	// NCDB the detector emitted and every sync burst whose BSCH decoded — so
	// a continuation can check that no slot of the chain's control channel
	// went by undetected since its previous piece (fragMissedSlotLocked).
	// Only the last ~fragMaxGapDibits of stream are kept. mcchSharing is the
	// last SYNC PDU's "MCCH sharing" mode, under which slot 1 is legitimately
	// silent in other BSs' reserved frames (§23.3.2.2), so a missing burst
	// proves nothing there. Guarded by mu.
	seenSlots   []int
	mcchSharing bool

	// pendingSoft holds the per-symbol complex differential (soft
	// information) for the next Process call, stashed by StashSoft
	// immediately before the matching dibit chunk arrives (see
	// receiver SoftSink). Process consumes it via takeStashSoft.
	pendingSoft     []complex64
	pendingSoftBase int
	pendingSoftSet  bool

	// lastActivityNano is the Unix-nanos timestamp of the most recent
	// successful control-channel decode (a synchronisation burst, SYSINFO,
	// or grant). It is the heartbeat CheckStale watches to declare the lock
	// lost when the carrier goes silent. Atomic so the decode hot path
	// (noteActivity) never contends on mu. Zero until the first decode.
	lastActivityNano atomic.Int64

	// lastPayloadNano is the Unix-nanos timestamp of the most recent CRC-clean
	// SCH payload block (SCH/F or SCH/HD, including the sync burst's BNCH when
	// it decodes at rotation 0, the only rotation the SCH path decodes at) — a
	// SECOND, stricter heartbeat alongside lastActivityNano. The distinction
	// matters because the two decode chains fail independently: the SB burst's
	// BSCH survives a wrong AFC alias latch (4-rotation search + heavy FEC)
	// while every SCH block fails CRC, so a channel can look "alive" to
	// lastActivityNano for minutes while decoding nothing useful (the 19 Aug
	// field log: bsch_ok ~100%, sch_pdus=0 for 12 min). The pipeline's
	// payload-drought check watches this stamp to force a resync/re-hunt out
	// of that state. Zero until the first payload decode.
	lastPayloadNano atomic.Int64
}

// StashSoft records the soft per-symbol differentials for the dibit
// chunk that arrives next at Process (same baseIdx). The receiver's
// SoftSink calls this just before DibitSink → Process. diffs is copied
// since the caller reuses its buffer.
func (c *ControlChannel) StashSoft(diffs []complex64, baseIdx int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cap(c.pendingSoft) < len(diffs) {
		c.pendingSoft = make([]complex64, len(diffs))
	} else {
		c.pendingSoft = c.pendingSoft[:len(diffs)]
	}
	copy(c.pendingSoft, diffs)
	c.pendingSoftBase = baseIdx
	c.pendingSoftSet = true
}

// takeStashSoft returns the stashed soft differentials if they match the
// chunk at baseIdx with length n, then clears the stash. Returns nil
// when no matching soft data was stashed (hard-only path).
func (c *ControlChannel) takeStashSoft(baseIdx, n int) []complex64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pendingSoftSet || c.pendingSoftBase != baseIdx || len(c.pendingSoft) != n {
		c.pendingSoftSet = false
		return nil
	}
	c.pendingSoftSet = false
	return c.pendingSoft
}

// SetStrictValidation toggles the strict frame-validity filter on the
// Ingest path. When enabled, PDUs whose (Discriminator, Type) pair is
// not in the documented ETSI EN 300 392-2 set are silently dropped at
// Ingest time. The Process adapter already filters at the framing
// layer; strict-mode tightens it further so PDUs from a
// misaligned-but-passing window still drop out.
func (c *ControlChannel) SetStrictValidation(strict bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.strictValidation = strict
}

// ChannelCodingMode selects how the Process adapter interprets the
// incoming dibit stream:
//
//   - ChannelCodingOff (default): the adapter slices a fixed 48-
//     dibit window after each normal-training-sequence sync and
//     parses the bits straight as a PDU. Works on synthesized
//     test fixtures where the type-2 / type-5 layers aren't
//     present; matches the legacy adapter behaviour.
//
//   - ChannelCodingOn: the adapter slices the channel-appropriate
//     number of dibits per the configured ChannelType, runs the
//     full type-5 → type-1 decode chain (descramble + deinterleave
//
//   - depuncture + Viterbi + CRC-16 verify + tail strip) per
//     ETSI EN 300 392-2 §8.3.1 using the per-channel helpers in
//     channel_coding.go, then parses the recovered info bits as a
//     PDU. Frames whose CRC fails are silently dropped.
//
// Use SetColourCode to seed the scrambler and SetExpectedChannel
// to tell the adapter which logical channel lives in each burst.
type ChannelCodingMode uint8

const (
	ChannelCodingOff ChannelCodingMode = iota
	ChannelCodingOn
)

// ChannelType identifies which TETRA logical channel the Process
// adapter is currently decoding under ChannelCodingOn. The
// connector (or higher-layer caller) sets this per burst /
// per-slot via SetExpectedChannel.
type ChannelType uint8

const (
	// ChannelSCHHD covers SCH/HD, BNCH and STCH — they share the
	// same coding chain per §8.3.1.4.1. 216 type-5 bits / 108
	// dibits per burst, recovering 124 info bits.
	ChannelSCHHD ChannelType = iota
	// ChannelSCHF — full-slot signaling channel. 432 type-5 bits
	// / 216 dibits, recovering 268 info bits.
	ChannelSCHF
	// ChannelSCHHU — half-slot signaling on the uplink. 168
	// type-5 bits / 84 dibits, recovering 92 info bits.
	ChannelSCHHU
	// ChannelBSCH — broadcast synchronisation channel. 120 type-5
	// bits / 60 dibits, recovering 60 info bits. Colour code
	// is implicitly 0 for BSCH regardless of SetColourCode.
	ChannelBSCH
	// ChannelAACH — access-assignment channel (slot header).
	// 30 type-5 bits / 15 dibits, recovering 14 info bits.
	// AACH skips RCPC + interleaving, just RM + scramble.
	ChannelAACH
)

// ParseChannelType maps a config / user-facing string into a
// ChannelType. Recognised values (case-insensitive, "/" optional):
// "sch/hd" | "schhd" | "sch_hd", "sch/f" | "schf", "sch/hu" |
// "schhu", "bsch", "aach". An empty string returns ChannelSCHHD —
// the default ChannelCodingOn channel — and `ok = true` so config
// callers can leave the field blank. Unknown strings return
// ChannelSCHHD with `ok = false` so callers can surface the
// misconfiguration.
func ParseChannelType(s string) (ChannelType, bool) {
	switch strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(s, "/", ""), "_", "")) {
	case "":
		return ChannelSCHHD, true
	case "schhd", "bnch", "stch":
		return ChannelSCHHD, true
	case "schf":
		return ChannelSCHF, true
	case "schhu":
		return ChannelSCHHU, true
	case "bsch":
		return ChannelBSCH, true
	case "aach":
		return ChannelAACH, true
	default:
		return ChannelSCHHD, false
	}
}

// ParseTrafficLMS maps the tetra_traffic_lms config string into the
// Options.TrafficLMS boolean. Recognised values (case-insensitive): "" /
// "off" / "false" / "0" → false (the default — the traffic soft path runs
// exactly as before); "on" / "true" / "1" → true (the voice composer trains
// the midamble SnapshotLMS equalizer per burst and re-derives the soft LLRs
// from the equalized symbols — the #1001 follow-up lever, pinned by
// traffic_lms_test.go, whose default-on promotion is gated on the operator's
// GT_TETRA_LMS capture A/B per CLAUDE.md). Unknown strings return false with
// `ok = false` so callers can warn and fall back.
func ParseTrafficLMS(s string) (on bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "false", "0":
		return false, true
	case "on", "true", "1":
		return true, true
	default:
		return false, false
	}
}

// ParseChannelCoding maps a config / user-facing string into a
// ChannelCodingMode. Recognised values (case-insensitive): "" →
// ChannelCodingOn (the new default — full §8.3.1 channel-coding
// chain); "off" / "false" / "0" → ChannelCodingOff (legacy 48-dibit
// raw-PDU path, explicit opt-out for pre-stripped fixtures);
// "on" / "true" / "1" → ChannelCodingOn. Unknown strings return
// ChannelCodingOn with `ok = false` so callers can surface the
// misconfiguration.
func ParseChannelCoding(s string) (ChannelCodingMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return ChannelCodingOn, true
	case "off", "false", "0":
		return ChannelCodingOff, true
	case "on", "true", "1":
		return ChannelCodingOn, true
	default:
		return ChannelCodingOn, false
	}
}

// SetChannelCoding toggles the full EN 300 392-2 §8.3.1 channel
// coding chain on the Process adapter. See ChannelCodingMode for
// the trade-offs.
func (c *ControlChannel) SetChannelCoding(mode ChannelCodingMode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.channelCoding = mode
}

// SetExpectedChannel tells the Process adapter which TETRA logical
// channel lives in each burst window. Only consulted when
// ChannelCodingMode is ChannelCodingOn; ignored otherwise. The
// default channel under ChannelCodingOn is ChannelSCHHD (the most
// common signaling carrier for cc.locked / Grant events).
func (c *ControlChannel) SetExpectedChannel(ch ChannelType) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.channelType = ch
}

// SetColourCode sets the 30-bit extended colour code the scrambler
// uses under ChannelCodingOn (low 30 bits of colourCode hold
// e(1)..e(30)). BSCH ignores this and uses 0 per §8.2.5.2.
func (c *ControlChannel) SetColourCode(colourCode uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.colourCode = colourCode & 0x3FFFFFFF
	c.colourLearned = true
	// A non-zero operator-configured colour is authoritative: no learned BSCH may
	// override it. A zero value means "unset — auto-learn from the BSCH", so it
	// must NOT confirm/lock (the pipeline seeds SetColourCode(0) when no colour is
	// configured).
	c.colourConfirmed = c.colourCode != 0
}

// colourConfirmThreshold is how many BSCHs must agree on a colour code before
// it is locked in as authoritative. The colour code is constant for a cell and
// the BSCH repeats about once per second, so requiring two agreeing decodes
// filters out a single sync burst whose bit errors slipped through the BSCH FEC
// (a mis-correction to a valid-but-wrong codeword) — which would otherwise lock
// a wrong scrambler for the whole session and silently break every BNCH/SCH/TCH
// descramble (empty or truncated recordings until restart).
const colourConfirmThreshold = 2

// LearnColourCode records a colour code recovered at runtime from a decoded BSCH
// SYNC PDU (see process.go). The first BSCH sets the colour PROVISIONALLY so a
// cold receiver can start descrambling immediately, but the value is not locked
// until a second BSCH corroborates it (colourConfirmThreshold): if the first
// burst mis-decoded the colour, the true colour — which every later BSCH carries
// — overtakes it and corrects the scrambler instead of being ignored. An
// operator-configured colour is authoritative and never overridden. Returns true
// if the stored value changed.
func (c *ControlChannel) LearnColourCode(ext uint32) bool {
	ext &= 0x3FFFFFFF
	c.mu.Lock()
	defer c.mu.Unlock()
	// A confirmed (operator-set, or already-corroborated) colour is authoritative.
	if c.colourConfirmed {
		return false
	}
	if c.colourTally == nil {
		c.colourTally = make(map[uint32]int)
	}
	c.colourTally[ext]++
	changed := false
	// Provisionally adopt the first colour we see so decode can begin at once —
	// but a later, corroborated value may still correct it below. The gate is
	// "no usable colour yet" (colourCode == 0), which also covers the pipeline's
	// SetColourCode(0) "unset" seed; a real cell's colour is never 0 (its MCC/MNC
	// are non-zero).
	if c.colourCode == 0 {
		c.colourCode = ext
		c.colourLearned = true
		changed = true
		c.log.Info("tetra cc provisional colour code from BSCH (unconfirmed)",
			"colour_code", ext&0x3F, "colour_ext", ext, "system", c.systemName)
	}
	if c.colourTally[ext] >= colourConfirmThreshold {
		if c.colourCode != ext {
			c.colourCode = ext
			changed = true
		}
		c.colourConfirmed = true
		// colour_code is the ETSI 6-bit colour code (low 6 bits); colour_ext is
		// the full 30-bit extended value that also seeds the scrambler.
		c.log.Info("tetra cc colour code confirmed from BSCH",
			"colour_code", ext&0x3F, "colour_ext", ext, "system", c.systemName)
	}
	return changed
}

// ChannelCoding returns the current ChannelCodingMode. Mirrors the
// Set* family so callers (and tests) can introspect the configured
// mode without poking at unexported state.
func (c *ControlChannel) ChannelCoding() ChannelCodingMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.channelCoding
}

// ExpectedChannel returns the ChannelType the Process adapter
// currently expects under ChannelCodingOn.
func (c *ControlChannel) ExpectedChannel() ChannelType {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.channelType
}

// ColourCode returns the configured 30-bit extended colour code.
func (c *ControlChannel) ColourCode() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.colourCode
}

// TopologyConfig is a snapshot of the TETRA single-cell identity for the hunt
// layer: the MCC/MNC/Location Area learned from MLE-SYSINFO plus the colour
// code. Neighbor-cell broadcasts are not accumulated, so identity only.
type TopologyConfig struct {
	MCC          uint16
	MNC          uint16
	LocationArea uint16
	ColourCode   uint32
	// MainCarrier and the absolute downlink/uplink carrier frequencies derived
	// from SYSINFO (§21.4.4.1) — the offset-corrected true carrier, not the tuned
	// frequency. DownlinkHz/UplinkHz are 0 when not yet known (UplinkHz also 0
	// when the band's duplex spacing is not mapped; see duplexSpacingHz).
	MainCarrier uint16
	DownlinkHz  uint32
	UplinkHz    uint32
}

// TopologySnapshot renders the decoded single-cell identity as the protocol-
// neutral trunking.TopologySnapshot the SiteTracker stores per system, so the
// live systems API can surface TETRA identity (MCC/MNC/Location Area + colour
// code) the same way it surfaces P25 WACN/SysID/RFSS/Site. Adjacent cells
// decoded from D-NWRK-BROADCAST (learnNeighbourCells) fill Neighbors — the
// TETRA analogue of the P25 adjacent-status list — with Site carrying the
// 5-bit cell identifier and StatusFlags the sync state plus whatever identity
// (mcc/mnc/la) the broadcast carried. Mirrors the offline
// tetraPipeline.TopologySnapshot. Returns nil-safe zero when nothing is decoded.
func (c *ControlChannel) TopologySnapshot() *trunking.TopologySnapshot {
	t := c.Topology()
	snap := &trunking.TopologySnapshot{
		SystemName:   c.systemName,
		Protocol:     "tetra",
		MCC:          t.MCC,
		MNC:          t.MNC,
		LocationArea: t.LocationArea,
		// The ETSI 6-bit colour code is the low 6 bits of the 30-bit extended
		// colour code (MCC<<20 | MNC<<6 | CC); masking wider would drag in MNC bits.
		ColorCode: uint8(t.ColourCode & 0x3F),
	}
	if t.DownlinkHz != 0 {
		snap.PrimaryCC = &trunking.TopoChannelRef{
			ChannelNumber: t.MainCarrier,
			FrequencyHz:   t.DownlinkHz,
			UplinkHz:      t.UplinkHz,
		}
	}
	c.mu.Lock()
	cells := make([]NeighbourCell, 0, len(c.neighbours))
	for _, cell := range c.neighbours {
		cells = append(cells, cell)
	}
	c.mu.Unlock()
	sort.Slice(cells, func(i, j int) bool { return cells[i].CellID < cells[j].CellID })
	for _, cell := range cells {
		dl, ul := c.neighbourFrequencies(cell)
		snap.Neighbors = append(snap.Neighbors, trunking.TopoNeighborRef{
			Site:          cell.CellID,
			ChannelNumber: cell.MainCarrier,
			FrequencyHz:   dl,
			UplinkHz:      ul,
			StatusFlags:   neighbourStatusFlags(cell),
		})
	}
	return snap
}

// neighbourStatusFlags renders a neighbour cell's sync state, advertised load
// and optional identity/status fields as the human-readable StatusFlags string
// the report and web UI already display for P25 neighbours (CFVA words there).
// Absent optional fields are omitted — never rendered as zeros — and the
// unconfirmed-semantics fields (BS service details, subscriber class, …) are
// rendered raw (see the NeighbourCell field docs).
func neighbourStatusFlags(cell NeighbourCell) string {
	parts := make([]string, 0, 8)
	if cell.Synchronized {
		parts = append(parts, "synced")
	} else {
		parts = append(parts, "unsynced")
	}
	if cell.CellServiceLevel != 0 { // 0 = load unknown; noise to print
		parts = append(parts, "load="+CellLoadName(cell.CellServiceLevel))
	}
	if cell.HasMCC {
		parts = append(parts, fmt.Sprintf("mcc=%d", cell.MCC))
	}
	if cell.HasMNC {
		parts = append(parts, fmt.Sprintf("mnc=%d", cell.MNC))
	}
	if cell.HasLA {
		parts = append(parts, fmt.Sprintf("la=%d", cell.LA))
	}
	if cell.HasServiceDetails {
		svc := fmt.Sprintf("bs_svc=0x%03x", cell.ServiceDetails)
		if names := BSServiceDetailsString(cell.ServiceDetails); names != "" {
			svc += "[" + names + "]"
		}
		parts = append(parts, svc)
	}
	if cell.HasTimeshare {
		parts = append(parts, fmt.Sprintf("timeshare=0x%02x", cell.Timeshare))
	}
	return strings.Join(parts, ",")
}

// plausibleNeighbourCell rejects neighbour cells whose decoded content is
// physically impossible for a TETRA network — the last line of defence against
// a corrupted-but-CRC-passing TL-SDU that parses as a plausible broadcast. A
// main carrier of 0 is not a real cell, and the deployed carrier numbering
// (TS 100 392-15, base = band × 100 MHz) covers the 100–999 MHz allocations
// only: a frequency-band field of 0 or ≥10 renders as a sub-100 MHz or ≥1 GHz
// "neighbour" (an operator's field report showed a confirmed 1.5 GHz entry —
// band bits 1111 read from leaked tail bits), which no TETRA allocation
// occupies.
func plausibleNeighbourCell(cell NeighbourCell) bool {
	if cell.MainCarrier == 0 {
		return false
	}
	if cell.HasExtension && (cell.FreqBand == 0 || cell.FreqBand > 9) {
		return false
	}
	return true
}

// publishSiteIdentity emits a KindSiteUpdate carrying the decoded TETRA identity
// so the SiteTracker records it per system (topo map) and the live systems API
// can render it. TETRA has no RFSS/Site, so those are left zero — the same shape
// a P25 system with only a voted System ID publishes. No-op without a bus or
// before any identity is decoded.
func (c *ControlChannel) publishSiteIdentity() {
	if c.bus == nil {
		return
	}
	topo := c.TopologySnapshot()
	if topo.Empty() {
		return
	}
	c.bus.Publish(events.Event{
		Kind: events.KindSiteUpdate,
		Payload: trunking.SiteUpdate{
			System:           c.systemName,
			ControlChannelHz: c.freqHz,
			Topology:         topo,
			At:               c.now(),
		},
	})
}

// Topology returns the accumulated single-cell identity. Safe for concurrent
// use (reads the lock state + colour code under the control-channel mutex).
func (c *ControlChannel) Topology() TopologyConfig {
	dl, ul, _, _ := c.cellFrequencies()
	c.mu.Lock()
	defer c.mu.Unlock()
	return TopologyConfig{
		MCC:          c.last.MCC,
		MNC:          c.last.MNC,
		LocationArea: c.last.LocationArea,
		ColourCode:   c.colourCode,
		MainCarrier:  c.mainCarrier,
		DownlinkHz:   dl,
		UplinkHz:     ul,
	}
}

// Stats is a snapshot of TETRA decode-health counters accumulated since the
// last DrainStats call. It is debug-only telemetry: the counters only move
// when the control channel's logger is at debug level (see New), and feed the
// throttled "tetra: decode status" console line the connector emits. All
// fields are cumulative counts over the drain window except Dibits, which is
// the symbol count used to estimate the effective baud.
type Stats struct {
	Dibits      int64 // symbols (dibits) processed — effective-baud numerator
	SBBursts    int64 // synchronisation-burst candidates entering the SB decoder
	BSCHOK      int64 // BSCH blocks recovered CRC-clean
	BSCHFail    int64 // SB candidates whose BSCH did not decode under any rotation
	SysInfo     int64 // SYSINFO PDUs decoded: sync-burst BNCH (L3) or downlink NCDB broadcast (MAC, the real-air path)
	SCHPDUs     int64 // signalling channel (SCH/F, SCH/HD) blocks recovered CRC-clean off a real NCDB slot
	SCHPDUsFail int64 // AACH-confirmed control slots that yielded no CRC-clean SCH block
	Grants      int64 // voice grants published
	// FragAbandons counts TM-SDU fragment chains dropped by the reassembly
	// continuity guards (see abandonFragment): a designed safety response to a
	// lost/unreadable slot mid-reassembly, not a parse defect — the broadcast
	// repeats within seconds, so each abandon costs one cycle. A high rate
	// simply tracks marginal RF.
	FragAbandons int64
	// EncryptedTMSDUs counts complete MAC-RESOURCE TM-SDUs skipped because
	// the encryption mode element says they are air-interface encrypted
	// (EN 300 392-7 §6.5.1): ciphertext, never handed to the L3 parsers.
	EncryptedTMSDUs int64
	// LLCFCSPass / LLCFCSFail count basic-link "with FCS" PDUs whose annex C
	// FCS matched / did not match. A failed TL-SDU is discarded (§22.3.1.5).
	LLCFCSPass int64
	LLCFCSFail int64
	// ALSegments counts advanced-link data segments (AL-DATA / AL-FINAL,
	// AL-UDATA / AL-UFINAL and their extended forms, §21.2.3) and
	// ALLinkPDUs the advanced link's control PDUs (set-up, acknowledgements,
	// reconnect, disconnect, layer 2 signalling). ALTLSDUPass / Fail count
	// TL-SDUs rebuilt from the segments whose FCS matched (decoded like a
	// basic-link TL-SDU) / did not (discarded); ALTLSDUUnchecked those an
	// extended link sent without an FCS (not decoded).
	ALSegments       int64
	ALLinkPDUs       int64
	ALTLSDUPass      int64
	ALTLSDUFail      int64
	ALTLSDUUnchecked int64
	// MACEndAllocFollowed / MACEndAllocRefused count the channel
	// allocations a MAC-END carried for its chain (§23.5.4.1): followed as
	// the start fragment's addressee's, or turned down by
	// refuseMACEndAllocation.
	MACEndAllocFollowed int64
	MACEndAllocRefused  int64
	// ChanAllocToControl counts the channel allocations whose "timeslot
	// assigned" element was 0000: a return to the common control channel
	// (§23.5.4.3.2), which assigns no channel and is not a grant.
	ChanAllocToControl int64
	// TrafficRuns counts traffic runs announced with no decoded grant
	// (traffic.start, see activity.go).
	TrafficRuns int64
}

// addStat adds n to a decode-health counter when debug telemetry is on. A
// no-op (no lock, no write) otherwise, so production decode is unaffected.
// field must point into c.stats.
func (c *ControlChannel) addStat(field *int64, n int64) {
	if !c.debug {
		return
	}
	c.statsMu.Lock()
	*field += n
	c.statsMu.Unlock()
}

// DrainStats returns the decode-health counters accumulated since the last
// call and resets them to zero. Stays all-zero unless the logger is at debug
// level (see New / addStat). Safe for concurrent use.
func (c *ControlChannel) DrainStats() Stats {
	c.statsMu.Lock()
	defer c.statsMu.Unlock()
	s := c.stats
	c.stats = Stats{}
	return s
}

// BSCHCounts returns the always-on cumulative (ok, fail) BSCH decode counts since
// the channel was created. Lock-free; unlike DrainStats it never resets and is not
// debug-gated, so a caller can derive a live BSCH frame-error rate. ok + fail is
// the attempt count (a confidence weight); both zero before the first sync burst.
func (c *ControlChannel) BSCHCounts() (ok, fail int64) {
	return c.bschOKTotal.Load(), c.bschFailTotal.Load()
}

// Locked reports whether the control channel has declared lock. Read-only;
// mirrors the Topology accessor so the connector can surface lock state in the
// periodic decode-status line without poking unexported fields.
func (c *ControlChannel) Locked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.locked
}

// Options configure a ControlChannel.
type Options struct {
	Bus         *events.Bus
	Log         *slog.Logger
	SystemName  string
	FrequencyHz uint32
	Resolver    Resolver
	Now         func() time.Time

	// FECObserver, when non-nil, is invoked with the per-burst FEC
	// correction depth (channel bits the §8.3.1 chain corrected) every
	// time a BSCH or BNCH/SCH-HD burst recovers CRC-clean. Wired by the
	// connector to the metrics layer only when metrics.detailed_fec is
	// enabled. nil ⇒ zero overhead.
	FECObserver func(channel string, corrections int)

	// TrafficLMS, when set, is stamped onto every published voice grant
	// (Grant.TETRATrafficLMS) so the voice composer enables the
	// midamble-trained SnapshotLMS equalizer on the traffic-burst soft
	// path (tetra_traffic_lms — opt-in; the on-air A/B via GT_TETRA_LMS is
	// the gate for ever defaulting it on). It does not change the CC's own
	// receiver or decode.
	TrafficLMS bool

	// SyncRotationSink, when non-nil, is called once for every CRC-valid
	// synchronization burst (BSCH decoded and SYNC PDU parsed) with the
	// differential rotation 0..3 the BSCH decoded under and the absolute
	// dibit index at which the burst's BSCH block starts (the DibitSink
	// numbering). The control channel discards the rotation itself; a
	// non-zero one means the receiver's carrier estimate sits a whole
	// number of f_sym/4 (4500 Hz) alias buckets off, which the receiver's
	// AFC can be stepped by (tetrarx.Receiver.ObserveSyncBurst). Called on
	// the Process goroutine, from inside the receiver's DibitSink. nil ⇒
	// not called.
	SyncRotationSink func(rot uint8, burstStart int)
}

// New constructs a ControlChannel.
func New(opts Options) *ControlChannel {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &ControlChannel{
		bus:              opts.Bus,
		log:              log,
		systemName:       opts.SystemName,
		freqHz:           opts.FrequencyHz,
		resolver:         opts.Resolver,
		now:              now,
		fecObserver:      opts.FECObserver,
		trafficLMS:       opts.TrafficLMS,
		syncRotationSink: opts.SyncRotationSink,
		debug:            log.Enabled(context.Background(), slog.LevelDebug),
	}
}

// Ingest hands a single decoded PDU to the state machine. Real
// captures arrive via an upstream π/4-DQPSK demod + RCPC/RM FEC;
// tests publish PDUs directly.
func (c *ControlChannel) Ingest(p PDU) {
	c.mu.Lock()
	strict := c.strictValidation
	c.mu.Unlock()
	if strict && !p.IsKnown() {
		return
	}
	if p.IsIdle() {
		return
	}
	if sb, ok := p.AsSystemBroadcast(); ok {
		c.maybeLock(LockState{
			FrequencyHz:  c.freqHz,
			MCC:          sb.MCC,
			MNC:          sb.MNC,
			LocationArea: sb.LocationArea,
		})
	}
	// Voice grants and call teardown are NOT parsed here: on real air they ride
	// in a bit-packed CMCE TM-SDU that the byte-aligned ParsePDU cannot frame
	// (a 3-bit MLE discriminator + 5-bit type, not 4+4). They are decoded
	// bit-accurately from the MAC layer instead — see downlink.go handleCMCE,
	// where the MAC-RESOURCE address already gives the reliable GSSI.
}

// tetraChannelSpacingHz is the TETRA carrier spacing (25 kHz), used to derive a
// grant carrier's frequency relative to the cell's own carrier.
const tetraChannelSpacingHz = 25_000

// maxGrantCarrierOffsetHz bounds how far a grant's resolved traffic frequency may
// sit from the control channel before it is treated as a bit-alignment / false-CRC
// parsing artefact rather than a real allocation. Every traffic carrier a control
// channel grants lives in the same operator allocation as the CC itself — TETRA
// site downlink carriers span at most a few MHz — so a resolved frequency tens of
// MHz away (e.g. carrier 6 → 400 MHz on a 467 MHz cell) can only be a corrupt
// block whose 16-bit SCH CRC happened to pass, or a slipped bit cursor. 10 MHz is
// comfortably wider than any real single-site carrier spread yet rejects such
// foreign-band garbage outright.
const maxGrantCarrierOffsetHz = 10_000_000

// carrierFrequency derives the Hz of a TETRA carrier number for this cell.
//
// When the full SYSINFO frequency parameters are known (frequency band +
// offset), it returns the *absolute* downlink carrier — base(band) +
// carrier*25 kHz + offset — so a grant's frequency lands on the real carrier,
// including the ±6.25/12.5 kHz offset the cell broadcasts. Falling back (only
// the main carrier number learned, e.g. an operator-seeded band plan), it
// derives the carrier at 25 kHz spacing relative to the tuned control frequency.
// Returns false until enough is known to resolve a frequency.
func (c *ControlChannel) carrierFrequency(carrier uint16) (uint32, bool) {
	c.mu.Lock()
	si, siSet := c.sysInfo, c.sysInfoSet
	mc, set := c.mainCarrier, c.mainCarrierSet
	c.mu.Unlock()
	var hz int64
	switch {
	case siSet:
		hz = tetraDLCarrierHz(si.FreqBand, carrier, si.Offset)
	case set && c.freqHz != 0:
		hz = int64(c.freqHz) + (int64(carrier)-int64(mc))*tetraChannelSpacingHz
	default:
		return 0, false
	}
	if hz <= 0 {
		return 0, false
	}
	return uint32(hz), true
}

// learnMainCarrier records the cell's own carrier number, so grant carrier
// numbers can resolve to Hz relative to it at 25 kHz spacing. Used by the
// relative fallback path; learnSysInfo supersedes it with absolute frequencies.
func (c *ControlChannel) learnMainCarrier(carrier uint16) {
	c.mu.Lock()
	c.mainCarrier = carrier
	c.mainCarrierSet = true
	c.mu.Unlock()
}

// learnSysInfo records the cell's full SYSINFO frequency parameters (band,
// offset, duplex spacing, reverse operation) so carrier numbers resolve to their
// absolute downlink frequency including the offset field, and the true downlink
// and uplink carrier frequencies can be reported. The first time it resolves a
// downlink that differs from the tuned frequency it logs the offset-corrected
// carrier — visible in debug.log, where "broadcast 469.875 but real 469.88125"
// finally shows up.
func (c *ControlChannel) learnSysInfo(si SysInfo) {
	c.mu.Lock()
	first := !c.sysInfoSet || c.sysInfo != si
	c.sysInfo = si
	c.sysInfoSet = true
	c.mainCarrier = si.MainCarrier
	c.mainCarrierSet = true
	c.mu.Unlock()
	// Count every SYSINFO MAC broadcast we decode this window. This is the real
	// on-air path (bit-packed MAC PDU via ParseSysInfo), unlike the byte-aligned
	// L3 AsSystemBroadcast that the sync-burst BNCH rarely matches — so the
	// decode-status line's sysinfo now moves on a locked carrier.
	c.addStat(&c.stats.SysInfo, 1)
	if first {
		dl := tetraDLCarrierHz(si.FreqBand, si.MainCarrier, si.Offset)
		ul, ulOK := tetraULCarrierHz(dl, si.FreqBand, si.DuplexSpacing, si.ReverseOper)
		c.log.Info("tetra: SYSINFO carrier",
			"system", c.systemName,
			"main_carrier", si.MainCarrier,
			"band", si.FreqBand,
			"offset_field", si.Offset,
			"downlink_hz", dl,
			"uplink_hz", ul,
			"uplink_known", ulOK,
			"tuned_hz", c.freqHz)
	}
}

// learnSysInfoExt records the cell's extended SYSINFO parameters and logs them
// when they first decode or change. The 16-bit hyperframe-number-or-CCK-id
// field is excluded from the parameter comparison: the hyperframe counter
// advances every multiframe cycle, and a cell with air-interface encryption
// alternates the field between the hyperframe number and the CCK id, which
// logged this INFO line on EVERY SYSINFO (#1350: 1.18 M lines in 8.7 h on a
// 4-cell group). A CCK id is compared against the last CCK id the cell sent,
// so a real re-key still logs. The SCCH count is the operator-visible answer
// to "does this cell run secondary control channels": n common SCCH occupy
// timeslots 2..(n+1) of the main carrier per §21.4.4.1.
func (c *ControlChannel) learnSysInfoExt(ext SysInfoExt) {
	c.mu.Lock()
	changed := !c.sysInfoExtSet || !c.sysInfoExt.sameCellParams(ext)
	if ext.CCKValid && (!c.cckKnown || c.cckID != ext.CounterOrCCK) {
		c.cckID, c.cckKnown = ext.CounterOrCCK, true
		changed = true
	}
	cckID, cckKnown := c.cckID, c.cckKnown
	c.sysInfoExt = ext
	c.sysInfoExtSet = true
	laAdopted, lock := c.confirmSysInfoLALocked(ext.LocationArea)
	c.mu.Unlock()
	if laAdopted {
		// The lock line was written before any SYSINFO could decode, so it
		// carried no location area; say so once it is known, and refresh the
		// systems API (site.update) with the completed identity.
		c.log.Info("tetra cc location area learned",
			"freq", lock.FrequencyHz, "mcc", lock.MCC, "mnc", lock.MNC,
			"la", lock.LocationArea, "system", c.systemName)
		c.publishSiteIdentity()
	}
	if !changed {
		return
	}
	args := []any{
		"system", c.systemName,
		"scch_in_use", ext.SCCHInUse,
		"access_parameter", ext.AccessParameter,
		"radio_dl_timeout", ext.RadioDLTimeout,
		"rxlev_access_min_dbm", ext.RxLevAccessMinDBm(),
		"la", ext.LocationArea,
		"subscriber_class", fmt.Sprintf("0x%04x", ext.SubscriberClass),
		"bs_service_details", fmt.Sprintf("0x%03x", ext.BSServiceDetails),
	}
	if ts := ext.SCCHTimeslots(); ts != "" {
		args = append(args, "scch_timeslots", ts)
	}
	if dbm, ok := ext.MSTxPwrMaxCellDBm(); ok {
		args = append(args, "ms_txpwr_max_dbm", dbm)
	}
	if s := BSServiceDetailsString(ext.BSServiceDetails); s != "" {
		args = append(args, "bs_services", s)
	}
	if cckKnown {
		args = append(args, "cck_id", fmt.Sprintf("0x%04x", cckID))
	}
	// The rotating 20-bit optional field is deliberately not logged here — the
	// BS cycles which definition each broadcast carries, and it is excluded
	// from the change gate (sameCellParams) for the same reason.
	c.log.Info("tetra: SYSINFO cell parameters", args...)
}

// confirmSysInfoLALocked records a location area decoded from D-MLE-SYSINFO and,
// once lockIdentityConfirmThreshold consecutive SYSINFOs agree on it, folds it
// into the active lock identity. It reports whether the locked identity changed
// (and returns the new identity) so the caller can log and publish after
// releasing the mutex. Caller holds c.mu.
func (c *ControlChannel) confirmSysInfoLALocked(la uint16) (adopted bool, lock LockState) {
	if c.pendingLAVotes > 0 && c.pendingLA == la {
		c.pendingLAVotes++
	} else {
		c.pendingLA, c.pendingLAVotes = la, 1
	}
	if c.pendingLAVotes < lockIdentityConfirmThreshold {
		return false, c.last
	}
	c.sysLA, c.sysLAKnown = la, true
	if !c.locked || c.last.LocationArea == la {
		return false, c.last
	}
	c.last.LocationArea = la
	// A BSCH identity change still pending confirmation was built before the
	// LA was known; it must not vote against the completed identity.
	c.pendingLockVotes = 0
	return true, c.last
}

// cellFrequencies returns the cell's absolute downlink and uplink carrier
// frequencies (Hz) derived from the learned SYSINFO. downlinkOK/uplinkOK report
// whether each is known (uplink needs a mapped duplex spacing for the band).
func (c *ControlChannel) cellFrequencies() (downlinkHz, uplinkHz uint32, downlinkOK, uplinkOK bool) {
	c.mu.Lock()
	si, set := c.sysInfo, c.sysInfoSet
	c.mu.Unlock()
	if !set {
		return 0, 0, false, false
	}
	dl := tetraDLCarrierHz(si.FreqBand, si.MainCarrier, si.Offset)
	if dl <= 0 {
		return 0, 0, false, false
	}
	if ul, ok := tetraULCarrierHz(dl, si.FreqBand, si.DuplexSpacing, si.ReverseOper); ok && ul > 0 {
		return uint32(dl), uint32(ul), true, true
	}
	return uint32(dl), 0, true, false
}

// learnNeighbourCells folds a decoded D-NWRK-BROADCAST into the accumulated
// neighbour-cell map. On any change (a cell first seen, or its advertised
// content changing) it logs the cell and republishes the site identity so the
// SiteTracker's topology — and the systems report's "Neighbor sites" — update
// live. The steady-state rebroadcast (unchanged content every few seconds) is
// a no-op, so this adds no event or log spam.
//
// tl is the raw TL-SDU the broadcast was parsed from (may be nil); it is logged
// hex-packed when the broadcast is rejected, so a field report alone can pin the
// mis-framed layout without waiting for a new capture.
func (c *ControlChannel) learnNeighbourCells(nb DNwrkBroadcast, tl []byte) {
	if len(nb.Neighbours) == 0 {
		return
	}
	// An implausible cell anywhere in the list invalidates the WHOLE broadcast.
	// The neighbour list is parsed sequentially, so a physically-impossible cell
	// is proof the bit alignment was lost (leaked fill bits, a mis-framed seam, a
	// corrupted-but-CRC-passing block) — and every sibling parsed from the same
	// misaligned bits is suspect even when its fields happen to look plausible.
	// Deterministic corruption repeats bit-identically, so confirm-twice cannot
	// catch those siblings (a 4 Sep field log showed a "cell 0, carrier 80,
	// synced" phantom 65 MHz off-network confirming twice alongside a band-13
	// implausible sibling in the same broadcasts).
	for _, cell := range nb.Neighbours {
		if !plausibleNeighbourCell(cell) {
			c.log.Debug("tetra: dropping d-nwrk-broadcast with implausible neighbour cell — whole list distrusted",
				"system", c.systemName,
				"cell_id", cell.CellID,
				"main_carrier", cell.MainCarrier,
				"has_ext", cell.HasExtension,
				"band", cell.FreqBand,
				"cells", len(nb.Neighbours),
				"tl_sdu_hex", packBitsHex(tl))
			return
		}
	}
	var confirmed []NeighbourCell
	var expired []uint8
	now := c.now()
	c.mu.Lock()
	if c.neighbours == nil {
		c.neighbours = make(map[uint8]NeighbourCell)
		c.neighboursPending = make(map[uint8]NeighbourCell)
		c.neighboursSeen = make(map[uint8]time.Time)
	}
	for _, cell := range nb.Neighbours {
		c.neighboursSeen[cell.CellID] = now
		if cur, seen := c.neighbours[cell.CellID]; seen && cur == cell {
			continue // steady-state rebroadcast of a confirmed cell
		}
		if pending, seen := c.neighboursPending[cell.CellID]; seen && pending == cell {
			// Second identical sighting: confirmed real (garbage never repeats
			// bit-identically), promote into the surfaced set.
			delete(c.neighboursPending, cell.CellID)
			c.neighbours[cell.CellID] = cell
			confirmed = append(confirmed, cell)
			continue
		}
		c.neighboursPending[cell.CellID] = cell
	}
	// Age out cells the BS stopped advertising. The broadcast rotates through
	// the live neighbour list within a minute or two, so a cell absent for
	// neighbourExpiry has genuinely left it — a reconfigured network, or a
	// phantom that slipped an earlier gate. Pruning happens only here, on an
	// ACCEPTED broadcast, so a CC outage (no broadcasts at all) never expires
	// anything: the clock only advances relative to broadcasts still arriving.
	for id, seen := range c.neighboursSeen {
		if now.Sub(seen) < neighbourExpiry {
			continue
		}
		delete(c.neighboursSeen, id)
		delete(c.neighboursPending, id)
		if _, surfaced := c.neighbours[id]; surfaced {
			delete(c.neighbours, id)
			expired = append(expired, id)
		}
	}
	c.mu.Unlock()
	for _, id := range expired {
		c.log.Debug("tetra: neighbour cell no longer advertised — expiring",
			"system", c.systemName, "cell_id", id, "expiry", neighbourExpiry)
	}
	if len(confirmed) == 0 {
		if len(expired) > 0 {
			c.publishSiteIdentity()
		}
		return
	}
	for _, cell := range confirmed {
		dl, ul := c.neighbourFrequencies(cell)
		// Optional fields are logged only when the broadcast carried them, so an
		// absent MCC/MNC/LA is distinguishable from a genuine zero (the field
		// report that motivated this read unconditional "mcc=0 mnc=0" as a
		// decode defect). The unconfirmed-semantics status fields are raw.
		args := []any{
			"system", c.systemName,
			"cell_id", cell.CellID,
			"main_carrier", cell.MainCarrier,
			"downlink_hz", dl,
			"uplink_hz", ul,
			"synced", cell.Synchronized,
			"cell_load", CellLoadName(cell.CellServiceLevel),
			"reselect_types", cell.ReselectTypes,
			"has_ext", cell.HasExtension,
		}
		if cell.HasMCC {
			args = append(args, "mcc", cell.MCC)
		}
		if cell.HasMNC {
			args = append(args, "mnc", cell.MNC)
		}
		if cell.HasLA {
			args = append(args, "la", cell.LA)
		}
		if cell.HasMaxTxPower {
			args = append(args, "max_tx_power_raw", cell.MaxTxPower)
		}
		if cell.HasMinRxLevel {
			args = append(args, "min_rx_level_raw", cell.MinRxLevel)
		}
		if cell.HasSubscriberClass {
			args = append(args, "subscriber_class", fmt.Sprintf("0x%04x", cell.SubscriberClass))
		}
		if cell.HasServiceDetails {
			args = append(args, "bs_service_details", fmt.Sprintf("0x%03x", cell.ServiceDetails))
		}
		if cell.HasTimeshare {
			args = append(args, "timeshare_security", fmt.Sprintf("0x%02x", cell.Timeshare))
		}
		if cell.HasFrameOffset {
			args = append(args, "tdma_frame_offset", cell.FrameOffset)
		}
		c.log.Debug("tetra: d-nwrk-broadcast neighbour cell", args...)
	}
	c.publishSiteIdentity()
}

// neighbourFrequencies resolves a neighbour cell's absolute downlink/uplink
// carrier frequencies (Hz; 0 when unknown). With the main-carrier extension the
// broadcast names the band/offset/duplex explicitly; without it the spec's
// default applies — the carrier is in the SERVING cell's band, so it resolves
// exactly like a voice-grant carrier number (carrierFrequency), with the uplink
// derived from the serving cell's own duplex parameters.
func (c *ControlChannel) neighbourFrequencies(cell NeighbourCell) (dlHz, ulHz uint32) {
	if cell.HasExtension {
		dl := tetraDLCarrierHz(cell.FreqBand, cell.MainCarrier, cell.Offset)
		if dl <= 0 {
			return 0, 0
		}
		if ul, ok := tetraULCarrierHz(dl, cell.FreqBand, cell.DuplexSpacing, cell.ReverseOper); ok && ul > 0 {
			return uint32(dl), uint32(ul)
		}
		return uint32(dl), 0
	}
	dl, ok := c.carrierFrequency(cell.MainCarrier)
	if !ok {
		return 0, 0
	}
	c.mu.Lock()
	si, siSet := c.sysInfo, c.sysInfoSet
	c.mu.Unlock()
	if siSet {
		if ul, ok := tetraULCarrierHz(int64(dl), si.FreqBand, si.DuplexSpacing, si.ReverseOper); ok && ul > 0 {
			return dl, uint32(ul)
		}
	}
	return dl, 0
}

// grantKey identifies a distinct voice grant for dedup: the destination group
// (or individual) SSI plus the physical channel it was granted on. A repeat with
// the same key inside grantDedupWindow is the same call's rebroadcast.
type grantKey struct {
	dst     uint32
	carrier uint16
	slots   uint8 // the allocation's timeslot bit map
}

// grantSnapshot is the last-published content for a grantKey. `at` times the
// dedup window; the remaining fields are the grant payload details that can
// legitimately change mid-call (so a re-publish carrying new info is NOT
// suppressed as a rebroadcast). The key fields (dst/carrier/timeslot) are not
// repeated here.
type grantSnapshot struct {
	at         time.Time
	src        uint32
	freq       uint32
	usage      uint8
	encrypted  bool
	emergency  bool
	individual bool
	priority   uint8
}

// sameContent reports whether two snapshots describe the same grant, ignoring
// when it was published.
func (s grantSnapshot) sameContent(o grantSnapshot) bool {
	return s.src == o.src && s.freq == o.freq && s.usage == o.usage &&
		s.encrypted == o.encrypted && s.emergency == o.emergency &&
		s.individual == o.individual && s.priority == o.priority
}

// grantDedupWindow is how long a repeated identical voice grant is suppressed
// after it was last published. TETRA rebroadcasts the grant roughly every
// multiframe (~1.02 s) for the life of the call, so a few seconds collapses the
// steady-state rebroadcasts to one event while still re-announcing a genuinely
// new call promptly (its entry is also dropped on release).
const grantDedupWindow = 5 * time.Second

func (c *ControlChannel) publishGrant(g VoiceGrant) {
	// Every decoded grant, rebroadcasts included, tells the traffic-activity
	// tracker which traffic on this carrier is accounted for.
	c.noteGrantForTraffic(g)
	if c.bus == nil {
		return
	}
	c.mu.Lock()
	colourExt := c.colourCode
	c.mu.Unlock()
	freq := uint32(0)
	if c.resolver != nil {
		if hz, err := c.resolver.Frequency(g.CarrierNumber); err == nil {
			freq = hz
		} else {
			c.log.Debug("tetra: band-plan resolution failed",
				"carrier", g.CarrierNumber, "err", err)
		}
	} else if hz, ok := c.carrierFrequency(g.CarrierNumber); ok {
		// No configured band plan: derive the grant frequency relative to this
		// cell's own carrier (learned from SYSINFO) at 25 kHz TETRA spacing.
		// Exact for a same-carrier SCBS (carrier == mainCarrier ⇒ the CC freq).
		freq = hz
	}
	// Structural sanity guard against a bit-alignment slip or a false-positive SCH
	// CRC: a grant whose carrier resolves to a band foreign to this cell cannot be
	// real (see maxGrantCarrierOffsetHz). Drop it rather than log a ghost call and
	// spawn a phantom recording on a frequency the site does not operate. Only
	// enforced once both the CC frequency and a resolved grant frequency are known;
	// an offline replay with neither (freq == 0) simply skips the guard.
	if freq != 0 && c.freqHz != 0 {
		off := int64(freq) - int64(c.freqHz)
		if off < 0 {
			off = -off
		}
		if off > maxGrantCarrierOffsetHz {
			c.log.Warn("tetra: dropping grant — carrier resolves to a foreign band (bit-alignment/CRC artefact)",
				"system", c.systemName,
				"src", g.SourceSSI, "dst", g.DestSSI,
				"carrier", g.CarrierNumber, "resolved_hz", freq,
				"cc_hz", c.freqHz, "offset_hz", off)
			return
		}
	}
	// Suppress the rebroadcast spam: TETRA re-announces an active call's grant
	// every multiframe, so an IDENTICAL (group, carrier, timeslot) grant with the
	// same content is published only once per grantDedupWindow. A re-publish that
	// carries new info (backfilled source SSI, emergency, changed frequency) is
	// not identical and still publishes. The entry is dropped on release
	// (evictGrantSeen), so a genuinely new call for the same target re-announces.
	now := c.now()
	snap := grantSnapshot{
		at: now, src: g.SourceSSI, freq: freq, usage: g.UsageMarker,
		encrypted: g.Encrypted, emergency: g.Emergency, individual: g.Individual,
		priority: g.Priority,
	}
	c.mu.Lock()
	if c.grantSeen == nil {
		c.grantSeen = make(map[grantKey]grantSnapshot)
	}
	key := grantKey{dst: g.DestSSI, carrier: g.CarrierNumber, slots: g.TimeslotMap}
	if prev, seen := c.grantSeen[key]; seen && now.Sub(prev.at) < grantDedupWindow && prev.sameContent(snap) {
		c.mu.Unlock()
		return
	}
	c.grantSeen[key] = snap
	// Opportunistic age-prune so the map can't grow unbounded on a busy site.
	for k, s := range c.grantSeen {
		if now.Sub(s.at) >= grantDedupWindow {
			delete(c.grantSeen, k)
		}
	}
	// A fresh grant re-arms the release path for its group: the next
	// D-RELEASE ends THIS call, not a retransmission of the previous one's
	// teardown, so it must publish even inside releaseDedupWindow.
	delete(c.releaseSeen, g.DestSSI)
	c.mu.Unlock()

	c.bus.Publish(events.Event{
		Kind: events.KindGrant,
		Payload: trunking.Grant{
			System:      c.systemName,
			Protocol:    "tetra",
			GroupID:     g.DestSSI,
			SourceID:    g.SourceSSI,
			FrequencyHz: freq,
			ChannelNum:  g.CarrierNumber,
			// The physical timeslot, 1..4, read from the allocation's bit
			// map; the engine's Timeslot is 1-based with 0 for "not
			// applicable". The engine keys a call on (frequency, timeslot).
			// The voice chains do not pick their slot by it: they follow
			// the usage marker below.
			Timeslot:         g.Timeslot(),
			Encrypted:        g.Encrypted,
			Emergency:        g.Emergency,
			Priority:         g.Priority,
			Individual:       g.Individual,
			TETRAColourExt:   colourExt,
			TETRAUsageMarker: g.UsageMarker,
			TETRATrafficLMS:  c.trafficLMS,
			At:               c.now(),
		},
	})
	c.addStat(&c.stats.Grants, 1)
	c.log.Debug("tetra: grant",
		"system", c.systemName,
		"src", g.SourceSSI, "dst", g.DestSSI,
		"carrier", g.CarrierNumber, "slot", g.Timeslot(), "slot_map", g.TimeslotMap, "freq_hz", freq,
		"individual", g.Individual, "enc", g.Encrypted, "emer", g.Emergency)
}

// rememberCall records the call-identifier → group-SSI mapping learned from a
// D-SETUP/D-CONNECT, so a later D-RELEASE/D-TX-GRANTED (which carries only the
// call identifier) can be resolved back to the talkgroup. No-op for a zero
// group.
func (c *ControlChannel) rememberCall(callID uint16, gssi uint32) {
	if gssi == 0 {
		return
	}
	c.mu.Lock()
	if c.callGroups == nil {
		c.callGroups = make(map[uint16]uint32)
	}
	c.callGroups[callID] = gssi
	c.mu.Unlock()
}

// resolveGroup maps a CMCE call identifier to its group SSI, preferring the
// learned D-SETUP/D-CONNECT mapping and falling back to the MAC-RESOURCE address
// SSI the PDU was addressed under (which for a group call is the GSSI). Returns
// 0 when neither is known.
func (c *ControlChannel) resolveGroup(callID uint16, addrSSI uint32) uint32 {
	c.mu.Lock()
	gssi := c.callGroups[callID]
	c.mu.Unlock()
	if gssi != 0 {
		return gssi
	}
	return addrSSI
}

// rememberCallSource records the call-identifier → calling/transmitting party
// (source ISSI) mapping learned from a party-bearing PDU (D-SETUP calling party,
// D-TX-GRANTED transmitting party), so a later party-less PDU on the same call
// (a D-CONNECT, a follow-on grant addressed only by call identifier) can restore
// the source. No-op for a zero SSI.
func (c *ControlChannel) rememberCallSource(callID uint16, ssi uint32) {
	if ssi == 0 {
		return
	}
	c.mu.Lock()
	if c.callSrc == nil {
		c.callSrc = make(map[uint16]uint32)
	}
	c.callSrc[callID] = ssi
	c.mu.Unlock()
}

// resolveCallSource returns the calling/transmitting party (source ISSI) learned
// for a call identifier, or 0 when none is known.
func (c *ControlChannel) resolveCallSource(callID uint16) uint32 {
	c.mu.Lock()
	ssi := c.callSrc[callID]
	c.mu.Unlock()
	return ssi
}

// forgetCall drops a call-identifier mapping once its call has been released.
func (c *ControlChannel) forgetCall(callID uint16) {
	c.mu.Lock()
	delete(c.callGroups, callID)
	delete(c.callSrc, callID)
	c.mu.Unlock()
}

// individualsCap bounds the learned-individuals set so a long-running site cannot
// grow it without limit. A cell's active subscriber set is far smaller; once full
// the set stops learning new individuals (existing ones still classify).
const individualsCap = 8192

// noteIndividual records an SSI seen acting as a CMCE calling/transmitting party
// — always an individual radio. No-op for 0 or once the set is at capacity.
func (c *ControlChannel) noteIndividual(ssi uint32) {
	if ssi == 0 {
		return
	}
	c.mu.Lock()
	if c.individuals == nil {
		c.individuals = make(map[uint32]struct{})
	}
	if _, ok := c.individuals[ssi]; !ok && len(c.individuals) < individualsCap {
		c.individuals[ssi] = struct{}{}
	}
	c.mu.Unlock()
}

// isIndividual reports whether an SSI has been seen acting as a party (and is
// therefore an individual radio rather than a talkgroup GSSI).
func (c *ControlChannel) isIndividual(ssi uint32) bool {
	c.mu.Lock()
	_, ok := c.individuals[ssi]
	c.mu.Unlock()
	return ok
}

// fragMaxBits bounds the reassembly buffer (one-bit-per-byte). A control-channel
// TM-SDU is well under this; the cap only stops a runaway MAC-FRAG stream that
// never delivers a MAC-END from growing the buffer without limit.
const fragMaxBits = 2048

// fragMaxGapDibits bounds the dibit stream distance between successive pieces
// of one fragmented TM-SDU. Fragments continue in the following signalling
// opportunities of the same channel (§23.4.2), i.e. one TDMA frame apart on the
// MCCH (4 slots × 255 dibits = 1020), occasionally two frames when the
// frame-18 schedule displaces one — two frames plus grid jitter accepts all of
// that. What it rejects is a MAC-FRAG/MAC-END arriving later: that
// continuation belongs to a LATER transmission of a fragmented PDU whose own
// start fragment was lost, and splicing it onto the stale chain manufactures a
// corrupt L3 PDU (see abandonFragment's caller for why that corruption
// survives dedup). osmo-tetra-sq5bpf ages fragment slots out the same way
// (fragtimer > N203). The 4-5 Sep field splices (phantom D-NWRK-BROADCAST
// neighbour sites built from two transmissions of the rotating broadcast)
// arrived inside the old FOUR-frame window; two frames rejects every splice
// that lost a whole transmission's worth of pieces, and the slot checks on
// the chain's own timeslot (decodeDownlinkSlot, fragMissedSlotLocked) cover
// the tighter cases.
const fragMaxGapDibits = 2*4*255 + 2*fragGridJitterDibits

// fragGridJitterDibits is the tolerance around the 255-dibit slot grid within
// which an NCDB position still counts as the same slot: the detector's
// correlation lead can slip a couple of dibits between bursts on a marginal
// carrier.
const fragGridJitterDibits = 3

// onSameTimeslot reports whether a dibit-stream delta from a fragment
// chain's last piece lands on that piece's timeslot: a whole number of TDMA
// frames (± fragGridJitterDibits). Real slots of the chain's control channel
// — the only places a continuation can arrive, and the only places its loss
// can hide — are there. Another timeslot is another channel (§23.4.3.1.1
// scopes reconstruction to "this control channel"), and the NCDB detector's
// spurious off-grid correlator emits (tolerance-2 matches inside burst
// payloads, e.g. at +92/+163 dibits on the 4 Sep field captures) are not
// slots at all; neither may count as a continuation opportunity or as
// decode-failure evidence.
func onSameTimeslot(delta int) bool {
	r := delta % tdmaFrameDibits
	if r < 0 {
		r += tdmaFrameDibits
	}
	return r <= fragGridJitterDibits || r >= tdmaFrameDibits-fragGridJitterDibits
}

// aachClassifyMaxErrs is the maximum Hamming distance at which a hard AACH
// decode's slot classification (control vs traffic) is TRUSTED. DecodeAACH's
// RM(30,14) maximum-likelihood search always returns the nearest codeword —
// random garbage typically lands at distance 4-6 (the sphere around some
// codeword: ~2^14 codewords in 2^30 words), so an unconfident "decode" is a
// coin-flip classification, not evidence. A genuine AACH at workable SNR
// decodes at 0-2 errors; at ≤2 the chance of garbage passing is ~0.7%
// (466·2^-16). Trusted-only classification gates the SCHPDUsFail counter and
// the fragment-chain integrity checks in decodeDownlinkSlot. (The soft-decision
// fallback in traffic.go uses its own, looser aachSoftMaxDist — that path also
// requires a routable traffic marker, a stronger content check.)
const aachClassifyMaxErrs = 2

// neighbourExpiry is how long a neighbour cell stays in the surfaced set (and
// the pending confirm-twice set) without reappearing in an accepted
// D-NWRK-BROADCAST. The broadcast rotates through the live list within a
// minute or two, so 30 minutes of absence — measured only while broadcasts
// keep arriving, never across a CC outage — means the BS no longer advertises
// the cell. Keeps a long session's "Neighbor sites" tracking the network's
// live list rather than accumulating every cell ever seen (the 4-5 Sep 10-hour
// field report's phantom pile-up).
const neighbourExpiry = 30 * time.Minute

// sbNCDBOffset maps a synchronisation burst's STS leading dibit onto the
// position the NCDB path reports for a normal burst in the same slot: the
// STS leads at slot dibit 107 of an SB, the normal training sequence at slot
// dibit 122 of an NDB (tables 9.7 / 9.9; the discontinuous bursts of tables
// 9.10 / 9.12 sit 15 dibits apart the same way). ndbBKN1Start and
// sbBSCHDibits encode the same geometry.
const sbNCDBOffset = 122 - 107

// tdmaFrameDibits is one TDMA frame: four 255-dibit timeslots (§9.3.4). A
// control channel occupies one timeslot, so its successive slots are a frame
// apart.
const tdmaFrameDibits = 4 * 255

// seenSlotsWindow bounds how far back seenSlots remembers: a continuation is
// never accepted further than fragMaxGapDibits from its chain's last piece,
// so older entries can never be queried.
const seenSlotsWindow = fragMaxGapDibits + 255

// seenSlotsMax caps seenSlots against a pathological burst of correlator
// emits (each real slot plus a few spurious hits is the normal load).
const seenSlotsMax = 256

// noteSlotSeenLocked records a received downlink burst at NCDB-equivalent
// stream position pos and forgets entries no continuation can still query.
// Callers hold mu.
func (c *ControlChannel) noteSlotSeenLocked(pos int) {
	c.seenSlots = append(c.seenSlots, pos)
	newest := pos
	for _, p := range c.seenSlots {
		newest = max(newest, p)
	}
	kept := c.seenSlots[:0]
	for _, p := range c.seenSlots {
		if p >= newest-seenSlotsWindow {
			kept = append(kept, p)
		}
	}
	if len(kept) > seenSlotsMax {
		kept = append(kept[:0], kept[len(kept)-seenSlotsMax:]...)
	}
	c.seenSlots = kept
}

// slotSeenLocked reports whether a burst was received within
// fragGridJitterDibits of NCDB-equivalent position pos. Callers hold mu.
func (c *ControlChannel) slotSeenLocked(pos int) bool {
	for _, p := range c.seenSlots {
		if d := p - pos; d >= -fragGridJitterDibits && d <= fragGridJitterDibits {
			return true
		}
	}
	return false
}

// fragMissedSlotLocked reports whether a slot of ch's control channel
// passed between the chain's last piece and the slot being decoded without a
// burst being received at all. §23.4.3.1.1 b) ii) discards a partial TM-SDU
// when the MS "fails to decode an SCH MAC block on this control channel";
// decodeDownlinkSlot catches a slot that arrived and failed, but a burst
// whose training sequence was not detected emits no slot, so without this a
// MAC-END one frame later spliced straight across the lost continuation.
// The chain's control channel is its last piece's timeslot, one TDMA frame
// apart. A missing burst there is a miss, not silence: in continuous
// transmission the BS sends a normal or sync burst in every unused slot of
// the main carrier (§9.4.5.1), and under carrier sharing a common control
// slot is sent in every frame (§23.3.2.1). Under MCCH sharing slot 1 is
// silent in other BSs' reserved frames (§23.3.2.2; reconstruction then only
// looks at this BS's reserved frames, §23.4.3.1.4), which GT does not track,
// so the check is skipped there.
// Callers hold mu.
func (c *ControlChannel) fragMissedSlotLocked(ch *fragChain) bool {
	if c.mcchSharing {
		return false
	}
	for p := ch.lastPos + tdmaFrameDibits; p < c.curSlotPos-fragGridJitterDibits; p += tdmaFrameDibits {
		if !c.slotSeenLocked(p) {
			return true
		}
	}
	return false
}

// fragChain is one control channel's TM-SDU reassembly. resource is the
// start fragment's MAC-RESOURCE context (address + channel allocation),
// needed to act on the reassembled L3 CMCE PDU because MAC-FRAG/MAC-END carry
// no address of their own; tmsdu accumulates the pieces (bounded by
// fragMaxBits); lastPos is the stream position of the most recent piece,
// which also names the chain's timeslot (onSameTimeslot). active marks a
// reassembly in progress; it is cleared on reassembly, abandon or resync.
type fragChain struct {
	active   bool
	resource MACResource
	tmsdu    []byte
	lastPos  int
}

// fragChainAtLocked returns the in-progress chain on the timeslot of stream
// position pos, or nil. Chains are kept one per timeslot (stashFragment), so
// at most one matches. Callers hold mu.
func (c *ControlChannel) fragChainAtLocked(pos int) *fragChain {
	for i := range c.fragChains {
		if ch := &c.fragChains[i]; ch.active && onSameTimeslot(pos-ch.lastPos) {
			return ch
		}
	}
	return nil
}

// stashFragment records a start-fragment MAC-RESOURCE's partial TM-SDU and its
// resource context so a following MAC-END can reassemble the complete L3 PDU.
// It replaces any incomplete chain on the same control channel (§23.4.3.1.1
// b) i): a start of fragmentation "on this control channel" discards the
// previous partial TM-SDU) and leaves the other timeslots' chains alone.
func (c *ControlChannel) stashFragment(m MACResource, partial []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.fragChainAtLocked(c.curSlotPos)
	if ch == nil {
		// A free entry, else the one whose last piece is oldest (with one
		// chain per timeslot all four can only be busy if one has gone stale).
		ch = &c.fragChains[0]
		for i := range c.fragChains {
			cand := &c.fragChains[i]
			if !cand.active {
				ch = cand
				break
			}
			if cand.lastPos < ch.lastPos {
				ch = cand
			}
		}
	}
	ch.resource = m
	ch.tmsdu = append(ch.tmsdu[:0], partial...)
	ch.active = true
	ch.lastPos = c.curSlotPos
}

// fragChainAdjacentLocked reports whether the slot being decoded is close
// enough in the dibit stream to ch's previous piece for a MAC-FRAG/MAC-END in
// it to be that chain's continuation (fragChainAtLocked already put it on the
// chain's timeslot). A negative delta is a stream discontinuity (resync
// baseline jump) and never adjacent. Callers hold mu.
func (c *ControlChannel) fragChainAdjacentLocked(ch *fragChain) bool {
	delta := c.curSlotPos - ch.lastPos
	return delta >= 0 && delta <= fragMaxGapDibits
}

// dropFragmentLocked abandons ch's reassembly. Callers hold mu.
func (c *ControlChannel) dropFragmentLocked(ch *fragChain) {
	ch.active = false
	ch.tmsdu = ch.tmsdu[:0]
	ch.resource = MACResource{}
}

// abandonFragment drops the TM-SDU reassembly in progress on the timeslot of
// stream position pos (if any), logging why. Used when continuity is broken —
// an undecoded slot of the chain's control channel — because a spliced
// reassembly around a lost block parses as a plausible corrupt L3 PDU.
func (c *ControlChannel) abandonFragment(pos int, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch := c.fragChainAtLocked(pos); ch != nil {
		c.abandonFragmentLocked(ch, reason)
	}
}

// abandonFragmentLocked drops ch's reassembly, counting and logging it.
// Callers hold mu.
func (c *ControlChannel) abandonFragmentLocked(ch *fragChain, reason string) {
	if !ch.active {
		return
	}
	c.dropFragmentLocked(ch)
	if c.debug {
		c.statsMu.Lock()
		c.stats.FragAbandons++
		c.statsMu.Unlock()
	}
	c.log.Debug("tetra: abandoning TM-SDU fragment reassembly — awaiting rebroadcast (continuity guard, not a parse error)",
		"reason", reason)
}

// fragMissedSlotReason is the abandon reason logged when fragMissedSlotLocked
// fires.
const fragMissedSlotReason = "control-channel slot missed mid-reassembly (no burst detected)"

// appendFragment appends a MAC-FRAG continuation to the TM-SDU in progress on
// the slot's timeslot. A no-op when that control channel has no start
// fragment in progress; a stream that would exceed fragMaxBits, or a
// continuation that is not stream-adjacent to the chain's previous piece,
// drops the chain rather than splicing.
func (c *ControlChannel) appendFragment(payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.fragChainAtLocked(c.curSlotPos)
	if ch == nil {
		return
	}
	if !c.fragChainAdjacentLocked(ch) || len(ch.tmsdu)+len(payload) > fragMaxBits {
		c.dropFragmentLocked(ch)
		return
	}
	if c.fragMissedSlotLocked(ch) {
		c.abandonFragmentLocked(ch, fragMissedSlotReason)
		return
	}
	ch.tmsdu = append(ch.tmsdu, payload...)
	ch.lastPos = c.curSlotPos
}

// takeFragment parses a MAC-END block, appends its payload to the TM-SDU in
// progress on the slot's timeslot, returns the reassembled TM-SDU (a fresh
// slice), the start fragment's MAC-RESOURCE context and the MAC-END's channel
// allocation (nil when it carries none), and clears that chain. The block is
// parsed here, under the chain's encryption state, because a MAC-END's
// allocation and payload offset depend on it (see parseMACFragment). ok is
// false for a stray MAC-END with no start fragment in progress on its control
// channel, an over-length reassembly, or a MAC-END that is not stream-adjacent
// to the chain's previous piece (its own start fragment was lost — splicing it
// onto the stale chain would manufacture a corrupt L3 PDU, and attribute its
// allocation to the wrong addressee).
func (c *ControlChannel) takeFragment(block []byte) (MACResource, []byte, *ChannelAllocation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.fragChainAtLocked(c.curSlotPos)
	if ch == nil {
		return MACResource{}, nil, nil, false
	}
	defer c.dropFragmentLocked(ch)
	if !c.fragChainAdjacentLocked(ch) {
		return MACResource{}, nil, nil, false
	}
	payload, alloc := parseMACFragment(block, ch.resource.Encrypted)
	if len(ch.tmsdu)+len(payload) > fragMaxBits {
		return MACResource{}, nil, nil, false
	}
	if c.fragMissedSlotLocked(ch) {
		c.abandonFragmentLocked(ch, fragMissedSlotReason)
		return MACResource{}, nil, nil, false
	}
	sdu := make([]byte, 0, len(ch.tmsdu)+len(payload))
	sdu = append(sdu, ch.tmsdu...)
	sdu = append(sdu, payload...)
	return ch.resource, sdu, alloc, true
}

// releaseDedupWindow is how long repeated releases for the same group are
// suppressed after one was published. The SwMI's retransmissions of a call's
// D-RELEASE/D-DISCONNECT all land within a few seconds of the first; a release
// belonging to a genuinely NEW call is always preceded by that call's grant,
// which clears the group's entry (publishGrant), so the window can be generous
// without swallowing a real teardown.
const releaseDedupWindow = 5 * time.Second

// publishRelease emits a KindCallRelease so the engine ends the active call for
// this talkgroup at once, rather than waiting out the voice hangtime/no-voice
// timers. No-op without a bus or a resolvable group. Retransmitted releases for
// the same group inside releaseDedupWindow are suppressed (see releaseSeen).
func (c *ControlChannel) publishRelease(gssi uint32, cause uint8) {
	if c.bus == nil || gssi == 0 {
		return
	}
	now := c.now()
	c.mu.Lock()
	if last, seen := c.releaseSeen[gssi]; seen && now.Sub(last) < releaseDedupWindow {
		c.mu.Unlock()
		return
	}
	if c.releaseSeen == nil {
		c.releaseSeen = make(map[uint32]time.Time)
	}
	c.releaseSeen[gssi] = now
	// Opportunistic age-prune so the map can't grow unbounded on a busy site.
	for k, t := range c.releaseSeen {
		if now.Sub(t) >= releaseDedupWindow {
			delete(c.releaseSeen, k)
		}
	}
	c.mu.Unlock()
	c.bus.Publish(events.Event{
		Kind: events.KindCallRelease,
		Payload: trunking.CallRelease{
			System:  c.systemName,
			GroupID: gssi,
			Reason:  trunking.EndReasonReleased,
			At:      c.now(),
		},
	})
	c.log.Debug("tetra: call release",
		"system", c.systemName, "group", gssi, "cause", cause)
	c.evictGrantSeen(gssi)
}

// evictGrantSeen drops the dedup entries for a released group so the next grant
// addressed to it (a genuinely new call) is announced immediately rather than
// being swallowed as a rebroadcast of the call that just ended. The talker-log
// dedup for that group is cleared alongside, so the next call's first talker is
// logged even if it happens to be the same source SSI.
func (c *ControlChannel) evictGrantSeen(dst uint32) {
	if dst == 0 {
		return
	}
	c.mu.Lock()
	for k := range c.grantSeen {
		if k.dst == dst {
			delete(c.grantSeen, k)
		}
	}
	delete(c.lastTalker, dst)
	c.mu.Unlock()
}

// observeMLESubsystem logs the MLE-subsystem PDUs GT recognises but does not
// yet field-parse: D-NEW-CELL (an MS being commanded to a new cell during
// announced re-selection), D-PREPARE-FAIL, D-RESTORE-FAIL, D-CHANNEL-RESPONSE
// and D-NWRK-BROADCAST-EXTENSION. Neither reference decoder (osmo-tetra-sq5bpf,
// tetra-kit) parses their contents — both only name the type — so per the
// fabricated-SmartNet / #764/#771 discipline GT surfaces the occurrence plus
// the raw TL-SDU hex (enough to pin the field layout from a field report the
// day one shows up on air) instead of shipping a spec-only parse no decoder
// corroborates. D-NWRK-BROADCAST and D-RESTORE-ACK are handled by their real
// parsers in ingestResourceTMSDU and are skipped here.
func (c *ControlChannel) observeMLESubsystem(tl []byte) {
	t, ok := ParseMLESubsystemType(tl)
	if !ok || t == mlePDUTypeDNwrkBroadcast || t == mlePDUTypeDRestoreAck {
		return
	}
	c.log.Debug("tetra: mle subsystem pdu",
		"system", c.systemName,
		"pdu", mleSubsystemPDUName(t),
		"tl_sdu_hex", packBitsHex(tl))
}

// handleMM acts on an MM-protocol TL-SDU. D-ATTACH/DETACH GROUP IDENTITY — the
// SwMI assigning (or revoking) group memberships to the addressed MS — is
// decoded in full: each attachment logs and publishes a KindAffiliation (the
// TETRA analogue of the P25 Group Affiliation Response feed, ISSI→GSSI), each
// detachment logs. Every other MM PDU type (location updates, OTAR,
// enable/disable, …) is surfaced by name at debug so registration activity is
// visible in the log without a parser for each.
func (c *ControlChannel) handleMM(m MACResource, tl []byte) {
	t, ok := ParseMMPDUType(tl)
	if !ok {
		return
	}
	issi := m.Address.SSI
	if t != MMDAttachDetachGroupIdentity {
		c.log.Debug("tetra: mm pdu",
			"system", c.systemName, "pdu", t.String(), "issi", issi)
		return
	}
	ad, ok := ParseDAttachDetachGroupIdentity(tl)
	if !ok {
		return
	}
	if len(ad.Groups) == 0 {
		c.log.Debug("tetra: d-attach/detach group identity with no group elements",
			"system", c.systemName, "issi", issi,
			"detach_all_attach", ad.DetachAllAttach)
		return
	}
	for _, g := range ad.Groups {
		if g.Detach {
			c.log.Info("tetra: group detach",
				"system", c.systemName,
				"issi", issi,
				"gssi", g.GSSI,
				"reason_raw", g.DetachReason,
				"detach_all_attach", ad.DetachAllAttach)
			continue
		}
		args := []any{
			"system", c.systemName,
			"issi", issi,
			"gssi", g.GSSI,
			"lifetime_raw", g.Lifetime,
			"class_of_usage_raw", g.ClassOfUsage,
			"detach_all_attach", ad.DetachAllAttach,
		}
		if g.HasExtension {
			args = append(args, "mcc", g.MCC, "mnc", g.MNC)
		}
		if g.HasVGSSI {
			args = append(args, "vgssi", g.VGSSI)
		}
		c.log.Info("tetra: group attach", args...)
		if c.bus != nil && issi != 0 && g.GSSI != 0 {
			c.bus.Publish(events.Event{
				Kind: events.KindAffiliation,
				Payload: trunking.Affiliation{
					System:   c.systemName,
					Protocol: "tetra",
					SourceID: issi,
					GroupID:  g.GSSI,
					Response: trunking.AffiliationAccepted,
					At:       c.now(),
				},
			})
		}
	}
}

// publishTalker emits a KindCallTalker so the engine backfills the current
// transmitting party's SSI onto the active call for this talkgroup.
func (c *ControlChannel) publishTalker(gssi, src uint32) {
	if c.bus == nil || gssi == 0 || src == 0 {
		return
	}
	if gssi == src {
		// The transmitting party equals the call's own identity — impossible for a
		// real call (you can't call yourself). This is an INDIVIDUAL (point-to-point)
		// call whose called-party ISSI GT is tracking as a phantom "group"; the
		// D-TX-GRANTED then names that same radio as the party. Learn it as an
		// individual and drop the self-referential source update rather than emit
		// "tg=X src=X" (the "call source update tg==src" a TETRA operator reported).
		// Fully modelling both parties of a direct call needs the CMCE
		// communication-type field and a labelled capture to validate.
		c.noteIndividual(src)
		c.log.Debug("tetra: suppressing self-referential talker (individual call)",
			"system", c.systemName, "ssi", src)
		return
	}
	c.bus.Publish(events.Event{
		Kind: events.KindCallTalker,
		Payload: trunking.CallTalker{
			System:   c.systemName,
			GroupID:  gssi,
			SourceID: src,
			At:       c.now(),
		},
	})
	// Log only on a talker change, not on every D-TX-GRANTED rebroadcast — the
	// event above already fired for the engine. See lastTalker.
	c.mu.Lock()
	changed := c.lastTalker[gssi] != src
	if changed {
		if c.lastTalker == nil {
			c.lastTalker = make(map[uint32]uint32)
		}
		c.lastTalker[gssi] = src
	}
	c.mu.Unlock()
	if changed {
		c.log.Debug("tetra: call talker",
			"system", c.systemName, "group", gssi, "src", src)
	}
}

// noteActivity stamps the control-channel heartbeat with the current time.
// Called from the decode path on every successful CC recovery (sync burst,
// SYSINFO, grant) so CheckStale can tell a live carrier from a silent one.
// Lock-free (atomic) so it adds no contention to the hot path.
func (c *ControlChannel) noteActivity() {
	c.lastActivityNano.Store(c.now().UnixNano())
}

// notePayloadActivity stamps the payload heartbeat: a CRC-clean SCH block
// proves the whole SCH decode chain (AFC residual, colour code, FEC, CRC) is
// healthy, which a surviving BSCH alone does not (see lastPayloadNano). A
// payload decode is also ordinary activity, so the plain heartbeat is stamped
// too.
func (c *ControlChannel) notePayloadActivity() {
	c.lastPayloadNano.Store(c.now().UnixNano())
	c.noteActivity()
}

// LastPayloadNano returns the Unix-nano timestamp of the most recent
// CRC-clean SCH payload decode, or 0 before the first. A lock-free atomic
// read for the pipeline's payload-drought check (the "locked but deaf"
// escape: sync bursts decoding, zero SCH for a long budget).
func (c *ControlChannel) LastPayloadNano() int64 {
	return c.lastPayloadNano.Load()
}

// CheckStale declares the control channel lost (publishes cc.lost via MarkLost)
// when it is locked but has decoded nothing for longer than timeout. This is the
// watchdog the cchunt supervisor needs to leave StateLocked and re-hunt when the
// carrier genuinely goes silent — TETRA's maybeLock is edge-triggered and never
// re-affirms a steady lock, so without this a dead carrier would never surface a
// cc.lost. A no-op until the first decode (lastActivity==0), while unlocked, or
// while activity is fresh, so a healthy carrier (sync burst every ~1 s) never
// trips it.
func (c *ControlChannel) CheckStale(now time.Time, timeout time.Duration) {
	last := c.lastActivityNano.Load()
	if last == 0 {
		return
	}
	silent := now.Sub(time.Unix(0, last))
	if silent <= timeout {
		return
	}
	c.markLostAt(now, "no sync burst or signalling decoded",
		"silent_for", silent.Round(100*time.Millisecond), "timeout", timeout)
}

// NeedsResync reports whether the control-channel heartbeat is older than
// timeout, i.e. no sync burst / SYSINFO / grant has decoded for that long — a
// wall-clock heartbeat-age predicate. The pipeline's DSP re-acquire no longer
// triggers off wall-clock age (it uses a processed-signal budget in
// tetraPipeline.checkResync, immune to CPU starvation); this predicate is retained
// as a tested heartbeat-age helper.
//
// Like CheckStale it is a lock-free atomic read of the heartbeat and is a no-op
// before the first decode (lastActivity==0). Deliberately independent of the
// locked flag: MarkLost never clears the heartbeat, so a stale locked OR
// already-lost channel both keep asking for a reacquire until the carrier
// returns — bounding the recovery tail the cchunt same-frequency guard would
// otherwise leave running for tens of seconds.
func (c *ControlChannel) NeedsResync(now time.Time, timeout time.Duration) bool {
	last := c.lastActivityNano.Load()
	if last == 0 {
		return false
	}
	return now.Sub(time.Unix(0, last)) > timeout
}

// LastActivityNano returns the Unix-nano timestamp of the most recent decode
// (sync burst / SYSINFO / grant), or 0 before the first decode. A lock-free
// atomic read, exposed so the pipeline can tell whether a decode has landed
// since its previous DSP resync: a resync that is not followed by any decode
// did not reacquire, so the pipeline backs off instead of resetting the symbol
// timing to centre every window (the self-perpetuating resync loop that shows
// up as heavy DSP resync under concurrent-call CPU load).
func (c *ControlChannel) LastActivityNano() int64 {
	return c.lastActivityNano.Load()
}

// lockIdentityConfirmThreshold is how many CONSECUTIVE BSCH decodes must agree
// on a changed cell identity before an already-locked channel adopts it. Same
// rationale as colourConfirmThreshold: the BSCH FEC can mis-correct a marginal
// burst to a valid-but-wrong codeword, and MCC/MNC come from the same 60-bit
// payload — one such burst must not rewrite the site identity. The first lock
// stays immediate (there is nothing to protect yet), and a genuine identity
// change (e.g. an LA rehome) confirms in ~2 s at the ~1/s BSCH cadence.
const lockIdentityConfirmThreshold = 2

func (c *ControlChannel) maybeLock(s LockState) {
	c.noteActivity()
	c.mu.Lock()
	// A real-air BSCH names the network (MCC/MNC) but carries no location
	// area; that arrives in D-MLE-SYSINFO (confirmSysInfoLALocked). Complete an
	// LA-less candidate for the same network with the SYSINFO-learned LA, so a
	// steady stream of BSCHs agrees with the completed identity instead of
	// voting to strip the LA again, and a re-lock after a loss announces it.
	sameNetwork := c.last.MCC == 0 || (s.MCC == c.last.MCC && s.MNC == c.last.MNC)
	if c.sysLAKnown && s.LocationArea == 0 && s.MCC != 0 && sameNetwork {
		s.LocationArea = c.sysLA
	}
	if c.locked && c.last == s {
		c.pendingLockVotes = 0 // agreement with the active identity breaks any pending streak
		c.mu.Unlock()
		return
	}
	// Preserve previously-learned MCC/MNC/LA if the new state has none.
	if c.locked && s.MCC == 0 && c.last.MCC != 0 {
		s.MCC = c.last.MCC
		s.MNC = c.last.MNC
		s.LocationArea = c.last.LocationArea
		if c.last == s {
			c.pendingLockVotes = 0
			c.mu.Unlock()
			return
		}
	}
	// An identity CHANGE on a locked channel needs consecutive corroboration;
	// a single CRC-passing but FEC-mis-corrected BSCH must not rewrite it.
	if c.locked {
		if c.pendingLock == s && c.pendingLockVotes > 0 {
			c.pendingLockVotes++
		} else {
			c.pendingLock = s
			c.pendingLockVotes = 1
		}
		if c.pendingLockVotes < lockIdentityConfirmThreshold {
			c.log.Debug("tetra: cc identity change pending confirmation",
				"freq", s.FrequencyHz, "mcc", s.MCC, "mnc", s.MNC, "la", s.LocationArea,
				"active_mcc", c.last.MCC, "active_mnc", c.last.MNC, "system", c.systemName)
			c.mu.Unlock()
			return
		}
		c.pendingLockVotes = 0
	}
	// A different network on this carrier makes the SYSINFO-learned LA stale;
	// the new cell's SYSINFO re-confirms it within a couple of multiframes.
	if c.last.MCC != 0 && s.MCC != 0 && (s.MCC != c.last.MCC || s.MNC != c.last.MNC) {
		c.sysLAKnown = false
		c.pendingLAVotes = 0
	}
	c.locked = true
	c.last = s
	c.bus.Publish(events.Event{Kind: events.KindCCLocked, Payload: s})
	// "la" is printed only once a location area has decoded: the first lock
	// lands on a BSCH, before any SYSINFO, and printing la=0 there reads as
	// the cell's LA (#1321). "tetra cc location area learned" follows.
	args := []any{"freq", s.FrequencyHz, "mcc", s.MCC, "mnc", s.MNC}
	if s.LocationArea != 0 || c.sysLAKnown {
		args = append(args, "la", s.LocationArea)
	}
	c.log.Info("tetra cc locked", append(args, "system", c.systemName)...)
	c.mu.Unlock()

	// Surface the decoded single-cell identity (MCC/MNC/LA + colour) to the live
	// systems API, mirroring P25's publishSiteUpdate. Published after releasing mu
	// because TopologySnapshot takes the lock itself. Edge-triggered like the lock
	// transition above, so a steady lock publishes once per identity change.
	c.publishSiteIdentity()
}

// A weak cell that the sync burst's FEC can still decode now and then locks,
// goes silent past the stale timeout, loses the lock, and locks again: on the
// #1321 reporter's weakest cell nine times in ten minutes. Each lock is real
// (a CRC-valid sync burst), so nothing is wrong with locking; but nothing told
// the operator the cell was too weak to hold. The "iq power very low" WARN
// stays quiet for a channel that decodes at all, and the lock / lost INFO pairs
// read like ordinary churn. noteLossLocked counts losses per cell and WARNs
// once lockFlapLosses have happened within lockFlapWindow, then at most every
// lockFlapWarnInterval.
const (
	lockFlapLosses       = 3
	lockFlapWindow       = 10 * time.Minute
	lockFlapWarnInterval = 30 * time.Minute
)

// noteLossLocked records a lock loss at now and reports whether the
// "lock keeps dropping" WARN is due, with the loss count in the window.
// Caller holds c.mu.
func (c *ControlChannel) noteLossLocked(now time.Time) (warn bool, losses int) {
	keep := c.lossTimes[:0]
	for _, t := range c.lossTimes {
		if now.Sub(t) < lockFlapWindow {
			keep = append(keep, t)
		}
	}
	c.lossTimes = append(keep, now)
	losses = len(c.lossTimes)
	if losses < lockFlapLosses {
		return false, losses
	}
	if !c.flapWarnedAt.IsZero() && now.Sub(c.flapWarnedAt) < lockFlapWarnInterval {
		return false, losses
	}
	c.flapWarnedAt = now
	return true, losses
}

// MarkLost publishes cc.lost and resets the locked flag. CheckStale calls this
// when a locked control channel has gone silent past the staleness timeout, so
// the cchunt supervisor leaves StateLocked and re-hunts. Idempotent while
// already unlocked.
func (c *ControlChannel) MarkLost() {
	c.markLost("declared lost by the decode pipeline")
}

// MarkLostReason is MarkLost with the caller's reason on the "tetra cc lost"
// log line (e.g. the pipeline's payload-drought escalation).
func (c *ControlChannel) MarkLostReason(reason string) {
	c.markLost(reason)
}

// markLost drops the lock, publishes cc.lost and writes the "tetra cc lost"
// line that pairs with "tetra cc locked". The stale watchdog used to drop the
// lock with no log line at all, so a weak cell that fell silent for a few
// seconds and came back showed "tetra cc locked" over and over with nothing
// between the lines to say the lock had been lost (#1321).
func (c *ControlChannel) markLost(reason string, attrs ...any) {
	c.markLostAt(c.now(), reason, attrs...)
}

func (c *ControlChannel) markLostAt(now time.Time, reason string, attrs ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.locked {
		return
	}
	c.locked = false
	// A stale pending identity must not corroborate a burst decoded after the
	// loss; a fresh first lock adopts immediately anyway.
	c.pendingLockVotes = 0
	c.bus.Publish(events.Event{Kind: events.KindCCLost, Payload: c.last})
	// Nothing is being decoded any more: every traffic run in progress ends.
	c.publishTraffic(c.traffic.endAll(trunking.TrafficEndControlLost))
	args := []any{"freq", c.last.FrequencyHz, "mcc", c.last.MCC, "mnc", c.last.MNC}
	if c.last.LocationArea != 0 || c.sysLAKnown {
		args = append(args, "la", c.last.LocationArea)
	}
	args = append(args, "system", c.systemName, "reason", reason)
	c.log.Info("tetra cc lost", append(args, attrs...)...)

	if warn, losses := c.noteLossLocked(now); warn {
		// Whether the cell's broadcasts ever decoded says how weak it is: a
		// sync burst survives a margin that its SYSINFO (and every grant
		// and call on the cell) does not.
		readBroadcasts := c.sysInfoSet || c.sysInfoExtSet
		hint := "the cell is too weak to hold a lock: its sync bursts decode only now and then"
		if !readBroadcasts {
			hint += "; none of its broadcasts (SYSINFO) has decoded, so its location area is unknown and its calls cannot be followed"
		}
		hint += ". Raise the gain or improve the antenna for this cell"
		c.log.Warn("tetra cc lock keeps dropping — "+hint,
			"freq", c.last.FrequencyHz, "mcc", c.last.MCC, "mnc", c.last.MNC,
			"system", c.systemName,
			"losses", losses, "window", lockFlapWindow,
			"sysinfo_decoded", readBroadcasts)
	}
}

// ResyncReset drops the dibit-domain synchronisation state so the next Process
// call rebuilds it from a fresh baseline. It is called immediately after the
// receiver's Reset (which restarts its dibit index at 0) so the two stay in
// step: processState indexes its rolling SB buffer by ABSOLUTE dibit index
// (bufBase, pendingSTS), so a receiver whose index jumped back to 0 while proc
// held a large bufBase would drive every future SB look-back into the
// "already trimmed" branch and never decode another sync burst. Nil-ing proc
// forces a clean lazy rebuild with the new baseIdx.
//
// Everything that makes re-lock fast is PRESERVED: the learned/confirmed colour
// code, the lock flag and cell identity, the channel configuration, the activity
// heartbeat, and the decode-health stats. Only the throwaway dibit-sync scratch
// (proc) and the soft-differential stash are cleared.
//
// Precondition: called on the same goroutine as Process (from
// tetraPipeline.Process, after rx.Process returns), so the unlocked proc read in
// Process never races this write; the mutex here guards proc and the pendingSoft
// stash against the other lock-holding accessors.
func (c *ControlChannel) ResyncReset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.proc = nil
	c.pendingSoft = c.pendingSoft[:0]
	c.pendingSoftBase = 0
	c.pendingSoftSet = false
	// A stream re-sync abandons every half-reassembled TM-SDU: its continuation
	// belonged to the pre-resync bit index and must not splice onto a fragment
	// decoded after the baseline jump.
	for i := range c.fragChains {
		c.dropFragmentLocked(&c.fragChains[i])
	}
	c.seenSlots = c.seenSlots[:0]
	// The receiver's dibit index starts again from zero.
	c.traffic.resync()
}
