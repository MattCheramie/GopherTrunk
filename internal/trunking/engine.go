package trunking

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Engine is the central trunking state machine. It subscribes to
// events.KindGrant, looks up the talkgroup, dispatches to the voice pool
// (preempting lower-priority active calls when necessary), and emits
// events.KindCallStart / events.KindCallEnd.
//
// The engine deliberately knows nothing about the demod pipeline — it
// just tunes Voice devices and publishes structured events. Downstream
// consumers (the voice composer + recorder, the SQLite call log)
// subscribe to the CallStart / CallEnd events to do their work.
type Engine struct {
	bus        *events.Bus
	log        *slog.Logger
	pool       *VoicePool
	talkgroups *TalkgroupDB
	patches    *PatchRegistry
	holdAvoid  *holdAvoid
	timeout    time.Duration
	now        func() time.Time
	sub        *events.Subscription
	closeOnce  sync.Once
	// noVoiceSDROnce gates the actionable "no voice SDR" warning so
	// it logs once per Engine lifetime instead of once per grant.
	// Subsequent grants on an empty pool drop at DEBUG. Reset when
	// the engine is reconstructed (daemon reload / restart).
	noVoiceSDROnce sync.Once
	// noVoiceCoverageOnce gates the analogous warning for a pool that
	// has voice devices but none whose tuning window covers the grant
	// frequency — e.g. a wideband-only rig whose IQ window excludes the
	// repeater. Logged once, then DEBUG per grant.
	noVoiceCoverageOnce sync.Once

	// scanMode is read under modeMu so the API cockpit can flip it at
	// runtime without a daemon restart. HandleGrant takes a snapshot under
	// the read lock to avoid blocking the bus loop.
	modeMu   sync.RWMutex
	scanMode ScanMode
	// scanModes holds the systems that set their own scan mode
	// (trunking.systems[].scan_mode, issue #1476), by system name. A
	// system that is absent uses scanMode above. Guarded by modeMu: a
	// config reload replaces the whole map (SetSystemScanModes), and
	// SetScanMode never touches it.
	scanModes map[string]ScanMode

	// encModes / encFollows map a system name to its encrypted-call policy
	// (trunking.systems[].encrypted_calls). Per-system so an operator can
	// run "metadata" on one system and "follow" / "ignore" on another.
	// Read-only after NewEngine, so no lock; a system absent from the map
	// defaults to EncryptedFollow / defaultEncryptedMetadataFollow. Issue
	// #711.
	encModes   map[string]EncryptedMode
	encFollows map[string]time.Duration
	// encRechecks is the per-system encrypted_calls.recheck_ms, read-only
	// after NewEngine like encModes. encSeen remembers the transmissions
	// the encrypted-call policy has turned away in the last few seconds,
	// so the control channel's repeats of their grants are not followed
	// again (encrypted_memory.go, issue #1475); guarded by mu.
	encRechecks map[string]time.Duration
	encSeen     map[encryptedCallKey]encryptedCallMemory
	// dataModes is the per-system data_calls policy (issue #1429),
	// read-only after NewEngine like encModes. dataSeen remembers the data
	// grants metadata mode logged in the last dataGrantLogWindow, so a
	// repeating grant logs once; guarded by mu.
	dataModes map[string]DataMode
	dataSeen  map[dataGrantKey]time.Time

	// configuredKeys maps a system name to the set of encryption key IDs
	// the operator supplied for it (trunking.systems[].encryption_keys).
	// A call whose KeyID is in its system's set is "decryptable" — the
	// operator intends to capture / decode it — so the encrypted-call
	// policy exempts it and always follows it. Read-only after NewEngine,
	// so no lock. nil / empty for systems with no keys. Issue #711.
	configuredKeys map[string]map[uint16]bool

	mu        sync.Mutex
	calls     map[string]*ActiveCall // by device serial; mirror of pool.active for fast access
	synthetic map[string]*ActiveCall // by device serial; calls owned by external scanners (conv FM)
	// observed tracks every voice call the control channel has announced,
	// keyed by observedKey (system|talkgroup|timeslot), regardless of whether
	// a voice tuner is following it. It is the source for ObservedCalls, which
	// lets operator UIs show ALL talkgroups currently up on a system — not just
	// the few a tuner is decoding — so a single-voice-tuner rig no longer looks
	// like only one talkgroup is ever active. Entries refresh on the control
	// channel's repeated grant TSBKs and age out via runWatchdog once the call
	// drops. Guarded by mu, like calls/synthetic.
	observed map[string]*ActiveCall

	// knownRadios is the set of subscriber SSIs a grant has revealed to be an
	// individual radio, not a talkgroup: any grant's calling/transmitting party
	// (SourceID) and any Individual-addressed destination. It guards talkgroup
	// auto-discovery against the TETRA ordering race where a notification /
	// D-CONNECT addressed to the calling party is seen before that SSI is known
	// to be a radio (so it is published Individual=false) — which would otherwise
	// catalogue the radio ID as a phantom talkgroup. GSSIs and ISSIs never
	// overlap on a TETRA network, so an SSI seen as a radio is never a real
	// talkgroup. Bounded by knownRadiosCap; guarded by radiosMu.
	radiosMu    sync.Mutex
	knownRadios map[uint32]struct{}
	// pendingTETRADiscovery holds TETRA group SSIs seen exactly once as a
	// (non-individual, non-notification) group destination but not yet catalogued.
	// TETRA cannot flag a unit-to-unit call's destination as Individual on first
	// sight — a callee radio that never transmits is never revealed as one — so a
	// single such grant would leak the radio ISSI into the Talkgroups list and,
	// unlike a source-less notification, is never reactively retracted. A real
	// talkgroup recurs on the control channel; a one-off unit-to-unit callee does
	// not, so cataloguing is deferred until a TETRA group SSI is seen a SECOND time
	// (Emergency bypasses). Only TETRA is gated — P25/DMR carry explicit
	// individual-call opcodes, so their discovery is unchanged. Bounded by
	// pendingDiscoveryCap; guarded by radiosMu.
	pendingTETRADiscovery map[uint32]struct{}

	// held holds TETRA source-less notification grants for a short window before
	// they are allowed to spawn a call. On a group call the SwMI sends a
	// notification (SourceID==0, dst = the calling party's radio SSI — an
	// Energy-Economy wakeup page or a plain group-call notification) 50-400 ms
	// before the authoritative group grant. Spawning it immediately created a ghost
	// call + a WAV directory named after the radio ID, then tore it down when the
	// group grant superseded it (fragmented recordings, radio IDs leaking as
	// talkgroups). The hold lets the group grant arrive first and cancel the
	// notification; a notification never superseded is resolved at flush (dropped if
	// it targets a known radio, else allocated under a real GSSI). Keyed by physical
	// channel; guarded by mu.
	held map[channelKey]*heldGrant
	// splitTx mirrors EngineOptions.SplitPerTransmission — emit a per-transmission
	// segment on a TETRA talker change. Read-only after NewEngine.
	splitTx bool
	// heldFlush marshals an expired hold back onto the engine's single grant-
	// processing goroutine (the Run loop). The afterFunc timer fires on its own
	// goroutine, so it cannot call HandleGrant directly without racing Run; it
	// enqueues the channel key here instead. Buffered + non-blocking send so a
	// stalled/absent Run loop can never wedge a timer goroutine.
	heldFlush chan channelKey
	// afterFunc is time.AfterFunc, injectable so tests can drive the hold window
	// deterministically. Returns a *time.Timer whose Stop cancels a pending flush.
	afterFunc func(time.Duration, func()) *time.Timer
	// tetraIndividualHold is how long a TETRA source-less notification grant is
	// held for an authoritative group grant to supersede it. See
	// defaultTETRAIndividualHold for sizing.
	tetraIndividualHold time.Duration
}

// channelKey identifies a physical TETRA logical channel (carrier + timeslot on
// a system), the granularity at which exactly one call is in progress.
type channelKey struct {
	system string
	freq   uint32
	ts     uint8
}

// heldGrant is a TETRA individual grant parked in the hold window plus the timer
// that will flush it if no authoritative group grant supersedes it first.
type heldGrant struct {
	grant Grant
	timer *time.Timer
}

// defaultTETRAIndividualHold is the hold window applied when the engine is
// constructed without an explicit value. Sized to cover the observed
// notification→group-grant gap (52-400 ms on the reporter's system) with margin;
// a group grant cancels the hold the instant it arrives, so a real call incurs no
// added latency — only a never-superseded notification waits the full window.
const defaultTETRAIndividualHold = 500 * time.Millisecond

// observedKey identifies a logical call for the observed-call tracker:
// (System, talkgroup, timeslot) — the same identity HandleGrant's duplicate-
// grant guard uses, so a DMR Tier III carrier's two per-slot calls stay
// distinct and a band-plan re-map (same call, new frequency) updates one entry.
func observedKey(g Grant) string {
	return fmt.Sprintf("%s|%d|%d", g.System, g.GroupID, g.Timeslot)
}

// EngineOptions configure a new Engine.
type EngineOptions struct {
	Bus        *events.Bus
	Log        *slog.Logger
	VoicePool  *VoicePool
	Talkgroups *TalkgroupDB
	// CallTimeout is how long a call can run without a Touch before
	// the watchdog reaps it. Default 30 s. The end reason depends on
	// whether the call ever decoded frames: EndReasonNormal when
	// frames arrived and the carrier later dropped (P25's natural
	// end-of-call mechanism, since the CC has no explicit channel
	// release); EndReasonTimeout when no frames ever arrived (silent
	// decode failure).
	CallTimeout time.Duration
	// Now is injectable for tests; defaults to time.Now.
	Now func() time.Time
	// ScanMode controls whether HandleGrant respects the per-talkgroup
	// Scan flag. Default ScanModeAll keeps every non-locked-out grant
	// flowing through; ScanModeList enforces the talkgroup scan list.
	ScanMode ScanMode
	// ScanModes maps system name -> that system's own scan mode
	// (trunking.systems[].scan_mode, issue #1476). A system absent from
	// the map uses ScanMode above, and follows it when SetScanMode changes
	// it at runtime; a system in the map keeps its own mode until
	// SetSystemScanModes replaces the map. The engine copies the map.
	ScanModes map[string]ScanMode
	// EncryptedModes maps system name -> how encrypted calls on that
	// system are handled. EncryptedFollow (the default for a system absent
	// from the map) holds a voice SDR for the full call (legacy
	// behaviour); EncryptedMetadata follows briefly then releases;
	// EncryptedIgnore never allocates a voice SDR to an encrypted call.
	// Per-system (trunking.systems[].encrypted_calls). Issue #711.
	EncryptedModes map[string]EncryptedMode
	// DataModes maps system name -> how data (non-voice) grants on that
	// system are handled (trunking.systems[].data_calls.mode, issue
	// #1429). An absent system is DataFollow.
	DataModes map[string]DataMode
	// EncryptedFollows maps system name -> how long an encrypted call on
	// that system is followed under EncryptedMetadata before its voice SDR
	// is released, measured from when the call is first known to be
	// encrypted. A system absent from the map (or mapped to <= 0) uses
	// defaultEncryptedMetadataFollow (1.5 s). Issue #711.
	EncryptedFollows map[string]time.Duration
	// EncryptedRechecks maps system name -> how long a P25 transmission the
	// encrypted-call policy turned away is remembered, so that the control
	// channel's repeats of its grant are not followed again
	// (trunking.systems[].encrypted_calls.recheck_ms). A system absent from
	// the map (or mapped to 0) uses defaultEncryptedRecheck (4 s); a
	// negative value turns the memory off for that system. Issue #1475.
	EncryptedRechecks map[string]time.Duration
	// ConfiguredKeys maps system name -> set of configured encryption key
	// IDs. Calls whose KeyID matches are exempt from the encrypted-call
	// policy (always followed). nil disables the exemption. Issue #711.
	ConfiguredKeys map[string]map[uint16]bool
	// SplitPerTransmission mirrors the voice composer's per-transmission
	// grouping (trunking.voice_call_grouping != "conversation"). When set, the
	// engine emits a KindCallSegment on a TETRA talker change so each over is
	// recorded to its own file named with the new talker's source — the same
	// per-transmission split P25 Phase 1 gets from its traffic-channel terminator,
	// which the TETRA traffic path cannot see (the over boundary arrives on the
	// control channel as D-TX-GRANTED). Default false keeps one file per call.
	SplitPerTransmission bool
}

