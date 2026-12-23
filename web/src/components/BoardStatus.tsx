import { useState } from "react";
import { api } from "../api/client";
import { writes } from "../api/write";
import type { BoardStatusDTO, DeviceStatusResponse } from "../api/types";
import { useDataPoll } from "../hooks/useDataPoll";
import { selectCanMutate, selectClientConfig, useShared } from "../store/shared";
import { DetailField } from "./DetailModal";
import { Button } from "./ui/Button";

const POLL_INTERVAL_MS = 5_000;

// GPIO_STATES are the firmware's three output states, in button order.
const GPIO_STATES: { state: string; label: string; title: string }[] = [
  { state: "Z", label: "Z", title: "Off: high impedance" },
  { state: "0", label: "0", title: "Driven low" },
  { state: "1", label: "1", title: "Driven high" },
];

// BoardStatus is an ESP-SDR board's status in the Devices detail: what it
// reports about itself, the settings in force, what its bursts or stream
// lost, and its GPIO outputs, which an operator who may write can drive.
export function BoardStatus({ serial }: { serial: string }) {
  const cfg = useShared(selectClientConfig);
  const canMutate = useShared(selectCanMutate);
  const [resp, setResp] = useState<DeviceStatusResponse | null>(null);
  const [pending, setPending] = useState<number | null>(null);
  const [gpioError, setGPIOError] = useState<string | null>(null);

  const { error, refresh } = useDataPoll({
    fetcher: () => api.deviceStatus(cfg, serial),
    onData: setResp,
    intervalMs: POLL_INTERVAL_MS,
    resetKey: `${cfg.baseURL}|${serial}`,
  });

  if (!resp) {
    return error ? (
      <p className="text-sm text-err">Board status unavailable: {error}</p>
    ) : (
      <p className="text-sm text-muted">Reading the board's status…</p>
    );
  }
  const st = resp.status;

  async function drive(pin: number, state: string) {
    setPending(pin);
    setGPIOError(null);
    try {
      await writes.setDeviceGPIO(cfg, serial, pin, state);
      refresh();
    } catch (e) {
      setGPIOError(e instanceof Error ? e.message : String(e));
    } finally {
      setPending(null);
    }
  }

  return (
    <section aria-label="Board status" className="space-y-3 border-t border-line pt-3">
      <h3 className="text-xs uppercase tracking-wider text-muted">
        Board <span className="normal-case">(not tested on hardware yet)</span>
      </h3>
      <div className="grid grid-cols-2 gap-3">
        <DetailField label="Chip" value={st.chip} />
        <DetailField label="Connection" mono value={st.connection} />
        {st.firmware && <DetailField label="Firmware" mono value={firmwareText(st)} />}
        <DetailField label="Mode" value={st.mode} />
        <DetailField label="Rate" mono value={rateText(st)} />
        <DetailField label="Tuned" mono value={st.center_hz ? `${(st.center_hz / 1e6).toFixed(4)} MHz` : null} emptyHint="untuned" />
        <DetailField label="Gain" mono value={gainText(st)} />
        <DetailField label="Bandwidth" mono value={st.bandwidth_mhz ? `${st.bandwidth_mhz} MHz` : null} emptyHint="widest" />
        <DetailField label="PPM" mono value={`${st.ppm}`} />
        <DetailField label={st.bursts ? "Bursts" : "Stream"} mono value={countsText(st)} />
        {st.stream_check && <DetailField label="Stream check" value={st.stream_check} />}
      </div>
      {st.firmware && !st.firmware.current && (
        <p className="text-sm text-warn">Firmware out of date: {st.firmware.note}</p>
      )}
      {st.board && (
        <div className="grid grid-cols-2 gap-3">
          <DetailField label="Link" mono value={`${st.board.ip} · ${st.board.ethernet_mbps ? st.board.ethernet_mbps + " Mbit/s" : "no link"}`} />
          <DetailField label="Stream owner" value={`${st.board.transport} (epoch ${st.board.epoch})`} />
          <DetailField
            label="Board drops"
            mono
            value={`overruns ${st.board.capture_overruns} · ring ${st.board.ring_drops} · transport ${st.board.transport_drops}`}
          />
          <DetailField label="DC correction" mono value={dcText(st)} />
        </div>
      )}
      {st.board_error && <p className="text-sm text-err">The board did not answer: {st.board_error}</p>}
      {st.has_gpio && (
        <div>
          <p className="text-xs uppercase tracking-wider text-muted">GPIO outputs</p>
          {st.gpio.length === 0 ? (
            <p className="text-sm text-muted">The firmware offers no spare pin on this chip.</p>
          ) : (
            <ul className="mt-1 space-y-1">
              {st.gpio.map((g) => (
                <li key={g.pin} className="flex items-center gap-2 text-sm">
                  <span className="font-mono w-16">GPIO {g.pin}</span>
                  <span className="font-mono w-6" aria-label={`GPIO ${g.pin} state`}>
                    {g.state}
                  </span>
                  {canMutate &&
                    GPIO_STATES.map((b) => (
                      <Button
                        key={b.state}
                        type="button"
                        variant={g.state === b.state ? "primary" : "ghost"}
                        className="text-xs px-2"
                        title={b.title}
                        aria-label={`Set GPIO ${g.pin} to ${b.state}`}
                        aria-pressed={g.state === b.state}
                        disabled={pending !== null || g.state === b.state}
                        onClick={() => void drive(g.pin, b.state)}
                      >
                        {b.label}
                      </Button>
                    ))}
                </li>
              ))}
            </ul>
          )}
          <p className="mt-1 text-xs text-muted">
            A pin set here lasts until the board is next opened, when its configured gpio is sent again.
          </p>
          {gpioError && <p className="text-sm text-err">{gpioError}</p>}
        </div>
      )}
    </section>
  );
}

