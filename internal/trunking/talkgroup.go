package trunking

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// TalkGroup describes one talkgroup loaded from disk. The schema follows
// the Trunk Recorder / RadioReference talkgroup CSV convention.
//
// Scan participates in the engine's per-talkgroup scan list when the
// engine runs in ScanModeList — only talkgroups with Scan == true get
// their grants followed (Emergency grants bypass the gate). In
// ScanModeAll (the default for backwards compat with pre-scanner
// configs) the field is moot. Defaults to true on every loader so a
// legacy CSV without a Scan column keeps the existing behavior.
type TalkGroup struct {
	// System is the trunking system this record belongs to: the
	// trunking.systems[].name whose talkgroup_file it came from, the system
	// it was discovered on, or the system an operator named when editing it.
	// Empty means the record applies to every system (an edit or label that
	// named no system). Two systems can each have a talkgroup with the same
	// ID; they are separate records (issue #1510).
	System      string `json:"system,omitempty"`
	ID          uint32 `json:"id"`
	AlphaTag    string `json:"alpha_tag"`
	Description string `json:"description,omitempty"`
	Tag         string `json:"tag,omitempty"`      // department / category
	Group       string `json:"group,omitempty"`    // top-level group
	Mode        string `json:"mode,omitempty"`     // D=digital, A=analog, M=mixed
	Priority    int    `json:"priority,omitempty"` // 1 = highest, 10 = lowest, 0 = unset
	Lockout     bool   `json:"lockout,omitempty"`
	Scan        bool   `json:"scan"`
	// Stream gates whether completed calls on this talkgroup are
	// uploaded to the outbound broadcast aggregators
	// (internal/broadcast). Defaults to true on every loader so a
	// legacy CSV/JSON without a Stream column keeps streaming every
	// call; an explicit "no"/"false" in the CSV (or `"stream": false`
	// in JSON) opts a sensitive talkgroup out of all feeds.
	Stream bool `json:"stream"`
	// Record gates whether calls on this talkgroup are written to
	// disk by the per-call WAV recorder. Defaults to true on every
	// loader; an explicit "no"/"false" excludes a talkgroup from
	// recording (the call is still followed and played live).
	Record bool `json:"record"`
	// Mute, when true, suppresses this talkgroup's calls from the
	// live audio player — the call is still followed, recorded, and
	// streamed, just not played on the host's speakers. Defaults to
	// false (not muted).
	Mute bool `json:"mute,omitempty"`
	// Icon is an optional icon name assigned to this talkgroup, used
	// by the operator UIs to render a per-talkgroup glyph (the data
	// model behind SDRtrunk's Icon Manager). Empty = default icon.
	Icon string `json:"icon,omitempty"`
}

// TalkgroupDB is a thread-safe lookup over loaded talkgroups, keyed by
// system and ID: two systems that use the same talkgroup number each keep
// their own record (issue #1510). It used to be keyed by the ID alone, so the
// system whose talkgroup_file loaded last owned the number for every system:
// its alpha tag, and its Scan / Lockout / Priority / Stream / Record / Mute,
// applied to the other system's calls.
//
// Lookup resolves a (system, id) pair in this order:
//
//  1. the system's own record;
//  2. a record that applies to every system (System == "");
//  3. only for a system with no catalogue of its own (no record that was
//     loaded, named or edited for it; discovered records do not count), the
//     one record any other system has for the ID, if exactly one has it.
//
// Rule 3 keeps what worked before for a system that has no talkgroup_file:
// the conventional scanner's synthetic system, whose scan-list rows are kept
// in a trunking system's file, and several systems configured with one file
// between them. A system with a file of its own never sees another system's
// records.
type TalkgroupDB struct {
	mu  sync.RWMutex
	tgs map[tgKey]*TalkGroup
	// catalogued counts, per system, the records that are not
	// auto-discovered: a system with a count is one with a catalogue of its
	// own (rule 3 above). "" is never counted.
	catalogued map[string]int
}

type tgKey struct {
	system string
	id     uint32
}

