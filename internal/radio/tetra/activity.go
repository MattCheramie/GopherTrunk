package tetra

import (
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Traffic activity read from the access-assignment channel (issue #1607).
//
// Every downlink slot carries an AACH, in clear even on a cell with
// air-interface encryption. In frames 1..17 it names the slot's downlink
// usage marker (§21.4.7): a value of 4 or more is the marker of the traffic
// channel occupying the slot, the same on every frame for the life of that
// channel allocation. So a run of slots on one timeslot with one marker is
// one call, whether or not the grant that set it up could be read. On an
// encrypted cell it cannot (the channel allocation is ciphertext, EN 300
// 392-7 §6.7.1.2), and without this the cell looks idle while it is busy.
//
// Two things have to be known about a slot before its AACH can be read that
// way, and both come from the sync bursts (slotClock):
//
//   - its timeslot, to tell one traffic channel from the next; and
//   - its frame number, because in frame 18 the same bits are access fields,
//     not a usage marker (§21.4.7.2). Read as a marker they are a false
//     "traffic" slot once a multiframe: on the committed real-air capture
//     the traffic timeslot reads marker 10 in frames 1..17 and "9" in
//     frame 18.
//
// A run GopherTrunk decoded a grant for is an ordinary call and is not
// reported here. The rest is published as traffic.start / traffic.end.

const (
	// tetraDibitsPerSecond is the TETRA symbol rate (π/4-DQPSK, one dibit a
	// symbol): signal time is counted in dibits of the receiver's stream.
	tetraDibitsPerSecond = 18000

	// hyperframeSlots is the period of the slot numbering: 60 multiframes
	// of 18 frames of 4 timeslots (§4.5.2, §9.3).
	hyperframeSlots = 60 * 18 * 4

	// slotClockJitterDibits is how far off the 255-dibit grid a burst may
	// sit and still be the slot the grid says: the detectors' correlation
	// lead slips a dibit or two on a marginal carrier (fragGridJitterDibits
	// is the same allowance).
	slotClockJitterDibits = fragGridJitterDibits

	// slotClockMaxAgeDibits is how far from its last sync burst the clock is
	// still read. A BS sends the BSCH at least once a multiframe (§9.5.2),
	// so three multiframes without one means the clock is not being kept.
	slotClockMaxAgeDibits = 3 * 18 * tdmaFrameDibits

	// trafficStartHits and trafficStartAgeDibits are what a marker needs
	// before its run is announced: seen in three slots, and first seen at
	// least 1.1 s ago. The count keeps one mis-corrected AACH from being a
	// call. The age is one multiframe and a little: a call's grant is
	// decoded before its first traffic slot, or, when that copy was missed,
	// from the rebroadcast about a multiframe later, and a run a grant
	// explains must not be announced as unexplained first.
	trafficStartHits      = 3
	trafficStartAgeDibits = tetraDibitsPerSecond * 11 / 10

	// trafficEndIdleHits is how many slots in a row on the run's timeslot,
	// read as anything but its marker, end it at once.
	trafficEndIdleHits = 3

	// trafficHoldDibits ends a run whose marker has not been seen for 2 s
	// with nothing else read on its timeslot either (a fade).
	trafficHoldDibits = 2 * tetraDibitsPerSecond

	// trafficBuildGapDibits drops a run that has not reached
	// trafficStartHits when its marker stays away for a second: a stray
	// AACH, not a call.
	trafficBuildGapDibits = tetraDibitsPerSecond

	// trafficGrantLeadDibits is how long before a run's first slot a grant
	// may have been decoded and still be that run's (set-up to first
	// traffic slot, with margin).
	trafficGrantLeadDibits = 5 * tetraDibitsPerSecond

	// trafficEncryptedWindowDibits: encrypted signalling decoded up to this
	// long before a run's first slot marks the run as on an encrypting
	// cell.
	trafficEncryptedWindowDibits = 30 * tetraDibitsPerSecond

	// trafficGrantNotes bounds the remembered grants.
	trafficGrantNotes = 16
)

// slotAnchor ties a stream position to a slot of the hyperframe: pos is the
// NCDB-equivalent dibit position of a sync burst (see sbNCDBOffset), idx the
// slot it said it was in, counted from timeslot 1 of frame 1 of multiframe 1.
type slotAnchor struct {
	pos int
	idx int
}

// slotClock maps a stream position to its timeslot and frame number, from
// the SYNC PDUs of the sync bursts. Each carries the timeslot, frame and
// multiframe number of the slot it was sent in (§21.4.4.2), so two of them
// agree when the second lies a whole number of slots from the first and
// names the slot that many further on. The clock is read only once two have
// agreed, and a burst that disagrees replaces the anchor only when the next
// one agrees with it: a BSCH can be mis-corrected to a valid block naming
// another slot (the same reason a lock's identity change needs two bursts).
type slotClock struct {
	anchor    slotAnchor
	have      bool
	confirmed bool
	cand      slotAnchor
	haveCand  bool
}

// syncSlotIndex is the hyperframe slot a SYNC PDU names. The timeslot number
// is sent as 0..3 for timeslots 1..4; frame and multiframe numbers are sent
// as they are (1..18, 1..60). False for values outside those ranges.
func syncSlotIndex(s SyncPDU) (int, bool) {
	if s.TN > 3 || s.FN < 1 || s.FN > 18 || s.MN < 1 || s.MN > 60 {
		return 0, false
	}
	return ((int(s.MN)-1)*18+int(s.FN)-1)*4 + int(s.TN), true
}

// slotsBetween splits the distance from a to b into whole slots and what is
// left over, the remainder being between -127 and +127 dibits.
func slotsBetween(a, b int) (n, rem int) {
	d := b - a
	n = d / ndbSlotDibits
	rem = d - n*ndbSlotDibits
	if rem > ndbSlotDibits/2 {
		n++
		rem -= ndbSlotDibits
	} else if rem < -ndbSlotDibits/2 {
		n--
		rem += ndbSlotDibits
	}
	return n, rem
}

func (a slotAnchor) at(pos int) (idx int, onGrid bool) {
	n, rem := slotsBetween(a.pos, pos)
	if rem > slotClockJitterDibits || rem < -slotClockJitterDibits {
		return 0, false
	}
	idx = (a.idx + n) % hyperframeSlots
	if idx < 0 {
		idx += hyperframeSlots
	}
	return idx, true
}

func (a slotAnchor) predicts(b slotAnchor) bool {
	idx, ok := a.at(b.pos)
	return ok && idx == b.idx
}

// noteSync takes a decoded sync burst at NCDB-equivalent position pos.
func (k *slotClock) noteSync(pos int, s SyncPDU) {
	idx, ok := syncSlotIndex(s)
	if !ok {
		return
	}
	nb := slotAnchor{pos: pos, idx: idx}
	switch {
	case !k.have:
		k.anchor, k.have = nb, true
	case k.anchor.predicts(nb):
		k.anchor, k.confirmed, k.haveCand = nb, true, false
	case k.haveCand && k.cand.predicts(nb):
		k.anchor, k.confirmed, k.haveCand = nb, true, false
	default:
		k.cand, k.haveCand = nb, true
	}
}

// slotAt returns the timeslot (1..4) and frame number (1..18) of the slot at
// NCDB-equivalent position pos. ok is false while the clock is unconfirmed
// or stale, and for a position that is not on the slot grid (the detectors
// also fire inside burst payloads; those hits are not slots).
func (k *slotClock) slotAt(pos int) (tn, fn uint8, ok bool) {
	if !k.confirmed {
		return 0, 0, false
	}
	if d := pos - k.anchor.pos; d > slotClockMaxAgeDibits || d < -slotClockMaxAgeDibits {
		return 0, 0, false
	}
	idx, onGrid := k.anchor.at(pos)
	if !onGrid {
		return 0, 0, false
	}
	return uint8(idx%4) + 1, uint8(idx/4%18) + 1, true
}

func (k *slotClock) reset() { *k = slotClock{} }

// trafficRun is one marker on one timeslot. Positions are in dibits of
// signal since the tracker started (trafficActivity.mono).
type trafficRun struct {
	marker    uint8
	first     int64
	last      int64
	startedAt time.Time
	hits      int
	idle      int // slots in a row on this timeslot read as something else
	// announced: traffic.start was published. attributed: a decoded grant
	// accounts for the run, so it is an ordinary call and says nothing here.
	announced  bool
	attributed bool
	encrypted  bool
}

func (r *trafficRun) durationMs() int64 {
	return (r.last - r.first + ndbSlotDibits) * 1000 / tetraDibitsPerSecond
}

// grantNote is a grant decoded for this carrier: its usage marker (0 when the
// grant named none), the timeslots its channel allocation assigned (the bit
// map of VoiceGrant.TimeslotMap) and when.
type grantNote struct {
	marker uint8
	slots  uint8
	at     int64
}

// timeslotBit is timeslot tn's bit in a channel allocation's "timeslot
// assigned" bit map: 8 for timeslot 1 down to 1 for timeslot 4.
func timeslotBit(tn uint8) uint8 { return 8 >> (tn - 1) }

// trafficActivity is the per-control-channel tracker. Its own mutex guards
// it: observations come from the Process goroutine, Active from anywhere.
type trafficActivity struct {
	mu    sync.Mutex
	clock slotClock
	// base is added to stream positions to make them monotonic: the
	// receiver's dibit index restarts at zero on a resync (ResyncReset).
	base int64
	now  int64 // latest position seen
	// cur is the run on each timeslot (building, announced or attributed);
	// next is another marker seen on that timeslot while cur still stands.
	cur  [4]*trafficRun
	next [4]*trafficRun

	grants []grantNote

	// encAt holds when the last two air-interface-encrypted MAC-RESOURCE
	// PDUs were decoded (newest first); encSeen counts them, up to two. Two
	// are wanted before a run is called "on an encrypting cell": one block
	// of noise that passes the 16-bit CRC can read as an encrypted PDU.
	encAt   [2]int64
	encSeen int
}

// trafficEvent is a start or an end the tracker wants published.
type trafficEvent struct {
	end    bool
	reason string
	tn     uint8
	run    trafficRun
}

func (a *trafficActivity) mono(pos int) int64 {
	m := a.base + int64(pos)
	if m > a.now {
		a.now = m
	}
	return m
}

// observeSync takes a decoded sync burst. Besides keeping the clock, a sync
// burst in frames 1..17 says its slot carries no traffic channel (a traffic
// slot is sent as a normal burst), which is how a released timeslot the BS
// then fills with sync bursts is seen to be idle.
func (a *trafficActivity) observeSync(pos int, s SyncPDU, wall time.Time) []trafficEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clock.noteSync(pos, s)
	p := a.mono(pos)
	var out []trafficEvent
	if tn, fn, ok := a.clock.slotAt(pos); ok && fn != 18 {
		out = a.slotLocked(tn, 0, false, p, wall, out)
	}
	return a.sweepLocked(p, out)
}

// observeAACH takes one downlink slot's access-assignment, already judged
// trusted or not by the caller (DecodeAACH always returns the nearest
// codeword; only a close one says anything).
func (a *trafficActivity) observeAACH(pos int, aa AccessAssign, trusted bool, wall time.Time) []trafficEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.mono(pos)
	var out []trafficEvent
	if trusted {
		// Frame 18 is left out altogether: its fields are access fields.
		if tn, fn, ok := a.clock.slotAt(pos); ok && fn != 18 {
			u := aa.DownlinkUsage()
			out = a.slotLocked(tn, u, u >= DLUsageTraffic, p, wall, out)
		}
	}
	return a.sweepLocked(p, out)
}

