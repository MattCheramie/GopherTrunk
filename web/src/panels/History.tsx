import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { api } from "../api/client";
import { writes } from "../api/write";
import { Column, DataTable } from "../components/DataTable";
import { ConfirmModal } from "../components/ConfirmModal";
import { DetailField, DetailModal } from "../components/DetailModal";
import { RIDLink } from "../components/RIDLink";
import { RecordingPlayer } from "../components/RecordingPlayer";
import { CallHealth } from "../components/SignalHealth";
import { PageHeader } from "../components/ui/PageHeader";
import type { CallRow } from "../api/types";
import { formatP25Algorithm, formatP25KeyID } from "../api/p25Algorithm";
import { formatLocalDateTime } from "../lib/formatTime";
import {
  selectCanMutate,
  selectClientConfig,
  useShared,
} from "../store/shared";

// HISTORY_POLL_MS is the fallback refresh cadence while the tab is visible.
// The primary trigger is the live event feed (a call.end below); the poll
// covers a dropped SSE/WS connection so the table can never quietly freeze.
const HISTORY_POLL_MS = 30_000;
// HISTORY_REFRESH_DELAY_MS is how long after a call.end the refetch waits, so
// the recorder's call.complete (has_recording) has landed on the row first.
const HISTORY_REFRESH_DELAY_MS = 1_500;
// Auto-play-next is remembered per browser, like the recording speed.
const AUTOPLAY_NEXT_KEY = "gt.history.autoplayNext";

type HistoryFilter = {
  limit?: number;
  system?: string;
  group_id?: number;
  source_id?: number;
  // Free-text search (alias / system / protocol substring, or an exact
  // talkgroup / RID when numeric), a date range and flag filters — the
  // search every call-playback front end offers.
  q?: string;
  since?: string;
  until?: string;
  encrypted?: boolean;
  emergency?: boolean;
};