func keyOf(tg *TalkGroup) tgKey { return tgKey{system: tg.System, id: tg.ID} }

// ErrAmbiguousTalkgroup is returned by Edit when no system was named and
// more than one system has a talkgroup with the ID. Use errors.As with
// *AmbiguousTalkgroupError for the systems.
var ErrAmbiguousTalkgroup = errors.New("trunking: talkgroup is in more than one system")

// AmbiguousTalkgroupError names the systems that have a talkgroup ID.
type AmbiguousTalkgroupError struct {
	ID      uint32
	Systems []string
}

func (e *AmbiguousTalkgroupError) Error() string {
	return fmt.Sprintf("talkgroup %d is in more than one system (%s): name the system",
		e.ID, strings.Join(e.Systems, ", "))
}

func (e *AmbiguousTalkgroupError) Unwrap() error { return ErrAmbiguousTalkgroup }

// NewTalkgroupDB returns an empty DB.
func NewTalkgroupDB() *TalkgroupDB {
	return &TalkgroupDB{tgs: make(map[tgKey]*TalkGroup), catalogued: make(map[string]int)}
}

// countLocked adds delta to the catalogue count of tg's system when tg is a
// catalogued (not auto-discovered) record of a named system.
func (d *TalkgroupDB) countLocked(tg *TalkGroup, delta int) {
	if tg == nil || tg.System == "" || tg.Tag == discoveredTag {
		return
	}
	d.catalogued[tg.System] += delta
	if d.catalogued[tg.System] <= 0 {
		delete(d.catalogued, tg.System)
	}
}

// Lookup returns the talkgroup record a call on system with this id uses,
// or nil if there is none. See TalkgroupDB for the order. system "" asks
// for the record that applies to every system, else the one record any
// system has for the ID.
func (d *TalkgroupDB) Lookup(system string, id uint32) *TalkGroup {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.lookupLocked(system, id)
}

func (d *TalkgroupDB) lookupLocked(system string, id uint32) *TalkGroup {
	if tg := d.tgs[tgKey{system: system, id: id}]; tg != nil {
		return tg
	}
	if system != "" {
		if tg := d.tgs[tgKey{id: id}]; tg != nil {
			return tg
		}
		if d.catalogued[system] > 0 {
			return nil
		}
	}
	var only *TalkGroup
	for k, tg := range d.tgs {
		if k.id != id || k.system == "" {
			continue
		}
		if only != nil {
			return nil // more than one system has it
		}
		only = tg
	}
	return only
}

// Matching returns every record with this id, whatever its system, sorted
// by system ("" first).
func (d *TalkgroupDB) Matching(id uint32) []*TalkGroup {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var out []*TalkGroup
	for k, tg := range d.tgs {
		if k.id == id {
			out = append(out, tg)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].System < out[j].System })
	return out
}

// Add or replace a single talkgroup record, keyed by its System and ID.
func (d *TalkgroupDB) Add(tg *TalkGroup) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addLocked(tg)
}

func (d *TalkgroupDB) addLocked(tg *TalkGroup) {
	k := keyOf(tg)
	d.countLocked(d.tgs[k], -1)
	d.tgs[k] = tg
	d.countLocked(tg, +1)
}

// UpdateFields applies fn to the record of exactly this system and id under
// the write lock. Returns false if there is no such record (another system's
// record, or one that applies to every system, is not this one). fn must not
// change the record's System or ID.
func (d *TalkgroupDB) UpdateFields(system string, id uint32, fn func(*TalkGroup)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	tg, ok := d.tgs[tgKey{system: system, id: id}]
	if !ok {
		return false
	}
	d.countLocked(tg, -1)
	fn(tg)
	tg.System, tg.ID = system, id
	d.countLocked(tg, +1)
	return true
}

