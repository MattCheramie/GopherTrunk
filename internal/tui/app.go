// Package tui is the GopherTrunk TUI — a read-only operator view
// over the daemon's REST + SSE API. The root Model dispatches
// keystrokes to one of eight panels and runs a fan of polling Cmds
// + a long-lived SSE pump to keep its SharedState fresh.
package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/MattCheramie/GopherTrunk/internal/tui/client"
	"github.com/MattCheramie/GopherTrunk/internal/tui/panels"
	"github.com/MattCheramie/GopherTrunk/internal/tui/state"
	"github.com/MattCheramie/GopherTrunk/internal/tui/theme"
)

// Options controls the TUI's startup behaviour.
type Options struct {
	NoColor bool
	// Write enables the TUI's mutation keybindings. AND-ed with
	// the daemon's /api/v1/mutations capability — both must agree
	// for write-side keys to fire.
	Write bool
}

// Model is the root bubbletea model.
type Model struct {
	cli    *client.Client
	opts   Options
	styles styles
	keys   globalKeys
	help   help.Model

	width, height int
	active        state.PanelKind
	panels        []panels.Panel
	shared        *state.SharedState

	eventCh    <-chan client.Event
	sseCancel  func()
	sseRetries int

	confirm *confirmModal
	detail  *detailModal
	palette *paletteModel

	// tabRects caches the bounding boxes of each tab in the most
	// recently rendered tab strip. Mouse hit-testing reads it to map
	// a click to a panel.
	tabRects []tabRect

	historyLoaded bool
	toastUntil    time.Time
}

// New constructs a Model pointed at cli.
func New(cli *client.Client, opts Options) *Model {
	st := newStyles(opts.NoColor)
	shared := &state.SharedState{
		EventLog:   NewRingBuf[client.Event](500),
		ToneAlerts: NewRingBuf[client.Event](100),
		Server:     cli.Base(),
		Metrics:    map[string]float64{},
	}
	m := &Model{
		cli:     cli,
		opts:    opts,
		styles:  st,
		keys:    newGlobalKeys(),
		help:    help.New(),
		shared:  shared,
		palette: newPalette(),
		panels: []panels.Panel{
			panels.NewDashboard(),
			panels.NewSystems(),
			panels.NewTalkgroups(),
			panels.NewActive(),
			panels.NewHistory(),
			panels.NewEvents(),
			panels.NewTones(),
			panels.NewMetrics(),
			panels.NewDevices(),
			panels.NewScanner(),
			panels.NewHunt(),
			panels.NewSettings(),
			panels.NewImport(),
		},
	}
	return m
}

// Init kicks off the initial polling fan + SSE connect.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		cmdPollHealth(m.cli),
		cmdPollVersion(m.cli),
		cmdPollSystems(m.cli),
		cmdPollTalkgroups(m.cli),
		cmdPollActive(m.cli),
		cmdPollMetrics(m.cli),
		cmdPollHistory(m.cli, client.HistoryFilter{Limit: 100}),
		cmdPollDevices(m.cli),
		cmdPollScanner(m.cli),
		cmdPollHunt(m.cli),
		cmdPollAudio(m.cli),
		cmdPollRuntime(m.cli),
		cmdMutationStatus(m.cli),
		connectSSE(m.cli),
	)
}

