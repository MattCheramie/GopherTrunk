package trunking

import "time"

// A P25 control channel repeats a call's grant for as long as the call is
// up, and the repeats are mostly the update form, which carries no service
// options: such a grant looks clear whatever the call is. Before issue
// #1475 the engine kept no record of a call the encrypted-call policy had
// ended, so each repeat started the same transmission again as a new call,
// and the next encryption sync ended it again about 0.4 s later. One
// encrypted transmission became a string of short calls in the call log,
// and in metadata mode the voice SDR was held for nearly all of it.
//
// The engine now remembers a transmission it has found to be encrypted,
// for a few seconds, by system, talkgroup, timeslot and frequency. A grant
// that matches is not followed, unless it shows a different transmission:
//
//   - it names another radio than the one that was transmitting;
//   - it says the call is clear in a form that carries service options,
//     and the control channel has not already said that about a
//     transmission the voice channel then showed to be encrypted;
//   - it is an emergency grant, which bypasses the policy as it bypasses
//     lockout and the scan list;
//   - it is on another frequency or timeslot, which is another channel
//     assignment and so another transmission.
//
// The memory is not refreshed by the repeats it skips. When it runs out
// the next grant is followed again, which is what picks up a clear reply
// that none of the rules above announced. OP25 handles an encrypted
// talkgroup the same way (tk_p25.py: a talkgroup found encrypted is
// skipped for TGID_SKIP_TIME = 4.0 s, then looked at again).

// defaultEncryptedRecheck is how long a transmission found to be encrypted
// is remembered when trunking.systems[].encrypted_calls.recheck_ms is
// unset. It is OP25's skip time for an encrypted talkgroup.
const defaultEncryptedRecheck = 4 * time.Second

// encryptedMemoryProtocol reports whether the memory applies to a
// protocol's grants. It is P25 only: that is where the grant form without
// service options is known to repeat, and where the field data that showed
// the problem came from. A protocol that grants once per transmission must
// stay out, or a radio's next over within the window would never be
// looked at.
func encryptedMemoryProtocol(protocol string) bool {
	return protocol == "p25" || protocol == "p25-phase2"
}

// encryptedCallKey names the logical call a memory entry is about, the
// same identity HandleGrant matches an active call by.
type encryptedCallKey struct {
	system string
	group  uint32
	slot   uint8
}

// encryptedCallMemory is what the engine keeps about one transmission it
// found to be encrypted.
type encryptedCallMemory struct {
	freq uint32
	// source is the radio that was transmitting, 0 when it was never
	// learned.
	source uint32
	// claimedClear is set when the call was started from a grant that said
	// "clear" in a form that carries service options. The voice channel
	// showed otherwise, so the same statement about the same radio is not
	// believed again inside the window.
	claimedClear bool
	until        time.Time
}

// encRecheckFor returns how long a transmission found encrypted is
// remembered on system: the configured window, defaultEncryptedRecheck
// when none is set, 0 when the system turned the memory off. Read-only
// after NewEngine.
func (e *Engine) encRecheckFor(system string) time.Duration {
	d, ok := e.encRechecks[system]
	switch {
	case !ok || d == 0:
		return defaultEncryptedRecheck
	case d < 0:
		return 0
	}
	return d
}

// rememberEncrypted records that the transmission g describes is
// encrypted and is not being followed. claimedClear is the claim the
// control channel made when the call was started (see
// encryptedCallMemory). A grant on a protocol the memory does not cover,
// one without a talkgroup, and one on a system that turned the memory
// off record nothing.
func (e *Engine) rememberEncrypted(g Grant, claimedClear bool) {
	if !encryptedMemoryProtocol(g.Protocol) || g.GroupID == 0 || g.FrequencyHz == 0 {
		return
	}
	window := e.encRecheckFor(g.System)
	if window <= 0 {
		return
	}
	now := e.now()
	key := encryptedCallKey{system: g.System, group: g.GroupID, slot: g.Timeslot}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.encSeen == nil {
		e.encSeen = make(map[encryptedCallKey]encryptedCallMemory)
	}
	for k, m := range e.encSeen {
		if !now.Before(m.until) {
			delete(e.encSeen, k)
		}
	}
	m := encryptedCallMemory{
		freq:         g.FrequencyHz,
		source:       g.SourceID,
		claimedClear: claimedClear,
		until:        now.Add(window),
	}
	// A grant that only repeats what is already remembered must not lose
	// what the earlier one established: the radio's ID, and the fact that
	// the control channel's "clear" was wrong.
	if old, ok := e.encSeen[key]; ok && old.freq == m.freq {
		if m.source == 0 {
			m.source = old.source
		}
		if old.claimedClear && (m.source == old.source || old.source == 0) {
			m.claimedClear = true
		}
	}
	e.encSeen[key] = m
}

// forgetEncrypted drops what is remembered about g's call. Called when a
// call for it starts: whatever that call shows replaces the memory.
func (e *Engine) forgetEncrypted(g Grant) {
	e.mu.Lock()
	delete(e.encSeen, encryptedCallKey{system: g.System, group: g.GroupID, slot: g.Timeslot})
	e.mu.Unlock()
}

// encryptedRepeat reports whether g repeats a transmission the engine has
// already found to be encrypted and should therefore not be followed. The
// rules are in the comment at the top of this file.
func (e *Engine) encryptedRepeat(g Grant) (repeat bool, left time.Duration) {
	if g.GroupID == 0 || g.Emergency || !encryptedMemoryProtocol(g.Protocol) {
		return false, 0
	}
	now := e.now()
	key := encryptedCallKey{system: g.System, group: g.GroupID, slot: g.Timeslot}
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.encSeen[key]
	if !ok {
		return false, 0
	}
	if !now.Before(m.until) {
		delete(e.encSeen, key)
		return false, 0
	}
	if m.freq != g.FrequencyHz {
		return false, 0
	}
	if m.source != 0 && g.SourceID != 0 && g.SourceID != m.source {
		return false, 0
	}
	if g.ServiceOptionsKnown && !g.Encrypted && !m.claimedClear {
		return false, 0
	}
	return true, m.until.Sub(now)
}