// Edit applies fn to the talkgroup an operator means by (system, id) and
// returns that record:
//
//   - system named: that system's own record. If it has none, one is
//     created for it, starting from what the system sees for the ID now
//     (Lookup) or from the loaders' defaults, so an edit never changes
//     another system's record or one that applies to every system.
//   - no system: the one record with this ID, whatever its system; a new
//     record that applies to every system if there is none; an
//     *AmbiguousTalkgroupError if more than one system has the ID.
//
// A created record is never tagged Discovered, or DeleteDiscovered would
// silently retract the operator's edit.
func (d *TalkgroupDB) Edit(system string, id uint32, fn func(*TalkGroup)) (*TalkGroup, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var tg *TalkGroup
	if system == "" {
		var found []*TalkGroup
		for k, rec := range d.tgs {
			if k.id == id {
				found = append(found, rec)
			}
		}
		switch len(found) {
		case 0:
		case 1:
			tg = found[0]
		default:
			systems := make([]string, 0, len(found))
			for _, rec := range found {
				name := rec.System
				if name == "" {
					name = "(every system)"
				}
				systems = append(systems, name)
			}
			sort.Strings(systems)
			return nil, &AmbiguousTalkgroupError{ID: id, Systems: systems}
		}
	} else {
		tg = d.tgs[tgKey{system: system, id: id}]
	}
	if tg != nil {
		d.countLocked(tg, -1)
		fn(tg)
		tg.ID = id
		d.countLocked(tg, +1)
		return tg, nil
	}
	tg = &TalkGroup{ID: id, Scan: true, Stream: true, Record: true}
	if system != "" {
		if base := d.lookupLocked(system, id); base != nil {
			cp := *base
			tg = &cp
			if tg.Tag == discoveredTag {
				tg.Tag = ""
			}
		}
	}
	tg.System, tg.ID = system, id
	fn(tg)
	tg.System, tg.ID = system, id
	d.addLocked(tg)
	return tg, nil
}

// Shared returns the record of this id that applies to every system
// (System ""), or nil. Unlike Lookup("", id) it never falls back to a
// system's own record.
func (d *TalkgroupDB) Shared(id uint32) *TalkGroup {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.tgs[tgKey{id: id}]
}

// EditShared applies fn to the record of this id that applies to every
// system (System ""), creating it with the loaders' defaults when there is
// none, and returns it. It never touches a system's own record: it is how an
// operator edits the shared row when systems also have their own.
func (d *TalkgroupDB) EditShared(id uint32, fn func(*TalkGroup)) *TalkGroup {
	d.mu.Lock()
	defer d.mu.Unlock()
	tg := d.tgs[tgKey{id: id}]
	if tg == nil {
		tg = &TalkGroup{ID: id, Scan: true, Stream: true, Record: true}
		fn(tg)
		tg.System, tg.ID = "", id
		d.addLocked(tg)
		return tg
	}
	fn(tg)
	tg.System, tg.ID = "", id
	return tg
}

// Delete removes the record of exactly this system and id. Returns false
// if there is no such record.
func (d *TalkgroupDB) Delete(system string, id uint32) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := tgKey{system: system, id: id}
	tg, ok := d.tgs[k]
	if !ok {
		return false
	}
	d.countLocked(tg, -1)
	delete(d.tgs, k)
	return true
}

// DiscoveredTag is the Tag stamped on auto-learned talkgroups (see
// Engine.discoverTalkgroup), distinguishing them from operator-catalogued
// entries so retraction never removes a curated record. Exported so the API can
// tell auto-discovered entries apart when filtering the Talkgroups list.
const DiscoveredTag = "Discovered"

// discoveredTag is the internal alias for DiscoveredTag.
const discoveredTag = DiscoveredTag

// DeleteDiscovered removes the auto-discovered talkgroup (Tag ==
// discoveredTag) of exactly this system and id, returning true only if such
// an entry was present and removed. An operator-catalogued talkgroup (any
// other Tag) is left untouched, and so is another system's record. The Tag
// check and the delete run under one write lock so a concurrent UpdateFields
// cannot race the read. Used to retract a phantom talkgroup once its id is
// revealed to be a subscriber radio (the TETRA notification/D-CONNECT
// ordering race).
func (d *TalkgroupDB) DeleteDiscovered(system string, id uint32) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	k := tgKey{system: system, id: id}
	tg, ok := d.tgs[k]
	if !ok || tg.Tag != discoveredTag {
		return false
	}
	delete(d.tgs, k)
	return true
}

