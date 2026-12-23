package phase2

import (
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// pn44SeedFromNSB computes the PN44 descrambler seed from the
// (WACN, SystemID, ColorCode) triple carried in a Network Status
// Broadcast - Update MAC PDU per TIA-102.BBAC-1 §7.2.5 equation (5).
func pn44SeedFromNSB(nsb NetworkStatusBroadcast) uint64 {
	return framing.PN44SeedFromIdentity(nsb.WACN, nsb.SystemID, nsb.ColorCode)
}

// ControlChannel ingests P25 Phase 2 MAC PDUs from a single Phase 2
// traffic channel and republishes voice grants as
// events.KindGrant. Phase 2 doesn't have a dedicated control
// channel — late-grant signalling rides MAC slots interleaved with
// voice — so the state machine treats every MAC PDU as a
// potential grant carrier.
//
// Mirrors the shape of internal/radio/p25/phase1/control.go: the
// engine-facing surface is identical (cc.locked / cc.lost / grant
// events), with `trunking.Grant.Protocol = "p25-phase2"` so the
// engine + recorder + composer don't need to know the difference.
type ControlChannel struct {
	bus        *events.Bus
	log        *slog.Logger
	systemName string
	freqHz     uint32
	now        func() time.Time

	// air is ProcessAir's cross-call framer / descramble-mask state
	// (see control_air.go). Lazily constructed on the first call.
	air *airState

	mu               sync.Mutex
	locked           bool
	strictValidation bool
	scramblerSeed    uint64
	// softDecision, when set, is stamped onto every published Phase 2
	// voice grant (P25Phase2Decode.SoftDecision) so the voice composer /
	// sigfollow build their traffic-channel receiver with the
	// soft-decision demod path (issue #915). The CC's own receiver is
	// unaffected — this field only travels to the traffic-channel decode.
	softDecision bool
	// equalizer, when set, is stamped onto every published Phase 2 voice
	// grant (P25Phase2Decode.Equalizer) so the voice composer / sigfollow
	// build the traffic-channel receiver with the blind CMA equalizer
	// (issue #915). Default false leaves the symbol stream untouched.
	equalizer bool
	// dcBlock, when set, is stamped onto every published Phase 2 voice
	// grant (P25Phase2Decode.DCBlock) so the composer / sigfollow build
	// the traffic-channel receiver with the DC-removal high-pass (the
	// P1/TETRA voice-receiver stage, ported for parity).
	dcBlock bool
	// bandPlan accumulates IdentifierUpdate MAC PDUs so publishGrant
	// can resolve a voice grant's (ChannelID, ChannelNumber) into a
	// downlink frequency. Guarded by mu.
	bandPlan BandPlan
	// Camped-site identity accumulated from the control channel's
	// status broadcasts: siteRFSS / siteSite come from the RFSS Status
	// Broadcast (opcode 0xFA), netWACN / netSysID / nac from the
	// Network Status Broadcast (the Color Code equals the Phase 1 NAC
	// per spec). Stamped onto grant / affiliation / registration events
	// so consumers can label them by serving site (issue #698). The
	// Phase 2 MAC has no NetworkModel — a simple last-seen cache (like
	// bandPlan above) is sufficient. Guarded by mu.
	siteRFSS uint8
	siteSite uint8
	netWACN  uint32
	netSysID uint16
	nac      uint16
	// lastSitePublish edge-triggers the KindSiteUpdate bus event so a steady
	// Phase 2 CC (which rebroadcasts NSB/RFSS status many times a second)
	// publishes once per identity change, not per broadcast — mirroring Phase 1
	// and TETRA. Guarded by mu. See publishSiteUpdate.
	lastSitePublish sitePublishState

	// macDecoded counts MAC PDUs that reached Ingest, i.e. those that
	// cleared RS(63,35) + CRC in DecodeAirMAC (ProcessAir). It is the
	// Phase 2 decode-activity signal the wideband engine's diagnostics
	// gate reads via DecodedFrames; bumped from the IQ-pump goroutine but
	// exported as an atomic so other goroutines can sample it lock-free.
	macDecoded atomic.Uint64
	// protectedMACSeen latches the one log line for a discarded protected
	// MAC PDU (noteProtectedMAC).
	protectedMACSeen atomic.Bool

	// lastActivityNano is the Unix-nanos timestamp of the most recent MAC
	// PDU that reached Ingest (i.e. cleared the air framer + RS + CRC
	// chain) — the decode heartbeat the ccdecoder pipeline's signal-time
	// drought watchdog (resyncGuard) compares across calls, the same
	// contract as the TETRA ControlChannel's LastActivityNano.
	lastActivityNano atomic.Int64

	// macCensus counts, per MAC opcode, every PDU that reached Ingest.
	// It backs the control-channel opcode census (issue #915): the
	// per-grant DEBUG line only fires for opcodes GT already parses as a
	// grant, so it can't reveal a RID-bearing grant arriving under an
	// opcode GT drops or mis-maps — the leading suspect for the calls
	// whose source RID never populates. The census has no such blind
	// spot: it inventories the raw opcode set with a one-shot byte sample
	// so a source-less-call log pins the remaining gap on a missing/
	// mis-mapped opcode (decode-side) vs. an association gap. Guarded by mu.
	macCensus map[Opcode]uint64
}

// DecodedFrames reports the cumulative count of MAC PDUs that cleared
// FEC + CRC on this channel. It is the protocol-agnostic decode-activity
// counter the wideband engine polls to gate per-channel power logging.
func (c *ControlChannel) DecodedFrames() uint64 { return c.macDecoded.Load() }

// LastActivityNano returns the Unix-nano timestamp of the most recent MAC
// PDU that reached Ingest, or 0 before the first. The ccdecoder pipeline's
// signal-time drought watchdog compares successive values — any change means
// a decode landed since the previous check. Same contract as the TETRA
// ControlChannel's LastActivityNano.
func (c *ControlChannel) LastActivityNano() int64 {
	return c.lastActivityNano.Load()
}

// MACCensus returns a snapshot of the per-opcode PDU counts observed on
// this control channel since start. Used by tests and available for the
// daemon/metrics to surface the opcode inventory that disambiguates the
// #915 remaining-gap fork (missing/mis-mapped grant opcode vs association).
func (c *ControlChannel) MACCensus() map[Opcode]uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[Opcode]uint64, len(c.macCensus))
	for op, n := range c.macCensus {
		out[op] = n
	}
	return out
}

