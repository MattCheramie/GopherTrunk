import { Badge } from "./ui/Badge";
import {
  formatSymbolSnr,
  qualityVerdict,
  type Quality,
} from "../lib/signalQuality";
import { useSymbolQualityStream } from "../hooks/useSignalQuality";
import type { SymbolTarget } from "../api/symbols";
import type { SystemHuntStatusDTO } from "../api/types";

// SignalHealth — shared signal-quality readouts so an operator sees signal
// health in context (on the Scanner cockpit, in a live call, in call
// history) instead of having to open a separate DSP scope. Every trunking
// UI shows an inline "is it healthy" cue next to the call/channel; these are
// GopherTrunk's.
//
// Two things get called "signal quality" and they measure DIFFERENT axes, so
// each chip says which one it is (an operator was rightly confused seeing the
// Scanner read "clean" and the Plots hub read "poor" for the same carrier):
//   - SignalQualityChip — DECODE health: the decoder's live TSBK (P25) / BSCH
//     (TETRA) frame-error rate. A locked, well-decoding control channel reads
//     "decode: clean" even at a modest raw SNR.
//   - SymbolQualityChip — SYMBOL quality: the raw recovered-symbol SNR / eye
//     from the live symbol stream. An ISI-smeared constellation reads
//     "symbol: poor" even while the control channel still decodes cleanly.
//   - SignalLevelBar    — raw front-end level (dBFS), a third orthogonal axis.
//   - SignalSummary     — a combined banner showing all of the above together.
//   - CallHealth        — a per-call badge row (SNR / EVM / level).

// FrameErrorLabel names the frame-error metric for a protocol: P25 control
// channels count TSBKs and TETRA counts BSCH bursts. Anything else uses the
// generic label (the backend only reports a rate where it counts failures).
function frameErrorLabel(protocol?: string | null): string {
  switch (protocol) {
    case "p25":
      return "TSBK";
    case "tetra":
      return "BSCH";
    default:
      return "frame";
  }
}

// decodeQualityTone colours the backend's decode bucket (#1603): clean (≤ 1 %)
// and fair (≤ 10 %) are healthy, marginal (≤ 25 %) is amber, poor is red. A
// word this page does not know is neutral, not red, so a bucket a newer
// daemon adds does not paint a healthy channel as a fault.
export function decodeQualityTone(
  quality: string,
): "ok" | "warn" | "err" | "neutral" {
  switch (quality) {
    case "clean":
    case "fair":
      return "ok";
    case "marginal":
      return "warn";
    case "poor":
      return "err";
    default:
      return "neutral";
  }
}

// SignalQualityChip is the DECODE-health indicator: a clean/fair/marginal/poor
// pill (decodeQualityTone), with the measured carrier offset in its tooltip,
// plus the numeric frame-error percentage and attempt count behind that bucket
// when the backend provides them (P25 TSBK / TETRA BSCH). Showing the number
// matters: each bucket covers a range, so 30 % and 60 % both read "poor".
// Decode SUCCESS is a different axis from the raw symbol SNR
// (SymbolQualityChip) and the front-end level.
export function SignalQualityChip({
  quality,
  offsetHz,
  errorRatePct,
  attempts,
  protocol,
  wideband,
}: {
  quality: string;
  offsetHz?: number;
  errorRatePct?: number | null;
  attempts?: number | null;
  protocol?: string | null;
  wideband?: boolean;
}) {
  const tone = decodeQualityTone(quality);
  const offset =
    offsetHz != null ? ` · offset ${offsetHz > 0 ? "+" : ""}${offsetHz} Hz` : "";
  const hasRate = errorRatePct != null && Number.isFinite(errorRatePct);
  const label = frameErrorLabel(protocol);
  const attCount =
    attempts != null && Number.isFinite(attempts) && attempts > 0
      ? Math.round(attempts)
      : null;
  const rateDetail = hasRate
    ? `; ${label} frame-error rate ${errorRatePct.toFixed(1)}%` +
      (attCount != null ? ` over ${attCount.toLocaleString()} attempts` : "") +
      ` (${wideband ? "rolling ~30 s" : "cumulative since this channel was tuned"}): ` +
      "Viterbi/CRC-failed frames, not RF SNR or pre-FEC BER"
    : "";
  return (
    <span
      className="inline-flex items-center gap-1"
      title={`control-channel decode health (frame-error rate): ${quality}${offset}${rateDetail} — a different axis from raw symbol SNR`}
    >
      <Badge tone={tone}>decode: {quality}</Badge>
      {hasRate && (
        <span className="font-mono text-xs text-muted">
          {label} err {errorRatePct.toFixed(1)}%
        </span>
      )}
    </span>
  );
}

