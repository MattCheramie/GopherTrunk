import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render as rtlRender, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// Panels render react-router links / read search params, so every
// render needs a Router context.
function render(ui: Parameters<typeof rtlRender>[0]) {
  return rtlRender(<MemoryRouter>{ui}</MemoryRouter>);
}

vi.mock("../api/client", () => ({
  api: { scanner: vi.fn() },
}));

vi.mock("../api/write", () => ({
  writes: {
    setScanMode: vi.fn(),
    huntHold: vi.fn(),
    huntResume: vi.fn(),
    huntRetune: vi.fn(),
    convHold: vi.fn(),
    convResume: vi.fn(),
    convDwell: vi.fn(),
    convLockout: vi.fn(),
    convUnlockout: vi.fn(),
    manualTune: vi.fn(),
  },
}));

// The per-system symbol chip: the SDR list it maps a system onto, and the
// symbol stream it opens there.
vi.mock("../api/spectrum", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/spectrum")>()),
  fetchSpectrumDevices: vi.fn(),
}));

vi.mock("../api/symbols", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api/symbols")>()),
  openSymbolStream: vi.fn(),
}));

import { api } from "../api/client";
import { fetchSpectrumDevices } from "../api/spectrum";
import { openSymbolStream, type SymbolFrame } from "../api/symbols";
import cqpskPoints from "../lib/testdata/p25_cqpsk_symbol_points.json";
import type { ScannerStatusDTO } from "../api/types";
import { useShared } from "../store/shared";
import { Scanner } from "./Scanner";

function resetStore() {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    writeMode: true,
    mutations: { allow_mutations: true },
    lastError: null,
    scanner: null,
  });
}

// One symbol frame; the caller fills in the track its receiver sends.
function symbolFrame(part: Partial<SymbolFrame>): SymbolFrame {
  return {
    ts_ns: 1,
    symbol_rate_hz: 4800,
    center_hz: 851_012_500,
    offset_hz: 0,
    soft: [],
    sym_i: [],
    sym_q: [],
    eye_soft: [],
    eye_sps: 0,
    dibits: [],
    is_bits: false,
    base_idx: 0,
    carrier_offset_hz: 0,
    agc_level: 0,
    agc_target: 0,
    clock_mu: 0,
    clock_sps: 10,
    cma_error: 0,
    ...part,
  };
}

// lockedSystemOn renders the Scanner with one locked P25 system whose control
// channel sits on an SDR labelled with `proto`, and a symbol stream that
// delivers `frame`.
function lockedSystemOn(proto: string, frame: SymbolFrame) {
  vi.mocked(fetchSpectrumDevices).mockResolvedValue([
    {
      serial: "rtl-1",
      driver: "rtlsdr",
      role: "control",
      center_hz: 851_012_500,
      sample_rate_hz: 2_048_000,
      symbol_proto: proto,
    },
  ] as never);
  vi.mocked(openSymbolStream).mockImplementation((_cfg, opts) => {
    opts.onStatus?.("open");
    opts.onFrame(frame);
    return { close: vi.fn() };
  });
  vi.mocked(api.scanner).mockResolvedValue({
    scan_mode: "all",
    systems: [
      {
        name: "County",
        protocol: "p25",
        state: "locked",
        locked_freq_hz: 851_012_500,
      },
    ],
    conventional: { enabled: false, channels: [] },
    tg_scan_count: 0,
    tg_total: 0,
  } as unknown as ScannerStatusDTO);
  render(<Scanner />);
}