// censusObserve records p's opcode in the running census and logs a
// one-shot sample (opcode + name + known-flag + payload hex) the first
// time each distinct opcode is seen, plus a full opcode:count summary at a
// coarse cadence. Pure telemetry — it changes no decode or dispatch
// behaviour. See macCensus for why this exists (issue #915).
func (c *ControlChannel) censusObserve(p MACPDU) {
	c.mu.Lock()
	if c.macCensus == nil {
		c.macCensus = make(map[Opcode]uint64)
	}
	first := c.macCensus[p.Opcode] == 0
	c.macCensus[p.Opcode]++
	c.mu.Unlock()

	if first {
		c.log.Debug("p25/phase2 cc mac census: opcode seen",
			"system", c.systemName, "freq", c.freqHz,
			"opcode", fmt.Sprintf("0x%02X", uint8(p.Opcode)),
			"name", p.Opcode.String(), "known", p.Opcode.IsKnown(),
			"len", len(p.Payload), "payload_hex", hex.EncodeToString(p.Payload))
	}
	// Rolling frequency table, throttled to keep the log quiet. The
	// distribution (which opcodes dominate, and whether a RID-bearing
	// grant opcode is present at all) is what characterises a system.
	if n := c.macDecoded.Load(); n != 0 && n%censusSummaryEvery == 0 {
		c.log.Debug("p25/phase2 cc mac census: summary",
			"system", c.systemName, "freq", c.freqHz,
			"pdus", n, "opcodes", c.censusSummary())
	}
}

// censusSummary renders the per-opcode counts as a stable, opcode-sorted
// "0xNN(name)=count" list for a single log field.
func (c *ControlChannel) censusSummary() string {
	c.mu.Lock()
	ops := make([]Opcode, 0, len(c.macCensus))
	for op := range c.macCensus {
		ops = append(ops, op)
	}
	counts := make(map[Opcode]uint64, len(c.macCensus))
	for op, n := range c.macCensus {
		counts[op] = n
	}
	c.mu.Unlock()
	sort.Slice(ops, func(i, j int) bool { return ops[i] < ops[j] })
	var b strings.Builder
	for i, op := range ops {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "0x%02X(%s)=%d", uint8(op), op.String(), counts[op])
	}
	return b.String()
}

