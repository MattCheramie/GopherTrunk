package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/spectrum"
	p25phase1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// spectrumProvider implements api.SpectrumProvider on top of the
// daemon's iqtap broker map. Each open stream subscribes a fresh
// observer to the requested device's broker and runs a per-request
// spectrum.Producer that reads IQ chunks, runs windowed FFTs at the
// negotiated frame rate, and writes api.SpectrumFrame onto the
// returned channel. A cleanup func tears down the subscription and
// the producer's goroutine.
//
// Per-request producers (one FFT plan per WS client) keep the design
// simple and let each client pick its own FFT size / frame rate. CPU
// scales linearly with #clients, which is fine for the single- or
// few-operator deployments GopherTrunk targets — a typical browser
// session sums to one open stream at any time. A future optimization
// could share a producer across clients with the same (device, size,
// fps) tuple, but that adds enough bookkeeping to defer until profile
// data shows the wins.
type spectrumProvider struct {
	// viewerIQ keeps an otherwise-idle SDR streaming while this view is
	// open (Daemon.acquireViewerIQ); nil = just Subscribe.
	viewerIQ viewerIQFunc
	pool     *sdr.Pool
	brokers  map[string]*iqtap.Broker
	// systems is the configured trunking systems, consulted to label
	// each device with the P25 Phase 1 modulation it is decoding so the
	// web panels can auto-select C4FM vs CQPSK.
	systems []trunking.System
	// liveCCs reports the control channels the decoders are on right now
	// (scannerCockpit.LiveControlChannels: the hunter's lock and every
	// wideband control tap, with the SDR each is decoded from), fresh per
	// call; nil in tests and capture-only builds. Config alone cannot say
	// which of several in-band CCs an SDR is decoding.
	liveCCs func() []liveControlChannel
	// groups is the sdr.groups plans: each group is listed as one stitched
	// device (group:<name>) whose frames combine its members' spectra.
	groups []config.SDRGroupPlan
	// onChip shares an ESP-SDR board's on-chip spectra among the views
	// open on it.
	onChip onChipHub
	log    *slog.Logger
}

func newSpectrumProvider(pool *sdr.Pool, brokers map[string]*iqtap.Broker, systems []trunking.System, log *slog.Logger) *spectrumProvider {
	if log == nil {
		log = slog.Default()
	}
	return &spectrumProvider{pool: pool, brokers: brokers, systems: systems, log: log}
}

// Devices walks the broker map and reports each device's current
// tuning. Brokers know the most-recent SetCenterFreq / SetSampleRate
// because every setter funnels through them; the pool entry supplies
// driver / role / product metadata.
func (p *spectrumProvider) Devices() []api.SpectrumDevice {
	if p == nil || p.pool == nil || len(p.brokers) == 0 {
		return nil
	}
	entries := p.pool.Entries()
	live := p.live()
	out := make([]api.SpectrumDevice, 0, len(entries))
	for _, e := range entries {
		br, ok := p.brokers[e.Info.Serial]
		if !ok {
			continue
		}
		sampleRateHz := br.SampleRateHz()
		// Control channels are 32-bit: an SDR tuned above 4294.967295 MHz
		// (CenterHz reads 0 there) has none in its passband.
		ctl := resolveDeviceControl(p.systems, live, e.Info.Serial, br.CenterHz(), sampleRateHz)
		out = append(out, api.SpectrumDevice{
			Serial:           e.Info.Serial,
			Driver:           e.Info.Driver,
			Product:          e.Info.Product,
			Role:             e.Role.String(),
			CenterHz:         br.CenterFreqHz(),
			SampleRateHz:     sampleRateHz,
			P25Modulation:    ctl.P25Modulation,
			SymbolProto:      ctl.SymbolProto,
			ControlChannelHz: ctl.ControlChannelHz,
			BurstSamples:     burstSamplesOf(br),
			OnChipFFTSizes:   onChipSizesOf(br),
		})
	}
	return out
}

