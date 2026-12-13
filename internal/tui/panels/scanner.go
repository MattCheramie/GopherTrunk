package panels

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/MattCheramie/GopherTrunk/internal/tui/client"
	"github.com/MattCheramie/GopherTrunk/internal/tui/state"
)

// ScannerPanel is the police-scanner cockpit. Renders three sections:
//
//  1. Systems (trunked) — per-system CC hunt state + last grant.
//  2. Conventional — fixed-frequency analog channels + current dwell.
//  3. TG scan summary — global scan_mode + scan-list size.
//
// Operator mutations (hold / resume / retune / dwell / cycle scan
// mode) ride the existing WriteRequest machinery so the daemon's
// allow_mutations gate + the TUI's --write flag govern them.
type ScannerPanel struct {
	// cursor selects one of two enumerable rows: a trunked system
	// (Systems section) or a conventional channel (Conv section).
	// We treat both sections as one virtual list keyed by
	// (section, index); cursorAt yields the selected slot.
	cursor int

	// manualInput is the textinput overlay for the 'f' (frequency)
	// keybind: operator types a frequency in MHz and Enter dispatches
	// a manual_tune mutation. Esc aborts. inputErr surfaces a parse
	// error inline so the operator can correct without dispatching.
	manualInput textinput.Model
	editingFreq bool
	inputErr    string

	// pendingReveal stashes a Reveal() request until the next Update
	// gives us a SharedState to resolve against. Cleared once applied.
	pendingReveal string
}

// NewScanner returns a new read+write scanner cockpit.
func NewScanner() *ScannerPanel {
	in := textinput.New()
	in.Placeholder = "freq MHz (e.g. 155.895)"
	in.CharLimit = 16
	in.Width = 24
	in.Prompt = "freq> "
	return &ScannerPanel{manualInput: in}
}

func (ScannerPanel) Title() string { return "Scanner" }

var (
	scanHoldKey    = key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "hold/resume"))
	scanRetuneKey  = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "force re-hunt"))
	scanDwellKey   = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "dwell on conv channel"))
	scanModeKey    = key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "cycle scan mode"))
	scanUpKey      = key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("k/↑", "row up"))
	scanDownKey    = key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("j/↓", "row down"))
	scanVolUpKey   = key.NewBinding(key.WithKeys("+", "="), key.WithHelp("+", "volume up"))
	scanVolDnKey   = key.NewBinding(key.WithKeys("-", "_"), key.WithHelp("-", "volume down"))
	scanMuteKey    = key.NewBinding(key.WithKeys("M"), key.WithHelp("M", "mute toggle"))
	scanRecKey     = key.NewBinding(key.WithKeys("R"), key.WithHelp("R", "record toggle"))
	scanManualKey  = key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "manual tune"))
	scanLockoutKey = key.NewBinding(key.WithKeys("L"), key.WithHelp("L", "lockout/unlockout"))
	scanEscKey     = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel"))
)

func (ScannerPanel) Keys() []key.Binding {
	return []key.Binding{
		scanHoldKey, scanRetuneKey, scanDwellKey, scanModeKey,
		scanUpKey, scanDownKey,
		scanVolUpKey, scanVolDnKey, scanMuteKey, scanRecKey,
		scanManualKey, scanLockoutKey,
	}
}

// volumeStep is the increment per +/− press. 0.05 maps to 20 presses
// edge-to-edge — matches the analog volume-knob muscle memory of a
// handheld scanner without overshooting on a keyboard.
const volumeStep = 0.05

// Reveal pre-positions the scanner's virtual cursor on a system or
// conventional channel. key forms:
//
//	"sys:<name>"   — trunked system by name
//	"conv:<index>" — conventional channel by zero-based index
//
// The actual cursor index can't be computed until we see SharedState,
// so we stash the request and resolve it on the next Update tick.
func (p *ScannerPanel) Reveal(key string) {
	p.pendingReveal = key
}

// applyPendingReveal consumes p.pendingReveal against the current
// scanner snapshot. Called at the top of Update so subsequent
// keybindings (hold/resume/retune) operate on the revealed row.
func (p *ScannerPanel) applyPendingReveal(s *state.SharedState) {
	if p.pendingReveal == "" {
		return
	}
	key := p.pendingReveal
	p.pendingReveal = ""
	if rest, ok := strings.CutPrefix(key, "sys:"); ok {
		for i, sys := range s.Scanner.Systems {
			if sys.Name == rest {
				p.cursor = i
				return
			}
		}
		return
	}
	if rest, ok := strings.CutPrefix(key, "conv:"); ok {
		idx, err := strconv.Atoi(rest)
		if err != nil {
			return
		}
		nSys := len(s.Scanner.Systems)
		if idx >= 0 && idx < len(s.Scanner.Conventional.Channels) {
			p.cursor = nSys + idx
		}
	}
}

