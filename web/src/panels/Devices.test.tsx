import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";

vi.mock("../api/client", () => ({
  api: {
    devices: vi.fn(),
  },
}));

import { api } from "../api/client";
import { useShared } from "../store/shared";
import { Devices, formatDeviceGain } from "./Devices";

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

// The rows GET /api/v1/devices sends (sdr.SDRStatus field names).
const rtl = {
  driver: "rtlsdr",
  index: 0,
  serial: "00000001",
  product: "RTL2838UHIDIR",
  tuner_name: "R820T2",
  role: "control",
  attached: true,
  sample_rate_hz: 2_400_000,
  gain_tenth_db: 496,
  gain_auto: false,
  ppm: 1,
  bias_tee: false,
};

describe("Devices panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
  });

  it("shows the tuner and the gain the daemon reports", async () => {
    vi.mocked(api.devices).mockResolvedValue([rtl]);
    render(<Devices />);
    await waitFor(() => expect(screen.getByText("R820T2")).toBeInTheDocument());
    fireEvent.click(screen.getByText("00000001"));
    await waitFor(() => expect(screen.getByText("49.6 dB")).toBeInTheDocument());
  });

  it("formats the gain by what it is", () => {
    expect(formatDeviceGain({ ...rtl, gain_auto: true, gain_tenth_db: 0 })).toBe("auto");
    expect(formatDeviceGain(rtl)).toBe("49.6 dB");
    expect(formatDeviceGain({ ...rtl, driver: "espsdr", gain_tenth_db: 400 })).toBe("index 40");
    expect(formatDeviceGain({ serial: "x", driver: "rtlsdr" })).toBeNull();
  });
});