// slotLocked applies one reading of timeslot tn: a traffic marker, or
// anything else (traffic false).
func (a *trafficActivity) slotLocked(tn, marker uint8, traffic bool, p int64, wall time.Time, out []trafficEvent) []trafficEvent {
	i := int(tn) - 1
	cur := a.cur[i]
	switch {
	case traffic && cur != nil && cur.marker == marker:
		cur.hits++
		cur.last = p
		cur.idle = 0
	case traffic && cur == nil:
		a.cur[i] = &trafficRun{marker: marker, first: p, last: p, startedAt: wall, hits: 1}
	case traffic:
		// Another marker while cur stands: cur's slot was not its own, and
		// the newcomer builds beside it until cur ends.
		cur.idle++
		if n := a.next[i]; n != nil && n.marker == marker && p-n.last <= trafficBuildGapDibits {
			n.hits++
			n.last = p
		} else {
			a.next[i] = &trafficRun{marker: marker, first: p, last: p, startedAt: wall, hits: 1}
		}
	case cur != nil:
		cur.idle++
	}
	return out
}

// sweepLocked ends, announces and attributes runs as of position p.
func (a *trafficActivity) sweepLocked(p int64, out []trafficEvent) []trafficEvent {
	for i := range a.cur {
		tn := uint8(i + 1)
		cur := a.cur[i]
		if cur != nil {
			reason := ""
			switch {
			case cur.idle >= trafficEndIdleHits:
				reason = trunking.TrafficEndReleased
			case p-cur.last > trafficHoldDibits:
				reason = trunking.TrafficEndTimeout
			case cur.hits < trafficStartHits && p-cur.last > trafficBuildGapDibits:
				reason = trunking.TrafficEndReleased // never a run; nothing is published
			}
			if reason != "" {
				if cur.announced && !cur.attributed {
					out = append(out, trafficEvent{end: true, reason: reason, tn: tn, run: *cur})
				}
				a.cur[i], a.next[i] = a.next[i], nil
				cur = a.cur[i]
			}
		}
		if n := a.next[i]; n != nil && p-n.last > trafficBuildGapDibits {
			a.next[i] = nil
		}
		if cur == nil || cur.attributed {
			continue
		}
		if a.grantFitsLocked(tn, cur) {
			cur.attributed = true
			if cur.announced {
				out = append(out, trafficEvent{end: true, reason: trunking.TrafficEndGrantDecoded, tn: tn, run: *cur})
			}
			continue
		}
		if a.encSeen >= 2 && a.encAt[1] >= cur.first-trafficEncryptedWindowDibits {
			cur.encrypted = true
		}
		if !cur.announced && cur.hits >= trafficStartHits && p-cur.first >= trafficStartAgeDibits {
			cur.announced = true
			out = append(out, trafficEvent{tn: tn, run: *cur})
		}
	}
	return out
}