func (p *ScannerPanel) rowCount(s *state.SharedState) int {
	return len(s.Scanner.Systems) + len(s.Scanner.Conventional.Channels)
}

// resolveCursor returns (section, indexWithinSection). section is
// "sys" or "conv". Returns ("", 0) when there are no rows.
func (p *ScannerPanel) resolveCursor(s *state.SharedState) (string, int) {
	nSys := len(s.Scanner.Systems)
	nConv := len(s.Scanner.Conventional.Channels)
	if nSys+nConv == 0 {
		return "", 0
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
	if p.cursor >= nSys+nConv {
		p.cursor = nSys + nConv - 1
	}
	if p.cursor < nSys {
		return "sys", p.cursor
	}
	return "conv", p.cursor - nSys
}

func (p *ScannerPanel) Update(msg tea.Msg, s *state.SharedState) (Panel, tea.Cmd) {
	p.applyPendingReveal(s)
	km, ok := msg.(tea.KeyMsg)
	if !ok {
		return p, nil
	}
	// While the manual-tune textinput is open, all keys go to the
	// input field. Enter commits, Esc aborts, everything else is a
	// character.
	if p.editingFreq {
		switch {
		case key.Matches(km, scanEscKey):
			p.editingFreq = false
			p.inputErr = ""
			p.manualInput.SetValue("")
			p.manualInput.Blur()
			return p, nil
		case km.String() == "enter":
			hz, err := parseFreqMHz(p.manualInput.Value())
			if err != nil {
				p.inputErr = err.Error()
				return p, nil
			}
			p.editingFreq = false
			p.inputErr = ""
			p.manualInput.SetValue("")
			p.manualInput.Blur()
			req := state.WriteRequest{
				Label: fmt.Sprintf("manual tune %.4f MHz", float64(hz)/1e6),
				Kind:  state.WriteKindScannerManualTune,
				ScannerManualTune: &state.ScannerManualTuneReq{
					FrequencyHz: hz,
					Mode:        "fm",
				},
			}
			return p, Emit(req)
		}
		var cmd tea.Cmd
		p.manualInput, cmd = p.manualInput.Update(msg)
		return p, cmd
	}
	section, idx := p.resolveCursor(s)
	switch {
	case key.Matches(km, scanManualKey):
		p.editingFreq = true
		p.inputErr = ""
		p.manualInput.SetValue("")
		p.manualInput.Focus()
		return p, textinput.Blink
	case key.Matches(km, scanUpKey):
		if p.cursor > 0 {
			p.cursor--
		}
		return p, nil
	case key.Matches(km, scanDownKey):
		if p.cursor < p.rowCount(s)-1 {
			p.cursor++
		}
		return p, nil
	case key.Matches(km, scanModeKey):
		next := "list"
		if s.Scanner.ScanMode == "list" {
			next = "all"
		}
		req := state.WriteRequest{
			Label:       ScanModeToggleLabel(next, s.Scanner.SystemScanModes),
			Kind:        state.WriteKindScannerMode,
			ScannerMode: &state.ScannerModeReq{Mode: next},
		}
		return p, Emit(req)
	case key.Matches(km, scanHoldKey):
		switch section {
		case "sys":
			sys := s.Scanner.Systems[idx]
			if sys.WidebandSerial != "" {
				return p, nil // decoded on a wideband SDR: nothing hunts it
			}
			kind := state.WriteKindScannerHuntHold
			verb := "hold"
			if sys.State == "held" {
				kind = state.WriteKindScannerHuntResume
				verb = "resume"
			}
			req := state.WriteRequest{
				Label:       fmt.Sprintf("%s hunt %s", verb, sys.Name),
				Kind:        kind,
				ScannerHunt: &state.ScannerHuntReq{System: sys.Name},
			}
			return p, Emit(req)
		case "conv":
			kind := state.WriteKindScannerConvHold
			verb := "hold"
			if s.Scanner.Conventional.State == "held" {
				kind = state.WriteKindScannerConvResume
				verb = "resume"
			}
			req := state.WriteRequest{
				Label:       fmt.Sprintf("%s conventional scanner", verb),
				Kind:        kind,
				ScannerConv: &state.ScannerConvReq{},
			}
			return p, Emit(req)
		}
	case key.Matches(km, scanRetuneKey):
		if section == "sys" {
			sys := s.Scanner.Systems[idx]
			if sys.WidebandSerial != "" {
				return p, nil // decoded on a wideband SDR: nothing to re-hunt
			}
			req := state.WriteRequest{
				Confirm:     fmt.Sprintf("Force re-hunt for system %s?", sys.Name),
				Label:       fmt.Sprintf("force re-hunt %s", sys.Name),
				Kind:        state.WriteKindScannerHuntRetune,
				ScannerHunt: &state.ScannerHuntReq{System: sys.Name},
			}
			return p, Emit(req)
		}
	case key.Matches(km, scanDwellKey):
		if section == "conv" {
			ch := s.Scanner.Conventional.Channels[idx]
			req := state.WriteRequest{
				Label:       fmt.Sprintf("dwell on %s (%d Hz)", ch.Label, ch.FrequencyHz),
				Kind:        state.WriteKindScannerConvDwell,
				ScannerConv: &state.ScannerConvReq{Index: idx},
			}
			return p, Emit(req)
		}
	case key.Matches(km, scanLockoutKey):
		if section == "conv" {
			ch := s.Scanner.Conventional.Channels[idx]
			kind := state.WriteKindScannerConvLockout
			verb := "lockout"
			if ch.LockedOut {
				kind = state.WriteKindScannerConvUnlockout
				verb = "unlockout"
			}
			req := state.WriteRequest{
				Label:       fmt.Sprintf("%s %s", verb, ch.Label),
				Kind:        kind,
				ScannerConv: &state.ScannerConvReq{Index: idx},
			}
			return p, Emit(req)
		}
	case key.Matches(km, scanVolUpKey):
		v := clampVolume(s.Audio.Volume + volumeStep)
		req := state.WriteRequest{
			Label: fmt.Sprintf("volume %d%%", int(v*100+0.5)),
			Kind:  state.WriteKindAudio,
			Audio: &state.AudioReq{Volume: &v},
		}
		return p, Emit(req)
	case key.Matches(km, scanVolDnKey):
		v := clampVolume(s.Audio.Volume - volumeStep)
		req := state.WriteRequest{
			Label: fmt.Sprintf("volume %d%%", int(v*100+0.5)),
			Kind:  state.WriteKindAudio,
			Audio: &state.AudioReq{Volume: &v},
		}
		return p, Emit(req)
	case key.Matches(km, scanMuteKey):
		next := !s.Audio.Muted
		label := "unmute"
		if next {
			label = "mute"
		}
		req := state.WriteRequest{
			Label: label,
			Kind:  state.WriteKindAudio,
			Audio: &state.AudioReq{Muted: &next},
		}
		return p, Emit(req)
	case key.Matches(km, scanRecKey):
		next := !s.Audio.RecordingEnabled
		label := "recording off"
		if next {
			label = "recording on"
		}
		req := state.WriteRequest{
			Label: label,
			Kind:  state.WriteKindAudio,
			Audio: &state.AudioReq{Recording: &next},
		}
		return p, Emit(req)
	}
	return p, nil
}

// clampVolume keeps the +/− stepping inside the legal 0..1 range.
func clampVolume(v float32) float32 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func (p *ScannerPanel) View(width, height int, focused bool, s *state.SharedState) string {
	_, _ = p.resolveCursor(s) // clamp cursor
	if width < 30 || height < 6 {
		return panelFrame("Scanner", width, height, focused, "")
	}
	parts := []string{
		p.renderSystems(width, s),
		p.renderConventional(width, s),
	}
	if wb := p.renderWidebandConventional(width, s); wb != "" {
		parts = append(parts, wb)
	}
	parts = append(parts, p.renderTGSummary(width, s), p.renderAudio(width, s))
	if mt := p.renderManualTune(width); mt != "" {
		parts = append(parts, mt)
	}
	body := strings.Join(parts, "\n")
	return panelFrame("Scanner", width, height, focused, body)
}

// parseFreqMHz accepts a frequency in MHz (e.g. "155.895" or
// "851.5") and returns the Hz value. Empty / un-parseable / out
// of the practical RTL-SDR tuning range surface as an error the
// caller renders inline next to the textinput.
func parseFreqMHz(s string) (uint32, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("enter a frequency")
	}
	mhz, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("not a number")
	}
	if mhz < 25 || mhz > 1300 {
		return 0, fmt.Errorf("outside 25 – 1300 MHz")
	}
	return uint32(mhz*1e6 + 0.5), nil
}

