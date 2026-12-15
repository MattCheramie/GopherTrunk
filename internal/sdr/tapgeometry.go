package sdr

// TapGeometry describes where a voice IQ source that is a DDC tap on a wider
// stream sits: the physical SDR it reads, the frequency it was asked to
// deliver, how far that is from the SDR's centre, and the rates in and out of
// its down-converter. A per-call voice diagnostic record (issue #1438) reports
// it so a log alone shows whether the tap was pointed at the granted carrier.
// A physical voice SDR tuned straight to the channel has no such geometry.
type TapGeometry struct {
	// PhysicalSerial is the serial of the SDR whose stream the tap reads.
	PhysicalSerial string `json:"physical_serial"`
	// PhysicalCenterHz is that SDR's centre frequency.
	PhysicalCenterHz uint32 `json:"physical_center_hz"`
	// TargetHz is the frequency the tap shifts to baseband.
	TargetHz uint32 `json:"target_hz"`
	// OffsetHz is TargetHz minus PhysicalCenterHz.
	OffsetHz float64 `json:"offset_hz"`
	// InRateHz is the SDR's sample rate, the tap's input.
	InRateHz float64 `json:"in_rate_hz"`
	// OutRateHz is the rate the tap's resampler actually emits.
	OutRateHz float64 `json:"out_rate_hz"`
	// ClockCorrectionHz is what the tap added to OffsetHz for the SDR's
	// measured clock error: the DDC mixes by OffsetHz + ClockCorrectionHz,
	// so a carrier the SDR receives that far above TargetHz arrives centred.
	// ClockPPM is the error it was computed from. Both are 0 (and left out
	// of the JSON) when no correction is applied.
	ClockCorrectionHz float64 `json:"clock_correction_hz,omitempty"`
	ClockPPM          float64 `json:"clock_ppm,omitempty"`
	// Converter names how the tap is carved out when it is not a DDC of
	// its own over the SDR's whole stream (left out of the JSON then).
	// ConverterOverlapSave: the tap is a shared tap on the wideband
	// engine's overlap-save bank (tuner_strategy: ols), which mixes by the
	// same OffsetHz + ClockCorrectionHz and emits OutRateHz, but delivers
	// its IQ in whole blocks (20 ms each) behind a 2.5 ms filter delay, so
	// the chunk timing a record shows follows that cadence.
	Converter string `json:"converter,omitempty"`
}

// ConverterOverlapSave is TapGeometry.Converter for a shared tap on a
// wideband engine's overlap-save bank.
const ConverterOverlapSave = "overlap-save"