// Update is the bubbletea reducer. Order matters: window/quit/help
// are handled at the root, then SSE/poll msgs update SharedState,
// then the active panel gets the message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		_ = m // handled below
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case tea.MouseMsg:
		if cmd, consumed := m.handleMouseMsg(msg); consumed {
			return m, cmd
		}
	case tea.KeyMsg:
		// Palette captures keys when open. Always evaluated first so
		// the operator can dismiss/run actions even from inside a
		// modal-less state.
		if m.palette != nil && m.palette.open {
			if cmd := m.handlePaletteKey(msg); cmd != nil {
				return m, cmd
			}
			return m, nil
		}
		// Help overlay captures keys when open. ? or esc closes.
		if m.help.ShowAll {
			switch msg.String() {
			case "?", "esc", "q":
				m.help.ShowAll = false
			}
			return m, nil
		}
		// Modal capture: when a confirmation is pending, every key
		// goes to the modal — global nav and panels are frozen.
		if m.confirm != nil {
			switch msg.String() {
			case "y", "Y", "enter":
				req := m.confirm.req
				m.confirm = nil
				return m, m.dispatchWrite(req)
			case "n", "N", "esc":
				m.confirm = nil
				m.toast("cancelled")
				return m, nil
			}
			return m, nil // swallow other keys while modal is up
		}
		// Detail modal: dismissable with esc / q / enter; all other
		// keys are swallowed so the modal stays focused.
		if m.detail != nil {
			switch msg.String() {
			case "esc", "q", "enter":
				m.detail = nil
				return m, nil
			}
			return m, nil
		}
		// Quit & global navigation always win.
		switch {
		case key.Matches(msg, m.keys.Quit):
			if m.sseCancel != nil {
				m.sseCancel()
			}
			return m, tea.Quit
		case key.Matches(msg, m.keys.Help):
			m.help.ShowAll = !m.help.ShowAll
			return m, nil
		case key.Matches(msg, m.keys.Palette):
			m.openPalette()
			return m, nil
		case key.Matches(msg, m.keys.ToggleTheme):
			return m, m.toggleTheme()
		case key.Matches(msg, m.keys.NextPanel):
			m.cyclePanel(1)
			return m, nil
		case key.Matches(msg, m.keys.PrevPanel):
			m.cyclePanel(-1)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel1):
			m.jumpToVisible(0)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel2):
			m.jumpToVisible(1)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel3):
			m.jumpToVisible(2)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel4):
			m.jumpToVisible(3)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel5):
			m.jumpToVisible(4)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel6):
			m.jumpToVisible(5)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel7):
			m.jumpToVisible(6)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel8):
			m.jumpToVisible(7)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel9):
			m.jumpToVisible(8)
			return m, nil
		case key.Matches(msg, m.keys.JumpPanel0):
			m.jumpToVisible(9)
			return m, nil
		}

	case pollHealthMsg:
		m.shared.Health = msg.h
		m.shared.HealthErr = msg.err
		if msg.err != nil {
			m.toast(fmt.Sprintf("health: %v", msg.err))
		}
		cmds = append(cmds, scheduleAfter(pollHealthEvery, cmdPollHealth(m.cli)))

	case pollVersionMsg:
		if msg.err == nil {
			m.shared.Version = msg.v
		}

	case pollSystemsMsg:
		if msg.err == nil {
			m.shared.Systems = msg.s
		} else {
			m.toast(fmt.Sprintf("systems: %v", msg.err))
		}
		cmds = append(cmds, scheduleAfter(pollSystemsEvery, cmdPollSystems(m.cli)))

	case pollTalkgroupsMsg:
		if msg.err == nil {
			m.shared.Talkgroups = msg.tg
		} else {
			m.toast(fmt.Sprintf("talkgroups: %v", msg.err))
		}
		cmds = append(cmds, scheduleAfter(pollTalkgroupsEvery, cmdPollTalkgroups(m.cli)))

	case pollActiveMsg:
		if msg.err == nil {
			m.shared.ActiveCalls = msg.calls
			m.shared.LastPoll = time.Now()
		} else {
			m.toast(fmt.Sprintf("active: %v", msg.err))
		}
		cmds = append(cmds, scheduleAfter(pollActiveEvery, cmdPollActive(m.cli)))

	case pollMetricsMsg:
		if msg.err == nil {
			m.shared.Metrics = msg.m
		}
		cmds = append(cmds, scheduleAfter(pollMetricsEvery, cmdPollMetrics(m.cli)))

	case pollDevicesMsg:
		m.shared.Devices = msg.devs
		m.shared.DevicesErr = msg.err
		cmds = append(cmds, scheduleAfter(pollDevicesEvery, cmdPollDevices(m.cli)))

	case pollScannerMsg:
		if msg.err == nil {
			m.shared.Scanner = msg.s
		}
		m.shared.ScannerErr = msg.err
		cmds = append(cmds, scheduleAfter(pollScannerEvery, cmdPollScanner(m.cli)))

	case pollHuntMsg:
		if msg.err == nil {
			m.shared.Hunt = msg.s
		}
		m.shared.HuntErr = msg.err
		cmds = append(cmds, scheduleAfter(pollHuntEvery, cmdPollHunt(m.cli)))

	case pollAudioMsg:
		if msg.err == nil {
			m.shared.Audio = msg.a
		}
		m.shared.AudioErr = msg.err
		cmds = append(cmds, scheduleAfter(pollAudioEvery, cmdPollAudio(m.cli)))

	case pollRuntimeMsg:
		if msg.err == nil {
			m.shared.Runtime = msg.r
			// web.tabs may now hide the active panel — snap to the
			// first visible tab so the operator isn't stranded on a
			// hidden one.
			m.clampActive()
		}
		m.shared.RuntimeErr = msg.err
		cmds = append(cmds, scheduleAfter(pollRuntimeEvery, cmdPollRuntime(m.cli)))

	case pollHistoryMsg:
		m.shared.History = msg.rows
		m.shared.HistoryErr = msg.err
		m.historyLoaded = true

	case sseUpMsg:
		if m.sseCancel != nil {
			m.sseCancel()
		}
		m.eventCh = msg.ch
		m.sseCancel = msg.cancel
		m.sseRetries = 0
		cmds = append(cmds, listenSSE(m.eventCh))

	case eventMsg:
		ring, _ := m.shared.EventLog.(*RingBuf[client.Event])
		if ring != nil {
			ring.Push(msg.ev)
		}
		switch msg.ev.Kind {
		case "tone.alert":
			tones, _ := m.shared.ToneAlerts.(*RingBuf[client.Event])
			if tones != nil {
				tones.Push(msg.ev)
			}
		case "sdr.attached", "sdr.detached":
			// Refresh the devices snapshot now rather than waiting
			// for the next poll tick.
			cmds = append(cmds, cmdPollDevices(m.cli))
		case "call.start", "call.end":
			cmds = append(cmds, cmdPollActive(m.cli))
			cmds = append(cmds, cmdPollScanner(m.cli))
		case "cchunt.progress", "cchunt.failed", "cc.locked", "cc.lost":
			cmds = append(cmds, cmdPollScanner(m.cli))
		case "audio.state":
			// Refresh the audio snapshot now rather than waiting
			// for the next 3 s poll. Multiple TUIs / clients
			// converge on volume / mute / record state inside one
			// SSE round-trip instead of one full poll period.
			cmds = append(cmds, cmdPollAudio(m.cli))
		}
		cmds = append(cmds, listenSSE(m.eventCh))

	case sseDownMsg:
		m.sseRetries++
		backoff := time.Duration(1<<m.sseRetries) * time.Second
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
		m.toast("event stream disconnected — reconnecting in " + backoff.Truncate(time.Second).String())
		cmds = append(cmds, tea.Tick(backoff, func(time.Time) tea.Msg { return connectSSE(m.cli)() }))

	case pollMutationStatusMsg:
		// /api/v1/mutations only fails on a network error; an
		// older daemon that doesn't know the route yields a
		// zero-value status. WriteEnabled is the AND of the
		// daemon's allow_mutations and the TUI's --write flag.
		m.shared.Mutations = msg.s
		m.shared.WriteEnabled = m.opts.Write && msg.s.AllowMutations

	case panels.WriteActionMsg:
		if !m.shared.WriteEnabled {
			m.toast("mutations disabled — pass --write to the TUI; daemon must allow mutations (api.auth.mode != disabled or legacy api.allow_mutations: true)")
			return m, nil
		}
		// requestConfirm either fires the request now or stashes
		// it for the modal. The returned Cmd is non-nil only on
		// the immediate-fire path.
		if cmd := m.requestConfirm(msg.Request); cmd != nil {
			cmds = append(cmds, cmd)
		}

	case panels.SystemDetailMsg:
		cmds = append(cmds, cmdFetchSystemDetail(m.cli, msg.Name))

	case panels.TalkgroupDetailMsg:
		cmds = append(cmds, cmdFetchTalkgroupDetail(m.cli, msg.System, msg.ID))

	case systemDetailResultMsg:
		if msg.err != nil {
			m.toast(fmt.Sprintf("system: %v", msg.err))
		} else {
			body := formatSystemDetail(msg.s)
			if msg.report != "" {
				body += "\n\n" + msg.report
			}
			m.openDetail("System: "+msg.s.Name, body)
		}

	case talkgroupDetailResultMsg:
		if msg.err != nil {
			m.toast(fmt.Sprintf("talkgroup: %v", msg.err))
		} else {
			m.openDetail(fmt.Sprintf("Talkgroup %d", msg.tg.ID), formatTalkgroupDetail(msg.tg))
		}

	case writeResultMsg:
		if msg.Err != nil {
			m.toast(formatMutationErr(msg.Label, msg.Err))
		} else if msg.Label != "" {
			m.toast(msg.Label + " ok")
		}
		// Refresh the dependent surfaces immediately so the UI
		// reflects the mutation without waiting for the next
		// poll tick.
		cmds = append(cmds,
			cmdPollActive(m.cli),
			cmdPollTalkgroups(m.cli),
		)

	case panels.ImportUploadMsg:
		cmds = append(cmds, cmdImportUpload(m.cli, msg.Paths))

	case panels.ImportCommitMsg:
		cmds = append(cmds, cmdImportCommit(m.cli, msg.ID, msg.Force))

	case panels.ImportDiscardMsg:
		cmds = append(cmds, cmdImportDiscard(m.cli, msg.ID))

	case settingsWriteMsg:
		if msg.Err != nil {
			m.toast(formatMutationErr(msg.Label, msg.Err))
			// Dispatch the inline error back to the Settings panel
			// on the next tick so it can re-focus the failing row.
			cmds = append(cmds, func() tea.Msg {
				return panels.SettingsErrorMsg{Field: msg.Field, Message: msg.Err.Error()}
			})
		} else {
			m.toast(msg.Label + " ok")
			cmds = append(cmds, cmdPollRuntime(m.cli))
		}
	}

	// Forward to active panel.
	updated, cmd := m.panels[m.active].Update(msg, m.shared)
	m.panels[m.active] = updated
	if cmd != nil {
		cmds = append(cmds, cmd)
	}

	// History panel reload-on-demand.
	if m.active == state.PanelHistory {
		if hp, ok := m.panels[state.PanelHistory].(*panels.HistoryPanel); ok && hp.ReloadRequested() {
			cmds = append(cmds, cmdPollHistory(m.cli, client.HistoryFilter{Limit: 200}))
		}
	}

	return m, tea.Batch(cmds...)
}