func (p *ScannerPanel) renderManualTune(width int) string {
	if !p.editingFreq && p.inputErr == "" {
		return ""
	}
	header := dashHeader.Render("Manual tune")
	line := "  " + p.manualInput.View()
	if p.inputErr != "" {
		line += "  " + dashErr.Render("("+p.inputErr+")")
	} else {
		line += "  " + dashDim.Render("(Enter to tune, Esc to cancel)")
	}
	return "\n" + header + "\n" + line
}

func (p *ScannerPanel) renderAudio(width int, s *state.SharedState) string {
	header := dashHeader.Render("Audio")
	a := s.Audio
	state := "off"
	style := dashDim
	if a.BackendEnabled {
		state = "on"
		style = dashOK
		if a.Muted {
			state = "muted"
			style = dashErr
		}
	}
	rec := "off"
	if a.RecordingEnabled {
		rec = "on"
	}
	line := fmt.Sprintf("  output=%s  vol=%d%%  rec=%s   (+/- volume, M mute, R record)",
		style.Render(state),
		int(a.Volume*100+0.5),
		rec,
	)
	return "\n" + header + "\n" + dashDim.Render(line)
}

func (p *ScannerPanel) renderSystems(width int, s *state.SharedState) string {
	header := dashHeader.Render("Trunked systems")
	if len(s.Scanner.Systems) == 0 {
		return header + "\n" + dashDim.Render("  (no trunked systems configured)")
	}
	lines := []string{header}
	section, idx := p.resolveCursor(s)
	for i, sys := range s.Scanner.Systems {
		marker := "  "
		if section == "sys" && idx == i {
			marker = "▶ "
		}
		stateStyle := lipgloss.NewStyle()
		switch sys.State {
		case "locked":
			stateStyle = dashOK
		case "hunting":
			stateStyle = dashWarn
		case "failed":
			stateStyle = dashErr
		case "held", "camped":
			stateStyle = dashDim
		}
		freq := "—"
		switch sys.State {
		case "locked":
			freq = client.FormatFreqMHz(sys.LockedFreqHz)
		case "hunting":
			freq = fmt.Sprintf("%s (%d/%d)", client.FormatFreqMHz(sys.AttemptedFreqHz),
				sys.AttemptIndex+1, sys.TotalCandidates)
		case "failed":
			freq = fmt.Sprintf("retry in %s", formatBackoff(sys.BackoffMs))
		case "camped":
			// Conventional/direct channel parked and idle, waiting for
			// traffic (issue #1036). Show the frequency it's camped on.
			if sys.AttemptedFreqHz != 0 {
				freq = client.FormatFreqMHz(sys.AttemptedFreqHz) + " (idle)"
			}
		case "listening":
			// A wideband control channel that is not decoding: it never
			// hunts, so show where it listens.
			if sys.AttemptedFreqHz != 0 {
				freq = client.FormatFreqMHz(sys.AttemptedFreqHz) + " (no decode)"
			}
		}
		if sys.WidebandSerial != "" {
			if sys.WidebandGroup != "" {
				freq += "  [group " + sys.WidebandGroup + " / " + sys.WidebandSerial + "]"
			} else {
				freq += "  [wideband " + sys.WidebandSerial + "]"
			}
		}
		grantAge := "—"
		if !sys.LastGrantAt.IsZero() {
			grantAge = formatAge(time.Since(sys.LastGrantAt))
		}
		row := fmt.Sprintf("%s%-12s  %-5s  %s  %s  last grant: %s",
			marker, sys.Name, sys.Protocol, stateStyle.Render(padState(sys.State)), freq, grantAge)
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n")
}

func (p *ScannerPanel) renderConventional(width int, s *state.SharedState) string {
	header := dashHeader.Render("Conventional channels")
	cs := s.Scanner.Conventional
	if !cs.Enabled || len(cs.Channels) == 0 {
		return "\n" + header + "\n" + dashDim.Render("  (conventional scanner not configured)")
	}
	lines := []string{"", header}
	stateLine := fmt.Sprintf("  state: %s  device: %s", cs.State, cs.DeviceSerial)
	lines = append(lines, dashDim.Render(stateLine))
	section, idx := p.resolveCursor(s)
	for i, ch := range cs.Channels {
		marker := "  "
		if section == "conv" && idx == i {
			marker = "▶ "
		}
		active := " "
		style := lipgloss.NewStyle()
		if ch.Active {
			active = "●"
			style = dashOK
		}
		if ch.LockedOut {
			// Lockout overrides the active indicator visually so
			// the operator can spot a skipped channel at a glance.
			active = "✗"
			style = dashDim
		}
		break_ := "—"
		if !ch.LastBreakAt.IsZero() {
			break_ = formatAge(time.Since(ch.LastBreakAt))
		}
		row := fmt.Sprintf("%s%-3d %s  %s  %-12s  %-4s  last: %s",
			marker, ch.Index, style.Render(active), padTo(ch.Label, 20),
			client.FormatFreqMHz(ch.FrequencyHz), strings.ToUpper(ch.Mode), break_)
		lines = append(lines, row)
	}
	return strings.Join(lines, "\n")
}

// renderWidebandConventional lists the continuous wideband conventional
// channels (issue #1288). Read-only: they are not in the scan list, so the
// cursor and the dwell / lockout keys do not reach them. Empty when none
// are configured, so a config without them renders as before.
func (p *ScannerPanel) renderWidebandConventional(width int, s *state.SharedState) string {
	chans := s.Scanner.Conventional.WidebandChannels
	if len(chans) == 0 {
		return ""
	}
	lines := []string{"", dashHeader.Render("Wideband conventional channels (always on)")}
	for _, ch := range chans {
		active := " "
		style := lipgloss.NewStyle()
		if ch.Active {
			active = "●"
			style = dashOK
		}
		break_ := "—"
		if !ch.LastBreakAt.IsZero() {
			break_ = formatAge(time.Since(ch.LastBreakAt))
		}
		tone := ""
		if ch.Tone != "" {
			tone = "  " + ch.Tone
		}
		if ch.NAC != "" {
			tone += "  NAC " + ch.NAC
		}
		lines = append(lines, fmt.Sprintf("    %s  %s  %-12s  %-4s  on %s  last: %s%s%s",
			style.Render(active), padTo(ch.Label, 20), client.FormatFreqMHz(ch.FrequencyHz),
			strings.ToUpper(ch.Mode), ch.WidebandSerial, break_, tone, wbConvHealthNote(ch.Health, ch.IQDrops)))
	}
	return strings.Join(lines, "\n")
}

// wbConvHealthNote flags a wideband conventional tap whose IQ is not flowing
// (issue #1288 §12); empty for a healthy tap, idle or not.
func wbConvHealthNote(health string, drops uint64) string {
	note := ""
	switch health {
	case "stalled":
		note = "  " + dashErr.Render("IQ STALLED")
	case "suspended":
		note = "  " + dashDim.Render("(SDR lent to hunt)")
	case "no_iq":
		note = "  " + dashDim.Render("(no IQ yet)")
	}
	if drops > 0 {
		note += "  " + dashDim.Render(fmt.Sprintf("%d dropped", drops))
	}
	return note
}

func (p *ScannerPanel) renderTGSummary(width int, s *state.SharedState) string {
	header := dashHeader.Render("Talkgroup scan list")
	mode := s.Scanner.ScanMode
	if mode == "" {
		mode = "all"
	}
	summary := fmt.Sprintf("  mode=%s   enabled=%d / total=%d   (press 'm' to cycle)",
		mode, s.Scanner.TalkgroupScanCount, s.Scanner.TalkgroupTotalCount)
	out := "\n" + header + "\n" + dashDim.Render(summary)
	// Systems with their own scan_mode in the config (issue #1476): 'm'
	// flips the mode above and leaves these alone, so name them here.
	if own := systemScanModeList(s.Scanner.SystemScanModes); len(own) > 0 {
		line := "  own mode (config, not changed by 'm'): " + strings.Join(own, ", ")
		if width > 0 {
			line = truncate(line, width)
		}
		out += "\n" + dashDim.Render(line)
	}
	return out
}

// systemScanModeList renders the systems that set their own scan mode as
// "name=mode", in name order.
func systemScanModeList(modes map[string]string) []string {
	names := make([]string, 0, len(modes))
	for name := range modes {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+modes[name])
	}
	return out
}

// ScanModeToggleLabel is the confirmation label for a flip of the global
// scan mode. It says how many systems keep their own mode, so the operator
// is not left wondering why a system did not follow the flip.
func ScanModeToggleLabel(next string, systemModes map[string]string) string {
	label := fmt.Sprintf("set scan_mode=%s", next)
	switch n := len(systemModes); {
	case n == 1:
		label += " (1 system keeps its own mode)"
	case n > 1:
		label += fmt.Sprintf(" (%d systems keep their own mode)", n)
	}
	return label
}

func padState(s string) string {
	const w = 8
	if len(s) >= w {
		return s
	}
	return s + strings.Repeat(" ", w-len(s))
}

// padTo pads s to width n with trailing spaces; truncates with an
// ellipsis if longer.
func padTo(s string, n int) string {
	t := truncate(s, n)
	if len(t) < n {
		return t + strings.Repeat(" ", n-len(t))
	}
	return t
}

func formatAge(d time.Duration) string {
	if d < time.Second {
		return "now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh ago", int(d.Hours()))
}

func formatBackoff(ms int) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%ds", ms/1000)
}
