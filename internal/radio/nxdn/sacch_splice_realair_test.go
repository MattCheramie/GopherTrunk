package nxdn_test

import (
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/nxdn"
	nxdnrx "github.com/MattCheramie/GopherTrunk/internal/radio/nxdn/receiver"
)

// TestRealAirClearCallIsNotSplicedIntoAScrambledOne is the SACCH splice on
// real-air content. The committed NXDN96 slice (issue #1261, Kenwood radios)
// is a CLEAR call: VCALL src 8814, cipher clear. Its SACCH superframes are
// not all VCALL: one carries the VCALL (message type 0x01) and the next a
// vendor message (type 0x3f) whose last two blocks, read as a VCALL's, say
// "scrambler, key id 13". Take away the VCALL's last two frames and the
// vendor message's first two, a 160 ms fade, and the countdown 3, 2 of the
// VCALL runs on into the 1, 0 of the vendor message: the assembler used to
// return the two halves as one VCALL, the first of the call and so trusted
// at once, and the clear call was announced as scrambled (src 8804,
// dst 22066, key id 13).
func TestRealAirClearCallIsNotSplicedIntoAScrambledOne(t *testing.T) {
	iq := readCS16(t, "testdata/nxdn96_rdch_voice_447100_15oct_48k.cs16")
	var dibits []uint8
	rx := nxdnrx.New(nxdnrx.Options{
		SampleRateHz: 48000, SymbolRateHz: nxdnrx.SymbolRate, DeviationHz: 1800,
		EnableAFC: true, EnableCarrierTracking: true, EnableChannelFilter: true,
		DibitSink: func(d []uint8, _ int) { dibits = append(dibits, d...) },
	})
	for i := 0; i < len(iq); i += 4096 {
		rx.Process(iq[i:min(i+4096, len(iq))])
	}

	// Where each frame ends in the dibit stream, and which frame completes
	// a superframe of which message type.
	var ends []int
	typeAt := map[int]uint8{} // index of a superframe's last frame → its type
	pos := 0
	var sf nxdn.SACCHSuperframe
	tc := nxdn.NewTrafficChannel(nil)
	tc.OnFrame = func(f nxdn.TrafficFrame) {
		ends = append(ends, pos)
		info, _, err := nxdn.DecodeSACCH(f.SACCH)
		if err != nil {
			sf.Reset()
			return
		}
		if msg, ok := sf.Push(nxdn.ParseSACCHInfo(info)); ok {
			typeAt[len(ends)-1] = nxdn.SACCHMessageType(msg)
		}
	}
	for i, d := range dibits {
		pos = i + 1
		tc.Process([]uint8{d}, i)
	}
	// k: the last frame of a VCALL superframe that a non-VCALL one follows.
	k := -1
	for i := range ends {
		if ty, ok := typeAt[i]; ok && ty == nxdn.MessageTypeVCALL {
			if next, ok := typeAt[i+4]; ok && next != nxdn.MessageTypeVCALL {
				k = i
				break
			}
		}
	}
	if k < 3 {
		t.Fatalf("no VCALL superframe followed by another message in the slice (superframes %v): the fixture changed", typeAt)
	}

	run := func(mutate func(d []uint8)) (delivered int, seen []nxdn.VCALLMessage) {
		d := append([]uint8(nil), dibits...)
		mutate(d)
		tr := &nxdn.VoiceCipherTracker{OnVCALL: func(v nxdn.VCALLMessage) { seen = append(seen, v) }}
		tc := nxdn.NewTrafficChannel(nil)
		tc.OnFrame = func(f nxdn.TrafficFrame) { delivered++; tr.Frame(f) }
		tc.Process(d, 0)
		return delivered, seen
	}

	// As captured: one VCALL, clear.
	n, seen := run(func([]uint8) {})
	if n != len(ends) || len(seen) != 1 || seen[0].Source != 8814 || seen[0].Cipher != nxdn.CipherClear {
		t.Fatalf("as captured: %d frames, VCALLs %+v; want %d frames and one clear VCALL from 8814 (fixture)", n, seen, len(ends))
	}
	truth := seen[0]

	// The four frames to lose: the VCALL's blocks 1, 0 and the next
	// superframe's 3, 2.
	first, last := k-1, k+2
	for _, tc := range []struct {
		name      string
		delivered int
		mutate    func(d []uint8)
	}{
		// Gone altogether: no FSW, no LICH.
		{"fade", len(ends) - 4, func(d []uint8) {
			r := rand.New(rand.NewSource(3))
			for i := ends[first-1]; i < ends[last]; i++ {
				d[i] = uint8(r.Intn(4))
			}
		}},
		// Framed, their SACCH blocks failing the CRC.
		{"sacch", len(ends), func(d []uint8) {
			r := rand.New(rand.NewSource(4))
			for f := first; f <= last; f++ {
				start := ends[f] - nxdn.AirFrameDibits + nxdn.AirFSWDibits + nxdn.AirLICHDibits
				for i := start; i < start+nxdn.AirSACCHDibits; i++ {
					d[i] = uint8(r.Intn(4))
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, seen := run(tc.mutate)
			if n != tc.delivered {
				t.Fatalf("%d frames delivered, want %d (fixture)", n, tc.delivered)
			}
			for _, v := range seen {
				if v != truth {
					t.Errorf("VCALL %+v assembled across the four missing blocks; the call's VCALL is %+v", v, truth)
				}
			}
		})
	}
}
