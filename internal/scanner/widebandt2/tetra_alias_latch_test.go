package widebandt2

import (
	"context"
	"encoding/binary"
	"log/slog"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	tetrarx "github.com/MattCheramie/GopherTrunk/internal/radio/tetra/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// latchLog records log messages with the stream time they were written at.
type latchLog struct {
	mu   sync.Mutex
	at   *float64
	msgs []struct {
		t   float64
		msg string
	}
}

func (h *latchLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *latchLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, struct {
		t   float64
		msg string
	}{*h.at, r.Message})
	h.mu.Unlock()
	return nil
}
func (h *latchLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *latchLog) WithGroup(string) slog.Handler      { return h }

func (h *latchLog) times(substr string) []float64 {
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

// TestWidebandTETRAAliasLatchedBNCHIsNotPayloadEvidence mirrors ccdecoder's
// TestTETRAAliasLatchedBNCHIsNotPayloadEvidence on the wideband TETRA tap
// (buildTETRAChannel, which shares the control channel and the payload-drought
// check's input): the committed marginal capture looped, a synthetic +13.5 kHz
// tone from 2.5 s latches the AFC one alias bucket off, SCH stops, and the
// sync burst's BNCH keeps decoding at rotation 1. Before the fix those BNCH
// decodes fed the payload heartbeat and the payload-drought resync never fired.
func TestWidebandTETRAAliasLatchedBNCHIsNotPayloadEvidence(t *testing.T) {
	if testing.Short() {
		t.Skip("feeds 40 s of 144 kS/s IQ through the full TETRA CC chain")
	}
	const (
		loops     = 20
		toneHz    = 13_500
		toneAt    = 2.5
		schCutoff = 5.0
		freq      = 467_912_500
	)
	raw, err := os.ReadFile("../ccdecoder/testdata/tetra_cc_sync_loss_2s_144k.cs16")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	base := make([]complex64, len(raw)/4)
	var pw float64
	for i := range base {
		re := int16(binary.LittleEndian.Uint16(raw[i*4:]))
		im := int16(binary.LittleEndian.Uint16(raw[i*4+2:]))
		base[i] = complex(float32(re)/32768, float32(im)/32768)
		pw += float64(real(base[i])*real(base[i]) + imag(base[i])*imag(base[i]))
	}
	amp := math.Sqrt(pw / float64(len(base)))

	var streamT float64
	h := &latchLog{at: &streamT}
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	sys := trunking.System{Name: "Test", Protocol: trunking.ProtocolTETRA, ControlChannels: []uint32{freq}}
	var rcv *tetraChannelReceiver
	// Pin the lock watchdog's clock to the heartbeat (see
	// TestWidebandTETRAPayloadDroughtForcesResyncAndEscalates): the check under
	// test counts signal, not wall time.
	ec, err := buildTETRAChannel(sys, ChannelConfig{FrequencyHz: freq, SystemName: "Test"}, tetraChannelRateHz, bus, slog.New(h),
		func() time.Time { return time.Unix(0, rcv.cc.LastActivityNano()) })
	if err != nil {
		t.Fatalf("buildTETRAChannel: %v", err)
	}
	rcv = ec.receiver.(*tetraChannelReceiver)
	// The scene needs the AFC to STAY in the wrong bucket; buildTETRAChannel
	// wires the sync-burst AFC step, which leaves it within two sync bursts.
	// Swap in a control channel and receiver wired the same way minus that
	// feedback (see ccdecoder's unstepTETRAPipeline); the channel receiver
	// and its payload-drought watchdog stay production.
	{
		cc := tetra.New(tetra.Options{Bus: bus, Log: slog.New(h), SystemName: "Test", FrequencyHz: freq})
		cc.SetChannelCoding(tetra.ChannelCodingOn)
		ch, _ := tetra.ParseChannelType("")
		cc.SetExpectedChannel(ch)
		cc.SetColourCode(0)
		clk, _ := tetrarx.ParseClockMode("")
		rcv.cc = cc
		rcv.rx = tetrarx.New(tetrarx.Options{
			SampleRateHz:        tetraChannelRateHz,
			DibitSink:           func(d []uint8, b int) { cc.Process(d, b) },
			SoftSink:            func(d []complex64, b int) { cc.StashSoft(d, b) },
			ClockMode:           clk,
			GardnerGain:         0.005,
			EnableAFC:           true,
			EnableChannelFilter: true,
			EnableEqualizer:     true,
			EnableDCBlock:       true,
		})
	}

	var schAfter int64
	stamps := 0
	lastPay := rcv.cc.LastPayloadNano()
	chunk := int(tetraChannelRateHz / 100)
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
			if ts := float64(s) / tetraChannelRateHz; ts >= toneAt {
				ph := 2 * math.Pi * toneHz * ts
				x += complex64(complex(amp*math.Cos(ph), amp*math.Sin(ph)))
			}
			buf[i] = x
		}
		streamT = float64(pos+n) / tetraChannelRateHz
		rcv.Process(buf[:n])
		st := rcv.cc.DrainStats()
		pay := rcv.cc.LastPayloadNano()
		if streamT > schCutoff {
			schAfter += st.SCHPDUs
			if pay != lastPay {
				stamps++
			}
		}
		lastPay = pay
	}
	ok, fail := rcv.cc.BSCHCounts()
	resyncs := h.times("tetra dsp resync (payload drought")
	esc := h.times("payload drought persists across resyncs")
	t.Logf("bsch ok/fail %d/%d, after %.1f s: sch %d, payload stamps %d, payload resyncs at %v, escalations at %v",
		ok, fail, schCutoff, schAfter, stamps, resyncs, esc)

	if ok < 300 {
		t.Fatalf("only %d BSCH decoded: not the locked-but-deaf scene", ok)
	}
	if schAfter != 0 {
		t.Fatalf("%d SCH blocks decoded after %.1f s: the AFC did not latch the wrong bucket", schAfter, schCutoff)
	}
	if stamps != 0 {
		t.Errorf("payload heartbeat advanced %d times with zero SCH decoded (fed by the rotated BNCH)", stamps)
	}
	if len(resyncs) == 0 {
		t.Fatalf("no payload-drought resync in %d s of a locked-but-deaf stream", loops*2)
	}
	if len(esc) == 0 {
		t.Errorf("payload drought never escalated to a lost lock (resyncs at %v)", resyncs)
	}
}