// censusSummaryEvery is how many Ingested MAC PDUs elapse between rolling
// census-summary log lines. Coarse enough to stay quiet on a busy CC.
const censusSummaryEvery = 2048

// MACDecodeConfig carries the per-channel parameters a Phase 2 traffic
// channel's receiver and signalling decode need from the grant that
// started it. The voice composer and sigfollow build one from
// trunking.Grant.P25Phase2Decode; the control channel stamps that grant
// field from its own state (publishGrant).
type MACDecodeConfig struct {
	// Seed is the 44-bit PN44 descramble seed (WACN, System ID, Color
	// Code), 0 while the site's identity is not yet known (issue #1364).
	Seed uint64
	// SoftDecision requests the receiver-level soft-decision demod path
	// (issue #915). It only travels with the grant to the composer /
	// sigfollow receiver setup.
	SoftDecision bool
	// Equalizer requests the blind CMA adaptive equalizer on the Phase 2
	// traffic-channel receiver (receiver.Options.Equalizer, issue #915): it
	// removes residual inter-symbol interference on the symbol stream ahead
	// of the differential decode. Default false leaves the symbol stream
	// untouched.
	Equalizer bool
	// DCBlock requests the DC-removal high-pass on the Phase 2
	// traffic-channel receiver (receiver.Options.EnableDCBlock): it strips a
	// zero-IF front end's LO-leakage spur from an on-channel voice DDC, the
	// same stage the P1 / TETRA voice receivers run. Default false leaves
	// the IQ untouched.
	DCBlock bool
}

// SetSoftDecision toggles whether published Phase 2 voice grants request
// the soft-decision traffic-channel demod path (issue #915). It does not
// change the CC's own receiver; it only sets the flag the composer /
// sigfollow read off the grant to build a soft-decision receiver.
func (c *ControlChannel) SetSoftDecision(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.softDecision = on
}

// SetEqualizer toggles whether published Phase 2 voice grants request the
// blind CMA adaptive equalizer on the traffic-channel demod path (issue
// #915). Like SetSoftDecision it does not change the CC's own receiver; it
// only sets the flag the composer / sigfollow read off the grant.
func (c *ControlChannel) SetEqualizer(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.equalizer = on
}

// SetDCBlock toggles whether published Phase 2 voice grants request the
// DC-removal high-pass on the traffic-channel demod path (p25_phase2_dc_block
// — the same zero-IF LO-spur stage the P1 / TETRA voice receivers run). Like
// SetSoftDecision it does not change the CC's own receiver; it only sets the
// flag the composer / sigfollow read off the grant.
func (c *ControlChannel) SetDCBlock(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dcBlock = on
}

// SetScramblerSeed installs the 44-bit PN44 seed ProcessAir descrambles
// the scrambled signalling bursts with, and that published grants carry
// to the traffic channel. Typical callers derive the seed via
// framing.PN44SeedFromIdentity(WACN, SysID, CC); the control channel
// installs it itself from a Network Status Broadcast.
func (c *ControlChannel) SetScramblerSeed(seed uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scramblerSeed = seed
}

// ScramblerSeed returns the currently-configured 44-bit PN44 seed.
func (c *ControlChannel) ScramblerSeed() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scramblerSeed
}

// SetStrictValidation toggles the strict frame-validity filter on the
// Ingest path. When enabled, MAC PDUs whose 8-bit Opcode is not in
// the documented TIA-102.AABF / BBAB set are silently dropped at
// Ingest time. The air-format decode already checks each burst's
// RS(63,35) and CRC; strict-mode tightens it further so a PDU that
// passed them by chance still drops out.
func (c *ControlChannel) SetStrictValidation(strict bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.strictValidation = strict
}

// Options configure a ControlChannel.
type Options struct {
	Bus         *events.Bus
	Log         *slog.Logger
	SystemName  string
	FrequencyHz uint32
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
		now:        now,
	}
}

