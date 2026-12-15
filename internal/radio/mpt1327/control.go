package mpt1327

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// LockState is the payload of cc.locked / cc.lost events emitted by
// the MPT 1327 control-channel state machine.
type LockState struct {
	FrequencyHz uint32
	SystemID    uint16 // first AHYC's Function payload, when seen
	Prefix      uint8  // first valid codeword's prefix
}

// LockedFrequencyHz / LockedNAC make LockState satisfy
// trunking.LockedPayload so the cchunt supervisor's state machine
// recognises MPT 1327 lock events alongside the protocol-neutral
// P25 / DMR / NXDN / TETRA payloads. MPT 1327 doesn't have a
// P25-style NAC; the SystemID (from the first AHYC broadcast) is
// the closest per-site identifier and gets plumbed into the NAC
// slot. Without these methods, the supervisor's type-assertion on
// cc.locked silently drops the event and /api/v1/scanner never
// surfaces state=locked.
func (s LockState) LockedFrequencyHz() uint32 { return s.FrequencyHz }
func (s LockState) LockedNAC() uint16         { return s.SystemID }

// ControlChannel ingests MPT 1327 codewords from a single control
// channel, emits cc.locked the first time a valid Aloha (ALH) or
// AHYC broadcast arrives on a freshly-tuned device, and republishes
// GTC voice grants as events.KindGrant carrying a `trunking.Grant`
// payload with `Protocol = "mpt1327"`. Same shape as the Motorola /
// EDACS / LTR control channels.
type ControlChannel struct {
	// decoded counts codewords handed to Ingest (DecodedFrames). Atomic:
	// the control decoder reads it from its own goroutine.
	decoded atomic.Uint64

	bus        *events.Bus
	log        *slog.Logger
	systemName string
	freqHz     uint32
	resolver   Resolver
	now        func() time.Time

	// proc is the cross-call bit / alignment state the Process
	// adapter uses (see process.go). Lazily constructed on the
	// first Process call.
	proc *processState

	mu               sync.Mutex
	locked           bool
	last             LockState
	strictValidation bool
	bchMode          BCHMode
	cwscTolerance    int

	// confirmed counts the recognised Address codewords seen so far on a single
	// system; minConfirm is how many must arrive before a lock is trusted, and
	// confirmPrefix is the Prefix that run shares. minConfirm <= 0 means lock on
	// the first (the legacy / in-package-fixture default); the ccdecoder connector
	// raises it for production. The run must agree on one Prefix — the 7-bit system
	// field every Aloha/AhoyChan carries — so a single chance codeword, or two
	// inconsistent cross-protocol false parses of off-channel P25/DMR carriers
	// (a different prefix each time), can't declare an MPT 1327 lock.
	confirmed     int
	confirmPrefix uint8
	minConfirm    int
}

// SetMinConfirm sets how many recognised Address codewords must be ingested
// before the control channel publishes a lock. n <= 1 restores the legacy
// lock-on-first-codeword behaviour. The production default (set by the ccdecoder
// connector) is 2: a real control channel streams codewords continuously, so the
// extra confirmation costs negligible latency while removing single-codeword
// false locks.
func (c *ControlChannel) SetMinConfirm(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.minConfirm = n
}

// MinConfirm returns the configured confirmation threshold.
func (c *ControlChannel) MinConfirm() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.minConfirm
}

// noteConfirmation records one recognised Address codeword carrying the given
// Prefix and reports whether enough consistent ones have now arrived to trust a
// lock. A codeword whose Prefix matches the run in progress corroborates it; a
// new or changed Prefix restarts the count at one (this codeword), so an
// inconsistent burst of cross-protocol false parses never accumulates to a lock.
func (c *ControlChannel) noteConfirmation(prefix uint8) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	need := c.minConfirm
	if need < 1 {
		need = 1
	}
	if c.confirmed > 0 && prefix == c.confirmPrefix {
		c.confirmed++
	} else {
		c.confirmed, c.confirmPrefix = 1, prefix
	}
	return c.confirmed >= need
}

// SetStrictValidation toggles the strict frame-validity filter on
// the Ingest path. When enabled, codewords whose Kind falls
// outside the recognised opcode set (Aloha / Ahoy / AhoyChan /
// GoToChan / Ack / Disconnect / Data / Emergency) are silently
// dropped. The Process adapter already filters at the alignment
// layer; strict-mode tightens it further at Ingest time so PDUs
// from a misaligned-but-passing window still drop out.
func (c *ControlChannel) SetStrictValidation(strict bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.strictValidation = strict
}