// defaultEncryptedMetadataFollow is the metadata-mode follow window
// applied when trunking.encrypted_calls.metadata_follow_ms is unset /
// zero. Long enough for a P25 Phase 2 talker-alias reassembly + a couple
// of MAC PDU repeats, short enough to free the tuner quickly. Issue #711.
const defaultEncryptedMetadataFollow = 1500 * time.Millisecond

// algorithmClear is the encryption Algorithm ID a clear (unencrypted)
// P25 call advertises; anything else means encrypted. Mirrors
// p25.AlgorithmClear, kept local to avoid a radio-package import (same
// pattern as internal/voice/recorder.go). Issue #711.
const algorithmClear uint8 = 0x80

// NewEngine validates opts and returns a ready-to-Run engine.
func NewEngine(opts EngineOptions) (*Engine, error) {
	if opts.Bus == nil {
		return nil, errors.New("trunking/engine: events.Bus is required")
	}
	if opts.VoicePool == nil {
		return nil, errors.New("trunking/engine: VoicePool is required")
	}
	if opts.Talkgroups == nil {
		opts.Talkgroups = NewTalkgroupDB()
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = 30 * time.Second
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	// Surface the resolved watchdog timeout once at startup so an operator
	// can confirm from logs that the configured trunking.call_timeout_ms
	// is the value the engine is actually using — issue #356 follow-up
	// where a field log showed calls dying well under the configured
	// 5 s, and there was no log line to verify what the engine had
	// applied.
	opts.Log.Info("engine: configured", "call_timeout", opts.CallTimeout)
	e := &Engine{
		bus:            opts.Bus,
		log:            opts.Log,
		pool:           opts.VoicePool,
		talkgroups:     opts.Talkgroups,
		patches:        NewPatchRegistryClock(opts.Now),
		holdAvoid:      newHoldAvoid(nil),
		timeout:        opts.CallTimeout,
		now:            opts.Now,
		scanMode:       opts.ScanMode,
		scanModes:      copyScanModes(opts.ScanModes),
		encModes:       opts.EncryptedModes,
		dataModes:      opts.DataModes,
		encFollows:     opts.EncryptedFollows,
		encRechecks:    opts.EncryptedRechecks,
		configuredKeys: opts.ConfiguredKeys,
		calls:          make(map[string]*ActiveCall),
		synthetic:      make(map[string]*ActiveCall),
		observed:       make(map[string]*ActiveCall),

		splitTx:             opts.SplitPerTransmission,
		held:                make(map[channelKey]*heldGrant),
		heldFlush:           make(chan channelKey, 64),
		afterFunc:           time.AfterFunc,
		tetraIndividualHold: defaultTETRAIndividualHold,
	}
	e.patches.OnExpire = func(x PatchExpiry) {
		e.log.Info("patch group expired: the system stopped announcing it",
			"system", x.Group.System, "super", x.Group.SuperGroup, "members", x.Group.Members,
			"vendor", x.Group.Vendor, "silent_for", x.Silent.Round(time.Second))
	}
	// Subscribe at construction time so callers can publish grants
	// before Run starts without losing them.
	e.sub = opts.Bus.Subscribe()
	return e, nil
}

// Close releases the engine's subscription. Safe to call concurrently
// with Run; idempotent on repeat calls. Subscription.Close is itself
// idempotent so we don't need to nil the field — that nil-write was
// previously a race with Run's read of e.sub.C.
func (e *Engine) Close() {
	e.closeOnce.Do(func() {
		e.sub.Close()
	})
}

// Run drains grant events from the bus and runs the watchdog until ctx
// cancels. Returns ctx.Err(). Run does NOT close the engine's
// subscription; call Close when you're done with the engine.
func (e *Engine) Run(ctx context.Context) error {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			e.shutdown()
			return ctx.Err()
		case ev, ok := <-e.sub.C:
			if !ok {
				return nil
			}
			switch ev.Kind {
			case events.KindGrant:
				if g, ok := ev.Payload.(Grant); ok {
					e.HandleGrant(g)
				}
			case events.KindPatch:
				if p, ok := ev.Payload.(Patch); ok {
					e.handlePatch(p)
				}
			case events.KindCallEncryption:
				if c, ok := ev.Payload.(CallEncryption); ok {
					e.handleCallEncryption(c)
				}
			case events.KindCallSourceUpdate:
				if c, ok := ev.Payload.(CallSourceUpdate); ok {
					e.handleCallSourceUpdate(c)
				}
			case events.KindCallRelease:
				if r, ok := ev.Payload.(CallRelease); ok {
					e.handleCallRelease(r)
				}
			case events.KindCallTalker:
				if t, ok := ev.Payload.(CallTalker); ok {
					e.handleCallTalker(t)
				}
			case events.KindTalkerAlias:
				if a, ok := ev.Payload.(TalkerAlias); ok {
					e.handleTalkerAlias(a)
				}
			}
		case key := <-e.heldFlush:
			e.flushHeldGrant(key)
		case <-tick.C:
			e.runWatchdog()
		}
	}
}

// HandleGrant is the engine's grant-dispatch entrypoint. It is exported
// so tests can drive it directly without a running event loop.
// discoverTalkgroup adds a placeholder record for a talkgroup heard for the
// first time on the control channel, so the Talkgroups database self-populates
// from live traffic instead of requiring a hand-maintained CSV. The record
// inherits the loaders' Stream/Record defaults and is tagged "Discovered" so
// operator UIs can tell auto-learned entries from catalogued ones. Scan tracks
// the scan mode of the grant's system (scanModeFor): in ScanModeList a
// discovered TG is catalogued but not auto-scanned, so learning a new TG never
// silently widens a curated scan list — the operator opts it in from the UI.
// The record lives in memory only (it is gone on restart, like the rest of the
// in-memory TalkgroupDB).
func (e *Engine) discoverTalkgroup(g Grant) *TalkGroup {
	tg := &TalkGroup{
		System: g.System,
		ID:     g.GroupID,
		Tag:    discoveredTag,
		Mode:   discoveredMode(g),
		Scan:   e.scanModeFor(g.System) != ScanModeList,
		Stream: true,
		Record: true,
	}
	e.talkgroups.Add(tg)
	e.log.Info("talkgroup discovered on control channel",
		"tg", g.GroupID, "system", g.System, "scan", tg.Scan)
	return tg
}

// discoveredMode picks the Mode stamped on an auto-discovered talkgroup
// (D=digital, A=analog — the Trunk Recorder / RadioReference CSV convention)
// from the grant's protocol. The analog trunking protocols carry analog FM
// voice and their control channels signal no per-call voice mode, so the old
// unconditional "D" mislabeled every discovered SmartNet/SmartZone talkgroup
// as digital (#1143). The protocol set mirrors the composer's analog-trunk
// routing (classifyVoiceKind): EDACS is analog except ProVoice grants.
func discoveredMode(g Grant) string {
	switch g.Protocol {
	case "motorola", "ltr", "mpt1327":
		return "A"
	case "edacs":
		if g.ProVoice {
			return "D"
		}
		return "A"
	}
	return "D"
}

// knownRadiosCap bounds the learned-radios set so a long-running busy site
// cannot grow it without bound. Past the cap the set stops learning new SSIs
// (existing ones still guard discovery, and retraction still fires whenever a
// radio is seen), mirroring the tetra decoder's individualsCap.
const knownRadiosCap = 16384

// pendingDiscoveryCap bounds the TETRA one-sighting corroboration set. Past the
// cap a first-seen TETRA SSI is catalogued immediately (fail open to the prior
// behaviour) rather than growing the set without bound.
const pendingDiscoveryCap = 16384

// tetraDiscoveryCorroborated reports whether a first-seen TETRA group grant may be
// catalogued as a talkgroup now. TETRA callee radios that never transmit cannot be
// flagged Individual, so a lone unit-to-unit grant would leak the radio ISSI as a
// phantom talkgroup that is never retracted. Require a second sighting first: the
// first records the SSI as pending and returns false; the second (and Emergency,
// which bypasses) returns true. Non-TETRA grants are never gated. On the return of
// true the pending entry is cleared. Guarded by radiosMu.
func (e *Engine) tetraDiscoveryCorroborated(g Grant) bool {
	if g.Protocol != "tetra" || g.Emergency {
		return true
	}
	e.radiosMu.Lock()
	defer e.radiosMu.Unlock()
	if e.pendingTETRADiscovery == nil {
		e.pendingTETRADiscovery = make(map[uint32]struct{})
	}
	if _, seen := e.pendingTETRADiscovery[g.GroupID]; seen {
		delete(e.pendingTETRADiscovery, g.GroupID)
		return true
	}
	if len(e.pendingTETRADiscovery) < pendingDiscoveryCap {
		e.pendingTETRADiscovery[g.GroupID] = struct{}{}
	} else {
		return true // set full — fail open rather than suppress discovery forever
	}
	return false
}

