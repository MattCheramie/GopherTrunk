import { describe, expect, it } from "vitest";
import { dcCorrectionValue, parseDCCorrection } from "./espsdr";

describe("ESP-SDR dc_correction setting", () => {
  it("keeps unset apart from on and off", () => {
    expect(dcCorrectionValue(undefined)).toBe("");
    expect(dcCorrectionValue(null)).toBe("");
    expect(dcCorrectionValue(true)).toBe("on");
    expect(dcCorrectionValue(false)).toBe("off");
  });

  it("round-trips every value", () => {
    for (const v of [undefined, true, false]) {
      expect(parseDCCorrection(dcCorrectionValue(v))).toBe(v);
    }
  });
});
