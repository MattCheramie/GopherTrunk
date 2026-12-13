import { describe, it, expect } from "vitest";
import {
  appendWindow,
  computeQuality,
  constellationSnr,
  formatSymbolSnr,
  qualityVerdict,
  SNR_CEIL_DB,
  WINDOW_SYMBOLS,
  type Quality,
} from "./signalQuality";
// Symbol points as the daemon's CQPSK symbol scope emits them: a signal at two
// Es/N0 and the empty channel. Written, and kept in step with the receiver, by
// internal/scanner/symbolscope (TestCQPSKPointFixtureMatchesTheEngine).
import cqpskPoints from "./testdata/p25_cqpsk_symbol_points.json";

function fixtureCase(name: string): { i: number[]; q: number[] } {
  const c = cqpskPoints.cases.find((x) => x.name === name);
  if (!c) throw new Error(`fixture has no case ${name}`);
  return { i: c.sym_i, q: c.sym_q };
}

// A small seeded generator, so the synthetic cases are the same on every run.
function gaussians(seed: number): () => number {
  let state = seed >>> 0;
  const uniform = () => {
    state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
    return (state + 0.5) / 4294967296;
  };
  return () =>
    Math.sqrt(-2 * Math.log(uniform())) * Math.cos(2 * Math.PI * uniform());
}

// n points on the unit circle (eight phases, as π/4-DQPSK symbols are) with
// complex Gaussian noise of the given total power added.
function noisyCircle(n: number, noisePower: number, seed = 1) {
  const g = gaussians(seed);
  const sigma = Math.sqrt(noisePower / 2);
  const i: number[] = [];
  const q: number[] = [];
  for (let k = 0; k < n; k++) {
    const phase = ((k * 3) % 8) * (Math.PI / 4);
    i.push(Math.cos(phase) + sigma * g());
    q.push(Math.sin(phase) + sigma * g());
  }
  return { i, q };
}

// Balanced dibits, so a verdict is not held back by the symbol count.
function dibitsOf(n: number): number[] {
  return Array.from({ length: n }, (_, k) => k % 4);
}

describe("computeQuality", () => {
  it("reports an even 4-level distribution as balanced", () => {
    const dibits = [0, 1, 2, 3, 0, 1, 2, 3];
    const q = computeQuality(dibits, []);
    expect(q.total).toBe(8);
    expect(q.balanceDev).toBeCloseTo(0, 5); // each level exactly 25%
    expect(q.snrDb).toBeNull(); // no soft track
  });

  it("flags a collapsed slicer as far off balance", () => {
    const dibits = new Array(100).fill(0); // all in one bin
    const q = computeQuality(dibits, []);
    expect(q.balanceDev).toBeCloseTo(75, 5); // 100% vs 25% ideal
  });

  it("computes an SNR from an aligned soft track", () => {
    // Four tight, well-separated levels → high SNR.
    const dibits: number[] = [];
    const soft: number[] = [];
    const means = [-3, -1, 1, 3];
    for (let i = 0; i < 400; i++) {
      const d = i % 4;
      dibits.push(d);
      // Small intra-level jitter (not parity-locked to d, so each level has a
      // real, non-zero spread → finite noise).
      soft.push(means[d] + ((i % 3) - 1) * 0.02);
    }
    const q = computeQuality(dibits, soft);
    expect(q.snrDb).not.toBeNull();
    expect(q.snrDb!).toBeGreaterThan(18);
  });

  it("ignores a misaligned soft track (no SNR)", () => {
    const q = computeQuality([0, 1, 2, 3], [0.1, 0.2]); // lengths differ
    expect(q.snrDb).toBeNull();
  });

  it("says which measurement an SNR came from", () => {
    const soft = [-3, -1, 1, 3, -3.1, -0.9, 1.1, 2.9];
    expect(computeQuality([0, 1, 2, 3, 0, 1, 2, 3], soft).snrSource).toBe("soft");
    expect(computeQuality([0, 1, 2, 3], []).snrSource).toBeNull();
    const pts = noisyCircle(1000, 0.01);
    expect(computeQuality(dibitsOf(1000), [], pts).snrSource).toBe("constellation");
  });

  it("prefers the soft track when a stream has both", () => {
    const dibits = dibitsOf(400);
    const soft = dibits.map((d, k) => [-3, -1, 1, 3][d] + ((k % 3) - 1) * 0.02);
    const q = computeQuality(dibits, soft, noisyCircle(400, 1));
    expect(q.snrSource).toBe("soft");
    expect(q.snrDb!).toBeGreaterThan(18);
  });

  it("leaves a stream alone when no points are passed (TETRA, P25 Phase 2)", () => {
    const q = computeQuality(dibitsOf(1000), []);
    expect(q.snrDb).toBeNull();
    expect(q.noSignal).toBe(false);
    expect(qualityVerdict(q)).toBe("clean"); // level balance, as before
  });
});

