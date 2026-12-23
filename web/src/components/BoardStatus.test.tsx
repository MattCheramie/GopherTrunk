import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";

vi.mock("../api/client", () => ({
  api: { deviceStatus: vi.fn() },
}));
vi.mock("../api/write", () => ({
  writes: { setDeviceGPIO: vi.fn() },
}));

import { api } from "../api/client";
import { writes } from "../api/write";
import type { BoardStatusDTO, DeviceStatusResponse } from "../api/types";
import { useShared } from "../store/shared";
import { BoardStatus } from "./BoardStatus";

function resetStore(canWrite: boolean) {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    connected: true,
    writeMode: canWrite,
    mutations: canWrite ? { allow_mutations: true, auth_mode: "disabled" } : null,
  } as never);
}

// What GET /api/v1/devices/{serial}/status sends for an ESP32-S3 streaming
// over native USB (the JSON espsdr.Status marshals to).
const serialBoard: BoardStatusDTO = {
  kind: "serial",
  chip: "ESP32-S3",
  connection: "/dev/ttyACM0 (native USB)",
  firmware: { protocol: 6, revision: "3ab3b65", build_timestamp: "2026-11-16T21:13:26Z", profile: "esp32s3", current: true },
  mode: "stream",
  sample_rate_hz: 250_000,
  center_hz: 2_440_000_000,
  tuned_mhz: 2440,
  ppm: 1.5,
  gain: { mode: "agc", max: 82, frame_index: 37 },
  bandwidth_mhz: 16,
  bits: 8,
  has_gpio: true,
  gpio: [
    { pin: 4, state: "Z" },
    { pin: 14, state: "1" },
  ],
  stream: { samples: 500_000, lost_samples: 1024, gaps: 1, host_dropped: 0, restarts: 0 },
};

const s31: BoardStatusDTO = {
  kind: "ethernet",
  chip: "ESP32-S31",
  connection: "192.168.1.50:80",
  mode: "stream",
  sample_rate_hz: 4_000_000,
  board_rate_hz: 16_000_000,
  center_hz: 2_412_000_000,
  tuned_mhz: 2412,
  ppm: 0,
  gain: { mode: "manual", index: 30, max: 60 },
  bandwidth_mhz: 16,
  bits: 8,
  has_gpio: false,
  gpio: [],
  stream: { samples: 1, lost_samples: 0, gaps: 0, host_dropped: 0, restarts: 0, rail_fraction: 0.0012 },
  board: {
    transport: "ethernet",
    epoch: 7,
    ip: "192.168.1.50",
    ethernet_mbps: 1000,
    usb_connected: false,
    capture_overruns: 0,
    ring_drops: 2,
    transport_drops: 3,
    dc_correction: true,
    dc_before: [1.5, -0.5],
    dc_after: [0.25, 0.125],
    dc_steps: 3,
    uptime_seconds: 12.5,
  },
  stream_check: "passed",
};

function reply(status: BoardStatusDTO): DeviceStatusResponse {
  return { serial: "espsdr:ttyACM0", driver: "espsdr", status };
}

describe("BoardStatus", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("shows a serial board's status, read-only without write access", async () => {
    resetStore(false);
    vi.mocked(api.deviceStatus).mockResolvedValue(reply(serialBoard));
    render(<BoardStatus serial="espsdr:ttyACM0" />);
    await waitFor(() => expect(screen.getByText("ESP32-S3")).toBeInTheDocument());
    expect(api.deviceStatus).toHaveBeenCalledWith(expect.anything(), "espsdr:ttyACM0");
    expect(screen.getByText(/3ab3b65/)).toBeInTheDocument();
    expect(screen.getByText("AGC (max 82) · last frame at index 37")).toBeInTheDocument();
    expect(screen.getByText(/1024 lost in 1 gaps/)).toBeInTheDocument();
    expect(screen.getByText("GPIO 14")).toBeInTheDocument();
    expect(screen.getByLabelText("GPIO 14 state")).toHaveTextContent("1");
    expect(screen.queryByRole("button", { name: /Set GPIO/ })).toBeNull();
  });

  it("drives a pin and reads the status again", async () => {
    resetStore(true);
    vi.mocked(api.deviceStatus).mockResolvedValue(reply(serialBoard));
    vi.mocked(writes.setDeviceGPIO).mockResolvedValue({ serial: "espsdr:ttyACM0", gpio: [] });
    render(<BoardStatus serial="espsdr:ttyACM0" />);
    const set1 = await screen.findByRole("button", { name: "Set GPIO 4 to 1" });
    expect(screen.getByRole("button", { name: "Set GPIO 4 to Z" })).toBeDisabled();
    const calls = vi.mocked(api.deviceStatus).mock.calls.length;
    fireEvent.click(set1);
    await waitFor(() => expect(writes.setDeviceGPIO).toHaveBeenCalledWith(expect.anything(), "espsdr:ttyACM0", 4, "1"));
    await waitFor(() => expect(vi.mocked(api.deviceStatus).mock.calls.length).toBeGreaterThan(calls));
  });

  it("says why a pin could not be driven", async () => {
    resetStore(true);
    vi.mocked(api.deviceStatus).mockResolvedValue(reply(serialBoard));
    vi.mocked(writes.setDeviceGPIO).mockRejectedValue(new Error("espsdr: GPIO 4: the board could not drive the pin"));
    render(<BoardStatus serial="espsdr:ttyACM0" />);
    fireEvent.click(await screen.findByRole("button", { name: "Set GPIO 4 to 0" }));
    expect(await screen.findByText(/could not drive the pin/)).toBeInTheDocument();
  });

  it("shows an ESP32-S31's link, drops and DC calibration", async () => {
    resetStore(true);
    vi.mocked(api.deviceStatus).mockResolvedValue(reply(s31));
    render(<BoardStatus serial="espsdr:192.168.1.50" />);
    await waitFor(() => expect(screen.getByText("ESP32-S31")).toBeInTheDocument());
    expect(screen.getByText("192.168.1.50 · 1000 Mbit/s")).toBeInTheDocument();
    expect(screen.getByText("overruns 0 · ring 2 · transport 3")).toBeInTheDocument();
    expect(screen.getByText("on · I/Q offset 1.50, -0.50 → 0.25, 0.13 in 3 steps")).toBeInTheDocument();
    expect(screen.getByText(/board at 16 MS\/s, filtered on the host/)).toBeInTheDocument();
    expect(screen.getByText("passed")).toBeInTheDocument();
    expect(screen.queryByText("GPIO outputs")).toBeNull();
  });

  it("says when the board did not answer", async () => {
    resetStore(false);
    vi.mocked(api.deviceStatus).mockResolvedValue(reply({ ...s31, board: undefined, board_error: "connection refused" }));
    render(<BoardStatus serial="espsdr:192.168.1.50" />);
    expect(await screen.findByText(/did not answer: connection refused/)).toBeInTheDocument();
  });

  it("says when there is no status at all", async () => {
    resetStore(false);
    vi.mocked(api.deviceStatus).mockRejectedValue(new Error("HTTP 503"));
    render(<BoardStatus serial="espsdr:ttyACM0" />);
    expect(await screen.findByText(/Board status unavailable: HTTP 503/)).toBeInTheDocument();
  });
});
