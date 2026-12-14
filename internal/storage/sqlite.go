package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// DB is a thin wrapper over *sql.DB that lets the call-log + retention
// helpers share a typed handle. The schema is migrated on Open.
type DB struct {
	sql *sql.DB
	// repairedEncrypted is how many call_log rows repairEncryptedEndRows
	// changed when this handle was opened; repairErr is why it could not
	// run, if it could not.
	repairedEncrypted int64
	repairErr         error
}

// Open creates (or opens) a SQLite database at path and applies the
// embedded schema migrations. The path's parent directory is created
// if missing.
//
// `:memory:` and the standard "file:..." DSN forms are passed through
// to the driver — useful for tests.
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("storage: db path is required")
	}
	if path != ":memory:" && !looksLikeDSN(path) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("storage: mkdir: %w", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("storage: open: %w", err)
	}
	// SQLite is single-writer; cap to one connection so the call-log
	// writer doesn't fight the retention sweeper.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("storage: ping: %w", err)
	}
	d := &DB{sql: db}
	if err := d.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// Close releases the connection.
func (d *DB) Close() error { return d.sql.Close() }

// EncryptedRepair reports what the one-time call_log repair did when this
// handle was opened (see repairEncryptedEndRows): how many rows it marked
// encrypted, and the error if it could not run. Both are zero on every
// open after the one that ran it.
func (d *DB) EncryptedRepair() (rows int64, err error) {
	return d.repairedEncrypted, d.repairErr
}

// SQL returns the underlying *sql.DB. Exposed so tests and future
// integrations (an /api/v1/calls/history handler, etc.) can run their
// own queries without adding a method here for every shape.
func (d *DB) SQL() *sql.DB { return d.sql }

func looksLikeDSN(s string) bool {
	return len(s) >= 5 && s[:5] == "file:"
}