// View renders the chrome (tabs, status bar) and delegates the body
// to the active panel.
func (m *Model) View() string {
	if m.width == 0 || m.height == 0 {
		return "starting…"
	}
	tabs := m.renderTabs()
	status := m.renderStatusBar()
	bodyH := m.height - lipgloss.Height(tabs) - lipgloss.Height(status)
	if bodyH < 4 {
		bodyH = 4
	}
	body := m.panels[m.active].View(m.width, bodyH, true, m.shared)
	full := lipgloss.JoinVertical(lipgloss.Left, tabs, body, status)
	if m.activeModal() {
		return m.renderModal(m.width, m.height, full)
	}
	return full
}

// visiblePanels returns the panels in display order with any switched
// off via web.tabs (carried on the runtime snapshot) filtered out. The
// nav bar, tab cycling, jump keys and mouse hit-testing all key off this
// list so a hidden tab disappears everywhere consistently. At least one
// panel is always kept so navigation can never strand the operator.
func (m *Model) visiblePanels() []state.PanelKind {
	hidden := make(map[string]bool, len(m.shared.Runtime.HiddenTabs))
	for _, k := range m.shared.Runtime.HiddenTabs {
		hidden[k] = true
	}
	vis := make([]state.PanelKind, 0, len(m.panels))
	for i := range m.panels {
		kind := state.PanelKind(i)
		if hidden[kind.Key()] {
			continue
		}
		vis = append(vis, kind)
	}
	if len(vis) == 0 {
		vis = append(vis, state.PanelDashboard)
	}
	return vis
}

