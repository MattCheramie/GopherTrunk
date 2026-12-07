package voice

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// encTransitionRig is a recorder with the loud fake vocoder, per-over
// segment rolls driven by hand, and a CallComplete collector.
type encTransitionRig struct {
	t     *testing.T
	r     *Recorder
	bus   *events.Bus
	dir   string
	watch *events.Subscription
	cs    trunking.CallStart
	ccs   []trunking.CallComplete
}

func newEncTransitionRig(t *testing.T, mute, skip bool, grantEncrypted bool) *encTransitionRig {
	t.Helper()
	DefaultRegistry.Register("loud-fake-voc", func() (Vocoder, error) { return loudFakeVocoder{}, nil })
	bus := events.NewBus(64)
	dir := t.TempDir()
	r, err := NewRecorder(RecorderOptions{
		Bus:                bus,
		OutDir:             dir,
		SampleRate:         8000,
		MuteEncrypted:      mute,
		SkipEncrypted:      skip,
		KeyConfigured:      func(string, uint8, uint16, uint32) bool { return false },
		VocoderForProtocol: map[string]string{"p25-fake": "loud-fake-voc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rig := &encTransitionRig{t: t, r: r, bus: bus, dir: dir, watch: bus.Subscribe()}
	ctx, cancel := context.WithCancel(context.Background())
	go r.Run(ctx)
	t.Cleanup(func() {
		cancel()
		r.Close()
		rig.watch.Close()
		bus.Close()
	})
	rig.cs = trunking.CallStart{
		Grant:        trunking.Grant{System: "S", Protocol: "p25-fake", GroupID: 7, Encrypted: grantEncrypted, CallID: 11},
		Talkgroup:    &trunking.TalkGroup{ID: 7, AlphaTag: "PD", Record: true},
		DeviceSerial: "VOICE-1",
		StartedAt:    time.Date(2026, 12, 6, 17, 25, 2, 0, time.UTC),
	}
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: rig.cs})
	rig.sync()
	return rig
}

// sync waits until the recorder's Run loop has handled every event
// published so far: it publishes a marker CallEncryption for an unknown
// serial and waits to see it come back on the watch subscription, which
// shares the bus's FIFO order with the recorder's.
func (g *encTransitionRig) sync() {
	g.t.Helper()
	// The recorder's subscription and the watch subscription are both
	// fed in publish order; the recorder handles each event before the
	// next publish's fan-out only loosely, so poll a little after the
	// marker arrives.
	marker := events.Event{Kind: events.KindCallEncryption, Payload: trunking.CallEncryption{DeviceSerial: "SYNC-MARKER", AlgorithmID: 0x80}}
	g.bus.Publish(marker)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-g.watch.C:
			if cc, ok := ev.Payload.(trunking.CallComplete); ok && ev.Kind == events.KindCallComplete {
				g.ccs = append(g.ccs, cc)
			}
			if ce, ok := ev.Payload.(trunking.CallEncryption); ok && ce.DeviceSerial == "SYNC-MARKER" {
				time.Sleep(30 * time.Millisecond)
				return
			}
		case <-deadline:
			g.t.Fatal("sync marker never arrived")
		}
	}
}

func (g *encTransitionRig) frames(n int) {
	g.t.Helper()
	frame := make([]byte, 11)
	for i := 0; i < n; i++ {
		if err := g.r.WriteRawFrameForCall("VOICE-1", 11, frame, 0); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *encTransitionRig) encryption(alg uint8) {
	g.bus.Publish(events.Event{Kind: events.KindCallEncryption, Payload: trunking.CallEncryption{DeviceSerial: "VOICE-1", AlgorithmID: alg, KeyID: 3}})
	g.sync()
}

func (g *encTransitionRig) segment() {
	g.bus.Publish(events.Event{Kind: events.KindCallSegment, Payload: trunking.CallSegment{DeviceSerial: "VOICE-1", At: time.Now()}})
	g.sync()
}

func (g *encTransitionRig) end() {
	g.bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: g.cs.Grant, Talkgroup: g.cs.Talkgroup, DeviceSerial: "VOICE-1",
		StartedAt: g.cs.StartedAt, EndedAt: g.cs.StartedAt.Add(5 * time.Second), Reason: trunking.EndReasonNormal,
	}})
	waitSession(g.t, g.r, "VOICE-1", false)
	g.sync()
	// The final CallComplete is published after the session is removed, so
	// it can trail the sync marker; give it a moment.
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case ev := <-g.watch.C:
			if cc, ok := ev.Payload.(trunking.CallComplete); ok && ev.Kind == events.KindCallComplete {
				g.ccs = append(g.ccs, cc)
			}
		case <-deadline:
			return
		}
	}
}

