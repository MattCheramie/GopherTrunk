package panels

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/MattCheramie/GopherTrunk/internal/tui/client"
	"github.com/MattCheramie/GopherTrunk/internal/tui/state"
)

type talkgroupsSort int

const (
	tgSortID talkgroupsSort = iota
	tgSortAlpha
	tgSortPriority
)

func (s talkgroupsSort) String() string {
	switch s {
	case tgSortID:
		return "ID"
	case tgSortAlpha:
		return "AlphaTag"
	case tgSortPriority:
		return "Priority"
	}
	return "?"
}

// TalkgroupsPanel renders all configured talkgroups with a
// substring filter and sort cycle.
type TalkgroupsPanel struct {
	tbl       table.Model
	filter    textinput.Model
	editing   bool
	sortBy    talkgroupsSort
	lastCount int
	lastSort  talkgroupsSort
	lastQuery string
	// view is the rows on screen, in table order: a row is one system's
	// talkgroup, and two systems can use one number (issue #1510), so the
	// cursor maps back by position, never by the ID column.
	view []client.TalkgroupDTO
}

func NewTalkgroups() *TalkgroupsPanel {
	t := table.New(table.WithFocused(true), table.WithColumns(talkgroupsColumns(80)))
	t.SetStyles(tableStyles())
	in := textinput.New()
	in.Placeholder = "filter…"
	in.CharLimit = 64
	in.Width = 32
	in.Prompt = "/"
	return &TalkgroupsPanel{tbl: t, filter: in, sortBy: tgSortID}
}

func (TalkgroupsPanel) Title() string { return "Talkgroups" }

var (
	tgFilterKey  = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	tgSortKey    = key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "sort"))
	tgEscKey     = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "exit filter"))
	tgLockoutKey = key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "toggle lockout"))
	tgScanKey    = key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "toggle scan"))
	tgPriUpKey   = key.NewBinding(key.WithKeys("+", "="), key.WithHelp("+", "priority up"))
	tgPriDownKey = key.NewBinding(key.WithKeys("-", "_"), key.WithHelp("-", "priority down"))
	tgHoldKey    = key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "hold/release"))
	tgAvoidKey   = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "avoid 30m/unavoid"))
)

// tgAvoidMinutes is the timed-lockout length the `a` key applies — the
// same 30 minutes the web console's button and the daemon default use.
const tgAvoidMinutes = 30

func (TalkgroupsPanel) Keys() []key.Binding {
	return []key.Binding{tgFilterKey, tgSortKey, tgLockoutKey, tgScanKey, tgPriUpKey, tgPriDownKey, tgHoldKey, tgAvoidKey}
}

// selectedTalkgroup returns the currently-highlighted row's
// underlying TalkgroupDTO, respecting the active filter+sort.
func (p *TalkgroupsPanel) selectedTalkgroup() (client.TalkgroupDTO, bool) {
	idx := p.tbl.Cursor()
	if idx < 0 || idx >= len(p.view) {
		return client.TalkgroupDTO{}, false
	}
	return p.view[idx], true
}

// tgLabel names a talkgroup row for a toast: its system too, when it has one.
func tgLabel(tg client.TalkgroupDTO) string {
	if tg.System != "" {
		return fmt.Sprintf("TG %d (%s)", tg.ID, tg.System)
	}
	return fmt.Sprintf("TG %d", tg.ID)
}