// Ingest hands one decoded MAC PDU to the state machine. Real
// captures arrive from an upstream H-DQPSK demod through ProcessAir
// (air framer + RS(63,35) + CRC); tests publish PDUs directly.
//
// Network Status Broadcast - Update PDUs (opcode 0xFB) auto-update
// the descrambler seed from their (WACN, SystemID, ColorCode)
// payload per TIA-102.BBAC-1 §7.2.5 equation (5). Until the first
// one, the control channel has no seed (the connectors install none:
// the configuration does not name the site's identity) and its grants
// carry none, so a voice chain waits for the site's identity rather
// than descramble with a wrong seed (issue #1364).
func (c *ControlChannel) Ingest(p MACPDU) {
	c.macDecoded.Add(1)
	c.lastActivityNano.Store(c.now().UnixNano())
	c.censusObserve(p)
	c.mu.Lock()
	strict := c.strictValidation
	c.mu.Unlock()
	if strict && !p.Opcode.IsKnown() {
		return
	}
	if nsb, ok := p.AsNetworkStatusBroadcast(); ok {
		c.installSeedFromNSB(nsb)
		// Capture the network identity so site / grant / affiliation /
		// registration events can carry WACN + System ID + NAC. The
		// Color Code equals the Phase 1 NAC per TIA-102.BBAB.
		c.mu.Lock()
		c.netWACN = nsb.WACN
		c.netSysID = nsb.SystemID
		c.nac = nsb.ColorCode
		c.mu.Unlock()
		// The NSB is the sole carrier of WACN + System ID on Phase 2 —
		// publish immediately so they reach the SiteTracker/API the instant
		// they land, rather than waiting for an RFSS Status Broadcast to
		// flush them (mirrors the Phase 1 NSB handler). Called outside the
		// lock: publishSiteUpdate takes c.mu itself.
		c.publishSiteUpdate()
	}
	if r, ok := p.AsRFSSStatusBroadcast(); ok {
		c.mu.Lock()
		c.siteRFSS = r.RFSS
		c.siteSite = r.Site
		c.mu.Unlock()
		c.publishSiteUpdate()
	}
	if u, ok := p.AsIdentifierUpdate(); ok {
		c.mu.Lock()
		c.bandPlan.Apply(u)
		c.mu.Unlock()
		c.log.Debug("p25/phase2 identifier update",
			"opcode", p.Opcode, "id", u.ChannelID,
			"base_hz", u.BaseHz, "spacing_hz", u.SpacingHz,
			"tdma", u.AccessTDMA, "slots_per_carrier", u.SlotsPerCarrier)
	}
	if pg, ok := p.AsMotorolaPatchGroup(); ok {
		members := make([]uint32, len(pg.Patched))
		for i, m := range pg.Patched {
			members[i] = uint32(m)
		}
		c.publishPatch(uint32(pg.SuperGroup), members, "motorola", true)
	}
	if super, ok := p.AsMotorolaPatchDelete(); ok {
		c.publishPatch(super, nil, "motorola", false)
	}
	if g, ok := p.AsGroupAffiliationResponse(); ok {
		c.publishAffiliation(g)
	}
	if u, ok := p.AsUnitRegistrationResponse(); ok {
		c.publishUnitRegistration(u)
	}
	if p.IsIdle() {
		return
	}
	if !c.locked {
		c.mu.Lock()
		if !c.locked {
			c.locked = true
			c.bus.Publish(events.Event{
				Kind: events.KindCCLocked,
				Payload: LockState{
					FrequencyHz: c.freqHz,
				},
			})
			c.log.Info("p25/phase2 cc locked",
				"freq", c.freqHz, "system", c.systemName)
		}
		c.mu.Unlock()
	}
	if g, ok := p.AsGroupVoiceChannelGrant(); ok {
		c.publishGrant(g, p.Opcode, uint32(g.GroupAddress))
	}
	// A grant update repeats the site's calls in progress: the way a
	// receiver that missed a grant (or tuned in after it) still finds the
	// call. Published like the Phase 1 GRP_V_CH_GRANT_UPDT, as a grant with
	// no source radio.
	if updates, ok := p.AsGroupVoiceChannelGrantUpdates(); ok {
		for _, g := range updates {
			c.publishGrant(g, p.Opcode, uint32(g.GroupAddress))
		}
	}
	if u, ok := p.AsUnitToUnitVoiceChannelGrant(); ok {
		// A unit-to-unit (private) call is still a voice grant the
		// engine must tune; map the 24-bit target unit into GroupID so
		// the recorder files it under the destination.
		c.publishGrant(GroupVoiceChannelGrant{
			ChannelID:     u.ChannelID,
			ChannelNumber: u.ChannelNumber,
			SourceID:      u.SourceID,
		}, p.Opcode, u.TargetID)
	}
}

