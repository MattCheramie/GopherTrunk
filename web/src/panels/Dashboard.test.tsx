import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

vi.mock("../api/client", () => ({
  api: {
    health: vi.fn().mockResolvedValue({ status: "ok" }),
    activeCalls: vi.fn().mockResolvedValue([]),
    devices: vi.fn().mockResolvedValue([]),
    systems: vi.fn().mockResolvedValue([]),
    scanner: vi.fn().mockResolvedValue({ systems: [] }),
    alertsStatus: vi
      .fn()
      .mockResolvedValue({ configured: false, channels: [], rules: [], recent: [] }),
    transcriptionStatus: vi.fn().mockResolvedValue({ configured: false }),
  },
}));

// Keep the SDR-pool poll off the network; the per-system decode/level chips
// render from the scanner status regardless of the device list.
vi.mock("../api/spectrum", async (orig) => ({
  ...(await orig<typeof import("../api/spectrum")>()),
  fetchSpectrumDevices: vi.fn().mockResolvedValue([]),
}));

import { api } from "../api/client";
import { useShared } from "../store/shared";
import { Dashboard } from "./Dashboard";

function resetStore() {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    connected: true,
    wsStatus: "open",
    events: [],
    activeCalls: [],
    devices: [],
    systems: [],
    health: null,
  });
}

function renderDash() {
  return render(
    <MemoryRouter>
      <Dashboard />
    </MemoryRouter>,
  );
}

