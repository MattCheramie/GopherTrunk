package phase2

// airState is ProcessAir's cross-call state. Lazily initialised.
type airState struct {
	framer *AirFramer
	seed   uint64
	masks  *AirMasks
}

// ProcessAir is the live control-channel adapter: it frames the receiver's
// dibits in the real TDMA air format (AirFramer), decodes every signalling
// burst (LCCH, SACCH, FACCH) with DecodeAirMAC and hands each MAC message
// to Ingest. The scrambled DUIDs are descrambled with the current PN44 seed
// (configured, or installed from a Network Status Broadcast — which the
// clear LCCH carries, so a site with no configured identity bootstraps
// itself). Unlike the voice chain, the control channel takes signalling
// from every timeslot.
//
// baseIdx is the absolute dibit index of dibits[0]; a jump (a receiver
// reset restarting its count) unlocks the framer, which re-hunts. The
// trellis / RS / interleave / scrambler modes are not consulted: the air
// format fixes the channel coding. Process (the flat sync-window adapter
// on the older working model) remains for its own tests.
func (c *ControlChannel) ProcessAir(dibits []uint8, baseIdx int) int {
	return c.processAir(dibits, nil, baseIdx)
}

// ProcessAirSoft is ProcessAir with each dibit's reliability (rel, parallel
// to dibits; SoftReliability of the receiver's soft symbols): a signalling
// burst the hard decode cannot correct retries with its least reliable
// symbols erased (issue #1364).
func (c *ControlChannel) ProcessAirSoft(dibits []uint8, rel []float32, baseIdx int) int {
	return c.processAir(dibits, rel, baseIdx)
}

// OnAirGrid reports whether the control channel's air framer cut its last
// packet on a recognised ISCH (AirFramer.OnGrid): the receiver's timing
// loop is on the carrier, not coasting on noise. False before the first
// ProcessAir.
func (c *ControlChannel) OnAirGrid() bool {
	return c.air != nil && c.air.framer.OnGrid()
}

// AirGridChanges counts the times the control channel's air framer laid its
// timeslot grid down (AirFramer.GridChanges): a change means the symbol
// stream was not continuous. 0 before the first ProcessAir.
func (c *ControlChannel) AirGridChanges() int {
	if c.air == nil {
		return 0
	}
	return c.air.framer.GridChanges()
}

// AirFramer returns the framer ProcessAir feeds, for a receiver that steers
// its carrier from the framer's sync (receiver.Options.SyncFramer). Call it
// from the goroutine that calls ProcessAir, or before the first call.
func (c *ControlChannel) AirFramer() *AirFramer {
	if c.air == nil {
		c.air = &airState{framer: NewAirFramer()}
	}
	return c.air.framer
}

func (c *ControlChannel) processAir(dibits []uint8, rel []float32, baseIdx int) int {
	c.AirFramer()
	a := c.air
	c.syncAirMasks()
	var bursts []AirBurst
	if rel != nil {
		bursts = a.framer.ProcessSoft(dibits, rel, baseIdx)
	} else {
		bursts = a.framer.Process(dibits, baseIdx)
	}
	for _, b := range bursts {
		if !b.DUID.IsSignalling() {
			continue
		}
		m, ok := DecodeAirMAC(b, a.masks)
		if !ok {
			continue
		}
		if m.Protected {
			c.noteProtectedMAC(m)
			continue
		}
		for _, pdu := range m.Messages() {
			c.Ingest(pdu)
		}
		// An NSB may just have installed the seed: the scrambled
		// bursts that follow in this same chunk need it.
		c.syncAirMasks()
	}
	return baseIdx + len(dibits)
}

// noteProtectedMAC handles a CRC-valid MAC PDU whose P bit is set: its
// contents are encrypted, so it is discarded (TIA-102.BBAD-A section 4.3)
// and none of its messages reach Ingest. It still counts as a decoded
// frame and refreshes the lock heartbeat, like any PDU that passed its
// CRC. Logged once per control channel, at INFO like the Phase 1 and
// traffic-channel paths: a control channel that holds its lock and grants
// nothing needs a visible cause, and the P bit's position (bit 0 of the
// header octet) has no real-air pin yet.
func (c *ControlChannel) noteProtectedMAC(m AirMAC) {
	c.macDecoded.Add(1)
	c.lastActivityNano.Store(c.now().UnixNano())
	if c.protectedMACSeen.CompareAndSwap(false, true) {
		c.log.Info("p25/phase2 cc protected mac pdu discarded (encrypted contents)",
			"system", c.systemName, "freq", c.freqHz,
			"channel", m.Channel, "pdu_type", m.Type)
	}
}

// syncAirMasks rebuilds the descramble masks when the seed changed.
func (c *ControlChannel) syncAirMasks() {
	c.mu.Lock()
	seed := c.scramblerSeed
	c.mu.Unlock()
	if a := c.air; seed != a.seed {
		a.seed, a.masks = seed, nil
		if seed != 0 {
			a.masks = NewAirMasks(seed)
		}
	}
}
