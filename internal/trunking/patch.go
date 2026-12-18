package trunking

import (
	"sort"
	"sync"
	"time"
)

// PatchGroup associates a P25 super-group / dynamic-regroup talkgroup
// with the member talkgroups merged into it. A patch makes the member
// groups share one RF channel, so a call on the super-group physically
// IS the members' traffic — "following" a patch means attributing the
// call to every member, not retuning.
type PatchGroup struct {
	// System is the trunking system that announced the patch ("" for a
	// registry fed before systems were stamped).
	System     string    `json:"system,omitempty"`
	Protocol   string    `json:"protocol,omitempty"`
	SuperGroup uint32    `json:"super_group"`
	Members    []uint32  `json:"members"`
	Vendor     string    `json:"vendor"` // "motorola" | "harris"
	UpdatedAt  time.Time `json:"updated_at"`
}

// Patch is the events.KindPatch payload — a patch add or cancel a
// trunked system announced.
type Patch struct {
	System     string
	Protocol   string
	SuperGroup uint32
	Members    []uint32
	Vendor     string
	Add        bool // true = patch now active, false = patch cancelled
	At         time.Time
}

// A patch stays in the registry only while the system keeps announcing
// it. TIA-102.AABH §3.2.1 has the RFSS repeat MOT_GRG_ADD_CMD more often
// than Tgrp_rgrp, the time after which a radio that has not heard it
// leaves the supergroup, so an add that stops repeating means the patch
// is over even when no MOT_GRG_DEL_CMD was heard (a site that ends it
// another way, or a delete lost to a bad block). GT used to keep such a
// patch until restart: later grants on the supergroup ID carried the old
// members and passed the scan-list gate on them (#1532).
//
// Tgrp_rgrp's value is not known here, so the registry learns each
// patch's repeat interval instead: a member lives for patchGapFactor
// times the longest interval seen between two adds naming it, and never
// less than patchMinTTL.
const (
	// patchMinTTL is how long a member lives after the add that last
	// named it before a repeat interval is known, and the least it lives
	// after one is.
	patchMinTTL = 60 * time.Second
	// patchGapFactor is how many repeat intervals may pass without an
	// add before a member expires: a missed TSBK or two is not an end.
	patchGapFactor = 3
	// patchMaxLearnGap is the longest interval between two adds that is
	// taken as the repeat interval. A longer one is a control channel
	// that went unheard (a hunt, a lost lock), not the system's cadence;
	// learning it would keep a dead patch for a long time.
	patchMaxLearnGap = 5 * time.Minute
	// patchForget is how long the registry remembers an expired member
	// (and its repeat interval) for. A patch whose adds come back within
	// it carries on with what was learned; the interval between its last
	// add and the new one is learned too, so a system that repeats more
	// slowly than patchMinTTL expires a patch once, not every time.
	patchForget = 30 * time.Minute
)

// patchTTL is how long a member, or a patch announced with no members,
// lives after its last add, given the longest repeat interval seen.
func patchTTL(maxGap time.Duration) time.Duration {
	if ttl := patchGapFactor * maxGap; ttl > patchMinTTL {
		return ttl
	}
	return patchMinTTL
}

// patchRefresh is the last add naming a member (or a patch) and the
// longest learnable interval seen between two such adds.
type patchRefresh struct {
	last   time.Time
	maxGap time.Duration
}

func (p *patchRefresh) seen(at time.Time) {
	if gap := at.Sub(p.last); !p.last.IsZero() && gap > 0 && gap <= patchMaxLearnGap && gap > p.maxGap {
		p.maxGap = gap
	}
	if at.After(p.last) {
		p.last = at
	}
}

func (p *patchRefresh) liveAt(now time.Time) bool {
	return now.Sub(p.last) <= patchTTL(p.maxGap)
}

// patchEntry is one supergroup the registry knows. An add merges its
// members in: MOT_GRG_ADD_CMD carries up to three, so a patch with more
// is sent as several adds, and each one names only part of it.
type patchEntry struct {
	group   PatchGroup // System, Protocol, SuperGroup, Vendor, UpdatedAt
	refresh patchRefresh
	members map[uint32]*patchRefresh
	order   []uint32 // members in the order first named
	live    bool     // the entry was active when last looked at
}

// liveMembers returns the members still being announced, in the order
// first named.
func (e *patchEntry) liveMembers(now time.Time) []uint32 {
	var out []uint32
	for _, m := range e.order {
		if r := e.members[m]; r != nil && r.liveAt(now) {
			out = append(out, m)
		}
	}
	return out
}

// active reports whether the patch is still announced: one of its members
// is, or, for a patch announced with no members (a Harris regroup), the
// patch itself is.
func (e *patchEntry) active(now time.Time) bool {
	if len(e.members) == 0 {
		return e.refresh.liveAt(now)
	}
	for _, r := range e.members {
		if r.liveAt(now) {
			return true
		}
	}
	return false
}

