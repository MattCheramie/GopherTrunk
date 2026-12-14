package panels

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/MattCheramie/GopherTrunk/internal/tui/client"
	"github.com/MattCheramie/GopherTrunk/internal/tui/state"
)

func TestTalkgroupsPanel_Filter(t *testing.T) {
	p := NewTalkgroups()
	s := &state.SharedState{
		Talkgroups: []client.TalkgroupDTO{
			{ID: 1, AlphaTag: "Dispatch"},
			{ID: 2, AlphaTag: "Tac1"},
			{ID: 3, AlphaTag: "Fire"},
		},
	}
	// First Update populates the table (3 rows).
	_, _ = p.Update(tea.WindowSizeMsg{Width: 120, Height: 30}, s)
	if p.RowCount() != 3 {
		t.Fatalf("initial rows = %d, want 3", p.RowCount())
	}

	// Apply a filter: should narrow to 1 row.
	p.SetFilterValue("disp")
	_, _ = p.Update(tea.WindowSizeMsg{Width: 120, Height: 30}, s)
	if p.RowCount() != 1 {
		t.Errorf("filtered rows = %d, want 1 (matching 'Dispatch')", p.RowCount())
	}

	// Empty filter restores all rows.
	p.SetFilterValue("")
	_, _ = p.Update(tea.WindowSizeMsg{Width: 120, Height: 30}, s)
	if p.RowCount() != 3 {
		t.Errorf("after clearing filter rows = %d, want 3", p.RowCount())
	}
}

// drainWriteRequest runs a panel Cmd and returns the WriteRequest it
// emitted, failing the test when it emitted something else.
func drainWriteRequest(t *testing.T, cmd tea.Cmd) state.WriteRequest {
	t.Helper()
	if cmd == nil {
		t.Fatal("key produced no Cmd")
	}
	msg, ok := cmd().(WriteActionMsg)
	if !ok {
		t.Fatalf("Cmd produced %T, want WriteActionMsg", cmd())
	}
	return msg.Request
}

// TestTalkgroupsPanel_HoldAndAvoidKeys pins the `h` / `a` toggles: on an
// unheld talkgroup `h` emits a hold for that ID, on the held one it emits
// a release; `a` emits a 30-minute avoid, or an unavoid when the
// talkgroup is already in the live avoid list.
func TestTalkgroupsPanel_HoldAndAvoidKeys(t *testing.T) {
	p := NewTalkgroups()
	s := &state.SharedState{
		Talkgroups: []client.TalkgroupDTO{{ID: 101, AlphaTag: "Dispatch"}},
	}
	_, _ = p.Update(tea.WindowSizeMsg{Width: 120, Height: 30}, s)

	hold := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}}
	avoid := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}}

	_, cmd := p.Update(hold, s)
	r := drainWriteRequest(t, cmd)
	if r.Kind != state.WriteKindTalkgroupHold || r.TalkgroupHold == nil || r.TalkgroupHold.ID != 101 {
		t.Fatalf("h on unheld TG = %+v, want hold of 101", r)
	}

	s.Scanner.Hold = &client.TalkgroupHoldDTO{Talkgroup: 101}
	_, cmd = p.Update(hold, s)
	if r := drainWriteRequest(t, cmd); r.Kind != state.WriteKindTalkgroupReleaseHold {
		t.Fatalf("h on the held TG = %+v, want release", r)
	}

	_, cmd = p.Update(avoid, s)
	r = drainWriteRequest(t, cmd)
	if r.Kind != state.WriteKindTalkgroupAvoid || r.TalkgroupAvoid == nil ||
		r.TalkgroupAvoid.ID != 101 || r.TalkgroupAvoid.Minutes != tgAvoidMinutes {
		t.Fatalf("a on an unavoided TG = %+v, want 30 min avoid of 101", r)
	}

	s.Scanner.Avoids = []client.TalkgroupAvoidDTO{{Talkgroup: 101}}
	_, cmd = p.Update(avoid, s)
	r = drainWriteRequest(t, cmd)
	if r.Kind != state.WriteKindTalkgroupUnavoid || r.TalkgroupAvoid == nil || r.TalkgroupAvoid.ID != 101 {
		t.Fatalf("a on an avoided TG = %+v, want unavoid of 101", r)
	}
}

// Issue #1510: two systems that use one number are two rows. The cursor
// maps back by position (the ID column alone would pick the first system's
// row), and every write names the row's system.
func TestTalkgroupsPanel_RowsArePerSystem(t *testing.T) {
	p := NewTalkgroups()
	s := &state.SharedState{
		Talkgroups: []client.TalkgroupDTO{
			{ID: 100, System: "Virginia STARS", AlphaTag: "VSP App 3"},
			{ID: 100, System: "King George County", AlphaTag: "KGFR Main", Scan: true},
		},
	}
	_, _ = p.Update(tea.WindowSizeMsg{Width: 120, Height: 30}, s)
	if p.RowCount() != 2 {
		t.Fatalf("rows = %d, want 2", p.RowCount())
	}
	// Sorted by ID, then system: King George first, STARS second.
	_, _ = p.Update(tea.KeyMsg{Type: tea.KeyDown}, s)

	_, cmd := p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}}, s)
	r := drainWriteRequest(t, cmd)
	if r.UpdateTalkgroup == nil || r.UpdateTalkgroup.ID != 100 || r.UpdateTalkgroup.System != "Virginia STARS" {
		t.Fatalf("l on STARS' row = %+v, want lockout of Virginia STARS 100", r.UpdateTalkgroup)
	}

	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}}, s)
	r = drainWriteRequest(t, cmd)
	if r.TalkgroupHold == nil || r.TalkgroupHold.System != "Virginia STARS" {
		t.Fatalf("h on STARS' row = %+v, want a hold on Virginia STARS", r.TalkgroupHold)
	}

	// A hold on King George's 100 is not a hold on STARS' 100...
	s.Scanner.Hold = &client.TalkgroupHoldDTO{System: "King George County", Talkgroup: 100}
	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}}, s)
	if r := drainWriteRequest(t, cmd); r.Kind != state.WriteKindTalkgroupHold {
		t.Fatalf("h on STARS' row with King George held = %+v, want a hold", r)
	}
	// ...but an avoid for every system covers it, and is cleared as such.
	s.Scanner.Avoids = []client.TalkgroupAvoidDTO{{Talkgroup: 100}}
	_, cmd = p.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}}, s)
	r = drainWriteRequest(t, cmd)
	if r.Kind != state.WriteKindTalkgroupUnavoid || r.TalkgroupAvoid.System != "" {
		t.Fatalf("a under an every-system avoid = %+v, want its unavoid", r)
	}
}