function firmwareText(st: BoardStatusDTO): string {
  const f = st.firmware;
  if (!f) return "";
  const parts = [`protocol ${f.protocol}`];
  if (f.revision) parts.push(f.revision);
  if (f.build_timestamp) parts.push(`built ${f.build_timestamp}`);
  return parts.join(" · ");
}

function rateText(st: BoardStatusDTO): string {
  const r = `${(st.sample_rate_hz / 1e6).toFixed(3)} MS/s · ${st.bits}-bit`;
  return st.board_rate_hz ? `${r} (board at ${st.board_rate_hz / 1e6} MS/s, filtered on the host)` : r;
}

function gainText(st: BoardStatusDTO): string {
  const g = st.gain;
  let s = g.mode === "agc" ? "AGC" : `index ${g.index}`;
  s += ` (max ${g.max})`;
  if (g.frame_index != null) s += ` · last frame at index ${g.frame_index}`;
  return s;
}

function countsText(st: BoardStatusDTO): string {
  if (st.bursts) {
    const b = st.bursts;
    return `${b.delivered} bursts of ${b.samples} samples · ${b.damaged} captured again · ${(b.clip_fraction * 100).toFixed(1)}% of the last at the rail`;
  }
  const s = st.stream;
  if (!s) return "none yet";
  let t = `${s.samples} samples · ${s.lost_samples} lost in ${s.gaps} gaps · ${s.host_dropped} dropped on the host · ${s.restarts} restarts`;
  if (s.rail_fraction) t += ` · ${(s.rail_fraction * 100).toFixed(2)}% at the rail`;
  return t;
}

function dcText(st: BoardStatusDTO): string {
  const b = st.board;
  if (!b) return "";
  if (!b.dc_correction) return "off";
  if (b.dc_steps === 0) return "on (not run: it runs under a manual gain)";
  const f = (v: [number, number]) => `${v[0].toFixed(2)}, ${v[1].toFixed(2)}`;
  return `on · I/Q offset ${f(b.dc_before)} → ${f(b.dc_after)} in ${b.dc_steps} steps`;
}
