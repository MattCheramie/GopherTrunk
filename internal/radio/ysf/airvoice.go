package ysf

import (
	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
	"github.com/MattCheramie/GopherTrunk/internal/voice/imbe"
)

// The two voice modes beside V/D mode 2 (issue #1261). Neither has been
// decoded from a real transmission here; the layouts are held to the
// reference decoders and, for Voice FR, to OP25's own encoder.

// V/D mode 1 (FICH data type 0): the 360 payload dibits are five sections of
// a 36-dibit DCH followed by a 36-dibit VCH (dsdcc DSDYSF::processVD1,
// DSD-FME ysf.c "V/D Mode Type 1"). A VCH is the vocoder chip's own 72-bit
// AMBE+2 3600x2450 frame, with the interleave and FEC DMR and NXDN carry
// (both references walk it with the DMR rW..rZ schedule), and unlike a
// V/D mode 2 VCH it is neither repeated nor whitened.
const (
	vd1VCHs          = 5
	vd1SectionDibits = 72
	vd1VCHDibits     = 36
	vd1FirstVCHDibit = 36
)

// VD1Frame is one decoded V/D mode 1 voice frame.
type VD1Frame struct {
	// Info is the 49-bit AMBE+2 payload, one bit per byte, in the order
	// DecodeVD2Voice gives it (C0 ‖ C1 ‖ C2 ‖ C3): the recorder's
	// "ambe2-dmr" vocoder renders both.
	Info []byte
	// Corrected counts the bit errors the frame's two Golay words
	// corrected.
	Corrected int
}

// DecodeVD1Voice extracts the five voice frames of a V/D mode 1 frame from
// its 360 payload dibits (the dibits after the sync and FICH).
func DecodeVD1Voice(payload []uint8) []VD1Frame {
	if len(payload) < PayloadDibits {
		return nil
	}
	out := make([]VD1Frame, 0, vd1VCHs)
	var bits [2 * vd1VCHDibits]byte
	for j := 0; j < vd1VCHs; j++ {
		off := vd1FirstVCHDibit + j*vd1SectionDibits
		for k, d := range payload[off : off+vd1VCHDibits] {
			bits[2*k] = d >> 1 & 1
			bits[2*k+1] = d & 1
		}
		info, errs, err := dmrvoice.DecodeAMBEFrame(bits[:])
		if err != nil {
			continue
		}
		out = append(out, VD1Frame{Info: info, Corrected: errs})
	}
	return out
}

// Voice Full Rate (FICH data type 3, the radios' "VW" mode): the payload is
// five 144-bit IMBE 7200x4400 frames back to back, the frame P25 Phase 1
// carries (four Golay(23,12) words, three Hamming(15,11) words, seven bare
// bits, the last six FEC words scrambled from the first), under System
// Fusion's own interleave. The first frame of a transmission (FICH FT 1,
// FN 0) is the "sub header": a 180-dibit DCH, 36 reserved dibits, and only
// two voice frames, in the places of the last two (MMDVMHost
// CYSFPayload::processVoiceFRModeAudio2, dsdcc processVFRSubHeader).
const (
	vfrVCHs           = 5
	vfrVCHDibits      = 72
	vfrSubHeaderFirst = 3 // the sub header frame keeps VCHs 3 and 4
)

// vfrVectorBit maps on-air bit a of a Voice FR VCH (0..143, in transmission
// order) to its place in the IMBE frame laid out word after word, each
// word's first-sent data bit first: u_0 at 0..22, u_1 at 23..45, u_2 at
// 46..68, u_3 at 69..91, u_4 at 92..106, u_5 at 107..121, u_6 at 122..136,
// u_7 at 137..143.
//
// The interleave writes the 144 bits into 12 rows of 12: the first six bits
// of a row go to six 24-bit columns in order, the last six to the same
// columns one place further down, pairs swapped. It is the generator of the
// table three references carry: dsdcc's DSDYSF::m_vfrInterleave in this
// direction, OP25's ysf_permutation and YSF2P25's IMBE_INTERLEAVE in the
// other (checked entry by entry; TestVFRInterleaveMatchesTheReferences
// holds a transcription of each).
func vfrVectorBit(a int) int {
	row, col := a/12, a%12
	if col < 6 {
		return 24*col + 2*row
	}
	return 24*((col-6)^1) + 2*row + 1
}

// vfrWords lists the IMBE frame's words as (offset, length), in the
// word-after-word layout vfrVectorBit targets.
var vfrWords = [8][2]int{{0, 23}, {23, 23}, {46, 23}, {69, 23}, {92, 15}, {107, 15}, {122, 15}, {137, 7}}

// VFRFrame is one decoded Voice FR voice frame.
type VFRFrame struct {
	// Frame is the 11-byte IMBE frame (88 information bits, MSB first), as
	// P25 Phase 1 voice reaches the recorder's "imbe" vocoder.
	Frame []byte
	// Corrected counts the bit errors the frame's FEC words corrected.
	Corrected int
	// Uncorrectable is set when a word was beyond its code's reach; Frame
	// then holds the best effort.
	Uncorrectable bool
}

