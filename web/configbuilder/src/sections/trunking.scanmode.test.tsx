import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { useStore } from "../store/shared";
import type { GTConfig, SystemConfig } from "../api/types";
import { TrunkingSection } from "./Trunking";

// #1476: a trunking system can set its own scan mode
// (trunking.systems[].scan_mode). The builder had no control for it, so a
// config that used the key could only be made by editing YAML.
describe("Trunking system scan mode", () => {
  function mount(sys: SystemConfig) {
    useStore.setState({
      config: { Trunking: { Systems: [sys] } } as unknown as GTConfig,
      dirty: false,
      validation: null,
      docs: {},
    });
    render(<TrunkingSection />);
    return screen.getByLabelText(/^Scan mode/) as HTMLSelectElement;
  }
  const system = () => useStore.getState().config!.Trunking.Systems![0];

  it("shows a system without the key as using the Scanner section's mode", () => {
    const select = mount({
      Name: "Default",
      Protocol: "p25",
      ControlChannels: [774_181_250],
      TalkgroupFile: "",
    } as SystemConfig);
    expect(select.value).toBe("");
    expect(select.selectedOptions[0].textContent).toMatch(/Scanner section/);
  });

  it("writes the chosen mode to the system and clears it again", () => {
    const select = mount({
      Name: "Curated",
      Protocol: "p25",
      ControlChannels: [851_012_500],
      TalkgroupFile: "curated.csv",
    } as SystemConfig);

    fireEvent.change(select, { target: { value: "list" } });
    expect(system().ScanMode).toBe("list");
    expect(useStore.getState().dirty).toBe(true);

    fireEvent.change(screen.getByLabelText(/^Scan mode/), { target: { value: "all" } });
    expect(system().ScanMode).toBe("all");

    fireEvent.change(screen.getByLabelText(/^Scan mode/), { target: { value: "" } });
    expect(system().ScanMode).toBe("");
  });

  it("shows the mode a loaded config already has", () => {
    const select = mount({
      Name: "Everything",
      Protocol: "p25",
      ControlChannels: [769_606_250],
      TalkgroupFile: "",
      ScanMode: "all",
    } as SystemConfig);
    expect(select.value).toBe("all");
  });
});
