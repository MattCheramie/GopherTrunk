package siglab

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"gopkg.in/yaml.v3"
)

// Metadata is the sidecar that accompanies a capture (real-air or
// synthesized) and describes how to decode it plus what a correct decode
// must produce. It generalizes the ad-hoc per-test loaders and the
// acceptance-criteria documented in samples/README.md into one schema the
// `test` harness consumes. It loads from JSON or YAML.
type Metadata struct {
	// Protocol is the CLI/config protocol name (p25, p25-phase2, dmr,
	// dmr-tier2, nxdn, dpmr, edacs, motorola, ltr, mpt1327, tetra, ysf,
	// dstar; the replay aliases p25p1/dmr-tier3 are also accepted).
	Protocol string `json:"protocol" yaml:"protocol"`
	// Source / ToolCrossCheck are free-text provenance (where the capture
	// came from, which reference receiver it was validated against).
	Source         string `json:"source,omitempty" yaml:"source,omitempty"`
	ToolCrossCheck string `json:"tool_cross_check,omitempty" yaml:"tool_cross_check,omitempty"`
	// SampleRateHz is required — a raw cfile/u8 carries no rate of its own.
	SampleRateHz float64 `json:"sample_rate_hz" yaml:"sample_rate_hz"`
	// CenterFreqHz is informational (the capture's nominal centre).
	CenterFreqHz uint64 `json:"center_freq_hz,omitempty" yaml:"center_freq_hz,omitempty"`
	// Format is the on-disk encoding (u8|f32); empty defaults to u8.
	Format string `json:"format,omitempty" yaml:"format,omitempty"`
	// TuneHz / AutoTune / Conjugate / IQCorrect mirror the engine knobs for
	// captures that need them.
	TuneHz    float64 `json:"tune_hz,omitempty" yaml:"tune_hz,omitempty"`
	AutoTune  bool    `json:"auto_tune,omitempty" yaml:"auto_tune,omitempty"`
	Conjugate bool    `json:"conjugate,omitempty" yaml:"conjugate,omitempty"`
	IQCorrect bool    `json:"iq_correct,omitempty" yaml:"iq_correct,omitempty"`
	// System carries per-protocol decoder knobs by their YAML config-key
	// names (e.g. "tetra_colour_code": "1", "p25_phase1_demod_mode":
	// "cqpsk"), applied onto the trunking.System the engine drives.
	System map[string]string `json:"system,omitempty" yaml:"system,omitempty"`
	// CaptureGroup / CaptureGroupIndex / CaptureGroupSize tie together the
	// slices of one multi-centre live capture (POST /api/v1/siglab/capture
	// with centers_hz, or `capture -centers`): every member was carved from
	// the same IQ chunks through an identical down-converter, so sample N of
	// one file is the same instant as sample N of every other member.
	// CaptureStartedAt is the wall-clock start (RFC 3339) that lines the
	// group up with the daemon log. All empty for a single capture.
	CaptureGroup      string `json:"capture_group,omitempty" yaml:"capture_group,omitempty"`
	CaptureGroupIndex int    `json:"capture_group_index,omitempty" yaml:"capture_group_index,omitempty"`
	CaptureGroupSize  int    `json:"capture_group_size,omitempty" yaml:"capture_group_size,omitempty"`
	CaptureStartedAt  string `json:"capture_started_at,omitempty" yaml:"capture_started_at,omitempty"`
	// BurstSamples, when set, says the file is not a continuous recording:
	// it holds separate bursts of this many samples back to back, with
	// time missing between them (`capture -espsdr`: an ESP-SDR board sends
	// each burst before it takes the next). A decoder or a filter must not
	// run across the joins.
	BurstSamples int `json:"burst_samples,omitempty" yaml:"burst_samples,omitempty"`
	// Check is what `capture` measured on the SDR's own stream while it
	// recorded a -center / -bandwidth slice; nil for a capture that kept
	// the whole span.
	Check *CaptureCheck `json:"capture_check,omitempty" yaml:"capture_check,omitempty"`
	// Expected is the acceptance contract graded against the decode.
	Expected Acceptance `json:"expected" yaml:"expected"`
}

