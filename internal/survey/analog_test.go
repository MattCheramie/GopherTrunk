package survey

import (
	"math"
	"sort"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional/tonecode"
)

// tone builds a real sinusoid of the given frequency and amplitude.
func tone(n int, rateHz, freqHz, amp float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = amp * math.Sin(2*math.Pi*freqHz*float64(i)/rateHz)
	}
	return out
}

// TestAnalyzeAnalogFM_CTCSS FM-modulates a 100 Hz CTCSS tone under voice and
// asserts AnalyzeAnalogFM reports the carrier active and detects the tone,
// exercising the reuse of the conventional scanner's CTCSS detector.
func TestAnalyzeAnalogFM_CTCSS(t *testing.T) {
	const n = 96_000 // 2 s at 48 kHz — several CTCSS Goertzel blocks
	msg := tone(n, testRateHz, 100.0, 1.0)
	// Mix in a little higher-frequency voice so it isn't a pure tone.
	for i, v := range tone(n, testRateHz, 900.0, 0.3) {
		msg[i] += v
	}
	iq := fmModulate(msg, testRateHz, 2500)

	rep := AnalyzeAnalogFM(iq, testRateHz)
	if !rep.Active {
		t.Fatalf("expected active carrier, got %+v", rep)
	}
	if math.Abs(rep.CTCSSHz-100.0) > 1.0 {
		t.Errorf("CTCSS = %.1f Hz, want ≈100", rep.CTCSSHz)
	}
}

// dcsMessage builds the NRZ modulating signal of a DCS code in the normal
// sense: the 23-bit word cycled at 134.4 bit/s, bit 0 first, a 1 bit as +1
// (positive deviation).
func dcsMessage(t *testing.T, code string, n int, rateHz float64) []float64 {
	t.Helper()
	w, err := tonecode.DCSCodeword(code)
	if err != nil {
		t.Fatalf("DCSCodeword(%q): %v", code, err)
	}
	spb := rateHz / 134.4
	msg := make([]float64, n)
	for i := range msg {
		if w>>uint(int(float64(i)/spb)%23)&1 == 1 {
			msg[i] = 1
		} else {
			msg[i] = -1
		}
	}
	return msg
}

// TestAnalyzeAnalogFM_DCS FM-modulates standard DCS codes the blind scan used
// to miss and asserts AnalyzeAnalogFM names them. The list held 83 of the 105
// standard codes, so a carrier on 036N, 122N or 645N was reported active with
// no code. 645 sends the same stream as 526, which comes first in the list, so
// it reports as 526. TestStandardDCSCodesAreTheStandardSet covers the rest of
// the list without the cost of a scan per code.
func TestAnalyzeAnalogFM_DCS(t *testing.T) {
	const n = 96_000 // 2 s at 48 kHz, past the detector's ~0.6 s first report
	for _, code := range []string{"036", "122", "645"} {
		want := code
		if code == "645" {
			want = "526"
		}
		rep := AnalyzeAnalogFM(fmModulate(dcsMessage(t, code, n, testRateHz), testRateHz, 350), testRateHz)
		if !rep.Active {
			t.Fatalf("DCS %sN: expected active carrier, got %+v", code, rep)
		}
		if rep.DCSCode != want {
			t.Errorf("DCS %sN: dcs_code = %q, want %q", code, rep.DCSCode, want)
		}
	}
}

// TestStandardDCSCodesAreTheStandardSet pins the blind-scan list to the
// 105-code standard set: sorted, no duplicates, and no two codes sending the
// same 23-bit stream in the normal sense except 526 and 645.
func TestStandardDCSCodesAreTheStandardSet(t *testing.T) {
	if len(standardDCSCodes) != 105 {
		t.Errorf("len(standardDCSCodes) = %d, want 105", len(standardDCSCodes))
	}
	if !sort.StringsAreSorted(standardDCSCodes) {
		t.Errorf("standardDCSCodes is not sorted")
	}
	stream := map[uint32]string{} // every normal-sense rotation → its code
	for _, code := range standardDCSCodes {
		w, err := tonecode.DCSCodeword(code)
		if err != nil {
			t.Fatalf("DCSCodeword(%q): %v", code, err)
		}
		if prev, ok := stream[w]; ok && !(prev == "526" && code == "645") {
			t.Errorf("DCS %s sends the same stream as %s", code, prev)
		}
		for i, r := range tonecode.DCSRotations(w) {
			if i%2 == 0 { // even entries are the normal sense
				if _, ok := stream[r]; !ok {
					stream[r] = code
				}
			}
		}
	}
}

// TestAnalyzeAnalogFM_Silence asserts a zero/near-zero buffer reads as inactive
// (below squelch), so the survey doesn't report phantom analog carriers.
func TestAnalyzeAnalogFM_Silence(t *testing.T) {
	rep := AnalyzeAnalogFM(make([]complex64, 48_000), testRateHz)
	if rep.Active {
		t.Errorf("silence reported active: %+v", rep)
	}
}

// TestCaptureAnalogAudioResamples checks the audio chain produces ~8 kHz PCM of
// the expected length from a 48 kHz channel capture.
func TestCaptureAnalogAudioResamples(t *testing.T) {
	const n = 48_000 // 1 s at 48 kHz
	iq := fmModulate(tone(n, testRateHz, 1000.0, 1.0), testRateHz, 2500)
	pcm := CaptureAnalogAudio(iq, testRateHz)
	// 48 kHz → 8 kHz is a 6:1 decimation; allow a small polyphase tail.
	want := n / 6
	if len(pcm) < want-64 || len(pcm) > want+64 {
		t.Errorf("audio length = %d, want ≈%d", len(pcm), want)
	}
}
