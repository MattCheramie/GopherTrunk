package composer

import (
	"context"
	"encoding/hex"
	"math/rand"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// On-air FICH bytes from MMDVMHost's encoder (see ysf/airframe_test.go):
// a header, a V/D mode 2 communications frame, a terminator, and a V/D
// mode 1 communications frame.
const (
	ysfFICHHeader = "0037b4ad9d002d9f9071003fe1e3ac0025d16449000b81cc5f"
	ysfFICHVD2    = "3127cca4bacfbe90326f4b9d70efea4fd5207d0684c823065b"
	ysfFICHTerm   = "c397b4716241cd9ca0ea4c0fe395858a65d1e502c3cb8161af"
	ysfFICHVD1    = "3d0ff81103c5dc8c9b524857becc50418657352d83189b987b"
)

func ysfFrameDibits(t *testing.T, fichHex string, payload []uint8) []uint8 {
	t.Helper()
	b, err := hex.DecodeString(fichHex)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]uint8(nil), ysf.FSWPattern...)
	for _, x := range b {
		for s := 6; s >= 0; s -= 2 {
			out = append(out, (x>>uint(s))&3)
		}
	}
	return append(out, payload...)
}

// ysfAirPayload is a header or terminator payload as a radio sends one: coded,
// whitened callsign data, which looks random on the air. (These fixtures sent
// 360 zero dibits, a run of one symbol no radio sends; the receiver's symbol
// AGC, issue #1261, takes such a run for the signal's level.)
func ysfAirPayload(r *rand.Rand) []uint8 {
	p := make([]uint8, ysf.PayloadDibits)
	for i := range p {
		p[i] = uint8(r.Intn(4))
	}
	return p
}

