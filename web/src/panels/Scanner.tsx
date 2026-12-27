import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import { writes } from "../api/write";
import { ConfirmModal } from "../components/ConfirmModal";
import { PageHeader } from "../components/ui/PageHeader";
import { Card } from "../components/ui/Card";
import { Button } from "../components/ui/Button";
import { Badge } from "../components/ui/Badge";
import {
  SignalQualityChip,
  SignalLevelBar,
  SymbolQualityChip,
  SymbolSnrText,
} from "../components/SignalHealth";
import { useSymbolQualityStream } from "../hooks/useSignalQuality";
import { useSpectrumDevices } from "../hooks/useSpectrumDevices";
import { symbolTargetForSystem, type SymbolTarget } from "../api/symbols";
import type {
  ConvChannelStatusDTO,
  SystemHuntStatusDTO,
  WidebandConvChannelDTO,
} from "../api/types";
import { selectCanMutate, selectClientConfig, useShared } from "../store/shared";
import { formatLocalDateTime } from "../lib/formatTime";

const POLL_INTERVAL_MS = 3_000;

// ownScanModes lists the systems that set their own scan mode, by name.
function ownScanModes(
  modes: Record<string, string> | undefined,
): [string, string][] {
  return Object.entries(modes ?? {}).sort(([a], [b]) => a.localeCompare(b));
}

// ownScanModeNote is the sentence the scan-mode confirmation adds when some
// systems keep their own mode: the flip does not reach them.
function ownScanModeNote(own: [string, string][]): string {
  if (own.length === 0) return "";
  const names = own.map(([name, mode]) => `${name} (${mode})`).join(", ");
  return own.length === 1
    ? ` One system keeps its own mode from the config: ${names}.`
    : ` ${own.length} systems keep their own mode from the config: ${names}.`;
}