// CaptureCheck records what a slice cannot show about the stream it was cut
// from (#1261): a slice is filtered and decimated, so its samples never reach
// the ADC rail however hard the front end clipped, and it says nothing about
// a transmitter outside it. A file sent on for analysis carries these with
// it, so they do not depend on the console output reaching anyone.
type CaptureCheck struct {
	// ADCClipPct is the percentage of the SDR's samples with I or Q at the
	// ADC rail (0.5 % or more is front-end overload).
	ADCClipPct float64 `json:"adc_clip_pct" yaml:"adc_clip_pct"`
	// SpanPeakHz is the RF frequency of the strongest channel-wide signal
	// anywhere in the captured span (any look during the capture), and
	// SpanPeakDB its level over the span's noise floor; zero when nothing
	// stood 15 dB clear of the floor. SlicePeakDB is the strongest inside
	// the slice(s), on the same scale, and SpanPeakInSlice says whether the
	// span's strongest signal is one the file holds.
	SpanPeakHz      uint64  `json:"span_peak_hz,omitempty" yaml:"span_peak_hz,omitempty"`
	SpanPeakDB      float64 `json:"span_peak_db,omitempty" yaml:"span_peak_db,omitempty"`
	SlicePeakDB     float64 `json:"slice_peak_db,omitempty" yaml:"slice_peak_db,omitempty"`
	SpanPeakInSlice bool    `json:"span_peak_in_slice,omitempty" yaml:"span_peak_in_slice,omitempty"`
	// ForeignRetunes counts the times another program retuned the SDR while
	// this capture ran and the capture tuned it back (an iio board shared
	// with another program, #1230). The IQ between each retune and the
	// retune back, up to a few seconds, is from the other frequency.
	ForeignRetunes uint64 `json:"foreign_retunes,omitempty" yaml:"foreign_retunes,omitempty"`
}

// LoadMetadata reads a Metadata document from path (JSON or YAML, chosen by
// extension; .json → JSON, everything else → YAML).
func LoadMetadata(path string) (*Metadata, error) {
	m, err := ReadMetadata(path)
	if err != nil {
		return nil, err
	}
	if m.Protocol == "" {
		return nil, fmt.Errorf("%s: metadata missing required \"protocol\"", path)
	}
	if m.SampleRateHz <= 0 {
		return nil, fmt.Errorf("%s: metadata missing required \"sample_rate_hz\"", path)
	}
	return m, nil
}

