package phase1

import (
	"context"
	"log/slog"
	"math/rand"
	"sync/atomic"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// tsduBlocksWithCorruption builds one three-block TSDU on air (with status
// symbols) whose block `bad` is flipped beyond repair, and returns the
// stream with lead-in and tail padding. Each block carries its index in
// payload octet 0 so the test can tell which ones were dispatched.
func tsduBlocksWithCorruption(bad int, tail []uint8) []uint8 {
	var blocks []TSBK
	for i := 0; i < 3; i++ {
		b := TSBK{LB: i == 2, Opcode: OpRFSSStatusBroadcast}
		b.Payload[0] = byte(0xA0 + i)
		blocks = append(blocks, b)
	}
	frame := buildControlFrameMultiTSBK(0x293, DUIDTrunkingSignaling, blocks...)
	for i := 24 + 32 + 98*bad; i < 24+32+98*(bad+1); i++ {
		frame[i] = (^frame[i]) & 0x3
	}
	onAir := InjectControlStatusSymbols(append(frame, tail...))
	stream := make([]uint8, 10, 10+len(onAir)+16)
	return append(append(stream, onAir...), make([]uint8, 16)...)
}

// specCounter is a slog.Handler that counts the log lines a failed
// speculative block writes, so a test can tell the attempts happened.
type specCounter struct{ n atomic.Int64 }

func (h *specCounter) Enabled(context.Context, slog.Level) bool { return true }
func (h *specCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "tsbk speculative block did not decode" {
		h.n.Add(1)
	}
	return nil
}
func (h *specCounter) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *specCounter) WithGroup(string) slog.Handler      { return h }

// runTSDU feeds a stream through a fresh control channel and returns the
// payload markers of every CRC-clean block, the channel's stats and the
// number of speculative blocks that failed.
func runTSDU(t *testing.T, stream []uint8) ([]byte, CCStats, int64) {
	t.Helper()
	bus := events.NewBus(256)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	go func() {
		for range sub.C {
		}
	}()
	var got []byte
	spec := &specCounter{}
	cc := New(Options{
		Bus: bus, Log: slog.New(spec), SystemName: "TestSys", FrequencyHz: 851_000_000,
		PDUSink: func(b SignalingBlock) {
			if b.CRCOK {
				got = append(got, b.RawPayload[0])
			}
		},
	})
	cc.Process(stream, 0)
	return got, cc.Stats(), spec.n.Load()
}

// TestControlChannelContinuesPastFailedTSBKBlock: TSBK blocks are a fixed
// size, so a block that fails its trellis decode or CRC does not hide where
// the next one starts. The blocks after it are decoded on their own CRC.
// Before this change the decoder gave up on the rest of the TSDU.
func TestControlChannelContinuesPastFailedTSBKBlock(t *testing.T) {
	for _, tc := range []struct {
		bad  int
		want []byte
	}{
		{bad: 0, want: []byte{0xA1, 0xA2}},
		{bad: 1, want: []byte{0xA0, 0xA2}},
		{bad: 2, want: []byte{0xA0, 0xA1}},
	} {
		got, st, _ := runTSDU(t, tsduBlocksWithCorruption(tc.bad, nil))
		if string(got) != string(tc.want) {
			t.Errorf("block %d corrupted: dispatched % X, want % X", tc.bad, got, tc.want)
		}
		if f := st.TSBKCRCFailed + st.TSBKTrellisFailed; f != 1 {
			t.Errorf("block %d corrupted: %d failures counted, want 1", tc.bad, f)
		}
		if st.TSBKDecoded != 2 {
			t.Errorf("block %d corrupted: TSBKDecoded = %d, want 2", tc.bad, st.TSBKDecoded)
		}
	}
}