const schema = `
CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS call_log (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    system          TEXT    NOT NULL,
    protocol        TEXT    NOT NULL DEFAULT '',
    group_id        INTEGER NOT NULL,
    source_id       INTEGER NOT NULL DEFAULT 0,
    frequency_hz    INTEGER NOT NULL DEFAULT 0,
    encrypted       INTEGER NOT NULL DEFAULT 0,
    algorithm_id    INTEGER NOT NULL DEFAULT 0,
    key_id          INTEGER NOT NULL DEFAULT 0,
    emergency       INTEGER NOT NULL DEFAULT 0,
    data_call       INTEGER NOT NULL DEFAULT 0,
    individual      INTEGER NOT NULL DEFAULT 0,  -- 1 = unit-to-unit / private call (group_id is a target radio, not a talkgroup)
    timeslot        INTEGER NOT NULL DEFAULT 0,  -- DMR TDMA slot: 0=n/a, 1=TS1, 2=TS2
    priority        INTEGER NOT NULL DEFAULT 0,  -- on-air signalled call priority (service-options low 3 bits)
    device_serial   TEXT    NOT NULL,
    source_alpha    TEXT,  -- resolved alias/name of the source radio (RID); NULL = unresolved
    started_at      INTEGER NOT NULL,  -- unix nanoseconds
    ended_at        INTEGER,
    duration_ms     INTEGER,
    end_reason      TEXT,
    talkgroup_alpha TEXT,
    signal_dbfs     REAL,  -- mean received channel power, dBFS; NULL = unmeasured
    evm_pct         REAL,  -- demod RMS error-vector magnitude, %; NULL = unmeasured
    snr_db          REAL   -- demod estimated symbol SNR, dB; NULL = unmeasured
);

CREATE INDEX IF NOT EXISTS idx_call_log_started ON call_log(started_at);
CREATE INDEX IF NOT EXISTS idx_call_log_system  ON call_log(system, started_at);
CREATE INDEX IF NOT EXISTS idx_call_log_group   ON call_log(group_id, started_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_call_log_active ON call_log(device_serial, started_at);

-- One row per finished recording FILE of a call. A call recorded in
-- "transmission" grouping (per-over segment rolls, e.g. a TETRA talker
-- change) produces several files; call_log.recording_path keeps only the
-- first, this table keeps them all in order so /calls/{id}/audio can play
-- the whole call. Rows are attached by the recorder's KindCallComplete and
-- swept with their call row (retention).
CREATE TABLE IF NOT EXISTS call_recordings (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    call_id     INTEGER NOT NULL,
    seq         INTEGER NOT NULL,           -- 0-based segment index within the call
    path        TEXT    NOT NULL,
    started_at  INTEGER NOT NULL,           -- unix nanoseconds, this file's span
    ended_at    INTEGER,
    -- IQ chunks the call's stream lost; > 0 marks the file PARTIAL (#1288)
    iq_lost_chunks INTEGER NOT NULL DEFAULT 0,
    -- The radio (RID) heard in THIS file. A per-transmission roll gives each
    -- over its own talker, while call_log.source_id keeps only the call's
    -- last one, so a reply merged into the call was attributed to the wrong
    -- radio. 0 when the grant carried no source.
    source_id   INTEGER NOT NULL DEFAULT 0,
    UNIQUE(call_id, path)
);
CREATE INDEX IF NOT EXISTS idx_call_recordings_call ON call_recordings(call_id, seq);

CREATE TABLE IF NOT EXISTS location_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    system      TEXT    NOT NULL DEFAULT '',
    protocol    TEXT    NOT NULL DEFAULT '',
    radio_id    INTEGER NOT NULL DEFAULT 0,
    talkgroup   INTEGER NOT NULL DEFAULT 0,
    latitude    REAL    NOT NULL,
    longitude   REAL    NOT NULL,
    speed_knots REAL    NOT NULL DEFAULT 0,
    heading_deg REAL    NOT NULL DEFAULT 0,
    reported_at INTEGER NOT NULL  -- unix nanoseconds
);

CREATE INDEX IF NOT EXISTS idx_location_log_time  ON location_log(reported_at);
CREATE INDEX IF NOT EXISTS idx_location_log_radio ON location_log(radio_id, reported_at);

-- Operator-managed conventional channel bookmarks: UI-editable shortlist
-- of "where do I park the SDR" frequencies that complements the YAML
-- scanner.conventional list. Each row carries enough metadata to
-- click-to-tune from the spectrum waterfall and to filter against a
-- channel-group navigator.
CREATE TABLE IF NOT EXISTS bookmarks (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT    NOT NULL,
    freq_hz     INTEGER NOT NULL,
    mode        TEXT    NOT NULL DEFAULT 'FM',
    ctcss_hz    REAL    NOT NULL DEFAULT 0,
    dcs_code    INTEGER NOT NULL DEFAULT 0,
    notes       TEXT    NOT NULL DEFAULT '',
    grouping    TEXT    NOT NULL DEFAULT '',  -- "marine" / "ham-2m" / "utility" — operator-defined
    created_at  INTEGER NOT NULL,             -- unix nanoseconds
    updated_at  INTEGER NOT NULL              -- unix nanoseconds
);

CREATE INDEX IF NOT EXISTS idx_bookmarks_freq  ON bookmarks(freq_hz);
CREATE INDEX IF NOT EXISTS idx_bookmarks_group ON bookmarks(grouping, name);

-- Operator-applied names for radios and talkgroups, layered over the
-- per-system talkgroup_file / rid_alias_file catalogues at startup. This is
-- what lets an operator name a radio they are watching right now, including
-- one that appears in no alias file at all, and have the name survive a
-- restart. Keyed by system as well as id because those catalogue files are
-- per-system config keys, so the CSV export has to be able to emit one file
-- per system; system = '' means "applies wherever this id is seen", which
-- matches the merged, id-keyed catalogue the daemon holds in memory today.
CREATE TABLE IF NOT EXISTS labels (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT    NOT NULL,             -- 'rid' | 'talkgroup'
    system      TEXT    NOT NULL DEFAULT '',
    target_id   INTEGER NOT NULL,             -- bare RID / talkgroup id
    name        TEXT    NOT NULL DEFAULT '',  -- RID alias / talkgroup alpha tag
    description TEXT    NOT NULL DEFAULT '',
    tag         TEXT    NOT NULL DEFAULT '',
    grouping    TEXT    NOT NULL DEFAULT '',  -- GROUP is reserved in SQL
    owner       TEXT    NOT NULL DEFAULT '',  -- radios only
    icon        TEXT    NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,             -- unix nanoseconds
    updated_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_labels_key  ON labels(kind, system, target_id);
CREATE INDEX        IF NOT EXISTS idx_labels_kind ON labels(kind, target_id);

-- Conventional scan-list lockouts the operator applied at runtime, so a
-- restart does not forget them (a hardware scanner's lockout memory).
-- Keyed by frequency, not list index, so re-ordering the scan list in the
-- config cannot lock out the wrong channel.
CREATE TABLE IF NOT EXISTS conv_lockouts (
    frequency_hz INTEGER PRIMARY KEY,
    label        TEXT    NOT NULL DEFAULT '',
    locked_at    INTEGER NOT NULL              -- unix nanoseconds
);

-- POCSAG pager messages persisted from the decoder pipeline. Each
-- row is one fully-reassembled page (address codeword + N message
-- codewords). The function field is the 2-bit code from the
-- address codeword (A/B/C/D); encoding distinguishes numeric vs.
-- alphanumeric.
CREATE TABLE IF NOT EXISTS pager_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at INTEGER NOT NULL,                  -- unix nanoseconds
    protocol    TEXT    NOT NULL DEFAULT 'pocsag', -- "pocsag" | "flex"
    ric         INTEGER NOT NULL,                  -- 21-bit address / capcode
    func        INTEGER NOT NULL,                  -- 0..3 (A..D); 0 for FLEX
    encoding    TEXT    NOT NULL DEFAULT '',        -- "numeric" | "alpha" | "tone"
    body        TEXT    NOT NULL DEFAULT '',
    corrected   INTEGER NOT NULL DEFAULT 0          -- total BCH bit-error count
);

CREATE INDEX IF NOT EXISTS idx_pager_log_time ON pager_log(received_at);
CREATE INDEX IF NOT EXISTS idx_pager_log_ric  ON pager_log(ric, received_at);

-- APRS / AX.25 packets persisted from the decoder pipeline. Each
-- row is one decoded frame: AX.25 envelope (src + dst + path) plus
-- the decoded APRS sub-payload (type tag + extracted fields).
CREATE TABLE IF NOT EXISTS aprs_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at INTEGER NOT NULL,            -- unix nanoseconds
    src         TEXT    NOT NULL DEFAULT '', -- "W1AW-9"
    dst         TEXT    NOT NULL DEFAULT '', -- "APRS"
    path        TEXT    NOT NULL DEFAULT '', -- "WIDE1-1,WIDE2-1*"
    type        TEXT    NOT NULL DEFAULT '', -- "position" | "message" | "status" | ...
    body        TEXT    NOT NULL DEFAULT '', -- type-specific summary
    latitude    REAL    NOT NULL DEFAULT 0,
    longitude   REAL    NOT NULL DEFAULT 0,
    raw_info    TEXT    NOT NULL DEFAULT '', -- raw AX.25 info-field bytes (as ASCII)
    fcs_ok      INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_aprs_log_time ON aprs_log(received_at);
CREATE INDEX IF NOT EXISTS idx_aprs_log_src  ON aprs_log(src, received_at);

-- AIS / vessel messages persisted from the decoder pipeline. One
-- row per decoded message: MMSI + type tag + position (lat/lon/COG/
-- SOG/heading) for position-bearing types + static data (vessel
-- name, callsign, destination, ship type, IMO) for static types.
-- Wire-bit payload preserved as hex on raw_hex for round-tripping
-- into offline decoders.
CREATE TABLE IF NOT EXISTS vessel_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at  INTEGER NOT NULL,             -- unix nanoseconds
    mmsi         INTEGER NOT NULL DEFAULT 0,   -- 9-digit Maritime Mobile Service Identity
    type         TEXT    NOT NULL DEFAULT '',  -- "position-a" | "position-b" | "static-voyage" | ...
    body         TEXT    NOT NULL DEFAULT '',  -- type-specific summary
    latitude     REAL    NOT NULL DEFAULT 0,
    longitude    REAL    NOT NULL DEFAULT 0,
    sog          REAL    NOT NULL DEFAULT 0,   -- speed over ground (knots)
    cog          REAL    NOT NULL DEFAULT 0,   -- course over ground (degrees)
    heading      INTEGER NOT NULL DEFAULT 511, -- true heading (511 = not available)
    has_position INTEGER NOT NULL DEFAULT 0,
    vessel_name  TEXT    NOT NULL DEFAULT '',
    callsign     TEXT    NOT NULL DEFAULT '',
    destination  TEXT    NOT NULL DEFAULT '',
    ship_type    INTEGER NOT NULL DEFAULT 0,
    imo          INTEGER NOT NULL DEFAULT 0,
    raw_hex      TEXT    NOT NULL DEFAULT '',
    fcs_ok       INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_vessel_log_time ON vessel_log(received_at);
CREATE INDEX IF NOT EXISTS idx_vessel_log_mmsi ON vessel_log(mmsi, received_at);

-- LoRa frames persisted from the decoder pipeline. One row per decoded
-- PHY frame: the physical parameters (spreading factor, coding rate,
-- bandwidth), link metrics (RSSI / SNR / carrier offset), the CRC flag and
-- the de-whitened payload (hex), plus any LoRaWAN MAC fields recovered from
-- it (message type, DevAddr, frame counter, port, MIC-valid, decrypted).
CREATE TABLE IF NOT EXISTS lora_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at  INTEGER NOT NULL,             -- unix nanoseconds
    frequency_hz INTEGER NOT NULL DEFAULT 0,   -- sub-channel centre frequency
    sf           INTEGER NOT NULL DEFAULT 0,   -- spreading factor 7..12
    cr           INTEGER NOT NULL DEFAULT 0,   -- coding rate 1..4 (4/5..4/8)
    bandwidth_hz INTEGER NOT NULL DEFAULT 0,
    rssi         REAL    NOT NULL DEFAULT 0,
    snr          REAL    NOT NULL DEFAULT 0,
    cfo_hz       REAL    NOT NULL DEFAULT 0,   -- estimated carrier offset
    crc_ok       INTEGER NOT NULL DEFAULT 0,
    payload_hex  TEXT    NOT NULL DEFAULT '',  -- de-whitened PHY payload
    is_lorawan   INTEGER NOT NULL DEFAULT 0,
    mtype        TEXT    NOT NULL DEFAULT '',  -- LoRaWAN message type
    dev_addr     TEXT    NOT NULL DEFAULT '',  -- LoRaWAN device address (hex)
    fcnt         INTEGER NOT NULL DEFAULT 0,   -- LoRaWAN frame counter
    fport        INTEGER NOT NULL DEFAULT -1,  -- LoRaWAN port (-1 = absent)
    mic_ok       INTEGER NOT NULL DEFAULT 0,   -- MIC verified against a key
    decrypted    INTEGER NOT NULL DEFAULT 0,   -- FRMPayload was decrypted
    decoded      TEXT    NOT NULL DEFAULT ''   -- decoded payload summary
);

CREATE INDEX IF NOT EXISTS idx_lora_log_time ON lora_log(received_at);
CREATE INDEX IF NOT EXISTS idx_lora_log_devaddr ON lora_log(dev_addr, received_at);

-- DSC (Digital Selective Calling) sequences persisted from the
-- decoder pipeline. One row per decoded sequence: format
-- (distress / all-ships / individual / ...), category, source +
-- target MMSI, plus distress-specific fields (nature, time,
-- position) when applicable.
CREATE TABLE IF NOT EXISTS dsc_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at  INTEGER NOT NULL,             -- unix nanoseconds
    format       TEXT    NOT NULL DEFAULT '',  -- "distress" | "all-ships" | "individual" | ...
    category     TEXT    NOT NULL DEFAULT '',  -- "distress" | "urgency" | "safety" | "routine"
    self_mmsi    INTEGER NOT NULL DEFAULT 0,   -- sender's 9-digit MMSI
    target_mmsi  INTEGER NOT NULL DEFAULT 0,   -- recipient's MMSI (0 for all-ships)
    nature       TEXT    NOT NULL DEFAULT '',  -- distress nature ("fire", "sinking", ...)
    time_utc     TEXT    NOT NULL DEFAULT '',  -- HH:MM, distress only
    latitude     REAL    NOT NULL DEFAULT 0,
    longitude    REAL    NOT NULL DEFAULT 0,
    has_position INTEGER NOT NULL DEFAULT 0,
    body         TEXT    NOT NULL DEFAULT '',  -- type-specific summary
    raw_hex      TEXT    NOT NULL DEFAULT ''   -- hex-encoded 7-bit symbol stream
);

CREATE INDEX IF NOT EXISTS idx_dsc_log_time      ON dsc_log(received_at);
CREATE INDEX IF NOT EXISTS idx_dsc_log_self_mmsi ON dsc_log(self_mmsi, received_at);

-- M17 link-setup frames persisted from the decoder pipeline. One row
-- per reassembled Link Setup Frame: source / destination callsigns,
-- the mode (voice / data / packet), channel-access number, hex META
-- block, and the CRC-valid flag.
CREATE TABLE IF NOT EXISTS m17_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at INTEGER NOT NULL,            -- unix nanoseconds
    src         TEXT    NOT NULL DEFAULT '', -- source callsign
    dst         TEXT    NOT NULL DEFAULT '', -- destination / "BROADCAST"
    mode        TEXT    NOT NULL DEFAULT '', -- "voice" | "data" | "packet" | ...
    can         INTEGER NOT NULL DEFAULT 0,  -- channel-access number
    meta        TEXT    NOT NULL DEFAULT '', -- hex-encoded META block
    crc_ok      INTEGER NOT NULL DEFAULT 0,
    body        TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_m17_log_time ON m17_log(received_at);
CREATE INDEX IF NOT EXISTS idx_m17_log_src  ON m17_log(src, received_at);

-- ADS-B / Mode-S frames persisted from the decoder pipeline. One
-- row per decoded extended-squitter message: ICAO 24-bit address +
-- kind (identification / airborne-pos / velocity / ...) + kind-
-- specific fields (callsign + category for identification; lat/lon
-- + altitude for position; ground speed + track + vertical rate
-- for velocity).
CREATE TABLE IF NOT EXISTS aircraft_log (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at       INTEGER NOT NULL,             -- unix nanoseconds
    icao              INTEGER NOT NULL DEFAULT 0,   -- 24-bit ICAO aircraft address
    icao_hex          TEXT    NOT NULL DEFAULT '',  -- "4840D6" form for display
    kind              TEXT    NOT NULL DEFAULT '',  -- "ident" | "airborne-pos" | "velocity" | ...
    body              TEXT    NOT NULL DEFAULT '',  -- kind-specific summary
    crc_valid         INTEGER NOT NULL DEFAULT 0,
    callsign          TEXT    NOT NULL DEFAULT '',
    category          INTEGER NOT NULL DEFAULT 0,
    latitude          REAL    NOT NULL DEFAULT 0,
    longitude         REAL    NOT NULL DEFAULT 0,
    altitude_ft       INTEGER NOT NULL DEFAULT 0,
    has_position      INTEGER NOT NULL DEFAULT 0,
    has_altitude      INTEGER NOT NULL DEFAULT 0,
    ground_speed_kn   INTEGER NOT NULL DEFAULT 0,
    track_deg         REAL    NOT NULL DEFAULT 0,
    vertical_rate_fpm INTEGER NOT NULL DEFAULT 0,
    raw_hex           TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_aircraft_log_time ON aircraft_log(received_at);
CREATE INDEX IF NOT EXISTS idx_aircraft_log_icao ON aircraft_log(icao, received_at);

-- MDC1200 signaling bursts persisted from the decoder pipeline. One
-- row per decoded burst: the transmitting radio's unit ID + the
-- operation (PTT ID / emergency / status / radio check / ...) decoded
-- from the op/arg pair, plus whether the CRC validated.
CREATE TABLE IF NOT EXISTS mdc1200_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at INTEGER NOT NULL,             -- unix nanoseconds
    op          INTEGER NOT NULL DEFAULT 0,   -- operation code (data[0])
    arg         INTEGER NOT NULL DEFAULT 0,   -- operation argument (data[1])
    unit_id     INTEGER NOT NULL DEFAULT 0,   -- transmitting radio's unit ID
    operation   TEXT    NOT NULL DEFAULT '',  -- "PTT ID" | "Emergency" | ... ("" if unknown)
    body        TEXT    NOT NULL DEFAULT '',  -- one-line summary
    raw_hex     TEXT    NOT NULL DEFAULT '',  -- hex of the decoded header bytes
    crc_ok      INTEGER NOT NULL DEFAULT 0,   -- 1 when the CRC validated
    serial      TEXT    NOT NULL DEFAULT '',  -- SDR serial of the receiver that decoded it
    frequency_hz INTEGER NOT NULL DEFAULT 0   -- channel frequency of that receiver
);

CREATE INDEX IF NOT EXISTS idx_mdc1200_log_time    ON mdc1200_log(received_at);
CREATE INDEX IF NOT EXISTS idx_mdc1200_log_unit_id ON mdc1200_log(unit_id, received_at);

-- Kenwood FleetSync ANI bursts persisted from the decoder pipeline. One
-- row per decoded burst: the transmitting radio's fleet + unit ID, which
-- protocol variant (FleetSync I / II) decoded it, and whether the block
-- check validated.
CREATE TABLE IF NOT EXISTS fleetsync_log (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at INTEGER NOT NULL,             -- unix nanoseconds
    fleet       INTEGER NOT NULL DEFAULT 0,   -- transmitting radio's fleet number
    unit        INTEGER NOT NULL DEFAULT 0,   -- transmitting radio's unit ID
    fs2         INTEGER NOT NULL DEFAULT 0,   -- 1 when decoded via the FleetSync II ECC path
    body        TEXT    NOT NULL DEFAULT '',  -- one-line summary
    raw_hex     TEXT    NOT NULL DEFAULT '',  -- hex of the two recovered 32-bit words
    crc_ok      INTEGER NOT NULL DEFAULT 0,   -- 1 when the block check validated
    serial      TEXT    NOT NULL DEFAULT '',  -- SDR serial of the receiver that decoded it
    frequency_hz INTEGER NOT NULL DEFAULT 0   -- channel frequency of that receiver
);

CREATE INDEX IF NOT EXISTS idx_fleetsync_log_time ON fleetsync_log(received_at);
CREATE INDEX IF NOT EXISTS idx_fleetsync_log_unit ON fleetsync_log(fleet, unit, received_at);

-- ACARS blocks (VHF air-band data link, #1231) persisted from the decoder
-- pipeline. One row per decoded block.
CREATE TABLE IF NOT EXISTS acars_log (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    received_at  INTEGER NOT NULL,             -- unix nanoseconds
    mode         TEXT    NOT NULL DEFAULT '',  -- mode character ('2', 'E', …)
    address      TEXT    NOT NULL DEFAULT '',  -- aircraft registration
    ack          TEXT    NOT NULL DEFAULT '',  -- technical ack ('!' = NAK)
    label        TEXT    NOT NULL DEFAULT '',  -- two-character label
    block_id     TEXT    NOT NULL DEFAULT '',  -- '0'..'9' downlink, letters uplink
    downlink     INTEGER NOT NULL DEFAULT 0,   -- 1 for air-to-ground
    msg_no       TEXT    NOT NULL DEFAULT '',  -- downlink message number
    flight_id    TEXT    NOT NULL DEFAULT '',  -- downlink flight identifier
    text         TEXT    NOT NULL DEFAULT '',  -- message body
    more         INTEGER NOT NULL DEFAULT 0,   -- 1 when an ETB said more blocks follow
    crc_ok       INTEGER NOT NULL DEFAULT 0,   -- 1 when the block check validated
    corrected    INTEGER NOT NULL DEFAULT 0,   -- bits repaired before it validated
    raw_hex      TEXT    NOT NULL DEFAULT '',  -- received block, mode through BCS
    serial       TEXT    NOT NULL DEFAULT '',  -- SDR serial of the receiver that decoded it
    frequency_hz INTEGER NOT NULL DEFAULT 0    -- channel frequency of that receiver
);

CREATE INDEX IF NOT EXISTS idx_acars_log_time ON acars_log(received_at);
CREATE INDEX IF NOT EXISTS idx_acars_log_addr ON acars_log(address, received_at);
`

