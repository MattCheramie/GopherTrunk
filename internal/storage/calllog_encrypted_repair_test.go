package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

// TestOpenRepairsRowsEndedEncryptedButStoredClear covers a database written
// by a build with issue #1475: the encrypted-call policy ended a call and
// the row was stored with end_reason 'encrypted' beside encrypted = 0.
// Opening the database marks those rows encrypted, once, and leaves every
// other row alone.
func TestOpenRepairsRowsEndedEncryptedButStoredClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(db *DB, group int, endReason any, encrypted int) {
		t.Helper()
		if _, err := db.SQL().Exec(
			`INSERT INTO call_log(system, protocol, group_id, device_serial, started_at, ended_at, duration_ms, end_reason, encrypted, algorithm_id, key_id)
			 VALUES ('Alpha', 'p25', ?, 'VOICE-1', ?, ?, 400, ?, ?, 132, 109)`,
			group, int64(group)*1_000_000_000, int64(group)*1_000_000_000+400_000_000, endReason, encrypted); err != nil {
			t.Fatal(err)
		}
	}
	insert(db, 1, "encrypted", 0) // the contradictory row
	insert(db, 2, "encrypted", 1) // already right
	insert(db, 3, "normal", 0)    // a clear call
	insert(db, 4, nil, 0)         // a call still in progress
	// A database an earlier build wrote has no record of the repair.
	if _, err := db.SQL().Exec(`DELETE FROM schema_version WHERE version >= 3`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	encryptedByGroup := func(db *DB) map[uint32]bool {
		t.Helper()
		rows, err := db.History(context.Background(), HistoryFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		got := map[uint32]bool{}
		for _, r := range rows {
			got[r.GroupID] = r.Encrypted
		}
		return got
	}
	want := map[uint32]bool{1: true, 2: true, 3: false, 4: false}
	got := encryptedByGroup(db)
	for g, w := range want {
		if got[g] != w {
			t.Errorf("after reopening, talkgroup %d reads encrypted=%v, want %v", g, got[g], w)
		}
	}
	if n, err := db.EncryptedRepair(); n != 1 || err != nil {
		t.Errorf("EncryptedRepair = %d rows, err %v; want 1, nil", n, err)
	}

	// The repair scans the whole table, so it runs once per database.
	insert(db, 5, "encrypted", 0)
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if encryptedByGroup(db)[5] {
		t.Error("the repair ran a second time on a database that records it as done")
	}
	if n, err := db.EncryptedRepair(); n != 0 || err != nil {
		t.Errorf("EncryptedRepair on the second open = %d rows, err %v; want 0, nil", n, err)
	}
}

// TestOpenSurvivesARepairThatCannotRun: another process holds the write
// lock (an operator with the sqlite3 shell open, say). The repair cannot
// run, and that must not stop the database from opening. It reports the
// error, leaves no record of having run, and runs at the next open.
func TestOpenSurvivesARepairThatCannotRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(
		`INSERT INTO call_log(system, protocol, group_id, device_serial, started_at, end_reason, encrypted)
		 VALUES ('Alpha', 'p25', 1, 'VOICE-1', 1, 'encrypted', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL().Exec(`DELETE FROM schema_version WHERE version >= 3`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	holder, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}

	db, err = Open(path)
	if err != nil {
		t.Fatalf("Open failed because the repair could not run: %v", err)
	}
	if n, rerr := db.EncryptedRepair(); rerr == nil || n != 0 {
		t.Errorf("EncryptedRepair with the database locked = %d rows, err %v; want 0 and an error", n, rerr)
	}
	db.Close()

	if _, err := holder.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n, rerr := db.EncryptedRepair(); rerr != nil || n != 1 {
		t.Errorf("EncryptedRepair once the lock is gone = %d rows, err %v; want 1, nil", n, rerr)
	}
}
