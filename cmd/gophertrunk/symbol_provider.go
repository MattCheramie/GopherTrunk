package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/symbolscope"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// symbolProvider implements api.SymbolProvider on top of the daemon's
// iqtap broker map. A symbolscope.Engine (DDC → protocol receiver →
// soft/dibit taps) runs on one broker subscription and its frames are
// piped out for the API's WS handler to drain.
//
// Engines are SHARED: every stream that asks for the same SDR, input
// rate, centre, protocol and offset reads one engine's frames. The
// web console opens a symbol stream per panel (the Dashboard, Scanner
// and Plots pages each measure signal quality, and the Histogram opens
// another), and an engine runs a down-converter from the SDR's full
// rate plus a whole receiver, so one tab used to run three or four
// identical chains. The engine stops when its last stream leaves.
type symbolProvider struct {
	// viewerIQ keeps an otherwise-idle SDR streaming while this view is
	// open (Daemon.acquireViewerIQ); nil = just Subscribe.
	viewerIQ   viewerIQFunc
	pool       *sdr.Pool
	brokers    map[string]*iqtap.Broker
	sampleRate uint32
	log        *slog.Logger

	// mu guards scopes and every sharedSymbolScope's fields.
	mu     sync.Mutex
	scopes map[symbolScopeKey]*sharedSymbolScope
}

// symbolScopeKey is what makes two streams the same stream. The centre
// and rate are part of it because the engine is built for them: after a
// retune or a rate change a new stream gets a new engine, while streams
// already open keep theirs, as they did when each had its own.
type symbolScopeKey struct {
	serial   string
	rateHz   uint32
	centerHz uint32
	proto    string
	offsetHz int32
}

// sharedSymbolScope is one engine and the streams reading it.
type sharedSymbolScope struct {
	key  symbolScopeKey
	subs map[*symbolScopeSub]struct{}
	// stop cancels the engine goroutine, closes the broker subscription
	// and releases the viewer IQ hold. Called once, when the last stream
	// leaves (or the engine ends on its own).
	stop func()
	dead bool
}

// symbolScopeSub is one stream's end of a shared engine.
type symbolScopeSub struct {
	out  chan api.SymbolFrame
	once sync.Once
}

func newSymbolProvider(pool *sdr.Pool, brokers map[string]*iqtap.Broker, sampleRate uint32, log *slog.Logger) *symbolProvider {
	if log == nil {
		log = slog.Default()
	}
	return &symbolProvider{pool: pool, brokers: brokers, sampleRate: sampleRate, log: log}
}

// symbolProtoToReceiver maps the WS proto selector onto a protocol +
// P25 demod mode. Phase 1 ships P25 Phase 1 only.
func symbolProtoToReceiver(proto string) (trunking.Protocol, string, error) {
	switch proto {
	case "", "p25-c4fm":
		return trunking.ProtocolP25, "c4fm", nil
	case "p25-cqpsk":
		return trunking.ProtocolP25, "cqpsk", nil
	case "tetra":
		// π/4-DQPSK; demod mode is unused by the TETRA receiver.
		return trunking.ProtocolTETRA, "", nil
	case "dmr":
		// 4800-baud 4-level C4FM (same modulation as P25 Phase 1 C4FM);
		// demod mode is unused by the DMR receiver.
		return trunking.ProtocolDMR, "", nil
	case "nxdn":
		// NXDN 9600-baud variant — the same 4800-baud 4-level C4FM
		// family; demod mode is unused by the NXDN receiver.
		return trunking.ProtocolNXDN, "", nil
	case "p25-phase2":
		// H-DQPSK at 6000 baud; the scope surfaces the soft-decision
		// path's complex constellation. Demod mode is unused.
		return trunking.ProtocolP25Phase2, "", nil
	default:
		return trunking.ProtocolUnknown, "", fmt.Errorf("symbol: unsupported proto %q", proto)
	}
}

// OpenSymbolStream is api.SymbolProvider's only method. See its
// docstring for the wire-side contract; this implementation builds a
// symbolscope.Engine over the broker subscription and runs it on a
// goroutine.
func (p *symbolProvider) OpenSymbolStream(ctx context.Context, serial, proto string, offsetHz int32) (<-chan api.SymbolFrame, func(), error) {
	if p == nil {
		return nil, nil, errors.New("symbol: provider not wired")
	}
	br, ok := p.brokers[serial]
	if !ok {
		return nil, nil, fmt.Errorf("symbol: serial %q is not a known SDR: %w", serial, api.ErrUnknownDevice)
	}
	if reason := burstIQRefusal(serial, br, "demodulating symbols"); reason != "" {
		return nil, nil, errors.New("symbol: " + reason)
	}
	protocol, demod, err := symbolProtoToReceiver(proto)
	if err != nil {
		return nil, nil, err
	}
	inputRate := br.SampleRateHz()
	if inputRate == 0 {
		inputRate = p.sampleRate
	}
	if inputRate == 0 {
		return nil, nil, errors.New("symbol: cannot determine input sample rate")
	}
	// Clamp the requested view offset to the device's Nyquist; a mix
	// beyond +/- Fs/2 just aliases back into the band.
	half := int32(inputRate / 2)
	if offsetHz > half {
		offsetHz = half
	} else if offsetHz < -half {
		offsetHz = -half
	}

	key := symbolScopeKey{serial: serial, rateHz: inputRate, centerHz: br.CenterHz(), proto: proto, offsetHz: offsetHz}
	me := &symbolScopeSub{out: make(chan api.SymbolFrame, 8)}

	p.mu.Lock()
	sc := p.scopes[key]
	if sc == nil || sc.dead {
		sc, err = p.startScopeLocked(key, br, protocol, demod)
		if err != nil {
			p.mu.Unlock()
			return nil, nil, err
		}
	}
	sc.subs[me] = struct{}{}
	p.mu.Unlock()

	leave := func() { me.once.Do(func() { p.leave(sc, me) }) }
	go func() {
		// A stream whose ctx ends leaves at once, as its own engine
		// used to stop; cleanup does the same and is idempotent.
		<-ctx.Done()
		leave()
	}()
	return me.out, leave, nil
}

