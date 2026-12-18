// Package trunking holds the cross-protocol orchestration: System
// definitions, control-channel hunting, talkgroup priority, voice grant
// following, and (later) multi-site neighbor tracking.
package trunking

import (
	"errors"
	"fmt"
	"strings"
)

// Protocol is the trunking protocol family in use on a System.
type Protocol uint8

const (
	ProtocolUnknown   Protocol = iota
	ProtocolP25                // P25 Phase 1 (config "p25" — Phase 2 uses ProtocolP25Phase2)
	ProtocolDMR                // DMR Tier II / III
	ProtocolNXDN               // NXDN
	ProtocolDPMR               // dPMR Mode 3 (digital PMR446 trunking)
	ProtocolEDACS              // EDACS / GE-Marc
	ProtocolMotorola           // Motorola Type II / SmartZone
	ProtocolLTR                // Logic Trunked Radio (LTR / LTR-Net)
	ProtocolMPT1327            // MPT 1327 (UK / Commonwealth utility trunking)
	ProtocolP25Phase2          // P25 Phase 2 (H-DQPSK TDMA, config "p25-phase2")
	ProtocolTETRA              // TETRA TMO (π/4-DQPSK, ETSI EN 300 392-2)
	ProtocolYSF                // System Fusion (C4FM, amateur trunked variant — config "ysf")
	ProtocolDStar              // D-STAR (GMSK 4800 bps, amateur — header-only repeater protocol; config "dstar")
	ProtocolDMRTier2           // DMR Tier II conventional (per-repeater; config "dmr-tier2")
	ProtocolDMRTier1           // DMR Tier I direct-mode (license-free simplex; config "dmr-tier1")
	ProtocolTETRADMO           // TETRA DMO / Direct Mode Operation (ETSI EN 300 396; config "tetra-dmo")
)

func (p Protocol) String() string {
	switch p {
	case ProtocolP25:
		return "p25"
	case ProtocolDMR:
		return "dmr"
	case ProtocolNXDN:
		return "nxdn"
	case ProtocolDPMR:
		return "dpmr"
	case ProtocolEDACS:
		return "edacs"
	case ProtocolMotorola:
		return "motorola"
	case ProtocolLTR:
		return "ltr"
	case ProtocolMPT1327:
		return "mpt1327"
	case ProtocolP25Phase2:
		return "p25-phase2"
	case ProtocolTETRA:
		return "tetra"
	case ProtocolYSF:
		return "ysf"
	case ProtocolDStar:
		return "dstar"
	case ProtocolDMRTier2:
		return "dmr-tier2"
	case ProtocolDMRTier1:
		return "dmr-tier1"
	case ProtocolTETRADMO:
		return "tetra-dmo"
	default:
		return "unknown"
	}
}

// CampsWhenIdle reports whether this protocol runs on a fixed channel
// that legitimately sits silent between transmissions, with no
// continuous control channel to acquire — conventional DMR (Tier II /
// IPSC), DMR Tier I direct mode, and TETRA DMO. For these, a
// control-channel hunt round that ends without a lock means the channel
// is simply idle, not that acquisition failed; the cchunt supervisor
// camps on the frequency and waits for traffic rather than emitting a
// hunt-failure warning and backing off. Issue #1036.
func (p Protocol) CampsWhenIdle() bool {
	switch p {
	case ProtocolDMRTier2, ProtocolDMRTier1, ProtocolTETRADMO:
		return true
	default:
		return false
	}
}

