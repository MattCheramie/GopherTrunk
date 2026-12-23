// sdr.esp_sdr board controls (ESP-SDR phase 6).

// dc_correction: unset leaves the board's own setting (on), so the select
// keeps "unset" apart from "on".
export const DC_CORRECTION_OPTIONS = [
  { value: "", label: "(the board's own: on)" },
  { value: "on", label: "on" },
  { value: "off", label: "off" },
];

export function dcCorrectionValue(v: boolean | null | undefined): string {
  if (v === true) return "on";
  if (v === false) return "off";
  return "";
}

export function parseDCCorrection(s: string): boolean | undefined {
  if (s === "on") return true;
  if (s === "off") return false;
  return undefined;
}
