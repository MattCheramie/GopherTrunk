package widebandt2

import (
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	p25phase2 "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2"
	p25p2rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase2/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// olsMMRPad is the zero padding appended to each capture (50 ms at
// 2.4 MS/s); GT_OLS_NOPAD=1 turns it off to show the end-of-file effect.
var olsMMRPad = func() int {
	if os.Getenv("GT_OLS_NOPAD") != "" {
		return 0
	}
	return 120_000
}()

// rechunk hands the receivers a bank's output in olsMMRChunk-sample pieces
// (GT_OLS_RECHUNK; 0 = as the bank emits it), so the banks' different
// output cadences (DDC ≈ 328 samples per 16384-sample input chunk, OLS 960
// per 20 ms block) can be ruled in or out as a cause of yield differences.
var olsMMRChunk = atoiOr(os.Getenv("GT_OLS_RECHUNK"), 0)

func rechunk(f func([]complex64)) tuner.SinkFunc {
	var pend []complex64
	return func(o []complex64) {
		if len(o) == 0 {
			return
		}
		if olsMMRChunk <= 0 {
			f(o)
			return
		}
		pend = append(pend, o...)
		for len(pend) >= olsMMRChunk {
			f(pend[:olsMMRChunk])
			pend = append(pend[:0], pend[olsMMRChunk:]...)
		}
	}
}

// delayed prepends n zero samples to a tap's output: it moves the
// receivers' symbol start phase, which on its own changes the Phase 2 yield
// on these short captures (the OLS bank's extra 114-sample group delay at
// 48 kHz is a different start phase from the DDC's), so the comparison is
// summed over start phases 0..9.
func delayed(f tuner.SinkFunc, n int) tuner.SinkFunc {
	return func(o []complex64) {
		if n > 0 && len(o) > 0 {
			f(make([]complex64, n))
			n = 0
		}
		f(o)
	}
}

// olsMMRCounts is what one bank delivers from one MMR capture.
type olsMMRCounts struct {
	tsbk       uint64 // P1 control channel: CRC-valid TSBKs (the channel's decoded counter)
	p2MAC      uint64 // P2 control-channel path: MAC messages decoded (seeded)
	sisch      int    // P2 independent receiver: S-ISCH sync words (≤ 4 bit errors)
	bursts     int    // P2: bursts the AirFramer cut
	burstsIn   int    // P2: of those, bursts that start inside the capture (not in the zero padding)
	garbage    int    // P2: bursts inside the capture whose DUID is not the idle carrier's (SACCH on slots 10/11, DATCH elsewhere)
	sacch      int    // P2: SACCH-S bursts
	sacchValid int    // P2: SACCH-S bursts CRC-valid with the site's seed
	macValid   int    // P2: any burst whose MAC decodes CRC-valid
	firstBurst int    // P2: dibit index of the first burst the framer cut (-1: none)
}

func readCFile(t *testing.T, path string) []complex64 {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	iq := make([]complex64, len(raw)/8)
	for i := range iq {
		iq[i] = complex(math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i:])),
			math.Float32frombits(binary.LittleEndian.Uint32(raw[8*i+4:])))
	}
	return iq
}