// ParseProtocol maps a string ("p25", "dmr", "nxdn", "dpmr",
// "edacs", "motorola", "ltr", "mpt1327", "p25-phase2", "tetra") to
// a Protocol value.
func ParseProtocol(s string) (Protocol, error) {
	switch strings.ToLower(s) {
	case "p25":
		return ProtocolP25, nil
	case "dmr":
		return ProtocolDMR, nil
	case "nxdn":
		return ProtocolNXDN, nil
	case "dpmr":
		return ProtocolDPMR, nil
	case "edacs":
		return ProtocolEDACS, nil
	case "motorola":
		return ProtocolMotorola, nil
	case "ltr":
		return ProtocolLTR, nil
	case "mpt1327":
		return ProtocolMPT1327, nil
	case "p25-phase2", "p25_phase2", "p25p2":
		return ProtocolP25Phase2, nil
	case "tetra":
		return ProtocolTETRA, nil
	case "ysf":
		return ProtocolYSF, nil
	case "dstar", "d-star", "d_star":
		return ProtocolDStar, nil
	case "dmr-tier2", "dmr_tier2", "dmr-t2", "dmrtier2":
		return ProtocolDMRTier2, nil
	case "dmr-tier1", "dmr_tier1", "dmr-t1", "dmrtier1":
		return ProtocolDMRTier1, nil
	case "tetra-dmo", "tetra_dmo", "tetradmo", "dmo":
		return ProtocolTETRADMO, nil
	default:
		return ProtocolUnknown, fmt.Errorf("trunking: unknown protocol %q "+
			"(want p25|p25-phase2|dmr|dmr-tier2|dmr-tier1|nxdn|dpmr|edacs|motorola|ltr|mpt1327|tetra|tetra-dmo|ysf|dstar)", s)
	}
}

// P25BandPlanEntry is one operator-supplied IDEN_UP slot seed for the
// P25 Phase 1 receiver — mirrors the on-air phase1.IdentifierUpdate
// fields without the trunking package having to import phase1. The
// pipeline factory translates each entry into the receiver's runtime
// shape and calls BandPlan.Apply before the decoder runs.
type P25BandPlanEntry struct {
	ChannelID   uint8  // 0..15; matches the 4-bit IDEN_UP slot index
	BaseHz      uint64 // downlink base frequency for channel 0, Hz
	SpacingHz   uint32 // channel-to-channel step, Hz
	TxOffsetHz  int64  // signed uplink offset (uplink = downlink + offset), Hz
	BandwidthHz uint32 // informational; not consulted by BandPlan.Frequency
	// SlotsPerCarrier marks a TDMA channel ID (2 or 4 logical channels per
	// carrier; 0/1 = FDMA). Issue #1273.
	SlotsPerCarrier uint8
}

// MotorolaCustomBandPlan supplies the base frequency, spacing and
// base-channel offset for a VHF/UHF (OBT) SmartNet / SmartZone system —
// systems whose channel-number → frequency mapping is not one of the fixed
// 800/900 MHz formulas. A channel number ch resolves to
// BaseHz + SpacingHz × (ch − Offset), valid for Offset ≤ ch ≤ the channel at
// HighHz. The trunking package keeps its own shape (rather than importing
// internal/radio/motorola) the same way DMRBandPlan mirrors tier3's resolver;
// the ccdecoder connector builds motorola.NewCustomBandPlan from it. Populated
// only when MotorolaBandPlan selects the custom plan (enforced by config
// validation).
type MotorolaCustomBandPlan struct {
	BaseHz    uint32
	HighHz    uint32
	SpacingHz uint32
	Offset    uint16
}

// DMRBandPlan maps the 12-bit Logical (Physical) Channel Number (LCN)
// carried in a DMR Tier III voice-grant CSBK to its downlink
// frequency. T3 grants
// reference a channel by LCN, never an absolute frequency, so the
// decoder cannot follow a voice call without this plan — see
// internal/radio/dmr/tier3 (Resolver / tier3.ResolverFromPlan). The
// trunking package keeps its own LCN→Hz shape (rather than importing
// tier3) the same way P25BandPlanEntry mirrors phase1.IdentifierUpdate.
// Exactly one of Linear or Table is populated (enforced by config
// validation).
type DMRBandPlan struct {
	Linear *DMRLinearBandPlan      // regular base+spacing grid
	Table  []DMRBandPlanTableEntry // irregular hand-coded LCN→Hz map
}

// DMRLinearBandPlan lays channels out on a regular grid:
// freq = BaseHz + (LCN - Offset) × SpacingHz. Offset lets sites that
// number LCNs from 1 (the common case) pin BaseHz to the channel-1
// downlink — set Offset=1 there.
type DMRLinearBandPlan struct {
	BaseHz    uint32
	SpacingHz uint32
	Offset    int8
}

// DMRBandPlanTableEntry is one explicit LCN→downlink-frequency mapping
// for sites whose channels don't fall on a regular grid.
type DMRBandPlanTableEntry struct {
	LCN    uint16
	FreqHz uint32
}

