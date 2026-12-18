package nxdn

import (
	"math/rand"
	"testing"
)

// The VCALL superframe is four SACCH blocks counting down 3, 2, 1, 0. A
// block's structure field alone cannot tell the 2/4 block of one
// superframe from the 2/4 block of the next, so when exactly four blocks
// in a row are missing (CRC-6 failures, LICH parity failures or frames the
// framer never found) the countdown resumes "in order" and the assembly
// used to splice the first half of one superframe onto the second half of
// another. The first VCALL of a call is trusted at once, so a splice could
// name a cipher the call does not use: the issue #1261 false-scrambler
// class, which recordings.skip_encrypted turns into a deleted clear
// recording.

var (
	spliceA = VCALLMessage{CallType: 1, Source: 8814, Destination: 7, Cipher: CipherClear}
	spliceB = VCALLMessage{CallType: 1, Source: 1234, Destination: 9, Cipher: CipherScrambler, KeyID: 5}
)

// superframeLICH is an outbound RDCH LICH with an SACCH-superframe USC
// (TS 1-A Table 5.2-1: FCT 10) and no steal; nonSuperframeLICH is the same
// with the non-superframe SACCH USC (FCT 00) and both halves FACCH1.
var (
	superframeLICH    = testLICH(AirRFCtRDCH<<6 | 2<<4 | 3<<2 | 1<<1)
	nonSuperframeLICH = testLICH(AirRFCtRDCH<<6 | 0<<4 | 0<<2 | 1<<1)
)

func testLICH(raw uint8) AirLICH {
	raw |= (raw>>7 ^ raw>>6 ^ raw>>5 ^ raw>>4) & 1
	return ParseAirLICH(lichDibits(raw))
}

// sacchInfo lays out one 26-bit SACCH information block (structure 2 |
// RAN 6 | message 18) plus its CRC-6; badCRC flips a CRC bit so the block
// decodes cleanly through the Viterbi but fails its CRC.
func sacchInfo(structure int, msg []byte, badCRC bool) []byte {
	info := make([]byte, 0, 26)
	info = append(info, byte(structure>>1)&1, byte(structure)&1)
	info = append(info, 0, 0, 0, 0, 0, 1) // RAN 1
	info = append(info, msg...)
	block := AppendSACCHCRC6(info)
	if badCRC {
		block[len(block)-1] ^= 1
	}
	return block
}

// spliceFrames returns superframes A then B as eight consecutive traffic
// frames (indexes 0..7, superframe LICH), with a CRC-6 failure on the
// blocks named in bad.
func spliceFrames(bad map[int]bool) []TrafficFrame {
	var frames []TrafficFrame
	for s, v := range []VCALLMessage{spliceA, spliceB} {
		msg := vcallBits(v)
		for i := 0; i < 4; i++ {
			k := 4*s + i
			frames = append(frames, TrafficFrame{
				Index: uint64(k),
				LICH:  superframeLICH,
				SACCH: EncodeSACCH(sacchInfo(SACCHStructureFirst-i, msg[i*SACCHMessageBits:(i+1)*SACCHMessageBits], bad[k])),
			})
		}
	}
	return frames
}

func trackerVCALLs(frames []TrafficFrame) (*VoiceCipherTracker, []VCALLMessage) {
	var seen []VCALLMessage
	tr := &VoiceCipherTracker{OnVCALL: func(v VCALLMessage) { seen = append(seen, v) }}
	for _, f := range frames {
		tr.Frame(f)
	}
	return tr, seen
}

// A3, A2 decode; A1, A0, B3, B2 fail their CRC; B1, B0 decode. The four
// CRC failures must break the assembly, not be skipped over.
func TestVoiceCipherTrackerCRCFailuresDoNotSpliceSuperframes(t *testing.T) {
	frames := spliceFrames(map[int]bool{2: true, 3: true, 4: true, 5: true})
	tr, seen := trackerVCALLs(frames)
	if tr.SACCHOK != 4 || tr.SACCHFail != 4 {
		t.Fatalf("sacch ok=%d fail=%d, want 4/4 (fixture)", tr.SACCHOK, tr.SACCHFail)
	}
	if len(seen) != 0 || tr.HaveVCALL || tr.Superframes != 0 {
		t.Errorf("assembled %d superframe(s), VCALLs %+v from A3 A2 + B1 B0 across four CRC failures; want none", tr.Superframes, seen)
	}

	// Control: with no failures both superframes decode, A first.
	_, seen = trackerVCALLs(spliceFrames(nil))
	if len(seen) != 1 || seen[0] != spliceA {
		t.Errorf("clean superframes: OnVCALL saw %+v, want only %+v (B confirms nothing on its own)", seen, spliceA)
	}
}

// The same splice when the four middle frames never reach the tracker
// (lost before the SACCH: LICH failure or no FSW): only Lost says so.
func TestVoiceCipherTrackerLostFramesDoNotSpliceSuperframes(t *testing.T) {
	all := spliceFrames(nil)
	frames := []TrafficFrame{all[0], all[1], all[6], all[7]}
	frames[2].Index, frames[3].Index = 2, 3 // Index counts delivered frames only
	frames[2].Lost = 4
	tr, seen := trackerVCALLs(frames)
	if len(seen) != 0 || tr.HaveVCALL || tr.Superframes != 0 {
		t.Errorf("assembled %d superframe(s), VCALLs %+v across four lost frames; want none", tr.Superframes, seen)
	}
}

