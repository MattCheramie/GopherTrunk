package trunking

import (
	"strings"
	"time"
)

// DataMode controls how Engine.HandleGrant treats a data (non-voice) grant
// (trunking.systems[].data_calls.mode, issue #1429). A data grant carries
// no voice, but under the default it binds a voice SDR / wideband tap for
// the whole call, the same as a voice grant, and on a busy P25 system data
// grants outnumber clear voice calls several to one. Today the only decoder
// that flags a grant as data is P25 Phase 1 (the SNDCP data channel grant,
// addressed to a unit).
//
//   - DataFollow (default): allocate a voice SDR exactly like a voice
//     grant, the behaviour before #1429.
//   - DataMetadata: never allocate a voice SDR, and log each distinct data
//     grant at INFO (once per system / unit / frequency while it repeats).
//     The grant is still on the events bus, so the SSE feed and the grant
//     webhook see it.
//   - DataIgnore: never allocate a voice SDR, and log only at DEBUG. The
//     grant is still on the events bus.
//
// Neither skipping mode writes a call-log row or a recording: those come
// from following the call.
type DataMode uint8

const (
	DataFollow DataMode = iota
	DataMetadata
	DataIgnore
)

// String renders the config form.
func (m DataMode) String() string {
	switch m {
	case DataMetadata:
		return "metadata"
	case DataIgnore:
		return "ignore"
	default:
		return "follow"
	}
}

// ParseDataMode is the inverse of String. Empty or unknown values map to
// DataFollow, matching ParseEncryptedMode; config validation rejects an
// unknown value before it gets here.
func ParseDataMode(s string) DataMode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "metadata":
		return DataMetadata
	case "ignore":
		return DataIgnore
	default:
		return DataFollow
	}
}

// dataGrantLogWindow is how long a data grant counts as "already logged" in
// metadata mode after it was last seen. A P25 control channel repeats a
// grant while the data call runs, so without it one SNDCP session would log
// an INFO line per repeat.
const dataGrantLogWindow = time.Minute

// applyDataPolicy reports whether HandleGrant should stop for data grant g
// under the system's data_calls mode, logging it as the mode says.
func (e *Engine) applyDataPolicy(g Grant) (skip bool) {
	switch e.dataModeFor(g.System) {
	case DataMetadata:
		if e.firstSightOfDataGrant(g) {
			e.log.Info("data grant not followed (data_calls mode: metadata)", "grant", g.String())
		} else {
			e.log.Debug("data grant repeat not followed (data_calls mode: metadata)", "grant", g.String())
		}
		return true
	case DataIgnore:
		e.log.Debug("dropping data grant (data_calls mode: ignore)", "grant", g.String())
		return true
	}
	return false
}

// dataModeFor returns the data-call mode configured for system. A system
// with no override is DataFollow. Read-only after NewEngine.
func (e *Engine) dataModeFor(system string) DataMode {
	return e.dataModes[system] // zero value is DataFollow
}

// dataGrantKey identifies one data session for metadata-mode logging.
type dataGrantKey struct {
	system string
	target uint32
	freq   uint32
	slot   uint8
}

// firstSightOfDataGrant records g and reports whether it is new: not seen
// within dataGrantLogWindow. Entries older than the window are pruned on
// every call, so the map holds only the data grants of the last minute.
func (e *Engine) firstSightOfDataGrant(g Grant) bool {
	key := dataGrantKey{system: g.System, target: g.GroupID, freq: g.FrequencyHz, slot: g.Timeslot}
	now := g.At
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dataSeen == nil {
		e.dataSeen = make(map[dataGrantKey]time.Time)
	}
	for k, t := range e.dataSeen {
		if now.Sub(t) > dataGrantLogWindow {
			delete(e.dataSeen, k)
		}
	}
	_, seen := e.dataSeen[key]
	e.dataSeen[key] = now
	return !seen
}