// grantFitsLocked reports whether a decoded grant accounts for run r on
// timeslot tn. The grant must have been decoded no earlier than
// trafficGrantLeadDibits before r began (markers and timeslots are reused
// call after call); any later copy counts, since a grant is rebroadcast
// while its call lasts. A grant that names a usage marker is r's when the
// marker is r's. One that names none (the party was addressed by SSI alone)
// is r's when its channel allocation assigned r's timeslot.
func (a *trafficActivity) grantFitsLocked(tn uint8, r *trafficRun) bool {
	for _, g := range a.grants {
		if g.at < r.first-trafficGrantLeadDibits {
			continue
		}
		if g.marker != 0 {
			if g.marker == r.marker {
				return true
			}
			continue
		}
		if g.slots&timeslotBit(tn) != 0 {
			return true
		}
	}
	return false
}

// noteGrant records a grant decoded for this carrier. slots is the channel
// allocation's timeslot bit map; a grant that assigns no timeslot ("go to
// the common control channel") starts no traffic and is not kept.
func (a *trafficActivity) noteGrant(marker, slots uint8) {
	if slots&0xF == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.grants) >= trafficGrantNotes {
		a.grants = append(a.grants[:0], a.grants[1:]...)
	}
	a.grants = append(a.grants, grantNote{marker: marker, slots: slots & 0xF, at: a.now})
}