// jumpToVisible activates the n-th (0-based) visible tab, ignoring
// out-of-range jumps so a number key bound past the end of a trimmed
// nav is a no-op.
func (m *Model) jumpToVisible(n int) {
	vis := m.visiblePanels()
	if n >= 0 && n < len(vis) {
		m.active = vis[n]
	}
}

// cyclePanel advances the active tab by delta within the visible list,
// wrapping at both ends.
func (m *Model) cyclePanel(delta int) {
	vis := m.visiblePanels()
	cur := 0
	for i, k := range vis {
		if k == m.active {
			cur = i
			break
		}
	}
	n := len(vis)
	m.active = vis[((cur+delta)%n+n)%n]
}

// clampActive snaps the active tab to the first visible one when the
// current selection has been hidden (e.g. config changed under us).
func (m *Model) clampActive() {
	vis := m.visiblePanels()
	for _, k := range vis {
		if k == m.active {
			return
		}
	}
	m.active = vis[0]
}

func (m *Model) renderTabs() string {
	// Build the visible label set first so we can decide if we need to
	// collapse for narrow terminals. Display numbers track visible
	// position so they match the 1-9/0 jump keys.
	vis := m.visiblePanels()
	labels := make([]string, len(vis))
	for i, kind := range vis {
		labels[i] = fmt.Sprintf("%d %s", i+1, m.panels[kind].Title())
	}
	// Estimate width: each tab gets 2 padding cells + label runes + 1 separator.
	full := 0
	for _, l := range labels {
		full += lipgloss.Width(l) + 3
	}
	// Below the natural width, switch to compact mode: render the
	// active tab fully + the panel index sequence "1·2·3·…" with the
	// active index inverted, plus a "more" pill that opens the
	// palette filtered to panel jumps.
	if m.width > 0 && full > m.width {
		return m.renderCompactTabs(vis, labels)
	}
	parts := make([]string, 0, len(vis))
	rects := make([]tabRect, 0, len(vis))
	x := 0
	for i, kind := range vis {
		var rendered string
		if kind == m.active {
			rendered = m.styles.activeTab.Render(labels[i])
		} else {
			rendered = m.styles.tab.Render(labels[i])
		}
		parts = append(parts, rendered)
		w := lipgloss.Width(rendered)
		rects = append(rects, tabRect{kind: kind, xStart: x, xEnd: x + w})
		x += w + 1 // +1 for the separator space
	}
	m.tabRects = rects
	return strings.Join(parts, " ")
}