// Scanner combines the CC-hunter and conventional-FM scanner panels
// from the TUI. Mutations (hold/resume/retune/lockout/manual-tune)
// are gated behind selectCanMutate.
export function Scanner() {
  const cfg = useShared(selectClientConfig);
  const canMutate = useShared(selectCanMutate);
  const setError = useShared((s) => s.setError);
  const notify = useShared((s) => s.notify);
  const scanner = useShared((s) => s.scanner);
  const setScanner = useShared((s) => s.setScanner);

  const [confirm, setConfirm] = useState<null | {
    title: string;
    message: string;
    destructive?: boolean;
    onConfirm: () => Promise<void>;
  }>(null);

  useEffect(() => {
    let cancel = false;
    const refresh = async () => {
      try {
        const data = await api.scanner(cfg);
        if (!cancel) setScanner(data);
      } catch {
        // Keep the previous snapshot.
      }
    };
    refresh();
    const t = window.setInterval(refresh, POLL_INTERVAL_MS);
    return () => {
      cancel = true;
      window.clearInterval(t);
    };
  }, [cfg, setScanner]);

  async function reload() {
    try {
      const data = await api.scanner(cfg);
      setScanner(data);
    } catch {
      /* ignored */
    }
  }

  async function wrap(label: string, fn: () => Promise<unknown>) {
    try {
      await fn();
      await reload();
      notify("success", `${label.replace(/_/g, " ")} ok`);
    } catch (e: unknown) {
      setError(
        e instanceof Error ? `${label} failed: ${e.message}` : `${label} failed`,
      );
      throw e;
    }
  }

  if (!scanner) {
    return (
      <div className="space-y-3">
        <PageHeader title="Scanner cockpit" />
        <p className="text-muted text-sm">Loading scanner status…</p>
      </div>
    );
  }

  // Systems that set their own scan_mode in the config (issue #1476). The
  // toggle flips the global mode only, so they are named on the page.
  const ownModes = ownScanModes(scanner.system_scan_modes);

  return (
    <div className="space-y-4">
      <PageHeader
        title="Scanner cockpit"
        subtitle={`${scanner.tg_scan_count} of ${scanner.tg_total} talkgroups eligible`}
        actions={
          <div className="flex items-center gap-2 text-xs">
            <Link to="/plots/constellation" className="text-accent hover:underline">
              Signal scopes →
            </Link>
            <span className="text-muted uppercase tracking-wider">scan_mode</span>
            <span className="font-mono">{scanner.scan_mode}</span>
            {canMutate && (
              <Button
                variant="ghost"
                className="text-xs"
                onClick={() =>
                  setConfirm({
                    title: `Switch scan mode to "${scanner.scan_mode === "all" ? "list" : "all"}"?`,
                    message:
                      (scanner.scan_mode === "all"
                        ? "list mode only listens for talkgroups marked Scan=true."
                        : "all mode listens for every talkgroup the daemon knows about.") +
                      ownScanModeNote(ownModes),
                    onConfirm: () =>
                      wrap("set_scan_mode", () =>
                        writes.setScanMode(
                          cfg,
                          scanner.scan_mode === "all" ? "list" : "all",
                        ),
                      ),
                  })
                }
              >
                flip
              </Button>
            )}
          </div>
        }
      />

      {ownModes.length > 0 && (
        <p className="text-xs text-muted" data-testid="system-scan-modes">
          Systems with their own scan mode (set in the config, not changed by
          the toggle above):{" "}
          <span className="font-mono text-fg">
            {ownModes.map(([name, mode]) => `${name}: ${mode}`).join(", ")}
          </span>
        </p>
      )}

      {(scanner.hold || (scanner.avoids ?? []).length > 0) && (
        <Card title="Hold & avoid">
          <div className="space-y-2 text-xs">
            {scanner.hold && (
              <div className="flex items-center gap-2">
                <Badge tone="warn">HOLD</Badge>
                <span>
                  following only TG{" "}
                  <span className="font-mono text-accent">{scanner.hold.talkgroup}</span>
                  {scanner.hold.system ? ` on ${scanner.hold.system}` : ""} since{" "}
                  {formatLocalDateTime(scanner.hold.since)}
                </span>
                {canMutate && (
                  <Button
                    variant="ghost"
                    className="text-xs"
                    onClick={() => wrap("release_hold", () => writes.releaseHold(cfg))}
                  >
                    release
                  </Button>
                )}
              </div>
            )}
            {(scanner.avoids ?? []).map((a) => (
              <div key={`${a.system ?? ""}:${a.talkgroup}`} className="flex items-center gap-2">
                <Badge tone="err">AVOID</Badge>
                <span>
                  TG <span className="font-mono">{a.talkgroup}</span>
                  {a.system ? ` on ${a.system}` : ""} until {formatLocalDateTime(a.until)}
                </span>
                {canMutate && (
                  <Button
                    variant="ghost"
                    className="text-xs"
                    onClick={() =>
                      wrap("unavoid", () => writes.unavoidTalkgroup(cfg, a.talkgroup, a.system))
                    }
                  >
                    clear
                  </Button>
                )}
              </div>
            ))}
          </div>
        </Card>
      )}

      <Hunt
        systems={scanner.systems ?? []}
        canMutate={canMutate}
        onMutate={wrap}
        onConfirm={(c) => setConfirm(c)}
      />

      <Conventional
        conv={scanner.conventional ?? { enabled: false, channels: [] }}
        canMutate={canMutate}
        onMutate={wrap}
        onConfirm={(c) => setConfirm(c)}
      />

      <WidebandConventional
        channels={scanner.conventional?.wideband_channels ?? []}
      />

      {canMutate && <ManualTune onMutate={wrap} />}

      {confirm && (
        <ConfirmModal
          title={confirm.title}
          message={confirm.message}
          destructive={confirm.destructive}
          onConfirm={async () => {
            try {
              await confirm.onConfirm();
            } finally {
              setConfirm(null);
            }
          }}
          onCancel={() => setConfirm(null)}
        />
      )}
    </div>
  );
}

