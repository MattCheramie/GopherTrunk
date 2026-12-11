package composer

import (
	"bytes"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
)

// buildHyteraBPStream models a Hytera "Basic Privacy" transmission the way a
// radio sends it: a clock-settling lead, three PI header bursts (FID Hytera
// 0x68, algorithm 0x01, key id 0 — the Basic Privacy gate), then n voice
// superframes whose AMBE+2 payloads are XOR-scrambled with the static 40-bit
// keystream. Unlike Enhanced Privacy there is NO Message Indicator and NO
// embedded IV: the keystream is the same for every superframe, so the on-air
// frames carry their C3 bits untouched. Returns the dibits and the CLEAR
// 49-bit payloads in order.
func buildHyteraBPStream(t *testing.T, key []byte, n int) (dibits []uint8, clear [][]byte) {
	t.Helper()
	dibits = make([]uint8, 240)
	for i := range dibits {
		dibits[i] = uint8(i % 4)
	}
	h := dmr.PIHeader{AlgID: 0x01, FID: dmr.PIFIDHytera, KeyID: 0, DstAddr: 7}
	if !h.IsHyteraBasicPrivacy() {
		t.Fatal("fixture PI header is not recognised as Hytera Basic Privacy")
	}
	for i := 0; i < 3; i++ {
		dibits = append(dibits, buildPIHeaderBurst(t, h, 1)...)
	}
	for s := 0; s < n; s++ {
		scrambled := make([][]byte, dmrvoice.FramesPerSuperframe)
		for k := range scrambled {
			info := mkInfo(s*dmrvoice.FramesPerSuperframe + k)
			clear = append(clear, info)
			scrambled[k] = append([]byte(nil), info...)
		}
		// XOR is its own inverse: the descrambler scrambles the fixture.
		if _, _, err := dmrvoice.DescrambleSuperframeHyteraBP(key, scrambled); err != nil {
			t.Fatal(err)
		}
		var onair [dmrvoice.FramesPerSuperframe][]byte
		for k := range scrambled {
			f, err := dmrvoice.EncodeAMBEFrame(scrambled[k])
			if err != nil {
				t.Fatal(err)
			}
			onair[k] = f
		}
		for b := 0; b < dmrvoice.BurstsPerSuperframe; b++ {
			sync := dmr.BSData.Dibits
			if b == 0 {
				sync = dmr.BSVoice.Dibits
			}
			base := b * dmrvoice.FramesPerBurst
			dibits = append(dibits, voiceBurstDibits(onair[base:base+dmrvoice.FramesPerBurst], sync)...)
		}
	}
	return dibits, clear
}

// payloadMatchesClearFull compares a recorded 7-byte raw frame with a clear
// 49-bit payload on ALL 49 bits. Hytera Basic Privacy embeds no IV, so unlike
// the Enhanced Privacy comparison the C3 bits (45..48) are descrambled too and
// must match: bits 0..47 are raw[:6], bit 48 is the MSB of raw[6].
func payloadMatchesClearFull(raw []byte, clear []byte) bool {
	p := packBits(clear)
	return len(raw) == 7 && bytes.Equal(raw[:6], p[:6]) && raw[6]&0x80 == p[6]&0x80
}

func anySuperframeMatchesClearFull(got [][]byte, clear [][]byte) bool {
	const sf = dmrvoice.FramesPerSuperframe
	for in := 0; in+sf <= len(clear); in += sf {
		for g := 0; g+sf <= len(got); g++ {
			ok := true
			for k := 0; k < sf; k++ {
				if !payloadMatchesClearFull(got[g+k], clear[in+k]) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	return false
}

// TestComposerDMRHyteraBasicPrivacyDecryptsWithConfiguredKey drives a Hytera
// Basic Privacy transmission (PI header + statically-scrambled voice) through
// the full composer path with the matching hytera-bp key configured and
// asserts the frames reach the recorder as CLEAR AMBE+2 payloads. The
// keystream is static (no MI), so every superframe descrambles identically —
// and because there is no embedded IV, all 49 bits must match the clear.
func TestComposerDMRHyteraBasicPrivacyDecryptsWithConfiguredKey(t *testing.T) {
	key := []byte{0x13, 0x57, 0x9B, 0xDF, 0x02}
	dibits, clear := buildHyteraBPStream(t, key, 12)
	resolver := func(system, algorithm string, keyID uint16, _ uint32) ([]byte, bool) {
		if system == "DMRSite" && algorithm == "hytera-bp" && keyID == 0 {
			return key, true
		}
		return nil, false
	}
	raw, _, evs := runEPChain(t, dibits, resolver)
	if !anySuperframeMatchesClearFull(raw, clear) {
		t.Fatalf("no recorded superframe matched the clear payloads — Hytera BP descramble not applied (%d raw frames)", len(raw))
	}
	if len(evs) == 0 {
		t.Fatalf("no call.encryption event published for the Hytera BP PI header")
	}
	if ev := evs[0]; ev.Protocol != "dmr" || ev.AlgorithmID != 0x01 || ev.KeyID != 0 {
		t.Fatalf("call.encryption = %+v", ev)
	}
}

// Without a configured key the frames must reach the recorder untouched
// (ciphertext) — never a guessed key.
func TestComposerDMRHyteraBasicPrivacyRecordsCiphertextWithoutKey(t *testing.T) {
	key := []byte{0x13, 0x57, 0x9B, 0xDF, 0x02}
	dibits, clear := buildHyteraBPStream(t, key, 12)
	raw, _, evs := runEPChain(t, dibits, nil)
	if anySuperframeMatchesClearFull(raw, clear) {
		t.Fatalf("recorded clear payloads with no key configured")
	}
	if len(evs) == 0 || evs[0].AlgorithmID != 0x01 {
		t.Fatalf("call.encryption events = %+v", evs)
	}
}

// A key offered only under algorithm "rc4" must not be applied to a Hytera BP
// call — the composer resolves Hytera BP against the "hytera-bp" algorithm.
func TestComposerDMRHyteraBasicPrivacyIgnoresWrongAlgorithm(t *testing.T) {
	key := []byte{0x13, 0x57, 0x9B, 0xDF, 0x02}
	dibits, clear := buildHyteraBPStream(t, key, 12)
	resolver := func(system, algorithm string, keyID uint16, _ uint32) ([]byte, bool) {
		if algorithm == "rc4" {
			return key, true
		}
		return nil, false
	}
	raw, _, _ := runEPChain(t, dibits, resolver)
	if anySuperframeMatchesClearFull(raw, clear) {
		t.Fatalf("an rc4-scoped key was applied to a Hytera Basic Privacy call")
	}
}