// toRFC3339 turns a <input type="datetime-local"> value (local wall clock,
// no offset) into the RFC3339 instant the daemon's since/until expect.
function toRFC3339(local: string): string | undefined {
  if (!local) return undefined;
  const d = new Date(local);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

// selectLastCallEnd picks the timestamp of the newest call.end in the live
// feed — a primitive, so the zustand subscription only re-renders on a new
// call ending, not on every event.
function selectLastCallEnd(s: { events: { kind: string; timestamp: string }[] }) {
  for (let i = s.events.length - 1; i >= 0; i--) {
    if (s.events[i].kind === "call.end") return s.events[i].timestamp;
  }
  return null;
}

// callRadios lists the radios to show for a call: every radio heard in it
// when the daemon reports more than one (talkers), else its one source.
// source_id alone is the call's LAST talker, so showing only that hid the
// radio that opened a call another radio answered (#1379).
function callRadios(r: CallRow): number[] {
  if (r.talkers && r.talkers.length > 0) return r.talkers;
  return r.source_id ? [r.source_id] : [];
}

// CallRadios renders a call's radios in the order they spoke, each a link to
// its Radio IDs page. The row carries an alias only for its last talker
// (source_alpha); the others show their ID.
function CallRadios({ call, className }: { call: CallRow; className?: string }) {
  const radios = callRadios(call);
  return (
    <>
      {radios.map((rid, i) => (
        <span key={rid}>
          {i > 0 && <span className="text-muted">, </span>}
          <RIDLink
            rid={rid}
            alias={rid === call.source_id ? call.source_alpha : undefined}
            className={className}
          />
        </span>
      ))}
    </>
  );
}

// History reads /api/v1/calls/history with the same filter shape the
// daemon accepts: limit, system, group_id, source_id. The response envelope is
// {"calls":[...]} — reading any other key yields a silently empty table.
//
// The table is LIVE: it refetches shortly after every call.end in the event
// feed and on a slow visible-tab poll. It used to fetch exactly once per
// filter change, so the operator had to reload the page to see new calls
// (the "history updates too slow / stops reflecting latest calls" report —
// though most of that report was the UTC rendering, see formatLocalDateTime).
export function History() {
  const cfg = useShared(selectClientConfig);
  const canMutate = useShared(selectCanMutate);
  const setGlobalError = useShared((s) => s.setError);
  const notify = useShared((s) => s.notify);
  const lastCallEnd = useShared(selectLastCallEnd);
  // Bumped to refetch with the same filter (live refresh / poll).
  const [refreshTick, setRefreshTick] = useState(0);

  const [rows, setRows] = useState<CallRow[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirmSweep, setConfirmSweep] = useState(false);

  // Cross-links from Talkgroups / Systems / Radio IDs seed the filter via
  // query params (?system=, ?group_id=, ?source_id=) so "view this TG's /
  // system's / radio's calls" lands here pre-filtered — the cross-selection
  // trunking operators expect.
  const [searchParams] = useSearchParams();
  const initSystem = searchParams.get("system") ?? "";
  const initGroup = searchParams.get("group_id") ?? "";
  const initSource = searchParams.get("source_id") ?? "";

  // Form fields kept separate from the "submitted" filter object so
  // typing into the inputs doesn't trigger a fetch on every keystroke.
  const [limitInput, setLimitInput] = useState("200");
  const [systemInput, setSystemInput] = useState(initSystem);
  const [groupInput, setGroupInput] = useState(initGroup);
  const [sourceInput, setSourceInput] = useState(initSource);
  const [searchInput, setSearchInput] = useState(searchParams.get("q") ?? "");
  const [sinceInput, setSinceInput] = useState("");
  const [untilInput, setUntilInput] = useState("");
  // "" = any | "encrypted" | "clear" | "emergency"
  const [flagInput, setFlagInput] = useState("");
  const [exporting, setExporting] = useState(false);
  const [filter, setFilter] = useState<HistoryFilter>(() => {
    const f: HistoryFilter = { limit: 200 };
    if (initSystem) f.system = initSystem;
    const g = parseInt(initGroup, 10);
    if (Number.isFinite(g)) f.group_id = g;
    const src = parseInt(initSource, 10);
    if (Number.isFinite(src)) f.source_id = src;
    const q = searchParams.get("q");
    if (q) f.q = q;
    return f;
  });

  const [selected, setSelected] = useState<CallRow | null>(null);
  // The table's current filtered + sorted rows, so previous/next follows the
  // same view the operator is looking at (including the table search box).
  const [navRows, setNavRows] = useState<CallRow[]>([]);
  const [autoPlayNext, setAutoPlayNext] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(AUTOPLAY_NEXT_KEY) === "1";
    } catch {
      return false;
    }
  });
  // Set only for a call reached by previous/next while auto-play is on, so a
  // plain row click never starts audio by surprise.
  const [autoPlayId, setAutoPlayId] = useState<number | null>(null);

  useEffect(() => {
    try {
      window.localStorage.setItem(AUTOPLAY_NEXT_KEY, autoPlayNext ? "1" : "0");
    } catch {
      // private mode: the toggle stays per-mount
    }
  }, [autoPlayNext]);

  // A refetch with the SAME filter (live refresh / poll) is silent: the
  // rows stay on screen and the header's "loading…" doesn't flash every
  // 30 s. Only a filter change shows the loading state.
  const fetchedFilter = useRef<HistoryFilter | null>(null);
  useEffect(() => {
    let cancel = false;
    const silent = fetchedFilter.current === filter;
    fetchedFilter.current = filter;
    if (!silent) setLoading(true);
    setError(null);
    api
      .history(cfg, filter)
      .then((data) => {
        if (cancel) return;
        setRows(data);
      })
      .catch((e: unknown) => {
        if (cancel) return;
        setError(e instanceof Error ? e.message : "history fetch failed");
      })
      .finally(() => {
        if (!cancel) setLoading(false);
      });
    return () => {
      cancel = true;
    };
  }, [cfg, filter, refreshTick]);

  // Live refresh: a call.end in the event feed means a new row (or a row that
  // just gained its duration / recording). Debounced past the recorder's
  // call.complete so has_recording is right on the first paint. The feed
  // usually already holds a call.end when the panel mounts — that one is not
  // news, skip it.
  const seenCallEnd = useRef(lastCallEnd);
  useEffect(() => {
    if (lastCallEnd === null || lastCallEnd === seenCallEnd.current) return;
    seenCallEnd.current = lastCallEnd;
    const t = window.setTimeout(
      () => setRefreshTick((n) => n + 1),
      HISTORY_REFRESH_DELAY_MS,
    );
    return () => window.clearTimeout(t);
  }, [lastCallEnd]);

  // Fallback poll while the tab is visible (covers a dropped event stream).
  useEffect(() => {
    const t = window.setInterval(() => {
      if (document.visibilityState === "visible") {
        setRefreshTick((n) => n + 1);
      }
    }, HISTORY_POLL_MS);
    return () => window.clearInterval(t);
  }, []);

  function applyFilter(e: React.FormEvent) {
    e.preventDefault();
    const next: HistoryFilter = {};
    const lim = parseInt(limitInput, 10);
    if (Number.isFinite(lim) && lim > 0) next.limit = lim;
    if (systemInput.trim()) next.system = systemInput.trim();
    const gid = parseInt(groupInput, 10);
    if (Number.isFinite(gid)) next.group_id = gid;
    const src = parseInt(sourceInput, 10);
    if (Number.isFinite(src)) next.source_id = src;
    if (searchInput.trim()) next.q = searchInput.trim();
    const since = toRFC3339(sinceInput);
    if (since) next.since = since;
    const until = toRFC3339(untilInput);
    if (until) next.until = until;
    if (flagInput === "encrypted") next.encrypted = true;
    if (flagInput === "clear") next.encrypted = false;
    if (flagInput === "emergency") next.emergency = true;
    setFilter(next);
  }

  function clearFilter() {
    setLimitInput("200");
    setSystemInput("");
    setGroupInput("");
    setSourceInput("");
    setSearchInput("");
    setSinceInput("");
    setUntilInput("");
    setFlagInput("");
    setFilter({ limit: 200 });
  }

  // Export the CURRENT filter as CSV (the daemon renders ?format=csv). The
  // blob round-trip is what lets the bearer token ride along; a bare link
  // could not carry it.
  async function exportCSV() {
    setExporting(true);
    try {
      const blob = await api.historyCSV(cfg, { ...filter, limit: filter.limit ?? 1000 });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `gophertrunk-calls-${new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-")}.csv`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      notify("success", `Exported ${rows.length} call${rows.length === 1 ? "" : "s"} as CSV`);
    } catch (e) {
      setError(e instanceof Error ? e.message : "history export failed");
    } finally {
      setExporting(false);
    }
  }

  const columns: Column<CallRow>[] = useMemo(
    () => [
      {
        key: "started",
        header: "Started",
        render: (r) => (
          <span className="font-mono text-xs text-muted whitespace-nowrap">
            {formatLocalDateTime(r.started_at)}
          </span>
        ),
        sort: (a, b) => a.started_at.localeCompare(b.started_at),
      },
      {
        key: "tg",
        header: "TG",
        render: (r) =>
          r.individual ? (
            // Individual (unit-to-unit) call: group_id is a target radio's SSI,
            // not a talkgroup — label it as a radio ID so it is never read as a TG.
            <span className="font-mono text-muted" title="Individual (unit-to-unit) call — this is a radio ID, not a talkgroup">
              →{r.group_id}
            </span>
          ) : (
            <span className="font-mono text-accent">{r.group_id}</span>
          ),
        sort: (a, b) => a.group_id - b.group_id,
      },
      {
        key: "alpha",
        header: "Alpha tag",
        render: (r) => (
          <span className="font-medium">
            {r.talkgroup_alpha ?? <em className="text-muted">—</em>}
          </span>
        ),
        sort: (a, b) =>
          (a.talkgroup_alpha ?? "").localeCompare(b.talkgroup_alpha ?? ""),
      },
      {
        // The transmitting radio, alias-resolved when known — "who was
        // talking", scannable in the row rather than hidden in the modal.
        key: "source",
        header: "Source",
        render: (r) =>
          callRadios(r).length > 0 ? (
            <CallRadios call={r} className="text-xs text-accent hover:underline" />
          ) : (
            <span className="text-muted text-xs">—</span>
          ),
        sort: (a, b) =>
          (a.source_alpha ?? String(a.source_id ?? "")).localeCompare(
            b.source_alpha ?? String(b.source_id ?? ""),
          ),
        className: "hidden md:table-cell",
        headerClassName: "hidden md:table-cell",
      },
      {
        key: "system",
        header: "System",
        render: (r) => <span className="text-xs">{r.system}</span>,
        sort: (a, b) => a.system.localeCompare(b.system),
        className: "hidden lg:table-cell",
        headerClassName: "hidden lg:table-cell",
      },
      {
        key: "transcript",
        header: "Transcript",
        render: (r) =>
          r.transcript ? (
            <span className="text-xs italic" title={r.transcript}>
              {r.transcript.length > 80 ? r.transcript.slice(0, 80) + "…" : r.transcript}
            </span>
          ) : (
            <span className="text-muted text-xs">—</span>
          ),
        sort: (a, b) => (a.transcript ?? "").localeCompare(b.transcript ?? ""),
      },
      {
        // Per-call decode health from the figures the daemon already stamps on
        // the call (SNR / EVM / level). Lets an operator judge a recording's
        // quality without opening a scope.
        key: "signal",
        header: "Signal",
        render: (r) => (
          <CallHealth
            evmPct={r.evm_pct}
            snrDb={r.snr_db}
            signalDbfs={r.signal_dbfs}
          />
        ),
        className: "hidden lg:table-cell",
        headerClassName: "hidden lg:table-cell",
      },
      {
        key: "duration",
        header: "Duration",
        render: (r) => (
          <span className="font-mono text-xs tabular-nums">
            {formatDuration(r.duration_ms)}
          </span>
        ),
        sort: (a, b) => (a.duration_ms ?? 0) - (b.duration_ms ?? 0),
      },
      {
        key: "flags",
        header: "",
        render: (r) => (
          <div className="flex flex-wrap gap-1">
            {r.encrypted && (
              <span
                className="pill-warn"
                title={
                  r.algorithm_id != null && r.algorithm_id !== 0
                    ? `${formatP25Algorithm(r.algorithm_id)} key ${formatP25KeyID(r.key_id ?? 0)}`
                    : "encryption metadata not captured"
                }
              >
                {r.algorithm_id != null && r.algorithm_id !== 0
                  ? `enc ${formatP25Algorithm(r.algorithm_id)}`
                  : "enc"}
              </span>
            )}
            {r.emergency && <span className="pill-err">emerg</span>}
            {r.data_call && <span className="pill">data</span>}
            {r.individual && (
              <span className="pill" title="Unit-to-unit / private call (not a talkgroup)">
                individual
              </span>
            )}
            {r.has_recording && (
              <span className="pill-ok" title="A recording is available — open the call to play it">
                ▶ rec
              </span>
            )}
          </div>
        ),
      },
    ],
    [],
  );

  const searchAccessor = useCallback(
    (r: CallRow) =>
      [r.group_id, r.talkgroup_alpha, r.system, ...callRadios(r)]
        .filter(Boolean)
        .join(" "),
    [],
  );

  // Previous/next follow call TIME, not the table's display order: Next is
  // the immediate future call and Previous the immediate past call, no matter
  // whether the table is sorted ascending or descending. The table's filtered
  // set is still the source, so the table search box narrows the run.
  const chronoRows = useMemo(() => {
    const list = navRows.length > 0 ? navRows : rows;
    return [...list].sort((a, b) => {
      const ta = Date.parse(a.started_at);
      const tb = Date.parse(b.started_at);
      if (Number.isFinite(ta) && Number.isFinite(tb) && ta !== tb) return ta - tb;
      return a.id - b.id;
    });
  }, [navRows, rows]);
  const selectedIndex = selected
    ? chronoRows.findIndex((r) => r.id === selected.id)
    : -1;
  const prevRow = selectedIndex > 0 ? chronoRows[selectedIndex - 1] : null;
  const nextRow =
    selectedIndex >= 0 && selectedIndex < chronoRows.length - 1
      ? chronoRows[selectedIndex + 1]
      : null;

  function selectCall(row: CallRow, autoplay: boolean) {
    setSelected(row);
    setAutoPlayId(autoplay ? row.id : null);
  }

  function goPrev() {
    if (prevRow) selectCall(prevRow, autoPlayNext);
  }

  function goNext() {
    if (nextRow) selectCall(nextRow, autoPlayNext);
  }

  // Auto-play-next skips calls without a recording: there is nothing to play
  // on those, so stopping there would end the run.
  function goNextPlayable() {
    if (selectedIndex < 0) return;
    for (let i = selectedIndex + 1; i < chronoRows.length; i++) {
      if (chronoRows[i].has_recording) {
        selectCall(chronoRows[i], true);
        return;
      }
    }
  }

  return (
    <div className="space-y-3">
      <PageHeader
        title="Call history"
        actions={
          <>
            <span className="text-xs text-muted">
              {loading
                ? "loading…"
                : `${rows.length} row${rows.length === 1 ? "" : "s"}`}
            </span>
            {canMutate && (
              <button
                className="btn-ghost text-xs"
                onClick={() => setConfirmSweep(true)}
              >
                Sweep retention
              </button>
            )}
          </>
        }
      />

      <form
        onSubmit={applyFilter}
        className="panel p-3 grid grid-cols-2 sm:grid-cols-5 gap-2 items-end"
      >
        <label className="text-xs space-y-1 col-span-2">
          <span className="text-muted uppercase tracking-wider">Search</span>
          <input
            type="search"
            className="input w-full"
            placeholder="alias, system, protocol, TG, RID or transcript text"
            value={searchInput}
            onChange={(e) => setSearchInput(e.target.value)}
            aria-label="Search calls"
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">From</span>
          <input
            type="datetime-local"
            className="input w-full"
            value={sinceInput}
            onChange={(e) => setSinceInput(e.target.value)}
            aria-label="From"
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">To</span>
          <input
            type="datetime-local"
            className="input w-full"
            value={untilInput}
            onChange={(e) => setUntilInput(e.target.value)}
            aria-label="To"
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Flags</span>
          <select
            className="input w-full"
            value={flagInput}
            onChange={(e) => setFlagInput(e.target.value)}
            aria-label="Flags"
          >
            <option value="">Any</option>
            <option value="encrypted">Encrypted only</option>
            <option value="clear">Clear only</option>
            <option value="emergency">Emergency only</option>
          </select>
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Limit</span>
          <input
            type="number"
            min={1}
            max={5000}
            className="input w-full"
            value={limitInput}
            onChange={(e) => setLimitInput(e.target.value)}
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">System</span>
          <input
            type="text"
            className="input w-full"
            placeholder="name"
            value={systemInput}
            onChange={(e) => setSystemInput(e.target.value)}
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Group ID</span>
          <input
            type="number"
            min={0}
            className="input w-full"
            placeholder="e.g. 1001"
            value={groupInput}
            onChange={(e) => setGroupInput(e.target.value)}
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Source RID</span>
          <input
            type="number"
            min={0}
            className="input w-full"
            placeholder="radio id"
            value={sourceInput}
            onChange={(e) => setSourceInput(e.target.value)}
          />
        </label>
        <div className="flex gap-2 col-span-2 sm:col-span-1">
          <button type="submit" className="btn-primary flex-1">
            Apply
          </button>
          <button
            type="button"
            className="btn-ghost"
            onClick={clearFilter}
          >
            Clear
          </button>
          <button
            type="button"
            className="btn-ghost"
            onClick={exportCSV}
            disabled={exporting || rows.length === 0}
            title="Download the current filter as CSV"
          >
            {exporting ? "Exporting…" : "CSV"}
          </button>
        </div>
      </form>

      {error && (
        <p className="text-sm text-err" role="alert">
          {error}
        </p>
      )}

      <DataTable
        rows={rows}
        columns={columns}
        rowKey={(r) => String(r.id)}
        defaultSortKey="started"
        defaultSortDirection="desc"
        loading={loading}
        pageSize={50}
        searchable
        searchAccessor={searchAccessor}
        searchPlaceholder="Search loaded calls…"
        onSortedRowsChange={setNavRows}
        onRowClick={(r) => {
          setSelected(r);
          setAutoPlayId(null);
        }}
        emptyMessage="No calls in the daemon's call log for this filter."
      />

      {selected && (
        <DetailModal
          title={selected.talkgroup_alpha || `TG ${selected.group_id}`}
          subtitle={`${selected.system} · ${selected.protocol}`}
          onClose={() => {
            setSelected(null);
            setAutoPlayId(null);
          }}
        >
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="btn-ghost !min-h-0 !py-1 text-xs"
              onClick={goPrev}
              disabled={!prevRow}
              title="Previous call in the current filter"
            >
              ← Previous
            </button>
            <button
              type="button"
              className="btn-ghost !min-h-0 !py-1 text-xs"
              onClick={goNext}
              disabled={!nextRow}
              title="Next call in the current filter"
            >
              Next →
            </button>
            <span
              className="text-xs text-muted"
              title="Chronological position in the current filter"
            >
              {selectedIndex >= 0
                ? `${selectedIndex + 1} / ${chronoRows.length}`
                : `${chronoRows.length} call${chronoRows.length === 1 ? "" : "s"}`}
            </span>
            <label className="ml-auto flex items-center gap-1 text-xs text-muted">
              <input
                type="checkbox"
                checked={autoPlayNext}
                onChange={(e) => setAutoPlayNext(e.target.checked)}
              />
              Auto-play next
            </label>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <DetailField label="Row ID" mono value={selected.id} />
            <DetailField label="TGID" mono value={selected.group_id} />
            <DetailField
              label={callRadios(selected).length > 1 ? "Sources" : "Source"}
              mono
              value={callRadios(selected).length > 0 ? <CallRadios call={selected} /> : null}
            />
            <DetailField
              label="Frequency"
              mono
              value={formatHz(selected.frequency_hz)}
            />
          </div>
          {(selected.snr_db != null ||
            selected.evm_pct != null ||
            selected.signal_dbfs != null) && (
            <div>
              <p className="text-xs uppercase tracking-wider text-muted mb-1">
                Signal
              </p>
              <CallHealth
                evmPct={selected.evm_pct}
                snrDb={selected.snr_db}
                signalDbfs={selected.signal_dbfs}
              />
            </div>
          )}
          <div className="grid grid-cols-2 gap-3">
            <DetailField
              label="Started"
              mono
              value={formatLocalDateTime(selected.started_at)}
            />
            <DetailField
              label="Ended"
              mono
              value={
                selected.ended_at
                  ? formatLocalDateTime(selected.ended_at)
                  : null
              }
            />
            <DetailField
              label="Duration"
              mono
              value={formatDuration(selected.duration_ms)}
            />
            <DetailField label="End reason" value={selected.end_reason} />
            {selected.transcript && (
              <DetailField label="Transcript" value={selected.transcript} />
            )}
          </div>
          <div className="grid grid-cols-3 gap-3">
            <DetailField
              label="Encrypted"
              value={selected.encrypted ? "yes" : "no"}
            />
            <DetailField
              label="Emergency"
              value={selected.emergency ? "yes" : "no"}
            />
            <DetailField
              label="Data"
              value={selected.data_call ? "yes" : "no"}
            />
          </div>
          {selected.encrypted && (
            <div className="grid grid-cols-2 gap-3">
              <DetailField
                label="Algorithm"
                mono
                value={
                  selected.algorithm_id != null && selected.algorithm_id !== 0
                    ? formatP25Algorithm(selected.algorithm_id)
                    : "not captured"
                }
              />
              <DetailField
                label="Key ID"
                mono
                value={
                  selected.key_id != null && selected.key_id !== 0
                    ? formatP25KeyID(selected.key_id)
                    : "not captured"
                }
              />
            </div>
          )}
          <DetailField
            label="Device"
            mono
            value={selected.device_serial ?? null}
          />
          {selected.has_recording && (
            <div>
              <p className="text-xs uppercase tracking-wider text-muted mb-1">
                Recording
              </p>
              <RecordingPlayer
                cfg={cfg}
                callId={selected.id}
                autoPlay={autoPlayId === selected.id}
                onEnded={autoPlayNext ? goNextPlayable : undefined}
              />
            </div>
          )}
        </DetailModal>
      )}

      {confirmSweep && (
        <ConfirmModal
          title="Run retention sweep?"
          message="Apply the daemon's storage.retention_days policy now — older call rows and WAV files are deleted."
          confirmLabel="Sweep"
          destructive
          onConfirm={async () => {
            try {
              await writes.sweepRetention(cfg);
              // Refresh the current view so the user sees the result.
              const fresh = await api.history(cfg, filter);
              setRows(fresh);
              notify("success", "Retention sweep complete");
            } catch (e: unknown) {
              setGlobalError(
                e instanceof Error ? e.message : "retention sweep failed",
              );
              throw e;
            }
            setConfirmSweep(false);
          }}
          onCancel={() => setConfirmSweep(false)}
        />
      )}
    </div>
  );
}

function formatDuration(ms?: number): string {
  if (ms == null || !Number.isFinite(ms)) return "—";
  const seconds = Math.floor(ms / 1000);
  const m = Math.floor(seconds / 60);
  const s = seconds % 60;
  return `${m}:${s.toString().padStart(2, "0")}`;
}

function formatHz(hz: number): string {
  if (!Number.isFinite(hz)) return "—";
  if (hz >= 1_000_000) return `${(hz / 1_000_000).toFixed(4)} MHz`;
  if (hz >= 1_000) return `${(hz / 1_000).toFixed(3)} kHz`;
  return `${hz} Hz`;
}
