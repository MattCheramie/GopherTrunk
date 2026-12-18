package siglab

import (
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dpmr"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dstar"
	"github.com/MattCheramie/GopherTrunk/internal/radio/edacs"
	"github.com/MattCheramie/GopherTrunk/internal/radio/motorola"
	"github.com/MattCheramie/GopherTrunk/internal/radio/nxdn"
	p25phase2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// ProtocolDetail is the protocol-specific deep dive for every protocol other
// than P25 Phase 1 (which keeps its richer P25P1Detail with soft eye +
// receiver state). It is computed from the buffered recovered-symbol stream:
// a symbol histogram, a sync-correlation landscape against the protocol's own
// sync word(s), and — where tractable — a per-stage FEC-decode tally. This is
// the symbol-domain analog of P25's FSW landscape + NID-BCH probe, the most
// valuable half of a deep dive, available without any receiver changes.
type ProtocolDetail struct {
	Protocol           string         `json:"protocol" yaml:"protocol"`
	SymbolsBuffered    int            `json:"symbols_buffered" yaml:"symbols_buffered"`
	SymbolCardinality  int            `json:"symbol_cardinality" yaml:"symbol_cardinality"`
	SymbolHistogram    []int64        `json:"symbol_histogram" yaml:"symbol_histogram"`
	SymbolHistogramPct []float64      `json:"symbol_histogram_pct" yaml:"symbol_histogram_pct"`
	Sync               *SyncLandscape `json:"sync,omitempty" yaml:"sync,omitempty"`
	FEC                []FECStat      `json:"fec,omitempty" yaml:"fec,omitempty"`
	Notes              string         `json:"notes,omitempty" yaml:"notes,omitempty"`
}

// FECStat tallies one FEC stage's outcomes across the frames found at clean
// sync hits — the direct analog of P25's NID trusted/marginal/uncorrectable.
type FECStat struct {
	Stage         string `json:"stage" yaml:"stage"`
	Frames        int    `json:"frames" yaml:"frames"`
	Clean         int    `json:"clean" yaml:"clean"`
	Corrected     int    `json:"corrected" yaml:"corrected"`
	Uncorrectable int    `json:"uncorrectable" yaml:"uncorrectable"`
	CRCPass       int    `json:"crc_pass,omitempty" yaml:"crc_pass,omitempty"`
	CRCFail       int    `json:"crc_fail,omitempty" yaml:"crc_fail,omitempty"`
}

// detailSpec describes how to build one protocol's ProtocolDetail: its symbol
// cardinality, sync-correlation tolerance, the sync variant(s) to correlate
// against, an optional FEC tally over the clean sync hits, and notes.
type detailSpec struct {
	cardinality int
	tolerance   int
	// framePeriod, when set, is the protocol's sync-to-sync distance in
	// symbols. Identify then credits a sync cadence only when the hits'
	// modal spacing is a multiple of it (see SyncLandscape.FramePeriod).
	framePeriod int
	syncFn      func() []SyncVariant
	fec         func(stream []uint8, land *SyncLandscape, sys trunking.System) []FECStat
	notes       string
}

// detailSpecs is the per-protocol deep-analysis registry. P25 Phase 1 is
// absent — it uses the dedicated deep path (P25P1Detail).
var detailSpecs = map[trunking.Protocol]detailSpec{
	trunking.ProtocolDMR: {
		cardinality: 4, tolerance: 4, syncFn: dmrSyncVariants, fec: dmrSlotTypeFEC,
	},
	trunking.ProtocolDMRTier2: {
		cardinality: 4, tolerance: 4, syncFn: dmrSyncVariants, fec: dmrSlotTypeFEC,
		notes: "DMR Tier II is voice-only; sync + slot-type only (no CSBK path).",
	},
	trunking.ProtocolDMRTier1: {
		cardinality: 4, tolerance: 4, syncFn: dmrSyncVariants, fec: dmrSlotTypeFEC,
		notes: "DMR Tier I direct-mode; sync + slot-type only (no CSBK path).",
	},
	trunking.ProtocolP25Phase2: {
		// The 20-dibit S-ISCH uses only two of the four dibits (±3π/4), so
		// any two-level signal the H-DQPSK slicer turns into two phase
		// steps a quadrant apart (2-FSK at ±1200 Hz steps ±72° a symbol)
		// matches it by chance at this tolerance: 14 to 41 hits a second
		// measured on random 2-FSK. A Phase 2 packet is 180 dibits and
		// every sync opens one, so real hits are whole packets apart; the
		// frame period is what tells them from chance.
		cardinality: 4, tolerance: 3, framePeriod: p25phase2.AirPacketDibits,
		syncFn: func() []SyncVariant {
			return []SyncVariant{
				{Name: "outbound", Pattern: p25phase2.OutboundSyncDibits()},
				{Name: "inbound", Pattern: p25phase2.InboundSyncDibits()},
			}
		},
		fec: p25p2FEC,
	},
	trunking.ProtocolNXDN: {
		cardinality: 4, tolerance: 1,
		syncFn: func() []SyncVariant {
			return []SyncVariant{
				// The real air FSW (0xCDF59); both directions share it, the
				// LICH says which.
				{Name: "fsw", Pattern: append([]uint8(nil), nxdn.AirFSW[:]...)},
			}
		},
		fec: nxdnFEC,
	},
	trunking.ProtocolDPMR: {
		cardinality: 4, tolerance: 4,
		syncFn: func() []SyncVariant {
			return []SyncVariant{
				// The air format's 48-bit sync words (ETSI TS 102 658
				// clause 6.1): FS1 opens every Mode 3 beacon message and
				// every traffic header, FS4 a packet-data header. FS2 and
				// FS3 are only 12 symbols; at this tolerance they match
				// any 4FSK data (a DMR carrier's leakage scored as dPMR on
				// the wideband survey), so they are not correlated.
				{Name: "fs1", Pattern: dpmr.AirFS1Dibits()},
				{Name: "fs4", Pattern: dpmr.AirFS4Dibits()},
			}
		},
		fec:   dpmrFEC,
		notes: "FS1 hits are decoded as a Mode 3 beacon frameset: the message field (CRC8) and the SYScast block (CRC7 per field).",
	},
	trunking.ProtocolYSF: {
		cardinality: 4, tolerance: 3,
		syncFn: func() []SyncVariant { return oneVariant("fsw", append([]uint8(nil), ysf.FSWPattern...)) },
		notes:  "FICH decode is not yet integrated in the YSF decoder (FICH-region symbol mapping undefined); sync landscape + histogram only.",
	},
	trunking.ProtocolTETRA: {
		// Training sequences are short (11–19 dibits), so the tolerance
		// is tight to avoid chance correlations; the winner reports its
		// own length via SyncLandscape.SyncLen.
		cardinality: 4, tolerance: 2,
		syncFn: func() []SyncVariant {
			return []SyncVariant{
				{Name: "nts1", Pattern: tetra.NormalSyncDibits()},
				{Name: "nts2", Pattern: tetra.NormalSyncDibits2()},
				{Name: "extended", Pattern: tetra.ExtendedSyncDibits()},
				{Name: "sync", Pattern: tetra.SyncTrainingDibits()},
			}
		},
		fec: tetraFEC,
	},
	trunking.ProtocolEDACS: {
		cardinality: 2, tolerance: 3,
		syncFn: func() []SyncVariant { return oneVariant("outbound", edacs.OutboundSyncBits()) },
		fec:    edacsBCHFEC,
	},
	trunking.ProtocolMotorola: {
		// The SmartNet sync is only 8 bits, so exact matching is the
		// only sane correlation (real decode additionally requires the
		// next frame's sync 76 bits later; the landscape view can't
		// express that bracket, so expect false hits in the histogram).
		// Random 2-FSK matches the 8-bit sync about once per 256 bits,
		// so the frame period is what tells real frames from chance
		// (#1261: chance hits 10 bits apart scored 0.29 on random data).
		cardinality: 2, tolerance: 0, framePeriod: 84,
		syncFn: func() []SyncVariant { return oneVariant("outbound", motorola.OutboundSyncBits()) },
		fec:    motorolaOSWFEC,
	},
	trunking.ProtocolDStar: {
		cardinality: 2, tolerance: 2,
		syncFn: func() []SyncVariant { return oneVariant("framesync", dstar.FrameSyncBitsSlice()) },
		fec:    dstarCRCFEC,
	},
	trunking.ProtocolMPT1327: {
		cardinality: 2, tolerance: 2,
		syncFn: func() []SyncVariant { return oneVariant("cwsc", mptCWSCBits()) },
		notes:  "MPT codewords run back-to-back; a CWSC need not precede each.",
	},
	trunking.ProtocolLTR: {
		cardinality: 2, tolerance: 0,
		notes: "LTR has no frame-sync word; alignment is Sync-bit based — histogram only.",
	},
}

// hasDetailSpec reports whether a symbol-domain detail builder is registered.
func hasDetailSpec(p trunking.Protocol) bool {
	_, ok := detailSpecs[p]
	return ok
}

// buildProtocolDetail computes the ProtocolDetail for p from the buffered
// symbol stream. Returns nil when no spec is registered or the stream is empty.
func buildProtocolDetail(p trunking.Protocol, symbols []uint8, isBits bool, sys trunking.System) any {
	spec, ok := detailSpecs[p]
	if !ok || len(symbols) == 0 {
		return nil
	}
	card := spec.cardinality
	d := &ProtocolDetail{
		Protocol:          p.String(),
		SymbolsBuffered:   len(symbols),
		SymbolCardinality: card,
		SymbolHistogram:   make([]int64, card),
		Notes:             spec.notes,
	}
	mask := uint8(card - 1)
	for _, s := range symbols {
		d.SymbolHistogram[s&mask]++
	}
	d.SymbolHistogramPct = make([]float64, card)
	for i, n := range d.SymbolHistogram {
		d.SymbolHistogramPct[i] = 100 * float64(n) / float64(len(symbols))
	}

	if spec.syncFn != nil {
		d.Sync = computeSyncLandscape(symbols, spec.syncFn(), card, spec.tolerance)
		if d.Sync != nil {
			d.Sync.FramePeriod = spec.framePeriod
		}
		if d.Sync != nil && spec.fec != nil {
			d.FEC = spec.fec(symbols, d.Sync, sys)
		}
	}
	return d
}

// dmrSyncVariants converts the 9 ETSI DMR sync words to landscape variants.
func dmrSyncVariants() []SyncVariant {
	out := make([]SyncVariant, 0, len(dmr.AllSyncs))
	for _, s := range dmr.AllSyncs {
		d := s.Dibits
		out = append(out, SyncVariant{Name: s.Name, Pattern: append([]uint8(nil), d[:]...)})
	}
	return out
}

// mptCWSCBits returns the 16-bit MPT 1327 Codeword Synchronisation Code
// (0xC4D7, MSB-first) as a bit pattern.
func mptCWSCBits() []uint8 {
	const cwsc uint16 = 0xC4D7
	out := make([]uint8, 16)
	for i := 0; i < 16; i++ {
		out[i] = uint8((cwsc >> uint(15-i)) & 1)
	}
	return out
}