// BCHMode selects how the Process adapter interprets the incoming
// bit stream:
//
//   - BCHOff: the adapter reads 38-bit information windows directly
//     from the wire and treats them as Codewords. Useful only for
//     synthesized test fixtures whose codewords are pre-stripped of
//     the FEC layer; explicit opt-out for operators feeding such
//     captures.
//
//   - BCHOn (default): the adapter reads 64-bit on-wire codewords, runs
//     them through the BCH(64,48,2) check + single-bit correction
//     in internal/radio/framing/bch_mpt1327.go, and extracts the
//     38-bit information field expected by the existing
//     CodewordFromBits parser. The 10-bit Op field that the
//     spec carries between Ident and Function isn't modelled by
//     this package and is dropped during extraction; the Kind
//     extracted from the upper 4 bits of Function (as
//     CodewordKind defines) still drives the state machine.
//
// Under BCHOn, the alignment search picks the first 64-bit
// window that passes BCH (much more selective than the 38-bit
// "recognised opcode" search), so live-air captures whose first
// few codewords carry bit errors still synchronise. Single-bit
// errors per codeword are corrected; uncorrectable codewords
// (≥ 2 bit errors in unfavourable positions) are dropped.
type BCHMode uint8

const (
	BCHOff BCHMode = iota
	BCHOn
)

// SetBCHMode toggles the BCH FEC layer on the Process adapter.
// See BCHMode for the trade-offs. The mode applies to every
// subsequent Process call; the Ingest entry point is unaffected
// (callers that pre-parse codewords don't go through this
// adapter).
func (c *ControlChannel) SetBCHMode(mode BCHMode) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bchMode = mode
}

// BCHMode returns the configured BCHMode.
func (c *ControlChannel) BCHMode() BCHMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bchMode
}

// ParseBCHMode maps a config / user-facing string into a BCHMode.
// Recognised values (case-insensitive): "" → BCHOn (the new default —
// 64-bit on-wire BCH(63, 38) decode); "off" / "false" / "0" → BCHOff
// (legacy 38-bit pre-stripped codeword path, explicit opt-out for
// pre-stripped fixtures); "on" / "true" / "1" → BCHOn. Unknown
// strings return BCHOn with `ok = false`.
func ParseBCHMode(s string) (BCHMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return BCHOn, true
	case "off", "false", "0":
		return BCHOff, true
	case "on", "true", "1":
		return BCHOn, true
	default:
		return BCHOn, false
	}
}

// SetCWSCTolerance sets the Hamming-distance threshold the Process
// adapter uses when searching the bit stream for the 16-bit Codeword
// Synchronisation Code. Range: 0 (exact match — useful for
// synthesized fixtures whose CWSC is bit-perfect) to a small positive
// integer. Values >= cwscBits are silently clamped to cwscBits-1 since
// matching every window is never useful. The default (set by New) is
// cwscDefaultMaxErrors = 2.
func (c *ControlChannel) SetCWSCTolerance(n int) {
	if n < 0 {
		n = 0
	}
	if n >= cwscBits {
		n = cwscBits - 1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cwscTolerance = n
}

// CWSCTolerance returns the configured CWSC Hamming-distance threshold.
func (c *ControlChannel) CWSCTolerance() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cwscTolerance
}

// ParseCWSCTolerance maps a config / user-facing string into a CWSC
// Hamming-distance tolerance. Recognised values (case-insensitive):
// "" → cwscDefaultMaxErrors (the new default — 2-bit tolerance,
// matching commercial MPT 1327 receivers); "0" / "exact" / "off" →
// 0 (exact-match for pre-stripped synthesized fixtures); a decimal
// integer string in [0, cwscBits-1] → that value. Unknown strings
// return cwscDefaultMaxErrors with `ok = false` so the connector
// can log the misconfiguration.
func ParseCWSCTolerance(s string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return cwscDefaultMaxErrors, true
	case "exact", "off", "false":
		return 0, true
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 || n >= cwscBits {
		return cwscDefaultMaxErrors, false
	}
	return n, true
}

// Options configure a ControlChannel.
type Options struct {
	Bus         *events.Bus
	Log         *slog.Logger
	SystemName  string
	FrequencyHz uint32
	Resolver    Resolver
	Now         func() time.Time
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
		bus:        opts.Bus,
		log:        log,
		systemName: opts.SystemName,
		freqHz:     opts.FrequencyHz,
		resolver:   opts.Resolver,
		now:        now,
		// cwscTolerance zero-values to 0 (exact-match) so direct
		// callers — primarily in-package unit tests with synthesized
		// fixtures — see the legacy behaviour. The ccdecoder connector
		// goes through ParseCWSCTolerance which maps the empty string
		// to cwscDefaultMaxErrors (2) for production paths.
	}
}

