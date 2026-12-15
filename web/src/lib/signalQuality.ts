// signalQuality — the recovered-symbol quality math shared by the Histogram
// panel and the Plots-hub verdict. A clean 4-level (C4FM / CQPSK) control
// channel is scrambled, so each level sits near 25%; a collapsed slicer skews
// the distribution. The C4FM soft track additionally yields a per-level
// mean/spread and an MER-like SNR (a "level meter"). P25 CQPSK has no soft
// track; its SNR comes from the equalized symbol points instead (#1496).

export const WINDOW_SYMBOLS = 4000;
export const CARDINALITY = 4;

// The fewest symbol points the constellation SNR is computed from. The
// estimate rests on a fourth moment, which a short window does not settle.
export const MIN_CONSTELLATION_POINTS = 200;

// The constellation SNR is capped here, as the daemon caps its per-call SNR:
// a window with almost no spread (a synthetic stream) would read hundreds.
export const SNR_CEIL_DB = 60;

export interface Quality {
  pct: number[]; // % per dibit bin
  total: number;
  balanceDev: number; // max |bin% − ideal%|
  // MER-like symbol SNR: from the C4FM soft track, or from the symbol points
  // of a constant-modulus constellation (P25 CQPSK). null when the stream has
  // neither, and when noSignal is set.
  snrDb: number | null;
  // Which measurement snrDb (or noSignal) came from.
  snrSource: "soft" | "constellation" | null;
  // The symbol points look like noise: no steady carrier under them, so there
  // is no SNR to state. Only the constellation estimate can say this.
  noSignal: boolean;
  levels: { mean: number; std: number }[] | null;
}

// ConstellationPoints are the complex symbol points of a stream (sym_i /
// sym_q). Pass them to computeQuality ONLY for a stream whose points are the
// symbols themselves and sit on one circle (see constantModulusSymbols in
// api/symbols.ts): the estimate below is wrong on anything else.
export interface ConstellationPoints {
  i: number[];
  q: number[];
}

// constellationSnr estimates the SNR of constant-modulus symbol points from
// their second and fourth moments (M2M4), the estimator the daemon uses for a
// P25 CQPSK call's SNR (metrics.SNRM2M4Constellation). With M2 = E|r|² and
// M4 = E|r|⁴, a signal of power S on one circle in Gaussian noise of power N
// gives M2 = S + N and M4 = S² + 4SN + 2N², so
//
//	S = √(2·M2² − M4),  N = M2 − S,  SNR = S / N.
//
// It needs no decisions, so wrong dibits do not flatter it. What it cannot do
// is tell noise from a perfect signal by its formula alone: Gaussian noise has
// M4 = 2·M2², which puts 2·M2² − M4 at zero, and a window of it on either side.
// Zero or below is an empty channel, not a clean one, and it is reported as
// noSignal, never as a number. Through the daemon's CQPSK receiver about 24 in
// 25 windows of 4000 noise symbols land there; the rest read −5 dB or lower,
// which grades poor all the same (measured for issue #1518).
//
// Measured through that receiver on a synthetic π/4-DQPSK signal in white
// noise (Es/N0 → reading, dibit errors): 30 dB → 25.1; 25 → 22.2; 20 → 18.1,
// none; 15 → 13.4, 0.04 %; 12 → 10.3, 1.2 %; 10 → 8.2, 4.9 %; 8 → 5.9, 13.5 %;
// 6 → 3.2, where the receiver is losing the signal. It reads about 2 dB under
// Es/N0 and tops out near 27.6 dB on a noiseless input (the receiver's own
// residual).
export function constellationSnr(
  points: ConstellationPoints,
): { snrDb: number | null; noSignal: boolean } {
  const n = Math.min(points.i.length, points.q.length);
  if (n < MIN_CONSTELLATION_POINTS) return { snrDb: null, noSignal: false };
  let m2 = 0;
  let m4 = 0;
  for (let k = 0; k < n; k++) {
    const p = points.i[k] * points.i[k] + points.q[k] * points.q[k];
    m2 += p;
    m4 += p * p;
  }
  m2 /= n;
  m4 /= n;
  if (!Number.isFinite(m2) || !Number.isFinite(m4) || m2 <= 0) {
    return { snrDb: null, noSignal: false };
  }
  const disc = 2 * m2 * m2 - m4;
  if (disc <= 0) return { snrDb: null, noSignal: true };
  const signal = Math.sqrt(disc);
  const noise = m2 - signal;
  if (noise <= 0) return { snrDb: SNR_CEIL_DB, noSignal: false };
  return {
    snrDb: Math.min(SNR_CEIL_DB, 10 * Math.log10(signal / noise)),
    noSignal: false,
  };
}