// olsMMRRun pushes one capture through a bank built by mk and counts the two
// carriers' decodes with the production receivers: buildChannel for the
// Phase 1 control channel at +37.5 kHz and the Phase 2 carrier at +637.5 kHz
// (seed from the site's identity, as TestP25Phase2ChannelRealAirEveryStartPhase
// installs it), plus a voice-chain-configured Phase 2 receiver and AirFramer
// for what TestRealAirMMRPhase2MACDecodes counts.
func olsMMRRun(t *testing.T, iq []complex64, pad int, mk func(p1, p2 tuner.SinkFunc) interface {
	Process([]complex64)
}) olsMMRCounts {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const center = 420_012_500
	const f1, f2 = center + 37_500, center + 637_500
	bus := events.NewBus(4096)
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()
	go func() {
		for range sub.C { //nolint:revive // drain
		}
	}()
	p1, err := buildChannel(p25Phase1System("mmr1", f1), ChannelConfig{FrequencyHz: f1, SystemName: "mmr1"}, 48_000, bus, log, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	sys2 := trunking.System{Name: "mmr2", Protocol: trunking.ProtocolP25Phase2,
		ControlChannels: []uint32{f2}, WACN: 0xBEE00, SystemID: 0x164}
	p2, err := buildChannel(sys2, ChannelConfig{FrequencyHz: f2, SystemName: "mmr2"}, 48_000, bus, log, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	seed := framing.PN44SeedFromIdentity(0xBEE00, 0x164, 0x164)
	p2.processor.(*p25phase2.ControlChannel).SetScramblerSeed(seed)

	var c olsMMRCounts
	// Dibits (6000/s) covered by the capture itself, less 10 ms of margin.
	captureDibits := int(float64(len(iq))/2_400_000*6000) - 60
	masks := p25phase2.NewAirMasks(seed)
	framer := p25phase2.NewAirFramer()
	var w uint64
	nd := 0
	rx := p25p2rx.New(p25p2rx.Options{
		SampleRateHz: 48_000,
		ClockMode:    p25p2rx.ClockGardner,
		GardnerGain:  0.005,
		DibitSink: func(d []uint8, _ int) {
			for _, x := range d {
				w = (w<<2 | uint64(x&3)) & (1<<40 - 1)
				nd++
				if nd >= p25phase2.AirISCHDibits && bits.OnesCount64(w^p25phase2.SISCHSync) <= 4 {
					c.sisch++
				}
			}
			for _, b := range framer.Process(d, nd-len(d)) {
				if c.bursts == 0 {
					c.firstBurst = b.StartDibit
				}
				c.bursts++
				if b.StartDibit+p25phase2.AirPacketDibits <= captureDibits {
					c.burstsIn++
					want := p25phase2.DUIDDATCHScrambled
					if b.Slot >= 10 {
						want = p25phase2.DUIDSACCHScrambled
					}
					if b.DUID != want {
						c.garbage++
					}
				}
				if _, ok := p25phase2.DecodeAirMAC(b, masks); ok {
					c.macValid++
					if b.DUID == p25phase2.DUIDSACCHScrambled {
						c.sacchValid++
					}
				}
				if b.DUID == p25phase2.DUIDSACCHScrambled {
					c.sacch++
				}
			}
		},
	})
	rx.ArmTimingAcquisition()

	feed1 := func(o []complex64) { p1.receiver.Process(o) }
	feed2 := func(o []complex64) {
		p2.receiver.Process(o)
		rx.Process(o)
	}
	bank := mk(rechunk(feed1), rechunk(feed2))
	for i := 0; i < len(iq); i += 16384 {
		bank.Process(iq[i:min(i+16384, len(iq))])
	}
	if pad > 0 {
		// Flush: the OLS bank holds back up to one 20 ms block plus its
		// 2.5 ms group delay; zeros push the capture's tail out of every
		// bank alike.
		bank.Process(make([]complex64, pad))
	}
	c.tsbk = p1.decoded()
	c.p2MAC = p2.decoded()
	return c
}

// TestOverlapSaveRealAirMMRDecodeEquality runs every MMR capture through the
// DDC bank (built as the engine builds it for this plan) and the overlap-save
// bank (wide masks, and ±6250 Hz channel masks) and compares decode yield.
// Skipped when samples/mmr is absent.
func TestOverlapSaveRealAirMMRDecodeEquality(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "samples", "mmr")
	if _, err := os.Stat(filepath.Join(dir, "mmr-s9-1.cfile")); err != nil {
		t.Skip("samples/mmr not present")
	}
	if testing.Short() {
		t.Skip("short")
	}
	const rate = 2_400_000.0
	type bankFn func(p1, p2 tuner.SinkFunc) interface{ Process([]complex64) }
	phases := 10
	if os.Getenv("GT_OLS_ONE_PHASE") != "" {
		phases = 1
	}
	banks := []struct {
		name string
		mk   bankFn
	}{
		{"ddc", func(p1, p2 tuner.SinkFunc) interface{ Process([]complex64) } {
			b := tuner.NewDDCBankForPlan(rate, 48_000, guardFrac, 637_500, 48_000)
			// GT_OLS_DDC_EXTRA delays the DDC's output by that many samples
			// (114 = the OLS bank's extra group delay at 48 kHz), to show a
			// start-time difference is all that separates the two.
			extra := atoiOr(os.Getenv("GT_OLS_DDC_EXTRA"), 0)
			b.AddTapAtRate(37_500, 48_000, delayed(p1, extra))
			b.AddTapAtRate(637_500, 48_000, delayed(p2, extra))
			return b
		}},
		{"ols-wide", func(p1, p2 tuner.SinkFunc) interface{ Process([]complex64) } {
			b, err := tuner.NewOverlapSaveBank(rate, 48_000, guardFrac)
			if err != nil {
				t.Fatal(err)
			}
			b.AddTapAtRate(37_500, 48_000, p1)
			b.AddTapAtRate(637_500, 48_000, p2)
			return b
		}},
		{"ols-6250", func(p1, p2 tuner.SinkFunc) interface{ Process([]complex64) } {
			b, err := tuner.NewOverlapSaveBank(rate, 48_000, guardFrac)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.AddTapFiltered(37_500, 48_000, 6250, p1); err != nil {
				t.Fatal(err)
			}
			if _, err := b.AddTapFiltered(637_500, 48_000, 6250, p2); err != nil {
				t.Fatal(err)
			}
			return b
		}},
	}
	totals := make([]olsMMRCounts, len(banks))
	add := func(tt *olsMMRCounts, c olsMMRCounts) {
		tt.tsbk += c.tsbk
		tt.p2MAC += c.p2MAC
		tt.sisch += c.sisch
		tt.bursts += c.bursts
		tt.burstsIn += c.burstsIn
		tt.garbage += c.garbage
		tt.sacch += c.sacch
		tt.sacchValid += c.sacchValid
		tt.macValid += c.macValid
	}
	t.Logf("start phase 0 per file, then each file summed over %d start phases", phases)
	t.Logf("%-12s %-9s %6s %6s %6s %7s %7s %7s %6s %7s %6s", "file", "bank", "TSBK", "P2MAC", "SISCH", "bursts", "burstIn", "garbage", "SACCH", "SACCHok", "MACok")
	for f := 1; f <= 9; f++ {
		iq := readCFile(t, filepath.Join(dir, fmt.Sprintf("mmr-s9-%d.cfile", f)))
		for i, bk := range banks {
			var sum olsMMRCounts
			for d := 0; d < phases; d++ {
				mk := func(p1, p2 tuner.SinkFunc) interface{ Process([]complex64) } {
					return bk.mk(delayed(p1, d), delayed(p2, d))
				}
				c := olsMMRRun(t, iq, olsMMRPad, mk)
				if d == 0 && os.Getenv("GT_OLS_FIRST") != "" {
					t.Logf("mmr-s9-%d %s: first P2 burst at dibit %d (%.1f ms)", f, bk.name, c.firstBurst, float64(c.firstBurst)/6)
				}
				if d == 0 {
					t.Logf("mmr-s9-%-5d %-9s %6d %6d %6d %7d %7d %7d %6d %7d %6d", f, bk.name, c.tsbk, c.p2MAC, c.sisch, c.bursts, c.burstsIn, c.garbage, c.sacch, c.sacchValid, c.macValid)
				}
				add(&sum, c)
			}
			if phases > 1 {
				t.Logf("mmr-s9-%d x%-2d %-9s %6d %6d %6d %7d %7d %7d %6d %7d %6d", f, phases, bk.name, sum.tsbk, sum.p2MAC, sum.sisch, sum.bursts, sum.burstsIn, sum.garbage, sum.sacch, sum.sacchValid, sum.macValid)
			}
			add(&totals[i], sum)
		}
	}
	for i, bk := range banks {
		c := totals[i]
		t.Logf("%-12s %-9s %6d %6d %6d %7d %7d %7d %6d %7d %6d", "TOTAL", bk.name, c.tsbk, c.p2MAC, c.sisch, c.bursts, c.burstsIn, c.garbage, c.sacch, c.sacchValid, c.macValid)
	}
	ref := totals[0]
	for i := 1; i < len(banks); i++ {
		c := totals[i]
		// Within 1 % of the DDC on every count, over all start phases.
		short := func(a, b float64) bool { return a < 0.99*b }
		if short(float64(c.tsbk), float64(ref.tsbk)) || short(float64(c.sacchValid), float64(ref.sacchValid)) ||
			short(float64(c.macValid), float64(ref.macValid)) || short(float64(c.p2MAC), float64(ref.p2MAC)) {
			t.Errorf("%s decodes more than 1 %% less than ddc: TSBK %d vs %d, P2MAC %d vs %d, SACCH-ok %d vs %d, MAC-ok %d vs %d",
				banks[i].name, c.tsbk, ref.tsbk, c.p2MAC, ref.p2MAC, c.sacchValid, ref.sacchValid, c.macValid, ref.macValid)
		}
	}
}
