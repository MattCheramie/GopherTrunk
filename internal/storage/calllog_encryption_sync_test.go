package storage

import (
	"context"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

type callLogTestTuner struct{}

func (callLogTestTuner) SetCenterFreq(uint32) error { return nil }

// TestCallLogMarksCallEndedByEncryptionSyncEncrypted runs the real engine
// and the call log on one bus (issue #1475). The grant looks clear, the
// voice chain then publishes the traffic channel's encryption sync, and
// encrypted_calls mode ignore ends the call. The row must not read
// end_reason=encrypted with encrypted=0.
func TestCallLogMarksCallEndedByEncryptionSyncEncrypted(t *testing.T) {
	db := openTestDB(t)
	bus := events.NewBus(64)
	defer bus.Close()
	cl, err := NewCallLog(db, bus, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()

	const dev = "VOICE-1"
	eng, err := trunking.NewEngine(trunking.EngineOptions{
		Bus:            bus,
		VoicePool:      trunking.NewVoicePool([]*trunking.VoiceDevice{{Tuner: callLogTestTuner{}, Serial: dev}}),
		Talkgroups:     trunking.NewTalkgroupDB(),
		CallTimeout:    time.Hour,
		EncryptedModes: map[string]trunking.EncryptedMode{"Alpha": trunking.EncryptedIgnore},
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	engDone := make(chan struct{})
	go func() { defer close(engDone); _ = eng.Run(ctx) }()
	go cl.Run(ctx)
	// Stop the engine before the deferred bus.Close runs.
	defer func() { cancel(); <-engDone }()

	eng.HandleGrant(trunking.Grant{System: "Alpha", Protocol: "p25", GroupID: 7507, FrequencyHz: 851_000_000})
	if n := len(eng.ActiveCalls()); n != 1 {
		t.Fatalf("clear-looking grant should bind; %d active", n)
	}
	// What the P25 voice chain publishes when an LDU2 names a cipher.
	bus.Publish(events.Event{
		Kind:    events.KindCallEncryption,
		Payload: trunking.CallEncryption{DeviceSerial: dev, AlgorithmID: 0x84, KeyID: 0x6D, At: time.Now()},
	})

	var row CallRow
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := db.History(context.Background(), HistoryFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && rows[0].EndReason != "" {
			row = rows[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no ended call row within 5 s; rows = %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if row.EndReason != trunking.EndReasonEncrypted.String() {
		t.Fatalf("end_reason = %q, want %q", row.EndReason, trunking.EndReasonEncrypted.String())
	}
	if !row.Encrypted {
		t.Error("encrypted = false on a row whose end_reason is encrypted")
	}
	if row.AlgorithmID != 0x84 || row.KeyID != 0x6D {
		t.Errorf("algorithm_id/key_id = 0x%02X/0x%04X, want 0x84/0x006D", row.AlgorithmID, row.KeyID)
	}

	// The History filter operators use to audit encrypted traffic.
	enc := true
	rows, err := db.History(context.Background(), HistoryFilter{Limit: 10, Encrypted: &enc})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Errorf("encrypted-only history = %d rows, want 1", len(rows))
	}
}