// TestControlChannelSpeculativeBlockFailureNotCounted: when a single-block
// TSDU's only block fails, its Last Block flag is lost and the decoder tries
// the next two positions. Those may not be blocks at all, so their failures
// must not reach the frame-error counters that ChannelHealth and the decode
// warnings read. The real block's failure still counts.
func TestControlChannelSpeculativeBlockFailureNotCounted(t *testing.T) {
	frame := buildControlFrame(0x293, DUIDTrunkingSignaling, TSBK{LB: true, Opcode: OpRFSSStatusBroadcast})
	for i := 24 + 32; i < len(frame); i++ {
		frame[i] = (^frame[i]) & 0x3
	}
	// What follows a last block is not a TSBK: random dibits stand in for
	// it. Seed 7 gives two speculative attempts that both fail.
	rng := rand.New(rand.NewSource(7))
	tail := make([]uint8, 2*98)
	for i := range tail {
		tail[i] = uint8(rng.Intn(4))
	}
	onAir := InjectControlStatusSymbols(append(frame, tail...))
	stream := append(append(make([]uint8, 10), onAir...), make([]uint8, 16)...)
	got, st, spec := runTSDU(t, stream)
	if len(got) != 0 {
		t.Fatalf("dispatched % X from a corrupted block and random data", got)
	}
	if f := st.TSBKCRCFailed + st.TSBKTrellisFailed; f != 1 {
		t.Errorf("%d failures counted, want 1 (the real block only)", f)
	}
	if spec != 2 {
		t.Errorf("%d speculative blocks failed, want 2", spec)
	}
}

// TestControlChannelSpeculativeBlockNeedsMoreThanItsCRC: random dibits pass
// the TSBK CRC about once in 65536 tries, and a speculative block may be
// exactly that: whatever follows a last block that failed. The hard decoder
// needs about 28 corrections to turn random dibits into a codeword, so a
// speculative block that needed more than tsbkSpeculativeMaxMetric is
// refused. The same 98 dibits in a first block's place are still accepted,
// as before: only a block that may not exist gets the stricter test.
func TestControlChannelSpeculativeBlockNeedsMoreThanItsCRC(t *testing.T) {
	// The first random block on this seed that passes the CRC.
	rng := rand.New(rand.NewSource(11))
	block := make([]uint8, 98)
	metric, tries := 0, 0
	for {
		tries++
		for i := range block {
			block[i] = uint8(rng.Intn(4))
		}
		var err error
		if _, metric, err = DecodeTSBKChannel(block); err == nil {
			break
		}
		if tries > 2_000_000 {
			t.Fatal("no random block passed the CRC")
		}
	}
	if metric <= tsbkSpeculativeMaxMetric {
		t.Fatalf("the random block needed %d corrections; the test wants one over %d", metric, tsbkSpeculativeMaxMetric)
	}
	t.Logf("random block %d passes the CRC with %d corrections", tries, metric)
	filler := make([]uint8, 98)
	for i := range filler {
		filler[i] = uint8(rng.Intn(4))
	}
	pad := func(raw []uint8) []uint8 {
		onAir := InjectControlStatusSymbols(raw)
		return append(append(make([]uint8, 10), onAir...), make([]uint8, 16)...)
	}

	// In a first block's place: accepted on its CRC.
	head := buildControlFrame(0x293, DUIDTrunkingSignaling, TSBK{})[:24+32]
	first := append(append(append([]uint8(nil), head...), block...), filler...)
	if got, _, _ := runTSDU(t, pad(first)); len(got) != 1 {
		t.Fatalf("as a first block: %d blocks dispatched, want 1 (the fixture no longer passes the CRC)", len(got))
	}

	// After a failed block: refused.
	frame := buildControlFrame(0x293, DUIDTrunkingSignaling, TSBK{LB: true, Opcode: OpRFSSStatusBroadcast})
	for i := 24 + 32; i < len(frame); i++ {
		frame[i] = (^frame[i]) & 0x3
	}
	after := append(append(frame, block...), filler...)
	got, st, spec := runTSDU(t, pad(after))
	if len(got) != 0 {
		t.Errorf("after a failed block: dispatched % X from random dibits", got)
	}
	if st.TSBKDecoded != 0 {
		t.Errorf("after a failed block: TSBKDecoded = %d, want 0", st.TSBKDecoded)
	}
	if f := st.TSBKCRCFailed + st.TSBKTrellisFailed; f != 1 {
		t.Errorf("after a failed block: %d failures counted, want 1 (the real block only)", f)
	}
	if spec != 2 {
		t.Errorf("after a failed block: %d speculative blocks refused, want 2", spec)
	}
}