// codewordKindIsRecognised reports whether the Codeword's Kind
// matches one of the trunking-relevant opcodes the state machine
// acts on. Mirrors the Process adapter's alignment filter so
// SetStrictValidation can apply it on the Ingest path too.
func codewordKindIsRecognised(w Codeword) bool {
	if w.Type != TypeAddress {
		return false
	}
	switch w.Kind() {
	case KindAloha, KindAhoy, KindAhoyChan, KindGoToChan,
		KindAck, KindDisconnect, KindData, KindEmergency:
		return true
	}
	return false
}

// Ingest hands a single decoded codeword to the state machine. Real
// captures arrive via an upstream FFSK demod + BCH decoder; tests
// publish codewords directly.
func (c *ControlChannel) Ingest(w Codeword) {
	c.decoded.Add(1)
	c.mu.Lock()
	strict := c.strictValidation
	c.mu.Unlock()
	if strict && !codewordKindIsRecognised(w) {
		return
	}
	if w.Type != TypeAddress {
		// Data codewords carry short-message payloads we don't
		// follow at the trunking layer.
		return
	}
	// A recognised Address codeword is lock evidence; require minConfirm of them,
	// all sharing one Prefix, before trusting an Aloha / AhoyChan as a genuine
	// control channel.
	confirmed := false
	if codewordKindIsRecognised(w) {
		confirmed = c.noteConfirmation(w.Prefix)
	}
	switch w.Kind() {
	case KindAloha:
		if confirmed {
			c.maybeLock(LockState{
				FrequencyHz: c.freqHz,
				Prefix:      w.Prefix,
			})
		}
	case KindAhoyChan:
		if a, ok := w.AsAhoyChannel(); ok && confirmed {
			c.maybeLock(LockState{
				FrequencyHz: c.freqHz,
				SystemID:    a.System,
				Prefix:      w.Prefix,
			})
		}
	case KindGoToChan:
		if g, ok := w.AsGoToChannel(); ok {
			c.publishGrant(g)
		}
	}
}

func (c *ControlChannel) publishGrant(g GoToChannel) {
	if c.bus == nil {
		return
	}
	freq := uint32(0)
	if c.resolver != nil {
		if hz, err := c.resolver.Frequency(g.Channel); err == nil {
			freq = hz
		} else {
			c.log.Debug("mpt1327: band-plan resolution failed",
				"channel", g.Channel, "err", err)
		}
	}
	// MPT 1327 doesn't carry a single "talkgroup" the way the central-
	// CC trunked systems do — the called party is identified by
	// (Prefix, Ident). We surface Ident as GroupID so downstream
	// consumers (the engine, the recorder) get something useful, and
	// fold Prefix into the high 16 bits of GroupID for disambiguation
	// when Idents repeat across prefixes.
	groupID := uint32(g.Prefix)<<16 | uint32(g.Ident)
	c.bus.Publish(events.Event{
		Kind: events.KindGrant,
		Payload: trunking.Grant{
			System:      c.systemName,
			Protocol:    "mpt1327",
			GroupID:     groupID,
			FrequencyHz: freq,
			ChannelNum:  g.Channel,
			At:          c.now(),
		},
	})
	c.log.Debug("mpt1327: grant",
		"system", c.systemName,
		"prefix", g.Prefix, "ident", g.Ident,
		"channel", g.Channel, "freq_hz", freq)
}

func (c *ControlChannel) maybeLock(s LockState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.locked && c.last == s {
		return
	}
	c.locked = true
	c.last = s
	c.bus.Publish(events.Event{Kind: events.KindCCLocked, Payload: s})
	c.log.Info("mpt1327 cc locked",
		"freq", s.FrequencyHz, "sys", s.SystemID, "prefix", s.Prefix,
		"system", c.systemName)
}

// DecodedFrames counts the codewords this channel has decoded. The control
// decoder reads it to notice a locked control channel that has stopped
// decoding (issue #1487).
func (c *ControlChannel) DecodedFrames() uint64 { return c.decoded.Load() }

// MarkLost publishes cc.lost and resets the locked flag. The trunking
// engine's hunter calls this when the control channel goes silent.
func (c *ControlChannel) MarkLost() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.locked {
		return
	}
	c.locked = false
	c.bus.Publish(events.Event{Kind: events.KindCCLost, Payload: c.last})
}