// NXDNBandPlan maps the traffic-channel number carried in an NXDN
// VCALL_ASSGN message to its downlink frequency. Like DMR Tier III,
// NXDN voice grants reference a channel by number rather than an
// absolute frequency, so the decoder cannot follow a voice call
// without this plan — see internal/radio/nxdn (Resolver /
// nxdn.ResolverFromPlan). The shape mirrors DMRBandPlan (the trunking
// package keeps its own channel→Hz type rather than importing the
// radio package). Exactly one of Linear or Table is populated
// (enforced by config validation).
type NXDNBandPlan struct {
	Linear *NXDNLinearBandPlan      // regular base+spacing grid
	Table  []NXDNBandPlanTableEntry // irregular hand-coded channel→Hz map
}

// NXDNLinearBandPlan lays channels out on a regular grid:
// freq = BaseHz + (Channel - Offset) × SpacingHz. Offset lets sites
// that number channels from 1 pin BaseHz to the channel-1 downlink —
// set Offset=1 there.
type NXDNLinearBandPlan struct {
	BaseHz    uint32
	SpacingHz uint32
	Offset    int8
}

// NXDNBandPlanTableEntry is one explicit channel→downlink-frequency
// mapping for sites whose channels don't fall on a regular grid.
type NXDNBandPlanTableEntry struct {
	Channel uint16
	FreqHz  uint32
}

// ConfiguredSite is an operator-supplied name for a P25 site, keyed by
// its RFSS and Site IDs. It carries no decoding role — GET /api/v1/sites
// merges the Name onto the matching discovered site (issue #698).
type ConfiguredSite struct {
	RFSS uint8
	Site uint8
	Name string
	// Latitude / Longitude are the site's optional position (decimal degrees).
	// Both zero means "no position". Merged into GET /api/v1/sites so the web
	// console can plot the site on a map.
	Latitude  float64
	Longitude float64
}