// sameSystem compares system names the way the daemon's hold / avoid do.
func sameSystem(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// FilterValue exposes the current filter for testing.
func (p *TalkgroupsPanel) FilterValue() string { return p.filter.Value() }

// SetFilterValue sets the filter from a test harness without keystroke
// simulation.
func (p *TalkgroupsPanel) SetFilterValue(v string) {
	p.filter.SetValue(v)
	p.lastCount = -1 // force refresh on next Update
}

// RowCount returns the number of rows currently in the table.
func (p *TalkgroupsPanel) RowCount() int { return len(p.tbl.Rows()) }

// Reveal positions the cursor on the row whose ID (decimal string in
// the first column) matches key. Used by the command palette to land
// the operator on the talkgroup they searched for.
func (p *TalkgroupsPanel) Reveal(key string) {
	for i, row := range p.tbl.Rows() {
		if len(row) > 0 && row[0] == key {
			p.tbl.SetCursor(i)
			return
		}
	}
}

// HandleMouse moves the cursor on a left-click and forwards wheel
// ticks. The first body line is reserved for the filter input +
// sort summary, so chromeRows == 1.
func (p *TalkgroupsPanel) HandleMouse(msg tea.MouseMsg, localY int) tea.Cmd {
	handleTableMouse(&p.tbl, msg, localY, 1)
	return nil
}

func (p *TalkgroupsPanel) Update(msg tea.Msg, s *state.SharedState) (Panel, tea.Cmd) {
	applyThemeIfChanged(msg, &p.tbl)
	switch m := msg.(type) {
	case tea.KeyMsg:
		if p.editing {
			switch {
			case key.Matches(m, tgEscKey):
				p.editing = false
				p.filter.Blur()
				return p, nil
			}
			var cmd tea.Cmd
			p.filter, cmd = p.filter.Update(msg)
			p.refresh(s.Talkgroups)
			return p, cmd
		}
		switch {
		case key.Matches(m, tgFilterKey):
			p.editing = true
			p.filter.Focus()
			return p, textinput.Blink
		case m.String() == "enter":
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			return p, EmitTalkgroupDetail(tg.System, tg.ID)
		case key.Matches(m, tgSortKey):
			p.sortBy = (p.sortBy + 1) % 3
			p.lastSort = -1 // force refresh
			p.refresh(s.Talkgroups)
			return p, nil
		case key.Matches(m, tgLockoutKey):
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			next := !tg.Lockout
			req := state.WriteRequest{
				// No confirmation — toggling lockout is reversible.
				Label: fmt.Sprintf("set lockout=%v on %s", next, tgLabel(tg)),
				Kind:  state.WriteKindUpdateTalkgroup,
				UpdateTalkgroup: &state.UpdateTalkgroupReq{
					ID:      tg.ID,
					System:  tg.System,
					Lockout: &next,
				},
			}
			return p, Emit(req)
		case key.Matches(m, tgScanKey):
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			next := !tg.Scan
			req := state.WriteRequest{
				Label: fmt.Sprintf("set scan=%v on %s", next, tgLabel(tg)),
				Kind:  state.WriteKindUpdateTalkgroup,
				UpdateTalkgroup: &state.UpdateTalkgroupReq{
					ID:     tg.ID,
					System: tg.System,
					Scan:   &next,
				},
			}
			return p, Emit(req)
		case key.Matches(m, tgHoldKey):
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			// Toggle: pressing hold on the held talkgroup releases it. A
			// hold with no system holds the number on every system.
			if h := s.Scanner.Hold; h != nil && h.Talkgroup == tg.ID &&
				(h.System == "" || sameSystem(h.System, tg.System)) {
				return p, Emit(state.WriteRequest{
					Label: fmt.Sprintf("release hold on %s", tgLabel(tg)),
					Kind:  state.WriteKindTalkgroupReleaseHold,
				})
			}
			// The hold names the row's system, so it follows this system's
			// talkgroup, not every talkgroup with the number (issue #1510).
			return p, Emit(state.WriteRequest{
				Label:         fmt.Sprintf("hold %s", tgLabel(tg)),
				Kind:          state.WriteKindTalkgroupHold,
				TalkgroupHold: &state.TalkgroupHoldReq{ID: tg.ID, System: tg.System},
			})
		case key.Matches(m, tgAvoidKey):
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			if sys, ok := talkgroupAvoid(s.Scanner.Avoids, tg.System, tg.ID); ok {
				// Clear the avoid that covers the row, under the system it
				// was set for (none = every system).
				return p, Emit(state.WriteRequest{
					Label:          fmt.Sprintf("clear avoid on %s", tgLabel(tg)),
					Kind:           state.WriteKindTalkgroupUnavoid,
					TalkgroupAvoid: &state.TalkgroupAvoidReq{ID: tg.ID, System: sys},
				})
			}
			return p, Emit(state.WriteRequest{
				Label:          fmt.Sprintf("avoid %s for %d min", tgLabel(tg), tgAvoidMinutes),
				Kind:           state.WriteKindTalkgroupAvoid,
				TalkgroupAvoid: &state.TalkgroupAvoidReq{ID: tg.ID, System: tg.System, Minutes: tgAvoidMinutes},
			})
		case key.Matches(m, tgPriUpKey), key.Matches(m, tgPriDownKey):
			tg, ok := p.selectedTalkgroup()
			if !ok {
				return p, nil
			}
			delta := 1
			if key.Matches(m, tgPriDownKey) {
				delta = -1
			}
			next := tg.Priority + delta
			if next < 0 {
				next = 0
			}
			if next > 99 {
				next = 99
			}
			req := state.WriteRequest{
				Label: fmt.Sprintf("set priority=%d on %s", next, tgLabel(tg)),
				Kind:  state.WriteKindUpdateTalkgroup,
				UpdateTalkgroup: &state.UpdateTalkgroupReq{
					ID:       tg.ID,
					System:   tg.System,
					Priority: &next,
				},
			}
			return p, Emit(req)
		}
	}
	if p.lastCount != len(s.Talkgroups) || p.lastSort != p.sortBy || p.lastQuery != p.filter.Value() {
		p.refresh(s.Talkgroups)
	}
	var cmd tea.Cmd
	p.tbl, cmd = p.tbl.Update(msg)
	return p, cmd
}

func (p *TalkgroupsPanel) refresh(tgs []client.TalkgroupDTO) {
	q := p.filter.Value()
	filtered := make([]client.TalkgroupDTO, 0, len(tgs))
	for _, tg := range tgs {
		if q != "" && !(containsFold(tg.AlphaTag, q) || containsFold(tg.Description, q) || containsFold(tg.Tag, q) || containsFold(tg.Group, q) || containsFold(tg.System, q)) {
			continue
		}
		filtered = append(filtered, tg)
	}
	switch p.sortBy {
	case tgSortID:
		sort.SliceStable(filtered, func(i, j int) bool {
			if filtered[i].ID != filtered[j].ID {
				return filtered[i].ID < filtered[j].ID
			}
			return filtered[i].System < filtered[j].System
		})
	case tgSortAlpha:
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].AlphaTag < filtered[j].AlphaTag })
	case tgSortPriority:
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Priority > filtered[j].Priority })
	}
	rows := make([]table.Row, 0, len(filtered))
	for _, tg := range filtered {
		lock := ""
		if tg.Lockout {
			lock = "✓"
		}
		scan := "✓"
		if !tg.Scan {
			scan = ""
		}
		system := tg.System
		if system == "" {
			system = "(all)"
		}
		rows = append(rows, table.Row{
			fmt.Sprintf("%d", tg.ID),
			system,
			tg.AlphaTag,
			tg.Tag,
			tg.Group,
			tg.Mode,
			fmt.Sprintf("%d", tg.Priority),
			lock,
			scan,
		})
	}
	p.tbl.SetRows(rows)
	p.view = filtered
	p.lastCount = len(tgs)
	p.lastSort = p.sortBy
	p.lastQuery = q
}