// renderCompactTabs is the narrow-terminal fallback: a strip of
// numeric indices ("1 2 3 …") with the active one labelled fully, and
// a trailing "more" pill that points the operator at ctrl+p.
func (m *Model) renderCompactTabs(vis []state.PanelKind, labels []string) string {
	parts := make([]string, 0, len(vis)+1)
	rects := make([]tabRect, 0, len(vis))
	x := 0
	for i, kind := range vis {
		var rendered string
		if kind == m.active {
			rendered = m.styles.activeTab.Render(labels[i])
		} else {
			rendered = m.styles.tab.Render(fmt.Sprintf("%d", i+1))
		}
		parts = append(parts, rendered)
		w := lipgloss.Width(rendered)
		rects = append(rects, tabRect{kind: kind, xStart: x, xEnd: x + w})
		x += w + 1
	}
	m.tabRects = rects
	parts = append(parts, m.styles.help.Render("⌃P more"))
	return strings.Join(parts, " ")
}

func (m *Model) renderStatusBar() string {
	left := fmt.Sprintf("server=%s", m.shared.Server)
	if m.shared.HealthErr != nil {
		left = m.styles.error.Render("● ") + left
	} else if m.shared.Health.Status != "" {
		left = m.styles.ok.Render("● ") + left
	}
	right := fmt.Sprintf("active=%d  events=%d  tones=%d",
		len(m.shared.ActiveCalls),
		m.shared.EventLog.Len(),
		m.shared.ToneAlerts.Len())
	help := m.styles.help.Render("tab:next  ⌃P:cmd  ?:help  q:quit")
	toast := ""
	if m.shared.Toast != "" && time.Now().Before(m.toastUntil) {
		toast = m.styles.toast.Render(m.shared.Toast)
	}
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right) - lipgloss.Width(help) - lipgloss.Width(toast) - 4
	if gap < 1 {
		gap = 1
	}
	bar := left + strings.Repeat(" ", gap) + toast + "  " + right + "  " + help
	return m.styles.statusBar.Width(m.width).Render(bar)
}

