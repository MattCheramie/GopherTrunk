package main

import (
	"fmt"
	"strings"
)

// combineUploadSystems turns the systems parsed from one upload's files into
// the systems to import: a RadioReference talkgroup CSV and sites CSV are
// joined (pairRRNativeCSVs), then every group of files that describe the same
// system is merged (mergeSameSystem). The notes say what was merged.
func combineUploadSystems(parsed []parsedSystem) ([]parsedSystem, []string) {
	return mergeSameSystem(pairRRNativeCSVs(parsed))
}

// mergeSameSystem folds the systems of ONE upload that describe the same
// radio system into one (#1403).
//
// RadioReference's download page for a trunked system offers six files: the
// sites CSV and talkgroups CSV, a printable PDF, the same PDF with every
// talkgroup sorted, and two "DSD formatted" files. An operator who selects the
// set gets the CSV pair joined (pairRRNativeCSVs) but ALSO one system per PDF:
// three entries for one radio system, two of them with the same name, which
// the config merge then refuses ("already exists") or the operator has to
// untangle by hand.
//
// Two systems are the same when:
//   - both name a System ID and they agree (and so does the WACN, when both
//     name one): the two PDFs; or
//   - one of them came from RadioReference's CSV exports, which carry no
//     identity at all, and they share most of their content: when both list
//     control channels, at least half of the smaller side's (and at least
//     2); otherwise at least half of the smaller side's talkgroup IDs (and
//     at least 10).
//
// Two systems that both carry a System ID and disagree are never merged,
// whatever they share. The merged system keeps the identity (name, System
// ID, WACN, type, protocol, location) of the side that has one, and the
// union of both sides' sites and talkgroups: for a talkgroup in both, each
// field takes the first non-empty value, so the CSV's mode and tag fill in
// what a PDF row left out.
func mergeSameSystem(systems []parsedSystem) ([]parsedSystem, []string) {
	var notes []string
	out := make([]parsedSystem, 0, len(systems))
	for _, s := range systems {
		merged := false
		for i := range out {
			if sameSystem(out[i], s) {
				notes = append(notes, fmt.Sprintf("%s and %s describe the same system; imported once as %q",
					sourceLabel(out[i]), sourceLabel(s), preferredName(out[i], s)))
				out[i] = mergeSystems(out[i], s)
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, s)
		}
	}
	return out, notes
}

func sourceLabel(s parsedSystem) string {
	if s.SourcePath != "" {
		return s.SourcePath
	}
	return fmt.Sprintf("%q", s.Name)
}

func sameSystem(a, b parsedSystem) bool {
	if a.SysID != "" && b.SysID != "" {
		if !strings.EqualFold(a.SysID, b.SysID) {
			return false
		}
		if a.WACN != "" && b.WACN != "" && !strings.EqualFold(a.WACN, b.WACN) {
			return false
		}
		return true
	}
	if !a.noIdentity && !b.noIdentity {
		// Neither is a bare RadioReference export: without identities on
		// both sides there is nothing to compare safely.
		return false
	}
	// Control channels identify a system far better than talkgroup numbers,
	// which neighbouring systems reuse (a test caught a Maricopa PDF and an
	// unrelated export sharing talkgroups 1000-1002). So when both sides list
	// control channels, those decide; talkgroups alone need many in common.
	ccA, ccB := controlChannels(a), controlChannels(b)
	if len(ccA) > 0 && len(ccB) > 0 {
		return mostlyShared(ccA, ccB, 2)
	}
	return mostlyShared(talkgroupIDs(a), talkgroupIDs(b), sameSystemMinTalkgroups)
}

// sameSystemMinTalkgroups is how many talkgroup IDs two systems must share,
// besides half of the smaller list, to be called one system when no control
// channels can be compared.
const sameSystemMinTalkgroups = 10

// mostlyShared reports whether x and y share at least half of the smaller
// set and at least min members.
func mostlyShared(x, y map[uint32]bool, min int) bool {
	small, big := x, y
	if len(small) > len(big) {
		small, big = big, small
	}
	if len(small) == 0 {
		return false
	}
	n := 0
	for k := range small {
		if big[k] {
			n++
		}
	}
	return n >= min && 2*n >= len(small)
}

func talkgroupIDs(s parsedSystem) map[uint32]bool {
	m := make(map[uint32]bool, len(s.Talkgroups))
	for _, tg := range s.Talkgroups {
		m[tg.Dec] = true
	}
	return m
}