// System describes one trunked radio system the engine should track.
type System struct {
	Name            string
	Protocol        Protocol
	ControlChannels []uint32 // candidate CC frequencies in Hz
	WACN            uint32   // 20-bit Wide-Area Communication Network ID (P25)
	SystemID        uint16   // 12-bit system identifier (P25 SYSID)
	RFSS            uint8    // RF SubSystem ID (P25)
	Site            uint8    // Site ID

	// Sites is the operator's optional catalogue of human-readable site
	// names, keyed by (RFSS, Site), surfaced through GET /api/v1/sites
	// so a discovered P25 site can carry a name instead of an opaque
	// ID (issue #698). The decoder does not consult these — they are
	// pure presentation metadata merged into the sites listing.
	Sites []ConfiguredSite

	// TETRAColourCode is the low 30 bits of the extended colour code
	// the TETRA scrambler uses to seed its LFSR per ETSI EN 300 392-2
	// §8.2.5 ("ec" in the spec). The ccdecoder connector forwards this
	// into tetra.ControlChannel.SetColourCode under ChannelCodingOn.
	// Zero is valid only for BSCH (§8.2.5.2). For all other channel
	// types the colour code is the per-cell secret the descrambler
	// needs to recover the type-3 stream — leaving it at zero with
	// channel coding on produces garbage. Bits 30..31 are silently
	// ignored downstream.
	TETRAColourCode uint32
	// TETRAMCC / TETRAMNC are the network's Mobile Country Code (10-bit)
	// and Mobile Network Code (14-bit) — the MNI half of the 30-bit
	// extended colour code (ExtendedColourCode(MCC, MNC, colour)). They
	// exist for TETRA DMO (Direct Mode): the DSB SCH/S is always colour-0
	// scrambled and does not carry the network MNI on air, but the TCH/S
	// voice traffic is scrambled with the FULL extended code, so on a
	// network with a non-zero MNI the traffic seed is
	// ExtendedColourCode(MCC, MNC, colour) and a colour-only search never
	// reaches it (#1003 follow-up: the reporter's Motorola MTP8500Ex runs
	// MCC 250 / MNC 1). Set these to the network's MNI so the DMO colour
	// recovery folds it into every candidate and the descramble works;
	// the colour code itself is still auto-recovered (or set explicitly via
	// TETRAColourCode as a full packed override). Zero (the default) means
	// a radio-to-radio DMO with MNI 0. Ignored outside TETRA DMO.
	TETRAMCC uint16
	TETRAMNC uint16
	// TETRAChannel selects which TETRA logical channel lives in each
	// burst window under ChannelCodingOn. Recognised values:
	// "sch/hd" | "sch/f" | "sch/hu" | "bsch" | "aach" (case-insensitive,
	// "/" optional). Empty defaults to "sch/hd" — the most common
	// signaling carrier for cc.locked / Grant events. Forwarded into
	// tetra.ControlChannel.SetExpectedChannel by the ccdecoder
	// connector after parsing via tetra.ParseChannelType.
	TETRAChannel string
	// TETRAChannelCoding gates the full ETSI EN 300 392-2 §8.3.1
	// channel-coding chain (descramble + deinterleave + depuncture +
	// Viterbi + CRC-16 verify + tail strip). Recognised values
	// (case-insensitive): "" / "on" / "true" / "1" → ChannelCodingOn
	// (the new default; required for live on-air captures); "off" /
	// "false" / "0" → ChannelCodingOff (legacy raw-dibit path, opt-out
	// for operators feeding pre-stripped DSD-FME / OP25 fixtures).
	// Forwarded into tetra.ControlChannel.SetChannelCoding by the
	// ccdecoder connector after parsing via tetra.ParseChannelCoding.
	TETRAChannelCoding string
	// TETRAStatusIntervalSecs sets the emission cadence (seconds) of the
	// throttled "tetra: decode status" debug line — and thus the window
	// its per-interval counters accumulate over. 0/unset ⇒ 5 s default.
	// Consumed by newTETRAPipeline. Ignored for non-TETRA protocols.
	TETRAStatusIntervalSecs float64

	// LTRFCSMode enables CRC-7 FCS verification on the LTR Status
	// Ingest path (per DSheirer/sdrtrunk's CRCLTR.java layout).
	// Recognised values (case-insensitive): "" / "on" / "true" / "1" →
	// FCSOn (the new default; drop Status words whose 7-bit FCS
	// trailer doesn't match the CRC over the 24-bit message vector);
	// "off" / "false" / "0" → FCSOff (no verification — opt-out for
	// pre-stripped fixtures). Forwarded into
	// ltr.ControlChannel.SetFCSMode by the ccdecoder connector after
	// parsing via ltr.ParseFCSMode.
	LTRFCSMode string
	// LTRManchesterMode controls Manchester decoding of the LTR
	// sub-audible bit stream. Recognised values (case-insensitive):
	// "" / "on" / "soft" → ManchesterSoft (the new default —
	// majority-decode each pair; matches the dominant on-air
	// encoding for sub-audible LTR signaling); "strict" —
	// require a mid-bit transition per pair, drop transition-less
	// pairs; "off" / "nrz" → ManchesterOff (raw NRZ — opt-out for
	// synthesized NRZ fixtures). Forwarded into
	// ltr.ControlChannel.SetManchesterMode by the ccdecoder
	// connector after parsing via ltr.ParseManchesterMode.
	LTRManchesterMode string

	// P25BandPlan seeds the Phase 1 receiver's BandPlan with operator-
	// supplied IdentifierUpdate entries before the decoder runs.
	// Useful for sites that don't broadcast an IDEN_UP TSBK for every
	// channel ID their grants reference (issue #345 — Mt Anakie
	// broadcasts grants on id=10 but never the matching IDEN_UP, so
	// the receiver has nothing to resolve the frequency against).
	// Over-the-air IDEN_UPs naturally override these via the same
	// BandPlan.Apply path; entries here are the floor, not the ceiling.
	// Ignored for non-P25-Phase-1 protocols.
	P25BandPlan []P25BandPlanEntry

	// DMRBandPlan resolves the LCN in DMR Tier III voice grants to a
	// downlink frequency. Required for T3 voice — without it every
	// grant is dropped with decode.error stage=no-bandplan. Ignored
	// for non-DMR-Tier-III protocols.
	DMRBandPlan *DMRBandPlan

	// NXDNBandPlan resolves the traffic-channel number in NXDN
	// VCALL_ASSGN grants to a downlink frequency. Required for NXDN
	// voice follow — without it a granted call has no frequency to
	// tune and the grant is dropped. Ignored for non-NXDN protocols.
	NXDNBandPlan *NXDNBandPlan

	// DMRInterleavedVoice opts the system into the experimental 2-slot
	// interleaved voice decoder (mirrors config.System.DMRInterleavedVoice).
	// When true the DMR Tier III control channel tags its voice grants
	// so the composer decodes each timeslot from the carrier's
	// interleaved burst stream and routes it to the call by embedded-LC
	// talkgroup. Default false keeps the single-slot decoder. Pending a
	// real-capture cross-check of the on-air constants — see
	// docs/status.md. Ignored for non-DMR protocols.
	DMRInterleavedVoice bool

	// DMRColorCode pins a conventional DMR (Tier II / Tier I) system to a
	// single colour code (mirrors config.SystemConfig.DMRColorCode). When
	// non-nil, the wideband engine passes it to each repeater's Tier II state
	// machine as a hard filter: bursts on any other colour code are dropped
	// before grant / lock / decode-error. nil accepts every colour code (the
	// historical default). Ignored for non-conventional-DMR protocols.
	DMRColorCode *uint8

	// P25Phase1DemodMode selects the symbol-recovery path for the
	// P25 Phase 1 receiver. Recognised values (case-insensitive):
	// "" / "c4fm" / "fm" → DemodC4FM (the default — FM
	// discriminator + 4-level slicer; matches every previously
	// shipping config and works on conventional non-simulcast P25
	// transmitters); "cqpsk" / "lsm" / "linear" → DemodCQPSK (the
	// linear / LSM path — complex RRC + Gardner + differential
	// QPSK; for P25 systems that transmit Linear Simulcast
	// Modulation, a linear/CQPSK waveform, rather than C4FM — not
	// implied by a system being simulcast, see issues #275/#935 and
	// TIA-102.BAAA). Forwarded
	// into p25phase1rx.Options.DemodMode by the ccdecoder connector
	// after parsing via p25phase1rx.ParseDemodMode.
	P25Phase1DemodMode string
	// P25Phase1SoftDecision enables the soft-decision TSBK path on the
	// P25 Phase 1 C4FM control-channel receiver: per-bit LLRs from the
	// 4-level soft symbols feed a true per-bit soft Viterbi on the TSBK
	// trellis (CRC still corroborates). Recognised values (case-
	// insensitive): "" / "off" / "false" / "0" → hard trellis (the
	// default); "on" / "true" / "1" → soft. C4FM only. Parsed via
	// p25phase1rx.ParseSoftDecision by the ccdecoder connector.
	P25Phase1SoftDecision string
	// P25Phase1ChannelFilter switches the control-channel receiver's
	// channel-select filter: "" / "on" (default) or "off". Parsed via
	// p25phase1rx.ParseChannelFilter by the control-channel pipelines.
	P25Phase1ChannelFilter string
	// P25QuietNonControlDUID silences the per-frame "non-control DUID"
	// debug log line on this system's P25 Phase 1 control channel
	// (mirrors config.SystemConfig.P25QuietNonControlDUID). Log hygiene
	// only; decode behaviour is unchanged.
	P25QuietNonControlDUID bool

	// P25Phase2TrellisMode enables the 4-state ½-rate trellis FEC
	// decoder on the P25 Phase 2 MAC PDU window. Recognised values
	// (case-insensitive): "" / "on" / "true" / "1" → TrellisOn (the
	// new default — 146 channel dibits via the TIA-102.AABF trellis
	// decoder); "off" / "false" / "0" → TrellisOff (legacy 72-dibit
	// raw-MAC-PDU path, opt-out for pre-stripped fixtures). Forwarded
	// into p25phase2.ControlChannel.SetTrellisMode by the ccdecoder
	// connector after parsing via p25phase2.ParseTrellisMode.
	P25Phase2TrellisMode string
	// P25Phase2RSMode enables the outer Reed-Solomon RS(24, 16, 9)
	// verification layer on top of the trellis-decoded MAC PDU.
	// Recognised values (case-insensitive): "" / "off" / "false" /
	// "0" → RSOff (the default — no outer RS verification; matches
	// historical decoder behaviour); "on" / "true" / "1" → RSOn
	// (verify RS syndromes per TIA-102.BAAA-A §5.9; drop MAC PDUs
	// whose syndromes are non-zero before parsing). Forwarded into
	// p25phase2.ControlChannel.SetRSMode by the ccdecoder connector
	// after parsing via p25phase2.ParseRSMode.
	P25Phase2RSMode string
	// P25Phase2InterleaveMode enables the TIA-102.BBAC per-burst block
	// deinterleaver applied to the MAC-burst dibits before trellis
	// decoding. Recognised values (case-insensitive): "" / "off" /
	// "false" / "0" → InterleaveOff (the default); "on" / "true" / "1"
	// → InterleaveOn. Forwarded into p25phase2.ControlChannel.
	// SetInterleaveMode by the ccdecoder connector after parsing via
	// p25phase2.ParseInterleaveMode.
	P25Phase2InterleaveMode string
	// P25Phase2ScramblerMode enables the PN44 descrambler per
	// TIA-102.BBAC-1 §7.2.5 on the trellis-decoded MAC PDU bits.
	// Recognised values (case-insensitive): "" / "on" / "true" /
	// "1" → ScramblerOn (the default — live Phase 2 traffic is
	// always scrambled); "off" / "false" / "0" → ScramblerOff
	// (opt-out for unscrambled fixtures). The seed is (WACN,
	// SystemID, Color Code = NAC) per spec equation (5); the control
	// channel learns it from its clear LCCH's Network Status Broadcast
	// (issue #1364: it is not built from this struct's Site, which is
	// not the Color Code). Forwarded into
	// p25phase2.ControlChannel.SetScramblerMode by the ccdecoder connector.
	P25Phase2ScramblerMode string
	// P25Phase2SoftDecision enables the soft-decision demod path on the
	// P25 Phase 2 traffic-channel receiver (issue #915). Recognised
	// values (case-insensitive): "" / "off" / "false" / "0" → hard
	// slicer (the default, historical behaviour); "on" / "true" / "1" →
	// per-bit soft Viterbi on the MAC trellis (~1.5-2 dB coding gain on
	// weak signals). Parsed via p25phase2rx.ParseSoftDecision and
	// forwarded through the grant's P25Phase2Decode to the composer /
	// sigfollow receiver.
	P25Phase2SoftDecision string
	// P25Phase2Equalizer enables the blind CMA adaptive equalizer on the
	// P25 Phase 2 traffic-channel receiver (issue #915). Recognised values
	// (case-insensitive): "" / "off" / "false" / "0" → no equalization (the
	// default); "on" / "true" / "1" / "cma" → remove residual inter-symbol
	// interference on the symbol stream ahead of the differential decode.
	// Parsed via p25phase2rx.ParseEqualizer and forwarded through the grant's
	// P25Phase2Decode to the composer / sigfollow receiver.
	P25Phase2Equalizer string
	// P25Phase2DCBlock enables the DC-removal high-pass on the P25 Phase 2
	// traffic-channel receiver — the zero-IF LO-spur stage the P1 / TETRA
	// voice receivers run. Recognised values (case-insensitive): "" / "off"
	// / "false" / "0" → untouched (the default); "on" / "true" / "1" →
	// strip the static DC spur ahead of the demod. Parsed via
	// p25phase2rx.ParseDCBlock and forwarded through the grant's
	// P25Phase2Decode to the composer / sigfollow receiver.
	P25Phase2DCBlock string
	// P25Phase2ClockMode selects the symbol-timing-recovery strategy
	// for the P25 Phase 2 receiver. Recognised values (case-
	// insensitive): "" / "gardner" / "on" → ClockGardner (the new
	// default — non-data-aided Gardner loop; recommended for live
	// SDR captures); "naive" / "off" → ClockNaive (decimate every
	// sps-th sample; works on sample-aligned synthesized IQ).
	// Forwarded into p25phase2rx.Options.ClockMode by the ccdecoder
	// connector after parsing via p25phase2rx.ParseClockMode.
	P25Phase2ClockMode string
	// TETRAClockMode mirrors P25Phase2ClockMode for the TETRA
	// receiver. Same recognised values + parser semantics; the
	// underlying ClockMode enums in the two receivers share the
	// same name + values but are independent types.
	TETRAClockMode string
	// TETRATrafficLMS enables the midamble-trained SnapshotLMS equalizer
	// on the TETRA traffic-burst soft path. Recognised values (case-
	// insensitive): "" / "off" / "false" / "0" → off (the default); "on" /
	// "true" / "1" → on. Parsed via tetra.ParseTrafficLMS and forwarded
	// through the grant's TETRATrafficLMS to the voice composer.
	TETRATrafficLMS string
	// NXDNViterbiMode enables the K=5 ½-rate Viterbi FEC decoder
	// on the NXDN CAC region. Recognised values (case-insensitive):
	// "" / "spec" → ViterbiSpec (the new default — full NXDN-TS-1-A
	// §4.5.1.1 outbound CAC chain); "on" / "true" / "1" → ViterbiOn
	// (intermediate 92-dibit K=5 Viterbi path for older
	// MMDVMHost / DSDcc fixtures); "off" / "false" / "0" → ViterbiOff
	// (legacy 44-dibit raw-CAC path, opt-out for pre-stripped
	// fixtures). Forwarded into nxdn.ControlChannel.SetViterbiMode
	// by the ccdecoder connector after parsing via
	// nxdn.ParseViterbiMode.
	NXDNViterbiMode string
	// NXDNSoftDecision enables the soft-decision demod path on the NXDN
	// receiver (the p25_phase2_soft_decision lever ported for parity).
	// Recognised values (case-insensitive): "" / "off" / "false" / "0" →
	// hard slicer (the default); "on" / "true" / "1" → per-bit soft
	// Viterbi on the spec CAC decode. Parsed via nxdnrx.ParseSoftDecision
	// by the ccdecoder connector.
	NXDNSoftDecision string
	// NXDNAFC enables the post-clock coarse carrier-offset correction on
	// the NXDN receiver (the DMR issue #836 CoarseAFC, ported OPT-IN:
	// NXDN's unwhitened CAC runs make the plain tracker drift onto the
	// data mean — the issue #402 mode — so it cannot run always-on like
	// DMR/P25). Recognised values (case-insensitive): "" / "off" /
	// "false" / "0" → off (the default); "on" / "true" / "1" → on.
	// Parsed via nxdnrx.ParseAFC by the ccdecoder connector.
	NXDNAFC string
	// NXDNDeviationHz overrides the peak frequency deviation (Hz)
	// the NXDN receiver's slicer is calibrated against. Spec value
	// is 1800 Hz (matches the FM-discriminator output level so live
	// captures slice correctly out of the box). Operators with
	// on-air captures whose dibit distribution is bimodal (outer
	// ±3 dominate, inner ±1 underrepresented) can override here —
	// see samples/nxdn/README.md for the calibration recipe.
	// Forwarded into nxdnrx.Options.DeviationHz by the ccdecoder
	// connector; values <= 0 fall back to the spec default.
	NXDNDeviationHz float64
	// EDACSBCHMode enables the BCH(40, 28, 2) FEC layer on the
	// EDACS CCW. Recognised values (case-insensitive): "" / "on" /
	// "true" / "1" → BCHOn (the new default — 40-bit on-wire
	// BCH(40, 28, 2) decode + single/double-bit correction); "off" /
	// "false" / "0" → BCHOff (legacy pre-stripped 40-bit CCW path,
	// opt-out for pre-stripped fixtures). Forwarded into
	// edacs.ControlChannel.SetBCHMode by the ccdecoder connector
	// after parsing via edacs.ParseBCHMode.
	EDACSBCHMode string
	// MPT1327BCHMode enables the BCH(63, 38) FEC layer on the MPT
	// 1327 codeword. Recognised values (case-insensitive): "" /
	// "on" / "true" / "1" → BCHOn (the new default — 64-bit on-wire
	// BCH(63, 38) decode); "off" / "false" / "0" → BCHOff (legacy
	// 38-bit pre-stripped codeword path, opt-out for pre-stripped
	// fixtures). Forwarded into mpt1327.ControlChannel.SetBCHMode
	// by the ccdecoder connector after parsing via
	// mpt1327.ParseBCHMode.
	MPT1327BCHMode string
	// MPT1327CWSCTolerance sets the Hamming-distance threshold the
	// MPT 1327 Process adapter uses when matching the 16-bit
	// Codeword Synchronisation Code. Recognised values
	// (case-insensitive): "" → 2-bit tolerance (the new default,
	// matches commercial MPT 1327 receivers on noisy on-air
	// captures); "0" / "exact" / "off" → exact match (for
	// pre-stripped synthesized fixtures); a decimal integer in
	// [0, 15]. Forwarded into mpt1327.ControlChannel.SetCWSCTolerance
	// by the ccdecoder connector after parsing via
	// mpt1327.ParseCWSCTolerance.
	MPT1327CWSCTolerance string
	// MotorolaBCHMode is OBSOLETE and ignored: it gated a
	// BCH(64,16,11) layer the real SmartNet air interface never had
	// (issue #1143). Accepted so existing configs keep loading; the
	// ccdecoder connector logs that it is ignored. The real OSW FEC
	// (interleave + parity ECC + CRC-10) always runs.
	MotorolaBCHMode string
	// MotorolaBandPlan selects the SmartNet channel-number →
	// frequency table for Motorola Type II systems. Recognised
	// values (case-insensitive): "" / "800" / "800_standard" (the
	// default), "800_rebanded" / "800_reband", "800_splinter",
	// "900", and the custom VHF/UHF plan ("custom" / "obt" / "400" /
	// "400_custom" / "vhf" / "uhf"). Parsed via motorola.ParseBandPlan
	// (or, for the custom aliases, motorola.NewCustomBandPlan with
	// MotorolaCustomBandPlan) by the ccdecoder connector; unknown values
	// warn-log and fall back to the default.
	MotorolaBandPlan string
	// MotorolaCustomBandPlan carries the VHF/UHF (OBT) band-plan
	// parameters when MotorolaBandPlan selects the custom plan. nil
	// otherwise. See MotorolaCustomBandPlan.
	MotorolaCustomBandPlan *MotorolaCustomBandPlan
	// DStarFECMode selects how the D-STAR header is read (see
	// config.SystemConfig.DStarFECMode): "" / "on" → FECOn, the
	// on-air format and the default; "off" → FECOff, unencoded bits.
	// Forwarded into dstar.ControlChannel.SetFECMode by the
	// ccdecoder connector after parsing via dstar.ParseFECMode.
	DStarFECMode string
}

