package api

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/storage"
)

// TestWriteJSONNeverSendsAnEmptySuccess is the regression for the mechanism
// behind issue #1492. writeJSON wrote the status line and then encoded into the
// connection, dropping the encoder's error, so a body encoding/json refuses was
// answered with the requested status and no bytes at all.
func TestWriteJSONNeverSendsAnEmptySuccess(t *testing.T) {
	t.Run("a non-finite float is still answered", func(t *testing.T) {
		inf, nan := math.Inf(1), math.NaN()
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusOK, map[string]any{
			"rows": []map[string]any{{"evm_pct": &inf, "snr_db": nan, "name": "kept"}},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var body struct {
			Rows []struct {
				EVM  float64 `json:"evm_pct"`
				SNR  float64 `json:"snr_db"`
				Name string  `json:"name"`
			} `json:"rows"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("body %q does not decode: %v", rec.Body.String(), err)
		}
		if len(body.Rows) != 1 || body.Rows[0].Name != "kept" {
			t.Fatalf("body = %+v, want the one row with its other fields", body)
		}
		if body.Rows[0].EVM != 0 || body.Rows[0].SNR != 0 {
			t.Errorf("non-finite values were sent as %v / %v, want 0", body.Rows[0].EVM, body.Rows[0].SNR)
		}
	})

	t.Run("a body that cannot be encoded is a 500, not an empty 200", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusOK, map[string]any{"bad": make(chan int)})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
			t.Fatalf("body %q is not the error envelope (err %v)", rec.Body.String(), err)
		}
	})

	t.Run("an ordinary body is byte for byte what the encoder wrote", func(t *testing.T) {
		v := map[string]any{"calls": []CallRow{{ID: 7, System: "A <b>&"}}}
		var want strings.Builder
		if err := json.NewEncoder(&want).Encode(v); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusCreated, v)
		if rec.Code != http.StatusCreated || rec.Body.String() != want.String() {
			t.Fatalf("got %d %q, want 201 %q", rec.Code, rec.Body.String(), want.String())
		}
	})
}

// infHistory is a HistoryQuery whose one row carries non-finite quality
// values, as a history source other than the SQLite call log might.
type infHistory struct{}

func (infHistory) History(context.Context, HistoryFilter) ([]CallRow, error) {
	inf, ninf := math.Inf(1), math.Inf(-1)
	return []CallRow{{ID: 1, System: "Alpha", GroupID: 7777, EVMPct: &inf, SNRDb: &ninf}}, nil
}

// TestCallHistoryEndpointSurvivesNonFiniteMetrics is the endpoint-level
// regression for issue #1492: GET /api/v1/calls/history answered 200 with a
// zero-length body as soon as one row carried an infinite EVM, and the web
// History page failed with "JSON.parse: unexpected end of data".
func TestCallHistoryEndpointSurvivesNonFiniteMetrics(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	base, teardown := mkServer(t, ServerOptions{Bus: bus, History: infHistory{}})
	defer teardown()

	resp := mustGet(t, base+"/api/v1/calls/history")
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body %q", resp.StatusCode, raw)
	}
	var body struct {
		Calls []CallRow `json:"calls"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("history body (%d bytes) does not decode: %v", len(raw), err)
	}
	if len(body.Calls) != 1 || body.Calls[0].GroupID != 7777 {
		t.Fatalf("calls = %+v, want the one row", body.Calls)
	}
}

// TestCallHistoryEndpointReadsADatabaseWithInfiniteMetrics covers the
// databases already in the field: a call_log written before the fix holds +Inf
// in evm_pct (SQLite stores it as given). Through the real storage adapter the
// row must come back, with the bad cells reading as unmeasured.
func TestCallHistoryEndpointReadsADatabaseWithInfiniteMetrics(t *testing.T) {
	bus := events.NewBus(8)
	defer bus.Close()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	started := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	if _, err := db.SQL().Exec(`INSERT INTO call_log
		(system, protocol, group_id, device_serial, frequency_hz, started_at, ended_at, duration_ms, end_reason,
		 signal_dbfs, evm_pct, snr_db)
		VALUES ('Alpha', 'p25', 7777, 'VOICE-INF', 851000000, ?, ?, 1000, 'normal', ?, ?, ?)`,
		started.UnixNano(), started.Add(time.Second).UnixNano(),
		-41.5, math.Inf(1), math.Inf(-1)); err != nil {
		t.Fatal(err)
	}
	// The cell really holds an infinity: this is the state the fix must read.
	var stored float64
	if err := db.SQL().QueryRow(`SELECT evm_pct FROM call_log WHERE group_id = 7777`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !math.IsInf(stored, 1) {
		t.Fatalf("fixture: evm_pct stored as %v, want +Inf", stored)
	}

	base, teardown := mkServer(t, ServerOptions{Bus: bus, History: HistoryFromStorage(db)})
	defer teardown()
	resp := mustGet(t, base+"/api/v1/calls/history")
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Calls []CallRow `json:"calls"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("status %d, history body (%d bytes) does not decode: %v", resp.StatusCode, len(raw), err)
	}
	if len(body.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(body.Calls))
	}
	row := body.Calls[0]
	if row.EVMPct != nil || row.SNRDb != nil {
		t.Errorf("infinite cells came back as evm %v snr %v, want both absent (unmeasured)", row.EVMPct, row.SNRDb)
	}
	if row.SignalDbFS == nil || *row.SignalDbFS != -41.5 {
		t.Errorf("signal_dbfs = %v, want the finite -41.5 kept", row.SignalDbFS)
	}
	if strings.Contains(string(raw), "evm_pct") || strings.Contains(string(raw), "snr_db") {
		t.Errorf("unmeasured metrics are on the wire: %s", raw)
	}

	// The CSV export reads the same rows: an empty cell, not "+Inf".
	csvResp := mustGet(t, base+"/api/v1/calls/history?format=csv")
	defer csvResp.Body.Close()
	csvRaw, _ := io.ReadAll(csvResp.Body)
	if strings.Contains(string(csvRaw), "Inf") {
		t.Errorf("CSV export carries an infinity:\n%s", csvRaw)
	}
}