// installSeedFromNSB recomputes the PN44 descrambler seed from a
// freshly-parsed Network Status Broadcast - Update payload and
// updates ScramblerSeed if the new value differs from the one
// already configured. Operators with a hand-configured seed see no
// change unless the NSB-derived seed actually differs (rare in
// practice; the NSB values are stable for the lifetime of a system).
func (c *ControlChannel) installSeedFromNSB(nsb NetworkStatusBroadcast) {
	newSeed := pn44SeedFromNSB(nsb)
	c.mu.Lock()
	prev := c.scramblerSeed
	c.scramblerSeed = newSeed
	c.mu.Unlock()
	if prev != newSeed {
		c.log.Debug("p25/phase2 scrambler seed updated from NSB",
			"wacn", nsb.WACN, "sysid", nsb.SystemID, "cc", nsb.ColorCode,
			"seed", newSeed, "system", c.systemName)
	}
}

// LockState is the payload of cc.locked / cc.lost events emitted
// by the Phase 2 state machine.
type LockState struct {
	FrequencyHz uint32
}

// LockedFrequencyHz / LockedNAC make LockState satisfy
// trunking.LockedPayload so the cchunt supervisor's state machine
// recognises P25 Phase 2 lock events alongside the protocol-neutral
// P25 Phase 1 / DMR / NXDN / TETRA payloads. Phase 2's MAC PDU
// header doesn't carry a NAC equivalent (the NAC lives one layer
// up in the Phase 2 superframe), so LockedNAC returns 0; the
// supervisor uses it only as a cache key on retune, so 0 is
// harmless. Without these methods, the supervisor's type-assertion
// on cc.locked silently drops the event and /api/v1/scanner never
// surfaces state=locked.
func (s LockState) LockedFrequencyHz() uint32 { return s.FrequencyHz }
func (s LockState) LockedNAC() uint16         { return 0 }

// siteIdentity returns the camped site's RFSS / Site / NAC accumulated
// from the control channel's status broadcasts, for stamping onto grant
// / affiliation / registration events (issue #698). RFSS and Site stay
// zero until an RFSS Status Broadcast has been decoded; NAC stays zero
// until a Network Status Broadcast lands.
func (c *ControlChannel) siteIdentity() (rfss, site uint8, nac uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.siteRFSS, c.siteSite, c.nac
}

// siteUpdateHeartbeat bounds how long a steady Phase 2 site can go without
// re-publishing a KindSiteUpdate, so the sites table's LastSeen stays fresh
// while the per-broadcast flood is suppressed. Matches the Phase 1 value.
const siteUpdateHeartbeat = 15 * time.Second

// sitePublishState edge-triggers KindSiteUpdate on a fingerprint of the site's
// material identity plus the tuned frequency (Phase 2 carries no topology).
type sitePublishState struct {
	fp          uint64
	freqHz      uint32
	publishedAt time.Time
	have        bool
}

func (s *sitePublishState) shouldPublish(fp uint64, freqHz uint32, now time.Time) bool {
	if !s.have || fp != s.fp || freqHz != s.freqHz {
		return true
	}
	return now.Sub(s.publishedAt) >= siteUpdateHeartbeat
}

func (s *sitePublishState) mark(fp uint64, freqHz uint32, now time.Time) {
	s.fp = fp
	s.freqHz = freqHz
	s.publishedAt = now
	s.have = true
}

// sitePublishFingerprint packs the Phase 2 site identity scalars into a single
// comparison key. RFSS/Site are 8-bit, System ID 16-bit, WACN 20-bit — all fit
// with room to spare in 64 bits.
func sitePublishFingerprint(rfss, site uint8, wacn uint32, sysid uint16) uint64 {
	return uint64(rfss) |
		uint64(site)<<8 |
		uint64(sysid)<<16 |
		uint64(wacn)<<32
}

