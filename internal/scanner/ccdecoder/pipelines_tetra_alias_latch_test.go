package ccdecoder

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	tetrarx "github.com/MattCheramie/GopherTrunk/internal/radio/tetra/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// msgLog is a slog handler that records each message with the stream time
// (seconds of IQ fed so far) at which it was written. Cheaper than a text
// handler, and the stream time is what the payload-drought budget counts.
type msgLog struct {
	mu   sync.Mutex
	at   *float64
	msgs []msgAt
}

type msgAt struct {
	t   float64
	msg string
}

func (h *msgLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *msgLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, msgAt{t: *h.at, msg: r.Message})
	h.mu.Unlock()
	return nil
}
func (h *msgLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *msgLog) WithGroup(string) slog.Handler      { return h }

func (h *msgLog) times(substr string) []float64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []float64
	for _, m := range h.msgs {
		if strings.Contains(m.msg, substr) {
			out = append(out, m.t)
		}
	}
	return out
}

// aliasLatchRun is what one feed of the latched stream measured.
type aliasLatchRun struct {
	schAfter       int64     // CRC-clean SCH blocks decoded after schCutoff
	payloadStamps  int       // payload-heartbeat advances after schCutoff
	maxPayloadGap  float64   // longest stretch (s) with no payload heartbeat after schCutoff
	payloadResyncs []float64 // stream times of the payload-drought resyncs
	escalations    []float64 // stream times of the payload-drought MarkLost
	bschOK         int64
	bschFail       int64
}

// feedAliasLatchStream drives the production newTETRAPipeline with the
// committed marginal capture looped `loops` times, plus (from toneAt seconds)
// an unmodulated tone at toneHz with the capture's RMS amplitude. The tone
// sits inside the receiver's channel filter and outside its matched filter, so
// it biases only the AFC's coarse (spectral-centroid) estimate: the AFC is
// pushed one f_sym/4 alias bucket (4500 Hz) off and every differential symbol
// arrives turned by 90°. The sync burst's BSCH still decodes (it is searched
// under all four rotations); the SCH on normal bursts, decoded at rotation 0
// only, does not.
func feedAliasLatchStream(t *testing.T, loops int, toneHz, toneAt, schCutoff float64) aliasLatchRun {
	t.Helper()
	const rate = 144_000.0
	var streamT float64
	h := &msgLog{at: &streamT}
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	pp, err := newTETRAPipeline(PipelineOptions{
		Bus: bus, Log: slog.New(h), SystemName: "Test", FrequencyHz: 467_912_500,
		SampleRateHz: rate,
		System: trunking.System{
			Name: "Test", Protocol: trunking.ProtocolTETRA,
			ControlChannels: []uint32{467_912_500},
		},
	})
	if err != nil {
		t.Fatalf("newTETRAPipeline: %v", err)
	}
	p := pp.(*tetraPipeline)
	// The scene needs the AFC to STAY in the wrong bucket. The production
	// wiring steps it out within two sync bursts (the sync-burst AFC step,
	// tetrarx.Receiver.ObserveSyncBurst), so this test swaps in a control
	// channel and receiver wired exactly as newTETRAPipeline wires them
	// minus that one feedback: the state of a receiver the step cannot
	// cure. The pipeline and its payload-drought watchdog stay production.
	unstepTETRAPipeline(p, bus, slog.New(h), rate)
	// Keep the wall-clock lock watchdog out of the measurement (see
	// pinPipelineClock); the payload-drought check under test counts signal,
	// not wall time. And keep the periodic status line from draining the
	// decode counters this test reads.
	pinPipelineClock(p)
	p.debug = false

	base := loadCS16(t, marginalCCFixture)
	var pw float64
	for _, x := range base {
		pw += float64(real(x)*real(x) + imag(x)*imag(x))
	}
	amp := math.Sqrt(pw / float64(len(base)))

	var run aliasLatchRun
	lastPay := p.cc.LastPayloadNano()
	lastPayT := schCutoff
	chunk := int(rate / 100) // 10 ms
	buf := make([]complex64, chunk)
	total := len(base) * loops
	for pos := 0; pos < total; pos += chunk {
		n := chunk
		if pos+n > total {
			n = total - pos
		}
		for i := 0; i < n; i++ {
			s := pos + i
			x := base[s%len(base)]
			if ts := float64(s) / rate; ts >= toneAt {
				ph := 2 * math.Pi * toneHz * ts
				x += complex64(complex(amp*math.Cos(ph), amp*math.Sin(ph)))
			}
			buf[i] = x
		}
		streamT = float64(pos+n) / rate
		p.Process(buf[:n])
		st := p.cc.DrainStats()
		if streamT > schCutoff {
			run.schAfter += st.SCHPDUs
			if pay := p.cc.LastPayloadNano(); pay != lastPay {
				run.payloadStamps++
				lastPayT = streamT
			}
			if g := streamT - lastPayT; g > run.maxPayloadGap {
				run.maxPayloadGap = g
			}
		}
		lastPay = p.cc.LastPayloadNano()
	}
	run.payloadResyncs = h.times("tetra: dsp resync (payload drought")
	run.escalations = h.times("payload drought persists across resyncs")
	run.bschOK, run.bschFail = p.cc.BSCHCounts()
	return run
}

