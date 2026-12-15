package conventional

import (
	"context"
	"testing"
	"time"
)

// TestConvScannerUsesExplicitTalkgroupID pins the #1105 talkgroup_id override:
// a channel with TalkgroupID set surfaces its synthetic calls under that fixed
// ID instead of the positional 0x80000000|index default — so the ID survives
// scan-list reordering and any talkgroup_file roster rows stay valid. Fails
// against the pre-override scanner, which always emitted 0x80000001 for the
// second channel.
func TestConvScannerUsesExplicitTalkgroupID(t *testing.T) {
	tuner := &fakeTuner{}
	iq := &fakeIQ{
		tuner: tuner,
		chunks: map[uint32][][]complex64{
			200_000_000: {
				loudChunk(256), loudChunk(256), loudChunk(256),
			},
		},
	}
	eng := &fakeEngine{}
	s, err := New(Options{
		Tuner: tuner, IQ: iq, Engine: eng, Recorder: fakeRecorder{},
		DeviceSerial: "CONV-1",
		SystemName:   "test",
		Channels: []Channel{
			{Label: "A", FrequencyHz: 100_000_000, SquelchDbFS: -10},
			{Label: "B", FrequencyHz: 200_000_000, SquelchDbFS: -10,
				Hangtime: 50 * time.Millisecond, TalkgroupID: 2_147_500_000},
		},
		MinDwellPerChannel: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.Run(ctx)

	if eng.startCount() == 0 {
		t.Fatal("squelch never fired (no HandleSyntheticCall)")
	}
	if eng.starts[0].GroupID != 2_147_500_000 {
		t.Errorf("group id = %d, want the explicit talkgroup_id 2147500000 (positional default would be %#x)",
			eng.starts[0].GroupID, uint32(0x80000001))
	}
	if eng.starts[0].GroupLabel != "B" {
		t.Errorf("group label = %q, want B", eng.starts[0].GroupLabel)
	}
	// The status names the channel by the ID its call really carried (#1479).
	if got := s.Snapshot().Channels[1].TalkgroupID; got != eng.starts[0].GroupID {
		t.Errorf("status talkgroup_id = %d, but the channel's call carried %d", got, eng.starts[0].GroupID)
	}
}

// TestConvScannerSnapshotExposesTalkgroupID pins the status contract: the
// snapshot carries the resolved synthetic ID (explicit or positional, with
// the multi-SDR offset) so API/UI clients do not have to guess it from the
// concatenated channel index.
func TestConvScannerSnapshotExposesTalkgroupID(t *testing.T) {
	tuner := &fakeTuner{}
	s, err := New(Options{
		Tuner: tuner, IQ: &fakeIQ{tuner: tuner}, Engine: &fakeEngine{}, Recorder: fakeRecorder{},
		DeviceSerial: "CONV-1",
		SystemName:   "test",
		Channels: []Channel{
			{Label: "A", FrequencyHz: 100_000_000},
			{Label: "B", FrequencyHz: 200_000_000, TalkgroupID: 2_147_500_000},
		},
		PositionalIDOffset: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := s.Snapshot()
	if len(snap.Channels) != 2 {
		t.Fatalf("snapshot channels = %d, want 2", len(snap.Channels))
	}
	if got, want := snap.Channels[0].TalkgroupID, uint32(0x80000005); got != want {
		t.Errorf("positional channel talkgroup_id = %#x, want %#x", got, want)
	}
	if got, want := snap.Channels[1].TalkgroupID, uint32(2_147_500_000); got != want {
		t.Errorf("explicit channel talkgroup_id = %d, want %d", got, want)
	}
}

// TestConvScannerPositionalIDOffset pins the multi-SDR half of the positional
// default (issue #1260): a second scanner's channels index from 0 too, so
// without the offset its channel 1 would surface as 0x80000001 — the same
// synthetic talkgroup as the first scanner's channel 1 — and the engine would
// fold two different channels' calls into one.
func TestConvScannerPositionalIDOffset(t *testing.T) {
	tuner := &fakeTuner{}
	iq := &fakeIQ{
		tuner: tuner,
		chunks: map[uint32][][]complex64{
			200_000_000: {
				loudChunk(256), loudChunk(256), loudChunk(256),
			},
		},
	}
	eng := &fakeEngine{}
	s, err := New(Options{
		Tuner: tuner, IQ: iq, Engine: eng, Recorder: fakeRecorder{},
		DeviceSerial: "CONV-2",
		SystemName:   "test",
		Channels: []Channel{
			{Label: "A", FrequencyHz: 100_000_000, SquelchDbFS: -10},
			{Label: "B", FrequencyHz: 200_000_000, SquelchDbFS: -10, Hangtime: 50 * time.Millisecond},
		},
		MinDwellPerChannel: 30 * time.Millisecond,
		PositionalIDOffset: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.Run(ctx)

	if eng.startCount() == 0 {
		t.Fatal("squelch never fired (no HandleSyntheticCall)")
	}
	if want := uint32(0x80000000 | 6); eng.starts[0].GroupID != want {
		t.Errorf("group id = %#x, want %#x (offset 5 + index 1)", eng.starts[0].GroupID, want)
	}
	// The status names the channel by the ID its call really carried (#1479).
	if got := s.Snapshot().Channels[1].TalkgroupID; got != eng.starts[0].GroupID {
		t.Errorf("status talkgroup_id = %#x, but the channel's call carried %#x", got, eng.starts[0].GroupID)
	}
}

// TestConvScannerSnapshotTalkgroupIDOfManualTuneChannel covers the one kind of
// channel that has no explicit ID in production: a manual-tune channel, added
// after the configured ones. Its status ID is positional and counts on from
// PositionalIDOffset, which the daemon sets so that it lands past the whole
// scan list.
func TestConvScannerSnapshotTalkgroupIDOfManualTuneChannel(t *testing.T) {
	tuner := &fakeTuner{}
	s, err := New(Options{
		Tuner: tuner, IQ: &fakeIQ{tuner: tuner}, Engine: &fakeEngine{}, Recorder: fakeRecorder{},
		DeviceSerial: "CONV-1",
		SystemName:   "test",
		Channels: []Channel{
			{Label: "A", FrequencyHz: 100_000_000, TalkgroupID: 0x80000000},
			{Label: "B", FrequencyHz: 200_000_000, TalkgroupID: 0x80000002},
		},
		// Two of a three-channel scan list are on this SDR, as the daemon
		// would set it: the list's length less this scanner's share.
		PositionalIDOffset: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	idx := s.AddTemporaryChannel(Channel{Label: "VFO", FrequencyHz: 300_000_000})
	snap := s.Snapshot()
	if idx < 0 || idx >= len(snap.Channels) {
		t.Fatalf("temporary channel index = %d with %d channels in the status", idx, len(snap.Channels))
	}
	// 0x80000000 | (offset 1 + index 2) = the first ID past a list of three.
	if got, want := snap.Channels[idx].TalkgroupID, uint32(0x80000003); got != want {
		t.Errorf("manual-tune channel talkgroup_id = %#x, want %#x", got, want)
	}
	for i, ch := range snap.Channels[:idx] {
		if ch.TalkgroupID == snap.Channels[idx].TalkgroupID {
			t.Errorf("manual-tune channel shares talkgroup_id %#x with configured channel %d", ch.TalkgroupID, i)
		}
	}
}
