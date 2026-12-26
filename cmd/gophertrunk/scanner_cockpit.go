package main

import (
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/metrics"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/cchunt"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/widebandt2"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// scannerCockpit aggregates the three scanner subsystems (CC hunter,
// conventional FM scanner, talkgroup-scan engine state) into the
// single interface the api.Server consumes. Any sub-component may be
// nil — methods degrade gracefully so a partial configuration still
// returns useful status.
type scannerCockpit struct {
	cchunt *cchunt.Supervisor
	// convs is one conventional scanner per SDR (issue #1260); the last is
	// the shared scanner that takes manual-tune channels. The cockpit
	// presents them as ONE channel list: a channel's index is its position
	// in the concatenation, in this order. Manual-tune channels append to
	// the last scanner, so they never shift another scanner's indexes.
	convs []*conventional.Scanner
	// wbConvs are the continuous wideband conventional channels (issue
	// #1288), one single-channel scanner each. They are reported in their
	// own list and take no part in the index-based scan-list controls.
	wbConvs []wbConvStatusSource
	// wideband are the wideband engines, whose control channels decode in
	// parallel with no hunter. Their systems are reported beside the
	// hunter's so the web console's decode chip has a system to read on a
	// wideband-only rig.
	wideband   []channelHealthSource
	engine     *trunking.Engine
	talkgroups *trunking.TalkgroupDB
	// systems is the configured trunking systems: a system's row carries
	// the symbol receiver its own configuration calls for.
	systems []trunking.System
	// controlSerial is the SDR the hunter tunes ("" on a rig with no
	// control SDR), so its lock can be placed on that SDR.
	controlSerial string
}

// channelHealthSource is the part of a widebandt2.Engine the cockpit reads.
type channelHealthSource interface {
	ChannelHealth() []widebandt2.ChannelHealth
}

// wbConvStatusSource is what the cockpit reports for one wideband
// conventional channel: its scanner plus the two facts the scanner's
// snapshot does not carry.
type wbConvStatusSource struct {
	scanner        *conventional.Scanner
	source         *widebandt2.ChannelVoiceSource
	widebandSerial string
	talkgroupID    uint32
	tone           string
	nac            string
}

// newScannerCockpit is the cockpit the API server reads: every scanner
// subsystem the daemon built.
func (d *Daemon) newScannerCockpit() scannerCockpit {
	return scannerCockpit{
		cchunt:     d.cchuntSup,
		convs:      d.convScans,
		wbConvs:    d.wbConvStatusSources(),
		wideband:   widebandHealthSources(d.widebandT2),
		engine:     d.engine,
		talkgroups: d.talkgroups,
		systems:    d.systems,
		// Read when the cockpit is built: the control SDR is chosen
		// before the API server asks for one.
		controlSerial: d.controlSerial,
	}
}

// Status assembles the unified read snapshot the TUI panel renders.
func (c scannerCockpit) Status() api.ScannerStatus {
	st := api.ScannerStatus{
		ScanMode: "all",
	}
	if c.engine != nil {
		st.ScanMode = c.engine.ScanMode().String()
		st.SystemScanModes = scanModeStrings(c.engine.SystemScanModes())
		if h, ok := c.engine.Held(); ok {
			st.Hold = &h
		}
		st.Avoids = c.engine.Avoids()
	}
	if c.cchunt != nil {
		for _, ss := range c.cchunt.Snapshot() {
			row := api.SystemHuntStatusDTO{
				Name:            ss.Name,
				Protocol:        ss.Protocol,
				State:           string(ss.State),
				AttemptedFreqHz: ss.AttemptedFreqHz,
				AttemptIndex:    ss.AttemptIndex,
				TotalCandidates: ss.TotalCandidates,
				LockedFreqHz:    ss.LockedFreqHz,
				LockedAt:        ss.LockedAt,
				NAC:             ss.NAC,
				LastFailedAt:    ss.LastFailedAt,
				BackoffMs:       ss.BackoffMs,
				LastGrantAt:     ss.LastGrantAt,
				DecodeQuality:   ss.DecodeQuality,
				CarrierOffsetHz: ss.CarrierOffsetHz,
				HasDecodeHealth: ss.HasDecodeHealth,
				SignalDbFS:      ss.SignalDbFS,
				HasSignal:       ss.HasSignal,
			}
			setDecodeErrorRate(&row, ss.HasDecodeHealth, ss.DecodeErrorRatePct, ss.DecodeErrorAttempts)
			st.Systems = append(st.Systems, row)
		}
	}
	st.Systems = mergeWidebandSystems(st.Systems, c.widebandChannelHealth())
	for i := range st.Systems {
		// The receiver comes from the system's own configuration (#1495):
		// an SDR's row can only name one, and a wideband SDR can carry a
		// C4FM and a CQPSK system at once.
		if sys := systemByName(c.systems, st.Systems[i].Name); sys != nil {
			st.Systems[i].SymbolProto = symbolProtoOf(*sys)
		}
	}
	if len(c.convs) > 0 {
		st.Conventional.Enabled = true
		states := map[conventional.State]bool{}
		offset := 0
		for i, cv := range c.convs {
			snap := cv.Snapshot()
			states[snap.State] = true
			st.Conventional.DeviceSerials = append(st.Conventional.DeviceSerials, snap.DeviceSerial)
			if i == len(c.convs)-1 {
				// The shared scanner: the single-SDR fields keep
				// describing it, as they did before #1260.
				st.Conventional.DeviceSerial = snap.DeviceSerial
				st.Conventional.CursorIndex = offset + snap.CursorIndex
			}
			for _, ch := range snap.Channels {
				st.Conventional.Channels = append(st.Conventional.Channels, api.ConvChannelStatusDTO{
					Index:        offset + ch.Index,
					TalkgroupID:  ch.TalkgroupID,
					Label:        ch.Label,
					FrequencyHz:  ch.FrequencyHz,
					Mode:         ch.Mode,
					Active:       ch.Active,
					LockedOut:    ch.LockedOut,
					LastBreakAt:  ch.LastBreakAt,
					DeviceSerial: snap.DeviceSerial,
					LevelDbFS:    ch.LevelDbFS,
					LevelCNDb:    ch.LevelCNDb,
					QuietingDb:   ch.QuietingDb,
					LevelAt:      ch.LevelAt,
					SquelchDbFS:  ch.SquelchDbFS,
					SquelchCNDb:  ch.SquelchCNDb,
				})
			}
			offset += len(snap.Channels)
		}
		st.Conventional.State = string(convAggregateState(states))
	}
	now := time.Now()
	for _, w := range c.wbConvs {
		snap := w.scanner.Snapshot()
		var iq widebandt2.ChannelIQHealth
		ok := false
		if w.source != nil {
			iq, ok = w.source.IQHealth()
		}
		health := wbConvHealth(iq, ok, now)
		for _, ch := range snap.Channels {
			st.Conventional.WidebandChannels = append(st.Conventional.WidebandChannels, api.WidebandConvChannelDTO{
				Label:          ch.Label,
				FrequencyHz:    ch.FrequencyHz,
				Mode:           ch.Mode,
				Active:         ch.Active,
				LastBreakAt:    ch.LastBreakAt,
				WidebandSerial: w.widebandSerial,
				CallSerial:     snap.DeviceSerial,
				TalkgroupID:    w.talkgroupID,
				Tone:           w.tone,
				NAC:            w.nac,
				Decoders:       ch.Decoders,
				Health:         health,
				LastIQAt:       iq.LastIQ,
				IQDrops:        iq.Drops,
			})
		}
	}
	if c.talkgroups != nil {
		total := 0
		scanCount := 0
		for _, tg := range c.talkgroups.All() {
			total++
			if tg.Scan {
				scanCount++
			}
		}
		st.TalkgroupTotalCount = total
		st.TalkgroupScanCount = scanCount
	}
	return st
}

// SetScanMode flips the engine's scan mode at runtime.
func (c scannerCockpit) SetScanMode(mode string) (string, error) {
	if c.engine == nil {
		return "", fmt.Errorf("engine not wired")
	}
	switch mode {
	case "all", "list":
	default:
		return "", fmt.Errorf("scan_mode must be all|list")
	}
	prev := c.engine.SetScanMode(trunking.ParseScanMode(mode))
	return prev.String(), nil
}

// HoldHunt / ResumeHunt / ForceRetuneHunt delegate to the supervisor.
// Returns false if the supervisor isn't wired or the system isn't
// configured.
func (c scannerCockpit) HoldHunt(system string) bool {
	if c.cchunt == nil {
		return false
	}
	return c.cchunt.Hold(system)
}
func (c scannerCockpit) ResumeHunt(system string) bool {
	if c.cchunt == nil {
		return false
	}
	return c.cchunt.Resume(system)
}
func (c scannerCockpit) ForceRetuneHunt(system string) bool {
	if c.cchunt == nil {
		return false
	}
	return c.cchunt.ForceRetune(system)
}

// convAggregateState folds the per-SDR states into one: dwelling if any
// scanner is on a call, held only when every scanner is held.
func convAggregateState(states map[conventional.State]bool) conventional.State {
	switch {
	case states[conventional.StateDwell]:
		return conventional.StateDwell
	case states[conventional.StateScanning]:
		return conventional.StateScanning
	default:
		return conventional.StateHeld
	}
}

// convAt maps a cockpit channel index onto the scanner that owns it and
// that scanner's own index. ok=false for an index past the end.
func (c scannerCockpit) convAt(index int) (*conventional.Scanner, int, bool) {
	if index < 0 {
		return nil, 0, false
	}
	for _, cv := range c.convs {
		n := len(cv.Snapshot().Channels)
		if index < n {
			return cv, index, true
		}
		index -= n
	}
	return nil, 0, false
}

// convOffset is the cockpit index of the shared (last) scanner's channel 0.
func (c scannerCockpit) convOffset() int {
	off := 0
	for _, cv := range c.convs[:len(c.convs)-1] {
		off += len(cv.Snapshot().Channels)
	}
	return off
}

// HoldConventional / ResumeConventional apply to every scanner;
// DwellConventional / LockoutConventional / UnlockoutConventional to the
// one that owns the channel.
func (c scannerCockpit) HoldConventional() bool {
	if len(c.convs) == 0 {
		return false
	}
	for _, cv := range c.convs {
		cv.Hold()
	}
	return true
}
func (c scannerCockpit) ResumeConventional() bool {
	if len(c.convs) == 0 {
		return false
	}
	for _, cv := range c.convs {
		cv.Resume()
	}
	return true
}
func (c scannerCockpit) DwellConventional(index int) bool {
	cv, i, ok := c.convAt(index)
	if !ok {
		return false
	}
	return cv.DwellOn(i)
}
func (c scannerCockpit) LockoutConventional(index int) bool {
	cv, i, ok := c.convAt(index)
	if !ok {
		return false
	}
	return cv.LockoutChannel(i)
}
func (c scannerCockpit) UnlockoutConventional(index int) bool {
	cv, i, ok := c.convAt(index)
	if !ok {
		return false
	}
	return cv.UnlockoutChannel(i)
}

// ManualTune adds a VFO-style temporary channel and forces dwell on
// it. Falls back to scanner defaults (SquelchDbFS=-50, Hangtime=
// 1500ms, Mode=fm) so the API caller only has to supply
// FrequencyHz to "listen now".
func (c scannerCockpit) ManualTune(req api.ManualTuneRequest) (int, bool) {
	if len(c.convs) == 0 {
		return 0, false
	}
	ch := conventional.Channel{
		Label:       req.Label,
		FrequencyHz: req.FrequencyHz,
		Mode:        req.Mode,
		SquelchDbFS: req.SquelchDbFS,
		SquelchCNDb: req.SquelchCNDb,
		// On unless the request says noise_squelch: false (#1329).
		NoiseSquelchOff: req.NoiseSquelch != nil && !*req.NoiseSquelch,
	}
	if req.HangtimeMs > 0 {
		ch.Hangtime = time.Duration(req.HangtimeMs) * time.Millisecond
	}
	if req.SquelchOpenMs > 0 {
		ch.SquelchOpenDelay = time.Duration(req.SquelchOpenMs) * time.Millisecond
	}
	if ch.Label == "" {
		ch.Label = "manual"
	}
	shared := c.convs[len(c.convs)-1]
	idx := shared.AddTemporaryChannel(ch)
	return c.convOffset() + idx, true
}

// ClearManualTune removes a previously-added temp channel.
func (c scannerCockpit) ClearManualTune(index int) bool {
	if len(c.convs) == 0 {
		return false
	}
	off := c.convOffset()
	if index < off {
		return false // manual-tune channels live on the shared scanner
	}
	return c.convs[len(c.convs)-1].RemoveTemporaryChannel(index - off)
}

// registerPullMetrics exposes the conventional-channel and outbound-delivery
// gauges / counters (issue #1288 §13), read from the scanners and the
// broadcast feeds at every scrape. Called once, after every scanner and feed
// exists.
func (d *Daemon) registerPullMetrics(log *slog.Logger) {
	ck := d.newScannerCockpit()
	if err := d.metrics.RegisterConventionalChannels(func() []metrics.ConventionalChannelCounts {
		return conventionalChannelCounts(ck.Status())
	}); err != nil {
		log.Warn("metrics: conventional channel gauges not registered", "err", err)
	}
	if d.broadcast == nil && len(d.grantHooks) == 0 {
		return
	}
	if err := d.metrics.RegisterDelivery(func() metrics.DeliveryCounts {
		return d.deliveryCounts()
	}); err != nil {
		log.Warn("metrics: delivery counters not registered", "err", err)
	}
}

// conventionalChannelCounts counts the scan list's and the wideband
// conventional channels, configured and currently open.
func conventionalChannelCounts(st api.ScannerStatus) []metrics.ConventionalChannelCounts {
	scan := metrics.ConventionalChannelCounts{Kind: "scan", Configured: len(st.Conventional.Channels)}
	for _, ch := range st.Conventional.Channels {
		if ch.Active {
			scan.Active++
		}
	}
	wb := metrics.ConventionalChannelCounts{Kind: "wideband", Configured: len(st.Conventional.WidebandChannels)}
	for _, ch := range st.Conventional.WidebandChannels {
		if ch.Active {
			wb.Active++
		}
		if ch.Health == api.ConvHealthStalled {
			wb.Stalled++
		}
	}
	return []metrics.ConventionalChannelCounts{scan, wb}
}

// deliveryCounts merges the broadcast manager's per-backend counters with
// each grant webhook's (as backend "grant_webhook:<name>").
func (d *Daemon) deliveryCounts() metrics.DeliveryCounts {
	out := metrics.DeliveryCounts{Sent: map[string]int{}, Failed: map[string]int{}}
	if d.broadcast != nil {
		st := d.broadcast.Stats()
		for k, v := range st.Sent {
			out.Sent[k] = v
		}
		for k, v := range st.Failed {
			out.Failed[k] = v
		}
		for _, b := range st.Backends {
			if _, ok := out.Sent[b]; !ok {
				out.Sent[b] = 0
			}
		}
		out.Dropped += st.Dropped
		out.Queued += st.Queued
	}
	for _, h := range d.grantHooks {
		st := h.Stats()
		name := "grant_webhook:" + st.Name
		out.Sent[name] = st.Sent
		out.Failed[name] = st.Failed
		out.Dropped += st.Dropped
		out.Queued += st.Queued
	}
	return out
}

// wbConvHealth classifies a wideband conventional tap's IQ flow (issue #1288
// §12). It never looks at RF activity: the bank emits noise IQ on a quiet
// channel, so only a stopped stream is unhealthy. ok=false (no engine /
// channel yet) reads as no_iq.
func wbConvHealth(h widebandt2.ChannelIQHealth, ok bool, now time.Time) string {
	switch {
	case ok && h.Suspended:
		return api.ConvHealthSuspended
	case !ok || h.LastIQ.IsZero():
		return api.ConvHealthNoIQ
	case now.Sub(h.LastIQ) >= api.WidebandConvStallAfter:
		return api.ConvHealthStalled
	default:
		return api.ConvHealthOK
	}
}

// LiveControlChannels returns every control channel a decoder is on right
// now, with the system it belongs to and the SDR it is decoded from: each
// system the hunter holds locked (its lock frequency is cleared on cc.lost
// and kept while the system is held), on the control SDR, and each wideband
// control tap on its own dongle. A wideband tap is Decoding while it decoded
// a frame within the last 15 seconds; one that is listening, or walking a
// control hunt, is listed with Decoding false, because it still says what
// that dongle is tuned for. These are the two sources the scanner endpoint's
// decode chip reads, so the symbol panels rest on the same channel the chip
// reports. A channel that decoded once and has since gone quiet is not
// Decoding; the site table behind GET /api/v1/sites keeps every site ever
// seen, which is right for that listing and wrong for "decoding now". Every
// protocol counts.
func (c scannerCockpit) LiveControlChannels() []liveControlChannel {
	var out []liveControlChannel
	if c.cchunt != nil {
		for _, ss := range c.cchunt.Snapshot() {
			if ss.LockedFreqHz != 0 {
				out = append(out, liveControlChannel{
					Serial:   c.controlSerial,
					System:   ss.Name,
					FreqHz:   ss.LockedFreqHz,
					Decoding: true,
				})
			}
		}
	}
	for _, ch := range c.widebandChannelHealth() {
		out = append(out, liveControlChannel{
			Serial:   ch.Serial,
			System:   ch.System,
			FreqHz:   ch.FreqHz,
			Decoding: ch.Decoding,
		})
	}
	return out
}

// widebandHealthSources adapts the daemon's wideband engines to the cockpit's
// read interface, skipping nil entries.
func widebandHealthSources(engines []*widebandt2.Engine) []channelHealthSource {
	out := make([]channelHealthSource, 0, len(engines))
	for _, e := range engines {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// widebandChannelHealth collects every wideband control channel's health,
// across every wideband dongle.
func (c scannerCockpit) widebandChannelHealth() []widebandt2.ChannelHealth {
	var out []widebandt2.ChannelHealth
	for _, src := range c.wideband {
		out = append(out, src.ChannelHealth()...)
	}
	return out
}

// Wideband system states. "locked" is the hunter's word for a control
// channel that is decoding, so the chips and pills treat both the same.
// A wideband tap never hunts or backs off, so a channel that is not decoding
// is "listening" (or "camped", the hunter's word for a conventional /
// direct-mode channel idle between transmissions).
const (
	widebandStateLocked    = "locked"
	widebandStateCamped    = "camped"
	widebandStateListening = "listening"
)

// mergeWidebandSystems adds one row per wideband-decoded system to the
// hunter's rows. A system with several wideband control channels (several
// sites, or several dongles) is reported by its best channel: one that is
// decoding, then the busiest, then the one with a level reading. A system the
// hunter also lists (some control channels wideband-hosted, the rest hunted)
// keeps the hunter's row unless only the wideband side is decoding it.
func mergeWidebandSystems(rows []api.SystemHuntStatusDTO, chs []widebandt2.ChannelHealth) []api.SystemHuntStatusDTO {
	if len(chs) == 0 {
		return rows
	}
	var order []string
	best := make(map[string]widebandt2.ChannelHealth)
	for _, ch := range chs {
		cur, seen := best[ch.System]
		if !seen {
			order = append(order, ch.System)
			best[ch.System] = ch
			continue
		}
		if betterWidebandChannel(ch, cur) {
			best[ch.System] = ch
		}
	}
	byName := make(map[string]int, len(rows))
	for i, r := range rows {
		byName[r.Name] = i
	}
	for _, name := range order {
		row := widebandSystemRow(best[name])
		if i, ok := byName[name]; ok {
			if rows[i].State != string(cchunt.StateLocked) && row.State == widebandStateLocked {
				rows[i] = row
			}
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// betterWidebandChannel reports whether a should represent its system over b.
func betterWidebandChannel(a, b widebandt2.ChannelHealth) bool {
	if a.Decoding != b.Decoding {
		return a.Decoding
	}
	if a.RecentDecodes != b.RecentDecodes {
		return a.RecentDecodes > b.RecentDecodes
	}
	if a.HasSignal != b.HasSignal {
		return a.HasSignal
	}
	return a.HasSignal && a.SignalDbFS > b.SignalDbFS
}

// widebandSystemRow is the scanner endpoint's row for one wideband system,
// shaped like the hunter's so every consumer (decode chip, symbol chip,
// Dashboard meters, TUI) reads it unchanged.
func widebandSystemRow(ch widebandt2.ChannelHealth) api.SystemHuntStatusDTO {
	row := api.SystemHuntStatusDTO{
		Name:           ch.System,
		Protocol:       ch.Protocol,
		WidebandSerial: ch.Serial,
		WidebandGroup:  ch.Group,
		SignalDbFS:     ch.SignalDbFS,
		HasSignal:      ch.HasSignal,
	}
	row.AttemptIndex, row.TotalCandidates = ch.HuntIndex, ch.HuntTotal
	switch {
	case ch.Hunting:
		// A wideband control hunt (#1412) walking its candidates: the same
		// state the single-tuner hunter reports while it hunts.
		row.State = string(cchunt.StateHunting)
		row.AttemptedFreqHz = ch.FreqHz
	case ch.Decoding:
		row.State = widebandStateLocked
		row.LockedFreqHz = ch.FreqHz
		row.LockedAt = ch.DecodingSince
		row.DecodeQuality = ch.DecodeQuality
		row.HasDecodeHealth = ch.HasDecodeHealth
		setDecodeErrorRate(&row, ch.HasDecodeHealth, ch.DecodeErrorRatePct, ch.DecodeErrorAttempts)
		if ch.HasCarrier {
			// Only the channels whose receiver measures its carrier (P25)
			// report one; the others leave the field out, as before.
			row.CarrierOffsetHz = int32(math.Round(ch.CarrierOffsetHz))
		}
	case ch.CampsWhenIdle:
		row.State = widebandStateCamped
		row.AttemptedFreqHz = ch.FreqHz
	default:
		row.State = widebandStateListening
		row.AttemptedFreqHz = ch.FreqHz
	}
	return row
}

// setDecodeErrorRate copies a health-gated numeric frame-error rate onto a
// scanner status row. The API field is a pointer so a genuine clean 0.0% is
// emitted while "no reading yet" (HasDecodeHealth false) leaves it omitted.
func setDecodeErrorRate(row *api.SystemHuntStatusDTO, has bool, rate float64, attempts int64) {
	if !has {
		return
	}
	r := rate
	row.DecodeErrorRatePct = &r
	row.DecodeErrorAttempts = attempts
}