// DecodeVFRVoice extracts the voice frames of a Voice FR frame from its 360
// payload dibits: five, or the last two when subHeader says the frame is a
// transmission's first (FICH FT 1 and FN 0, see VFRSubHeader).
func DecodeVFRVoice(payload []uint8, subHeader bool) []VFRFrame {
	if len(payload) < PayloadDibits {
		return nil
	}
	first := 0
	if subHeader {
		first = vfrSubHeaderFirst
	}
	out := make([]VFRFrame, 0, vfrVCHs-first)
	for j := first; j < vfrVCHs; j++ {
		vch := payload[j*vfrVCHDibits : (j+1)*vfrVCHDibits]
		// Undo the interleave into the references' word-after-word
		// layout, then turn each word round: the imbe package indexes a
		// word by codeword column, its first-sent bit in the highest.
		var ref, vec [imbe.ChannelBits]byte
		for k, d := range vch {
			ref[vfrVectorBit(2*k)] = d >> 1 & 1
			ref[vfrVectorBit(2*k+1)] = d & 1
		}
		for _, w := range vfrWords {
			off, n := w[0], w[1]
			for c := 0; c < n; c++ {
				vec[off+c] = ref[off+n-1-c]
			}
		}
		frame, errs, err := imbe.DecodeVectorsToFrame(vec[:])
		if frame == nil {
			continue
		}
		if errs < 0 {
			errs = 0
		}
		out = append(out, VFRFrame{Frame: frame, Corrected: errs, Uncorrectable: err != nil})
	}
	return out
}

// VFRSubHeader reports whether a Voice FR frame with this FICH is the sub
// header frame, which carries two voice frames instead of five: frame 0 of
// a frame total of 1, the first communications frame after the header
// (MMDVMHost CYSFControl: "the first packet after the header is odd").
func VFRSubHeader(f AirFICH) bool {
	return f.FI == AirFIComms && f.DT == AirDTVoiceFR && f.FT == 1 && f.FN == 0
}

// airFiller fills dibits [from, to) of a payload with a fixed pattern that
// looks like data (the whitening bytes), for the parts of a synthetic frame
// its decoder does not read. Left zero they would be a long run of one
// symbol, which no radio sends and which the YSF receiver's symbol level
// tracking takes for the signal's level (see EncodeVD2Voice).
func airFiller(payload []uint8, from, to int) {
	for n := 2 * from; n < 2*to; n++ {
		b := vd2Whitening[(n/8)%len(vd2Whitening)] >> uint(7-n%8) & 1
		payload[n/2] |= b << uint(1-n%2)
	}
}

// EncodeVD1Voice builds the 360 payload dibits of a V/D mode 1 frame from
// five 49-bit vocoder payloads; the data channels between them carry a
// fixed filler. It is the test-side inverse of DecodeVD1Voice.
func EncodeVD1Voice(infos [vd1VCHs][]byte) ([]uint8, error) {
	payload := make([]uint8, PayloadDibits)
	for j := 0; j < vd1VCHs; j++ {
		airFiller(payload, j*vd1SectionDibits, j*vd1SectionDibits+vd1FirstVCHDibit)
	}
	for j, info := range infos {
		bits, err := dmrvoice.EncodeAMBEFrame(info)
		if err != nil {
			return nil, err
		}
		off := vd1FirstVCHDibit + j*vd1SectionDibits
		for k := 0; k < vd1VCHDibits; k++ {
			payload[off+k] = bits[2*k]<<1 | bits[2*k+1]
		}
	}
	return payload, nil
}

// EncodeVFRVoice builds the 360 payload dibits of a Voice FR frame from five
// 11-byte IMBE frames. With subHeader only the last two are placed, where
// the first frame of a transmission keeps its two; the dibits ahead of them
// carry a fixed filler. It is the test-side inverse of DecodeVFRVoice, and
// is held to OP25's encoder by TestEncodeVFRVoiceMatchesOP25Encoder.
func EncodeVFRVoice(frames [vfrVCHs][]byte, subHeader bool) ([]uint8, error) {
	payload := make([]uint8, PayloadDibits)
	first := 0
	if subHeader {
		first = vfrSubHeaderFirst
		airFiller(payload, 0, first*vfrVCHDibits)
	}
	for j := first; j < vfrVCHs; j++ {
		frame := frames[j]
		if len(frame) != imbe.InfoBits/8 {
			return nil, imbe.ErrChannelLength
		}
		info := make([]byte, imbe.InfoBits)
		for i := range info {
			info[i] = frame[i/8] >> uint(7-i%8) & 1
		}
		vec, err := imbe.EncodeChannel(info)
		if err != nil {
			return nil, err
		}
		if vec, err = imbe.Scramble(vec); err != nil {
			return nil, err
		}
		var ref [imbe.ChannelBits]byte
		for _, w := range vfrWords {
			off, n := w[0], w[1]
			for c := 0; c < n; c++ {
				ref[off+n-1-c] = vec[off+c]
			}
		}
		for a := 0; a < imbe.ChannelBits; a++ {
			d := j*vfrVCHDibits + a/2
			payload[d] |= ref[vfrVectorBit(a)] << uint(1-a%2)
		}
	}
	return payload, nil
}