// #1496: P25 CQPSK has no soft track; its SNR comes from the symbol points.
describe("constellation SNR (P25 CQPSK)", () => {
  it("reads the true SNR of points on one circle in Gaussian noise", () => {
    for (const trueDb of [25, 20, 15, 10, 6]) {
      const est = constellationSnr(noisyCircle(4000, 10 ** (-trueDb / 10), trueDb));
      expect(est.noSignal).toBe(false);
      expect(est.snrDb!).toBeGreaterThan(trueDb - 1);
      expect(est.snrDb!).toBeLessThan(trueDb + 1);
    }
  });

  it("reads the daemon's CQPSK points about 2 dB under the channel's Es/N0", () => {
    // Measured through the receiver: Es/N0 20 dB reads 18.1, 10 dB reads 8.2.
    const at20 = computeQuality(dibitsOf(800), [], fixtureCase("es_n0_20db"));
    expect(at20.snrSource).toBe("constellation");
    expect(at20.snrDb!).toBeGreaterThan(16.5);
    expect(at20.snrDb!).toBeLessThan(19.5);
    expect(qualityVerdict(at20)).not.toBe("poor");

    const at10 = computeQuality(dibitsOf(800), [], fixtureCase("es_n0_10db"));
    expect(at10.snrDb!).toBeGreaterThan(6.5);
    expect(at10.snrDb!).toBeLessThan(9.5);
    expect(qualityVerdict(at10)).toBe("poor");
  });

  // The moment formula alone reads an empty channel as its noise-free maximum
  // (2·M2² − M4 is zero or negative for Gaussian noise). Taken at face value
  // that is "60 dB, clean" on dead air.
  it("reads the daemon's empty channel as no signal, not as a clean one", () => {
    const q = computeQuality(dibitsOf(800), [], fixtureCase("noise"));
    expect(q.noSignal).toBe(true);
    expect(q.snrDb).toBeNull();
    expect(q.snrSource).toBe("constellation");
    expect(qualityVerdict(q)).toBe("poor");
    expect(formatSymbolSnr(q)).toBe("no signal");
  });

  it("never reads Gaussian noise as a usable signal", () => {
    for (let seed = 1; seed <= 20; seed++) {
      const g = gaussians(seed);
      const i = Array.from({ length: 4000 }, () => g());
      const q = Array.from({ length: 4000 }, () => g());
      const est = constellationSnr({ i, q });
      // Either no carrier at all, or a figure far under the 10 dB that
      // separates poor from marginal.
      if (!est.noSignal) expect(est.snrDb!).toBeLessThan(0);
      expect(qualityVerdict(computeQuality(dibitsOf(4000), [], { i, q }))).toBe("poor");
    }
  });

  it("caps a window with no spread at all", () => {
    const est = constellationSnr(noisyCircle(1000, 0));
    expect(est).toEqual({ snrDb: SNR_CEIL_DB, noSignal: false });
  });

  it("gives no estimate from too few points", () => {
    expect(constellationSnr(noisyCircle(100, 0.01))).toEqual({ snrDb: null, noSignal: false });
    const q = computeQuality(dibitsOf(1000), [], noisyCircle(100, 0.01));
    expect(q.snrSource).toBeNull();
    expect(qualityVerdict(q)).toBe("clean"); // falls back to level balance
  });

  it("gives no estimate from points that are not numbers", () => {
    const pts = noisyCircle(1000, 0.01);
    pts.i[500] = Number.NaN;
    expect(constellationSnr(pts)).toEqual({ snrDb: null, noSignal: false });
  });

  it("uses the shorter of two uneven tracks", () => {
    const pts = noisyCircle(1000, 0.01);
    pts.q.length = 600;
    const est = constellationSnr(pts);
    expect(est.snrDb!).toBeGreaterThan(19);
    expect(est.snrDb!).toBeLessThan(21);
  });
});

describe("appendWindow", () => {
  it("keeps the newest WINDOW_SYMBOLS values", () => {
    let w: number[] = [];
    for (let k = 0; k < 5; k++) {
      w = appendWindow(w, Array.from({ length: 1000 }, (_, j) => k * 1000 + j));
    }
    expect(w.length).toBe(WINDOW_SYMBOLS);
    expect(w[0]).toBe(1000);
    expect(w[w.length - 1]).toBe(4999);
  });
});

describe("formatSymbolSnr", () => {
  const q: Quality = {
    pct: [],
    total: 1000,
    balanceDev: 0,
    snrDb: 14.24,
    snrSource: "soft",
    noSignal: false,
    levels: null,
  };
  it("puts a figure, no signal, or nothing into words", () => {
    expect(formatSymbolSnr(q)).toBe("14.2 dB");
    expect(formatSymbolSnr({ ...q, snrDb: null, noSignal: true })).toBe("no signal");
    expect(formatSymbolSnr({ ...q, snrDb: null, snrSource: null })).toBeNull();
    expect(formatSymbolSnr(null)).toBeNull();
  });
});

describe("qualityVerdict", () => {
  const base: Quality = {
    pct: [],
    total: 1000,
    balanceDev: 0,
    snrDb: null,
    snrSource: null,
    noSignal: false,
    levels: null,
  };

  it("is unknown until enough symbols accumulate", () => {
    expect(qualityVerdict(null)).toBe("unknown");
    expect(qualityVerdict({ ...base, total: 50 })).toBe("unknown");
  });

  it("buckets by SNR when a soft track is present", () => {
    expect(qualityVerdict({ ...base, snrDb: 20 })).toBe("clean");
    expect(qualityVerdict({ ...base, snrDb: 12 })).toBe("marginal");
    expect(qualityVerdict({ ...base, snrDb: 5 })).toBe("poor");
  });

  it("falls back to level balance when there is no SNR (e.g. TETRA)", () => {
    expect(qualityVerdict({ ...base, balanceDev: 3 })).toBe("clean");
    expect(qualityVerdict({ ...base, balanceDev: 9 })).toBe("marginal");
    expect(qualityVerdict({ ...base, balanceDev: 30 })).toBe("poor");
  });

  it("is poor when the symbol points look like noise, whatever the balance", () => {
    // Noise slices into four even bins: the balance test alone calls it clean.
    expect(qualityVerdict({ ...base, balanceDev: 1, noSignal: true })).toBe("poor");
  });
});