// noteEncrypted records that an air-interface-encrypted MAC-RESOURCE was
// decoded now.
func (a *trafficActivity) noteEncrypted() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.encAt[1], a.encAt[0] = a.encAt[0], a.now
	if a.encSeen < 2 {
		a.encSeen++
	}
}

// tick moves the tracker's time to stream position pos with nothing
// observed, so a run still ends when its carrier stops yielding slots.
func (a *trafficActivity) tick(pos int) []trafficEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sweepLocked(a.mono(pos), nil)
}

// resync is called when the receiver restarts its dibit index: positions
// continue from where they stood, and the slot clock, which was tied to the
// old symbol timing, starts over. Runs stand; they end by the hold time if
// the marker does not come back.
func (a *trafficActivity) resync() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.base = a.now
	a.clock.reset()
}

// endAll ends every run (the control channel lock was lost).
func (a *trafficActivity) endAll(reason string) []trafficEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []trafficEvent
	for i, cur := range a.cur {
		if cur != nil && cur.announced && !cur.attributed {
			out = append(out, trafficEvent{end: true, reason: reason, tn: uint8(i + 1), run: *cur})
		}
		a.cur[i], a.next[i] = nil, nil
	}
	return out
}

// observeSyncBurst and observeSlotAACH are the control channel's two feeds
// into the tracker; publishTraffic turns what it returns into bus events
// and log lines.
func (c *ControlChannel) observeSyncBurst(pos int, s SyncPDU) {
	c.publishTraffic(c.traffic.observeSync(pos, s, c.now()))
}

