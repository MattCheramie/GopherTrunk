package voice

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// closeCountingVocoder counts Close calls. The software decoders' Close is
// a no-op; a hardware backend (DVSI) holds a device until it is called.
type closeCountingVocoder struct{ closes *atomic.Int32 }

func (closeCountingVocoder) Name() string                   { return "close-counting-voc" }
func (closeCountingVocoder) FrameSize() int                 { return 11 }
func (closeCountingVocoder) Decode([]byte) ([]int16, error) { return make([]int16, 160), nil }
func (closeCountingVocoder) Reset()                         {}
func (v closeCountingVocoder) Close() error                 { v.closes.Add(1); return nil }

// TestRecorderSkipEncryptedClosesVocoderOfUnwrittenSession covers a call
// whose encryption sync arrives before any audio was written (issue #1475,
// the reporter's second finding). The session holds the vocoder made for
// it at call start and has no file yet. skip_encrypted dropped that
// session without closing the vocoder; the ordinary call end closes it in
// the same state. The second case is the guard: a session with a file open
// was already closed once, and still is.
func TestRecorderSkipEncryptedClosesVocoderOfUnwrittenSession(t *testing.T) {
	for _, tc := range []struct {
		name      string
		writeSome bool
	}{
		{"sync before any audio", false},
		{"sync after audio was written", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var closes atomic.Int32
			DefaultRegistry.Register("close-counting-voc", func() (Vocoder, error) {
				return closeCountingVocoder{closes: &closes}, nil
			})
			bus := events.NewBus(8)
			defer bus.Close()
			dir := t.TempDir()
			r, err := NewRecorder(RecorderOptions{
				Bus: bus, OutDir: dir, SampleRate: 8000, SkipEncrypted: true,
				VocoderForProtocol: map[string]string{"p25-fake": "close-counting-voc"},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go r.Run(ctx)

			bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
				Grant:        trunking.Grant{System: "S", Protocol: "p25-fake", GroupID: 702},
				Talkgroup:    &trunking.TalkGroup{ID: 702, AlphaTag: "OPS", Record: true},
				DeviceSerial: "VOICE-1",
				StartedAt:    time.Now(),
			}})
			waitSession(t, r, "VOICE-1", true)
			if tc.writeSome {
				if err := r.WritePCM("VOICE-1", make([]int16, 800)); err != nil {
					t.Fatal(err)
				}
			}

			bus.Publish(events.Event{Kind: events.KindCallEncryption, Payload: trunking.CallEncryption{
				DeviceSerial: "VOICE-1", AlgorithmID: 0x84, KeyID: 0x6D, At: time.Now(),
			}})
			waitSession(t, r, "VOICE-1", false)

			if got := closes.Load(); got != 1 {
				t.Errorf("vocoder closed %d times after the encrypted abort, want 1", got)
			}
			assertNoWav(t, dir)
		})
	}
}