// PatchExpiry reports a patch that stopped being announced: its
// supergroup and the members it had when it was last active.
type PatchExpiry struct {
	Group  PatchGroup
	Silent time.Duration // time since the last add
}

// PatchRegistry is a thread-safe live table of active patch groups
// keyed by super-group. The engine maintains one and consults it when
// dispatching grants so a call on a patched super-group is attributed
// to its member talkgroups.
type PatchRegistry struct {
	mu     sync.Mutex
	now    func() time.Time
	groups map[uint32]*patchEntry
	// OnExpire, when set, is called (outside the registry's lock) for each
	// patch found to have stopped being announced.
	OnExpire func(PatchExpiry)
}

// NewPatchRegistry returns an empty registry on the wall clock.
func NewPatchRegistry() *PatchRegistry {
	return NewPatchRegistryClock(time.Now)
}

// NewPatchRegistryClock returns an empty registry that reads the time
// from now (the engine's clock, so tests can move it).
func NewPatchRegistryClock(now func() time.Time) *PatchRegistry {
	if now == nil {
		now = time.Now
	}
	return &PatchRegistry{now: now, groups: make(map[uint32]*patchEntry)}
}

// Apply records an add: a new patch, or more members of a known one. A
// known member is refreshed; nothing is removed (an add only ever adds).
// pg.UpdatedAt is the time of the add; zero means now.
func (r *PatchRegistry) Apply(pg PatchGroup) {
	at := pg.UpdatedAt
	r.mu.Lock()
	if at.IsZero() {
		at = r.now()
		pg.UpdatedAt = at
	}
	e := r.groups[pg.SuperGroup]
	if e == nil {
		e = &patchEntry{members: make(map[uint32]*patchRefresh)}
		r.groups[pg.SuperGroup] = e
	}
	e.group = PatchGroup{System: pg.System, Protocol: pg.Protocol, SuperGroup: pg.SuperGroup, Vendor: pg.Vendor, UpdatedAt: at}
	e.refresh.seen(at)
	for _, m := range pg.Members {
		mr := e.members[m]
		if mr == nil {
			mr = &patchRefresh{}
			e.members[m] = mr
			e.order = append(e.order, m)
		}
		mr.seen(at)
	}
	// Live from what the add refreshed: an add naming no members does not
	// bring back a patch whose members have all expired.
	if e.active(at) {
		e.live = true
	}
	expired := r.sweepLocked(r.now())
	r.mu.Unlock()
	r.report(expired)
}

// Delete removes a patch group by its super-group address, and forgets
// it: a later add of the same supergroup is a new patch.
func (r *PatchRegistry) Delete(superGroup uint32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.groups, superGroup)
}

// MembersOf returns a copy of the member talkgroups of the patch keyed
// by group, or nil if group is not an active super-group.
func (r *PatchRegistry) MembersOf(group uint32) []uint32 {
	r.mu.Lock()
	now := r.now()
	expired := r.sweepLocked(now)
	var out []uint32
	if e := r.groups[group]; e != nil && e.live {
		out = e.liveMembers(now)
	}
	r.mu.Unlock()
	r.report(expired)
	return out
}

// Active returns a snapshot of every active patch group, each with the
// members still being announced, ordered by supergroup.
func (r *PatchRegistry) Active() []PatchGroup {
	r.mu.Lock()
	now := r.now()
	expired := r.sweepLocked(now)
	out := make([]PatchGroup, 0, len(r.groups))
	for _, e := range r.groups {
		if !e.live {
			continue
		}
		pg := e.group
		pg.Members = e.liveMembers(now)
		out = append(out, pg)
	}
	r.mu.Unlock()
	r.report(expired)
	sort.Slice(out, func(i, j int) bool { return out[i].SuperGroup < out[j].SuperGroup })
	return out
}

// sweepLocked marks patches that stopped being announced, forgets members
// and patches not refreshed for patchForget, and returns the patches that
// went from active to expired in this sweep.
func (r *PatchRegistry) sweepLocked(now time.Time) []PatchExpiry {
	var out []PatchExpiry
	for super, e := range r.groups {
		for m, mr := range e.members {
			if now.Sub(mr.last) > patchForget {
				delete(e.members, m)
			}
		}
		if len(e.members) != len(e.order) {
			kept := e.order[:0]
			for _, m := range e.order {
				if e.members[m] != nil {
					kept = append(kept, m)
				}
			}
			e.order = kept
		}
		if e.live && !e.active(now) {
			e.live = false
			pg := e.group
			pg.Members = append([]uint32(nil), e.order...)
			out = append(out, PatchExpiry{Group: pg, Silent: now.Sub(e.refresh.last)})
		}
		if !e.live && now.Sub(e.refresh.last) > patchForget {
			delete(r.groups, super)
		}
	}
	return out
}

func (r *PatchRegistry) report(expired []PatchExpiry) {
	if r.OnExpire == nil {
		return
	}
	for _, x := range expired {
		r.OnExpire(x)
	}
}