// publishSiteUpdate emits a KindSiteUpdate naming the site this Phase 2
// control channel is camped on, joining the decoded RFSS/Site identity
// to the tuned frequency. The SiteTracker accumulates these into GET
// /api/v1/sites (issue #698), so Phase 2 (TDMA) control channels now
// surface their sites the same way Phase 1 does. Skipped until the site
// has actually been identified.
func (c *ControlChannel) publishSiteUpdate() {
	if c.bus == nil {
		return
	}
	now := c.now()
	c.mu.Lock()
	rfss, site, wacn, sysid, nac := c.siteRFSS, c.siteSite, c.netWACN, c.netSysID, c.nac
	// Publish once any identity scalar is known. WACN/System ID come only
	// from the NSB and RFSS/Site only from the RFSS Status Broadcast, so an
	// NSB-only or RFSS-only site must still surface (mirrors Phase 1's gate).
	if rfss == 0 && site == 0 && wacn == 0 && sysid == 0 {
		c.mu.Unlock()
		return
	}
	// Edge-trigger like Phase 1: the payload carries no topology, so the
	// content fingerprint is just the identity + tuned frequency. A heartbeat
	// keeps the sites table's LastSeen fresh on a steady site.
	fp := sitePublishFingerprint(rfss, site, wacn, sysid)
	publish := c.lastSitePublish.shouldPublish(fp, c.freqHz, now)
	if publish {
		c.lastSitePublish.mark(fp, c.freqHz, now)
	}
	c.mu.Unlock()
	if !publish {
		return
	}
	c.bus.Publish(events.Event{
		Kind: events.KindSiteUpdate,
		Payload: trunking.SiteUpdate{
			System:           c.systemName,
			RFSSID:           rfss,
			SiteID:           site,
			ControlChannelHz: c.freqHz,
			WACN:             wacn,
			SystemID:         sysid,
			NAC:              nac,
			At:               now,
		},
	})
}

// grantCarriesServiceOptions reports whether the MAC message with opcode op
// hands publishGrant a real SVC_OPTIONS octet. The group grant (0x40 / 0xC0)
// and the explicit and multiple grant updates (0xC3, 0x05, 0x25) carry one;
// the implicit grant update (0x42) does not, and Ingest passes the
// unit-to-unit grants without theirs.
func grantCarriesServiceOptions(op Opcode) bool {
	switch op {
	case OpGroupVoiceChannelGrant, OpGroupVoiceChannelGrantExplicit,
		OpGroupVoiceChannelGrantUpdateExplicit,
		OpGroupVoiceChannelGrantUpdateMultiple,
		OpGroupVoiceChannelGrantUpdateMultipleExplicit:
		return true
	}
	return false
}

func (c *ControlChannel) publishGrant(g GroupVoiceChannelGrant, op Opcode, groupID uint32) {
	if c.bus == nil {
		return
	}
	// Resolve the grant's channel through the band plan. Resolution is
	// best-effort: a grant that arrives before the site's first
	// IdentifierUpdate is still published (with FrequencyHz left 0, as
	// before band-plan support landed) so the event surface is
	// unchanged; the engine drops a zero-frequency grant on its own.
	freq := c.resolveFreq(g.ChannelID, g.ChannelNumber)
	c.mu.Lock()
	ts := c.bandPlan.Timeslot(g.ChannelID, g.ChannelNumber)
	c.mu.Unlock()
	// Decode the SVC_OPTIONS byte for the emergency + protected
	// (encryption) indicators. A grant does not say which algorithm or key
	// a protected call uses: those ride the traffic channel (MAC_PTT and
	// the voice bursts' ESS), where the voice chain reads them.
	so := ServiceOptions(g.ServiceOptions)
	// Snapshot the descramble seed and the receiver options so the voice
	// composer / sigfollow can decode the MAC signalling that interleaves
	// with voice on the traffic channel — that path is how talker-alias
	// fragments reach the receiver on Phase 2 systems that do not emit
	// them on the CC (see internal/voice/composer/p25p2_voice.go).
	c.mu.Lock()
	dec := trunking.P25Phase2Decode{
		Seed:         c.scramblerSeed,
		SoftDecision: c.softDecision,
		Equalizer:    c.equalizer,
		DCBlock:      c.dcBlock,
	}
	c.mu.Unlock()
	rfss, site, nac := c.siteIdentity()
	c.bus.Publish(events.Event{
		Kind: events.KindGrant,
		Payload: trunking.Grant{
			System:      c.systemName,
			Protocol:    "p25-phase2",
			GroupID:     groupID,
			SourceID:    g.SourceID,
			FrequencyHz: freq,
			ChannelID:   g.ChannelID,
			ChannelNum:  g.ChannelNumber,
			Timeslot:    ts,
			RFSSID:      rfss,
			SiteID:      site,
			NAC:         nac,
			Encrypted:   so.Encrypted(),
			Emergency:   so.Emergency(),
			Priority:    so.Priority(),
			// The implicit grant update (0x42) and the unit-to-unit grants
			// reach here with no service options; a zero there says nothing
			// about the call (issue #1475).
			ServiceOptionsKnown: grantCarriesServiceOptions(op),
			P25Phase2Decode:     dec,
			At:                  c.now(),
		},
	})
	args := []any{
		"system", c.systemName,
		"opcode", op, "tg", groupID,
		"src", g.SourceID,
		"channel_id", g.ChannelID, "channel_num", g.ChannelNumber,
		"freq_hz", freq, "ts", ts, "enc", so.Encrypted(), "emer", so.Emergency(),
	}
	c.log.Debug("p25/phase2 grant", args...)
}