// startScopeLocked builds a shared engine for key on its own broker
// subscription and registers it. p.mu is held.
func (p *symbolProvider) startScopeLocked(key symbolScopeKey, br *iqtap.Broker, protocol trunking.Protocol, demod string) (*sharedSymbolScope, error) {
	sc := &sharedSymbolScope{key: key, subs: map[*symbolScopeSub]struct{}{}}
	streamCtx, cancel := context.WithCancel(context.Background())
	eng, err := symbolscope.New(symbolscope.Options{
		Protocol:  protocol,
		DemodMode: demod,
		InRateHz:  float64(key.rateHz),
		OffsetHz:  key.offsetHz,
		CenterHz:  key.centerHz,
		Emit: func(f symbolscope.Frame) {
			wire := api.SymbolFrame{
				TimestampNs:  f.TimestampNs,
				SymbolRateHz: f.SymbolRateHz,
				CenterHz:     f.CenterHz,
				OffsetHz:     f.OffsetHz,
				Soft:         f.Soft,
				SymI:         f.SymI,
				SymQ:         f.SymQ,
				EyeSoft:      f.EyeSoft,
				EyeSPS:       f.EyeSPS,
				Dibits:       api.DibitArray(f.Dibits),
				IsBits:       f.IsBits,
				BaseIdx:      f.BaseIdx,

				CarrierOffsetHz: f.CarrierOffsetHz,
				AGCLevel:        f.AGCLevel,
				AGCTarget:       f.AGCTarget,
				ClockMu:         f.ClockMu,
				ClockSPS:        f.ClockSPS,
				CMAError:        f.CMAError,
			}
			// Every stream gets the same frame: the handler only
			// marshals it, so the slices are shared read-only.
			// Non-blocking: a wedged WS client drops frames rather
			// than stalling the engine or the other streams.
			p.mu.Lock()
			for s := range sc.subs {
				select {
				case s.out <- wire:
				default:
				}
			}
			p.mu.Unlock()
		},
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("symbol: %w", err)
	}

	release := p.viewerIQ.acquire(key.serial)
	sub := br.Subscribe()
	var stopOnce sync.Once
	sc.stop = func() {
		stopOnce.Do(func() {
			cancel()
			sub.Close()
			release()
		})
	}

	go func() {
		defer eng.Close()
		defer p.engineEnded(sc)
		for {
			select {
			case <-streamCtx.Done():
				return
			case chunk, ok := <-sub.C:
				if !ok {
					return
				}
				eng.Process(chunk)
			}
		}
	}()

	if p.scopes == nil {
		p.scopes = map[symbolScopeKey]*sharedSymbolScope{}
	}
	p.scopes[key] = sc
	return sc, nil
}

// leave takes one stream off its engine, closes the stream's channel, and
// stops the engine when it was the last.
func (p *symbolProvider) leave(sc *sharedSymbolScope, me *symbolScopeSub) {
	p.mu.Lock()
	if _, ok := sc.subs[me]; !ok {
		// The engine ended on its own and already closed this stream.
		p.mu.Unlock()
		return
	}
	delete(sc.subs, me)
	close(me.out)
	last := len(sc.subs) == 0
	if last {
		sc.dead = true
		if p.scopes[sc.key] == sc {
			delete(p.scopes, sc.key)
		}
	}
	p.mu.Unlock()
	if last {
		sc.stop()
	}
}

// engineEnded runs when an engine's goroutine returns, whether because it
// was stopped or because its broker subscription closed. Streams still
// reading it see their channel close, as before.
func (p *symbolProvider) engineEnded(sc *sharedSymbolScope) {
	p.mu.Lock()
	sc.dead = true
	if p.scopes[sc.key] == sc {
		delete(p.scopes, sc.key)
	}
	for s := range sc.subs {
		delete(sc.subs, s)
		close(s.out)
	}
	p.mu.Unlock()
	sc.stop()
}
