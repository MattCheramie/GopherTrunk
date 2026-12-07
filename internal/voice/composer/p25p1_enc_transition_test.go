package composer

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"github.com/MattCheramie/GopherTrunk/internal/voice/imbe"
)

// p25p1TestSF is one superframe (LDU1 + LDU2) of a mixed clear/encrypted
// test stream.
type p25p1TestSF struct {
	// encrypted superframes are scrambled with the stream key under the
	// LFSR MI schedule and their LDU2 announces the next MI; clear ones
	// carry their frames as-is and an ALGID 0x80 Encryption Sync.
	encrypted bool
	// strayES, when set, makes this superframe's LDU2 announce the OTHER
	// state than the audio it carries: a clear ES inside an encrypted
	// superframe, or an encrypted one inside a clear superframe.
	strayES bool
	// tduAfter appends a Terminator Data Unit after the superframe.
	tduAfter bool
}

// buildP25P1MixedStream emits a lead-in followed by sfs and a closing LDU1
// (so the receiver delivers the last real LDU). want[k] holds superframe
// k's 18 CLEAR packed frames: an encrypted superframe decrypted correctly,
// or a clear one written untouched, records exactly these.
func buildP25P1MixedStream(t *testing.T, key []byte, keyID uint16, mi0 [9]byte, sfs []p25p1TestSF) (dibits []uint8, want [][][]byte) {
	t.Helper()
	dibits = make([]uint8, 2400)
	for i := range dibits {
		dibits[i] = uint8(i % 4)
	}
	seed := 5000
	mi := mi0
	appendLDU := func(duid phase1.DUID, frames [phase1.LDUVoiceSubframeCount][]byte, lces [phase1.LDULCESBlockCount][]byte) {
		var voice [phase1.LDUVoiceSubframeCount][]byte
		for s := range voice {
			onAir, err := imbe.EncodeFrameToChannel(p25InfoBitsFromFrame(frames[s]))
			if err != nil {
				t.Fatalf("EncodeFrameToChannel: %v", err)
			}
			voice[s] = onAir
		}
		var lsd [phase1.LDULSDBlockCount][]byte
		ldu, err := phase1.AssembleLDU(0x123, duid, voice, lces, lsd)
		if err != nil {
			t.Fatalf("AssembleLDU: %v", err)
		}
		dibits = append(dibits, framing.BitsToDibits(ldu)...)
	}
	clearFrames := func() [phase1.LDUVoiceSubframeCount][]byte {
		var out [phase1.LDUVoiceSubframeCount][]byte
		for s := range out {
			f, err := imbe.PackInfoBitsToFrame(p25p1VoiceInfo(seed))
			if err != nil {
				t.Fatal(err)
			}
			seed++
			out[s] = f
		}
		return out
	}
	for _, sf := range sfs {
		ks, err := phase1.VoiceSuperframeKeystream(p25.AlgorithmADP, key, mi)
		if err != nil {
			t.Fatal(err)
		}
		next := phase1.AdvanceMI(mi)
		var sfWant [][]byte
		for _, duid := range []phase1.DUID{phase1.DUIDLogicalLink1, phase1.DUIDLogicalLink2} {
			clear := clearFrames()
			onAir := clear
			for s := range clear {
				sfWant = append(sfWant, append([]byte(nil), clear[s]...))
				onAir[s] = append([]byte(nil), clear[s]...)
			}
			if sf.encrypted {
				if _, err := phase1.DescrambleVoiceFrames(p25.AlgorithmADP, ks, duid, &onAir); err != nil {
					t.Fatal(err)
				}
			}
			var lces [phase1.LDULCESBlockCount][]byte
			if duid == phase1.DUIDLogicalLink2 {
				esEnc := sf.encrypted != sf.strayES
				es := phase1.EncryptionSync{AlgorithmID: phase1.AlgorithmClear}
				if esEnc {
					es = phase1.EncryptionSync{MessageIndicator: next, AlgorithmID: p25.AlgorithmADP, KeyID: keyID}
				}
				lces = phase1.AssembleEncryptionSync(es)
			}
			appendLDU(duid, onAir, lces)
		}
		want = append(want, sfWant)
		if sf.encrypted {
			mi = next
		}
		if sf.tduAfter {
			dibits = append(dibits, p25p1TDUDibits()...)
		}
	}
	var none [phase1.LDULCESBlockCount][]byte
	appendLDU(phase1.DUIDLogicalLink1, clearFrames(), none)
	return dibits, want
}