// liveControlChannel is one control channel a decoder is on right now: which
// configured system it belongs to, where it is, and which SDR it is decoded
// from.
type liveControlChannel struct {
	// Serial is the SDR the channel is decoded from: the control SDR for the
	// hunter's lock, the wideband dongle for one of its taps. "" when the
	// source cannot say.
	Serial string
	// System is the configured system's name.
	System string
	FreqHz uint32
	// Decoding is true while frames decode on the channel: the hunter holds
	// its lock, or a wideband tap decoded a frame within the last 15 s. A
	// wideband tap that is listening or walking a control hunt is reported
	// with Decoding false.
	Decoding bool
}

// deviceControl is what one SDR's row says about the control channel its
// symbol panels open: the channel, and how to demodulate it.
type deviceControl struct {
	// ControlChannelHz is the channel the panels rest on; 0 when the SDR
	// can see none, which keeps the panels on the SDR's centre.
	ControlChannelHz uint32
	// P25Modulation is "c4fm" / "cqpsk" when the channel's system is P25
	// Phase 1, otherwise "".
	P25Modulation string
	// SymbolProto is the /diag/symbols receiver for the channel's system;
	// "" when that protocol has no symbol receiver.
	SymbolProto string
}

// resolveDeviceControl answers, for the SDR `serial` tuned to (centerHz,
// sampleRateHz), which control channel its symbol panels should show and how
// that channel is modulated.
//
// The three fields are ONE answer (#1495). The web panels open a SymbolProto
// receiver at ControlChannelHz, and the three used to be resolved separately:
// the channel as the nearest one being decoded anywhere in the daemon, the two
// labels as the first configured system with a control channel in the
// passband. On a wideband SDR whose passband holds two systems that gave a
// CQPSK system's SDR the C4FM label of the system listed first, and the
// channel of whichever system another SDR happened to be decoding.
//
// Order, each step taking the candidate nearest the SDR's centre and only
// channels inside its passband (|f - centre| <= sample_rate/2):
//
//  1. a channel this SDR is decoding;
//  2. a channel this SDR is tapped on but is not decoding (listening, or a
//     control hunt's current candidate): what this SDR is for, even while it
//     is silent;
//  3. a channel another SDR is decoding (a voice SDR that still spans the
//     control channel rests on it);
//  4. the nearest configured control channel, among the systems that have a
//     symbol receiver;
//  5. nothing in band: no channel (the panels stay on the centre; an
//     out-of-band channel would mix beyond Nyquist), and the labels of the
//     only configured system when there is exactly one.
//
// A live channel of any protocol counts in steps 1 to 3; one whose system has
// no symbol receiver gets a channel and empty labels.
func resolveDeviceControl(systems []trunking.System, live []liveControlChannel, serial string, centerHz, sampleRateHz uint32) deviceControl {
	half := int64(sampleRateHz) / 2
	distance := func(f uint32) (int64, bool) {
		if f == 0 {
			return 0, false
		}
		d := int64(f) - int64(centerHz)
		if d < 0 {
			d = -d
		}
		return d, d <= half
	}
	nearestLive := func(want func(liveControlChannel) bool) (liveControlChannel, bool) {
		var best liveControlChannel
		var bestDelta int64 = -1
		for _, l := range live {
			d, inBand := distance(l.FreqHz)
			if !inBand || !want(l) {
				continue
			}
			if bestDelta < 0 || d < bestDelta {
				best, bestDelta = l, d
			}
		}
		return best, bestDelta >= 0
	}
	own := func(l liveControlChannel) bool { return serial != "" && l.Serial == serial }

	for _, want := range []func(liveControlChannel) bool{
		func(l liveControlChannel) bool { return own(l) && l.Decoding },
		func(l liveControlChannel) bool { return own(l) && !l.Decoding },
		func(l liveControlChannel) bool { return !own(l) && l.Decoding },
	} {
		if l, ok := nearestLive(want); ok {
			return controlOf(systemOfLiveChannel(systems, l), l.FreqHz)
		}
	}

	var best *trunking.System
	var bestHz uint32
	var bestDelta int64 = -1
	for i := range systems {
		if symbolProtoOf(systems[i]) == "" {
			continue
		}
		for _, cc := range systems[i].ControlChannels {
			d, inBand := distance(cc)
			if inBand && (bestDelta < 0 || d < bestDelta) {
				best, bestHz, bestDelta = &systems[i], cc, d
			}
		}
	}
	if best != nil {
		return controlOf(best, bestHz)
	}

	// Nothing in band. A single-system rig keeps its labels, so a voice SDR
	// tuned away from the control channel still demodulates a followed call
	// with the right receiver; the two counts are separate because the P25
	// label only ever described P25 Phase 1 systems.
	var out deviceControl
	var onlyP25, onlyProto *trunking.System
	p25s, protos := 0, 0
	for i := range systems {
		if systems[i].Protocol == trunking.ProtocolP25 {
			p25s++
			onlyP25 = &systems[i]
		}
		if symbolProtoOf(systems[i]) != "" {
			protos++
			onlyProto = &systems[i]
		}
	}
	if p25s == 1 {
		out.P25Modulation = demodModeName(onlyP25.P25Phase1DemodMode)
	}
	if protos == 1 {
		out.SymbolProto = symbolProtoOf(*onlyProto)
	}
	return out
}