// SymbolQualityChip is the SYMBOL-quality indicator: the clean/marginal/poor
// verdict from the raw recovered symbols (an MER-like SNR on the C4FM soft
// track or the P25 CQPSK symbol points, level balance otherwise). It reads the
// constellation/eye the DSP actually sees, so it can say "poor" while the
// control channel still decodes cleanly (decode: clean) — the two are
// deliberately distinct axes.
export function SymbolQualityChip({ quality }: { quality: Quality | null }) {
  const verdict = qualityVerdict(quality);
  const tone =
    verdict === "clean"
      ? "ok"
      : verdict === "marginal"
        ? "warn"
        : verdict === "poor"
          ? "err"
          : "neutral";
  // Say WHICH measurement produced the verdict. The MER-like SNR exists on a
  // 4-level (C4FM) soft track and on P25 CQPSK symbol points; on TETRA and P25
  // Phase 2 there is neither and the verdict comes from level balance instead.
  // Naming it avoids the confusion of a "poor" chip with no visible reason next
  // to a clean decode.
  const detail = quality?.noSignal
    ? " — the symbol points look like noise (no steady carrier under them)"
    : quality?.snrDb != null
      ? quality.snrSource === "constellation"
        ? ` from symbol SNR (MER) ${quality.snrDb.toFixed(1)} dB, measured on the symbol points`
        : ` from level SNR (MER) ${quality.snrDb.toFixed(1)} dB`
      : quality
        ? ` from level balance ±${quality.balanceDev.toFixed(1)}% (no symbol SNR estimate for this modulation)`
        : "";
  return (
    <span
      title={`recovered-symbol quality${detail} — a different axis from control-channel decode health`}
    >
      <Badge tone={tone}>
        symbol: {verdict === "unknown" ? "acquiring…" : verdict}
      </Badge>
    </span>
  );
}

// SymbolSnrText is the symbol SNR as a number beside the chip ("SNR 14.2 dB",
// or "SNR no signal" when the symbol points look like noise). It renders
// nothing for a stream with no SNR estimate, so a TETRA row stays as it was.
export function SymbolSnrText({ quality }: { quality: Quality | null }) {
  const text = formatSymbolSnr(quality);
  if (text == null) return null;
  return (
    <span
      className="font-mono text-xs text-muted"
      title="Symbol SNR (MER-like) of the recovered symbols: 18 dB and up is clean, under 10 dB is poor"
    >
      SNR {text}
    </span>
  );
}

// SignalLevelBar renders the locked carrier's raw front-end level (mean channel
// power in dBFS) as a numeric read-out plus a small level bar, so an operator can
// aim an antenna or trim LNA gain against a live number instead of just the
// clean/marginal/poor pill. This is signal STRENGTH, not decode quality — a strong
// bar with a red quality chip means "plenty of signal, but something else (offset,
// overload, wrong colour code) is hurting the decode".
//
// The bar maps the useful SDR range −90…−20 dBFS to 0…100%. Colour is by level:
// green ≥ −45 dBFS, amber −45…−60, red below −60.
export function SignalLevelBar({ dbfs }: { dbfs: number }) {
  const floorDb = -90;
  const ceilDb = -20;
  const pct = Math.max(
    0,
    Math.min(100, ((dbfs - floorDb) / (ceilDb - floorDb)) * 100),
  );
  const color = dbfs >= -45 ? "#34d399" : dbfs >= -60 ? "#fbbf24" : "#f87171";
  return (
    <span
      className="inline-flex items-center gap-1.5"
      title={`signal level ${dbfs.toFixed(1)} dBFS (mean channel power) — aim antenna / trim LNA gain to maximise`}
    >
      <span
        className="inline-block h-1.5 w-12 rounded-full bg-panel overflow-hidden"
        aria-hidden
      >
        <span
          className="block h-full rounded-full"
          style={{ width: `${pct}%`, backgroundColor: color }}
        />
      </span>
      <span className="font-mono text-xs text-muted">{dbfs.toFixed(1)} dBFS</span>
    </span>
  );
}

// CallHealth renders a compact per-call signal-health readout from the figures
// the daemon stamps on a call. SNR (dB) and EVM (%) are the true decode-quality
// numbers — the ones to compare against another decoder — and are measured only
// by the P25 Phase 1 chains today; signal level (dBFS) is front-end power. When a
// call carries none of them (most protocols, currently), renders an em dash so a
// history table cell is never blank.
//
// Tone thresholds match the C4FM regime GopherTrunk targets: SNR ≥18 dB clean /
// ≥10 marginal / below poor; EVM ≤10% clean / ≤20 marginal / above poor.
export function CallHealth({
  evmPct,
  snrDb,
  signalDbfs,
}: {
  evmPct?: number | null;
  snrDb?: number | null;
  signalDbfs?: number | null;
}) {
  const hasSNR = snrDb != null && Number.isFinite(snrDb);
  const hasEVM = evmPct != null && Number.isFinite(evmPct);
  const hasLevel = signalDbfs != null && Number.isFinite(signalDbfs);
  if (!hasSNR && !hasEVM && !hasLevel) {
    return <span className="text-muted text-xs">—</span>;
  }
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      {hasSNR && (
        <Badge tone={snrDb! >= 18 ? "ok" : snrDb! >= 10 ? "warn" : "err"}>
          SNR {snrDb!.toFixed(1)} dB
        </Badge>
      )}
      {hasEVM && (
        <Badge tone={evmPct! <= 10 ? "ok" : evmPct! <= 20 ? "warn" : "err"}>
          EVM {evmPct!.toFixed(1)}%
        </Badge>
      )}
      {hasLevel && <SignalLevelBar dbfs={signalDbfs!} />}
    </span>
  );
}

