package wmbus

import (
	"encoding/hex"
	"testing"
)

// A chip that a burst of noise hit has energy in both tones. With the same
// distance from the threshold, it must rank as less reliable than a clean
// chip, so the CRC repair tries it first.
func TestChipReliabilityRanksTwoToneChipsLower(t *testing.T) {
	clean := chipReliability(10, 10.5) // nearly all the energy in one tone
	hit := chipReliability(10, 30)     // the same margin, energy in both
	if !(hit < clean) {
		t.Fatalf("two-tone chip %.3f, clean chip %.3f: want the two-tone chip less reliable", hit, clean)
	}
	if got := chipReliability(-4, 0); got != 4 {
		t.Fatalf("no energy: %.3f, want |x| = 4", got)
	}
}

// Two telegrams from the issue #1256 reporter's 11 Dec walk (S5 + RTL-SDR,
// the dongle's -55 kHz offset), whose noise between telegrams came in short
// bursts every ~175 µs. Decoded by a fresh receiver, neither was CRC-valid
// while the repair ranked bits by |x| alone.
//
// The Qundis telegram is the one the phone repaired live (5 bits) from
// another receiver state; the bytes must be the phone's. The smoke
// detector's the phone failed: its header read version 0x0E and a data
// byte 0x21. Repaired, the version is 0x0C, as every EIE smoke detector on
// the reporter's walks reports, and the frame passes every block CRC.
func TestReceiverRealAirBurstNoise(t *testing.T) {
	for _, tc := range []struct{ file, data string }{
		{"testdata/issue1256_qds_28235386_burstnoise.wav",
			"314493448653232835087ab50000200b6e3301004b6e000000426c3f3ccb086e300100c2086c5e3b326cffff046d2c0f4b3c"},
		{"testdata/issue1256_eie_03200292_burstnoise.wav",
			"5e442515920220030c1a7a7200502573f3a84f3bab28a242e8472b7858c2b6ce8f4c3934da5e08c5a5dad46d5a5a890c506b62b696df2011dc5d840f9e5d6d65af9e1344eb5a3bc0222d7c981da7d55ccd821e96cb857e1cbd9f6ba73a54c0"},
	} {
		iq, rate := loadIQWav(t, tc.file)
		var got []string
		rx, err := NewReceiver(ReceiverOptions{SampleRateHz: rate, OnFrame: func(f Frame, info FrameInfo) {
			if f.CRCOK && !info.Inverted {
				got = append(got, hex.EncodeToString(f.Data))
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		for j := 0; j < len(iq); j += 16384 {
			rx.Process(iq[j:min(j+16384, len(iq))])
		}
		rx.Flush()
		if len(got) != 1 || got[0] != tc.data {
			t.Errorf("%s: CRC-valid frames %q, want one: %s", tc.file, got, tc.data)
		}
	}
}