// A non-superframe SACCH (LICH USC "SACCH (Non-Superframe Structure)",
// TS 1-A Table 5.2-1) carries structure 00 = "single SACCH" (Table 6.3-2),
// not a 4/4 block: it must not complete a superframe, and it carries no
// superframe position, so it must not move the scrambler phase either.
func TestVoiceCipherTrackerIgnoresNonSuperframeSACCH(t *testing.T) {
	all := spliceFrames(nil)
	single := TrafficFrame{
		Index: 3,
		LICH:  nonSuperframeLICH,
		SACCH: EncodeSACCH(sacchInfo(0, vcallBits(spliceB)[3*SACCHMessageBits:], false)),
	}
	tr, seen := trackerVCALLs([]TrafficFrame{all[0], all[1], all[2], single})
	if len(seen) != 0 || tr.Superframes != 0 {
		t.Errorf("a single SACCH completed A3 A2 A1 into %d superframe(s), VCALLs %+v; want none", tr.Superframes, seen)
	}

	// Phase: superframe A fixes sfStart = 0; a single SACCH two frames
	// later must leave it there.
	tr, _ = trackerVCALLs(all[:4])
	single.Index = 5
	tr.Frame(single)
	if !tr.Aligned() || tr.sfStart != 0 {
		t.Errorf("after a single SACCH at frame 5: aligned=%v sfStart=%d, want superframe A's 0", tr.Aligned(), tr.sfStart)
	}
}

// End to end through the traffic channel: the four middle frames of the
// air stream are lost, once as LICH parity failures (framer still in
// lock) and once as noise (framer loses lock and re-acquires).
func TestTrafficChannelLostFramesDoNotSpliceSuperframes(t *testing.T) {
	for _, mode := range []string{"lich", "noise"} {
		t.Run(mode, func(t *testing.T) {
			r := rand.New(rand.NewSource(11))
			stream := noiseDibits(r, 33)
			for k, f := range spliceFrames(nil) {
				air := airFrameWithSACCH(t, r, f.SACCH)
				if k >= 2 && k <= 5 {
					switch mode {
					case "lich":
						air[AirFSWDibits] ^= 2 // RFCT MSB: parity fails
					case "noise":
						air = noiseDibits(r, AirFrameDibits)
					}
				}
				stream = append(stream, air...)
			}
			stream = append(stream, noiseDibits(r, 50)...)

			var seen []VCALLMessage
			var lost []uint64
			tr := &VoiceCipherTracker{OnVCALL: func(v VCALLMessage) { seen = append(seen, v) }}
			tc := NewTrafficChannel(nil)
			tc.OnFrame = func(f TrafficFrame) {
				lost = append(lost, f.Lost)
				tr.Frame(f)
			}
			for i := 0; i < len(stream); i += 41 {
				tc.Process(stream[i:min(i+41, len(stream))], i)
			}
			if want := []uint64{0, 0, 4, 0}; !equalU64(lost, want) {
				t.Fatalf("delivered frames' Lost = %v, want %v", lost, want)
			}
			if len(seen) != 0 || tr.Superframes != 0 {
				t.Errorf("assembled %d superframe(s), VCALLs %+v across four lost frames; want none", tr.Superframes, seen)
			}
		})
	}
}

// Lost counts frames from stream distance, so a symbol slip (the next FSW
// a dibit early or late) is not a loss, and the first frame after Reset
// reports one.
func TestTrafficChannelLostIgnoresSlipAndMarksReset(t *testing.T) {
	r := rand.New(rand.NewSource(12))
	f1, _ := EncodeAirVoiceFrame(randPayloads(r))
	f2, _ := EncodeAirVoiceFrame(randPayloads(r))
	f3, _ := EncodeAirVoiceFrame(randPayloads(r))
	stream := append(noiseDibits(r, 20), f1...)
	stream = append(stream, f2[1:]...)                           // one dibit early
	stream = append(append(stream, noiseDibits(r, 1)...), f3...) // one late
	var lost []uint64
	tc := NewTrafficChannel(nil)
	tc.OnFrame = func(f TrafficFrame) { lost = append(lost, f.Lost) }
	tc.Process(stream, 0)
	tc.Reset()
	tc.Process(append(noiseDibits(r, 15), f1...), len(stream))
	if want := []uint64{0, 0, 0, 1}; !equalU64(lost, want) {
		t.Fatalf("Lost = %v, want %v", lost, want)
	}
}

// airFrameWithSACCH is EncodeAirVoiceFrame (superframe LICH, no steal)
// with the given 60 SACCH channel bits written in.
func airFrameWithSACCH(t *testing.T, r *rand.Rand, sacch []byte) []uint8 {
	t.Helper()
	air, err := EncodeAirVoiceFrame(randPayloads(r))
	if err != nil {
		t.Fatal(err)
	}
	post := air[AirFSWDibits:]
	DescrambleAir(post)
	for k := 0; k < AirSACCHDibits; k++ {
		post[AirLICHDibits+k] = sacch[2*k]<<1 | sacch[2*k+1]
	}
	DescrambleAir(post)
	return air
}

func equalU64(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