func (p *TalkgroupsPanel) View(width, height int, focused bool, s *state.SharedState) string {
	p.tbl.SetColumns(talkgroupsColumns(width))
	p.tbl.SetWidth(width)
	if height > 6 {
		p.tbl.SetHeight(height - 4)
	}
	status := fmt.Sprintf("(sort: %s, %d rows%s)", p.sortBy.String(), len(p.tbl.Rows()), talkgroupScanStatus(s))
	body := p.filter.View() + "  " + dashDim.Render(status) + "\n" + p.tbl.View()
	return panelFrame("Talkgroups", width, height, focused, body)
}

// talkgroupScanStatus renders the live hold / timed-avoid state the `h`
// and `a` keys toggle, so the operator can see what the scanner is doing
// without leaving the panel. Empty when neither is active.
func talkgroupScanStatus(s *state.SharedState) string {
	if s == nil {
		return ""
	}
	out := ""
	if h := s.Scanner.Hold; h != nil {
		out += fmt.Sprintf(", HOLD TG %d", h.Talkgroup)
	}
	if n := len(s.Scanner.Avoids); n > 0 {
		out += fmt.Sprintf(", %d avoided", n)
	}
	return out
}

// talkgroupAvoid finds the live timed lockout that covers system's
// talkgroup tg: one set for that system, or one with no system (every
// system). It returns the avoid's own system, which is what clears it.
func talkgroupAvoid(avoids []client.TalkgroupAvoidDTO, system string, tg uint32) (string, bool) {
	for _, a := range avoids {
		if a.Talkgroup == tg && (a.System == "" || sameSystem(a.System, system)) {
			return a.System, true
		}
	}
	return "", false
}

func talkgroupsColumns(w int) []table.Column {
	if w < 60 {
		w = 60
	}
	idW := 8
	sysW := w * 14 / 100
	alphaW := w * 20 / 100
	tagW := w * 10 / 100
	groupW := w * 12 / 100
	modeW := 8
	priW := 5
	lockW := 5
	scanW := 5
	used := idW + sysW + alphaW + tagW + groupW + modeW + priW + lockW + scanW + 18
	if used >= w {
		alphaW -= used - w + 1
	}
	return []table.Column{
		{Title: "ID", Width: idW},
		{Title: "System", Width: sysW},
		{Title: "Alpha", Width: alphaW},
		{Title: "Tag", Width: tagW},
		{Title: "Group", Width: groupW},
		{Title: "Mode", Width: modeW},
		{Title: "Pri", Width: priW},
		{Title: "Lock", Width: lockW},
		{Title: "Scan", Width: scanW},
	}
}