// TestComposerYSFConventionalCallRecordsVD2Voice drives issue #1261's YSF
// scan-list path end to end: a modulated System Fusion transmission (header,
// V/D mode 2 voice frames, terminator) granted as a conventional "ysf" call
// must reach the recorder as the transmitted AMBE+2 payloads, in order.
// Before #1261 there was no YSF voice chain: the composer bypassed the call
// and recorded nothing.
func TestComposerYSFConventionalCallRecordsVD2Voice(t *testing.T) {
	const (
		sampleRate = 48_000.0
		deviation  = 1800.0
		vd2Frames  = 8
	)
	r := rand.New(rand.NewSource(3))
	// YSF is RRC-shaped (α 0.20) like DMR, so the fixtures use the generic
	// C4FM modulator, not ModulateP25C4FM's P25 pulse shape.
	lead := make([]uint8, 480) // carrier settling before the header
	for i := range lead {
		lead[i] = uint8(r.Intn(4))
	}
	dibits := append([]uint8(nil), lead...)
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHHeader, ysfAirPayload(r))...)
	var want [][]byte
	for f := 0; f < vd2Frames; f++ {
		var infos [5][]byte
		for j := range infos {
			infos[j] = make([]byte, ysf.VD2InfoBits)
			for k := range infos[j] {
				infos[j][k] = uint8(r.Intn(2))
			}
			want = append(want, framing.PackBitsMSB(infos[j]))
		}
		dibits = append(dibits, ysfFrameDibits(t, ysfFICHVD2, ysf.EncodeVD2Voice(infos))...)
	}
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHTerm, ysfAirPayload(r))...)
	dibits = append(dibits, lead...)
	iq := demod.ModulateC4FM(dibits, 10, 8, 0.20, sampleRate, deviation)

	src := newFakeSource()
	sink := &recordingSink{}
	bus := events.NewBus(64)
	c, err := New(Options{
		Bus:           bus,
		Devices:       &fakeDevices{src: map[string]IQSource{"CONV-1": src}},
		Sink:          sink,
		Engine:        &fakeEngine{},
		IQSampleRate:  uint32(sampleRate),
		PCMSampleRate: 8000,
		TouchInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()

	bus.Publish(events.Event{
		Kind: events.KindCallStart,
		Payload: trunking.CallStart{
			Grant: trunking.Grant{
				System: "scanner", Protocol: "ysf", Conventional: true,
				GroupID: 0x80000004, GroupLabel: "C4FM Rptr", FrequencyHz: 145_500_000,
			},
			DeviceSerial: "CONV-1",
			StartedAt:    time.Now().UTC(),
		},
	})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)

	// The receiver's clock and slicer settle during the lead and header,
	// so allow the first voice frame or two to be lost; the rest must
	// arrive exactly, in order.
	minFrames := (vd2Frames - 2) * 5
	waitFor(t, 8*time.Second, func() bool { return len(sink.rawFrames("CONV-1")) >= minFrames })
	got := sink.rawFrames("CONV-1")
	start := -1
	for i, w := range want {
		if string(w) == string(got[0]) {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("first recorded frame matches no transmitted AMBE+2 payload (got %d frames)", len(got))
	}
	for i := range got {
		if start+i >= len(want) {
			t.Fatalf("recorded %d frames past the end of the transmission", len(got)-i)
		}
		if string(got[i]) != string(want[start+i]) {
			t.Fatalf("frame %d differs from transmitted frame %d", i, start+i)
		}
	}
}

// More on-air FICH bytes from MMDVMHost's encoder (CYSFFICH::encode, compiled
// outside the repo): Voice Full Rate communications frames (data type 3), the
// first with frame number 0 of a frame total of 1, which marks the sub header
// frame, and a Data FR frame (data type 1).
const (
	ysfFICHVFRSub = "30fad9cafcc39cbdffc941c0725a794cd31e08668adfd4918b" // FN 0, FT 1
	ysfFICHVFR    = "3126051c32cfbc2d6c844b933121514fd2af922b84cd86f51c" // FN 3, FT 7
	ysfFICHDataFR = "30f3051d16c3929d6e7741f0c12c324cc3bf97ea8ac1f6f0fb"
)

// ysfChainFrames runs one modulated System Fusion transmission through the
// composer as a conventional "ysf" call and returns the raw frames the
// recorder was handed, once at least minFrames have arrived (or after wait
// when minFrames is 0).
func ysfChainFrames(t *testing.T, dibits []uint8, minFrames int, wait time.Duration) [][]byte {
	t.Helper()
	const sampleRate = 48_000.0
	// YSF is RRC-shaped (α 0.20) like DMR: the generic C4FM modulator.
	iq := demod.ModulateC4FM(dibits, 10, 8, 0.20, sampleRate, 1800)
	src := newFakeSource()
	sink := &recordingSink{}
	bus := events.NewBus(64)
	c, err := New(Options{
		Bus: bus, Devices: &fakeDevices{src: map[string]IQSource{"CONV-1": src}},
		Sink: sink, Engine: &fakeEngine{}, IQSampleRate: uint32(sampleRate),
		PCMSampleRate: 8000, TouchInterval: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	defer c.Close()
	defer bus.Close()
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant:        trunking.Grant{System: "scanner", Protocol: "ysf", Conventional: true, GroupID: 0x80000004},
		DeviceSerial: "CONV-1", StartedAt: time.Now().UTC(),
	}})
	waitFor(t, 2*time.Second, func() bool { return len(c.ActiveChains()) == 1 })
	src.SendIQ(iq)
	if minFrames > 0 {
		waitFor(t, wait, func() bool { return len(sink.rawFrames("CONV-1")) >= minFrames })
	} else {
		time.Sleep(wait)
	}
	return sink.rawFrames("CONV-1")
}

// ysfLead is the random symbols ahead of and behind a synthetic transmission
// (carrier settling, and the filters' tail).
func ysfLead(r *rand.Rand) []uint8 {
	lead := make([]uint8, 480)
	for i := range lead {
		lead[i] = uint8(r.Intn(4))
	}
	return lead
}