// All returns a snapshot of every talkgroup in the DB, sorted by ID and
// then system.
func (d *TalkgroupDB) All() []*TalkGroup {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]*TalkGroup, 0, len(d.tgs))
	for _, tg := range d.tgs {
		out = append(out, tg)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].System < out[j].System
	})
	return out
}

// Len returns the number of loaded talkgroups.
func (d *TalkgroupDB) Len() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.tgs)
}

// LoadCSV reads talkgroups from a Trunk-Recorder-style CSV into system's
// catalogue (system "" for records that apply to every system).
// Required column: a numeric DEC/Decimal column. Optional columns
// (matched by header, case-insensitive): Alpha Tag, Description, Mode,
// Tag, Group, Priority, Lockout.
//
// A "Y" / "yes" / "true" value in Lockout sets the flag. Lockout is also
// inferred when Priority is set to a sentinel "L" value, matching common
// community CSVs.
func (d *TalkgroupDB) LoadCSV(system string, r io.Reader) (int, error) {
	cr := csv.NewReader(decodeReader(r))
	cr.TrimLeadingSpace = true
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if errors.Is(err, io.EOF) {
		// An empty file is a legitimate "no talkgroups" state, not a
		// load failure — a freshly-touched placeholder CSV or a system
		// whose talkgroups aren't catalogued yet. Reporting zero loaded
		// lets the daemon log a clean count instead of a cryptic EOF.
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("trunking: read csv header: %w", err)
	}
	colIdx := map[string]int{}
	for i, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	getDecCol := func() (int, bool) {
		for _, name := range []string{"decimal", "dec"} {
			if i, ok := colIdx[name]; ok {
				return i, true
			}
		}
		return 0, false
	}
	decCol, ok := getDecCol()
	if !ok {
		return 0, errors.New("trunking: csv missing required Decimal/DEC column")
	}

	loaded := 0
	for {
		row, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return loaded, fmt.Errorf("trunking: read csv row: %w", err)
		}
		if decCol >= len(row) {
			continue
		}
		decStr := strings.TrimSpace(row[decCol])
		if decStr == "" {
			continue
		}
		idVal, err := strconv.ParseUint(decStr, 10, 32)
		if err != nil {
			continue // skip malformed rows
		}
		tg := &TalkGroup{System: system, ID: uint32(idVal), Scan: true, Stream: true, Record: true}
		tg.AlphaTag = field(row, colIdx, "alpha tag", "alphatag", "alpha_tag")
		tg.Description = field(row, colIdx, "description")
		tg.Mode = field(row, colIdx, "mode")
		tg.Tag = field(row, colIdx, "tag")
		tg.Group = field(row, colIdx, "group", "category")
		if pStr := field(row, colIdx, "priority"); pStr != "" {
			if strings.EqualFold(pStr, "L") {
				tg.Lockout = true
			} else if p, err := strconv.Atoi(pStr); err == nil {
				tg.Priority = p
			}
		}
		if l := field(row, colIdx, "lockout"); l != "" {
			switch strings.ToLower(l) {
			case "y", "yes", "true", "1":
				tg.Lockout = true
			}
		}
		// Optional Scan / Active column. Default is true; explicit
		// "no"/"false"/"0"/"n" turns it off so a CSV-shipped scan-list
		// can ride alongside an operator's runtime mutations.
		if s := field(row, colIdx, "scan", "active"); s != "" {
			switch strings.ToLower(s) {
			case "n", "no", "false", "0", "off":
				tg.Scan = false
			}
		}
		// Optional Stream column. Default is true; explicit
		// "no"/"false"/"0"/"n" opts the talkgroup out of all
		// outbound broadcast feeds.
		if s := field(row, colIdx, "stream"); s != "" {
			switch strings.ToLower(s) {
			case "n", "no", "false", "0", "off":
				tg.Stream = false
			}
		}
		// Optional Record column. Default is true; explicit
		// "no"/"false"/"0"/"n" excludes the talkgroup from the
		// per-call WAV recorder.
		if s := field(row, colIdx, "record"); s != "" {
			switch strings.ToLower(s) {
			case "n", "no", "false", "0", "off":
				tg.Record = false
			}
		}
		// Optional Mute column. Default is false; an explicit
		// "y"/"yes"/"true"/"1" mutes the talkgroup from live audio.
		if s := field(row, colIdx, "mute"); s != "" {
			switch strings.ToLower(s) {
			case "y", "yes", "true", "1", "on":
				tg.Mute = true
			}
		}
		tg.Icon = field(row, colIdx, "icon")
		d.Add(tg)
		loaded++
	}
	return loaded, nil
}

