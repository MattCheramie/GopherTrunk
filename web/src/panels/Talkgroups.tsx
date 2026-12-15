import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import { writes } from "../api/write";
import { Column, DataTable } from "../components/DataTable";
import { DetailField, DetailModal } from "../components/DetailModal";
import { NameField } from "../components/NameField";
import { labelExportURL } from "../api/labels";
import { StaleIndicator } from "../components/ui/StaleIndicator";
import { PageHeader } from "../components/ui/PageHeader";
import { Badge } from "../components/ui/Badge";
import type { TalkgroupDTO } from "../api/types";
import { useDataPoll } from "../hooks/useDataPoll";
import {
  selectCanMutate,
  selectClientConfig,
  useShared,
} from "../store/shared";

const POLL_INTERVAL_MS = 15_000;

// A talkgroup is a system's talkgroup: two systems can use one number for
// two different talkgroups, so a row is named by its system AND its id
// (issue #1510). A row without a system applies to every system.
function sameTalkgroup(a: TalkgroupDTO, b: TalkgroupDTO): boolean {
  return a.id === b.id && (a.system ?? "") === (b.system ?? "");
}

function talkgroupLabel(r: TalkgroupDTO): string {
  return r.system ? `${r.system} TG ${r.id}` : `TG ${r.id}`;
}