// controlOf is the row for a control channel of sys at freqHz; a nil sys (a
// live channel no configured system accounts for) gets the channel and no
// labels.
func controlOf(sys *trunking.System, freqHz uint32) deviceControl {
	out := deviceControl{ControlChannelHz: freqHz}
	if sys == nil {
		return out
	}
	if sys.Protocol == trunking.ProtocolP25 {
		out.P25Modulation = demodModeName(sys.P25Phase1DemodMode)
	}
	out.SymbolProto = symbolProtoOf(*sys)
	return out
}

// systemOfLiveChannel finds the configured system a live channel belongs to:
// by name, else the system that lists its frequency as a control channel.
func systemOfLiveChannel(systems []trunking.System, l liveControlChannel) *trunking.System {
	if s := systemByName(systems, l.System); s != nil {
		return s
	}
	for i := range systems {
		for _, cc := range systems[i].ControlChannels {
			if cc == l.FreqHz {
				return &systems[i]
			}
		}
	}
	return nil
}

// systemByName returns the configured system called name, or nil.
func systemByName(systems []trunking.System, name string) *trunking.System {
	if name == "" {
		return nil
	}
	for i := range systems {
		if systems[i].Name == name {
			return &systems[i]
		}
	}
	return nil
}

// live snapshots the decoders' control channels, or nil when no source is
// wired.
func (p *spectrumProvider) live() []liveControlChannel {
	if p == nil || p.liveCCs == nil {
		return nil
	}
	return p.liveCCs()
}

// demodModeName canonicalises a configured demod-mode string to the
// receiver's lowercase name ("c4fm"/"cqpsk"), reusing the same parser
// the decode pipeline applies so the panel sees exactly what the
// receiver runs. Unknown values fall back to C4FM (ParseDemodMode's
// default), matching the receiver's behaviour.
func demodModeName(cfg string) string {
	mode, _ := p25phase1rx.ParseDemodMode(cfg)
	return mode.String()
}

// symbolProtoOf reports which symbol-scope receiver demodulates a system's
// channels: one of the selectors WS /api/v1/diag/symbols accepts ("p25-c4fm",
// "p25-cqpsk", "p25-phase2", "tetra", "dmr", "nxdn"), or "" when the protocol
// has no symbol receiver, in which case the panels keep their default.
//
// The selector follows the SYSTEM's protocol, not only the P25 demod mode: a
// TETRA, DMO or DMR rig once reported nothing here, the web panels' "Auto"
// mode fell back to p25-c4fm, and that opened a full P25 C4FM receiver on a
// π/4-DQPSK carrier. The 4-level soft track it produces there is meaningless
// but non-empty, so the symbol panels computed an MER-like SNR from it (~9 dB
// on a healthy TETRA control channel) and latched "symbol: poor" while the
// decode-health chip correctly read "decode: clean".
func symbolProtoOf(s trunking.System) string {
	switch s.Protocol {
	case trunking.ProtocolP25:
		// P25 Phase 1 voice shares the CC's modulation, so one value
		// covers both the control channel and any followed call.
		if demodModeName(s.P25Phase1DemodMode) == "cqpsk" {
			return "p25-cqpsk"
		}
		return "p25-c4fm"
	case trunking.ProtocolTETRA, trunking.ProtocolTETRADMO:
		// DMO reuses the TMO physical layer (π/4-DQPSK at 18 ksym/s),
		// so the same receiver applies.
		return "tetra"
	case trunking.ProtocolDMR, trunking.ProtocolDMRTier2, trunking.ProtocolDMRTier1:
		return "dmr"
	case trunking.ProtocolNXDN:
		return "nxdn"
	case trunking.ProtocolP25Phase2:
		return "p25-phase2"
	default:
		// MPT1327, EDACS, … have no symbol-scope receiver yet; ""
		// leaves the panel on its default rather than asserting a
		// wrong one.
		return ""
	}
}