// publishPatch publishes an events.KindPatch for a vendor patch /
// dynamic-regroup MAC PDU so the engine can attribute later grants on
// the super-group to its member talkgroups. add=false cancels a patch.
func (c *ControlChannel) publishPatch(superGroup uint32, members []uint32, vendor string, add bool) {
	if c.bus == nil {
		return
	}
	c.bus.Publish(events.Event{
		Kind: events.KindPatch,
		Payload: trunking.Patch{
			System:     c.systemName,
			Protocol:   "p25-phase2",
			SuperGroup: superGroup,
			Members:    members,
			Vendor:     vendor,
			Add:        add,
			At:         c.now(),
		},
	})
	c.log.Debug("p25/phase2 patch",
		"system", c.systemName, "vendor", vendor,
		"super", superGroup, "members", members, "add", add)
}

// publishAffiliation publishes an events.KindAffiliation for a Group
// Affiliation Response MAC PDU — the Phase 2 counterpart of the Phase 1
// control channel's opcode-0x28 handling.
func (c *ControlChannel) publishAffiliation(g GroupAffiliationResponse) {
	if c.bus == nil {
		return
	}
	rfss, site, nac := c.siteIdentity()
	c.bus.Publish(events.Event{
		Kind: events.KindAffiliation,
		Payload: trunking.Affiliation{
			System:            c.systemName,
			Protocol:          "p25-phase2",
			SourceID:          g.TargetID,
			GroupID:           uint32(g.GroupAddress),
			AnnouncementGroup: uint32(g.AnnouncementGroup),
			Response:          trunking.AffiliationResponse(g.Response),
			RFSSID:            rfss,
			SiteID:            site,
			NAC:               nac,
			At:                c.now(),
		},
	})
}

// publishUnitRegistration publishes an events.KindUnitRegistration for a
// Unit Registration Response MAC PDU.
func (c *ControlChannel) publishUnitRegistration(u UnitRegistrationResponse) {
	if c.bus == nil {
		return
	}
	rfss, site, nac := c.siteIdentity()
	c.bus.Publish(events.Event{
		Kind: events.KindUnitRegistration,
		Payload: trunking.UnitRegistration{
			System:   c.systemName,
			Protocol: "p25-phase2",
			SourceID: u.SourceID,
			WACN:     u.WACN,
			SystemID: u.SystemID,
			Response: trunking.RegistrationResponse(u.Response),
			RFSSID:   rfss,
			SiteID:   site,
			NAC:      nac,
			At:       c.now(),
		},
	})
}

// resolveFreq looks the (channelID, channelNumber) pair up in the band
// plan, returning 0 (and logging) when no IdentifierUpdate has defined
// the channel's slot yet.
func (c *ControlChannel) resolveFreq(channelID uint8, channelNumber uint16) uint32 {
	c.mu.Lock()
	f, err := c.bandPlan.Frequency(channelID, channelNumber)
	c.mu.Unlock()
	if err != nil {
		c.log.Debug("p25/phase2 grant before identifier update",
			"id", channelID, "num", channelNumber, "err", err)
		return 0
	}
	return f
}

// MarkLost publishes cc.lost and resets the locked flag. The
// engine's hunter calls this when no MAC PDU has arrived for the
// configured timeout.
func (c *ControlChannel) MarkLost() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.locked {
		return
	}
	c.locked = false
	c.bus.Publish(events.Event{Kind: events.KindCCLost, Payload: LockState{FrequencyHz: c.freqHz}})
}