// Mutations (PATCH /api/v1/talkgroups/{id}) are gated on the daemon's
// write capability: naming fields persist to the labels table, while
// priority / lockout / scan stay in the daemon's memory until restart.
export function Talkgroups() {
  const cfg = useShared(selectClientConfig);
  const canMutate = useShared(selectCanMutate);
  const setError = useShared((s) => s.setError);
  const notify = useShared((s) => s.notify);
  const talkgroups = useShared((s) => s.talkgroups);
  const setTalkgroups = useShared((s) => s.setTalkgroups);
  const [selected, setSelected] = useState<TalkgroupDTO | null>(null);
  const [busy, setBusy] = useState(false);
  const [hideDiscovered, setHideDiscovered] = useState(false);

  const { stale, lastUpdated } = useDataPoll({
    fetcher: () => api.talkgroups(cfg),
    onData: setTalkgroups,
    intervalMs: POLL_INTERVAL_MS,
    resetKey: cfg.baseURL,
  });

  async function patch(
    row: TalkgroupDTO,
    body: {
      alpha_tag?: string;
      description?: string;
      priority?: number;
      lockout?: boolean;
      scan?: boolean;
    },
  ) {
    setBusy(true);
    try {
      // The row's system goes with the edit, so a number two systems use
      // changes only this system's talkgroup (the daemon refuses a bare id
      // that more than one system has). A row with no system is the record
      // every system shares, named by an empty ?system=.
      const updated = await writes.updateTalkgroup(cfg, row.id, body, row.system ?? "");
      // Optimistically merge the response into the local list and
      // selected detail so the UI updates without waiting for the poll.
      setTalkgroups(
        talkgroups.map((t) => (sameTalkgroup(t, row) ? { ...t, ...updated } : t)),
      );
      setSelected((s) => (s && sameTalkgroup(s, row) ? { ...s, ...updated } : s));
      notify("success", `Updated ${talkgroupLabel(row)}`);
    } catch (e: unknown) {
      setError(
        e instanceof Error ? e.message : "talkgroup update failed",
      );
    } finally {
      setBusy(false);
    }
  }

  async function scanAction(label: string, fn: () => Promise<unknown>) {
    setBusy(true);
    try {
      await fn();
      notify("success", `Scanner: ${label}`);
    } catch (e) {
      setError(e instanceof Error ? e.message : `${label} failed`);
    } finally {
      setBusy(false);
    }
  }

  const columns: Column<TalkgroupDTO>[] = useMemo(
    () => [
      {
        key: "id",
        header: "ID",
        render: (r) => <span className="font-mono">{r.id}</span>,
        sort: (a, b) => a.id - b.id,
      },
      {
        key: "system",
        header: "System",
        render: (r) =>
          r.system ? (
            <span className="text-xs">{r.system}</span>
          ) : (
            <em className="text-xs text-muted">every system</em>
          ),
        sort: (a, b) => (a.system ?? "").localeCompare(b.system ?? ""),
        className: "hidden md:table-cell",
        headerClassName: "hidden md:table-cell",
      },
      {
        key: "alpha",
        header: "Alpha tag",
        render: (r) => (
          <span className="font-medium">{r.alpha_tag ?? <em className="text-muted">—</em>}</span>
        ),
        sort: (a, b) =>
          (a.alpha_tag ?? "").localeCompare(b.alpha_tag ?? ""),
      },
      {
        key: "group",
        header: "Group",
        render: (r) => <span className="text-xs">{r.group ?? "—"}</span>,
        sort: (a, b) => (a.group ?? "").localeCompare(b.group ?? ""),
        className: "hidden md:table-cell",
        headerClassName: "hidden md:table-cell",
      },
      {
        key: "priority",
        header: "Pri",
        render: (r) => (
          <span className="font-mono text-xs">{r.priority ?? "—"}</span>
        ),
        sort: (a, b) => (a.priority ?? 99) - (b.priority ?? 99),
      },
      {
        key: "flags",
        header: "Flags",
        render: (r) => (
          <div className="flex flex-wrap gap-1">
            {r.scan && <Badge tone="ok">scan</Badge>}
            {r.lockout && <Badge tone="err">lock</Badge>}
            {r.priority != null && r.priority > 0 && (
              <Badge tone="warn">pri</Badge>
            )}
            {r.discovered && <Badge tone="neutral">discovered</Badge>}
          </div>
        ),
      },
    ],
    [],
  );

  // Auto-discovered entries self-populate from the air; the operator can hide
  // them to collapse phantom radio-ID leaks that slipped past the backend
  // known-radio filter. Curated entries are always shown.
  const discoveredCount = useMemo(
    () => talkgroups.filter((t) => t.discovered).length,
    [talkgroups],
  );
  const visibleTalkgroups = useMemo(
    () => (hideDiscovered ? talkgroups.filter((t) => !t.discovered) : talkgroups),
    [talkgroups, hideDiscovered],
  );

  return (
    <div className="space-y-3">
      <PageHeader
        title="Talkgroups"
        actions={
          <>
            <StaleIndicator stale={stale} lastUpdated={lastUpdated} />
            {discoveredCount > 0 && (
              <label className="flex items-center gap-1 text-xs text-muted">
                <input
                  type="checkbox"
                  checked={hideDiscovered}
                  onChange={(e) => setHideDiscovered(e.target.checked)}
                />
                Hide auto-discovered ({discoveredCount})
              </label>
            )}
            <a
              className="text-xs text-accent hover:underline"
              href={labelExportURL(cfg, "talkgroup")}
              title="Download the talkgroups you have named as a CSV that loads into talkgroup_file"
            >
              Export names → CSV
            </a>
            <span className="text-xs text-muted">
              {visibleTalkgroups.length} shown
            </span>
          </>
        }
      />

      <DataTable
        rows={visibleTalkgroups}
        columns={columns}
        rowKey={(r) => `${r.system ?? ""}:${r.id}`}
        defaultSortKey="id"
        tableId="talkgroups"
        searchable
        searchAccessor={(r) =>
          [r.id, r.system, r.alpha_tag, r.description, r.tag, r.group]
            .filter(Boolean)
            .join(" ")
        }
        searchPlaceholder="Search by id, system, alpha tag, group, tag…"
        rowActions={
          canMutate
            ? (r) => (
                <span className="inline-flex gap-1">
                  <button
                    className={r.scan ? "pill-ok" : "pill"}
                    disabled={busy}
                    title="Toggle scan"
                    onClick={() => patch(r, { scan: !r.scan })}
                  >
                    scan
                  </button>
                  <button
                    className={r.lockout ? "pill-err" : "pill"}
                    disabled={busy}
                    title="Toggle lockout"
                    onClick={() => patch(r, { lockout: !r.lockout })}
                  >
                    lock
                  </button>
                  <button
                    className="pill"
                    disabled={busy}
                    title="Hold: follow only this talkgroup until released (Scanner panel)"
                    onClick={() =>
                      scanAction(`hold ${talkgroupLabel(r)}`, () =>
                        writes.holdTalkgroup(cfg, r.id, r.system),
                      )
                    }
                  >
                    hold
                  </button>
                  <button
                    className="pill"
                    disabled={busy}
                    title="Avoid for 30 minutes, then resume automatically"
                    onClick={() =>
                      scanAction(`avoid ${talkgroupLabel(r)} for 30 min`, () =>
                        writes.avoidTalkgroup(cfg, r.id, "30m", r.system),
                      )
                    }
                  >
                    avoid 30m
                  </button>
                </span>
              )
            : undefined
        }
        onRowClick={(r) => setSelected(r)}
        emptyMessage={
          talkgroups.length === 0
            ? "No talkgroups configured."
            : "No talkgroups match the search."
        }
      />

      {selected && (
        <DetailModal
          title={selected.alpha_tag ?? `Talkgroup ${selected.id}`}
          subtitle={
            selected.system
              ? `TGID ${selected.id} · ${selected.system}`
              : `TGID ${selected.id}`
          }
          onClose={() => setSelected(null)}
        >
          <DetailField label="Description" value={selected.description} />
          <div className="grid grid-cols-2 gap-3">
            <DetailField label="Tag" value={selected.tag} />
            <DetailField label="Group" value={selected.group} />
            <DetailField label="Mode" value={selected.mode} />
            <DetailField
              label="Priority"
              mono
              value={selected.priority ?? null}
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <DetailField
              label="Scan"
              value={selected.scan ? "enabled" : "disabled"}
            />
            <DetailField
              label="Lockout"
              value={selected.lockout ? "locked out" : "active"}
            />
          </div>
          <Link
            to={
              selected.system
                ? `/history?group_id=${selected.id}&system=${encodeURIComponent(selected.system)}`
                : `/history?group_id=${selected.id}`
            }
            className="inline-block text-sm text-accent hover:underline"
          >
            View calls on this talkgroup →
          </Link>
          {canMutate ? (
            <div className="pt-3 border-t border-panel space-y-3">
              <p className="text-xs uppercase tracking-wider text-muted flex items-center gap-2">
                Mutations
                {busy && (
                  <span className="text-accent normal-case tracking-normal">
                    saving…
                  </span>
                )}
              </p>
              <NameField
                label="Alpha tag"
                value={selected.alpha_tag ?? ""}
                disabled={busy}
                placeholder="e.g. TAC-1"
                onCommit={(v) => patch(selected, { alpha_tag: v })}
              />
              <NameField
                label="Description"
                value={selected.description ?? ""}
                disabled={busy}
                onCommit={(v) => patch(selected, { description: v })}
              />
              <label className="flex items-center gap-3 text-sm">
                <input
                  type="checkbox"
                  className="h-5 w-5"
                  checked={!!selected.scan}
                  disabled={busy}
                  onChange={(e) => patch(selected, { scan: e.target.checked })}
                />
                <span>Scan</span>
              </label>
              <label className="flex items-center gap-3 text-sm">
                <input
                  type="checkbox"
                  className="h-5 w-5"
                  checked={!!selected.lockout}
                  disabled={busy}
                  onChange={(e) =>
                    patch(selected, { lockout: e.target.checked })
                  }
                />
                <span>Lockout</span>
              </label>
              <label className="flex items-center gap-3 text-sm">
                <span className="w-20">Priority</span>
                <input
                  type="number"
                  min={0}
                  max={9}
                  className="input w-20"
                  value={selected.priority ?? 0}
                  disabled={busy}
                  onChange={(e) => {
                    const v = parseInt(e.target.value, 10);
                    if (Number.isFinite(v)) patch(selected, { priority: v });
                  }}
                />
              </label>
            </div>
          ) : (
            <p className="text-xs text-muted pt-2">
              Enable write mode in Settings to name this talkgroup or edit its
              scan / lockout / priority from this browser.
            </p>
          )}
        </DetailModal>
      )}
    </div>
  );
}
