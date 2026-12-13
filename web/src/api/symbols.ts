// Recovered-symbol stream client. Mirrors WS /api/v1/diag/symbols.
// Same connect/reconnect scaffolding openIQStream (api/diag.ts) uses.

import { type ClientConfig, webSocketURL } from "./client";
import {
  openReconnectingSocket,
  type SocketStatus,
} from "./reconnectingSocket";
import type { SpectrumDevice } from "./spectrum";
import type { SystemHuntStatusDTO } from "./types";

export interface SymbolFrame {
  ts_ns: number;
  symbol_rate_hz: number;
  center_hz: number;
  offset_hz: number;
  // Pre-slicer soft waveform; empty when the demod path has no soft tap
  // (e.g. P25 CQPSK). When present it is aligned index-for-index with
  // dibits.
  soft: number[];
  // Complex symbol-decision points (the true constellation): in-phase /
  // quadrature components sampled at each symbol instant. Populated only
  // on the linear/CQPSK path; empty on C4FM. When present they are
  // aligned index-for-index with dibits.
  sym_i: number[];
  sym_q: number[];
  // Bounded window of oversampled, AGC-scaled matched-filter output
  // (eye_sps samples per symbol) for the C4FM eye diagram; empty on
  // CQPSK. Fold over eye_sps to render the 4-level eye.
  eye_soft: number[];
  eye_sps: number;
  // Sliced decisions: 0..3 when is_bits is false, 0..1 when true.
  dibits: number[];
  is_bits: boolean;
  base_idx: number;
  // Receiver-state metrics for the Tuning panel. carrier_offset_hz is the
  // AFC estimate (C4FM) or carrier-recovery estimate (CQPSK); agc_level
  // the C4FM symbol-AGC mean|x| or CQPSK matched-filter gain; agc_target
  // the C4FM AGC target (0 on CQPSK); clock_mu/clock_sps the symbol-clock
  // loop state; cma_error the CQPSK equalizer convergence proxy (0 on C4FM).
  carrier_offset_hz: number;
  agc_level: number;
  agc_target: number;
  clock_mu: number;
  clock_sps: number;
  cma_error: number;
}

// autoProtoFor picks the symbol-stream receiver for a device in the panels'
// "Auto" mode. It prefers the daemon's protocol-aware symbol_proto and only
// falls back to inferring one from p25_modulation for a daemon too old to send
// it.
//
// The distinction matters: p25_modulation is populated only for P25 Phase 1
// systems, so on a TETRA, TETRA DMO or DMR rig it is absent and the fallback
// yields p25-c4fm. That opens a 4-level C4FM receiver on a π/4-DQPSK carrier,
// whose soft track is meaningless but non-empty — which is what made the
// symbol-quality chip compute an MER around 9 dB and read "symbol: poor"
// permanently while the decode chip correctly read "decode: clean".
export function autoProtoFor(
  device: { symbol_proto?: string; p25_modulation?: string } | null | undefined,
): string {
  return device?.symbol_proto || demodModeToProto(device?.p25_modulation);
}

// Map a device's reported P25 demod mode (from SpectrumDevice
// .p25_modulation — the daemon's canonical "c4fm"/"cqpsk", with the
// other ParseDemodMode spellings tolerated) to the symbol-stream proto
// selector. Unknown / empty falls back to C4FM, matching the receiver's
// default. Prefer autoProtoFor, which consults the protocol-aware
// symbol_proto first.
export function demodModeToProto(mod: string | undefined | null): string {
  switch ((mod ?? "").toLowerCase()) {
    case "cqpsk":
    case "lsm":
    case "linear":
      return "p25-cqpsk";
    case "tetra":
    case "pi/4-dqpsk":
    case "pi4dqpsk":
    case "dqpsk":
      return "tetra";
    default:
      return "p25-c4fm";
  }
}

// constantModulusSymbols reports whether a receiver's sym_i / sym_q points are
// the symbols themselves, all on one circle, which is what the constellation
// SNR estimate (lib/signalQuality.ts) assumes. Only P25 CQPSK is: its points
// are the equalized, de-rotated π/4-DQPSK symbols.
//
// TETRA and P25 Phase 2 also send points, but theirs are the DIFFERENCE
// between consecutive symbols (s·conj(previous)). Measured through the
// daemon's receivers, the estimate on those reads about 3.5 dB low on a good
// signal and, from roughly 5 dB Es/N0 down to pure noise, lands in the region
// the formula treats as noise-free. They keep the level-balance verdict until
// they have an estimator of their own.
export function constantModulusSymbols(proto: string | null | undefined): boolean {
  return proto === "p25-cqpsk";
}

// SymbolTarget names the one /diag/symbols receiver a symbol-quality stream
// should open: which SDR (serial), which receiver to demodulate it with
// (proto), and the control-channel offset from the SDR's centre (Hz). A
// per-system meter builds one of these from the system's locked frequency and
// its SDR; a null target opens no stream at all.
export interface SymbolTarget {
  serial: string;
  proto: string;
  offset: number;
}

