package survey

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional"
	"github.com/MattCheramie/GopherTrunk/internal/voice"
)

// AudioClipRateHz is the PCM rate of survey analog-FM audio clips. 8 kHz is the
// conventional voice rate the WAV writer and recorder use.
const AudioClipRateHz = 8000

// AnalogReport summarises a conventional analog carrier: whether it is keyed up
// (carrier present) and any sub-audible squelch tone/code identifying the
// system. It reuses the conventional scanner's primitives — the same
// IQ-power squelch and CTCSS/DCS detectors that gate the live analog scanner —
// so the survey's analog verdict matches what the scanner would do.
type AnalogReport struct {
	Active        bool    `json:"active"`                    // carrier power above squelch
	PowerDbFS     float64 `json:"power_dbfs"`                // measured RMS power
	CTCSSHz       float64 `json:"ctcss_hz,omitempty"`        // detected CTCSS tone, 0 if none
	DCSCode       string  `json:"dcs_code,omitempty"`        // detected DCS code, "" if none
	AudioClipPath string  `json:"audio_clip_path,omitempty"` // WAV clip, when -survey-audio is set
}

// analogSquelchDbFS is the carrier-present threshold (dBFS) for the survey. It
// matches the conventional scanner's default working point: a unity-amplitude
// tone is 0 dBFS, and a keyed FM carrier sits well above the noise floor.
const analogSquelchDbFS = -30

// standardCTCSSTones is the 38-tone EIA CTCSS set, in Hz. Scanning all of them
// blind is cheap (one Goertzel each) and identifies the repeater's tone.
var standardCTCSSTones = []float64{
	67.0, 69.3, 71.9, 74.4, 77.0, 79.7, 82.5, 85.4, 88.5, 91.5,
	94.8, 97.4, 100.0, 103.5, 107.2, 110.9, 114.8, 118.8, 123.0, 127.3,
	131.8, 136.5, 141.3, 146.2, 151.4, 156.7, 162.2, 167.9, 173.8, 179.9,
	186.2, 192.8, 203.5, 210.7, 218.1, 225.7, 233.6, 241.8,
}

// standardDCSCodes is the DCS (DPL) code set the blind scan tries, as
// 3-digit octal strings, sorted; a match identifies the digital squelch.
// It is the 83 codes of the TIA-603 table, the 21 more that most radios
// offer beside them (the common 104-code menu), and 645, which some radios
// list as well. 526 and 645 send the same 23-bit stream (one is a rotation
// of the other), so a carrier on either reports as 526, the first in the
// list. No other two codes here share a stream in the normal sense. Not
// scanned: the eight further codes some Motorola radios offer (006 007 015
// 017 021 050 141 214), and the other valid Golay words no radio menu has.
var standardDCSCodes = []string{
	"023", "025", "026", "031", "032", "036", "043", "047", "051", "053",
	"054", "065", "071", "072", "073", "074", "114", "115", "116", "122",
	"125", "131", "132", "134", "143", "145", "152", "155", "156", "162",
	"165", "172", "174", "205", "212", "223", "225", "226", "243", "244",
	"245", "246", "251", "252", "255", "261", "263", "265", "266", "271",
	"274", "306", "311", "315", "325", "331", "332", "343", "346", "351",
	"356", "364", "365", "371", "411", "412", "413", "423", "431", "432",
	"445", "446", "452", "454", "455", "462", "464", "465", "466", "503",
	"506", "516", "523", "526", "532", "546", "565", "606", "612", "624",
	"627", "631", "632", "645", "654", "662", "664", "703", "712", "723",
	"731", "732", "734", "743", "754",
}

// AnalyzeAnalogFM measures a baseband analog-FM carrier: carrier-present power
// plus a blind CTCSS-tone and DCS-code scan. iq is the channelised baseband
// capture and inputRateHz its sample rate. Returns the report (Active=false
// when no carrier clears squelch).
func AnalyzeAnalogFM(iq []complex64, inputRateHz uint32) *AnalogReport {
	rep := &AnalogReport{PowerDbFS: conventional.PowerDbFS(iq)}
	rep.Active = rep.PowerDbFS >= analogSquelchDbFS
	if !rep.Active {
		return rep
	}
	rep.CTCSSHz = scanCTCSS(iq, float64(inputRateHz))
	rep.DCSCode = scanDCS(iq, float64(inputRateHz))
	return rep
}

// scanCTCSS runs the standard CTCSS tones against the buffer and returns the
// first that locks (0 when none). Detectors are independent, so the first
// Present() wins; ties are rare because the reverse-bin rejection in
// CTCSSDetector keeps adjacent tones from co-triggering.
func scanCTCSS(iq []complex64, rateHz float64) float64 {
	for _, hz := range standardCTCSSTones {
		det := conventional.NewCTCSSDetector(conventional.CTCSSConfig{SampleHz: rateHz, TargetHz: hz})
		if det == nil {
			continue
		}
		if det.Process(iq) {
			return hz
		}
	}
	return 0
}

// scanDCS runs the standard DCS codes against the buffer and returns the first
// that locks ("" when none).
func scanDCS(iq []complex64, rateHz float64) string {
	for _, code := range standardDCSCodes {
		det := conventional.NewDCSDetector(conventional.DCSConfig{SampleHz: rateHz, Code: code})
		if det == nil {
			continue
		}
		if det.Process(iq) {
			return det.Code()
		}
	}
	return ""
}

// CarrierPowerDbFS reports the RMS power of an IQ buffer in dBFS, reusing the
// conventional scanner's squelch primitive. Survey uses it to detect carrier
// activity (a keyed FM carrier sits well above the noise floor).
func CarrierPowerDbFS(iq []complex64) float64 { return conventional.PowerDbFS(iq) }

// CaptureAnalogAudio demodulates an analog-FM baseband capture into 8 kHz PCM,
// reusing the standard voice chain: FM discriminator → 75 µs de-emphasis →
// audio AGC → rational resample to AudioClipRateHz → int16. inRateHz is the
// channelised input sample rate.
func CaptureAnalogAudio(iq []complex64, inRateHz uint32) []int16 {
	if len(iq) == 0 || inRateHz == 0 {
		return nil
	}
	audio := demod.NewFM().Process(nil, iq)
	audio = filter.NewDeEmphasisUS(float64(inRateHz)).Process(audio, audio)
	audio = dsp.NewAudioAGC(dsp.AudioAGCConfig{SampleRate: float64(inRateHz)}).Process(audio, audio)

	g := gcdU32(AudioClipRateHz, inRateHz)
	audio = dsp.NewRealResampler(int(AudioClipRateHz/g), int(inRateHz/g), 16, 7.0).Process(nil, audio)

	out := make([]int16, len(audio))
	for i, s := range audio {
		v := math.Round(float64(s) * 32767)
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}

// WriteAnalogClip captures the analog audio (CaptureAnalogAudio) and writes it
// to path as a mono 16-bit WAV at AudioClipRateHz.
func WriteAnalogClip(path string, iq []complex64, inRateHz uint32) error {
	w, err := voice.NewWavFile(path, AudioClipRateHz)
	if err != nil {
		return err
	}
	if werr := w.WriteSamples(CaptureAnalogAudio(iq, inRateHz)); werr != nil {
		_ = w.Close()
		return werr
	}
	return w.Close()
}