// Validate returns an error if the System lacks required fields.
func (s System) Validate() error {
	if s.Name == "" {
		return errors.New("trunking: system name is required")
	}
	if s.Protocol == ProtocolUnknown {
		return errors.New("trunking: protocol must be p25|p25-phase2|dmr|dmr-tier2|dmr-tier1|nxdn|dpmr|edacs|motorola|ltr|mpt1327|tetra|tetra-dmo|ysf|dstar")
	}
	if len(s.ControlChannels) == 0 {
		return errors.New("trunking: at least one control_channel frequency is required")
	}
	for i, f := range s.ControlChannels {
		if f < 25_000_000 || f > 1_300_000_000 {
			return fmt.Errorf("trunking: control_channels[%d]=%d Hz outside 25-1300 MHz", i, f)
		}
	}
	return nil
}

// HuntOrder returns the candidate frequency list with `lastKnown` (if non-zero
// and present in ControlChannels) moved to the front. This biases the hunter
// toward the most-recently-locked CC, falling back to the configured order.
func (s System) HuntOrder(lastKnown uint32) []uint32 {
	if lastKnown == 0 {
		out := make([]uint32, len(s.ControlChannels))
		copy(out, s.ControlChannels)
		return out
	}
	out := make([]uint32, 0, len(s.ControlChannels))
	out = append(out, lastKnown)
	for _, f := range s.ControlChannels {
		if f != lastKnown {
			out = append(out, f)
		}
	}
	// If lastKnown wasn't actually in the list, drop it.
	for _, f := range s.ControlChannels {
		if f == lastKnown {
			return out
		}
	}
	return out[1:]
}

// DMRVoiceCadenceDetected reports whether a DMR protocol's voice should be
// decoded with the cadence-detecting superframe decoder (the composer's
// "interleaved" decoder) rather than the back-to-back single-slot one. On
// air no DMR carrier lays a call's bursts back to back: a base station
// interleaves two timeslots (same-slot bursts 264 or 288 dibits apart) and a
// direct-mode / Tier I handheld transmits one burst per 60 ms frame (288
// dibits apart, the other slot silent) — the #836 reporter's simplex
// captures decode their embedded LC in 26 of 35 superframes at the 288
// cadence and in none at 132. The single-slot decoder remains for
// synthesised back-to-back fixtures and explicit config overrides.
func DMRVoiceCadenceDetected(p Protocol) bool {
	switch p {
	case ProtocolDMR, ProtocolDMRTier2, ProtocolDMRTier1:
		return true
	}
	return false
}