// noteRadio records that ssi is a subscriber radio (an individual unit) rather
// than a talkgroup, and retracts any talkgroup previously auto-discovered for
// it. A radio is revealed by any grant that carries it as a calling /
// transmitting party (SourceID) or addresses it individually; GSSIs and ISSIs
// never overlap on a TETRA network, so an SSI seen as a radio is never a real
// talkgroup. Only auto-"Discovered" entries are retracted (DeleteDiscovered) —
// an operator-catalogued talkgroup is authoritative and left untouched. No-op
// for ssi 0. Retraction is what fixes the leaked radio IDs already sitting in
// the Talkgroups list; the knownRadios guard in HandleGrant then keeps a later
// notification for the same radio from re-discovering it.
func (e *Engine) noteRadio(ssi uint32, system string) {
	if ssi == 0 {
		return
	}
	e.radiosMu.Lock()
	if e.knownRadios == nil {
		e.knownRadios = make(map[uint32]struct{})
	}
	_, known := e.knownRadios[ssi]
	if !known && len(e.knownRadios) < knownRadiosCap {
		e.knownRadios[ssi] = struct{}{}
	}
	// If this radio was a pending TETRA discovery candidate, drop it — it is a
	// subscriber, never a talkgroup, so its second sighting must not catalogue it.
	delete(e.pendingTETRADiscovery, ssi)
	e.radiosMu.Unlock()
	if known {
		return // already learned — any phantom was retracted on first sighting
	}
	if e.talkgroups.DeleteDiscovered(system, ssi) {
		e.log.Info("retracted auto-discovered talkgroup — SSI is a subscriber radio, not a talkgroup",
			"tg", ssi, "system", system)
	}
	// Drop any live control-only "observed" call provisionally tracked under this
	// radio ID. A TETRA notification / D-CONNECT to the calling party creates one
	// (keyed by the radio ID as GroupID) before the authoritative group grant
	// supersedes the pool-bound call; the supersede only released the bound call,
	// leaving this observed entry to linger in the Active Calls list as a phantom
	// "TG <radioID>". Retracting it here propagates the correction to the other
	// half of the Active Calls set.
	if e.purgeObservedForGroup(ssi) {
		e.log.Info("retracted observed call — SSI is a subscriber radio, not a talkgroup",
			"tg", ssi, "system", system)
	}
}

// purgeObservedForGroup removes every control-only "observed" call whose grant
// GroupID equals ssi, returning true if any were removed. Called when ssi is
// revealed to be a subscriber radio so a phantom call provisionally tracked
// under the radio ID stops appearing in the Active Calls list. Guarded by e.mu.
func (e *Engine) purgeObservedForGroup(ssi uint32) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	removed := false
	for key, ac := range e.observed {
		if ac.Grant.GroupID == ssi {
			delete(e.observed, key)
			removed = true
		}
	}
	return removed
}

// isKnownRadio reports whether ssi has been revealed as a subscriber radio.
func (e *Engine) isKnownRadio(ssi uint32) bool {
	e.radiosMu.Lock()
	defer e.radiosMu.Unlock()
	_, ok := e.knownRadios[ssi]
	return ok
}

// IsKnownRadio reports whether ssi has been observed as a subscriber radio
// (seen as a calling/transmitting party or an individually-addressed grant).
// Exported so the API's Talkgroups list can suppress a phantom auto-discovered
// entry whose id is really a radio, as a safety net for the window before
// reactive retraction (DeleteDiscovered) removes it.
func (e *Engine) IsKnownRadio(ssi uint32) bool { return e.isKnownRadio(ssi) }

// channelKeyOf identifies the physical logical channel a grant addresses.
func channelKeyOf(g Grant) channelKey {
	return channelKey{system: g.System, freq: g.FrequencyHz, ts: g.Timeslot}
}

// isTETRANotificationGrant reports whether g is a TETRA source-less notification
// grant: the SwMI announces an imminent transmission (an Energy-Economy wakeup
// page, or a group-call notification) with no calling party yet, addressed to the
// paged radio's SSI. It is followed ~50-400 ms later by the authoritative group
// grant (source populated, dst = GSSI). The reliable signature is SourceID==0 —
// NOT the Individual flag: classifyParties only sets Individual=true once the SSI
// is already known as a party, so the FIRST notification for a radio is published
// individual=false and would otherwise slip past the hold. A genuine unit-to-unit
// call carries its caller (SourceID!=0), so it is never a notification. A flushed
// notification (heldFromWakeup) still matches this shape; callers gate on
// heldFromWakeup separately where it matters. Data calls are excluded.
func isTETRANotificationGrant(g Grant) bool {
	return g.Protocol == "tetra" && g.SourceID == 0 && !g.DataCall
}

// holdNotificationGrant parks a source-less notification for tetraIndividualHold,
// arming a timer to flush it if no authoritative group grant supersedes it first.
// A repeat notification for a channel already held refreshes the stored grant
// without re-arming, so the original deadline still governs (the notification →
// group gap is fixed regardless of how many repeats arrive).
func (e *Engine) holdNotificationGrant(g Grant) {
	key := channelKeyOf(g)
	e.mu.Lock()
	if h := e.held[key]; h != nil {
		h.grant = g
		e.mu.Unlock()
		return
	}
	h := &heldGrant{grant: g}
	h.timer = e.afterFunc(e.tetraIndividualHold, func() {
		// Marshal onto the Run goroutine; never call HandleGrant from the timer
		// goroutine (it would race Run's pool allocation). Non-blocking so a
		// stopped/absent Run loop cannot wedge the timer goroutine.
		select {
		case e.heldFlush <- key:
		default:
		}
	})
	e.held[key] = h
	e.mu.Unlock()
	e.log.Debug("tetra: holding source-less notification grant for a group grant",
		"grant", g.String(), "hold", e.tetraIndividualHold)
}

// dropHeldNotification cancels and discards any held notification for key. Called
// when an authoritative grant for the same channel arrives (the notification is
// superseded before it ever spawned a call) and on shutdown.
func (e *Engine) dropHeldNotification(key channelKey) {
	e.mu.Lock()
	h := e.held[key]
	if h != nil {
		delete(e.held, key)
	}
	e.mu.Unlock()
	if h != nil {
		if h.timer != nil {
			h.timer.Stop()
		}
		e.log.Debug("tetra: cancelled held notification grant (superseded by group grant)",
			"grant", h.grant.String())
	}
}

// flushHeldGrant handles a notification whose hold window expired with no
// authoritative group grant to supersede it. The destination-address type is not
// on the wire (a TETRA SSI is a GSSI or an ISSI ambiguously), so the classifier
// leaves a source-less notification's decoded Individual flag alone (usually
// false = group). We resolve it here from the ONE reliable local signal — whether
// the destination SSI has been seen transmitting (a known radio):
//
//   - dst is a KNOWN RADIO → it is a subscriber ISSI, so the notification is a
//     unit-addressed (individual) call. Flush Individual=true, filing it under
//     recordings/<sys>/individual/<SSI>/, exactly as before.
//   - dst is NOT a known radio → treat it as a group short subscriber identity
//     (GSSI) and flush the call AS DECODED (group). Force-flipping these to
//     individual was the reported bug: a group grant whose calling party simply
//     wasn't decoded this instant (SourceID==0) — a CRC-dropped/late D-SETUP —
//     matches the source-less "notification" shape and was mis-filed under
//     individual/<GSSI> (operator's tetra_11aug: dst 1005479/1005704/1009091 are
//     real group calls; 1005704 and 1009091 are even seen transmitting on OTHER
//     group calls later, confirming they are radios but that these grants are
//     group calls addressed under a GSSI, not calls TO those radios).
//
// The talkgroup-discovery guard still defers cataloguing a one-off group SSI
// until a second sighting, so a stray GSSI never leaks into the Talkgroups list.
// heldFromWakeup skips the re-entry hold. Runs on the Run goroutine via heldFlush.
// A no-op if the notification was already cancelled.
func (e *Engine) flushHeldGrant(key channelKey) {
	e.mu.Lock()
	h := e.held[key]
	if h != nil {
		delete(e.held, key)
	}
	e.mu.Unlock()
	if h == nil {
		return
	}
	g := h.grant
	g.heldFromWakeup = true
	if e.isKnownRadio(g.GroupID) {
		// Unit-addressed call to a subscriber we've seen transmit.
		g.Individual = true
		e.log.Debug("tetra: flushing source-less notification as an individual call (destination is a known radio, no group grant superseded it)",
			"grant", g.String())
	} else {
		// Destination is a GSSI: flush the group call as decoded rather than
		// mislabelling it individual.
		e.log.Debug("tetra: flushing source-less notification as a group call (no calling party decoded, destination is not a known radio)",
			"grant", g.String())
	}
	e.HandleGrant(g)
}