interface ConfirmRequest {
  title: string;
  message: string;
  destructive?: boolean;
  onConfirm: () => Promise<void>;
}

// SystemSymbolChip opens one /diag/symbols stream for a single locked system's
// control channel (its own SDR + offset) and renders the SYMBOL-quality chip
// from it, with the SNR it was judged on as a number beside it (#1496: the
// Dashboard's per-system rows showed the number, these did not). Each system
// row reports its own reading. A null target (no in-band SDR yet) opens no
// stream and the chip reads "acquiring…".
function SystemSymbolChip({ target }: { target: SymbolTarget | null }) {
  const { quality } = useSymbolQualityStream(target);
  return (
    <>
      <SymbolQualityChip quality={quality} />
      <SymbolSnrText quality={quality} />
    </>
  );
}

function Hunt({
  systems,
  canMutate,
  onMutate,
  onConfirm,
}: {
  systems: SystemHuntStatusDTO[];
  canMutate: boolean;
  onMutate: (label: string, fn: () => Promise<unknown>) => Promise<void>;
  onConfirm: (c: ConfirmRequest) => void;
}) {
  const cfg = useShared(selectClientConfig);
  // Per-system SYMBOL-quality: each locked system gets its own symbol stream on
  // the SDR carrying ITS control channel, so the raw SNR/eye chip sits beside
  // that system's own DECODE-health chip instead of every locked system sharing
  // one control SDR's reading. The SDR pool feeds the system→device mapping.
  const spectrumDevices = useSpectrumDevices();

  return (
    <Card title="Trunked-system hunter">
      {systems.length === 0 ? (
        <p className="text-muted text-sm">No trunked systems configured.</p>
      ) : (
        <ul className="divide-y divide-panel">
          {systems.map((sys) => (
            <li key={sys.name} className="py-3 space-y-1">
              <div className="flex items-baseline gap-2 flex-wrap">
                <span className="font-medium">{sys.name}</span>
                <span className="font-mono text-xs text-accent">
                  {sys.protocol}
                </span>
                <StatePill state={sys.state} />
                {sys.has_decode_health && sys.decode_quality && (
                  <SignalQualityChip
                    quality={sys.decode_quality}
                    offsetHz={sys.carrier_offset_hz}
                    errorRatePct={sys.decode_error_rate_pct}
                    attempts={sys.decode_error_attempts}
                    protocol={sys.protocol}
                    wideband={!!sys.wideband_serial}
                  />
                )}
                {sys.state === "locked" && (
                  <SystemSymbolChip
                    target={symbolTargetForSystem(spectrumDevices, sys)}
                  />
                )}
                {sys.has_signal && sys.signal_dbfs != null && (
                  <SignalLevelBar dbfs={sys.signal_dbfs} />
                )}
                {sys.locked_freq_hz != null && (
                  <span className="font-mono text-xs text-muted">
                    lock {formatHz(sys.locked_freq_hz)}
                  </span>
                )}
                {sys.wideband_serial && (
                  <span
                    className="font-mono text-xs text-muted"
                    title="Decoded in parallel on a wideband SDR: never hunted, so hold / resume / retune do not apply"
                  >
                    {sys.wideband_group
                      ? `group ${sys.wideband_group} / ${sys.wideband_serial}`
                      : `wideband ${sys.wideband_serial}`}
                  </span>
                )}
              </div>
              <div className="text-xs text-muted font-mono">
                {sys.attempt_index != null && sys.total_candidates != null && (
                  <>
                    try {sys.attempt_index + 1}/{sys.total_candidates}
                  </>
                )}
                {sys.attempted_freq_hz != null && (
                  <>
                    {" "}
                    · {sys.wideband_serial ? "on" : "attempting"}{" "}
                    {formatHz(sys.attempted_freq_hz)}
                  </>
                )}
                {sys.backoff_ms != null && sys.backoff_ms > 0 && (
                  <> · backoff {sys.backoff_ms}ms</>
                )}
                {sys.last_grant_at && (
                  <> · last grant {timeOnly(sys.last_grant_at)}</>
                )}
              </div>
              {canMutate && !sys.wideband_serial && (
                <div className="flex flex-wrap gap-2 pt-1">
                  <button
                    className="btn-ghost text-xs"
                    onClick={() =>
                      onConfirm({
                        title: `Hold ${sys.name}?`,
                        message:
                          "Pause the CC hunter on this system — it stays on the current frequency without retuning.",
                        onConfirm: () =>
                          onMutate("hunt_hold", () =>
                            writes.huntHold(cfg, sys.name),
                          ),
                      })
                    }
                  >
                    Hold
                  </button>
                  <button
                    className="btn-ghost text-xs"
                    onClick={() =>
                      onMutate("hunt_resume", () =>
                        writes.huntResume(cfg, sys.name),
                      )
                    }
                  >
                    Resume
                  </button>
                  <button
                    className="btn-ghost text-xs"
                    onClick={() =>
                      onConfirm({
                        title: `Retune ${sys.name}?`,
                        message:
                          "Force the hunter to drop the current lock and start over from the candidate list.",
                        destructive: true,
                        onConfirm: () =>
                          onMutate("hunt_retune", () =>
                            writes.huntRetune(cfg, sys.name),
                          ),
                      })
                    }
                  >
                    Retune
                  </button>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

function Conventional({
  conv,
  canMutate,
  onMutate,
  onConfirm,
}: {
  conv: { enabled: boolean; state?: string; device_serial?: string; device_serials?: string[]; cursor_index?: number; channels: ConvChannelStatusDTO[] };
  canMutate: boolean;
  onMutate: (label: string, fn: () => Promise<unknown>) => Promise<void>;
  onConfirm: (c: ConfirmRequest) => void;
}) {
  const cfg = useShared(selectClientConfig);
  if (!conv.enabled) {
    return (
      <Card title="Conventional FM scanner">
        <p className="text-muted text-sm">disabled (no scanner channels configured).</p>
      </Card>
    );
  }

  // One scanner per SDR (#1260): with more than one, each row names its SDR.
  const multiSDR = (conv.device_serials ?? []).length > 1;

  return (
    <Card
      title="Conventional FM scanner"
      actions={
        <div className="flex items-center gap-2 text-xs">
          <span className="font-mono">{conv.state ?? "—"}</span>
          {multiSDR ? (
            <span className="text-muted">on {(conv.device_serials ?? []).join(", ")}</span>
          ) : (
            conv.device_serial && <span className="text-muted">on {conv.device_serial}</span>
          )}
          {canMutate && (
            <>
              <button
                className="btn-ghost text-xs"
                onClick={() =>
                  onMutate("conv_hold", () => writes.convHold(cfg))
                }
              >
                Hold
              </button>
              <button
                className="btn-ghost text-xs"
                onClick={() =>
                  onMutate("conv_resume", () => writes.convResume(cfg))
                }
              >
                Resume
              </button>
            </>
          )}
        </div>
      }
    >
      {(conv.channels ?? []).length === 0 ? (
        <p className="text-muted text-sm">No channels in the conv scanner list.</p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-sm">
            <thead className="text-xs uppercase tracking-wider text-muted">
              <tr>
                <th className="text-left px-2 py-1">#</th>
                <th className="text-left px-2 py-1">Label</th>
                <th className="text-left px-2 py-1">Freq</th>
                <th className="text-left px-2 py-1">Mode</th>
                {multiSDR && <th className="text-left px-2 py-1">SDR</th>}
                <th className="text-left px-2 py-1">State</th>
                {canMutate && <th className="text-left px-2 py-1">Actions</th>}
              </tr>
            </thead>
            <tbody className="divide-y divide-panel">
              {(conv.channels ?? []).map((ch) => (
                <tr
                  key={ch.index}
                  className={ch.active ? "bg-accent/10" : undefined}
                >
                  <td className="px-2 py-1 font-mono text-xs">{ch.index}</td>
                  <td className="px-2 py-1">{ch.label}</td>
                  <td className="px-2 py-1 font-mono text-xs">
                    {formatHz(ch.frequency_hz)}
                  </td>
                  <td className="px-2 py-1 font-mono text-xs">{ch.mode}</td>
                  {multiSDR && <td className="px-2 py-1 font-mono text-xs">{ch.device_serial ?? "—"}</td>}
                  <td className="px-2 py-1">
                    {ch.locked_out ? (
                      <span className="pill-err">locked</span>
                    ) : ch.active ? (
                      <span className="pill-ok">active</span>
                    ) : (
                      <span className="text-muted text-xs">idle</span>
                    )}
                  </td>
                  {canMutate && (
                    <td className="px-2 py-1">
                      <div className="flex flex-wrap gap-1">
                        <button
                          className="btn-ghost text-xs !px-2 !py-1"
                          onClick={() =>
                            onMutate("conv_dwell", () =>
                              writes.convDwell(cfg, ch.index),
                            )
                          }
                        >
                          Dwell
                        </button>
                        {ch.locked_out ? (
                          <button
                            className="btn-ghost text-xs !px-2 !py-1"
                            onClick={() =>
                              onMutate("conv_unlockout", () =>
                                writes.convUnlockout(cfg, ch.index),
                              )
                            }
                          >
                            Unlock
                          </button>
                        ) : (
                          <button
                            className="btn-ghost text-xs !px-2 !py-1"
                            onClick={() =>
                              onConfirm({
                                title: `Lock out ${ch.label}?`,
                                message: `Stop scanning ${formatHz(ch.frequency_hz)} until the lockout is cleared.`,
                                destructive: true,
                                onConfirm: () =>
                                  onMutate("conv_lockout", () =>
                                    writes.convLockout(cfg, ch.index),
                                  ),
                              })
                            }
                          >
                            Lock
                          </button>
                        )}
                      </div>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

// WidebandConventional lists the continuous sdr.devices[].conventional
// channels (#1288). Each has its own channelizer tap on a wideband dongle and
// records its own calls in parallel, so nothing scans: the card is read-only
// (no dwell / lockout, which are scan-list controls). Hidden when none are
// configured, so a config without them renders as before.
function WidebandConventional({ channels }: { channels: WidebandConvChannelDTO[] }) {
  if (channels.length === 0) return null;
  const serials = [...new Set(channels.map((c) => c.wideband_serial))];
  const toned = channels.some((c) => !!c.tone || !!c.nac);
  return (
    <Card
      title="Wideband conventional channels"
      actions={
        <span className="text-xs text-muted">
          always on · {serials.join(", ")}
        </span>
      }
    >
      <p className="text-muted text-xs mb-2">
        Each channel has its own tap on the wideband SDR and records its own
        calls in parallel; they are not part of the scan list.
      </p>
      <div className="overflow-x-auto">
        <table className="w-full text-sm">
          <thead className="text-xs uppercase tracking-wider text-muted">
            <tr>
              <th className="text-left px-2 py-1">Label</th>
              <th className="text-left px-2 py-1">Freq</th>
              <th className="text-left px-2 py-1">Mode</th>
              {toned && <th className="text-left px-2 py-1">Tone / NAC</th>}
              {serials.length > 1 && <th className="text-left px-2 py-1">SDR</th>}
              <th className="text-left px-2 py-1">State</th>
              <th className="text-left px-2 py-1">Last call</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-panel">
            {channels.map((ch) => (
              <tr
                key={ch.call_serial}
                className={ch.active ? "bg-accent/10" : undefined}
              >
                <td className="px-2 py-1">
                  {ch.label}
                  {(ch.decoders ?? []).length > 0 && (
                    <span className="ml-2 text-xs text-muted">
                      {(ch.decoders ?? []).join(", ")}
                    </span>
                  )}
                </td>
                <td className="px-2 py-1 font-mono text-xs">
                  {formatHz(ch.frequency_hz)}
                </td>
                <td className="px-2 py-1 font-mono text-xs">{ch.mode}</td>
                {toned && (
                  <td className="px-2 py-1 font-mono text-xs">
                    {ch.tone || (ch.nac ? `NAC ${ch.nac}` : "—")}
                  </td>
                )}
                {serials.length > 1 && (
                  <td className="px-2 py-1 font-mono text-xs">{ch.wideband_serial}</td>
                )}
                <td className="px-2 py-1">
                  {ch.active ? (
                    <span className="pill-ok">active</span>
                  ) : (
                    <span className="text-muted text-xs">idle</span>
                  )}
                  <WbConvHealth ch={ch} />
                </td>
                <td className="px-2 py-1 text-xs text-muted">
                  {hasTime(ch.last_break_at) ? timeOnly(ch.last_break_at!) : "—"}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  );
}

// WbConvHealth flags a tap whose IQ is not flowing (issue #1288 §12). A
// healthy tap shows nothing: "idle" already says the air is quiet, and a
// quiet channel is not a fault.
export function WbConvHealth({ ch }: { ch: WidebandConvChannelDTO }) {
  const drops = ch.iq_drops ?? 0;
  const dropNote =
    drops > 0 ? (
      <span
        className="ml-2 text-xs text-muted"
        title="IQ chunks this channel's consumers missed because they fell behind"
      >
        {drops} dropped
      </span>
    ) : null;
  switch (ch.health) {
    case "stalled":
      return (
        <>
          <span
            className="pill-err ml-2"
            title="The channel's tap has delivered no IQ for 3 s: the wideband stream has stopped (USB, driver or pump), not the air"
          >
            IQ stalled
          </span>
          {dropNote}
        </>
      );
    case "suspended":
      return (
        <>
          <span
            className="pill-warn ml-2"
            title="The wideband SDR is lent to a control-channel hunt; the channel resumes when it returns"
          >
            SDR lent to hunt
          </span>
          {dropNote}
        </>
      );
    case "no_iq":
      return (
        <>
          <span className="pill-warn ml-2" title="No IQ from the wideband SDR yet">
            no IQ yet
          </span>
          {dropNote}
        </>
      );
    default:
      return dropNote;
  }
}

function ManualTune({
  onMutate,
}: {
  onMutate: (label: string, fn: () => Promise<unknown>) => Promise<void>;
}) {
  const cfg = useShared(selectClientConfig);
  const [freq, setFreq] = useState("");
  const [label, setLabel] = useState("");
  const [mode, setMode] = useState<"fm" | "nfm" | "am" | "p25" | "dmr" | "nxdn" | "nxdn48" | "dstar" | "ysf" | "dpmr">("fm");
  const [squelch, setSquelch] = useState("");
  const [hang, setHang] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    const f = parseFreqInput(freq);
    if (f == null) return;
    setBusy(true);
    try {
      const body: Parameters<typeof writes.manualTune>[1] = {
        frequency_hz: f,
        mode,
      };
      if (label.trim()) body.label = label.trim();
      const s = parseFloat(squelch);
      // AM squelches on carrier-to-noise, not dBFS (#1219).
      if (Number.isFinite(s)) {
        if (mode === "am") body.squelch_cn_db = s;
        else body.squelch_dbfs = s;
      }
      const h = parseInt(hang, 10);
      if (Number.isFinite(h)) body.hangtime_ms = h;
      await onMutate("manual_tune", () => writes.manualTune(cfg, body));
      setFreq("");
      setLabel("");
      setSquelch("");
      setHang("");
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card title="Manual VFO tune">
      <form
        onSubmit={submit}
        className="grid grid-cols-2 sm:grid-cols-6 gap-2 items-end"
      >
        <label className="col-span-2 sm:col-span-2 text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Frequency</span>
          <input
            type="text"
            className="input w-full"
            placeholder="154.250 MHz"
            value={freq}
            onChange={(e) => setFreq(e.target.value)}
            required
          />
        </label>
        <label className="col-span-2 text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Label</span>
          <input
            type="text"
            className="input w-full"
            placeholder="optional"
            value={label}
            onChange={(e) => setLabel(e.target.value)}
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Mode</span>
          <select
            className="input w-full"
            value={mode}
            onChange={(e) => setMode(e.target.value as "fm" | "nfm" | "am" | "p25" | "dmr" | "nxdn" | "nxdn48" | "dstar" | "ysf" | "dpmr")}
          >
            <option value="fm">FM</option>
            <option value="nfm">NFM</option>
            <option value="am">AM</option>
            <option value="p25">P25</option>
            <option value="dmr">DMR</option>
            <option value="nxdn">NXDN (12.5 kHz)</option>
            <option value="nxdn48">NXDN48 (6.25 kHz)</option>
            <option value="dstar">D-STAR</option>
            <option value="ysf">YSF</option>
            <option value="dpmr">dPMR (6.25 kHz)</option>
          </select>
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">
            {mode === "am" ? "Squelch C/N dB" : "Squelch dBFS"}
          </span>
          <input
            type="number"
            className="input w-full"
            placeholder={mode === "am" ? "12" : "-40"}
            value={squelch}
            onChange={(e) => setSquelch(e.target.value)}
          />
        </label>
        <label className="text-xs space-y-1">
          <span className="text-muted uppercase tracking-wider">Hang ms</span>
          <input
            type="number"
            className="input w-full"
            placeholder="800"
            value={hang}
            onChange={(e) => setHang(e.target.value)}
          />
        </label>
        <button
          type="submit"
          className="btn-primary col-span-2 sm:col-span-1"
          disabled={busy || !freq.trim()}
        >
          {busy ? "Adding…" : "Add"}
        </button>
      </form>
      <p className="text-xs text-muted mt-2">
        Accepts MHz / kHz / Hz with the unit (e.g. "154.250 MHz") or a
        bare integer in Hz.
      </p>
    </Card>
  );
}

function StatePill({ state }: { state: string }) {
  const tone =
    state === "locked"
      ? "ok"
      : state === "hunting"
        ? "warn"
        : state === "failed"
          ? "err"
          : "neutral";
  return <Badge tone={tone}>{state}</Badge>;
}

// hasTime reports whether a daemon timestamp is set: Go marshals an unset
// time.Time as year 1, not as an absent field.
function hasTime(ts: string | undefined): boolean {
  return !!ts && !ts.startsWith("0001-");
}

function timeOnly(ts: string): string {
  return formatLocalDateTime(ts);
}

function formatHz(hz: number): string {
  if (!Number.isFinite(hz)) return "—";
  if (hz >= 1_000_000) return `${(hz / 1_000_000).toFixed(4)} MHz`;
  if (hz >= 1_000) return `${(hz / 1_000).toFixed(3)} kHz`;
  return `${hz} Hz`;
}

export function parseFreqInput(s: string): number | null {
  const trimmed = s.trim();
  if (!trimmed) return null;
  const m = trimmed.match(/^(-?\d*\.?\d+)\s*(mhz|khz|hz)?$/i);
  if (!m) return null;
  const val = parseFloat(m[1]);
  if (!Number.isFinite(val)) return null;
  const unit = (m[2] ?? "hz").toLowerCase();
  switch (unit) {
    case "mhz":
      return Math.round(val * 1_000_000);
    case "khz":
      return Math.round(val * 1_000);
    default:
      return Math.round(val);
  }
}
