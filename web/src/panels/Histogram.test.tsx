import { describe, it, expect, vi, beforeEach } from "vitest";
import { render as rtlRender, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// Panels render react-router links / read search params, so every
// render needs a Router context.
function render(ui: Parameters<typeof rtlRender>[0]) {
  return rtlRender(<MemoryRouter>{ui}</MemoryRouter>);
}

vi.mock("../api/spectrum", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/spectrum")>()),
  fetchSpectrumDevices: vi.fn(),
}));

vi.mock("../api/symbols", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/symbols")>()),
  openSymbolStream: vi.fn(),
}));

vi.mock("react-chartjs-2", () => ({ Bar: () => null }));
vi.mock("chart.js", () => {
  const noop = class {};
  return {
    Chart: { register: () => {} },
    BarElement: noop,
    CategoryScale: noop,
    Legend: noop,
    LinearScale: noop,
    Title: noop,
    Tooltip: noop,
  };
});

import { fetchSpectrumDevices } from "../api/spectrum";
import { openSymbolStream, type SymbolFrame } from "../api/symbols";
import cqpskPoints from "../lib/testdata/p25_cqpsk_symbol_points.json";
import { useShared } from "../store/shared";
import { Histogram } from "./Histogram";

function resetStore() {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    connected: true,
    wsStatus: "idle",
    mutations: null,
    lastError: null,
    events: [],
    activeCalls: [],
    devices: [],
    systems: [],
    talkgroups: [],
    health: null,
    audio: null,
    scanner: null,
  });
}

const ONE_DEVICE = [
  {
    serial: "rtl-1",
    driver: "rtlsdr",
    role: "control",
    center_hz: 851_012_500,
    sample_rate_hz: 2_048_000,
  },
];

// A CQPSK-shaped frame: no soft track, dibits and the symbol points of one of
// the fixture's cases (points the daemon's CQPSK symbol scope emitted).
function pointFrame(name: string): SymbolFrame {
  const c = cqpskPoints.cases.find((x) => x.name === name);
  if (!c) throw new Error(`fixture has no case ${name}`);
  return {
    ts_ns: 1,
    symbol_rate_hz: 4800,
    center_hz: 851_012_500,
    offset_hz: 0,
    soft: [],
    sym_i: c.sym_i,
    sym_q: c.sym_q,
    eye_soft: [],
    eye_sps: 0,
    dibits: c.sym_i.map((_, k) => k % 4),
    is_bits: false,
    base_idx: 0,
    carrier_offset_hz: 0,
    agc_level: 0,
    agc_target: 0,
    clock_mu: 0,
    clock_sps: 10,
    cma_error: 0,
  };
}

function streamOf(frame: SymbolFrame) {
  vi.mocked(openSymbolStream).mockImplementation((_cfg, opts) => {
    opts.onStatus?.("open");
    opts.onFrame(frame);
    return { close: vi.fn() };
  });
}

describe("Histogram panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
    window.localStorage.clear();
    vi.mocked(openSymbolStream).mockReturnValue({ close: vi.fn() });
  });

  it("renders an empty-state when no SDRs are available", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([]);
    render(<Histogram />);
    await waitFor(() => {
      expect(screen.getByText("No SDRs available")).toBeInTheDocument();
    });
    expect(openSymbolStream).not.toHaveBeenCalled();
  });

  it("derives a balance metric and MER from a C4FM frame", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue(ONE_DEVICE as never);
    vi.mocked(openSymbolStream).mockImplementation((_cfg, opts) => {
      opts.onStatus?.("open");
      // Four levels, evenly balanced, with tight clusters → finite SNR.
      opts.onFrame({
        ts_ns: 1,
        symbol_rate_hz: 4800,
        center_hz: 851_012_500,
        offset_hz: 0,
        soft: [-3.1, -0.9, 1.1, 2.9, -2.9, -1.1, 0.9, 3.1],
        sym_i: [],
        sym_q: [],
        eye_soft: [],
        eye_sps: 0,
        dibits: [0, 1, 2, 3, 0, 1, 2, 3],
        is_bits: false,
        base_idx: 0,
        carrier_offset_hz: 0,
        agc_level: 0,
        agc_target: 0,
        clock_mu: 0,
        clock_sps: 10,
        cma_error: 0,
      });
      return { close: vi.fn() };
    });

    render(<Histogram />);
    // Perfectly balanced → balance deviation 0.0%.
    await waitFor(() => {
      expect(screen.getByText("±0.0%")).toBeInTheDocument();
    });
    // A finite dB SNR readout is shown (clusters separated, zero variance
    // → very high but finite once rendered). Matched as a whole value: the
    // help text under the meters mentions dB too.
    expect(screen.getByText(/^-?\d+(\.\d+)? dB$/)).toBeInTheDocument();
  });
  // #1496: P25 CQPSK has no soft track, and its SNR read "— C4FM only".
  it("shows an SNR for P25 CQPSK from the symbol points", async () => {
    window.localStorage.setItem("gt.histogram.proto", "p25-cqpsk");
    vi.mocked(fetchSpectrumDevices).mockResolvedValue(ONE_DEVICE as never);
    streamOf(pointFrame("es_n0_20db"));

    render(<Histogram />);
    await waitFor(() => {
      expect(screen.getByText("from the symbol points")).toBeInTheDocument();
    });
    const shown = screen.getByText(/^\d+\.\d dB$/).textContent ?? "";
    const snr = Number.parseFloat(shown);
    expect(snr).toBeGreaterThan(16.5);
    expect(snr).toBeLessThan(19.5);
  });

  it("says no signal for a P25 CQPSK stream of noise", async () => {
    window.localStorage.setItem("gt.histogram.proto", "p25-cqpsk");
    vi.mocked(fetchSpectrumDevices).mockResolvedValue(ONE_DEVICE as never);
    streamOf(pointFrame("noise"));

    render(<Histogram />);
    // Wait for the reading itself: the help text says "no signal" from the
    // first render, so waiting on that phrase passed before any frame came
    // and the next line raced the frame (it failed in CI on a busy runner).
    await waitFor(() => {
      expect(screen.getByText("the symbols look like noise")).toBeInTheDocument();
    });
    const noSignal = screen.getAllByText("no signal");
    expect(noSignal.filter((el) => el.tagName !== "EM")).toHaveLength(1);
    expect(screen.queryByText(/\d dB$/)).not.toBeInTheDocument();
  });

  // TETRA's points are differences between symbols, on which the estimate is
  // not valid: the same points must give no SNR there.
  it("gives no SNR from the points of another modulation", async () => {
    window.localStorage.setItem("gt.histogram.proto", "tetra");
    vi.mocked(fetchSpectrumDevices).mockResolvedValue(ONE_DEVICE as never);
    streamOf(pointFrame("es_n0_20db"));

    render(<Histogram />);
    await waitFor(() => {
      expect(screen.getByText("±0.0%")).toBeInTheDocument();
    });
    expect(screen.getByText("C4FM and P25 CQPSK only")).toBeInTheDocument();
    expect(screen.queryByText(/\d dB$/)).not.toBeInTheDocument();
  });
});
