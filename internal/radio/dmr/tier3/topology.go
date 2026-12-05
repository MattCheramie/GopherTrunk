package tier3

import "sync"

// NeighborSite is one adjacent site advertised by a C_BCAST Adjacent_Site
// announcement (CSBKO 0x28, Announcement_type 6), de-duplicated by
// SystemIdentity. SystemIdentity is the top 14 bits of the adjacent
// TSCC's System Identity Code (the two PAR bits are not sent). LCN is the
// adjacent site's logical physical channel number (CH_ADJ); turning it
// into a frequency needs the band plan.
type NeighborSite struct {
	SystemIdentity        uint16
	LCN                   uint16
	ActiveConnectionValid bool
	ActiveConnection      bool
	ConfirmedPriority     uint8
	AdjacentPriority      uint8
}

// TopologyConfig is a snapshot of the system topology a DMR Tier III control
// channel accumulates over a run: the camped site's identity and the adjacent
// sites it advertised. It is mapped to the protocol-neutral
// trunking.TopologySnapshot by the ccdecoder pipeline.
type TopologyConfig struct {
	SystemID  uint16
	ColorCode uint8
	Neighbors []NeighborSite
}

// topologyModel is the mutex-guarded accumulator behind TopologyConfig. The
// control channel feeds it from the CSBK dispatch (decode goroutine); the
// signal-lab snapshots it at EOF (engine goroutine), so access is locked. The
// zero value is ready to use.
type topologyModel struct {
	mu  sync.Mutex
	cfg TopologyConfig
}

// applyIdentity folds the SystemID + ColorCode seen on an Aloha / C_BCAST
// Gen_Site_Params CSBK.
func (m *topologyModel) applyIdentity(systemID uint16, colorCode uint8) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg.SystemID == 0 && systemID != 0 {
		m.cfg.SystemID = systemID
	}
	if m.cfg.ColorCode == 0 && colorCode != 0 {
		m.cfg.ColorCode = colorCode
	}
}

// applyAdjacent folds a C_BCAST Adjacent_Site announcement, de-duplicating
// by the adjacent TSCC's identity (last write wins for a given site's
// details).
func (m *topologyModel) applyAdjacent(a AdjacentSiteStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := NeighborSite{
		SystemIdentity:        a.NeighborSystemIdentity,
		LCN:                   a.LCN,
		ActiveConnectionValid: a.ActiveConnectionValid,
		ActiveConnection:      a.ActiveConnection,
		ConfirmedPriority:     a.ConfirmedPriority,
		AdjacentPriority:      a.AdjacentPriority,
	}
	for i := range m.cfg.Neighbors {
		if m.cfg.Neighbors[i].SystemIdentity == n.SystemIdentity {
			m.cfg.Neighbors[i] = n
			return
		}
	}
	m.cfg.Neighbors = append(m.cfg.Neighbors, n)
}

// snapshot returns a deep copy of the accumulated topology.
func (m *topologyModel) snapshot() TopologyConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.cfg
	out.Neighbors = append([]NeighborSite(nil), m.cfg.Neighbors...)
	return out
}