func (e *Engine) HandleGrant(g Grant) {
	if g.At.IsZero() {
		g.At = e.now()
	}
	if g.FrequencyHz == 0 {
		e.log.Warn("dropping grant with zero frequency", "grant", g.String())
		return
	}
	// The radio/talkgroup disambiguation below rests on a TETRA-specific
	// invariant: GSSIs (talkgroups) and ISSIs (subscriber radios) occupy
	// disjoint address ranges, so a value ever seen acting as a radio can never
	// be a real talkgroup. That does NOT hold for DMR (nor for other protocols),
	// where talkgroup and radio IDs share one 24-bit space and routinely
	// coincide — a fleet talkgroup number can equal some subscriber's radio ID.
	// Running this for DMR flipped genuine group calls to "individual" whenever a
	// talkgroup happened to match a previously-heard radio ID, mis-filing the
	// recording (recordings/<system>/individual/<TG>/) and corrupting the
	// individual flag that backs the Radio IDs roster. DMR's own FLCO group/unit
	// classification is authoritative, so scope this whole mechanism to TETRA and
	// leave every other protocol's decoded classification untouched.
	if g.Protocol == "tetra" {
		// Learn subscriber radios this grant reveals and retract any phantom
		// talkgroup previously catalogued for one. A calling/transmitting party is
		// always a radio; an Individual grant's destination is a subscriber
		// address. This both cleans up radio IDs already leaked into the
		// Talkgroups list and primes the discovery guard below.
		e.noteRadio(g.SourceID, g.System)
		if g.Individual {
			e.noteRadio(g.GroupID, g.System)
		}
		// If the grant is addressed to an SSI already known to be a subscriber
		// radio (seen transmitting, or previously flagged individual), its
		// "talkgroup" is really a unit-to-unit destination — reclassify so the
		// call is recorded and surfaced as an INDIVIDUAL call, not filed under a
		// phantom talkgroup named after the radio ID (the leaked "fake TG"
		// recordings the operator reported: on-disk under
		// recordings/<system>/<radioID>/ while the WebUI talkgroup list never
		// shows them). knownRadios is durable across control-channel re-locks —
		// unlike the control channel's per-lock learned set, which is wiped on
		// every re-hunt — so this catches radios learned anywhere in the session.
		if !g.Individual && g.GroupID != 0 && e.isKnownRadio(g.GroupID) {
			g.Individual = true
		}
	}
	// Cancel a parked TETRA notification hold on this channel the moment any
	// authoritative (source-bearing) grant for the same physical channel arrives —
	// the real group grant has landed, so the notification must not spawn its ghost
	// call. A notification repeat (still source-less) leaves the hold in place; it
	// is refreshed in the hold block below. See held/heldGrant.
	if !isTETRANotificationGrant(g) {
		e.dropHeldNotification(channelKeyOf(g))
	}
	tg := e.talkgroups.Lookup(g.System, g.GroupID)
	if tg == nil && g.GroupID != 0 && !g.Individual && !e.isKnownRadio(g.GroupID) && !isTETRANotificationGrant(g) && e.tetraDiscoveryCorroborated(g) {
		// First time this talkgroup has been heard: catalogue it so
		// Database → Talkgroups fills in from the air (the trunk-recorder
		// behaviour the operator asked for). Individual (unit-to-unit /
		// interconnect) grants are skipped — their 24-bit destination is a
		// subscriber address, not a talkgroup — as are SSIs already known to be
		// radios (the notification/D-CONNECT ordering race that leaked radio IDs
		// into the talkgroup list). Source-less TETRA notification grants are
		// skipped too: their GroupID is the paged radio's SSI, never a talkgroup,
		// and only a source-bearing (authoritative) grant reliably names a real
		// talkgroup. Without this a notification that bypasses the hold below —
		// e.g. one that lands on an already-active channel and is folded as a
		// repeat — catalogued the radio SSI as a phantom talkgroup that lingered
		// in the list unless the SSI was later seen as a source (the residual
		// RadioID→TGID leak from the reporter's captures, e.g. tg=1009311).
		tg = e.discoverTalkgroup(g)
	}
	if tg != nil && tg.Lockout && !g.Emergency {
		e.log.Info("grant locked out", "grant", g.String(), "tg", tg.AlphaTag)
		return
	}
	// Patch attribution: when GroupID is an active patch super-group,
	// the call is physically the shared traffic of its member
	// talkgroups. Tag the grant with the members so the call is
	// attributed to each of them.
	if members := e.patches.MembersOf(g.GroupID); len(members) > 0 {
		g.PatchedGroups = members
	}
	// Operator hold / timed avoid (holdavoid.go): a hold drops every grant
	// but the held talkgroup; an unexpired avoid drops its talkgroup. Both
	// let emergency grants through like Lockout does.
	held := false
	if ok, why := e.holdAvoid.gate(g.System, g.GroupID, g.PatchedGroups); !ok {
		if !g.Emergency {
			e.log.Debug("grant dropped by "+why, "grant", g.String())
			return
		}
	} else if _, isHeld := e.holdAvoid.Held(); isHeld {
		held = true
	}
	// Scan list gate: in ScanModeList, drop grants whose TG is missing
	// or has Scan==false (Emergency bypasses, matching Lockout's
	// emergency exception above). A patched super-group passes if the
	// super-group OR any member talkgroup is scanned. In ScanModeAll
	// the gate is a no-op. A HELD talkgroup bypasses the list too — an
	// operator who pinned the scanner to it wants it regardless. The mode
	// is the grant's system's own (trunking.systems[].scan_mode) when it
	// has one, otherwise the global one (issue #1476).
	if e.scanModeFor(g.System) == ScanModeList && !g.Emergency && !held {
		scanned := tg != nil && tg.Scan
		for _, m := range g.PatchedGroups {
			if mt := e.talkgroups.Lookup(g.System, m); mt != nil && mt.Scan {
				scanned = true
				break
			}
		}
		if !scanned {
			e.log.Debug("grant not in scan list", "grant", g.String())
			return
		}
	}

	// Encrypted-call policy (mode: ignore): never tie up a voice SDR on a
	// grant already flagged encrypted. Only dropped here when the grant
	// itself signals encryption (P25 Phase 2 grants carry it; Phase 1
	// discovers it mid-call, handled in applyEncryptedPolicy). A system
	// the operator has keys for is left to the in-call handlers, which
	// know the KeyID and can exempt a decryptable call — dropping here
	// would discard a call the operator may want to capture. Emergency
	// grants follow the existing lockout/scan-list precedent and bypass
	// the policy. Issue #711.
	if g.Encrypted && !g.Emergency && e.encModeFor(g.System) == EncryptedIgnore &&
		!e.keyConfigured(g.System, g.KeyID) && !e.systemHasKeys(g.System) {
		e.log.Debug("dropping encrypted grant (encrypted_calls mode: ignore)",
			"grant", g.String())
		// The control channel will go on repeating this call in the update
		// form, which carries no service options and so looks clear.
		e.rememberEncrypted(g, false)
		return
	}
	// A grant that only repeats a transmission already found to be
	// encrypted is not followed again (issue #1475; the rules are in
	// encrypted_memory.go).
	if repeat, left := e.encryptedRepeat(g); repeat {
		e.log.Debug("grant repeats a transmission already found encrypted; not followed again",
			"grant", g.String(), "recheck_in", left)
		return
	}

	// Data-call policy (issue #1429): a data grant carries no voice, so under
	// data_calls mode metadata / ignore it never takes a voice SDR. The grant
	// is already on the bus (SSE, grant webhook). Emergency grants bypass the
	// policy, as they bypass lockout, the scan list and encrypted ignore.
	if g.DataCall && !g.Emergency && e.applyDataPolicy(g) {
		return
	}

	// Record the call on the system-activity tracker before the tuner-
	// allocation logic below, so a talkgroup that keys up while every voice
	// device is busy still surfaces in ObservedCalls (the P25 "only one active
	// talkgroup" report). Repeated grant TSBKs for a live call refresh the
	// entry; data grants are not voice calls and are skipped. ObservedCalls
	// filters out whichever of these a tuner ends up following.
	if !g.DataCall && !g.Individual && !e.isKnownRadio(g.GroupID) {
		// Skip individual (unit-to-unit) grants and grants addressed to a known
		// subscriber radio — their destination is a radio ID, not a talkgroup, so
		// tracking them here would surface the radio ID as a phantom talkgroup in
		// the Active Calls list (the same notification/D-CONNECT ordering race the
		// discovery gate above guards). A radio only learned to be one AFTER a
		// provisional entry was made is retracted by noteRadio's observed purge.
		// (Source-less notifications are intentionally still observed here so the
		// live Active Calls list shows the in-progress transmission; that entry is
		// transient and is purged by noteRadio once the SSI is seen as a source —
		// unlike the Talkgroups catalogue, which persists, so only discovery above
		// skips notifications.)
		e.observeCall(g, tg)
	}

	// Motorola Type II (#1408): the control channel, not the voice channel,
	// says whether a call is still up. End a call whose channel has just been
	// granted to another talkgroup, and a call of this talkgroup whose grant
	// went stale, before the dedup/follow logic below can keep it alive.
	if grantDrivenLiveness(g.Protocol) && g.GroupID != 0 {
		e.endCallsSupersededBy(g)
	}

	// Suppress duplicate grants. The Phase 1 CC repeats voice-grant
	// TSBKs while a call is active (the user's issue #356 log shows
	// two grants for tg=32181 freq=773431250 arriving 20 ms apart),
	// and without this guard the engine binds a second voice SDR to
	// the same call — wasting a tuner, producing a duplicate WAV, and
	// confusing the operator's view of which device is serving the
	// call. Treat a repeat grant as the CC re-asserting "this call is
	// still going" and refresh the existing bind's LastHeardAt. Skip
	// when GroupID is zero (grants without a TG can legitimately
	// share a frequency).
	//
	// Timeslot is part of the match: a DMR Tier III carrier runs two
	// independent calls, one per TDMA slot, so a TS2 grant must NOT be
	// folded into an active TS1 call on the same frequency (even when
	// both slots happen to carry the same talkgroup) — that would drop
	// the second call. For non-slotted protocols Timeslot is 0 on both
	// sides, so the comparison is a no-op.
	if g.GroupID != 0 {
		for _, ac := range e.pool.Active() {
			// A logical call is identified by (System, talkgroup, timeslot),
			// NOT by frequency: a call's frequency can change mid-call (a
			// band-plan IdentifierUpdate re-maps the channel, or the system
			// hands the call to a new channel). Matching on frequency made
			// such a re-grant miss, so the engine bound a *second* tap to the
			// same talkgroup — two "Active calls" rows for one call. System
			// keeps two systems' identical TG numbers apart; Timeslot keeps a
			// DMR Tier III carrier's two per-slot calls apart (issue #356).
			if ac.Grant.System != g.System || ac.Grant.GroupID != g.GroupID ||
				ac.Grant.Timeslot != g.Timeslot {
				continue
			}
			if g.FrequencyHz == ac.Grant.FrequencyHz {
				// Same channel: the CC is repeating the grant while the call
				// runs (issue #356). Refresh LastHeardAt (and LastGrantAt, which
				// keeps a Motorola call alive, #1408) and we're done.
				e.pool.TouchGrant(ac.Device.Serial, e.now())
				// Backfill a source RID that only surfaced on this later grant
				// (#915): the call may have been bound from a source-less
				// compressed / update grant, with the initiating
				// GRP_VCH_GRANT's RID (or a sibling grant carrying it) arriving
				// on a subsequent repeat. Only fill a still-unknown source, and
				// only republish the source-update event on that first-fill
				// transition — that republish is what patches the recorder's
				// completed-call (webhook) grant and the live SSE/TUI view, the
				// same path the in-call call.source update uses (#897). Firing
				// once per call, not once per repeat grant, keeps the heavily-
				// repeated CC grant stream from flooding the bus.
				if g.SourceID != 0 {
					if upd, filled := e.pool.BackfillSourceFromGrant(ac.Device.Serial, g.SourceID); filled {
						e.republishCallSource(ac.Device.Serial, upd)
					}
				}
				e.log.Debug("grant already active; refreshed",
					"grant", g.String(), "device", ac.Device.Serial)
				return
			}
			// Same call, new frequency — follow it. Retune the bound device
			// in place when it can still reach the new channel; otherwise end
			// the stale bind and fall through to allocate a capable device.
			if fc, ok := ac.Device.Tuner.(FrequencyChecker); !ok || fc.CanTune(g.FrequencyHz) {
				if err := e.pool.Retune(ac.Device.Serial, g, e.now()); err != nil {
					e.log.Warn("voice retune failed; rebinding",
						"err", err, "grant", g.String(), "device", ac.Device.Serial)
					e.endCall(ac, EndReasonNormal)
					break
				}
				e.log.Info("call followed to new frequency",
					"device", ac.Device.Serial, "grant", g.String())
				return
			}
			e.log.Info("call moved beyond device window; rebinding",
				"device", ac.Device.Serial, "grant", g.String())
			e.endCall(ac, EndReasonNormal)
			break
		}
	}

	// TETRA notification supersede. A call can be bound from a *provisional* grant:
	// a group-call notification, or a D-CONNECT addressed to the calling party that
	// arrives before that party is known as a radio ID — so it is labelled with the
	// individual's SSI (or a phantom talkgroup), carries no source, and, worst,
	// carries the notification's own downlink usage marker rather than the traffic
	// channel's. When the authoritative group grant for the same physical channel
	// then arrives — the real GSSI, the calling party as source, and the traffic
	// slot's usage marker — the #915 source backfill below would fold it onto the
	// provisional call as a mere source update, leaving the recording on the wrong
	// talkgroup AND following the notification's usage marker instead of the traffic
	// marker, which starves the vocoder (the reporter saw 4 speech frames / 1.7%
	// audio over a 7 s call). Instead, end the provisional call and let the
	// authoritative grant start a fresh one below, so the composer's slot demux
	// registers the correct usage marker from the outset. The provisional call has
	// decoded no traffic — its marker never matched the voice slot — so no real
	// audio is lost. Gated on TETRA and on a still-unfinalised (source-less)
	// provisional call whose talkgroup differs, so P25's legitimate same-channel
	// different-talkgroup grants (#915) and ordinary same-call repeats are untouched.
	if g.Protocol == "tetra" && g.GroupID != 0 && g.SourceID != 0 && g.FrequencyHz != 0 {
		for _, ac := range e.pool.Active() {
			if ac.Grant.System != g.System || ac.Grant.FrequencyHz != g.FrequencyHz ||
				ac.Grant.Timeslot != g.Timeslot {
				continue
			}
			if ac.Grant.SourceID != 0 || ac.Grant.GroupID == g.GroupID {
				continue // finalised, or the same talkgroup — an ordinary repeat (handled below)
			}
			e.log.Info("tetra: superseding notification-bound call with the authoritative group grant",
				"provisional", ac.Grant.String(), "authoritative", g.String(), "device", ac.Device.Serial)
			e.endCall(ac, EndReasonNormal)
			break
		}
	}

	// Physical-channel source backfill (#915). The talkgroup dedup above
	// recovers a source RID only from a repeat grant that matches the bound
	// call's (System, talkgroup, timeslot). The reporter's #916 field test
	// showed that reaches ~12% coverage on a heavily-compressed Phase 2 system
	// because the RID-bearing grant usually arrives under a *different*
	// talkgroup identity than the source-less grant that bound the call, so it
	// misses that match and — with a free device — would spawn a phantom second
	// call from the mismatched talkgroup. A frequency + timeslot hosts exactly
	// one in-progress transmission, so a source-carrying grant on an active
	// call's exact channel belongs to that call: fold the RID on (only when the
	// source is still unknown) and treat the grant as a repeat of that call,
	// both recovering the source for the completed-call webhook and suppressing
	// the duplicate call. Republish the source-update on the first fill only —
	// the same path the talkgroup backfill and in-call call.source updates use.
	if g.SourceID != 0 && g.FrequencyHz != 0 {
		if serial, upd, filled := e.pool.BackfillSourceForChannel(g.System, g.FrequencyHz, g.Timeslot, g.SourceID); filled {
			e.pool.Touch(serial, e.now())
			e.republishCallSource(serial, upd)
			e.log.Debug("grant matched active call by channel; source backfilled",
				"grant", g.String(), "device", serial)
			return
		}
	}

	// TETRA: a physical channel + timeslot hosts exactly one call, but the SwMI
	// grants that one call under several SSIs — the group GSSI in a D-SETUP, the
	// calling party's individual ISSI in a D-CONNECT addressed to the caller. Those
	// grants carry different GroupIDs, so the (System, GroupID, Timeslot) dedup and
	// the source-backfill above both miss them and a free device would spawn a
	// duplicate call that then collides with the first on their shared usage marker
	// and starves its recording. Fold any TETRA grant on an active call's exact
	// (System, frequency, timeslot) onto that call. Gated on TETRA so P25 — whose
	// compressed/patch grants legitimately reuse a channel under different
	// talkgroups (#915) — is unchanged.
	if g.Protocol == "tetra" && g.FrequencyHz != 0 {
		for _, ac := range e.pool.Active() {
			if ac.Grant.System != g.System || ac.Grant.FrequencyHz != g.FrequencyHz ||
				ac.Grant.Timeslot != g.Timeslot {
				continue
			}
			e.pool.Touch(ac.Device.Serial, e.now())
			if g.SourceID != 0 {
				if upd, filled := e.pool.BackfillSourceFromGrant(ac.Device.Serial, g.SourceID); filled {
					e.republishCallSource(ac.Device.Serial, upd)
				}
			}
			e.log.Debug("tetra grant on an active channel; treated as a repeat",
				"grant", g.String(), "device", ac.Device.Serial)
			return
		}
	}

	// Hold a TETRA source-less notification grant. Reaching here means no active
	// call and no fold matched this channel, so a notification (SourceID==0,
	// regardless of the Individual flag) would spawn a fresh call + a WAV directory
	// named after its destination SSI — a ghost when that destination is the paged
	// radio. Park it for tetraIndividualHold instead: the authoritative group grant
	// that follows (~50-400 ms later) cancels it via the drop above; a notification
	// never superseded is resolved at flush (dropped if it targets a known radio,
	// else allocated under a real GSSI). A repeat notification refreshes the hold
	// without re-arming. heldFromWakeup grants have already served their window and
	// fall through to allocate.
	if isTETRANotificationGrant(g) && !g.heldFromWakeup {
		e.holdNotificationGrant(g)
		return
	}

	// 1) Free device available? Allocate. FindFreeForFrequencyForSystem
	// skips virtual voice tuners whose wideband window doesn't cover the
	// grant — so a P25 voice grant outside the wideband band falls
	// through to a physical role: voice SDR (when one is configured)
	// instead of bouncing on a tap that would reject it at Bind time —
	// and, between wideband SDRs, prefers a tap on the one decoding this
	// system's control channel (#1602).
	if free := e.pool.FindFreeForFrequencyForSystem(g.FrequencyHz, g.System); free != nil {
		e.startCall(free, g, tg)
		return
	}
	// 2) No free device can serve this frequency. Look at the lowest-
	// priority active call *on a device that can tune the grant* —
	// preempting a device whose window excludes the frequency would
	// end an existing call to free a tuner that then can't bind the
	// incoming grant.
	victim := e.pool.LowestPriorityActiveForFrequency(g.FrequencyHz)
	if victim == nil {
		// No capable device is busy with a preemptable call. Work out
		// which of three situations we're in so the operator gets an
		// actionable message instead of a misleading one.
		if len(e.pool.Devices()) == 0 {
			// Pool has zero devices — trunking is configured but no
			// `role: voice` SDR (or wideband voice tap) is attached, so
			// every grant is dropped. Log loudly once, then DEBUG for
			// the rest of the daemon's life so we don't spam per grant.
			e.noVoiceSDROnce.Do(func() {
				e.log.Warn("no voice SDR available; voice grants will be dropped — add a role: voice device, or a role: wideband device with voice_taps (see docs/hardware.md)",
					"grant", g.String())
			})
			e.log.Debug("dropping grant: no voice SDR", "grant", g.String())
			e.setObservedReason(g, UnfollowedNoVoiceSDR)
			return
		}
		if !e.pool.HasCapableDevice(g.FrequencyHz) {
			// Devices exist but none can tune this frequency — e.g.
			// every voice device is a wideband tap and the grant falls
			// outside its IQ window. A coverage gap, not an engine bug.
			e.noVoiceCoverageOnce.Do(func() {
				e.log.Warn("voice grant frequency outside every voice device's tuning window; widen sdr.sample_rate / adjust center_freq_hz, or add a role: voice SDR (see docs/hardware.md)",
					"grant", g.String())
			})
			e.log.Debug("dropping grant: no voice device covers frequency", "grant", g.String())
			e.setObservedReason(g, UnfollowedNoCoverage)
			return
		}
		// A capable device exists, none is free (step 1 failed) and
		// none is active — unreachable unless the active-tracking
		// invariant broke. Surface as Error so the bug is visible.
		e.log.Error("voice pool full but no actives (engine bug)", "grant", g.String())
		return
	}
	if !CanPreempt(victim.Grant, victim.Talkgroup, g, tg) {
		e.log.Info("no voice device available for grant", "grant", g.String())
		e.setObservedReason(g, UnfollowedAllBusy)
		// Signal the overload so the IQ auto-recorder can capture the carrier
		// at the instant the system had more calls than voice tuners. Payload
		// is the grant that went unserved.
		e.bus.Publish(events.Event{
			Kind:    events.KindGrantUnserved,
			Payload: g,
		})
		return
	}
	// 3) Preempt: end victim, allocate freed device.
	e.endCall(victim, EndReasonPreempted)
	e.startCall(victim.Device, g, tg)
}