func (m *Model) toast(s string) {
	m.shared.Toast = s
	m.toastUntil = time.Now().Add(4 * time.Second)
}

// toggleTheme cycles the active palette between the dark and
// monochrome presets. The root model's cached styles are rebuilt
// in place, and panels.ThemeChangedMsg is broadcast so every
// bubbles/table-backed panel re-applies its cached table styles
// on the next Update. Surfaces a toast so the operator sees the
// switch is real even on terminals where the palette delta is
// subtle (e.g. monochrome where the renderer also strips ANSI).
func (m *Model) toggleTheme() tea.Cmd {
	current := theme.Theme()
	var next theme.Palette
	label := "monochrome"
	if current.Accent == "" {
		next = theme.DarkPalette()
		label = "dark"
	} else {
		next = theme.MonochromePalette()
	}
	theme.Set(next)
	m.styles = newStyles(false)
	m.toast("theme: " + label)
	return func() tea.Msg { return panels.ThemeChangedMsg{} }
}

// dispatchWrite turns a state.WriteRequest into the matching write
// Cmd. The Cmd's outcome arrives back as writeResultMsg, which the
// Update loop surfaces as a toast and uses to refresh dependent
// reads.
func (m *Model) dispatchWrite(r state.WriteRequest) tea.Cmd {
	switch r.Kind {
	case state.WriteKindEndCall:
		if r.EndCall == nil {
			return nil
		}
		return cmdEndCall(m.cli, r.EndCall.DeviceSerial, r.EndCall.Reason, r.Label)
	case state.WriteKindUpdateTalkgroup:
		if r.UpdateTalkgroup == nil {
			return nil
		}
		return cmdUpdateTalkgroup(m.cli,
			r.UpdateTalkgroup.System,
			r.UpdateTalkgroup.ID,
			r.UpdateTalkgroup.Priority,
			r.UpdateTalkgroup.Lockout,
			r.UpdateTalkgroup.Scan,
			r.Label)
	case state.WriteKindSweepRetention:
		return cmdSweepRetention(m.cli)
	case state.WriteKindResetTone:
		if r.ResetTone == nil {
			return nil
		}
		return cmdResetTone(m.cli, r.ResetTone.DeviceSerial)
	case state.WriteKindScannerMode:
		if r.ScannerMode == nil {
			return nil
		}
		return cmdScannerSetMode(m.cli, r.ScannerMode.Mode, r.Label)
	case state.WriteKindScannerHuntHold:
		if r.ScannerHunt == nil {
			return nil
		}
		return cmdScannerHuntHold(m.cli, r.ScannerHunt.System, r.Label)
	case state.WriteKindScannerHuntResume:
		if r.ScannerHunt == nil {
			return nil
		}
		return cmdScannerHuntResume(m.cli, r.ScannerHunt.System, r.Label)
	case state.WriteKindScannerHuntRetune:
		if r.ScannerHunt == nil {
			return nil
		}
		return cmdScannerHuntRetune(m.cli, r.ScannerHunt.System, r.Label)
	case state.WriteKindHuntStop:
		return cmdHuntStop(m.cli, r.Label)
	case state.WriteKindHuntStart:
		if r.Hunt == nil {
			return nil
		}
		return cmdHuntStart(m.cli, client.HuntStartRequest{
			Bands:      r.Hunt.Bands,
			Candidates: r.Hunt.Candidates,
			NoSweep:    len(r.Hunt.Candidates) > 0 && len(r.Hunt.Bands) == 0,
			Survey:     r.Hunt.Survey,
			Name:       r.Hunt.Name,
			Serial:     r.Hunt.Serial,
			Protocol:   r.Hunt.Protocol,
		}, r.Label)
	case state.WriteKindHuntCapture:
		if r.HuntCapture == nil {
			return nil
		}
		return cmdHuntCapture(m.cli, client.HuntCaptureRequest{
			FreqHz: r.HuntCapture.FreqHz,
			Target: r.HuntCapture.Target,
		}, r.Label)
	case state.WriteKindScannerConvHold:
		return cmdScannerConvHold(m.cli, r.Label)
	case state.WriteKindScannerConvResume:
		return cmdScannerConvResume(m.cli, r.Label)
	case state.WriteKindScannerConvDwell:
		if r.ScannerConv == nil {
			return nil
		}
		return cmdScannerConvDwell(m.cli, r.ScannerConv.Index, r.Label)
	case state.WriteKindScannerConvLockout:
		if r.ScannerConv == nil {
			return nil
		}
		return cmdScannerConvLockout(m.cli, r.ScannerConv.Index, r.Label)
	case state.WriteKindScannerConvUnlockout:
		if r.ScannerConv == nil {
			return nil
		}
		return cmdScannerConvUnlockout(m.cli, r.ScannerConv.Index, r.Label)
	case state.WriteKindTalkgroupHold:
		if r.TalkgroupHold == nil {
			return nil
		}
		return cmdTalkgroupHold(m.cli, r.TalkgroupHold.System, r.TalkgroupHold.ID, r.Label)
	case state.WriteKindTalkgroupReleaseHold:
		return cmdReleaseHold(m.cli, r.Label)
	case state.WriteKindTalkgroupAvoid:
		if r.TalkgroupAvoid == nil {
			return nil
		}
		return cmdTalkgroupAvoid(m.cli, r.TalkgroupAvoid.System, r.TalkgroupAvoid.ID, r.TalkgroupAvoid.Minutes, r.Label)
	case state.WriteKindTalkgroupUnavoid:
		if r.TalkgroupAvoid == nil {
			return nil
		}
		return cmdTalkgroupUnavoid(m.cli, r.TalkgroupAvoid.System, r.TalkgroupAvoid.ID, r.Label)
	case state.WriteKindAudio:
		if r.Audio == nil {
			return nil
		}
		return tea.Batch(
			cmdSetAudio(m.cli, r.Audio.Volume, r.Audio.Muted, r.Audio.Recording, r.Label),
			cmdPollAudio(m.cli),
		)
	case state.WriteKindScannerManualTune:
		if r.ScannerManualTune == nil {
			return nil
		}
		return tea.Batch(
			cmdScannerManualTune(m.cli,
				r.ScannerManualTune.FrequencyHz,
				r.ScannerManualTune.Label,
				r.ScannerManualTune.Mode,
				r.Label),
			cmdPollScanner(m.cli),
		)
	case state.WriteKindSettings:
		if r.Settings == nil {
			return nil
		}
		return tea.Batch(
			cmdUpdateSettings(m.cli, r.Settings.Field, r.Settings.Value, r.Label),
			cmdPollRuntime(m.cli),
		)
	}
	return nil
}

// formatMutationErr formats a write-result error for the toast bar,
// surfacing 401 / 403 responses with a clear instruction instead of
// the raw HTTPError string.
func formatMutationErr(label string, err error) string {
	if err == nil {
		return label
	}
	if herr, ok := err.(*client.HTTPError); ok {
		switch herr.Status {
		case 401:
			return label + ": API requires auth — pass -token / -token-file or set GOPHERTRUNK_API_TOKEN"
		case 403:
			return label + ": API denied the request (token missing or wrong; check api.auth.mode on the daemon)"
		}
	}
	return fmt.Sprintf("%s: %v", label, err)
}