// Tune programs the named SDR's centre frequency. Routes through
// the iqtap broker so the broker's CenterHz cache stays current
// (the spectrum + constellation frame stamps follow), the change
// survives pool.Reacquire, and external rigctld clients see the
// same view.
func (p *spectrumProvider) Tune(serial string, centerHz uint64) error {
	if p == nil {
		return errors.New("spectrum: provider not wired")
	}
	if _, ok := p.groupPlanFor(serial); ok {
		return fmt.Errorf("spectrum: %s is an SDR group; its members are never retuned", serial)
	}
	for _, plan := range p.groups {
		for _, m := range plan.Members {
			if m.Serial == serial {
				return fmt.Errorf("spectrum: %s is a member of SDR group %q and holds its planned centre; retuning it would leave that slice of the group's span unmonitored", serial, plan.Name)
			}
		}
	}
	br, ok := p.brokers[serial]
	if !ok {
		return fmt.Errorf("spectrum: serial %q is not a known SDR: %w", serial, api.ErrUnknownDevice)
	}
	if err := br.SetCenterFreqHz(centerHz); err != nil {
		return fmt.Errorf("spectrum: tune %s to %d Hz: %w", serial, centerHz, err)
	}
	return nil
}

// OpenStream subscribes to the named device's broker and starts a
// producer goroutine that converts IQ to spectrum frames at the
// negotiated rate. The returned cleanup func MUST be called by the
// HTTP handler on disconnect — it closes the iqtap subscription and
// cancels the producer's context so its goroutine exits.
func (p *spectrumProvider) OpenStream(ctx context.Context, serial string, fftSize int, fps float64) (<-chan api.SpectrumFrame, func(), error) {
	if p == nil {
		return nil, nil, errors.New("spectrum: provider not wired")
	}
	if plan, ok := p.groupPlanFor(serial); ok {
		return p.openGroupStream(ctx, plan, fftSize, fps)
	}
	br, ok := p.brokers[serial]
	if !ok {
		return nil, nil, fmt.Errorf("spectrum: serial %q is not a known SDR: %w", serial, api.ErrUnknownDevice)
	}
	chip, err := spectrumSourceFor(serial, br, fftSize)
	if err != nil {
		return nil, nil, err
	}
	if chip != nil {
		return p.openOnChipStream(ctx, serial, chip, fftSize, fps)
	}
	prod, err := spectrum.New(spectrum.Options{
		FFTSize:      fftSize,
		FrameRate:    fps,
		CenterFreqHz: br.CenterFreqHz(),
		SampleRateHz: br.SampleRateHz(),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("spectrum: %w", err)
	}

	release := p.viewerIQ.acquire(serial)
	sub := br.Subscribe()
	internalOut := make(chan spectrum.Frame, 8)
	wireOut := make(chan api.SpectrumFrame, 8)

	streamCtx, cancel := context.WithCancel(ctx)

	go func() {
		defer close(internalOut)
		_ = prod.Run(streamCtx, sub.C, internalOut)
	}()

	go func() {
		defer close(wireOut)
		for {
			select {
			case <-streamCtx.Done():
				return
			case f, ok := <-internalOut:
				if !ok {
					return
				}
				// Refresh stamp in case the device retuned mid-stream.
				prod.SetCenter(br.CenterFreqHz())
				prod.SetSampleRate(br.SampleRateHz())
				select {
				case wireOut <- api.SpectrumFrame{
					TimestampNs:  f.Timestamp.UnixNano(),
					CenterHz:     f.CenterHz,
					SampleRateHz: f.SampleRate,
					Bins:         f.Bins,
				}:
				case <-streamCtx.Done():
					return
				}
			}
		}
	}()

	cleanup := func() {
		cancel()
		sub.Close()
		release()
	}
	return wireOut, cleanup, nil
}
