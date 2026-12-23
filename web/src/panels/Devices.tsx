import { useMemo, useState } from "react";
import { api } from "../api/client";
import { Column, DataTable } from "../components/DataTable";
import { BoardStatus } from "../components/BoardStatus";
import { DetailField, DetailModal } from "../components/DetailModal";
import { PageHeader } from "../components/ui/PageHeader";
import { StaleIndicator } from "../components/ui/StaleIndicator";
import { useDataPoll } from "../hooks/useDataPoll";
import type { DeviceDTO } from "../api/types";
import { selectClientConfig, useShared } from "../store/shared";

const POLL_INTERVAL_MS = 5_000;

// Devices reflects the SDR pool. Live updates piggyback on the
// sdr.attached / sdr.detached event stream feeding the shared store,
// while this panel polls /api/v1/devices for the canonical snapshot.
export function Devices() {
  const cfg = useShared(selectClientConfig);
  const devices = useShared((s) => s.devices);
  const setDevices = useShared((s) => s.setDevices);
  const [selected, setSelected] = useState<DeviceDTO | null>(null);

  const { stale, lastUpdated } = useDataPoll({
    fetcher: () => api.devices(cfg),
    onData: setDevices,
    intervalMs: POLL_INTERVAL_MS,
    resetKey: cfg.baseURL,
  });

  const attachedCount = useMemo(
    () => devices.filter((d) => d.attached).length,
    [devices],
  );

  const columns: Column<DeviceDTO>[] = useMemo(
    () => [
      {
        key: "status",
        header: "",
        render: (r) =>
          r.attached ? (
            <span className="pill-ok" aria-label="attached">●</span>
          ) : (
            <span className="pill-err" aria-label="detached">○</span>
          ),
      },
      {
        key: "serial",
        header: "Serial",
        render: (r) => <span className="font-mono text-accent">{r.serial}</span>,
        sort: (a, b) => a.serial.localeCompare(b.serial),
      },
      {
        key: "driver",
        header: "Driver",
        render: (r) => <span className="text-xs">{r.driver}</span>,
        sort: (a, b) => a.driver.localeCompare(b.driver),
      },
      {
        key: "tuner",
        header: "Tuner",
        render: (r) => <span className="text-xs">{r.tuner_name || "—"}</span>,
        sort: (a, b) => (a.tuner_name ?? "").localeCompare(b.tuner_name ?? ""),
        className: "hidden md:table-cell",
        headerClassName: "hidden md:table-cell",
      },
      {
        key: "role",
        header: "Role",
        render: (r) => (
          <span className="text-xs uppercase tracking-wider text-muted">
            {r.role ?? "unassigned"}
          </span>
        ),
        sort: (a, b) => (a.role ?? "").localeCompare(b.role ?? ""),
      },
    ],
    [],
  );

  return (
    <div className="space-y-3">
      <PageHeader
        title="Devices"
        actions={
          <>
            <StaleIndicator stale={stale} lastUpdated={lastUpdated} />
            <span className="text-xs text-muted">
              {attachedCount} of {devices.length} attached
            </span>
          </>
        }
      />

      <DataTable
        rows={devices}
        columns={columns}
        rowKey={(r) => r.serial}
        defaultSortKey="serial"
        tableId="devices"
        searchable
        searchAccessor={(r) =>
          [r.serial, r.driver, r.tuner_name, r.role].filter(Boolean).join(" ")
        }
        searchPlaceholder="Search by serial, driver, role…"
        onRowClick={(r) => setSelected(r)}
        emptyMessage="No SDRs known to the daemon. Check udev rules / WinUSB driver / hardware connection."
      />

      {selected && (
        <DetailModal
          title={selected.serial}
          subtitle={`${selected.driver}${selected.tuner_name ? " · " + selected.tuner_name : ""}`}
          onClose={() => setSelected(null)}
        >
          <div className="grid grid-cols-2 gap-3">
            <DetailField
              label="Status"
              value={selected.attached ? "attached" : "detached"}
            />
            <DetailField label="Role" value={selected.role} />
            <DetailField label="Gain" mono value={formatDeviceGain(selected)} />
            <DetailField
              label="PPM"
              mono
              value={selected.ppm != null ? `${selected.ppm}` : null}
            />
            <DetailField
              label="Bias-T"
              value={
                selected.bias_tee == null
                  ? null
                  : selected.bias_tee
                    ? "on"
                    : "off"
              }
            />
          </div>
          {selected.driver === "espsdr" && <BoardStatus serial={selected.serial} />}
        </DetailModal>
      )}
    </div>
  );
}

// formatDeviceGain renders the configured gain the daemon reports: the
// AGC, tenths of a dB, or (on an ESP-SDR board, whose gain is an entry in
// the chip's gain table) the index.
export function formatDeviceGain(d: DeviceDTO): string | null {
  if (d.gain_auto) return "auto";
  if (d.gain_tenth_db == null) return null;
  if (d.driver === "espsdr") return `index ${Math.round(d.gain_tenth_db / 10)}`;
  return `${(d.gain_tenth_db / 10).toFixed(1)} dB`;
}