// ReadMetadata parses a sidecar without LoadMetadata's harness checks, for
// tools that only need the capture description (rate, centre, format). A
// plain `gophertrunk capture` without -protocol writes "protocol": "", which
// LoadMetadata rejects.
func ReadMetadata(path string) (*Metadata, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m Metadata
	if strings.EqualFold(filepath.Ext(path), ".json") {
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	} else {
		if err := yaml.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	return &m, nil
}

// DiscoverMetadata finds the sidecar for a capture by stem: it tries
// <stem>.metadata.json, <stem>.metadata.yaml, then <capture>.json/.yaml.
// Returns "" when none exists.
func DiscoverMetadata(capturePath string) string {
	stem := strings.TrimSuffix(capturePath, filepath.Ext(capturePath))
	for _, cand := range []string{
		stem + ".metadata.json",
		stem + ".metadata.yaml",
		stem + ".metadata.yml",
		capturePath + ".json",
		capturePath + ".yaml",
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

// Config builds an engine Config from the metadata for the given capture.
// collectIQDiag is threaded through because the harness wants the analyzer's
// decode-error rate available to the verdict.
func (m *Metadata) Config(collectIQDiag bool) (Config, error) {
	proto, err := ParseProtocolCLI(m.Protocol)
	if err != nil {
		return Config{}, err
	}
	format, err := ParseSampleFormat(m.Format)
	if err != nil {
		return Config{}, err
	}
	sys := trunking.System{Name: "siglab", Protocol: proto, DMRInterleavedVoice: trunking.DMRVoiceCadenceDetected(proto)}
	applySystemKnobs(&sys, m.System)
	acc := m.Expected
	return Config{
		Protocol:      proto,
		System:        sys,
		SystemName:    "siglab",
		FrequencyHz:   DecodeCenterHz(m.CenterFreqHz),
		SampleRateHz:  m.SampleRateHz,
		Format:        format,
		TuneHz:        m.TuneHz,
		AutoTune:      m.AutoTune,
		Conjugate:     m.Conjugate,
		IQCorrect:     m.IQCorrect,
		CollectIQDiag: collectIQDiag,
		Acceptance:    &acc,
	}, nil
}

// applySystemKnobs maps the metadata's config-key/value pairs onto the
// trunking.System fields the pipeline factories read. Unknown keys are
// ignored (forward-compatible). Keys match the YAML config names operators
// already know from config.example.yaml.
func applySystemKnobs(sys *trunking.System, knobs map[string]string) {
	for k, v := range knobs {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "p25_phase1_demod_mode":
			sys.P25Phase1DemodMode = v
		case "p25_phase1_soft_decision":
			sys.P25Phase1SoftDecision = v
		case "p25_phase1_channel_filter":
			sys.P25Phase1ChannelFilter = v
		case "p25_phase2_trellis_mode":
			sys.P25Phase2TrellisMode = v
		case "p25_phase2_rs_mode":
			sys.P25Phase2RSMode = v
		case "p25_phase2_interleave_mode":
			sys.P25Phase2InterleaveMode = v
		case "p25_phase2_scrambler_mode":
			sys.P25Phase2ScramblerMode = v
		case "p25_phase2_soft_decision":
			sys.P25Phase2SoftDecision = v
		case "p25_phase2_equalizer":
			sys.P25Phase2Equalizer = v
		case "p25_phase2_dc_block":
			sys.P25Phase2DCBlock = v
		case "p25_phase2_clock_mode":
			sys.P25Phase2ClockMode = v
		case "wacn":
			sys.WACN = uint32(parseUintKnob(v, 32))
		case "system_id", "sysid":
			sys.SystemID = uint16(parseUintKnob(v, 16))
		case "site":
			sys.Site = uint8(parseUintKnob(v, 8))
		case "tetra_colour_code", "tetra_color_code":
			sys.TETRAColourCode = uint32(parseUintKnob(v, 32))
		case "tetra_channel":
			sys.TETRAChannel = v
		case "tetra_channel_coding":
			sys.TETRAChannelCoding = v
		case "tetra_traffic_lms":
			sys.TETRATrafficLMS = v
		case "tetra_clock_mode":
			sys.TETRAClockMode = v
		case "nxdn_viterbi_mode":
			sys.NXDNViterbiMode = v
		case "nxdn_soft_decision":
			sys.NXDNSoftDecision = v
		case "nxdn_afc":
			sys.NXDNAFC = v
		case "nxdn_deviation_hz":
			sys.NXDNDeviationHz, _ = strconv.ParseFloat(v, 64)
		case "edacs_bch_mode":
			sys.EDACSBCHMode = v
		case "motorola_bch_mode":
			sys.MotorolaBCHMode = v
		case "mpt1327_bch_mode":
			sys.MPT1327BCHMode = v
		case "mpt1327_cwsc_tolerance":
			sys.MPT1327CWSCTolerance = v
		case "ltr_fcs_mode":
			sys.LTRFCSMode = v
		case "ltr_manchester_mode":
			sys.LTRManchesterMode = v
		case "dstar_fec_mode":
			sys.DStarFECMode = v
		}
	}
}

func parseUintKnob(s string, bits int) uint64 {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(strings.ToLower(s), "0x") {
		u, _ := strconv.ParseUint(s[2:], 16, bits)
		return u
	}
	u, _ := strconv.ParseUint(s, 10, bits)
	return u
}

// DecodeCenterHz is a capture's centre as the decode engine takes it: its
// frequencies are a uint32 of Hz, like every trunked system's. A capture
// centred above 4294.967295 MHz (a HackRF or an ESP32-C5 at 5 GHz) decodes as
// one whose centre is not known (0), which names no absolute frequency.
func DecodeCenterHz(hz uint64) uint32 {
	if hz > math.MaxUint32 {
		return 0
	}
	return uint32(hz)
}