// runP25EncTransitionChain drives one Phase 1 voice chain over iq and
// returns the recorded raw frames plus every composer-published
// CallEncryption for the serial, in order.
func runP25EncTransitionChain(t *testing.T, iq []complex64, resolver KeyResolver, grantEncrypted bool, minFrames int) ([][]byte, []trunking.CallEncryption) {
	t.Helper()
	const sampleRate = 48_000.0
	src := newFakeSource()
	bus := events.NewBus(64)
	sink := &recordingSink{}
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-MIX": src}},
		Sink:          sink,
		Engine:        &fakeEngine{},
		IQSampleRate:  uint32(sampleRate),
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
		KeyResolver:   resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()
	sub := bus.Subscribe()
	defer sub.Close()

	bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: trunking.CallStart{
			Grant: trunking.Grant{
				System: "P25ADPSite", Protocol: "p25",
				GroupID: 42, FrequencyHz: 851_000_000, Encrypted: grantEncrypted,
			},
			DeviceSerial: "VOICE-MIX",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)
	var encs []trunking.CallEncryption
	drain := func() {
		for {
			select {
			case ev := <-sub.C:
				if ce, ok := ev.Payload.(trunking.CallEncryption); ok && ev.Kind == events.KindCallEncryption && ce.DeviceSerial == "VOICE-MIX" {
					encs = append(encs, ce)
				}
			default:
				return
			}
		}
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && len(sink.rawFrames("VOICE-MIX")) < minFrames {
		drain()
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	drain()
	t.Logf("recorded %d frames, %d encryption events", len(sink.rawFrames("VOICE-MIX")), len(encs))
	return sink.rawFrames("VOICE-MIX"), encs
}

// transitionIQ modulates a test stream 100 Hz off the channel center, as a
// real transmitter is. Modulated exactly on center, a noise-free C4FM
// stream keeps its symbol phases on a fixed grid and so carries slowly
// varying content at 0 Hz, which the voice receiver's DC block removes:
// bursts of dibit errors that can cost a whole LDU, at places that move
// with any change to the stream's bits.
func transitionIQ(dibits []uint8) []complex64 {
	iq := demod.ModulateP25C4FM(dibits, transitionRate, transitionDev)
	const offsetHz = 100.0
	for i := range iq {
		ph := 2 * math.Pi * offsetHz * float64(i) / transitionRate
		iq[i] *= complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
	}
	return iq
}

func adpTestResolver(key []byte, keyID uint16) KeyResolver {
	return func(system, algorithm string, kid uint16, _ uint32) ([]byte, bool) {
		if system == "P25ADPSite" && algorithm == "rc4" && kid == keyID {
			return key, true
		}
		return nil, false
	}
}

func frameSet(sfs ...[][]byte) map[string]struct{} {
	m := map[string]struct{}{}
	for _, sf := range sfs {
		for _, f := range sf {
			m[string(f)] = struct{}{}
		}
	}
	return m
}

func countIn(got [][]byte, set map[string]struct{}) int {
	n := 0
	for _, g := range got {
		if _, ok := set[string(g)]; ok {
			n++
		}
	}
	return n
}

func encAlgs(encs []trunking.CallEncryption) []uint8 {
	out := make([]uint8, len(encs))
	for i, e := range encs {
		out[i] = e.AlgorithmID
	}
	return out
}

var (
	transitionKey = []byte{0x12, 0x34, 0x56, 0x78, 0x90}
	transitionMI  = [9]byte{0xC5, 0x25, 0xBC, 0xC7, 0xF7, 0x2B, 0x67, 0xE9, 0x00}
)

const (
	transitionKeyID = 3
	transitionRate  = 48_000.0
	transitionDev   = 1800.0
)

// assertSFIntact fails unless at least 14 of superframe k's 18 frames were
// recorded bit-identical to want[k]. The receiver's FEC occasionally
// returns a partially corrected frame, so a few misses are tolerated; a
// wrongly descrambled (or undecrypted) superframe matches none.
func assertSFIntact(t *testing.T, got [][]byte, want [][][]byte, k int, what string) {
	t.Helper()
	if n := countIn(got, frameSet(want[k])); n < 14 {
		t.Fatalf("superframe %d (%s): %d of 18 frames recorded as the clear frames", k, what, n)
	}
}

// The receiver loses up to the first superframe and a half to clock
// acquisition, so every scenario below opens with two encrypted (or clear)
// superframes it does not assert on.

// TestComposerP25Phase1ClearOverAfterEncryptedOverIsNotDescrambled: an
// encrypted over, a terminator, then a clear over on the same chain with a
// key configured. The clear over's frames must reach the recorder exactly
// as decoded and a clear CallEncryption must follow the encrypted one. The
// chain used to keep the encrypted over's decrypt state and XOR the clear
// over with a keystream, recording noise.
func TestComposerP25Phase1ClearOverAfterEncryptedOverIsNotDescrambled(t *testing.T) {
	sfs := []p25p1TestSF{
		{encrypted: true}, {encrypted: true}, {encrypted: true}, {encrypted: true, tduAfter: true},
		{}, {}, {},
	}
	dibits, want := buildP25P1MixedStream(t, transitionKey, transitionKeyID, transitionMI, sfs)
	iq := transitionIQ(dibits)
	got, encs := runP25EncTransitionChain(t, iq, adpTestResolver(transitionKey, transitionKeyID), true, 5*18)

	for _, k := range []int{2, 3} {
		assertSFIntact(t, got, want, k, "encrypted over, decrypted")
	}
	for _, k := range []int{4, 5, 6} {
		assertSFIntact(t, got, want, k, "clear over after the terminator")
	}
	algs := encAlgs(encs)
	if len(algs) != 2 || algs[0] != p25.AlgorithmADP || algs[1] != phase1.AlgorithmClear {
		t.Fatalf("CallEncryption algorithms = %#x, want [0xaa 0x80] (encrypted, then clear once)", algs)
	}
}

// TestComposerP25Phase1MissedTerminatorChangesAfterTwoES: an encrypted over
// runs straight into a clear one with no terminator. The first clear ES is
// not trusted alone, so the first clear superframe and the next LDU1 are
// still treated as encrypted (descrambled into noise); from the LDU2 whose
// ES is the second agreeing clear one, the frames are written untouched,
// and exactly one clear CallEncryption is published.
func TestComposerP25Phase1MissedTerminatorChangesAfterTwoES(t *testing.T) {
	sfs := []p25p1TestSF{
		{encrypted: true}, {encrypted: true}, {encrypted: true},
		{}, {}, {}, {},
	}
	dibits, want := buildP25P1MixedStream(t, transitionKey, transitionKeyID, transitionMI, sfs)
	iq := transitionIQ(dibits)
	got, encs := runP25EncTransitionChain(t, iq, adpTestResolver(transitionKey, transitionKeyID), true, 5*18)

	assertSFIntact(t, got, want, 2, "encrypted over, decrypted")
	window := frameSet(want[3], want[4][:9])
	if n := countIn(got, window); n != 0 {
		t.Fatalf("%d frames of the unconfirmed window recorded untouched — one clear ES flipped the over", n)
	}
	if n := countIn(got, frameSet(want[4][9:])); n < 7 {
		t.Fatalf("LDU2 of the second clear superframe: %d of 9 frames untouched", n)
	}
	for _, k := range []int{5, 6} {
		assertSFIntact(t, got, want, k, "clear after the second clear ES")
	}
	algs := encAlgs(encs)
	if len(algs) != 2 || algs[0] != p25.AlgorithmADP || algs[1] != phase1.AlgorithmClear {
		t.Fatalf("CallEncryption algorithms = %#x, want [0xaa 0x80]", algs)
	}
}

// TestComposerP25Phase1StrayESChangesNothing: one clear ES inside an
// encrypted over, and one encrypted ES inside a clear over, change neither
// the audio nor the published state.
func TestComposerP25Phase1StrayESChangesNothing(t *testing.T) {
	t.Run("clear ES in encrypted over", func(t *testing.T) {
		sfs := []p25p1TestSF{
			{encrypted: true}, {encrypted: true}, {encrypted: true}, {encrypted: true, strayES: true},
			{encrypted: true}, {encrypted: true},
		}
		dibits, want := buildP25P1MixedStream(t, transitionKey, transitionKeyID, transitionMI, sfs)
		iq := transitionIQ(dibits)
		got, encs := runP25EncTransitionChain(t, iq, adpTestResolver(transitionKey, transitionKeyID), true, 4*18)
		for k := 2; k < len(sfs); k++ {
			assertSFIntact(t, got, want, k, "encrypted, decrypted")
		}
		if algs := encAlgs(encs); len(algs) != 1 || algs[0] != p25.AlgorithmADP {
			t.Fatalf("CallEncryption algorithms = %#x, want [0xaa] only", algs)
		}
	})
	t.Run("encrypted ES in clear over", func(t *testing.T) {
		sfs := []p25p1TestSF{
			{}, {}, {}, {strayES: true}, {}, {},
		}
		dibits, want := buildP25P1MixedStream(t, transitionKey, transitionKeyID, transitionMI, sfs)
		iq := transitionIQ(dibits)
		got, encs := runP25EncTransitionChain(t, iq, adpTestResolver(transitionKey, transitionKeyID), false, 4*18)
		for k := 2; k < len(sfs); k++ {
			assertSFIntact(t, got, want, k, "clear, untouched")
		}
		// The call's first state is published (clear); the stray ES is not.
		if algs := encAlgs(encs); len(algs) != 1 || algs[0] != phase1.AlgorithmClear {
			t.Fatalf("CallEncryption algorithms = %#x, want [0x80] only", algs)
		}
	})
}
