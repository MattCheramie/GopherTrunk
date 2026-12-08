import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { useStore } from "../store/shared";
import type { DeviceConfig, GTConfig } from "../api/types";
import { SDRSection } from "./SDR";

const HUNTS = "Control hunts (one retunable control tap per P25 system)";
const SINGLE = "Control hunt (one retunable control tap, P25)";

function mount(device: Partial<DeviceConfig>) {
  useStore.setState({
    config: {
      SDR: {
        SampleRate: 10_000_000,
        Devices: [
          { Serial: "WB", Role: "wideband", PPM: 0, Gain: "auto", BiasTee: false, CenterFreqHz: 855_368_750, ...device },
        ],
      },
      Trunking: {
        Systems: [
          { Name: "North", Protocol: "p25" },
          { Name: "South", Protocol: "p25" },
        ],
      },
    } as unknown as GTConfig,
    dirty: false,
    validation: null,
    docs: {},
  });
  render(<SDRSection />);
}

const device = () => useStore.getState().config!.SDR.Devices![0];

// sdr.devices[].control_hunts (#1467): one retunable control tap per listed
// system. The list and the single control_hunt switch exclude each other in
// config validation, so the builder offers one at a time.
describe("control hunts editor", () => {
  it("adds one hunt per system, each starting on a system no other hunt has", () => {
    mount({});
    expect(screen.getByText(SINGLE)).toBeInTheDocument();
    const fieldset = screen.getByText(HUNTS).closest("details")!;

    fireEvent.click(within(fieldset).getByText("+ Add"));
    expect(device().ControlHunts).toEqual([{ System: "North", DwellMs: 0 }]);
    // With a hunt listed, the single-hunt switch is no longer offered.
    expect(screen.queryByText(SINGLE)).not.toBeInTheDocument();

    fireEvent.click(within(screen.getByText(HUNTS).closest("details")!).getByText("+ Add"));
    expect(device().ControlHunts).toEqual([
      { System: "North", DwellMs: 0 },
      { System: "South", DwellMs: 0 },
    ]);
  });

  it("is not offered while the single control hunt is in use", () => {
    mount({ ControlHunt: true, ControlSystem: "North" });
    expect(screen.getByText(SINGLE)).toBeInTheDocument();
    expect(screen.queryByText(HUNTS)).not.toBeInTheDocument();
  });

  it("keeps a hunt whose system no longer exists selectable so it can be corrected", () => {
    mount({ ControlHunts: [{ System: "Gone", DwellMs: 2000 }] });
    const fieldset = screen.getByText(HUNTS).closest("details")!;
    expect(within(fieldset).getByText("Gone (not a system)")).toBeInTheDocument();
    expect(device().ControlHunts).toEqual([{ System: "Gone", DwellMs: 2000 }]);
  });

  it("shows a hunt with no system as unchosen, not as the first system", () => {
    // A third hunt when both systems are taken starts with no system.
    mount({ ControlHunts: [{ System: "North" }, { System: "South" }, { System: "" }] });
    const fieldset = screen.getByText(HUNTS).closest("details")!;
    const selects = within(fieldset).getAllByLabelText("System") as HTMLSelectElement[];
    expect(selects).toHaveLength(3);
    expect(selects[2].value).toBe("");
    expect(selects[2].selectedOptions[0].textContent).toBe("(choose a system)");
    // Entries that have a system get no placeholder to fall back to.
    expect(within(selects[0]).queryByText("(choose a system)")).not.toBeInTheDocument();
  });
});
