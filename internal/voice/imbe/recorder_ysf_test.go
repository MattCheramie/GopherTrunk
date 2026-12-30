package imbe

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"github.com/MattCheramie/GopherTrunk/internal/voice"
	_ "github.com/MattCheramie/GopherTrunk/internal/voice/ambe2" // registers "ambe2-dmr", a ysf call's first vocoder
)

// TestRecorderDecodesYSFVoiceFR: a System Fusion call opens with the AMBE+2
// decoder its V/D modes use. A Voice Full Rate transmission hands the
// recorder 11-byte IMBE frames instead; the recorder must decode those with
// the IMBE vocoder (issue #1261). With the session left on AMBE+2, whose
// frames are 7 bytes, every frame is rejected and the recording is empty.
func TestRecorderDecodesYSFVoiceFR(t *testing.T) {
	bus := events.NewBus(8)
	dir := t.TempDir()
	rec, err := voice.NewRecorder(voice.RecorderOptions{Bus: bus, OutDir: dir, SampleRate: 8000})
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	defer bus.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rec.Run(ctx)

	cs := trunking.CallStart{
		Grant:        trunking.Grant{System: "S", Protocol: "ysf", GroupID: 100, SourceID: 200},
		DeviceSerial: "VOICE-1",
		StartedAt:    time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
	}
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: cs})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !rec.HasSession("VOICE-1") {
		time.Sleep(5 * time.Millisecond)
	}
	if !rec.HasSession("VOICE-1") {
		t.Fatal("session never opened")
	}

	// A voiced frame, repeated for a stable pitch, releases the recorder's
	// start-up squelch (see TestRecorderDecodesP25IntoWav).
	voiceFrame := packInfo(speechBits(48))
	const n = 8
	for i := 0; i < n; i++ {
		if err := rec.WriteRawFrame("VOICE-1", voiceFrame); err != nil {
			t.Fatalf("WriteRawFrame: %v", err)
		}
	}
	bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: cs.Grant, DeviceSerial: "VOICE-1",
		StartedAt: cs.StartedAt, EndedAt: cs.StartedAt.Add(time.Second),
		Reason: trunking.EndReasonNormal,
	}})
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) && rec.HasSession("VOICE-1") {
		time.Sleep(5 * time.Millisecond)
	}

	wavBytes, err := os.ReadFile(filepath.Join(dir, "S", "100", "20261230_120000_100.wav"))
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	dataSize := binary.LittleEndian.Uint32(wavBytes[40:44])
	if want := uint32(n * 160 * 2); dataSize < want {
		t.Fatalf("WAV holds %d bytes of audio, want at least the %d of %d decoded frames", dataSize, want, n)
	}
	var peak int
	for i := 44; i+1 < len(wavBytes); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(wavBytes[i : i+2])))
		if v < 0 {
			v = -v
		}
		if v > peak {
			peak = v
		}
	}
	if peak < 500 {
		t.Errorf("recording peaks at %d of 32767: the IMBE frames were not decoded as speech", peak)
	}
}