// appendWindow adds a frame's values to a rolling window and keeps the newest
// WINDOW_SYMBOLS of them.
export function appendWindow(window: number[], frame: number[]): number[] {
  const all = window.concat(frame);
  return all.length > WINDOW_SYMBOLS ? all.slice(all.length - WINDOW_SYMBOLS) : all;
}

export function computeQuality(
  dibits: number[],
  soft: number[],
  points?: ConstellationPoints | null,
): Quality {
  const cnt = new Array(CARDINALITY).fill(0);
  for (const d of dibits) if (d >= 0 && d < CARDINALITY) cnt[d]++;
  const total = dibits.length;
  const pct = cnt.map((c) => (total > 0 ? (100 * c) / total : 0));
  const ideal = 100 / CARDINALITY;
  const balanceDev = pct.reduce((m, p) => Math.max(m, Math.abs(p - ideal)), 0);

  // Per-level soft stats + MER-like SNR, when the soft track is aligned.
  let snrDb: number | null = null;
  let snrSource: Quality["snrSource"] = null;
  let noSignal = false;
  let levels: { mean: number; std: number }[] | null = null;
  if (soft.length > 0 && soft.length === dibits.length) {
    const sum = new Array(CARDINALITY).fill(0);
    const sumsq = new Array(CARDINALITY).fill(0);
    for (let i = 0; i < dibits.length; i++) {
      const d = dibits[i];
      if (d < 0 || d >= CARDINALITY) continue;
      sum[d] += soft[i];
      sumsq[d] += soft[i] * soft[i];
    }
    levels = [];
    let grandSum = 0;
    let noise = 0;
    let signal = 0;
    for (let d = 0; d < CARDINALITY; d++) {
      const c = cnt[d];
      const mean = c > 0 ? sum[d] / c : 0;
      const varr = c > 0 ? Math.max(0, sumsq[d] / c - mean * mean) : 0;
      levels.push({ mean, std: Math.sqrt(varr) });
      grandSum += sum[d];
      noise += c * varr;
    }
    const mu = total > 0 ? grandSum / total : 0;
    for (let d = 0; d < CARDINALITY; d++) {
      signal += cnt[d] * (levels[d].mean - mu) * (levels[d].mean - mu);
    }
    if (total > 0 && noise > 0) {
      snrDb = 10 * Math.log10(signal / noise);
      snrSource = "soft";
    }
  }
  // No soft SNR: a constant-modulus constellation has its own estimate.
  if (snrDb == null && points) {
    const est = constellationSnr(points);
    if (est.snrDb != null || est.noSignal) {
      snrDb = est.snrDb;
      noSignal = est.noSignal;
      snrSource = "constellation";
    }
  }
  return { pct, total, balanceDev, snrDb, snrSource, noSignal, levels };
}

export type Verdict = "clean" | "marginal" | "poor" | "unknown";

// qualityVerdict buckets a Quality into a clean/marginal/poor pill for the
// at-a-glance readout, preferring the symbol SNR (C4FM soft track, or the P25
// CQPSK constellation) when present and otherwise falling back to how evenly
// the four levels balance (a collapsed slicer skews it far off the 25% ideal).
// Returns "unknown" until enough symbols have accumulated to be meaningful.
//
// Symbol points that look like noise are "poor" whatever the balance says:
// noise slices into four even bins, which is exactly what the balance test
// calls clean.
export function qualityVerdict(q: Quality | null): Verdict {
  if (!q || q.total < 200) return "unknown";
  if (q.noSignal) return "poor";
  if (q.snrDb != null) {
    if (q.snrDb >= 18) return "clean";
    if (q.snrDb >= 10) return "marginal";
    return "poor";
  }
  // No SNR for this modulation (TETRA, P25 Phase 2): judge by level balance.
  // A healthy scrambled channel stays within a few points of 25%; a closing
  // eye collapses it.
  if (q.balanceDev <= 6) return "clean";
  if (q.balanceDev <= 12) return "marginal";
  return "poor";
}

// formatSymbolSnr is the one way the symbol SNR is put into words: "12.3 dB",
// "no signal" when the symbol points look like noise, and null when the stream
// has no SNR estimate at all (the caller shows its own placeholder).
export function formatSymbolSnr(q: Quality | null | undefined): string | null {
  if (!q) return null;
  if (q.noSignal) return "no signal";
  if (q.snrDb == null) return null;
  return `${q.snrDb.toFixed(1)} dB`;
}