// handleCallEncryption updates the bound ActiveCall's Grant with the
// recovered ALGID/KID from an in-call Encryption Sync, then republishes
// the event with the call's system / protocol / group context so SSE +
// TUI consumers can patch their live view. Only a change is republished:
// a repeat of the ALGID/KID the call already holds is dropped. Skipped
// when System is already populated — that's the engine's own re-publish
// coming back through the subscription. Logged-and-dropped when no active
// call matches the device serial (e.g. the call already ended).
func (e *Engine) handleCallEncryption(c CallEncryption) {
	if c.System != "" {
		return
	}
	// A P25 Phase 2 traffic channel publishes its sync for a clear call
	// too (ALGID 0x80), so the algorithm decides, once, for the grant and
	// for the policy below.
	encrypted := c.AlgorithmID != algorithmClear
	// Trunked calls are bound through the voice pool; synthetic calls
	// (conventional FM scanner) live on the engine. Try both, pool first.
	g, prev, ok := e.pool.UpdateEncryption(c.DeviceSerial, c.AlgorithmID, c.KeyID, encrypted)
	if !ok {
		e.mu.Lock()
		if ac, sok := e.synthetic[c.DeviceSerial]; sok {
			prev = ac.Grant
			ac.Grant.AlgorithmID = c.AlgorithmID
			ac.Grant.KeyID = c.KeyID
			if encrypted {
				ac.Grant.Encrypted = true
			}
			g = ac.Grant
			ok = true
		}
		e.mu.Unlock()
	}
	if !ok {
		e.log.Debug("call encryption update for unknown call",
			"device", c.DeviceSerial)
		return
	}
	if prev.AlgorithmID == c.AlgorithmID && prev.KeyID == c.KeyID && prev.Encrypted == g.Encrypted {
		// The state the call already holds. A voice chain repeats it (P25
		// Phase 1 at each transmission, for the recorder's per-file
		// state); the recorder takes that from the chain's own event, and
		// there is nothing new for the bus, the log or the policy. A sync
		// that raised the call's encrypted mark is not a repeat, even when
		// the grant already carried its algorithm and key: the policy has
		// not seen the call as encrypted yet.
		return
	}
	enriched := CallEncryption{
		DeviceSerial:     c.DeviceSerial,
		System:           g.System,
		Protocol:         g.Protocol,
		GroupID:          g.GroupID,
		AlgorithmID:      c.AlgorithmID,
		KeyID:            c.KeyID,
		MessageIndicator: c.MessageIndicator,
		At:               c.At,
	}
	e.bus.Publish(events.Event{
		Kind:    events.KindCallEncryption,
		Payload: enriched,
	})
	// A call's first clear state (ALGID 0x80) is not news; a call that
	// was encrypted going clear is.
	logf := e.log.Info
	if c.AlgorithmID == algorithmClear && (prev.AlgorithmID == 0 || prev.AlgorithmID == algorithmClear) {
		logf = e.log.Debug
	}
	logf("call encryption update",
		"device", c.DeviceSerial,
		"system", enriched.System,
		"tg", enriched.GroupID,
		"alg", c.AlgorithmID, "key", c.KeyID)
	e.applyEncryptedPolicy(c.DeviceSerial, g, encrypted)
}