describe("Dashboard landing", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
  });

  it("leads with Scan and Hunt quick actions linking to the workflows", () => {
    renderDash();
    const scan = screen.getByRole("link", { name: /Scan known systems/i });
    const hunt = screen.getByRole("link", { name: /Hunt for new systems/i });
    expect(scan).toHaveAttribute("href", "/scanner");
    expect(hunt).toHaveAttribute("href", "/hunt");
  });

  it("summarizes a recent event with its talkgroup and system, not just the kind", async () => {
    useShared.setState({
      events: [
        {
          kind: "call.grant",
          timestamp: "2026-08-12T10:00:00Z",
          payload: { group_id: 1001, source_id: 4242, system: "CountyP25" },
        },
      ],
    });
    renderDash();
    // The compact feed summarizes the payload (TG · source · system), so it
    // says what happened rather than only naming the event kind.
    await waitFor(() => {
      expect(screen.getByText(/TG 1001.*4242.*CountyP25/)).toBeInTheDocument();
    });
  });

  it("orders Recent activity by event timestamp, not store arrival order", () => {
    // Regression: the feed used to .slice(-40).reverse() the arrival-ordered
    // ring, so an event that ARRIVES late but carries an older wall-clock
    // timestamp (e.g. an audio.state re-pushed on a state change) floated to
    // the top — the "23:24 shown above 02:17" bug. It must sort below the
    // newer-timestamped events instead. Same fix as the Events tab.
    useShared.setState({
      events: [
        // Arrival order: the stale-timestamp event arrives LAST.
        { kind: "call.release", timestamp: "2026-08-22T02:17:42Z", payload: {} },
        { kind: "audio.state", timestamp: "2026-08-21T23:24:13Z", payload: {} },
      ],
    });
    renderDash();
    const kinds = screen
      .getAllByText(/call\.release|audio\.state/)
      .map((el) => el.textContent);
    expect(kinds[0]).toBe("call.release"); // newest timestamp on top
    expect(kinds[1]).toBe("audio.state"); // stale timestamp sinks below
  });

  it("keeps the P25 site.update/channel.power flood out of the digest and groups duplicate grants", async () => {
    // The P25 regression: a control channel rebroadcasts site.update ~10×/s
    // (and channel.power once/s), burying real grants. The digest drops those
    // diagnostic kinds and collapses identical repeated grants into one ×N row.
    const grant = {
      kind: "grant",
      payload: { group_id: 1414, system: "P25-2C2-Ost", frequency_hz: 451_287_500 },
    };
    useShared.setState({
      events: [
        { ...grant, timestamp: "2026-08-29T23:51:27Z" },
        { kind: "site.update", timestamp: "2026-08-29T23:51:27Z", payload: { system: "P25-2C2-Ost" } },
        { kind: "channel.power", timestamp: "2026-08-29T23:51:27Z", payload: {} },
        { ...grant, timestamp: "2026-08-29T23:51:28Z" },
        { kind: "site.update", timestamp: "2026-08-29T23:51:28Z", payload: { system: "P25-2C2-Ost" } },
        { ...grant, timestamp: "2026-08-29T23:51:29Z" },
      ] as never,
    });
    renderDash();

    // No diagnostic rows in the digest.
    expect(screen.queryByText("site.update")).not.toBeInTheDocument();
    expect(screen.queryByText("channel.power")).not.toBeInTheDocument();
    // The three identical grants collapse to a single ×3 row.
    const grantRows = screen.getAllByText("grant");
    expect(grantRows).toHaveLength(1);
    expect(screen.getByText("×3")).toBeInTheDocument();
  });

  it("renders one signal meter PER system, not a single collapsed reading", async () => {
    // Regression: the SIGNAL bar reduced every configured system to one meter
    // (useLockedSystemSignal picked one, useSignalQuality one control SDR). With
    // two locked systems the Dashboard must show a per-system decode-health row
    // for each, labelled by system name.
    (api.scanner as ReturnType<typeof vi.fn>).mockResolvedValue({
      systems: [
        {
          name: "CountyP25",
          protocol: "p25",
          state: "locked",
          locked_freq_hz: 851_012_500,
          has_decode_health: true,
          decode_quality: "clean",
          decode_error_rate_pct: 0,
          decode_error_attempts: 420,
        },
        {
          name: "CityTETRA",
          protocol: "tetra",
          state: "locked",
          locked_freq_hz: 467_912_500,
          has_decode_health: true,
          decode_quality: "marginal",
          decode_error_rate_pct: 3.4,
          decode_error_attempts: 100,
        },
      ],
    });
    renderDash();
    await waitFor(() => {
      expect(screen.getByText("CountyP25")).toBeInTheDocument();
      expect(screen.getByText("CityTETRA")).toBeInTheDocument();
    });
    // Each system contributes its OWN decode chip (clean vs marginal), so both
    // labelled SIGNAL rows are present — not one shared verdict.
    expect(screen.getByText("decode: clean")).toBeInTheDocument();
    expect(screen.getByText("decode: marginal")).toBeInTheDocument();
    // The numeric frame-error rate sits beside the bucket, including a real
    // clean 0.0%, named per protocol (P25 TSBK / TETRA BSCH).
    expect(screen.getByText("TSBK err 0.0%")).toBeInTheDocument();
    expect(screen.getByText("BSCH err 3.4%")).toBeInTheDocument();
    const tsbk = screen.getByText("TSBK err 0.0%").closest("[title]");
    expect(tsbk?.getAttribute("title")).toContain("over 420 attempts");
    expect(tsbk?.getAttribute("title")).toContain("cumulative since this channel was tuned");
    // Two SIGNAL banners, one per system.
    expect(screen.getAllByText("Signal")).toHaveLength(2);
  });

  it("shows the active-call roster with the transmitting radio", async () => {
    useShared.setState({
      activeCalls: [
        {
          grant: {
            system: "CountyP25",
            protocol: "p25",
            group_id: 1001,
            source_id: 4242,
            frequency_hz: 851_000_000,
          },
          talkgroup: { id: 1001, alpha_tag: "Dispatch" },
          device_serial: "SDR1",
          started_at: "2026-08-12T10:00:00Z",
          following: true,
        },
      ] as never,
    });
    renderDash();
    expect(screen.getByText("TG 1001")).toBeInTheDocument();
    expect(screen.getByText("Dispatch")).toBeInTheDocument();
  });
});