describe("Scanner panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([]);
    vi.mocked(openSymbolStream).mockReturnValue({ close: vi.fn() });
  });

  // #1496 follow-up: the Dashboard's per-system rows showed the symbol SNR as
  // a number; the same rows here showed only the clean / marginal / poor chip.
  // The reading is refreshed once a second, hence the longer waits.
  it("shows a C4FM system's symbol SNR beside its symbol chip", async () => {
    const dibits = Array.from({ length: 400 }, (_, k) => k % 4);
    const soft = dibits.map((d, k) => [-3, -1, 1, 3][d] + ((k % 3) - 1) * 0.1);
    lockedSystemOn("p25-c4fm", symbolFrame({ dibits, soft }));

    expect(
      await screen.findByText(/^SNR \d+\.\d dB$/, {}, { timeout: 4000 }),
    ).toBeInTheDocument();
    expect(openSymbolStream).toHaveBeenCalledWith(
      expect.anything(),
      expect.objectContaining({ serial: "rtl-1", proto: "p25-c4fm" }),
    );
  });

  it("shows a CQPSK system's symbol SNR, from its symbol points", async () => {
    const c = cqpskPoints.cases.find((x) => x.name === "es_n0_20db")!;
    lockedSystemOn(
      "p25-cqpsk",
      symbolFrame({ dibits: c.sym_i.map((_, k) => k % 4), sym_i: c.sym_i, sym_q: c.sym_q }),
    );

    const shown = await screen.findByText(/^SNR \d+\.\d dB$/, {}, { timeout: 4000 });
    const snr = Number.parseFloat((shown.textContent ?? "").replace("SNR ", ""));
    expect(snr).toBeGreaterThan(16.5);
    expect(snr).toBeLessThan(19.5);
  });

  it("says no signal when a CQPSK system's symbol points are noise", async () => {
    const c = cqpskPoints.cases.find((x) => x.name === "noise")!;
    lockedSystemOn(
      "p25-cqpsk",
      symbolFrame({ dibits: c.sym_i.map((_, k) => k % 4), sym_i: c.sym_i, sym_q: c.sym_q }),
    );

    expect(
      await screen.findByText("SNR no signal", {}, { timeout: 4000 }),
    ).toBeInTheDocument();
    expect(screen.getByText("symbol: poor")).toBeInTheDocument();
  });

  // Regression for the field-reported "reading 'length' of undefined" crash:
  // the daemon can serialize a scanner snapshot with null systems/conventional
  // (no hunt systems configured, conventional scanner absent). The panel's
  // `systems ?? []` / `conventional ?? { … }` guards must keep it from
  // dereferencing those nulls. Without the guards this render throws.
  it("renders without crashing when systems and conventional are null", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: null,
      conventional: null,
      tg_scan_count: 0,
      tg_total: 0,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    // The poll resolves, setScanner replaces the null snapshot, and the panel
    // re-renders through the guarded branches without throwing.
    await waitFor(() =>
      expect(screen.getByText(/talkgroups eligible/i)).toBeInTheDocument(),
    );
    expect(api.scanner).toHaveBeenCalled();
  });

  // The populated path renders the header counts so the test also locks the
  // non-null branch the guards fall through to.
  it("renders the eligible-talkgroup counts from a populated snapshot", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "list",
      systems: [],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 7,
      tg_total: 42,
    });

    render(<Scanner />);

    await waitFor(() =>
      expect(screen.getByText(/7 of 42 talkgroups eligible/i)).toBeInTheDocument(),
    );
    // No system sets its own scan mode: nothing is said about any.
    expect(screen.queryByTestId("system-scan-modes")).toBeNull();
  });

  // Systems with their own scan_mode in the config
  // (trunking.systems[].scan_mode, #1476) keep it when the global mode is
  // flipped, so the panel names them and the flip's confirmation says so.
  it("names the systems that keep their own scan mode", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "list",
      system_scan_modes: { "King George": "all", Curated: "list" },
      systems: [],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 7,
      tg_total: 42,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    const note = await screen.findByTestId("system-scan-modes");
    expect(note).toHaveTextContent("Curated: list, King George: all");

    fireEvent.click(screen.getByRole("button", { name: "flip" }));
    expect(
      await screen.findByText(
        /2 systems keep their own mode from the config: Curated \(list\), King George \(all\)\./,
      ),
    ).toBeInTheDocument();
  });

  // The signal-quality chip renders from the per-system decode-health fields, with
  // the carrier offset in its tooltip. Cross-protocol — here a locked TETRA system.
  it("shows a signal-quality chip when decode health is present", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [
        {
          name: "Tetra1",
          protocol: "tetra",
          state: "locked",
          locked_freq_hz: 467_912_500,
          decode_quality: "marginal",
          carrier_offset_hz: -958,
          has_decode_health: true,
          decode_error_rate_pct: 3.4,
          decode_error_attempts: 100,
        },
      ],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 0,
      tg_total: 0,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    const chip = await screen.findByText(/decode: marginal/i);
    expect(chip).toBeInTheDocument();
    expect(chip.closest("[title]")?.getAttribute("title")).toContain("offset -958 Hz");
    expect(screen.getByText("BSCH err 3.4%")).toBeInTheDocument();
  });

  // Every P25 Phase 1 demod path reports the same TSBK frame-error number:
  // C4FM and CQPSK/LSM both show "TSBK err X%", so the two demod modes can be
  // compared directly instead of collapsing both into "decode: poor".
  it("shows numeric TSBK error for both P25 C4FM and CQPSK systems", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [
        {
          name: "P25 C4FM",
          protocol: "p25",
          state: "locked",
          locked_freq_hz: 851_012_500,
          symbol_proto: "p25-c4fm",
          decode_quality: "poor",
          has_decode_health: true,
          decode_error_rate_pct: 44.16,
          decode_error_attempts: 1182,
        },
        {
          name: "P25 CQPSK",
          protocol: "p25",
          state: "locked",
          locked_freq_hz: 774_181_250,
          symbol_proto: "p25-cqpsk",
          wideband_serial: "AIRSPY SN:TEST",
          decode_quality: "poor",
          has_decode_health: true,
          decode_error_rate_pct: 20.25,
          decode_error_attempts: 2548,
        },
      ],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 0,
      tg_total: 0,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    expect(await screen.findByText("TSBK err 44.2%")).toBeInTheDocument();
    expect(screen.getByText("TSBK err 20.3%")).toBeInTheDocument();
    const c4fm = screen.getByText("TSBK err 44.2%").closest("[title]");
    expect(c4fm?.getAttribute("title")).toContain("over 1,182 attempts");
    expect(c4fm?.getAttribute("title")).toContain("cumulative since this channel was tuned");
    const cqpsk = screen.getByText("TSBK err 20.3%").closest("[title]");
    expect(cqpsk?.getAttribute("title")).toContain("over 2,548 attempts");
    expect(cqpsk?.getAttribute("title")).toContain("rolling ~30 s");
  });

  // A system decoded on a wideband SDR has no hunter behind it: it shows its
  // decode chip and its dongle, and no hold / resume / retune buttons, which
  // would only fail. A hunted system beside it keeps them.
  it("shows a wideband system's decode health without hunt controls", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [
        {
          name: "Metro",
          protocol: "p25",
          state: "locked",
          locked_freq_hz: 168_150_000,
          decode_quality: "clean",
          has_decode_health: true,
          wideband_serial: "00000001",
        },
        { name: "County", protocol: "p25", state: "hunting" },
      ],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 0,
      tg_total: 0,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    expect(await screen.findByText(/decode: clean/i)).toBeInTheDocument();
    expect(screen.getByText("wideband 00000001")).toBeInTheDocument();
    // An older daemon / a row without the numeric fields still renders only
    // the chip, with no invented 0.0% readout.
    expect(screen.queryByText(/TSBK err/)).not.toBeInTheDocument();
    // One set of hunt buttons: County's.
    expect(screen.getAllByRole("button", { name: "Hold" })).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Retune" })).toHaveLength(1);
  });

  // No chip when the daemon reports no decode health (unlocked / too few frames).
  it("omits the signal chip when decode health is absent", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [{ name: "Tetra1", protocol: "tetra", state: "hunting" }],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 0,
      tg_total: 0,
    } as unknown as ScannerStatusDTO);

    render(<Scanner />);

    await waitFor(() => expect(screen.getByText("Tetra1")).toBeInTheDocument());
    expect(screen.queryByText(/decode:/i)).not.toBeInTheDocument();
  });

  // #1288: the continuous wideband conventional channels get their own
  // read-only card (no dwell/lockout buttons, which are scan-list controls),
  // and an unset last-call time (Go's year-1 zero value) reads as "—".
  it("lists wideband conventional channels in their own card", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [],
      conventional: {
        enabled: false,
        channels: [],
        wideband_channels: [
          {
            label: "Tower",
            frequency_hz: 118_300_000,
            mode: "am",
            active: true,
            last_break_at: "0001-01-01T00:00:00Z",
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:118300000",
            decoders: ["acars"],
          },
          {
            label: "Ground",
            frequency_hz: 119_900_000,
            mode: "am",
            active: false,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:119900000",
          },
        ],
      },
      tg_scan_count: 0,
      tg_total: 0,
    } as ScannerStatusDTO);

    render(<Scanner />);

    await waitFor(() =>
      expect(screen.getByText("Wideband conventional channels")).toBeInTheDocument(),
    );
    expect(screen.getByText("Tower")).toBeInTheDocument();
    expect(screen.getByText("Ground")).toBeInTheDocument();
    expect(screen.getByText("118.3000 MHz")).toBeInTheDocument();
    expect(screen.getByText("acars")).toBeInTheDocument();
    expect(screen.getByText(/always on · WB-1/)).toBeInTheDocument();
    expect(screen.queryByText(/0001/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Dwell" })).not.toBeInTheDocument();
  });

  // #1288 §5: logical channels sharing one frequency are told apart by
  // their tone, so the card shows a Tone column whenever a channel has one.
  it("shows each wideband channel's tone when channels share a frequency", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [],
      conventional: {
        enabled: false,
        channels: [],
        wideband_channels: [
          {
            label: "Fire North",
            frequency_hz: 460_100_000,
            mode: "nfm",
            active: false,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:460100000:ctcss100.0",
            tone: "CTCSS 100.0 Hz",
          },
          {
            label: "Fire South",
            frequency_hz: 460_100_000,
            mode: "nfm",
            active: true,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:460100000:dcs023n",
            tone: "DCS 023N",
          },
        ],
      },
      tg_scan_count: 0,
      tg_total: 0,
    } as ScannerStatusDTO);

    render(<Scanner />);

    await waitFor(() => expect(screen.getByText("Fire North")).toBeInTheDocument());
    expect(screen.getByRole("columnheader", { name: "Tone / NAC" })).toBeInTheDocument();
    expect(screen.getByText("CTCSS 100.0 Hz")).toBeInTheDocument();
    expect(screen.getByText("DCS 023N")).toBeInTheDocument();
  });

  // #1288 §12: a tap whose IQ stopped is flagged; a quiet healthy one only
  // reads "idle" (silence on the air is not a fault).
  it("flags a wideband channel whose IQ has stalled", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [],
      conventional: {
        enabled: false,
        channels: [],
        wideband_channels: [
          {
            label: "Quiet",
            frequency_hz: 460_100_000,
            mode: "nfm",
            active: false,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:460100000",
            health: "ok",
          },
          {
            label: "Dead",
            frequency_hz: 460_200_000,
            mode: "nfm",
            active: false,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:460200000",
            health: "stalled",
            iq_drops: 12,
          },
        ],
      },
      tg_scan_count: 0,
      tg_total: 0,
    } as ScannerStatusDTO);

    render(<Scanner />);

    await waitFor(() => expect(screen.getByText("Quiet")).toBeInTheDocument());
    expect(screen.getAllByText("IQ stalled")).toHaveLength(1);
    expect(screen.getByText("12 dropped")).toBeInTheDocument();
    expect(screen.getAllByText("idle")).toHaveLength(2);
  });

  // #1288: a p25 wideband channel's NAC shows in the same column.
  it("shows a p25 wideband channel's NAC", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [],
      conventional: {
        enabled: false,
        channels: [],
        wideband_channels: [
          {
            label: "County P25",
            frequency_hz: 460_100_000,
            mode: "p25",
            active: false,
            wideband_serial: "WB-1",
            call_serial: "wb:WB-1:conv:460100000:nac293",
            nac: "293",
          },
        ],
      },
      tg_scan_count: 0,
      tg_total: 0,
    } as ScannerStatusDTO);

    render(<Scanner />);

    await waitFor(() => expect(screen.getByText("County P25")).toBeInTheDocument());
    expect(screen.getByText("NAC 293")).toBeInTheDocument();
  });

  it("omits the wideband card when none are configured", async () => {
    vi.mocked(api.scanner).mockResolvedValue({
      scan_mode: "all",
      systems: [],
      conventional: { enabled: false, channels: [] },
      tg_scan_count: 0,
      tg_total: 0,
    });

    render(<Scanner />);

    await waitFor(() =>
      expect(screen.getByText(/0 of 0 talkgroups eligible/i)).toBeInTheDocument(),
    );
    expect(screen.queryByText("Wideband conventional channels")).not.toBeInTheDocument();
  });
});