func (d *DB) migrate() error {
	_, err := d.sql.Exec(schema)
	if err != nil {
		return fmt.Errorf("storage: migrate: %w", err)
	}
	if err := d.ensureCallLogColumns(); err != nil {
		return err
	}
	if err := d.ensureColumns("pager_log", []columnAdd{
		{"protocol", `ALTER TABLE pager_log ADD COLUMN protocol TEXT NOT NULL DEFAULT 'pocsag'`},
	}); err != nil {
		return err
	}
	// fleetsync_log gained the decoding channel's identity after v1.1.5
	// (#1184): a database created by the first FleetSync release lacks
	// both columns.
	if err := d.ensureColumns("fleetsync_log", []columnAdd{
		{"serial", `ALTER TABLE fleetsync_log ADD COLUMN serial TEXT NOT NULL DEFAULT ''`},
		{"frequency_hz", `ALTER TABLE fleetsync_log ADD COLUMN frequency_hz INTEGER NOT NULL DEFAULT 0`},
	}); err != nil {
		return err
	}
	// mdc1200_log gained the same channel identity when MDC1200 learned to
	// decode on scanner.conventional channels (#1220): one scanner SDR hops
	// between channels, so a burst needs its frequency to be attributable.
	if err := d.ensureColumns("mdc1200_log", []columnAdd{
		{"serial", `ALTER TABLE mdc1200_log ADD COLUMN serial TEXT NOT NULL DEFAULT ''`},
		{"frequency_hz", `ALTER TABLE mdc1200_log ADD COLUMN frequency_hz INTEGER NOT NULL DEFAULT 0`},
	}); err != nil {
		return err
	}
	// call_recordings gained the partial-recording marker (#1288) and then
	// the per-segment talker: a database created before either lacks the
	// column.
	if err := d.ensureColumns("call_recordings", []columnAdd{
		{"iq_lost_chunks", `ALTER TABLE call_recordings ADD COLUMN iq_lost_chunks INTEGER NOT NULL DEFAULT 0`},
		{"source_id", `ALTER TABLE call_recordings ADD COLUMN source_id INTEGER NOT NULL DEFAULT 0`},
	}); err != nil {
		return err
	}
	// The history filter looks a radio up by the files it was heard in
	// (#1379). Created here, not in the schema block: on a database written
	// before the column existed that block runs first, and an index on a
	// missing column would fail the open.
	if _, err := d.sql.Exec(`CREATE INDEX IF NOT EXISTS idx_call_recordings_source ON call_recordings(source_id)`); err != nil {
		return fmt.Errorf("storage: index call_recordings.source_id: %w", err)
	}
	// Stamp the current schema version; future migrations check this
	// row before running.
	_, _ = d.sql.Exec(`INSERT OR IGNORE INTO schema_version(version) VALUES (2)`)
	// A repair that cannot run (the database is locked by another process,
	// or read-only) must not stop the database from opening: nothing
	// depends on it, and it is tried again at the next open.
	d.repairedEncrypted, d.repairErr = d.repairEncryptedEndRows()
	return nil
}

