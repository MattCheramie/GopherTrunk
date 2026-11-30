package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// pdfSystem parses one of the committed RadioReference PDF extractions, the
// way parsePDFFile does after pdftotext.
func pdfSystem(t *testing.T, extracted, source string) parsedSystem {
	t.Helper()
	f, err := os.Open(extracted)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := loadParseRowsJSON(f)
	if err != nil {
		t.Fatal(err)
	}
	sys, err := parseSystem(rows)
	if err != nil {
		t.Fatal(err)
	}
	sys.SourcePath = source
	return sys
}

// rrExportsOf writes the two CSV exports RadioReference serves for sys, in
// RadioReference's own headers, and parses them as an upload would: named
// trs_tg_<sid>.csv / trs_sites_<sid>.csv, with no identity of their own.
func rrExportsOf(t *testing.T, sys parsedSystem, sid string) []parsedSystem {
	t.Helper()
	dir := t.TempDir()
	var tg strings.Builder
	tg.WriteString("Decimal,Hex,Alpha Tag,Mode,Description,Tag,Category\n")
	for _, g := range sys.Talkgroups {
		fmt.Fprintf(&tg, "%d,%x,%q,%s,%q,%q,%q\n", g.Dec, g.Dec, g.AlphaTag, "D", g.Description, g.Tag, g.Group)
	}
	var st strings.Builder
	st.WriteString("RFSS,Site Dec,Site Hex,Site NAC,Description,County Name,Lat,Lon,Range,Frequencies\n")
	for _, s := range sys.Sites {
		fmt.Fprintf(&st, "%d,%03d,%x,,%q,%q,0,0,30", s.RFSS, s.SiteID, s.SiteID, s.SiteName, s.Cty)
		for _, f := range s.Frequencies {
			c := ""
			if f.ControlChannel {
				c = "c"
			}
			fmt.Fprintf(&st, ",%.6f%s", float64(f.Hz)/1e6, c)
		}
		st.WriteString("\n")
	}
	var out []parsedSystem
	for name, body := range map[string]string{
		"trs_tg_" + sid + ".csv":    tg.String(),
		"trs_sites_" + sid + ".csv": st.String(),
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		ps, err := parseImportFile(p, "csv", name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ps.SourcePath = name
		out = append(out, ps)
	}
	return out
}

// Issue #1403: RadioReference's download page for a trunked system gives a
// printable PDF, the same PDF sorted by talkgroup, a sites CSV and a
// talkgroups CSV (plus two DSD files). Selected together they imported as
// THREE systems for one radio system: one per PDF (same name twice) and the
// joined CSV pair under its file name. They must import as one, under the
// PDF's name and System ID, with the control channels and talkgroups.
func TestImportRRDownloadSetIsOneSystem(t *testing.T) {
	pdf := pdfSystem(t, "testdata/import_mmr.extracted.json", "MMR.pdf")
	sorted := pdfSystem(t, "testdata/import_mmr.extracted.json", "MMR_sorted.pdf")
	batch := append([]parsedSystem{pdf, sorted}, rrExportsOf(t, pdf, "8651")...)

	got, notes := combineUploadSystems(batch)
	if len(got) != 1 {
		names := []string{}
		for _, s := range got {
			names = append(names, fmt.Sprintf("%q (%s)", s.Name, s.SourcePath))
		}
		t.Fatalf("%d systems from one system's download set, want 1: %s", len(got), strings.Join(names, ", "))
	}
	s := got[0]
	if s.Name != pdf.Name || s.SysID != pdf.SysID || s.WACN != pdf.WACN {
		t.Errorf("identity = %q sysid %q wacn %q, want the PDF's %q / %q / %q", s.Name, s.SysID, s.WACN, pdf.Name, pdf.SysID, pdf.WACN)
	}
	if len(s.Talkgroups) != len(pdf.Talkgroups) {
		t.Errorf("%d talkgroups, want %d (the same talkgroups, once each)", len(s.Talkgroups), len(pdf.Talkgroups))
	}
	if len(controlChannels(s)) != len(controlChannels(pdf)) || len(controlChannels(s)) == 0 {
		t.Errorf("%d control channels, want %d", len(controlChannels(s)), len(controlChannels(pdf)))
	}
	if len(s.Sites) != len(pdf.Sites) {
		t.Errorf("%d sites, want %d", len(s.Sites), len(pdf.Sites))
	}
	for _, f := range []string{"MMR.pdf", "MMR_sorted.pdf", "trs_tg_8651.csv", "trs_sites_8651.csv"} {
		if !strings.Contains(s.SourcePath, f) {
			t.Errorf("SourcePath %q does not name %s", s.SourcePath, f)
		}
	}
	if len(notes) == 0 {
		t.Error("no note says the files were merged")
	}

	// And the commit writes one system (it used to refuse: the two PDFs
	// produced two systems of the same name).
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if _, err := mergeIntoConfig(got, mergeOptions{ConfigPath: cfgPath, CSVDir: filepath.Dir(cfgPath)}); err != nil {
		t.Fatalf("merge: %v", err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.Trunking.Systems); n != 1 {
		t.Fatalf("config has %d systems, want 1", n)
	}
}

// The CSV exports alone still join as before (no PDF to give them a name).
func TestImportRRCSVPairAloneUnchanged(t *testing.T) {
	pdf := pdfSystem(t, "testdata/import_mmr.extracted.json", "MMR.pdf")
	got, _ := combineUploadSystems(rrExportsOf(t, pdf, "8651"))
	if len(got) != 1 || got[0].Name != "trs_tg_8651" {
		t.Fatalf("got %d systems (%v), want the joined pair named trs_tg_8651", len(got), got)
	}
}

// Different systems in one upload stay separate: three different PDFs, and a
// CSV pair of a fourth system.
func TestImportDifferentSystemsStaySeparate(t *testing.T) {
	mmr := pdfSystem(t, "testdata/import_mmr.extracted.json", "mmr.pdf")
	rwc := pdfSystem(t, "testdata/import_rwc.extracted.json", "rwc.pdf")
	mar := pdfSystem(t, "testdata/import_maricopa.extracted.json", "maricopa.pdf")
	batch := []parsedSystem{mmr, rwc, mar}
	pair, err := parseImportSources(rrPairSources(t, "trs_tg_2951.csv", "trs_sites_2951.csv"))
	if err != nil {
		t.Fatal(err)
	}
	batch = append(batch, pair...)
	got, notes := combineUploadSystems(batch)
	if len(got) != 4 {
		t.Fatalf("%d systems, want 4: notes %v", len(got), notes)
	}
}

// Two systems that each name a System ID and disagree are never merged, even
// when they share talkgroup numbers (neighbouring systems often reuse them).
func TestImportConflictingSystemIDsNeverMerge(t *testing.T) {
	a := pdfSystem(t, "testdata/import_mmr.extracted.json", "a.pdf")
	b := a
	b.SysID = "165"
	b.Name = "Neighbour"
	if got, _ := combineUploadSystems([]parsedSystem{a, b}); len(got) != 2 {
		t.Fatalf("%d systems, want 2: different System IDs", len(got))
	}
}

// A bare export shares only a few talkgroup IDs with an unrelated PDF: not
// enough to call them one system.
func TestImportFewSharedTalkgroupsDoNotMerge(t *testing.T) {
	pdf := pdfSystem(t, "testdata/import_mmr.extracted.json", "mmr.pdf")
	other := pdf
	other.Talkgroups = append([]parsedTalkgroup(nil), pdf.Talkgroups[:3]...)
	for i := 0; i < 20; i++ {
		other.Talkgroups = append(other.Talkgroups, parsedTalkgroup{Dec: 900000 + uint32(i)})
	}
	other.Sites = nil
	other.SysID, other.WACN, other.Name, other.noIdentity = "", "", "trs_tg_1", true
	if got, _ := combineUploadSystems([]parsedSystem{pdf, other}); len(got) != 2 {
		t.Fatalf("%d systems, want 2: 3 of 23 talkgroups shared", len(got))
	}
}

// A CSV that is neither a RadioReference export nor a GopherTrunk bundle
// (RadioReference's DSD-formatted downloads, say) is named as such, not
// reported as "data at line 1 before any # Section marker" (#1403).
func TestImportUnrecognisedCSVSaysWhat(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dsd_tgs_8651.csv")
	if err := os.WriteFile(p, []byte("P25, BEE00.123, 1001, 50, Normal, \"Fire\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := parseCSVFile(p, csvImportOpts{})
	if err == nil {
		t.Fatal("an unrecognised CSV imported")
	}
	if !strings.Contains(err.Error(), "DSD-formatted downloads are not supported") ||
		strings.Contains(err.Error(), "before any") {
		t.Errorf("error = %v", err)
	}
}
