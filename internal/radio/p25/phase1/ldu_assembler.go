package phase1

import (
	"fmt"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// LDUDibitCount is the dibit length of a complete LDU on the air:
// 1728 bits / 2 = 864 dibits = 864 C4FM symbols. Used by the
// assembler as the trailing-dibit count from FSW start.
const LDUDibitCount = LDUTotalBits / 2

// LDUSink consumes a complete 1728-bit on-air LDU bit stream
// (one bit per byte, 0/1, MSB-first per dibit). The caller
// passes the LDU into ExtractVoiceFrames / ExtractLCESBlocks /
// ExtractLSDBlocks to get recorder-ready IMBE frames + metadata.
type LDUSink func(ldu []byte)

// DibitSink consumes the raw stream of dibits the receiver
// decodes from IQ, before LDU framing. baseIdx is the absolute
// dibit index of dibits[0] across the stream lifetime —
// monotonically non-decreasing across calls, and reset to 0 by
// Receiver.Reset so a retune produces a fresh baseline. Wire
// this into ControlChannel.Process (which keeps its own
// FSW / NID / TSBK pipeline) to drive the control-channel state
// machine in parallel with — or instead of — the LDU voice path.
type DibitSink func(dibits []uint8, baseIdx int)

// LDUAssembler is a stateful stream consumer that turns a C4FM
// dibit stream (post-demodulation, post-symbol-clock-recovery)
// into complete 1728-bit LDU buffers ready for ExtractVoiceFrames.
//
// The state machine is:
//
//   - awaiting FSW (pending == -1): each incoming dibit slides
//     a 24-dibit window forward; when the window matches
//     FrameSyncWord within `tolerance` dibit positions, the
//     assembler records the FSW-start position and transitions
//     to "collecting".
//   - collecting (pending >= 0): each incoming dibit appends to
//     the buffer; once 864 dibits have arrived since the FSW
//     start, the assembler concatenates them into a 1728-bit
//     byte slice and hands it to the sink. The buffer is
//     compacted (dropping the consumed LDU) and the assembler
//     returns to "awaiting FSW".
//
// The assembler does NOT care about IQ demodulation, status
// symbols, or anything below the dibit layer — it expects the
// caller to have already produced clean {0,1,2,3} dibits via a
// C4FM demodulator + symbol clock recovery. It also doesn't
// know about NID parsing or LDU1 vs LDU2: the sink can inspect
// the emitted bits if it cares.
//
// Not safe for concurrent Process() calls. Instantiate one per
// per-call demod chain.
type LDUAssembler struct {
	sink      LDUSink
	tolerance int
	buf       []uint8
	pending   int // -1 = awaiting FSW; ≥0 = buf-relative FSW start
	// frameLen is the on-air dibit length of the data unit at pending, read
	// from its NID once nidPrefixDibits have arrived; 0 = not read yet,
	// unitNIDError / unitNonVoice when the NID gives no length.
	frameLen int
	// shortFrames / missingDibits count LDUs whose successor's frame sync
	// arrived early, and by how many dibits in total. See FrameSlips.
	shortFrames   int
	missingDibits int
	// tail is how many dibits at the start of buf are the end of the LDU
	// just consumed, kept so a sync straddling that LDU's end is still found.
	tail int
	// afterTerminator is set at the start of the stream and once a TDU or
	// TDULC has gone by, and cleared by the next HDU or LDU. A unit whose NID
	// does not decode there is taken for an LDU only when the next frame sync
	// confirms it (see confirmedAfterTerminator). The start of the stream
	// counts: a voice chain starts at the grant, before the transmitter keys
	// up, and noise ahead of the call can match the frame sync (#1528).
	afterTerminator bool
}

// On-air dibit lengths of the non-LDU data units a voice channel carries
// (TIA-102.BAAA; OP25 p25_framer: HDU 792 bits, TDU 144, TDULC 432). Each is
// a whole number of the LDU's 72-bit status-symbol blocks.
const (
	hduDibitCount   = 792 / 2
	tduDibitCount   = 144 / 2
	tdulcDibitCount = 432 / 2
)

// nidPrefixDibits is how much of a data unit carries its frame sync + NID:
// 48 + 64 bits, plus the status symbol after bit 70 — 114 bits.
const nidPrefixDibits = (LDUFrameSyncBits + LDUNIDBits + 2) / 2

// FrameNIDDibits is the number of dibits, counted from the first frame-sync
// dibit, that ParseFrameNID needs: the 24-dibit sync, the NID and the status
// symbol inside it.
const FrameNIDDibits = nidPrefixDibits

// ParseFrameNID decodes the NID (NAC + DUID) of the data unit whose frame
// sync starts at prefix[0]. prefix must hold at least FrameNIDDibits dibits;
// the status symbol after bit 70 is skipped. The conventional scanner's NAC
// gate reads a channel's NAC with it (#1262).
func ParseFrameNID(prefix []uint8) (NID, error) {
	if len(prefix) < FrameNIDDibits {
		return NID{}, fmt.Errorf("p25/phase1: frame NID needs %d dibits, got %d", FrameNIDDibits, len(prefix))
	}
	bits := framing.DibitsToBits(prefix[:FrameNIDDibits])
	payload := make([]byte, 0, LDUFrameSyncBits+LDUNIDBits)
	payload = append(payload, bits[:LDUStatusInterval]...)
	payload = append(payload, bits[LDUStatusInterval+2:]...)
	nid, _, err := ParseNID(payload[lduNIDOffset : lduNIDOffset+LDUNIDBits])
	return nid, err
}

// frameLen values for a data unit the assembler cannot size from its NID.
const (
	// unitNIDError: the NID did not decode. The unit is taken for an LDU
	// unless the next frame sync arrives too soon for one (see
	// earlyNonLDUSync), or, after a terminator, unless it arrives where
	// an LDU's would (see confirmedAfterTerminator).
	unitNIDError = -1
	// unitNonVoice: a DUID that carries no voice and has no fixed length
	// here, a data PDU or a TSDU. It is skipped.
	unitNonVoice = -2
)

// dataUnitDibits reads the NID that follows a frame sync and returns the data
// unit's on-air length in dibits, or unitNIDError / unitNonVoice.
func dataUnitDibits(prefix []uint8) int {
	nid, err := ParseFrameNID(prefix)
	if err != nil {
		return unitNIDError
	}
	switch nid.DUID {
	case DUIDHeader:
		return hduDibitCount
	case DUIDTerminator:
		return tduDibitCount
	case DUIDTerminatorWithLC:
		return tdulcDibitCount
	case DUIDLogicalLink1, DUIDLogicalLink2:
		return LDUDibitCount
	}
	return unitNonVoice
}

// NewLDUAssembler returns an LDUAssembler that forwards completed
// LDUs to sink. tolerance is the maximum dibit-position mismatch
// allowed when matching the 24-dibit FrameSyncWord; tolerance<0
// uses the SyncDetector default of 4 (one FSW out of every ~64
// captured bursts is statistically expected to land within 4
// mismatches by random chance, so set this lower for cleaner
// signals to reduce false-positives).
func NewLDUAssembler(sink LDUSink, tolerance int) *LDUAssembler {
	if tolerance < 0 {
		tolerance = 4
	}
	return &LDUAssembler{
		sink:      sink,
		tolerance: tolerance,
		buf:       make([]uint8, 0, 2*LDUDibitCount),
		pending:   -1,
		// The start of the stream is treated like the time after a
		// terminator (see afterTerminator).
		afterTerminator: true,
	}
}

// Process feeds a chunk of dibits (0..3) into the assembler. The
// sink callback may be invoked zero or more times during the call
// — once per complete LDU detected in this chunk plus any LDU
// straddling a previous Process call's input.
func (a *LDUAssembler) Process(dibits []uint8) {
	for _, d := range dibits {
		a.buf = append(a.buf, d)
		// Detect FSW only when not already collecting an LDU.
		// Detection happens against the trailing 24 dibits of the
		// buffer — the most recent window.
		if a.pending < 0 && len(a.buf) >= 24 {
			if a.fswMismatch(a.buf[len(a.buf)-24:]) <= a.tolerance {
				a.pending = len(a.buf) - 24
				a.frameLen = 0
				if a.pending < a.tail {
					// The sync began inside the LDU just emitted: it was
					// short by a hole of under 24 dibits (see earlySync).
					a.shortFrames++
					a.missingDibits += a.tail - a.pending
				}
				a.tail = 0
			}
		}
		if a.pending < 0 {
			continue
		}
		have := len(a.buf) - a.pending
		// Read the NID as soon as it has arrived, so a data unit shorter
		// than an LDU doesn't swallow the frame sync of the one after it
		// (#1242: every HDU swallowed its over's first LDU1).
		if a.frameLen == 0 && have >= nidPrefixDibits {
			a.frameLen = dataUnitDibits(a.buf[a.pending : a.pending+nidPrefixDibits])
		}
		// A data PDU (a site sends them on a voice channel too, ahead of the
		// TDULC train) or a TSDU carries no voice and its length is not fixed:
		// hunt for the next frame sync after its NID instead of taking 864
		// dibits for an LDU, which handed it to the sink as voice and counted
		// the sync after it as an IQ hole.
		if a.frameLen == unitNonVoice {
			a.rehunt(a.pending + nidPrefixDibits)
			continue
		}
		// An HDU carries no voice: drop it once complete and hunt for the
		// LDU1 that follows. Handing it to the sink would decode header
		// bits as IMBE frames.
		if a.frameLen == hduDibitCount && have >= hduDibitCount {
			a.afterTerminator = false
			a.consume(a.pending + hduDibitCount)
			continue
		}
		// Emit an LDU-sized window once 864 dibits have been buffered since
		// the FSW start. Terminators are emitted in the same window (the
		// sink's contract is a 1728-bit buffer and it reads only their
		// NID/LC), but only their own length is consumed, and the dibits
		// after them are hunted again for the next frame sync. After a
		// terminator, a unit whose NID did not decode waits for the dibits
		// where the next LDU's frame sync would be.
		need := LDUDibitCount
		if a.frameLen == unitNIDError && a.afterTerminator {
			need = LDUDibitCount + len(FrameSyncWord)
		}
		if have >= need {
			lduStart := a.pending
			if a.frameLen == unitNIDError {
				if d := a.earlyNonLDUSync(lduStart); d > 0 {
					// The next frame sync came too soon for this unit to
					// be an LDU: it is a terminator (most often one of the
					// TDULC train after an over) whose NID did not decode.
					// No voice in it, and no IQ lost.
					a.afterTerminator = true
					a.rehunt(lduStart + d)
					continue
				}
				if a.afterTerminator && !a.confirmedAfterTerminator(lduStart) {
					// After the TDULC train at the end of an over: a last
					// terminator with nothing after it as the carrier
					// drops, or noise that matched the frame sync (#1522).
					// Not voice. Hunt again just past its sync, so a frame
					// sync inside the window is still found.
					a.rehunt(lduStart + len(FrameSyncWord))
					continue
				}
			}
			if a.frameLen == unitNIDError || a.frameLen == LDUDibitCount {
				a.afterTerminator = false
			} else {
				a.afterTerminator = true // a TDU or TDULC
			}
			ldu := framing.DibitsToBits(a.buf[lduStart : lduStart+LDUDibitCount])
			a.sink(ldu)
			n := a.frameLen
			if n <= 0 {
				n = LDUDibitCount
			}
			if n == LDUDibitCount {
				if d := a.earlySync(lduStart); d > 0 {
					// The next frame sync is already inside this window:
					// dibits are missing from this LDU (IQ lost upstream).
					// Hunt again from that sync so the next frame is kept
					// instead of being swallowed with this one's tail.
					a.shortFrames++
					a.missingDibits += LDUDibitCount - d
					rest := append([]uint8(nil), a.buf[lduStart+d:]...)
					a.buf = a.buf[:0]
					a.pending = -1
					a.frameLen = 0
					a.Process(rest)
					continue
				}
				if need > LDUDibitCount {
					// The next frame sync is already buffered (it confirmed
					// this LDU), and the hunt only looks at arriving
					// dibits: hunt the buffered ones again.
					a.rehunt(lduStart + LDUDibitCount)
					continue
				}
				a.consumeKeepTail(lduStart + LDUDibitCount)
				continue
			}
			a.rehunt(lduStart + n)
		}
	}
}

// rehunt drops the first n buffered dibits and hunts for a frame sync in the
// rest, then in the dibits that arrive next.
func (a *LDUAssembler) rehunt(n int) {
	rest := append([]uint8(nil), a.buf[n:]...)
	a.buf = a.buf[:0]
	a.pending = -1
	a.frameLen = 0
	a.Process(rest)
}

// earlyNonLDUSync looks for a frame sync in the first half of the window of a
// unit whose NID did not decode, from the shortest data unit's length (a TDU,
// 72 dibits) up, and returns its offset, or 0 when there is none. An LDU
// followed by a sync that soon would have lost over half its dibits; on air
// the unit is a terminator. A sync in the second half is still read as an IQ
// hole in an LDU (earlySync).
func (a *LDUAssembler) earlyNonLDUSync(start int) int {
	for d := tduDibitCount; d < LDUDibitCount/2; d++ {
		if a.fswMismatch(a.buf[start+d:start+d+24]) <= a.tolerance {
			return d
		}
	}
	return 0
}

// confirmedAfterTerminator reports whether a unit whose NID did not decode,
// arriving after a terminator or as the stream's first unit, is followed by a
// frame sync exactly one LDU later, as an LDU is on the air. At the start of a
// stream the same replay had one such unit: noise ahead of the call matched
// the frame sync one dibit off the call's LDU grid, and 180 ms of noise opened
// the recording (#1528). The caller has buffered those dibits. On
// the reporter's replay of 360 calls from four VHF P25 sites (#1522), 3 such
// units were noise after the TDULC train at the end of a call, as the carrier
// dropped, with no frame sync an LDU's length on. They went to the voice
// path: up to 180 ms of noise ended the call's recording, or made a recording
// of its own. The price: an LDU right after a terminator whose own NID and
// the next unit were both lost is dropped too.
func (a *LDUAssembler) confirmedAfterTerminator(start int) bool {
	at := start + LDUDibitCount
	return a.fswMismatch(a.buf[at:at+len(FrameSyncWord)]) <= a.tolerance
}

// earlySync looks for the NEXT data unit's frame sync inside the LDU window
// starting at start and returns its offset, or 0 when there is none. An LDU is
// always exactly LDUDibitCount dibits on the air, so a sync at offset d < 864
// means 864-d dibits of this LDU never reached the assembler: IQ was dropped
// between the radio and the decoder (#1242 — syncs 790-850 symbols apart).
// Before this check, the 864-dibit window swallowed that sync and the frame
// after a hole was lost too, so every hole cost two LDUs and left no trace.
// Only the second half of the window is searched, and only for a full sync; a
// hole of under 24 dibits leaves a sync straddling the window's end, which
// consumeKeepTail catches.
func (a *LDUAssembler) earlySync(start int) int {
	for d := LDUDibitCount / 2; d+24 <= LDUDibitCount; d++ {
		if a.fswMismatch(a.buf[start+d:start+d+24]) <= a.tolerance {
			return d
		}
	}
	return 0
}

// FrameSlips reports how many LDUs arrived short (the next frame sync came
// early) and the total number of dibits they were missing. One dibit is one
// symbol, 1/4800 s. A non-zero count means the IQ stream has holes upstream of
// the decoder; the audio of those LDUs is damaged whatever the signal level.
// Reset does not clear the counts.
func (a *LDUAssembler) FrameSlips() (shortFrames, missingDibits int) {
	return a.shortFrames, a.missingDibits
}

// consumeKeepTail consumes an LDU of n dibits like consume, but keeps its last
// 23 dibits for the frame-sync hunt only: after a hole of under 24 dibits the
// next sync starts inside them, and dropping them would lose that frame too.
// A sync found there is counted as a slip. A gap-free stream cannot match
// there, so its framing is unchanged.
func (a *LDUAssembler) consumeKeepTail(n int) {
	const keep = 23
	a.consume(n - keep)
	a.tail = keep
}

// consume drops the first n buffered dibits and returns to hunting for a
// frame sync in the dibits that arrive next.
func (a *LDUAssembler) consume(n int) {
	copy(a.buf, a.buf[n:])
	a.buf = a.buf[:len(a.buf)-n]
	a.pending = -1
	a.frameLen = 0
	a.tail = 0
}

// Reset clears the assembler's internal state. Callers invoke
// it on stream re-sync (frame-loss recovery, channel retune,
// CallEnd cleanup) so the next dibit stream starts cleanly
// without a stale FSW match holding over.
func (a *LDUAssembler) Reset() {
	a.buf = a.buf[:0]
	a.pending = -1
	a.frameLen = 0
	a.tail = 0
	a.afterTerminator = true // a fresh stream, as at construction
}

// Buffered returns the number of dibits currently held in the
// assembler's internal buffer. Useful in tests to verify the
// state machine compacts correctly after each emission.
func (a *LDUAssembler) Buffered() int { return len(a.buf) }

// fswMismatch returns the number of dibit positions where the
// supplied 24-dibit window differs from FrameSyncWord. A return
// value > a.tolerance means "no match"; ≤ a.tolerance means
// "match within tolerance". Wrong-length inputs return a value
// guaranteed to exceed any reasonable tolerance.
func (a *LDUAssembler) fswMismatch(window []uint8) int {
	if len(window) != 24 {
		return 24
	}
	var mm int
	for i := range window {
		if window[i] != FrameSyncWord[i] {
			mm++
		}
	}
	return mm
}
