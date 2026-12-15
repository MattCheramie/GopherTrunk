import { describe, expect, it } from "vitest";
import { talkgroupLookup } from "./talkgroups";

describe("talkgroupLookup", () => {
  // Issue #1510: the reporter's two systems that both use talkgroup 100.
  const lookup = talkgroupLookup([
    { id: 100, system: "King George County", alpha_tag: "KGFR Main" },
    { id: 100, system: "Virginia STARS", alpha_tag: "VSP App 3" },
    { id: 4638, system: "Virginia STARS", alpha_tag: "DOE Tac 1" },
    { id: 900, alpha_tag: "EVERY SYSTEM" },
    { id: 6001, system: "Spotsylvania County", alpha_tag: "", discovered: true },
  ]);
  const name = (system: string, id: number) => lookup(system, id)?.alpha_tag;

  it("takes each system's own record", () => {
    expect(name("King George County", 100)).toBe("KGFR Main");
    expect(name("Virginia STARS", 100)).toBe("VSP App 3");
  });

  it("falls back to the record every system shares", () => {
    expect(name("King George County", 900)).toBe("EVERY SYSTEM");
  });

  it("never lends a system with a catalogue another system's record", () => {
    expect(name("King George County", 4638)).toBeUndefined();
  });

  it("lends a system with no catalogue the one record any system has", () => {
    expect(name("scanner", 4638)).toBe("DOE Tac 1");
    // Spotsylvania's only record is auto-discovered: no catalogue of its own.
    expect(name("Spotsylvania County", 4638)).toBe("DOE Tac 1");
    expect(name("scanner", 100)).toBeUndefined();
  });

  it("answers a system-less question with the shared or the unique record", () => {
    expect(name("", 900)).toBe("EVERY SYSTEM");
    expect(name("", 4638)).toBe("DOE Tac 1");
    expect(name("", 100)).toBeUndefined();
  });
});