// callLogEncryptedRepairVersion is the schema_version row that records
// that repairEncryptedEndRows has run on a database.
const callLogEncryptedRepairVersion = 3

// repairEncryptedEndRows marks as encrypted the call_log rows stored with
// end_reason 'encrypted' beside encrypted = 0 (issue #1475), and returns
// how many it changed. Only the engine's encrypted-call policy writes that
// reason, on a call it knows to be encrypted, so every such row was an
// encrypted call. The engine no longer publishes such a call end; this
// corrects the rows an earlier build left behind.
//
// The update has to scan the table (about a quarter of a second per
// million rows on a desktop), so it runs once per database and a
// schema_version row records that. A database later written by an older
// build is not repaired again.
func (d *DB) repairEncryptedEndRows() (int64, error) {
	fail := func(err error) (int64, error) {
		return 0, fmt.Errorf("storage: repair call_log encrypted flag: %w", err)
	}
	var done int
	if err := d.sql.QueryRow(`SELECT COUNT(*) FROM schema_version WHERE version = ?`,
		callLogEncryptedRepairVersion).Scan(&done); err != nil {
		return fail(err)
	}
	if done > 0 {
		return 0, nil
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE call_log SET encrypted = 1 WHERE end_reason = 'encrypted' AND encrypted = 0`)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO schema_version(version) VALUES (?)`,
		callLogEncryptedRepairVersion); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ensureCallLogColumns adds call_log columns introduced after the
// initial schema. CREATE TABLE IF NOT EXISTS never alters an existing
// table, so a database created by an earlier GopherTrunk keeps the old
// column set; this brings it forward. It is idempotent — columns
// already present (fresh databases, repeat opens) are skipped — so it
// needs no schema-version gate.
func (d *DB) ensureCallLogColumns() error {
	rows, err := d.sql.Query(`PRAGMA table_info(call_log)`)
	if err != nil {
		return fmt.Errorf("storage: inspect call_log: %w", err)
	}
	have := make(map[string]bool)
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return fmt.Errorf("storage: inspect call_log: %w", err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("storage: inspect call_log: %w", err)
	}
	rows.Close()

	adds := []struct{ name, ddl string }{
		{"algorithm_id", `ALTER TABLE call_log ADD COLUMN algorithm_id INTEGER NOT NULL DEFAULT 0`},
		{"key_id", `ALTER TABLE call_log ADD COLUMN key_id INTEGER NOT NULL DEFAULT 0`},
		{"timeslot", `ALTER TABLE call_log ADD COLUMN timeslot INTEGER NOT NULL DEFAULT 0`},
		{"priority", `ALTER TABLE call_log ADD COLUMN priority INTEGER NOT NULL DEFAULT 0`},
		{"source_alpha", `ALTER TABLE call_log ADD COLUMN source_alpha TEXT`},
		// Nullable (no DEFAULT) so a row with no measurement reads NULL —
		// "unset" is distinct from a legitimate 0 dBFS reading.
		{"signal_dbfs", `ALTER TABLE call_log ADD COLUMN signal_dbfs REAL`},
		// Demod quality (EVM % / SNR dB), likewise nullable — NULL when the
		// call's chain fed no demod taps (every protocol but P25 Phase 1).
		{"evm_pct", `ALTER TABLE call_log ADD COLUMN evm_pct REAL`},
		{"snr_db", `ALTER TABLE call_log ADD COLUMN snr_db REAL`},
		{"individual", `ALTER TABLE call_log ADD COLUMN individual INTEGER NOT NULL DEFAULT 0`},
		// Absolute path of the finished recording (WAV), stamped from the
		// recorder's KindCallComplete event. NULL until (and unless) the call
		// was recorded, so a non-recording daemon leaves it unset.
		{"recording_path", `ALTER TABLE call_log ADD COLUMN recording_path TEXT`},
		// Speech-to-text of the call's recording(s), from the transcription
		// backend; NULL until (and unless) transcribed. Segments append.
		{"transcript", `ALTER TABLE call_log ADD COLUMN transcript TEXT`},
	}
	for _, a := range adds {
		if have[a.name] {
			continue
		}
		if _, err := d.sql.Exec(a.ddl); err != nil {
			return fmt.Errorf("storage: add call_log.%s: %w", a.name, err)
		}
	}
	return nil
}

// columnAdd pairs a column name with the ALTER TABLE that introduces
// it, for ensureColumns.
type columnAdd struct{ name, ddl string }

// ensureColumns brings an existing table forward with columns added
// after its initial schema. CREATE TABLE IF NOT EXISTS never alters an
// existing table, so a database created by an earlier GopherTrunk
// keeps the old column set; this adds any missing columns. Idempotent
// — present columns are skipped — so it needs no schema-version gate.
func (d *DB) ensureColumns(table string, adds []columnAdd) error {
	rows, err := d.sql.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return fmt.Errorf("storage: inspect %s: %w", table, err)
	}
	have := make(map[string]bool)
	for rows.Next() {
		var (
			cid, notnull, pk int
			name, ctype      string
			dflt             sql.NullString
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return fmt.Errorf("storage: inspect %s: %w", table, err)
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("storage: inspect %s: %w", table, err)
	}
	rows.Close()
	for _, a := range adds {
		if have[a.name] {
			continue
		}
		if _, err := d.sql.Exec(a.ddl); err != nil {
			return fmt.Errorf("storage: add %s.%s: %w", table, a.name, err)
		}
	}
	return nil
}