// handleCallSourceUpdate backfills SourceID + Encrypted on the bound
// ActiveCall when an in-call GROUP_VOICE_CHANNEL_USER PDU arrives on
// the voice channel — used by P25 Phase 2 systems whose CC grant
// arrives in a compressed form (src=0 + enc=false) and the source
// RID + encryption state only surface in-call on the traffic
// channel. Republishes the event with the call's system / protocol
// / group context so SSE + TUI consumers can patch their live view.
// Skipped when System is already populated — the engine's own
// re-publish coming back through the subscription. Logged-and-
// dropped when no active call matches the device serial (e.g. the
// call already ended).
func (e *Engine) handleCallSourceUpdate(c CallSourceUpdate) {
	if c.System != "" {
		return
	}
	g, ok := e.pool.UpdateSource(c.DeviceSerial, c.SourceID, c.Encrypted, c.Emergency, c.Priority)
	if !ok {
		e.mu.Lock()
		if ac, sok := e.synthetic[c.DeviceSerial]; sok {
			if c.SourceID != 0 {
				ac.Grant.SourceID = c.SourceID
			}
			if c.Encrypted {
				ac.Grant.Encrypted = true
			}
			if c.Emergency {
				ac.Grant.Emergency = true
			}
			if c.Priority != 0 {
				ac.Grant.Priority = c.Priority
			}
			g = ac.Grant
			ok = true
		}
		e.mu.Unlock()
	}
	if !ok {
		e.log.Debug("call source update for unknown call",
			"device", c.DeviceSerial)
		return
	}
	enriched := CallSourceUpdate{
		DeviceSerial: c.DeviceSerial,
		System:       g.System,
		Protocol:     g.Protocol,
		GroupID:      g.GroupID,
		SourceID:     g.SourceID,
		FrequencyHz:  g.FrequencyHz,
		Encrypted:    g.Encrypted,
		Emergency:    g.Emergency,
		Priority:     g.Priority,
		At:           c.At,
	}
	e.bus.Publish(events.Event{
		Kind:    events.KindCallSourceUpdate,
		Payload: enriched,
	})
	e.log.Info("call source update",
		"device", c.DeviceSerial,
		"system", enriched.System,
		"tg", enriched.GroupID,
		"src", enriched.SourceID,
		"enc", enriched.Encrypted)
	e.applyEncryptedPolicy(c.DeviceSerial, g, g.Encrypted)
}

// callsBySystemGroup returns the active calls bound to a given system +
// talkgroup. A TETRA release/talker event is keyed by (System, GroupID) because
// the CMCE PDU that produced it is addressed to the GSSI and carries no device
// serial. Snapshots pool.Active(), so callers may end/mutate the results without
// holding a lock (endCall re-checks via the idempotent pool.Release).
func (e *Engine) callsBySystemGroup(system string, group uint32) []*ActiveCall {
	var out []*ActiveCall
	for _, ac := range e.pool.Active() {
		if ac.Grant.System == system && ac.Grant.GroupID == group {
			out = append(out, ac)
		}
	}
	return out
}

// handleCallRelease ends every active call matching the released (System,
// GroupID) at once — the decoded-teardown path that replaces waiting out the
// composer's hangtime/no-voice timers. A no-match release is a harmless no-op
// (the call may have already ended, or was never followed). endCall is
// idempotent (pool.Release returns nil if already released), so a release racing
// the hangtime end still publishes exactly one CallEnd.
func (e *Engine) handleCallRelease(r CallRelease) {
	reason := r.Reason
	if reason == EndReasonUnknown {
		reason = EndReasonReleased
	}
	for _, ac := range e.callsBySystemGroup(r.System, r.GroupID) {
		e.endCall(ac, reason)
	}
}

// handleCallTalker backfills the current transmitting party onto the active
// call(s) for (System, GroupID), reusing the KindCallSourceUpdate path (keyed by
// the resolved device serial). A talker update for an unfollowed call resolves
// to no serials and is a no-op.
//
// When per-transmission grouping is enabled, a genuine talker change on a TETRA
// call (a new member keying up on the same channel — the reporter's "second
// person replying") also rolls the recording to a fresh file: emit a
// KindCallSegment BEFORE the source backfill so the recorder closes the current
// file (still tagged the previous talker) and the next over opens a file named
// with the new talker. This is the split P25 Phase 1 gets from its traffic-channel
// terminator; TETRA's over boundary (D-TX-GRANTED) only surfaces here on the
// control channel, so the engine is the one place that can drive it.
func (e *Engine) handleCallTalker(t CallTalker) {
	if t.SourceID == 0 {
		return
	}
	for _, ac := range e.callsBySystemGroup(t.System, t.GroupID) {
		if e.splitTx && ac.Grant.Protocol == "tetra" &&
			ac.Grant.SourceID != 0 && ac.Grant.SourceID != t.SourceID {
			// A real talker change on a live call — split the recording so each
			// over is attributed to its own source. Emit before the source update
			// so the closing file keeps the prior talker's id.
			e.bus.Publish(events.Event{
				Kind:    events.KindCallSegment,
				Payload: CallSegment{DeviceSerial: ac.Device.Serial, At: t.At},
			})
			e.log.Debug("tetra: talker change — rolling recording to new transmission",
				"device", ac.Device.Serial, "tg", t.GroupID,
				"prev_src", ac.Grant.SourceID, "new_src", t.SourceID)
		}
		e.handleCallSourceUpdate(CallSourceUpdate{
			DeviceSerial: ac.Device.Serial,
			SourceID:     t.SourceID,
			At:           t.At,
		})
	}
}

// republishCallSource emits an enriched KindCallSourceUpdate for a source
// RID the engine recovered from a control-channel grant (issue #915), so the
// recorder patches the completed-call (webhook) grant it builds from its own
// session and SSE/TUI consumers patch their live view — the same downstream
// plumbing the in-call call.source update uses. System is set, so the event
// the engine's own subscription reads back is short-circuited by
// handleCallSourceUpdate (no re-entrant loop). Encrypted is carried from the
// bound grant unchanged; it is never flipped from a grant source alone.
func (e *Engine) republishCallSource(serial string, g Grant) {
	e.bus.Publish(events.Event{
		Kind: events.KindCallSourceUpdate,
		Payload: CallSourceUpdate{
			DeviceSerial: serial,
			System:       g.System,
			Protocol:     g.Protocol,
			GroupID:      g.GroupID,
			SourceID:     g.SourceID,
			FrequencyHz:  g.FrequencyHz,
			Encrypted:    g.Encrypted,
			At:           e.now(),
		},
	})
}

// handlePatch applies a patch announcement to the registry: an Add
// records the super-group → members mapping so later grants on the
// super-group are attributed to its members; a cancel drops it. An add
// merges its members into a known patch, and a patch whose adds stop
// repeating expires (patch.go).
func (e *Engine) handlePatch(p Patch) {
	if p.Add {
		e.patches.Apply(PatchGroup{
			System:     p.System,
			Protocol:   p.Protocol,
			SuperGroup: p.SuperGroup,
			Members:    p.Members,
			Vendor:     p.Vendor,
			UpdatedAt:  e.now(),
		})
		e.log.Debug("patch group active",
			"super", p.SuperGroup, "members", p.Members, "vendor", p.Vendor)
		return
	}
	e.patches.Delete(p.SuperGroup)
	e.log.Debug("patch group cancelled", "super", p.SuperGroup)
}

// Patches returns a snapshot of the engine's active patch groups.
func (e *Engine) Patches() []PatchGroup { return e.patches.Active() }

// EndCall is the explicit external signal that a call has ended (e.g.
// the protocol decoder saw a channel-release announcement, or an upstream
// test wants to release the device). reason is published in the CallEnd
// event payload.
func (e *Engine) EndCall(deviceSerial string, reason EndReason) bool {
	e.mu.Lock()
	ac, ok := e.calls[deviceSerial]
	e.mu.Unlock()
	if !ok {
		return false
	}
	e.endCall(ac, reason)
	return true
}

// Touch refreshes the LastHeardAt timestamp on the active call bound to
// deviceSerial. The protocol decoder calls this every time it sees voice
// activity on the followed frequency so the watchdog doesn't time it out.
func (e *Engine) Touch(deviceSerial string) {
	e.pool.Touch(deviceSerial, e.now())
}

// UpdateSignal stamps the call's measured received channel power (dBFS)
// onto the active call bound to deviceSerial. The voice composer calls it
// once at end-of-call, just before EndCall, so endCall carries the value
// into the published CallEnd. Covers both pool-bound trunked calls and
// synthetic (conventional-FM) calls.
func (e *Engine) UpdateSignal(deviceSerial string, dbfs float64) {
	e.pool.UpdateSignal(deviceSerial, dbfs)
	e.mu.Lock()
	if ac, ok := e.synthetic[deviceSerial]; ok && finiteMetric(dbfs) {
		v := dbfs
		ac.SignalDbFS = &v
	}
	e.mu.Unlock()
}

// UpdateDemod stamps the call's demod quality (RMS EVM % and estimated SNR dB)
// onto the bound trunked call and any synthetic call on the same serial, so the
// engine carries it into CallEnd. Mirrors UpdateSignal; called by the composer
// once at end-of-call, before EndCall.
func (e *Engine) UpdateDemod(deviceSerial string, evmPct, snrDB float64) {
	e.pool.UpdateDemod(deviceSerial, evmPct, snrDB)
	e.mu.Lock()
	if ac, ok := e.synthetic[deviceSerial]; ok {
		stampDemod(ac, evmPct, snrDB)
	}
	e.mu.Unlock()
}

// ActiveCalls returns a snapshot of every active call — trunked
// calls allocated through the voice pool plus synthetic calls owned
// by external scanners (the conventional FM scanner publishes these
// through HandleSyntheticCall).
func (e *Engine) ActiveCalls() []*ActiveCall {
	out := e.pool.Active()
	e.mu.Lock()
	for _, ac := range e.synthetic {
		cp := *ac // a snapshot, like pool.Active: synthetic calls mutate under e.mu
		out = append(out, &cp)
	}
	e.mu.Unlock()
	return out
}

// Unfollowed-call reasons surfaced on control-channel-observed calls via
// ActiveCall.UnfollowedReason / the API's unfollowed_reason field (issue #356).
// The strings are operator-facing and mirror the corresponding drop-site logs.
const (
	UnfollowedNoVoiceSDR = "no voice SDR configured"
	UnfollowedNoCoverage = "voice frequency outside every voice device's tuning window"
	UnfollowedAllBusy    = "all voice tuners busy with higher-priority calls"
)

// setObservedReason stamps (or clears, with reason "") the unfollowed-reason
// diagnostic on grant g's system-activity tracker entry. A no-op for grants
// observeCall skipped (data calls, individual calls) — those never surface in
// ObservedCalls, so they carry no reason.
func (e *Engine) setObservedReason(g Grant, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ac, ok := e.observed[observedKey(g)]; ok {
		ac.UnfollowedReason = reason
	}
}

// observeCall upserts the system-activity tracker entry for grant g. Called
// for every voice grant HandleGrant accepts, whether or not a tuner follows it.
func (e *Engine) observeCall(g Grant, tg *TalkGroup) {
	key := observedKey(g)
	e.mu.Lock()
	defer e.mu.Unlock()
	if ac, ok := e.observed[key]; ok {
		ac.Grant = g
		ac.Talkgroup = tg
		ac.LastHeardAt = g.At
		return
	}
	e.observed[key] = &ActiveCall{
		Grant:       g,
		Talkgroup:   tg,
		StartedAt:   g.At,
		LastHeardAt: g.At,
		// Device intentionally nil: this call is known only from the control
		// channel, not bound to a voice tuner.
	}
}