// requireInOrder checks that the recorded frames are a run of the
// transmitted ones, in order, starting anywhere (the receiver's clock and
// slicer settle during the lead and header, so the first frame or two may be
// lost).
func requireInOrder(t *testing.T, got, want [][]byte) {
	t.Helper()
	if len(got) == 0 {
		t.Fatal("no frames recorded")
	}
	start := -1
	for i, w := range want {
		if string(w) == string(got[0]) {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("first recorded frame matches no transmitted frame (got %d frames, first %x)", len(got), got[0])
	}
	for i := range got {
		if start+i >= len(want) {
			t.Fatalf("recorded %d frames past the end of the transmission", len(got)-i)
		}
		if string(got[i]) != string(want[start+i]) {
			t.Fatalf("recorded frame %d differs from transmitted frame %d", i, start+i)
		}
	}
}

// TestComposerYSFCallRecordsVD1Voice: a V/D mode 1 transmission (header,
// voice frames, terminator) reaches the recorder as the transmitted AMBE+2
// payloads, in order. Until issue #1261's follow-up a V/D mode 1 call was
// recognised from its FICH and recorded nothing.
func TestComposerYSFCallRecordsVD1Voice(t *testing.T) {
	const voiceFrames = 8
	r := rand.New(rand.NewSource(5))
	dibits := ysfLead(r)
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHHeader, ysfAirPayload(r))...)
	var want [][]byte
	for f := 0; f < voiceFrames; f++ {
		var infos [5][]byte
		for j := range infos {
			infos[j] = make([]byte, ysf.VD2InfoBits)
			for k := range infos[j] {
				infos[j][k] = uint8(r.Intn(2))
			}
			want = append(want, framing.PackBitsMSB(infos[j]))
		}
		payload, err := ysf.EncodeVD1Voice(infos)
		if err != nil {
			t.Fatal(err)
		}
		dibits = append(dibits, ysfFrameDibits(t, ysfFICHVD1, payload)...)
	}
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHTerm, ysfAirPayload(r))...)
	dibits = append(dibits, ysfLead(r)...)

	got := ysfChainFrames(t, dibits, (voiceFrames-2)*5, 8*time.Second)
	for i, f := range got {
		if len(f) != 7 {
			t.Fatalf("frame %d is %d bytes, want the 7 of an AMBE+2 frame", i, len(f))
		}
	}
	requireInOrder(t, got, want)
}

// TestComposerYSFCallRecordsVoiceFR: a Voice Full Rate transmission (header,
// the sub header frame with its two voice frames, ordinary frames with five,
// terminator) reaches the recorder as the transmitted 11-byte IMBE frames,
// in order: the sub header's two are not read as five, and no frame is
// skipped between it and the frames after.
func TestComposerYSFCallRecordsVoiceFR(t *testing.T) {
	const voiceFrames = 8
	r := rand.New(rand.NewSource(13))
	imbeFrame := func() []byte {
		f := make([]byte, 11)
		r.Read(f)
		return f
	}
	dibits := ysfLead(r)
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHHeader, ysfAirPayload(r))...)
	var want [][]byte
	var sub [5][]byte
	for j := range sub {
		sub[j] = imbeFrame()
	}
	want = append(want, sub[3], sub[4])
	payload, err := ysf.EncodeVFRVoice(sub, true)
	if err != nil {
		t.Fatal(err)
	}
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHVFRSub, payload)...)
	for f := 0; f < voiceFrames; f++ {
		var frames [5][]byte
		for j := range frames {
			frames[j] = imbeFrame()
			want = append(want, frames[j])
		}
		payload, err := ysf.EncodeVFRVoice(frames, false)
		if err != nil {
			t.Fatal(err)
		}
		dibits = append(dibits, ysfFrameDibits(t, ysfFICHVFR, payload)...)
	}
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHTerm, ysfAirPayload(r))...)
	dibits = append(dibits, ysfLead(r)...)

	// All of it: the header settles the receiver, so the sub header frame
	// and every frame after it decode.
	got := ysfChainFrames(t, dibits, len(want), 8*time.Second)
	for i, f := range got {
		if len(f) != 11 {
			t.Fatalf("frame %d is %d bytes, want the 11 of an IMBE frame", i, len(f))
		}
	}
	if len(got) != len(want) {
		t.Fatalf("recorded %d frames, transmitted %d", len(got), len(want))
	}
	requireInOrder(t, got, want)
}

// A Data FR transmission carries no voice: nothing is recorded from it,
// whatever its payload reads as.
func TestComposerYSFRecordsNothingFromDataFR(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	dibits := ysfLead(r)
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHHeader, ysfAirPayload(r))...)
	for f := 0; f < 6; f++ {
		dibits = append(dibits, ysfFrameDibits(t, ysfFICHDataFR, ysfAirPayload(r))...)
	}
	dibits = append(dibits, ysfFrameDibits(t, ysfFICHTerm, ysfAirPayload(r))...)
	dibits = append(dibits, ysfLead(r)...)
	if got := ysfChainFrames(t, dibits, 0, 1500*time.Millisecond); len(got) != 0 {
		t.Errorf("recorded %d frames from a Data FR transmission, want 0", len(got))
	}
}
