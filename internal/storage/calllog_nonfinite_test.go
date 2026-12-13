package storage

import (
	"math"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestCallLogNeverStoresNonFiniteMetrics: a call that ends carrying a NaN or
// an infinite measurement is stored with that cell NULL (unmeasured). SQLite
// keeps ±Inf exactly as bound, and a row that held one could not be encoded as
// JSON by any reader (issue #1492).
func TestCallLogNeverStoresNonFiniteMetrics(t *testing.T) {
	db, bus := runningCallLog(t)

	f64 := func(v float64) *float64 { return &v }
	startedAt := time.Now().UTC().Truncate(time.Microsecond)
	g := trunking.Grant{System: "Alpha", Protocol: "p25", GroupID: 1, SourceID: 10, FrequencyHz: 851_000_000}
	bus.Publish(events.Event{Kind: events.KindCallStart, Payload: trunking.CallStart{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: startedAt,
	}})
	waitHistory(t, db, HistoryFilter{Limit: 1}, func(r []CallRow) bool { return len(r) == 1 })
	bus.Publish(events.Event{Kind: events.KindCallEnd, Payload: trunking.CallEnd{
		Grant: g, DeviceSerial: "VOICE-1", StartedAt: startedAt,
		EndedAt: startedAt.Add(time.Second), Reason: trunking.EndReasonNormal,
		SignalDbFS: f64(math.Inf(-1)), EVMPct: f64(math.Inf(1)), SNRDb: f64(math.NaN()),
	}})
	waitHistory(t, db, HistoryFilter{OnlyEnded: true}, func(r []CallRow) bool { return len(r) == 1 })

	var sig, evm, snr any
	if err := db.sql.QueryRow(`SELECT signal_dbfs, evm_pct, snr_db FROM call_log`).Scan(&sig, &evm, &snr); err != nil {
		t.Fatal(err)
	}
	if sig != nil || evm != nil || snr != nil {
		t.Errorf("stored signal_dbfs=%v evm_pct=%v snr_db=%v, want all NULL", sig, evm, snr)
	}
}

// TestHistoryReadsInfiniteCellsAsUnmeasured: databases written before the fix
// hold ±Inf in the metric columns. History must hand such a row back with those
// fields nil, so that no consumer of the row meets a value it cannot encode.
func TestHistoryReadsInfiniteCellsAsUnmeasured(t *testing.T) {
	db := openTestDB(t)
	started := time.Now().UTC().Add(-time.Minute)
	if _, err := db.sql.Exec(`INSERT INTO call_log
		(system, protocol, group_id, device_serial, started_at, ended_at, duration_ms, end_reason,
		 signal_dbfs, evm_pct, snr_db)
		VALUES ('Alpha', 'p25', 5, 'VOICE-1', ?, ?, 1000, 'normal', ?, ?, ?)`,
		started.UnixNano(), started.Add(time.Second).UnixNano(),
		math.Inf(1), math.Inf(1), math.Inf(-1)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.Exec(`INSERT INTO call_log
		(system, protocol, group_id, device_serial, started_at, ended_at, duration_ms, end_reason,
		 signal_dbfs, evm_pct, snr_db)
		VALUES ('Alpha', 'p25', 6, 'VOICE-2', ?, ?, 1000, 'normal', -40.5, 4.25, 27.5)`,
		started.Add(time.Second).UnixNano(), started.Add(2*time.Second).UnixNano()); err != nil {
		t.Fatal(err)
	}

	rows, err := db.History(t.Context(), HistoryFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, r := range rows {
		switch r.GroupID {
		case 5:
			if r.SignalDbFS != nil || r.EVMPct != nil || r.SNRDb != nil {
				t.Errorf("infinite cells read as signal %v evm %v snr %v, want all nil",
					deref(r.SignalDbFS), deref(r.EVMPct), deref(r.SNRDb))
			}
		case 6:
			if r.SignalDbFS == nil || *r.SignalDbFS != -40.5 || r.EVMPct == nil || *r.EVMPct != 4.25 ||
				r.SNRDb == nil || *r.SNRDb != 27.5 {
				t.Errorf("finite cells read as signal %v evm %v snr %v, want -40.5 / 4.25 / 27.5",
					deref(r.SignalDbFS), deref(r.EVMPct), deref(r.SNRDb))
			}
		}
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}
