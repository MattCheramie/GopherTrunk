package composer

import (
	"context"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// Carrier squelch on trunked analog voice (issue #1408). The reporter's
// Motorola Type II recordings each closed with about 3 s of the open
// channel at full scale: the chain had no squelch, so it recorded whatever
// was on the frequency until the engine ended the call.

// mkTrunkComposer builds a composer whose voice source runs at rate, with a
// short hangtime so a test can watch the call end.
func mkTrunkComposer(t *testing.T, src *fakeSource, rate uint32, hangtime time.Duration, squelchOff bool) (*events.Bus, *recordingSink, *fakeEngine, func()) {
	t.Helper()
	bus := events.NewBus(8)
	sink := &recordingSink{}
	eng := &fakeEngine{}
	c, err := New(Options{
		Bus:             bus,
		Devices:         &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:            sink,
		Engine:          eng,
		IQSampleRate:    rate,
		PCMSampleRate:   8000,
		TouchInterval:   20 * time.Millisecond,
		VoiceHangtime:   hangtime,
		TrunkSquelchOff: squelchOff,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	return bus, sink, eng, func() {
		cancel()
		c.Close()
		bus.Close()
	}
}

// startTrunkCall publishes a trunked analog call start and waits for its
// chain to subscribe to the voice source.
func startTrunkCall(t *testing.T, bus *events.Bus, src *fakeSource, proto string) {
	t.Helper()
	bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: trunking.CallStart{
			Grant:        trunking.Grant{System: "Alpha", Protocol: proto, GroupID: 38320, FrequencyHz: 856_262_500},
			DeviceSerial: "VOICE-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool {
		src.mu.Lock()
		defer src.mu.Unlock()
		return len(src.chs) > 0
	})
}

// feedIQ hands iq to the chain in chunks, waiting for room so none is
// dropped (fakeSource.SendIQ sheds when the chain falls behind).
func feedIQ(src *fakeSource, iq []complex64, chunk int) {
	src.mu.Lock()
	chs := append([]chan []complex64(nil), src.chs...)
	src.mu.Unlock()
	for s := 0; s < len(iq); s += chunk {
		e := min(s+chunk, len(iq))
		for _, ch := range chs {
			ch <- iq[s:e]
		}
	}
}

// waitDrained waits until the chain has taken everything fed to it and had
// time to write it.
func waitDrained(t *testing.T, src *fakeSource) {
	t.Helper()
	waitFor(t, 20*time.Second, func() bool {
		src.mu.Lock()
		defer src.mu.Unlock()
		for _, ch := range src.chs {
			if len(ch) > 0 {
				return false
			}
		}
		return true
	})
	time.Sleep(50 * time.Millisecond)
}

// trunkNoise is receiver noise at sigma per component.
func trunkNoise(rng *rand.Rand, n int, sigma float64) []complex64 {
	out := make([]complex64, n)
	for i := range out {
		out[i] = complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
	return out
}

// addFMTone adds an FM carrier (700 Hz off centre, a 1 kHz tone at ±3 kHz
// deviation, amplitude 0.1) to iq[from:to].
func addFMTone(iq []complex64, from, to int, rate float64) {
	for i := from; i < to; i++ {
		tm := float64(i-from) / rate
		ph := 2*math.Pi*700*tm + 3*math.Sin(2*math.Pi*1000*tm)
		iq[i] += complex(float32(0.1*math.Cos(ph)), float32(0.1*math.Sin(ph)))
	}
}

// trunkCallIQ is a trunked analog call as the voice SDR hears it at 2.4 MS/s:
// lead seconds of empty channel, carrier seconds of an FM transmission 40 dB
// over the channel's noise, then tail seconds of empty channel again.
func trunkCallIQ(lead, carrier, tail float64) []complex64 {
	const rate = 2_400_000
	rng := rand.New(rand.NewSource(1408))
	a, b := int(lead*rate), int((lead+carrier)*rate)
	iq := trunkNoise(rng, b+int(tail*rate), 0.01)
	addFMTone(iq, a, b, rate)
	return iq
}

// The #1408 regression: a trunked analog call records its transmission and
// nothing of the empty channel around it. The old chain wrote all of it:
// 1.5 s of audio for a 0.5 s transmission, the rest discriminator noise at
// full scale.
func TestComposerTrunkedAnalogRecordsOnlyTheCarrier(t *testing.T) {
	for _, proto := range []string{"motorola", "ltr", "mpt1327", "edacs"} {
		t.Run(proto, func(t *testing.T) {
			src := newFakeSource()
			bus, sink, _, teardown := mkTrunkComposer(t, src, 2_400_000, 30*time.Second, false)
			defer teardown()
			startTrunkCall(t, bus, src, proto)

			feedIQ(src, trunkCallIQ(0.3, 0.5, 0.7), 8192)
			waitDrained(t, src)

			pcm := sink.pcmCopy("VOICE-1")
			// Up to 25 ms is given up at the start (the squelch has to
			// see the carrier) and up to 50 ms at the end (a close
			// reaches back by the look-ahead).
			if secs := float64(len(pcm)) / 8000; secs < 0.42 || secs > 0.50 {
				t.Errorf("recorded %.2f s of audio for a 0.5 s transmission in 1.5 s of IQ", secs)
			}
			// The tone peaks near 3900 (±3 kHz deviation); discriminator
			// noise runs to full scale.
			if peak := maxAbsPCM(pcm); peak < 2000 || peak > 8000 {
				t.Errorf("recorded audio peaks at %d; want the tone (about 3900) and none of the open channel (32767)", peak)
			}
		})
	}
}

// With the carrier gone the call must end on its own: only the carrier counts
// as voice, so the hangtime runs out. The old chain counted every written
// chunk, open channel included, and held the call for as long as IQ arrived.
func TestComposerTrunkedAnalogEndsCallAfterCarrierLoss(t *testing.T) {
	src := newFakeSource()
	// The hangtime and the no-voice startup window (twice it) run on the
	// wall clock, so they are generous: a chain starved on a loaded -race
	// runner must still reach the carrier, 75 ms of IQ in, inside 2 s.
	bus, _, eng, teardown := mkTrunkComposer(t, src, 2_400_000, time.Second, false)
	defer teardown()
	startTrunkCall(t, bus, src, "motorola")

	feedIQ(src, trunkCallIQ(0.05, 0.4, 0.1), 8192)
	// Keep the empty channel coming, as a live SDR does, until the call ends.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		rng := rand.New(rand.NewSource(2))
		for {
			select {
			case <-stop:
				return
			default:
				src.SendIQ(trunkNoise(rng, 8192, 0.01))
				time.Sleep(3 * time.Millisecond)
			}
		}
	}()

	waitFor(t, 20*time.Second, func() bool { return eng.endedCount() > 0 })
	if r := eng.endReason("VOICE-1"); r != trunking.EndReasonNormal {
		t.Errorf("call ended with reason %v, want normal (it carried a transmission)", r)
	}
}

// A call whose carrier never appears (the grant outlived the transmission,
// or the voice SDR is off the channel) records nothing and ends at the
// no-voice startup window, as a digital call that never decodes does.
func TestComposerTrunkedAnalogWithoutCarrierRecordsNothing(t *testing.T) {
	src := newFakeSource()
	bus, sink, eng, teardown := mkTrunkComposer(t, src, 2_400_000, 200*time.Millisecond, false)
	defer teardown()
	startTrunkCall(t, bus, src, "motorola")

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		rng := rand.New(rand.NewSource(3))
		for {
			select {
			case <-stop:
				return
			default:
				src.SendIQ(trunkNoise(rng, 8192, 0.01))
				time.Sleep(3 * time.Millisecond)
			}
		}
	}()

	waitFor(t, 20*time.Second, func() bool { return eng.endedCount() > 0 })
	if r := eng.endReason("VOICE-1"); r != trunking.EndReasonTimeout {
		t.Errorf("call ended with reason %v, want timeout (no carrier was ever heard)", r)
	}
	if n := sink.total("VOICE-1"); n != 0 {
		t.Errorf("recorded %d samples of an empty channel", n)
	}
}

// recordings.fm_trunk_squelch: false is the A/B: the chain records the whole
// call as it used to.
func TestComposerTrunkSquelchOffRecordsTheOpenChannel(t *testing.T) {
	src := newFakeSource()
	bus, sink, _, teardown := mkTrunkComposer(t, src, 2_400_000, 30*time.Second, true)
	defer teardown()
	startTrunkCall(t, bus, src, "motorola")

	feedIQ(src, trunkCallIQ(0.3, 0.5, 0.7), 8192)
	waitDrained(t, src)

	pcm := sink.pcmCopy("VOICE-1")
	if secs := float64(len(pcm)) / 8000; secs < 1.4 {
		t.Errorf("recorded %.2f s with the squelch off, want all 1.5 s", secs)
	}
	if peak := maxAbsPCM(pcm); peak < 20000 {
		t.Errorf("recorded audio peaks at %d with the squelch off; the open channel should be in it", peak)
	}
}

// The real call ending: 1 s of the #1408 reporter's voice-channel IQ, the
// repeater's carrier for 0.48 s and then the empty channel. The recording
// stops with the carrier and holds none of what follows. The carrier is
// silent here (the hang time after the last speech), so anything loud in the
// recording is the open channel.
func TestComposerTrunkedAnalogRealAirUnkey(t *testing.T) {
	const fixture = "../../scanner/conventional/testdata/motorola_typeii_unkey_856262k5_48k.cs16"
	iq := readCS16Fixture(t, fixture)

	src := newFakeSource()
	bus, sink, _, teardown := mkTrunkComposer(t, src, 48_000, 30*time.Second, false)
	defer teardown()
	startTrunkCall(t, bus, src, "motorola")
	feedIQ(src, iq, 164)
	waitDrained(t, src)

	pcm := sink.pcmCopy("VOICE-1")
	// The carrier drops 0.48 s in. The first 65 ms pass before the squelch
	// has a reading, and a close reaches back up to 60 ms.
	if secs := float64(len(pcm)) / 8000; secs < 0.33 || secs > 0.46 {
		t.Errorf("recorded %.3f s; the carrier lasts 0.48 s of the 1 s slice", secs)
	}
	if peak := maxAbsPCM(pcm); peak > 4000 {
		t.Errorf("recorded audio peaks at %d; the silent carrier stays under about 1500 and the open channel runs to 32767", peak)
	}
}

// gatedPCM, the output stage, on its own.

func ramp(n int, v int16) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// pushAll feeds pcm through g in 27-sample chunks (what a 2.4 MS/s chain
// produces per IQ chunk) and returns everything written.
func pushAll(g *gatedPCM, pcm []int16, open bool) []int16 {
	var out []int16
	for s := 0; s < len(pcm); s += 27 {
		out = append(out, g.push(pcm[s:min(s+27, len(pcm))], open)...)
	}
	return out
}

func TestGatedPCMWritesNothingWhileClosed(t *testing.T) {
	g := newGatedPCM(8000)
	if out := pushAll(g, ramp(16000, 30000), false); len(out) != 0 {
		t.Fatalf("wrote %d samples of a closed channel", len(out))
	}
}

// An open is not applied backwards: nothing held from before it is written,
// and the audio after it fades in.
func TestGatedPCMOpenWritesNothingFromBeforeIt(t *testing.T) {
	g := newGatedPCM(8000)
	pushAll(g, ramp(8000, 30000), false) // closed: the empty channel, loud
	out := pushAll(g, ramp(8000, 1000), true)
	// 8000 open samples went in and the newest 480 (60 ms) are still held.
	if want := 8000 - 480; len(out) != want {
		t.Fatalf("wrote %d samples, want %d", len(out), want)
	}
	if peak := maxAbsPCM(out); peak > 1000 {
		t.Errorf("wrote a sample of %d; nothing of the closed channel (30000) may be written", peak)
	}
	if out[0] > 1000/40+1 {
		t.Errorf("first written sample is %d; the fade-in should start near zero", out[0])
	}
	for i, v := range out[40:] {
		if v != 1000 {
			t.Fatalf("sample %d after the fade is %d, want 1000", i+40, v)
		}
	}
}

// A close mutes everything still held: the mute lands the look-ahead before
// the squelch reported it, ahead of the carrier's actual end.
func TestGatedPCMCloseReachesBackByTheLookahead(t *testing.T) {
	g := newGatedPCM(8000)
	a := pushAll(g, ramp(8000, 1000), true)
	b := pushAll(g, ramp(8000, 30000), false) // the open channel, loud
	out := append(a, b...)
	// 8000 open samples went in; the last 480 were still held at the
	// close and are muted. The fade-out (40 samples) is written from them.
	if want := 8000 - 480 + 40 - 1; len(out) < want-2 || len(out) > want+2 {
		t.Fatalf("wrote %d samples, want about %d", len(out), want)
	}
	if peak := maxAbsPCM(out); peak > 1000 {
		t.Errorf("wrote a sample of %d; nothing of the open channel (30000) may be written", peak)
	}
	if last := out[len(out)-1]; last > 100 {
		t.Errorf("last written sample is %d; the fade-out should end near zero", last)
	}
}

// A gap between two carriers of one call is written as silence when the
// second arrives, so the recording keeps its timing; silence ahead of the
// first carrier is not written.
func TestGatedPCMKeepsAGapBetweenCarriers(t *testing.T) {
	g := newGatedPCM(8000)
	var out []int16
	out = append(out, pushAll(g, ramp(4000, 30000), false)...) // before the call's first carrier
	out = append(out, pushAll(g, ramp(8000, 1000), true)...)
	out = append(out, pushAll(g, ramp(8000, 30000), false)...)
	out = append(out, pushAll(g, ramp(8000, 1000), true)...)
	out = append(out, pushAll(g, ramp(1000, 30000), false)...)
	// From the first carrier's start to the second's end is 3 s of input.
	if secs := float64(len(out)) / 8000; secs < 2.9 || secs > 3.05 {
		t.Errorf("wrote %.3f s; two 1 s carriers 1 s apart should come to about 3 s", secs)
	}
	if peak := maxAbsPCM(out); peak > 1000 {
		t.Errorf("wrote a sample of %d; nothing of the open channel (30000) may be written", peak)
	}
	var zeros int
	for _, v := range out {
		if v == 0 {
			zeros++
		}
	}
	if secs := float64(zeros) / 8000; secs < 0.9 || secs > 1.1 {
		t.Errorf("%.3f s of silence in the recording, want the 1 s gap", secs)
	}
}

// TestTrunkSquelchReplay replays voice-channel IQ captures of trunked analog
// calls (baseband.voice_iq_debug, cs16) through the FM chain with the
// carrier squelch off and on, and prints what each recorded. Skipped unless
// GT_FM_TRUNK_IQ names a .cs16 file or a directory of them; GT_FM_TRUNK_RATE
// is the capture rate (default 2400000).
//
//	GT_FM_TRUNK_IQ=<dir> go test ./internal/voice/composer -run TestTrunkSquelchReplay -v
func TestTrunkSquelchReplay(t *testing.T) {
	target := os.Getenv("GT_FM_TRUNK_IQ")
	if target == "" {
		t.Skip("set GT_FM_TRUNK_IQ to a .cs16 capture or a directory of them")
	}
	rate := uint32(2_400_000)
	if v, err := strconv.Atoi(os.Getenv("GT_FM_TRUNK_RATE")); err == nil && v > 0 {
		rate = uint32(v)
	}
	files := []string{target}
	if st, err := os.Stat(target); err == nil && st.IsDir() {
		files, _ = filepath.Glob(filepath.Join(target, "*.cs16"))
		sort.Strings(files)
	}
	chunk := max(int(rate)/293, 64) // 8192 samples at 2.4 MS/s
	replay := func(iq []complex64, squelchOff bool) []int16 {
		src := newFakeSource()
		bus, sink, _, teardown := mkTrunkComposer(t, src, rate, 30*time.Second, squelchOff)
		defer teardown()
		startTrunkCall(t, bus, src, "motorola")
		feedIQ(src, iq, chunk)
		waitDrained(t, src)
		return sink.pcmCopy("VOICE-1")
	}
	// loud counts samples over half scale: speech at ±5 kHz deviation
	// peaks near 6500, the open channel runs to full scale.
	loud := func(pcm []int16) (n int) {
		for _, v := range pcm {
			if v > 16000 || v < -16000 {
				n++
			}
		}
		return n
	}
	for _, f := range files {
		iq := readCS16Fixture(t, f)
		off, on := replay(iq, true), replay(iq, false)
		t.Logf("%s: %.2f s of IQ | squelch off: %.2f s recorded, %.2f s over half scale | squelch on: %.2f s recorded, %.3f s over half scale",
			filepath.Base(f), float64(len(iq))/float64(rate),
			float64(len(off))/8000, float64(loud(off))/8000,
			float64(len(on))/8000, float64(loud(on))/8000)
	}
}