// symbolProtoForProtocol maps a trunking system's protocol string (as sent in
// SystemHuntStatusDTO.protocol) to the /diag/symbols receiver selector, so a
// per-system meter can pick a receiver from the SYSTEM's own protocol when
// neither the system's row nor the device it sits on can say (an older daemon).
// Mirrors the daemon's symbolProtoOf (cmd/gophertrunk/spectrum_provider.go). Returns "" for protocols with no
// symbol-scope receiver, so the caller opens no stream rather than a wrong one.
//
// P25 Phase 1 can't distinguish C4FM from CQPSK by protocol alone (the demod
// mode isn't on the wire here), so it defaults to the C4FM receiver — the same
// default the daemon's ParseDemodMode uses. Prefer the matched device's
// symbol_proto, which does carry the resolved C4FM/CQPSK, when it is present.
export function symbolProtoForProtocol(protocol: string): string {
  switch ((protocol ?? "").toLowerCase()) {
    case "p25":
    case "p25-phase1":
    case "p25p1":
      return "p25-c4fm";
    case "p25-phase2":
    case "p25p2":
      return "p25-phase2";
    case "tetra":
    case "tetra-dmo":
    case "dmo":
      // DMO reuses the TMO physical layer (π/4-DQPSK), same receiver.
      return "tetra";
    case "dmr":
    case "dmr-tier2":
    case "dmr-tier1":
      return "dmr";
    case "nxdn":
      return "nxdn";
    default:
      // MPT1327, EDACS, … have no symbol-scope receiver yet.
      return "";
  }
}

// symbolTargetForSystem resolves the /diag/symbols target for one locked
// trunked system: the SDR whose passband contains the system's locked control
// channel, demodulated with that system's receiver, offset from the SDR centre.
// Returns null when the system isn't locked, carries no lock frequency, sits on
// no in-band SDR, or has no symbol-scope receiver — in every such case the
// caller opens NO stream (so an idle/hunting system never spins up a DSP chain,
// and on a shared control tuner only the currently-decoding system streams).
//
// The SDR is the one decoding the system when the daemon names it (a wideband
// system's wideband_serial) and its passband holds the channel: the meter then
// reads the signal the decoder reads, not a neighbour's. Otherwise matching
// mirrors the daemon's system↔device association (a control channel is in a
// device's passband when |cc − centre| ≤ sample_rate/2), choosing the
// nearest-centre device when several span it.
//
// The receiver is the system's own (symbol_proto on its row, from its
// configuration). An SDR's row names only one receiver, so taking it from the
// SDR gave a CQPSK system a C4FM receiver whenever its SDR was labelled for a
// C4FM system in the same passband (#1495). The SDR's selector, then the
// protocol's default, remain the fallback for a daemon too old to send the
// system's.
export function symbolTargetForSystem(
  devices: SpectrumDevice[],
  system: SystemHuntStatusDTO,
): SymbolTarget | null {
  if (system.state !== "locked") return null;
  const freq = system.locked_freq_hz;
  if (!freq) return null;

  const spans = (d: SpectrumDevice): boolean =>
    !!d.sample_rate_hz &&
    !!d.center_hz &&
    Math.abs(freq - d.center_hz) <= d.sample_rate_hz / 2;

  let best: SpectrumDevice | null = null;
  if (system.wideband_serial) {
    best =
      devices.find((d) => d.serial === system.wideband_serial && spans(d)) ??
      null;
  }
  if (!best) {
    let bestDelta = Infinity;
    for (const d of devices) {
      if (!spans(d)) continue;
      const delta = Math.abs(freq - d.center_hz);
      if (delta < bestDelta) {
        best = d;
        bestDelta = delta;
      }
    }
  }
  if (!best) return null;

  const proto =
    system.symbol_proto !== undefined
      ? system.symbol_proto
      : best.symbol_proto || symbolProtoForProtocol(system.protocol);
  if (!proto) return null;
  return { serial: best.serial, proto, offset: freq - best.center_hz };
}

export type SymbolFrameHandler = (f: SymbolFrame) => void;
export type StatusHandler = (s: SocketStatus) => void;

export interface SymbolStream {
  close(): void;
}

export interface SymbolOptions {
  serial: string;
  // Receiver selector: "p25-c4fm" (soft + dibits) or "p25-cqpsk"
  // (dibits only). Default "p25-c4fm".
  proto?: string;
  // Frequency offset in Hz, relative to the SDR centre, tuned down to
  // baseband before channelizing. Default 0.
  offset?: number;
  /** Fired once when the stream gives up on this device; re-enumerate. */
  onGone?: () => void;
  onFrame: SymbolFrameHandler;
  onStatus?: StatusHandler;
}

export function symbolWebSocketURL(cfg: ClientConfig, opts: SymbolOptions): string {
  const params = new URLSearchParams({ device: opts.serial });
  if (opts.proto) params.set("proto", opts.proto);
  if (opts.offset != null && opts.offset !== 0)
    params.set("offset", String(Math.round(opts.offset)));
  return webSocketURL(cfg, `/api/v1/diag/symbols?${params.toString()}`);
}

export function openSymbolStream(
  cfg: ClientConfig,
  opts: SymbolOptions,
): SymbolStream {
  return openReconnectingSocket({
    url: () => symbolWebSocketURL(cfg, opts),
    onStatus: opts.onStatus,
    onGone: opts.onGone,
    onMessage: (data) => {
      try {
        const frame = JSON.parse(data) as SymbolFrame;
        if (frame && Array.isArray(frame.dibits)) {
          opts.onFrame(frame);
        }
      } catch {
        // Drop malformed.
      }
    },
  });
}