// recordings returns each finished file's loud-sample count and its
// CallComplete encrypted flag, in segment order.
func (g *encTransitionRig) recordings() (loud []int, encrypted []bool) {
	g.t.Helper()
	sort.Slice(g.ccs, func(i, j int) bool { return g.ccs[i].Segment < g.ccs[j].Segment })
	for _, cc := range g.ccs {
		if _, err := os.Stat(cc.AudioPath); err != nil {
			g.t.Fatalf("CallComplete names %s, which is not on disk: %v", filepath.Base(cc.AudioPath), err)
		}
		loud = append(loud, countLoud(readWAVSamples(g.t, cc.AudioPath)))
		encrypted = append(encrypted, cc.Grant.Encrypted)
	}
	return loud, encrypted
}

const loudPerFrame = 160

// isRecording reports whether serial has a session that is writing audio
// (one skip_encrypted has set to drop does not count).
func isRecording(r *Recorder, serial string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[serial]
	return ok && !s.dropping
}

// waitNotRecording waits until serial has no session writing audio.
func waitNotRecording(t *testing.T, r *Recorder, serial string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !isRecording(r, serial) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q to stop recording", serial)
}

// TestRecorderMuteEncryptedIsPerTransmission: with mute_encrypted on and no
// key, an encrypted over's file is muted and the clear over that follows in
// the same call is not. Each file's CallComplete carries its own over's
// state. The recorder used to keep the call encrypted for good and mute the
// clear over too.
func TestRecorderMuteEncryptedIsPerTransmission(t *testing.T) {
	g := newEncTransitionRig(t, true, false, false)
	g.frames(1)
	g.encryption(0xAA)
	g.frames(3)
	g.segment()
	g.encryption(0x80)
	g.frames(4)
	g.end()

	loud, enc := g.recordings()
	if len(loud) != 2 {
		t.Fatalf("got %d recordings, want 2 (one per over)", len(loud))
	}
	if loud[0]/loudPerFrame != 1 {
		t.Errorf("encrypted over: %d loud samples, want %d (only the frame before the ES)", loud[0], loudPerFrame)
	}
	if loud[1]/loudPerFrame != 4 {
		t.Errorf("clear over: %d loud samples, want %d — the clear over was muted", loud[1], 4*loudPerFrame)
	}
	if !enc[0] || enc[1] {
		t.Errorf("CallComplete encrypted = %v, want [true false]", enc)
	}
}

// TestRecorderSkipEncryptedKeepsLaterClearOver: with skip_encrypted on and
// no key, the encrypted over's file is dropped and the clear over after it
// is recorded. The recorder used to drop the whole session, so nothing
// after the first encrypted over was ever written.
func TestRecorderSkipEncryptedKeepsLaterClearOver(t *testing.T) {
	g := newEncTransitionRig(t, false, true, false)
	g.encryption(0xAA)
	g.frames(3)
	g.segment()
	g.encryption(0x80)
	g.frames(4)
	g.end()

	loud, enc := g.recordings()
	if len(loud) != 1 || loud[0]/loudPerFrame != 4 || enc[0] {
		t.Fatalf("recordings loud=%v encrypted=%v, want one clear file with %d loud samples", loud, enc, 4*loudPerFrame)
	}
	if got := wavFiles(t, g.dir); len(got) != 1 {
		t.Fatalf("%d WAV files on disk, want 1 (the encrypted over's file must be gone)", len(got))
	}
}

// TestRecorderSkipEncryptedGrantRecordsClearOver: a call whose grant says
// encrypted opens no file, but a clear over later in the same call is
// recorded. The recorder used to refuse the session at the start, so the
// clear over had nowhere to go.
func TestRecorderSkipEncryptedGrantRecordsClearOver(t *testing.T) {
	g := newEncTransitionRig(t, false, true, true)
	g.frames(3)
	if got := wavFiles(t, g.dir); len(got) != 0 {
		t.Fatalf("%d WAV files while the call is encrypted, want 0", len(got))
	}
	g.segment()
	g.encryption(0x80)
	g.frames(2)
	g.end()

	loud, enc := g.recordings()
	if len(loud) != 1 || loud[0]/loudPerFrame != 2 || enc[0] {
		t.Fatalf("recordings loud=%v encrypted=%v, want one clear file with %d loud samples", loud, enc, 2*loudPerFrame)
	}
}

// TestRecorderSkipEncryptedNeverDeletesClearAudio: a file that already
// holds audio known to be clear (a clear update arrived, as the call's first
// Encryption Sync is always published) when the call turns encrypted — a
// missed terminator, or conversation grouping — is kept; the encrypted part
// is not written to it.
func TestRecorderSkipEncryptedNeverDeletesClearAudio(t *testing.T) {
	g := newEncTransitionRig(t, false, true, false)
	g.encryption(0x80)
	g.frames(2)
	g.encryption(0xAA)
	g.frames(3)
	g.end()

	loud, enc := g.recordings()
	if len(loud) != 1 || loud[0]/loudPerFrame != 2 {
		t.Fatalf("recordings loud=%v, want one file with the %d clear samples", loud, 2*loudPerFrame)
	}
	if !enc[0] {
		t.Errorf("CallComplete encrypted = false for a file whose over turned encrypted")
	}
}