// LoadCSVFile is a thin wrapper over LoadCSV for a path on disk.
func (d *TalkgroupDB) LoadCSVFile(system, path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return d.LoadCSV(system, f)
}

// LoadJSON reads a JSON array of TalkGroup records into system's catalogue;
// a record that names its own "system" keeps it. Records missing
// the "scan" key resolve to Scan=true so legacy JSON dumps keep the
// "follow every grant" behavior; explicit `"scan": false` turns off
// participation in the scan list.
func (d *TalkgroupDB) LoadJSON(system string, r io.Reader) (int, error) {
	type talkGroupRaw struct {
		System      string `json:"system"`
		ID          uint32 `json:"id"`
		AlphaTag    string `json:"alpha_tag"`
		Description string `json:"description,omitempty"`
		Tag         string `json:"tag,omitempty"`
		Group       string `json:"group,omitempty"`
		Mode        string `json:"mode,omitempty"`
		Priority    int    `json:"priority,omitempty"`
		Lockout     bool   `json:"lockout,omitempty"`
		Scan        *bool  `json:"scan"`
		Stream      *bool  `json:"stream"`
		Record      *bool  `json:"record"`
		Mute        bool   `json:"mute"`
		Icon        string `json:"icon"`
	}
	var arr []talkGroupRaw
	if err := json.NewDecoder(decodeReader(r)).Decode(&arr); err != nil {
		return 0, fmt.Errorf("trunking: decode json: %w", err)
	}
	for _, raw := range arr {
		tg := &TalkGroup{
			System:      system,
			ID:          raw.ID,
			AlphaTag:    sanitizeText(raw.AlphaTag),
			Description: sanitizeText(raw.Description),
			Tag:         sanitizeText(raw.Tag),
			Group:       sanitizeText(raw.Group),
			Mode:        sanitizeText(raw.Mode),
			Priority:    raw.Priority,
			Lockout:     raw.Lockout,
			Scan:        true,
			Stream:      true,
			Record:      true,
			Mute:        raw.Mute,
			Icon:        sanitizeText(raw.Icon),
		}
		if raw.Scan != nil {
			tg.Scan = *raw.Scan
		}
		if raw.Stream != nil {
			tg.Stream = *raw.Stream
		}
		if raw.Record != nil {
			tg.Record = *raw.Record
		}
		if sys := sanitizeText(raw.System); sys != "" {
			tg.System = sys
		}
		d.Add(tg)
	}
	return len(arr), nil
}

// field returns the first present column among names, trimmed and reduced to
// printable ASCII. Both the RID and talkgroup CSV loaders read every text
// column through here, so sanitizing at this chokepoint strips imported
// mojibake from all of them. The numeric ID column is read directly (not via
// field), and the boolean/priority columns only ever hold ASCII digits or
// y/n tokens, so sanitizing is a no-op for them.
func field(row []string, idx map[string]int, names ...string) string {
	for _, n := range names {
		if i, ok := idx[n]; ok && i < len(row) {
			return sanitizeText(strings.TrimSpace(row[i]))
		}
	}
	return ""
}
