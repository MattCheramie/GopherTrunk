package composer

import (
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
)

// p25p1EncState is a P25 Phase 1 transmission's encryption state as its
// LDU2 Encryption Syncs name it. ALGID 0x80 is clear (TIA-102.AABF-D §7.4).
type p25p1EncState struct {
	encrypted bool
	alg       uint8
	key       uint16
}

func p25p1EncStateOf(es phase1.EncryptionSync) p25p1EncState {
	if !es.Encrypted() {
		return p25p1EncState{}
	}
	return p25p1EncState{encrypted: true, alg: es.AlgorithmID, key: es.KeyID}
}

// same compares two states; every clear state is the same state.
func (a p25p1EncState) same(b p25p1EncState) bool {
	if !a.encrypted && !b.encrypted {
		return true
	}
	return a == b
}

// p25p1EncTracker follows one voice chain's encryption state across the
// transmissions it carries. A clear transmission can follow an encrypted
// one on the same chain (a reply within hang time, a mixed talkgroup, a
// conventional channel), so the state is per transmission, not per call:
//
//   - reset() at a terminator: the next transmission's first decoded ES
//     is trusted at once, as the first ES of a call always was.
//   - Inside a transmission (a terminator can be missed) a different
//     state is confirmed only by two consecutive agreeing ES. One ES
//     never flips a running transmission: an RS-valid ES from another
//     transmission or a mis-correction would otherwise stop a decrypt,
//     un-mute ciphertext, or make the recorder delete a clear file.
//
// observe reports whether to publish the confirmed state: the call's first
// one, every change, and, when the recording rolls per transmission
// (perTransmission), the first one of every transmission so each file
// learns its own state. Not safe for concurrent use; one per chain, on the
// chain goroutine.
type p25p1EncTracker struct {
	perTransmission bool
	pub             p25p1EncState // last state published
	havePub         bool
	cur             p25p1EncState // confirmed state of the transmission in progress
	fresh           bool          // no ES accepted since the last reset
	cand            p25p1EncState // a different state seen in the last ES
	candN           int
}

func newP25p1EncTracker(perTransmission bool) *p25p1EncTracker {
	return &p25p1EncTracker{perTransmission: perTransmission, fresh: true}
}

// reset marks the end of a transmission.
func (t *p25p1EncTracker) reset() {
	t.fresh = true
	t.candN = 0
}

// current is the confirmed state of the transmission in progress (the
// previous one's until the first ES after a reset).
func (t *p25p1EncTracker) current() p25p1EncState { return t.cur }

// observe takes one valid ES's state and reports whether to publish it.
func (t *p25p1EncTracker) observe(s p25p1EncState) (publish bool) {
	first := false
	switch {
	case t.fresh:
		t.fresh = false
		t.candN = 0
		t.cur = s
		first = true
	case t.cur.same(s):
		t.candN = 0
		return false
	default:
		if t.candN > 0 && t.cand.same(s) {
			t.candN++
		} else {
			t.cand, t.candN = s, 1
		}
		if t.candN < 2 {
			return false
		}
		t.candN = 0
		t.cur = s
	}
	if t.havePub && t.cur.same(t.pub) && !(first && t.perTransmission) {
		return false
	}
	t.pub, t.havePub = t.cur, true
	return true
}
