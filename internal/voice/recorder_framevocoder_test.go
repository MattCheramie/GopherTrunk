package voice

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// sizeVocoder is a stand-in decoder that records the size of every frame it
// is handed, and whether it was closed. (The voice package cannot import the
// real decoders; the test with those is imbe.TestRecorderDecodesYSFVoiceFR.)
type sizeVocoder struct {
	log    *sizeLog
	name   string
	closed bool
}

type sizeLog struct {
	mu     sync.Mutex
	frames []string // "<vocoder>:<bytes>"
	closed []string
}

func (v *sizeVocoder) Name() string   { return v.name }
func (v *sizeVocoder) FrameSize() int { return 0 }
func (v *sizeVocoder) Reset()         {}
func (v *sizeVocoder) Decode(frame []byte) ([]int16, error) {
	v.log.mu.Lock()
	defer v.log.mu.Unlock()
	v.log.frames = append(v.log.frames, v.name+":"+itoa(len(frame)))
	return make([]int16, 160), nil
}
func (v *sizeVocoder) Close() error {
	v.log.mu.Lock()
	defer v.log.mu.Unlock()
	if !v.closed {
		v.closed = true
		v.log.closed = append(v.log.closed, v.name)
	}
	return nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// TestFrameVocoder: which sessions follow the frame size, and which are
// left with the vocoder they have.
func TestFrameVocoder(t *testing.T) {
	for _, tc := range []struct {
		protocol, current string
		bytes             int
		want              string
	}{
		{"ysf", "ambe2-dmr", 7, ""},      // the vocoder it has
		{"ysf", "ambe2-dmr", 11, "imbe"}, // a Voice Full Rate frame
		{"ysf", "imbe", 7, "ambe2-dmr"},  // and back, for a later over in a V/D mode
		{"ysf", "imbe", 11, ""},
		{"ysf", "ambe2-dmr", 9, ""}, // no vocoder for that size
		{"ysf", "null", 11, ""},     // the operator mapped ysf elsewhere
		{"ysf", "", 11, ""},         // or to nothing
		{"p25", "imbe", 7, ""},      // other protocols have one vocoder
		{"dmr-tier2", "ambe2-dmr", 11, ""},
	} {
		if got := frameVocoder(tc.protocol, tc.current, tc.bytes); got != tc.want {
			t.Errorf("frameVocoder(%q, %q, %d) = %q, want %q", tc.protocol, tc.current, tc.bytes, got, tc.want)
		}
	}
}

// TestRecorderPicksYSFVocoderFromFrameSize: a System Fusion call starts with
// the AMBE+2 decoder, as its V/D modes need; the first 11-byte frame (Voice
// Full Rate, IMBE) moves the session to the IMBE decoder before that frame
// is decoded, and the old decoder is closed. Without this an IMBE frame went
// to the AMBE+2 decoder, which rejects its size, and a Voice Full Rate call
// recorded nothing.
func TestRecorderPicksYSFVocoderFromFrameSize(t *testing.T) {
	log := &sizeLog{}
	for _, name := range []string{"ambe2-dmr", "imbe"} {
		name := name
		DefaultRegistry.Register(name, func() (Vocoder, error) { return &sizeVocoder{log: log, name: name}, nil })
	}
	t.Cleanup(func() {
		DefaultRegistry.mu.Lock()
		delete(DefaultRegistry.v, "ambe2-dmr")
		delete(DefaultRegistry.v, "imbe")
		DefaultRegistry.mu.Unlock()
	})

	bus := events.NewBus(8)
	r, err := NewRecorder(RecorderOptions{Bus: bus, OutDir: t.TempDir(), SampleRate: 8000})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer bus.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)

	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant:        trunking.Grant{System: "scanner", Protocol: "ysf", GroupID: 4},
		DeviceSerial: "CONV-1",
		StartedAt:    time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
	}})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !r.HasSession("CONV-1") {
		time.Sleep(5 * time.Millisecond)
	}
	if !r.HasSession("CONV-1") {
		t.Fatal("session never opened")
	}
	vocoderName := func() string {
		r.mu.Lock()
		s := r.sessions["CONV-1"]
		r.mu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.vocoderName
	}
	if got := vocoderName(); got != "ambe2-dmr" {
		t.Fatalf("a ysf call starts with vocoder %q, want ambe2-dmr", got)
	}

	write := func(n int) {
		t.Helper()
		if err := r.WriteRawFrame("CONV-1", make([]byte, n)); err != nil {
			t.Fatal(err)
		}
	}
	write(7)
	write(7)
	if got := vocoderName(); got != "ambe2-dmr" {
		t.Errorf("after AMBE+2 frames the vocoder is %q", got)
	}
	write(11)
	write(11)
	if got := vocoderName(); got != "imbe" {
		t.Errorf("after an IMBE frame the vocoder is %q, want imbe", got)
	}
	write(7) // a later over in a V/D mode
	if got := vocoderName(); got != "ambe2-dmr" {
		t.Errorf("after an AMBE+2 frame again the vocoder is %q", got)
	}

	log.mu.Lock()
	defer log.mu.Unlock()
	want := []string{"ambe2-dmr:7", "ambe2-dmr:7", "imbe:11", "imbe:11", "ambe2-dmr:7"}
	if len(log.frames) != len(want) {
		t.Fatalf("decoded %v, want %v", log.frames, want)
	}
	for i := range want {
		if log.frames[i] != want[i] {
			t.Fatalf("decoded %v, want %v", log.frames, want)
		}
	}
	if len(log.closed) != 2 || log.closed[0] != "ambe2-dmr" || log.closed[1] != "imbe" {
		t.Errorf("closed vocoders %v, want the replaced ones: [ambe2-dmr imbe]", log.closed)
	}
}

// TestRecorderLeavesAnOperatorMappedYSFVocoderAlone: with "ysf" mapped to
// another decoder in the recorder's options, no frame size moves it.
func TestRecorderLeavesAnOperatorMappedYSFVocoderAlone(t *testing.T) {
	bus := events.NewBus(8)
	r, err := NewRecorder(RecorderOptions{
		Bus: bus, OutDir: t.TempDir(), SampleRate: 8000,
		VocoderForProtocol: map[string]string{"ysf": "null"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer bus.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant:        trunking.Grant{System: "scanner", Protocol: "ysf", GroupID: 4},
		DeviceSerial: "CONV-1",
		StartedAt:    time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
	}})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !r.HasSession("CONV-1") {
		time.Sleep(5 * time.Millisecond)
	}
	if !r.HasSession("CONV-1") {
		t.Fatal("session never opened")
	}
	if err := r.WriteRawFrame("CONV-1", make([]byte, 11)); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	s := r.sessions["CONV-1"]
	r.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vocoderName != "null" {
		t.Errorf("vocoder is %q, want the mapped \"null\"", s.vocoderName)
	}
}