// SignalSummary is the combined at-a-glance banner: DECODE health, SYMBOL
// quality, and front-end LEVEL side by side and clearly labelled, so the same
// carrier reads consistently across the Dashboard, Scanner, and Plots hub
// instead of one page saying "clean" and another "poor" for what are actually
// two different measurements. Feed it the locked system's decode fields (from
// GET /api/v1/scanner) and the live symbol Quality (useSignalQuality).
export function SignalSummary({
  name,
  decodeQuality,
  offsetHz,
  decodeErrorRatePct,
  decodeErrorAttempts,
  protocol,
  wideband,
  signalDbfs,
  symbolQuality,
  status,
}: {
  // Optional leading label — the system name — so a stack of per-system
  // summaries says which system each row is for. Absent on the single-summary
  // views (Plots hub).
  name?: string;
  decodeQuality?: string | null;
  offsetHz?: number;
  decodeErrorRatePct?: number | null;
  decodeErrorAttempts?: number | null;
  protocol?: string | null;
  wideband?: boolean;
  signalDbfs?: number | null;
  symbolQuality: Quality | null;
  status?: "connecting" | "open" | "closed" | "idle";
}) {
  const hasLevel = signalDbfs != null && Number.isFinite(signalDbfs);
  return (
    <div className="panel flex flex-wrap items-center gap-3 px-3 py-2 text-sm">
      {name ? (
        <span className="font-medium text-xs truncate max-w-[10rem]" title={name}>
          {name}
        </span>
      ) : null}
      <span className="text-muted text-xs uppercase tracking-wider">Signal</span>
      {decodeQuality ? (
        <SignalQualityChip
          quality={decodeQuality}
          offsetHz={offsetHz}
          errorRatePct={decodeErrorRatePct}
          attempts={decodeErrorAttempts}
          protocol={protocol}
          wideband={wideband}
        />
      ) : (
        <span title="No locked control channel decoding yet">
          <Badge tone="neutral">decode: —</Badge>
        </span>
      )}
      <SymbolQualityChip quality={symbolQuality} />
      <SymbolSnrText quality={symbolQuality} />
      {symbolQuality && (
        <span className="font-mono text-xs text-muted">
          balance ±{symbolQuality.balanceDev.toFixed(1)}%
        </span>
      )}
      {hasLevel && <SignalLevelBar dbfs={signalDbfs!} />}
      {status && (
        <span className="ml-auto text-xs text-muted">
          {status === "open"
            ? "live"
            : status === "connecting"
              ? "connecting…"
              : status === "closed"
                ? "offline"
                : "idle"}
        </span>
      )}
    </div>
  );
}

// SystemSignalMeter renders one SignalSummary row for a single trunked system —
// the fix for "one signal meter no matter how many systems". The DECODE and
// LEVEL axes come from the system's own hunt status (per-system, from GET
// /api/v1/scanner); the SYMBOL axis opens a /diag/symbols stream on the SDR
// carrying THIS system's control channel (`target`) rather than a single shared
// control SDR. `target` is null for a system that isn't locked or maps to no
// in-band SDR, in which case no stream is opened (the symbol chip reads
// "acquiring…") — so an idle/hunting system costs no DSP chain, and on a shared
// control tuner only the currently-decoding system streams.
export function SystemSignalMeter({
  system,
  target,
}: {
  system: SystemHuntStatusDTO;
  target: SymbolTarget | null;
}) {
  const { quality, status } = useSymbolQualityStream(target);
  return (
    <SignalSummary
      name={system.name}
      decodeQuality={
        system.has_decode_health ? system.decode_quality : null
      }
      offsetHz={system.carrier_offset_hz}
      decodeErrorRatePct={
        system.has_decode_health ? system.decode_error_rate_pct : null
      }
      decodeErrorAttempts={
        system.has_decode_health ? system.decode_error_attempts : null
      }
      protocol={system.protocol}
      wideband={!!system.wideband_serial}
      signalDbfs={system.has_signal ? system.signal_dbfs : null}
      symbolQuality={quality}
      status={target ? status : undefined}
    />
  );
}