func (c *ControlChannel) observeSlotAACH(pos int, aa AccessAssign, trusted bool) {
	c.publishTraffic(c.traffic.observeAACH(pos, aa, trusted, c.now()))
}

// tickTraffic is called once per processed chunk with the stream position
// of its end.
func (c *ControlChannel) tickTraffic(pos int) {
	c.publishTraffic(c.traffic.tick(pos))
}

func (c *ControlChannel) publishTraffic(evs []trafficEvent) {
	for _, ev := range evs {
		p := trunking.TrafficActivity{
			System:      c.systemName,
			Protocol:    "tetra",
			FrequencyHz: c.freqHz,
			Timeslot:    ev.tn,
			UsageMarker: ev.run.marker,
			State:       trunking.TrafficStateStart,
			StartedAt:   ev.run.startedAt,
			DurationMs:  ev.run.durationMs(),
			Slots:       ev.run.hits,
			Encrypted:   ev.run.encrypted,
			At:          c.now(),
		}
		kind := events.KindTrafficStart
		if ev.end {
			kind = events.KindTrafficEnd
			p.State = trunking.TrafficStateEnd
			p.EndReason = ev.reason
		}
		if c.bus != nil {
			c.bus.Publish(events.Event{Kind: kind, Payload: p})
		}
		if ev.end {
			c.log.Info("tetra: traffic with no decoded grant ended",
				"system", c.systemName, "freq_hz", c.freqHz,
				"timeslot", ev.tn, "usage_marker", ev.run.marker,
				"duration_ms", p.DurationMs, "slots", p.Slots,
				"encrypted_cell", p.Encrypted, "reason", ev.reason)
			continue
		}
		c.addStat(&c.stats.TrafficRuns, 1)
		c.log.Info("tetra: traffic with no decoded grant (the access-assignment channel names a traffic usage marker on this timeslot; nothing is followed or recorded)",
			"system", c.systemName, "freq_hz", c.freqHz,
			"timeslot", ev.tn, "usage_marker", ev.run.marker,
			"encrypted_cell", p.Encrypted)
	}
}

// noteGrantForTraffic tells the tracker a grant was decoded, when the grant
// is for this cell's own carrier (or the cell's carrier is not known yet,
// in which case every grant is taken as possibly its own: a wrongly
// attributed run stays silent, a wrongly unattributed one would announce a
// call GopherTrunk is following).
func (c *ControlChannel) noteGrantForTraffic(g VoiceGrant) {
	c.mu.Lock()
	main, known := c.mainCarrier, c.mainCarrierSet
	if c.sysInfoSet {
		main, known = c.sysInfo.MainCarrier, true
	}
	c.mu.Unlock()
	if known && g.CarrierNumber != main {
		return
	}
	c.traffic.noteGrant(g.UsageMarker, g.TimeslotMap)
}