// ObservedCalls returns the voice calls the control channel has announced that
// are NOT currently being followed by a voice tuner — e.g. talkgroups that
// keyed up while every voice device was busy. They carry a nil Device. Combined
// with ActiveCalls at the API layer, they let an operator see every talkgroup
// up on the system (the P25 "only one active talkgroup" report), while audio
// stays limited to the number of voice tuners. Entries age out via runWatchdog.
func (e *Engine) ObservedCalls() []*ActiveCall {
	// Build the set of (system|tg|timeslot) keys a tuner is actively following
	// so they aren't double-reported as observed-only.
	followed := make(map[string]bool)
	for _, ac := range e.pool.Active() {
		followed[observedKey(ac.Grant)] = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ac := range e.synthetic {
		followed[observedKey(ac.Grant)] = true
	}
	out := make([]*ActiveCall, 0, len(e.observed))
	for key, ac := range e.observed {
		if followed[key] {
			continue
		}
		out = append(out, ac)
	}
	return out
}

func (e *Engine) startCall(d *VoiceDevice, g Grant, tg *TalkGroup) {
	ac, err := e.pool.Bind(d, g, tg, e.now())
	if err != nil {
		e.log.Warn("voice bind failed", "err", err, "grant", g.String())
		return
	}
	e.mu.Lock()
	e.calls[d.Serial] = ac
	e.mu.Unlock()
	// Whatever this call shows replaces what was remembered about an
	// earlier transmission of the talkgroup (issue #1475).
	e.forgetEncrypted(g)
	// A tuner is following the call now — clear any stale unfollowed-reason
	// stamped by an earlier drop of the same call's repeat grants, so the
	// diagnostic never outlives the condition it described. Issue #356.
	e.setObservedReason(g, "")
	e.bus.Publish(events.Event{
		Kind: events.KindCallStart,
		// Publish ac.Grant, not the caller's g: Bind stamped it with a
		// fresh CallID the voice chain + recorder use to fence cross-call
		// audio bleed on a reused tap serial.
		Payload: CallStart{
			Grant:        ac.Grant,
			Talkgroup:    tg,
			DeviceSerial: d.Serial,
			StartedAt:    ac.StartedAt,
		},
	})
	e.log.Info("call started",
		"device", d.Serial,
		"grant", g.String(),
		"priority", EffectivePriority(g, tg))
	// Apply the encrypted-call policy for grants that already signal
	// encryption (P25 Phase 2). Phase 1 / compressed grants surface
	// encryption mid-call via handleCallEncryption / handleCallSourceUpdate.
	e.applyEncryptedPolicy(d.Serial, g, g.Encrypted)
}

// applyEncryptedPolicy enforces the trunking.encrypted_calls policy on
// the pool-bound call on serial once it is known to be encrypted.
// encrypted is computed by the caller from the context it has (grant
// flag, encryption-sync ALGID, or source-update flag). A decryptable
// call (operator holds a matching key) is always followed — any pending
// metadata release is cancelled. Otherwise: ignore ends the call now;
// metadata arms the watchdog to release it after the follow window;
// follow does nothing. Synthetic (conventional-FM) calls aren't pool-
// bound, so this is a no-op for them. Issue #711.
//
// Under ignore, on a system the operator holds keys for, a call is ended
// only once its key has been named (keyNamed): by the voice channel's
// encryption sync, or by a grant that carries a key id. Until then the
// encrypted flag says that the call is encrypted, not with which key.
// HandleGrant lets such a grant through for exactly that reason, and
// ending it here started and ended the call in the same instant, before
// the voice channel could name a key the operator holds. A call whose key
// is never named (no encryption sync decoded) is followed to its end, as
// under follow.
func (e *Engine) applyEncryptedPolicy(serial string, g Grant, encrypted bool) {
	if !encrypted {
		return
	}
	if e.keyConfigured(g.System, g.KeyID) {
		e.pool.DisarmEncryptedRelease(serial)
		return
	}
	switch e.encModeFor(g.System) {
	case EncryptedIgnore:
		if e.systemHasKeys(g.System) && !keyNamed(g) {
			e.log.Info("following encrypted call until its voice channel names the key (encrypted_calls mode: ignore, system has encryption_keys)",
				"device", serial, "grant", g.String())
			return
		}
		e.mu.Lock()
		ac := e.calls[serial]
		e.mu.Unlock()
		if ac != nil {
			e.log.Info("releasing encrypted call (encrypted_calls mode: ignore)",
				"device", serial, "grant", g.String())
			e.endCall(ac, EndReasonEncrypted)
		}
	case EncryptedMetadata:
		e.pool.ArmEncryptedRelease(serial, e.now().Add(e.encMetadataFollowFor(g.System)))
	}
}

// keyNamed reports whether anything has named the call's encryption key:
// an encryption sync from the voice channel (handleCallEncryption sets the
// algorithm and key together; a clear sync, algorithmClear, names none) or
// a grant that carries a key id itself. A grant flagged encrypted with
// neither says that the call is encrypted, not with which key.
func keyNamed(g Grant) bool {
	return (g.AlgorithmID != 0 && g.AlgorithmID != algorithmClear) || g.KeyID != 0
}

// handleTalkerAlias short-circuits the metadata-mode hold: once a system's
// talker alias has fully reassembled (P25 Phase 2 FACCH-S header + data
// blocks, decoded during call hangtime), the reason we held the tuner is
// satisfied, so release it right away rather than waiting out the rest of
// the metadata_follow_ms window. Only calls already armed for an encrypted
// release are affected — a follow-mode call, a clear call, or one not yet
// known encrypted is left running. Issue #711.
func (e *Engine) handleTalkerAlias(a TalkerAlias) {
	ac := e.pool.ArmedCallBySource(a.System, a.SourceID)
	if ac == nil {
		return
	}
	e.log.Info("releasing encrypted call after talker alias completed (encrypted_calls mode: metadata)",
		"device", ac.Device.Serial, "grant", ac.Grant.String(), "alias", a.Alias)
	e.endCall(ac, EndReasonEncrypted)
}

func (e *Engine) endCall(ac *ActiveCall, reason EndReason) {
	released := e.pool.Release(ac.Device.Serial)
	if released == nil {
		return // already released elsewhere
	}
	e.mu.Lock()
	delete(e.calls, ac.Device.Serial)
	e.mu.Unlock()
	// EndReasonEncrypted is used only by the encrypted-call policy, on a
	// call it knows to be encrypted. The grant can have lost that since:
	// a grant that moves the call to another channel replaces it with the
	// control channel's (Retune). The call log stores this grant, and a
	// row ended as encrypted but marked clear is wrong (issue #1475).
	g := released.Grant
	if reason == EndReasonEncrypted {
		g.Encrypted = true
		// Remember the transmission, so that the control channel's repeats
		// of its grant do not start it again as a new call (issue #1475).
		// Not on a system the operator holds keys for while the voice
		// channel has not yet named the call's algorithm and key: the
		// engine does not know that this call cannot be decrypted, and
		// skipping its repeats could skip a call the operator has the key
		// for.
		if g.AlgorithmID != 0 || !e.systemHasKeys(g.System) {
			e.rememberEncrypted(g, released.GrantSaidClear)
		}
	}
	e.bus.Publish(events.Event{
		Kind: events.KindCallEnd,
		Payload: CallEnd{
			Grant:        g,
			Talkgroup:    released.Talkgroup,
			DeviceSerial: ac.Device.Serial,
			StartedAt:    released.StartedAt,
			EndedAt:      e.now(),
			Reason:       reason,
			SignalDbFS:   released.SignalDbFS,
			EVMPct:       released.EVMPct,
			SNRDb:        released.SNRDb,
		},
	})
	e.log.Info("call ended",
		"device", ac.Device.Serial,
		"grant", g.String(),
		"reason", reason.String())
}

func (e *Engine) runWatchdog() {
	now := e.now()
	// Encrypted-call policy (mode: metadata): release any call whose
	// metadata-follow window has elapsed. Done first so a call due for an
	// encrypted release isn't also reaped as an inactivity timeout in the
	// same tick. Issue #711.
	for _, ac := range e.pool.EncryptedReleasesDue(now) {
		e.log.Debug("watchdog: releasing encrypted call after metadata window",
			"device", ac.Device.Serial, "grant", ac.Grant.String())
		e.endCall(ac, EndReasonEncrypted)
	}
	// Motorola Type II (#1408): end a call whose grant the control channel
	// has stopped repeating, whatever the voice chain says. Its analog voice
	// channel keeps carrying audio after the call, because the system hands
	// it to the next talkgroup, and that audio keeps LastHeardAt fresh.
	for _, ac := range e.pool.Active() {
		if e.grantStale(ac, now) {
			e.log.Info("call's grant is no longer repeated on the control channel; ending it",
				"device", ac.Device.Serial,
				"grant", ac.Grant.String(),
				"last_grant_ago", now.Sub(ac.LastGrantAt),
				"grant_timeout", grantLivenessTimeout)
			e.endCall(ac, endReasonFor(ac))
		}
	}
	cutoff := now.Add(-e.timeout)
	for _, ac := range e.pool.Active() {
		if ac.LastHeardAt.Before(cutoff) {
			// Distinguish carrier-drop natural end from silent-from-
			// start decode failure. P25 trunking has no explicit
			// channel-release message on the CC for most calls, so
			// the only natural end-of-call signal IS the grace
			// timeout after the last LDU. A call whose LastHeardAt
			// advanced past StartedAt received frames at least once
			// — its end is "carrier dropped, watchdog reaped after
			// the grace window" → EndReasonNormal. A call whose
			// LastHeardAt is still equal to StartedAt never decoded
			// a single frame → EndReasonTimeout (the real failure
			// mode issue #356 wants to surface). Issue #356
			// follow-up: a field log showed three healthy calls all
			// reported as reason=timeout, leading the operator to
			// believe the decode was still broken when it was
			// actually a terminology problem.
			reason := EndReasonTimeout
			if ac.LastHeardAt.After(ac.StartedAt) {
				reason = EndReasonNormal
			}
			e.log.Debug("watchdog: reaping call",
				"device", ac.Device.Serial,
				"grant", ac.Grant.String(),
				"last_heard_at", ac.LastHeardAt,
				"started_at", ac.StartedAt,
				"now", now,
				"elapsed", now.Sub(ac.LastHeardAt),
				"timeout", e.timeout,
				"reason", reason)
			e.endCall(ac, reason)
		}
	}
	// Age out system-activity entries the control channel has stopped
	// repeating: once a call drops, its grant TSBKs stop, so the same grace
	// window that reaps a followed call clears its observed-only siblings.
	e.mu.Lock()
	for key, ac := range e.observed {
		if ac.LastHeardAt.Before(cutoff) {
			delete(e.observed, key)
		}
	}
	e.mu.Unlock()
}

func (e *Engine) shutdown() {
	// Cancel any parked notification-hold timers so they can't fire into a torn-down
	// engine (their flush is a no-op once Run has exited, but stopping the timers
	// releases the goroutines promptly).
	e.mu.Lock()
	for key, h := range e.held {
		if h.timer != nil {
			h.timer.Stop()
		}
		delete(e.held, key)
	}
	e.mu.Unlock()
	for _, ac := range e.pool.Active() {
		e.endCall(ac, EndReasonNormal)
	}
}

// HandleSyntheticCall registers a call originated by a non-trunked
// source (the conventional FM scanner is the canonical example) that
// already owns its SDR — no VoicePool binding, no re-tune, no
// preemption logic. The engine publishes CallStart and adds the call
// to ActiveCalls() so the API + TUI surfaces light up like any
// other call. Pair with EndSyntheticCall to release.
//
// deviceSerial must be unique across the daemon's call set so the
// recorder can route WritePCM samples to the right WAV.
func (e *Engine) HandleSyntheticCall(g Grant, deviceSerial string) {
	if g.At.IsZero() {
		g.At = e.now()
	}
	tg := e.talkgroups.Lookup(g.System, g.GroupID)
	if tg == nil && g.GroupLabel != "" {
		// A conventional channel's configured label doubles as its alpha tag
		// when the catalogue has no entry. Deliberately not added to the DB:
		// the catalogue stays authoritative and nothing is persisted.
		tg = &TalkGroup{System: g.System, ID: g.GroupID, AlphaTag: g.GroupLabel, Scan: true, Stream: true, Record: true}
	}
	ac := &ActiveCall{
		Device:      &VoiceDevice{Serial: deviceSerial},
		Grant:       g,
		Talkgroup:   tg,
		StartedAt:   e.now(),
		LastHeardAt: e.now(),
	}
	e.mu.Lock()
	e.synthetic[deviceSerial] = ac
	e.mu.Unlock()
	e.bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: CallStart{
			Grant:        g,
			Talkgroup:    tg,
			DeviceSerial: deviceSerial,
			StartedAt:    ac.StartedAt,
		},
	})
	e.log.Info("synthetic call started",
		"device", deviceSerial,
		"grant", g.String())
}

