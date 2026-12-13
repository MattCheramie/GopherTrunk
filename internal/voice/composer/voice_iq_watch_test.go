package composer

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// iqWatchComposer is a running composer on one voice source, with its log
// captured.
func iqWatchComposer(t *testing.T, src *fakeSource) (*Composer, *events.Bus, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	bus := events.NewBus(32)
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"VOICE-1": src}},
		Sink:          &recordingSink{},
		Engine:        &fakeEngine{},
		IQSampleRate:  2_400_000,
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
		Log:           slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	t.Cleanup(func() {
		cancel()
		c.Close()
		bus.Close()
	})
	return c, bus, logs
}

// oneCall runs one three-second call on VOICE-1 through the composer: the
// CallStart, optionally some IQ, then the CallEnd the engine would publish.
func oneCall(t *testing.T, c *Composer, bus *events.Bus, src *fakeSource, withIQ bool) {
	t.Helper()
	grant := trunking.Grant{System: "MSP", Protocol: "fm", GroupID: 100, FrequencyHz: 856_437_500, CallID: 7}
	started := time.Now().Add(-3 * time.Second)
	before := func() int {
		src.mu.Lock()
		defer src.mu.Unlock()
		return len(src.chs)
	}()
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: grant, DeviceSerial: "VOICE-1", StartedAt: started,
	}})
	waitFor(t, 2*time.Second, func() bool {
		src.mu.Lock()
		defer src.mu.Unlock()
		return len(src.chs) > before && len(c.ActiveChains()) == 1
	})
	if withIQ {
		chunk := make([]complex64, 4096)
		for i := range chunk {
			chunk[i] = complex(0.01, -0.01)
		}
		// The chain reads its stream from its own goroutine; send until a
		// chunk has been taken.
		waitFor(t, 2*time.Second, func() bool {
			src.SendIQ(chunk)
			src.mu.Lock()
			defer src.mu.Unlock()
			return len(src.chs[len(src.chs)-1]) == 0
		})
		time.Sleep(20 * time.Millisecond)
	}
	bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: grant, DeviceSerial: "VOICE-1", StartedAt: started, EndedAt: time.Now(),
		Reason: trunking.EndReasonTimeout,
	}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 0 })
}

const noIQWarning = "receiving no IQ samples at all"

// TestComposerWarnsWhenVoiceCallsReceiveNoIQ is issue #1487 from the voice
// side. The wideband SDR's stream had stopped, the control SDR went on
// decoding grants, and about 1,450 calls were started and ended with no
// audio. Each chain was handed a stream that delivered nothing, and nothing
// at INFO or above said so.
func TestComposerWarnsWhenVoiceCallsReceiveNoIQ(t *testing.T) {
	src := newFakeSource()
	c, bus, logs := iqWatchComposer(t, src)

	oneCall(t, c, bus, src, false)
	oneCall(t, c, bus, src, false)
	// handleEnd logs after the chain is gone from ActiveChains; give the
	// second call's end a moment before asserting on its absence.
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(logs.String(), noIQWarning) {
		t.Fatalf("warned after two calls; one can be a call that ended as its stream opened:\n%s", logs.String())
	}
	oneCall(t, c, bus, src, false)
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(logs.String(), noIQWarning) })
	out := logs.String()
	for _, want := range []string{"level=WARN", "sdr=VOICE-1", "calls_without_iq=3", "system=MSP", "frequency_hz=856437500"} {
		if !strings.Contains(out, want) {
			t.Errorf("warning is missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, noIQWarning); n != 1 {
		t.Errorf("%d warnings after three calls, want 1", n)
	}

	// More of the same within the repeat interval adds nothing.
	oneCall(t, c, bus, src, false)
	time.Sleep(50 * time.Millisecond)
	if n := strings.Count(logs.String(), noIQWarning); n != 1 {
		t.Errorf("%d warnings after four calls, want 1 until the repeat interval", n)
	}

	// The stream comes back: said once, and the count starts over.
	oneCall(t, c, bus, src, true)
	waitFor(t, 2*time.Second, func() bool {
		return strings.Contains(logs.String(), "receiving IQ again")
	})
	oneCall(t, c, bus, src, false)
	oneCall(t, c, bus, src, false)
	time.Sleep(50 * time.Millisecond)
	if n := strings.Count(logs.String(), noIQWarning); n != 1 {
		t.Errorf("%d warnings: two calls after the stream came back are a new run, not a fifth and sixth", n)
	}
}

// TestComposerNoIQWarningNeedsAStreamThatDeliversNothing: calls that receive
// samples never warn, whatever is in them (here: a few millivolts of DC, no
// carrier, nothing decodable).
func TestComposerNoIQWarningNeedsAStreamThatDeliversNothing(t *testing.T) {
	src := newFakeSource()
	c, bus, logs := iqWatchComposer(t, src)
	for i := 0; i < 5; i++ {
		oneCall(t, c, bus, src, true)
	}
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(logs.String(), noIQWarning) {
		t.Errorf("warned although every call received samples:\n%s", logs.String())
	}
}

// TestVoiceIQWatchIgnoresCallsTooShortToJudge: a call ended within a second
// of its start may not have seen its first chunk, and one with no start time
// cannot be measured.
func TestVoiceIQWatchIgnoresCallsTooShortToJudge(t *testing.T) {
	logs := &syncBuffer{}
	c := &Composer{log: slog.New(slog.NewTextHandler(logs, nil))}
	ch := &chain{carrier: callCarrier{sdrSerial: "WB-1"}}
	now := time.Now()
	for i := 0; i < 10; i++ {
		c.noteVoiceIQ(ch, trunking.CallEnd{DeviceSerial: "wb:WB-1:tap-0", StartedAt: now.Add(-200 * time.Millisecond), EndedAt: now}, 0)
		c.noteVoiceIQ(ch, trunking.CallEnd{DeviceSerial: "wb:WB-1:tap-0", EndedAt: now}, 0)
	}
	if strings.Contains(logs.String(), noIQWarning) {
		t.Errorf("warned on calls too short to judge:\n%s", logs.String())
	}
	// The taps of one wideband SDR share its stream: three calls on three
	// taps are three calls on that SDR.
	for _, tap := range []string{"wb:WB-1:tap-0", "wb:WB-1:tap-1", "wb:WB-1:tap-2"} {
		c.noteVoiceIQ(ch, trunking.CallEnd{DeviceSerial: tap, StartedAt: now.Add(-3 * time.Second), EndedAt: now}, 0)
	}
	if !strings.Contains(logs.String(), noIQWarning) || !strings.Contains(logs.String(), "sdr=WB-1") {
		t.Errorf("no warning for three calls on three taps of one SDR:\n%s", logs.String())
	}
}