// unstepTETRAPipeline replaces p's control channel and receiver with a pair
// wired like newTETRAPipeline's (same receiver options, default system keys)
// but with no SyncRotationSink, so nothing steps the AFC out of a wrong alias
// bucket. Only for tests that need the latched state to persist.
func unstepTETRAPipeline(p *tetraPipeline, bus *events.Bus, log *slog.Logger, rate float64) {
	cc := tetra.New(tetra.Options{Bus: bus, Log: log, SystemName: p.system, FrequencyHz: 467_912_500})
	cc.SetChannelCoding(tetra.ChannelCodingOn)
	ch, _ := tetra.ParseChannelType("")
	cc.SetExpectedChannel(ch)
	cc.SetColourCode(0)
	clk, _ := tetrarx.ParseClockMode("")
	p.cc = cc
	p.rx = tetrarx.New(tetrarx.Options{
		SampleRateHz:        rate,
		DibitSink:           func(d []uint8, b int) { cc.Process(d, b) },
		SoftSink:            func(d []complex64, b int) { cc.StashSoft(d, b) },
		ClockMode:           clk,
		GardnerGain:         0.005,
		EnableAFC:           true,
		EnableChannelFilter: true,
		EnableEqualizer:     true,
		TimingAcquisition:   true,
	})
}

// TestTETRAAliasLatchedBNCHIsNotPayloadEvidence is the regression for the
// payload heartbeat being fed by the sync burst's BNCH decoded at a non-zero
// differential rotation. With the AFC latched one alias bucket off (forced by a
// synthetic +13.5 kHz tone on the real marginal capture, not a field capture of
// the failure), every BSCH and every BNCH decodes at rotation 1 and the SCH
// decodes nothing. On the old code each of those BNCH decodes stamped the
// payload heartbeat, so the 12 s payload drought never began and the "locked
// but deaf" escape never fired: the channel looked healthy forever. The fix
// stamps the payload heartbeat only from a BNCH decoded at rotation 0, the one
// rotation the SCH path decodes at.
func TestTETRAAliasLatchedBNCHIsNotPayloadEvidence(t *testing.T) {
	if testing.Short() {
		t.Skip("feeds 40 s of 144 kS/s IQ through the full TETRA CC pipeline")
	}
	const (
		loops     = 20     // 40 s of stream
		toneHz    = 13_500 // inside the channel filter, outside the matched filter
		toneAt    = 2.5    // s
		schCutoff = 5.0    // s; the latch lands at ~3.5 s, the last SCH before it
	)
	r := feedAliasLatchStream(t, loops, toneHz, toneAt, schCutoff)
	t.Logf("bsch ok/fail %d/%d, after %.1f s: sch %d, payload stamps %d, longest payload gap %.2f s, payload resyncs at %v, escalations at %v",
		r.bschOK, r.bschFail, schCutoff, r.schAfter, r.payloadStamps, r.maxPayloadGap, r.payloadResyncs, r.escalations)

	// The scene must be the latched one: sync bursts keep decoding, SCH dead.
	if r.bschOK < 300 {
		t.Fatalf("only %d BSCH decoded: the sync bursts are not surviving the latch, so this is not the locked-but-deaf scene", r.bschOK)
	}
	if r.schAfter != 0 {
		t.Fatalf("%d SCH blocks decoded after %.1f s: the AFC did not latch the wrong bucket, so this is not the locked-but-deaf scene", r.schAfter, schCutoff)
	}

	// With no SCH decoding, nothing may keep the payload heartbeat alive.
	if r.payloadStamps != 0 {
		t.Errorf("payload heartbeat advanced %d times after %.1f s with zero SCH decoded (fed by the rotated BNCH)", r.payloadStamps, schCutoff)
	}
	// So the drought starts at the latch and the escape fires: first resync
	// ~12 s of signal after the last payload, escalation on the third budget.
	if len(r.payloadResyncs) == 0 {
		t.Fatalf("no payload-drought resync in %d s of a locked-but-deaf stream", loops*2)
	}
	if first := r.payloadResyncs[0]; first > schCutoff+tetraPayloadResyncTimeout.Seconds()+1 {
		t.Errorf("first payload-drought resync at %.2f s, want within one budget of the latch", first)
	}
	if len(r.escalations) == 0 {
		t.Errorf("payload drought never escalated to a lost lock (resyncs at %v)", r.payloadResyncs)
	}
}