// EndSyntheticCall is the conventional scanner's "carrier dropped"
// signal. Publishes CallEnd and forgets the call. Returns false if
// the engine has no synthetic call bound to deviceSerial.
func (e *Engine) EndSyntheticCall(deviceSerial string, reason EndReason) bool {
	e.mu.Lock()
	ac, ok := e.synthetic[deviceSerial]
	if ok {
		delete(e.synthetic, deviceSerial)
	}
	e.mu.Unlock()
	if !ok {
		return false
	}
	e.bus.Publish(events.Event{
		Kind: events.KindCallEnd,
		Payload: CallEnd{
			Grant:        ac.Grant,
			Talkgroup:    ac.Talkgroup,
			DeviceSerial: deviceSerial,
			StartedAt:    ac.StartedAt,
			EndedAt:      e.now(),
			Reason:       reason,
			SignalDbFS:   ac.SignalDbFS,
			EVMPct:       ac.EVMPct,
			SNRDb:        ac.SNRDb,
		},
	})
	e.log.Info("synthetic call ended",
		"device", deviceSerial,
		"reason", reason.String())
	return true
}

// TalkgroupForDevice returns the talkgroup of the active call bound to
// deviceSerial, or nil when no call is active on that device. The live
// audio path uses it to honour the per-talkgroup Mute flag. Safe to
// call from any goroutine.
func (e *Engine) TalkgroupForDevice(deviceSerial string) *TalkGroup {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ac, ok := e.calls[deviceSerial]; ok {
		return ac.Talkgroup
	}
	if ac, ok := e.synthetic[deviceSerial]; ok {
		return ac.Talkgroup
	}
	return nil
}

// ScanMode returns the engine's current scan mode. Safe to call from
// any goroutine.
func (e *Engine) ScanMode() ScanMode {
	e.modeMu.RLock()
	defer e.modeMu.RUnlock()
	return e.scanMode
}

// SetScanMode swaps the engine's global scan mode at runtime — the API
// cockpit calls this when the operator flips the global scan_mode
// from the TUI. Returns the previous mode so the caller can log /
// audit the change. A system with its own scan mode
// (trunking.systems[].scan_mode) keeps it: this changes the mode only of
// the systems that have none.
func (e *Engine) SetScanMode(m ScanMode) ScanMode {
	e.modeMu.Lock()
	defer e.modeMu.Unlock()
	prev := e.scanMode
	e.scanMode = m
	return prev
}

// scanModeFor is the scan mode a grant on system is gated by: the system's
// own (trunking.systems[].scan_mode) when it has one, otherwise the global
// mode. Issue #1476.
func (e *Engine) scanModeFor(system string) ScanMode {
	e.modeMu.RLock()
	defer e.modeMu.RUnlock()
	if m, ok := e.scanModes[system]; ok {
		return m
	}
	return e.scanMode
}

// SystemScanModes returns a copy of the systems that have their own scan
// mode, by system name; nil when none has. Safe to call from any goroutine.
func (e *Engine) SystemScanModes() map[string]ScanMode {
	e.modeMu.RLock()
	defer e.modeMu.RUnlock()
	return copyScanModes(e.scanModes)
}

// SetSystemScanModes replaces the per-system scan modes — the daemon calls
// it when a config reload changed a trunking.systems[].scan_mode. A system
// absent from modes goes back to the global mode. The next grant is gated by
// the new map; a call already in progress is not ended. The engine copies
// the map.
func (e *Engine) SetSystemScanModes(modes map[string]ScanMode) {
	c := copyScanModes(modes)
	e.modeMu.Lock()
	defer e.modeMu.Unlock()
	e.scanModes = c
}

// copyScanModes returns a copy of m, nil for an empty map.
func copyScanModes(m map[string]ScanMode) map[string]ScanMode {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]ScanMode, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// encModeFor returns the encrypted-call handling mode configured for
// system (trunking.systems[].encrypted_calls.mode). A system with no
// override defaults to EncryptedFollow — the pre-issue-711 behaviour.
// The map is read-only after NewEngine, so no lock. Issue #711.
func (e *Engine) encModeFor(system string) EncryptedMode {
	return e.encModes[system] // zero value is EncryptedFollow
}

// encMetadataFollowFor returns the metadata-mode follow window configured
// for system. A system with no override (or a non-positive value) uses
// defaultEncryptedMetadataFollow. Read-only after NewEngine. Issue #711.
func (e *Engine) encMetadataFollowFor(system string) time.Duration {
	if d, ok := e.encFollows[system]; ok && d > 0 {
		return d
	}
	return defaultEncryptedMetadataFollow
}

// keyConfigured reports whether the operator supplied an encryption key
// whose key ID matches keyID for system — i.e. the call is "decryptable"
// (captured for in-process or out-of-band decode) and must be exempt
// from the encrypted-call policy. Issue #711.
func (e *Engine) keyConfigured(system string, keyID uint16) bool {
	ids := e.configuredKeys[system]
	return ids != nil && ids[keyID]
}

// systemHasKeys reports whether the operator supplied any encryption key
// for system. HandleGrant uses it to avoid dropping an encrypted grant at
// grant time (mode: ignore) on a system the operator has keys for — the
// grant may not carry a KeyID yet, so the decision is deferred to the
// in-call handlers where the KeyID is known. Issue #711.
func (e *Engine) systemHasKeys(system string) bool {
	return len(e.configuredKeys[system]) > 0
}

// grantLivenessTimeout is how long a call of a grant-driven protocol (see
// grantDrivenLiveness) stays up after the control channel last granted it.
// It is trunk-recorder's default callTimeout ("a call will stop recording and
// save if it has not received anything on the control channel after this many
// seconds"), the rule it uses on SmartNet / SmartZone. A SmartNet control
// channel repeats a single-OSW group voice update for every active channel
// many times a second, so 3 s is several hundred OSWs; a call it cuts on a
// control channel that weak re-grants as a new call on its next update.
const grantLivenessTimeout = 3 * time.Second

// grantDrivenLiveness reports whether a protocol's calls are kept alive by the
// control channel's repeated grants rather than by decoded voice. Motorola
// Type II analog voice (#1408) is the case that needs it: an analog voice
// chain cannot tell this call's audio from the next talkgroup's on a
// reassigned channel, so its Touch would hold the call (and the voice SDR)
// for as long as the channel is busy.
//
// Not P25: its grants legitimately reuse a channel under several talkgroups
// (#915), and its digital chains end a call on its own terminator / talkgroup.
func grantDrivenLiveness(protocol string) bool {
	return protocol == "motorola"
}

// grantStale reports whether ac is a grant-driven call whose last grant is
// older than grantLivenessTimeout.
func (e *Engine) grantStale(ac *ActiveCall, now time.Time) bool {
	return grantDrivenLiveness(ac.Grant.Protocol) && !ac.LastGrantAt.IsZero() &&
		now.Sub(ac.LastGrantAt) > grantLivenessTimeout
}

// endReasonFor classifies a call ended for inactivity like the watchdog does:
// normal if it ever heard voice, timeout if it never did.
func endReasonFor(ac *ActiveCall) EndReason {
	if ac.LastHeardAt.After(ac.StartedAt) {
		return EndReasonNormal
	}
	return EndReasonTimeout
}

// endCallsSupersededBy ends the active calls a grant-driven grant g proves
// over (#1408):
//
//   - a call of ANOTHER talkgroup on g's frequency: the system has handed its
//     voice channel to g's talkgroup, so the call it carried is over (what
//     trunk-recorder does when a grant names a frequency already in use);
//   - a call of g's OWN talkgroup whose grant went stale: g starts a new call
//     rather than extending one the control channel stopped granting.
//
// A patch relation between the two grants keeps the old call (a patched call
// is one call under several talkgroups).
func (e *Engine) endCallsSupersededBy(g Grant) {
	now := e.now()
	for _, ac := range e.pool.Active() {
		if ac.Grant.System != g.System || !grantDrivenLiveness(ac.Grant.Protocol) {
			continue
		}
		if ac.Grant.GroupID == g.GroupID {
			if e.grantStale(ac, now) {
				e.log.Info("grant after its call's grants had stopped; starting a new call",
					"device", ac.Device.Serial, "old", ac.Grant.String(), "grant", g.String(),
					"last_grant_ago", now.Sub(ac.LastGrantAt))
				e.endCall(ac, endReasonFor(ac))
			}
			continue
		}
		if ac.Grant.FrequencyHz != g.FrequencyHz || patchRelated(ac.Grant, g) {
			continue
		}
		e.log.Info("voice channel granted to another talkgroup; ending the call it carried",
			"device", ac.Device.Serial, "old", ac.Grant.String(), "grant", g.String())
		e.endCall(ac, EndReasonNormal)
	}
}

// patchRelated reports whether two grants belong to one patched call: either
// names the other's talkgroup as a patch member.
func patchRelated(a, b Grant) bool {
	for _, m := range a.PatchedGroups {
		if m == b.GroupID {
			return true
		}
	}
	for _, m := range b.PatchedGroups {
		if m == a.GroupID {
			return true
		}
	}
	return false
}