func controlChannels(s parsedSystem) map[uint32]bool {
	m := map[uint32]bool{}
	for _, site := range s.Sites {
		for _, f := range site.Frequencies {
			if f.ControlChannel {
				m[f.Hz] = true
			}
		}
	}
	return m
}

func preferredName(a, b parsedSystem) string {
	if a.noIdentity && !b.noIdentity {
		return b.Name
	}
	return a.Name
}

// mergeSystems returns a with b folded in. Identity comes from the side that
// has one (a, unless only b does).
func mergeSystems(a, b parsedSystem) parsedSystem {
	id, other := a, b
	if a.noIdentity && !b.noIdentity {
		id, other = b, a
	}
	m := id
	m.noIdentity = id.noIdentity && other.noIdentity
	for _, f := range []struct {
		dst *string
		src string
	}{
		{&m.Name, other.Name}, {&m.Location, other.Location}, {&m.County, other.County},
		{&m.SysID, other.SysID}, {&m.WACN, other.WACN}, {&m.SystemType, other.SystemType},
		{&m.rrSID, other.rrSID},
	} {
		if *f.dst == "" {
			*f.dst = f.src
		}
	}
	if m.Protocol == "" {
		m.Protocol = other.Protocol
	}
	m.Sites = mergeSites(a.Sites, b.Sites)
	m.Talkgroups = mergeTalkgroups(a.Talkgroups, b.Talkgroups)
	if a.SourcePath != "" && b.SourcePath != "" {
		m.SourcePath = a.SourcePath + " + " + b.SourcePath
	} else if m.SourcePath == "" {
		m.SourcePath = a.SourcePath + b.SourcePath
	}
	return m
}

func mergeTalkgroups(a, b []parsedTalkgroup) []parsedTalkgroup {
	idx := make(map[uint32]int, len(a)+len(b))
	out := make([]parsedTalkgroup, 0, len(a)+len(b))
	for _, list := range [][]parsedTalkgroup{a, b} {
		for _, tg := range list {
			i, ok := idx[tg.Dec]
			if !ok {
				idx[tg.Dec] = len(out)
				out = append(out, tg)
				continue
			}
			have := &out[i]
			for _, f := range []struct {
				dst *string
				src string
			}{
				{&have.Hex, tg.Hex}, {&have.Mode, tg.Mode}, {&have.AlphaTag, tg.AlphaTag},
				{&have.Description, tg.Description}, {&have.Tag, tg.Tag}, {&have.Group, tg.Group},
			} {
				if *f.dst == "" {
					*f.dst = f.src
				}
			}
			have.Encrypted = have.Encrypted || tg.Encrypted
		}
	}
	return out
}

// mergeSites unions two site lists. A site is the same site when its RFSS and
// site number agree (both non-zero), else when its name does; its frequency
// list is the union, a frequency marked control on either side staying so.
func mergeSites(a, b []parsedSite) []parsedSite {
	key := func(s parsedSite) string {
		if s.SiteID != 0 {
			return fmt.Sprintf("id:%d-%d", s.RFSS, s.SiteID)
		}
		return "name:" + strings.ToLower(strings.TrimSpace(s.SiteName))
	}
	idx := map[string]int{}
	out := make([]parsedSite, 0, len(a)+len(b))
	for _, list := range [][]parsedSite{a, b} {
		for _, s := range list {
			k := key(s)
			i, ok := idx[k]
			if !ok {
				idx[k] = len(out)
				s.Frequencies = append([]parsedFreq(nil), s.Frequencies...)
				out = append(out, s)
				continue
			}
			have := &out[i]
			if have.SiteName == "" {
				have.SiteName = s.SiteName
			}
			if have.Cty == "" {
				have.Cty = s.Cty
			}
			have.Include = have.Include || s.Include
			freq := map[uint32]int{}
			for j, f := range have.Frequencies {
				freq[f.Hz] = j
			}
			for _, f := range s.Frequencies {
				if j, ok := freq[f.Hz]; ok {
					have.Frequencies[j].ControlChannel = have.Frequencies[j].ControlChannel || f.ControlChannel
					continue
				}
				freq[f.Hz] = len(have.Frequencies)
				have.Frequencies = append(have.Frequencies, f)
			}
		}
	}
	return out
}
