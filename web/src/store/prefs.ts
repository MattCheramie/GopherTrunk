// Browser-storage-backed preferences. All settings live here so panels
// read/write via a typed API rather than scattering `localStorage`
// calls. Durable preferences land in `localStorage`; per-tab transient
// values (the bearer token, last-viewed tab) live in `sessionStorage`
// by default. The Settings panel offers a "remember on this device"
// toggle that promotes the token to `localStorage` for convenience on
// trusted personal devices.

import { MAX_VOLUME, clampVolume } from "../audio/volume";
import { mountPath } from "../api/baseURL";

const LS_KEYS = {
  serverURL: "gt.server.url",
  rememberToken: "gt.token.persist",
  tokenPersistent: "gt.token.persistent",
  theme: "gt.ui.theme",
  density: "gt.ui.density",
  sidebarCollapsed: "gt.ui.sidebarCollapsed",
  writeMode: "gt.ui.writeMode",
  audioVolume: "gt.audio.volume",
  installPromptDismissed: "gt.pwa.installDismissed",
  constellationOffsetKHz: "gt.constellation.offsetKHz",
  constellationHold: "gt.constellation.hold",
  constellationDcBlock: "gt.constellation.dcBlock",
  constellationAutoScale: "gt.constellation.autoScale",
  constellationZoom: "gt.constellation.zoom",
  constellationView: "gt.constellation.view",
  constellationProto: "gt.constellation.proto",
  constellationC4fmDisplay: "gt.constellation.c4fmDisplay",
  symbolScopeOffsetKHz: "gt.symbolScope.offsetKHz",
  symbolScopeHold: "gt.symbolScope.hold",
  symbolScopeProto: "gt.symbolScope.proto",
  // Channel-step grid for the shared TuningControls ±/arrow-key nudge,
  // shared across every panel that embeds it.
  tuningControlsStepKHz: "gt.tuningControls.stepKHz",
  eyeOffsetKHz: "gt.eye.offsetKHz",
  eyeHold: "gt.eye.hold",
  tuningOffsetKHz: "gt.tuning.offsetKHz",
  tuningHold: "gt.tuning.hold",
  tuningProto: "gt.tuning.proto",
  mixerOffsetKHz: "gt.mixer.offsetKHz",
  mixerHold: "gt.mixer.hold",
  mixerProto: "gt.mixer.proto",
  histogramOffsetKHz: "gt.histogram.offsetKHz",
  histogramHold: "gt.histogram.hold",
  histogramProto: "gt.histogram.proto",
} as const;

const SS_KEYS = {
  tokenSession: "gt.token.session",
  lastTab: "gt.ui.lastTab",
  // Per-tab dismissal of the "daemon has no config — open the Config
  // Builder?" banner, so it doesn't nag after the operator waves it off.
  noConfigDismissed: "gt.ui.noConfigDismissed",
} as const;

export type Theme = "dark" | "monochrome" | "light" | "high-contrast";
export type Density = "comfortable" | "compact";

export const THEMES: readonly Theme[] = ["dark", "monochrome", "light", "high-contrast"];

// Maps a stored Theme to the `data-theme` attribute value the CSS uses
// ("monochrome" → "mono", "high-contrast" → "contrast"). Centralized so
// main.tsx, Settings, and the sister SPAs' bootstrap agree.
export function themeAttr(theme: Theme): string {
  switch (theme) {
    case "monochrome":
      return "mono";
    case "high-contrast":
      return "contrast";
    default:
      return theme;
  }
}

// The browser-chrome colour (PWA status bar, Android task switcher) per
// theme. A white high-contrast page under a slate-900 status bar reads
// as a broken theme outdoors, which is the one case this theme exists for.
export function themeColor(theme: Theme): string {
  switch (theme) {
    case "light":
      return "#f1f5f9";
    case "high-contrast":
      return "#ffffff";
    case "monochrome":
      return "#111111";
    default:
      return "#0f172a";
  }
}

// Apply a theme to the document: the `data-theme` attribute the CSS keys
// on, plus the `theme-color` meta. Shared by the pre-render bootstrap in
// main.tsx and the Settings panel so they cannot drift.
export function applyTheme(theme: Theme) {
  document.documentElement.dataset.theme = themeAttr(theme);
  const meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"]');
  if (meta) meta.content = themeColor(theme);
}

function readLS(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}
function writeLS(key: string, value: string | null) {
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
  } catch {
    /* private mode or quota: silently drop. */
  }
}
function readSS(key: string): string | null {
  try {
    return window.sessionStorage.getItem(key);
  } catch {
    return null;
  }
}
function writeSS(key: string, value: string | null) {
  try {
    if (value === null) window.sessionStorage.removeItem(key);
    else window.sessionStorage.setItem(key, value);
  } catch {
    /* see readLS. */
  }
}

// The connection — which daemon this console talks to, and its token — is
// kept per MOUNT. Browser storage is per origin, not per path, so several
// consoles a reverse proxy serves under one origin (/sdr-scanner/1/,
// /sdr-scanner/2/, …) would otherwise share one entry: connecting the first
// silently pointed every other one at the same daemon, and a second daemon's
// token replaced the first's (#1472). A console at the origin root keeps the
// plain keys, so an existing installation's stored connection is still
// found. Everything else here (theme, volume, panel settings) stays shared
// by all consoles of the origin.
const MOUNT_SCOPED_LS: readonly string[] = [
  LS_KEYS.serverURL,
  LS_KEYS.rememberToken,
  LS_KEYS.tokenPersistent,
];
const MOUNT_SCOPED_SS: readonly string[] = [SS_KEYS.tokenSession];

function mountScoped(key: string): string {
  const mount = mountPath();
  return mount === "/" ? key : `${key}:${encodeURIComponent(mount)}`;
}

// removeScopedKeys drops every mount's copy of the given keys.
function removeScopedKeys(storage: () => Storage, keys: readonly string[]) {
  try {
    const s = storage();
    for (let i = s.length - 1; i >= 0; i--) {
      const k = s.key(i);
      if (k && keys.some((base) => k.startsWith(`${base}:`))) s.removeItem(k);
    }
  } catch {
    /* see readLS. */
  }
}

export const prefs = {
  serverURL(): string | null {
    return readLS(mountScoped(LS_KEYS.serverURL));
  },
  setServerURL(url: string | null) {
    writeLS(mountScoped(LS_KEYS.serverURL), url);
  },

  /** Return the active token regardless of which storage tier it lives in. */
  token(): string | null {
    return (
      readLS(mountScoped(LS_KEYS.tokenPersistent)) ??
      readSS(mountScoped(SS_KEYS.tokenSession))
    );
  },
  setToken(token: string | null, persist: boolean) {
    // Replace whichever tier currently holds the token. The two
    // tiers are mutually exclusive so the SPA never has a stale
    // value lurking in the other one.
    writeLS(mountScoped(LS_KEYS.tokenPersistent), persist ? token : null);
    writeSS(mountScoped(SS_KEYS.tokenSession), persist ? null : token);
    writeLS(mountScoped(LS_KEYS.rememberToken), persist ? "1" : "0");
  },
  rememberToken(): boolean {
    return readLS(mountScoped(LS_KEYS.rememberToken)) === "1";
  },

  theme(): Theme {
    const raw = readLS(LS_KEYS.theme);
    return (THEMES as readonly string[]).includes(raw ?? "") ? (raw as Theme) : "dark";
  },
  setTheme(theme: Theme) {
    writeLS(LS_KEYS.theme, theme);
  },

  density(): Density {
    return (readLS(LS_KEYS.density) as Density | null) ?? "comfortable";
  },
  setDensity(d: Density) {
    writeLS(LS_KEYS.density, d);
  },

  /** Desktop sidebar collapsed to an icon rail. Defaults to expanded. */
  sidebarCollapsed(): boolean {
    return readLS(LS_KEYS.sidebarCollapsed) === "1";
  },
  setSidebarCollapsed(collapsed: boolean) {
    writeLS(LS_KEYS.sidebarCollapsed, collapsed ? "1" : "0");
  },

  /** Per-id collapsible-section state, so operators' open/closed layout
   *  sticks across visits. `defaultCollapsed` is returned when unset. */
  sectionCollapsed(id: string, defaultCollapsed = false): boolean {
    const raw = readLS(`gt.ui.section.${id}`);
    if (raw === null) return defaultCollapsed;
    return raw === "1";
  },
  setSectionCollapsed(id: string, collapsed: boolean) {
    writeLS(`gt.ui.section.${id}`, collapsed ? "1" : "0");
  },

  /** Per-table hidden-column keys, so column-visibility choices stick.
   *  Stored as a JSON array under a per-tableId key. */
  tableHiddenColumns(tableId: string): string[] {
    const raw = readLS(`gt.table.${tableId}.hidden`);
    if (!raw) return [];
    try {
      const parsed = JSON.parse(raw);
      return Array.isArray(parsed) ? parsed.filter((k) => typeof k === "string") : [];
    } catch {
      return [];
    }
  },
  setTableHiddenColumns(tableId: string, keys: string[]) {
    writeLS(`gt.table.${tableId}.hidden`, JSON.stringify(keys));
  },

  writeMode(): boolean {
    return readLS(LS_KEYS.writeMode) === "1";
  },
  setWriteMode(enabled: boolean) {
    writeLS(LS_KEYS.writeMode, enabled ? "1" : "0");
  },

  audioVolume(): number {
    const raw = readLS(LS_KEYS.audioVolume);
    if (raw === null) return 0.8;
    const n = Number(raw);
    return Number.isFinite(n) && n >= 0 && n <= MAX_VOLUME ? n : 0.8;
  },
  setAudioVolume(v: number) {
    writeLS(LS_KEYS.audioVolume, String(clampVolume(v)));
  },

  lastTab(): string | null {
    return readSS(SS_KEYS.lastTab);
  },
  setLastTab(name: string | null) {
    writeSS(SS_KEYS.lastTab, name);
  },

  noConfigDismissed(): boolean {
    return readSS(SS_KEYS.noConfigDismissed) === "1";
  },
  setNoConfigDismissed(dismissed: boolean) {
    writeSS(SS_KEYS.noConfigDismissed, dismissed ? "1" : null);
  },

  installPromptDismissed(): boolean {
    return readLS(LS_KEYS.installPromptDismissed) === "1";
  },
  setInstallPromptDismissed(dismissed: boolean) {
    writeLS(LS_KEYS.installPromptDismissed, dismissed ? "1" : "0");
  },

  // Constellation panel view options. The offset (in kHz, relative to
  // the SDR centre) pulls an off-centre locked channel out from under
  // the centre DC spike; "hold" keeps that offset pinned across panel
  // visits. DC-block and auto-scale default on for a clean scatter.
  constellationOffsetKHz(): number {
    const raw = readLS(LS_KEYS.constellationOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setConstellationOffsetKHz(khz: number) {
    writeLS(LS_KEYS.constellationOffsetKHz, String(khz));
  },
  constellationHold(): boolean {
    return readLS(LS_KEYS.constellationHold) === "1";
  },
  setConstellationHold(on: boolean) {
    writeLS(LS_KEYS.constellationHold, on ? "1" : "0");
  },
  constellationDcBlock(): boolean {
    // Default on — the whole point is to suppress the DC spike.
    return readLS(LS_KEYS.constellationDcBlock) !== "0";
  },
  setConstellationDcBlock(on: boolean) {
    writeLS(LS_KEYS.constellationDcBlock, on ? "1" : "0");
  },
  constellationAutoScale(): boolean {
    return readLS(LS_KEYS.constellationAutoScale) !== "0";
  },
  setConstellationAutoScale(on: boolean) {
    writeLS(LS_KEYS.constellationAutoScale, on ? "1" : "0");
  },
  // Zoom magnifies the plotted cloud and dot size so the scatter fills the
  // unit circle like OP25's plot. Clamped 0.5..8 (wide range so the view can
  // punch in hard); defaults a touch above 1 so the out-of-the-box view is
  // already larger than 1:1.
  constellationZoom(): number {
    const raw = readLS(LS_KEYS.constellationZoom);
    if (raw === null) return 1.5;
    const n = Number(raw);
    if (!Number.isFinite(n)) return 1.5;
    return Math.max(0.5, Math.min(8, n));
  },
  setConstellationZoom(z: number) {
    writeLS(LS_KEYS.constellationZoom, String(Math.max(0.5, Math.min(8, z))));
  },
  // Constellation render source: "symbols" plots the receiver's
  // symbol-decision points (the true constellation — tight clusters for
  // CQPSK, the 4 soft levels for C4FM); "raw" plots the wideband
  // decimated IQ trajectory (a vector scope). Default "symbols".
  constellationView(): "symbols" | "raw" {
    return readLS(LS_KEYS.constellationView) === "raw" ? "raw" : "symbols";
  },
  setConstellationView(v: "symbols" | "raw") {
    writeLS(LS_KEYS.constellationView, v);
  },
  // Receiver selector for the symbols view: "auto" (default — follow the
  // modulation the selected SDR's system is decoding), or an explicit
  // "p25-c4fm" / "p25-cqpsk" override.
  constellationProto(): string {
    return readLS(LS_KEYS.constellationProto) ?? "auto";
  },
  setConstellationProto(p: string) {
    writeLS(LS_KEYS.constellationProto, p);
  },
  // How the C4FM constellation is drawn: "ring" shows the constant-envelope
  // raw IQ circle (C4FM has no symbol constellation), "soft" shows the four
  // soft-decision levels on the real axis. Default "ring".
  constellationC4fmDisplay(): "ring" | "soft" {
    return readLS(LS_KEYS.constellationC4fmDisplay) === "soft" ? "soft" : "ring";
  },
  setConstellationC4fmDisplay(v: "ring" | "soft") {
    writeLS(LS_KEYS.constellationC4fmDisplay, v);
  },

  // Symbol-scope panel view options. Offset (kHz, relative to the SDR
  // centre) tunes a locked channel under the scope; Hold pins it (off =
  // follow the newest active call). Proto selects the receiver.
  symbolScopeOffsetKHz(): number {
    const raw = readLS(LS_KEYS.symbolScopeOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setSymbolScopeOffsetKHz(khz: number) {
    writeLS(LS_KEYS.symbolScopeOffsetKHz, String(khz));
  },
  symbolScopeHold(): boolean {
    return readLS(LS_KEYS.symbolScopeHold) === "1";
  },
  setSymbolScopeHold(on: boolean) {
    writeLS(LS_KEYS.symbolScopeHold, on ? "1" : "0");
  },
  // "auto" (default — follow the SDR's decoded modulation) or an
  // explicit "p25-c4fm" / "p25-cqpsk" override.
  symbolScopeProto(): string {
    return readLS(LS_KEYS.symbolScopeProto) ?? "auto";
  },
  setSymbolScopeProto(p: string) {
    writeLS(LS_KEYS.symbolScopeProto, p);
  },

  // Channel-step grid (kHz) for the shared TuningControls ± / arrow-key
  // nudge. Constrained to the common P25 grids; defaults to 12.5 kHz.
  tuningControlsStepKHz(): number {
    const raw = readLS(LS_KEYS.tuningControlsStepKHz);
    const n = raw === null ? NaN : Number(raw);
    return n === 6.25 || n === 12.5 || n === 25 ? n : 12.5;
  },
  setTuningControlsStepKHz(khz: number) {
    writeLS(LS_KEYS.tuningControlsStepKHz, String(khz));
  },

  // Eye-diagram panel view options (C4FM datascope). Same offset/Hold
  // semantics as the Symbol scope.
  eyeOffsetKHz(): number {
    const raw = readLS(LS_KEYS.eyeOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setEyeOffsetKHz(khz: number) {
    writeLS(LS_KEYS.eyeOffsetKHz, String(khz));
  },
  eyeHold(): boolean {
    return readLS(LS_KEYS.eyeHold) === "1";
  },
  setEyeHold(on: boolean) {
    writeLS(LS_KEYS.eyeHold, on ? "1" : "0");
  },

  // Tuning panel view options (receiver-state meters).
  tuningOffsetKHz(): number {
    const raw = readLS(LS_KEYS.tuningOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setTuningOffsetKHz(khz: number) {
    writeLS(LS_KEYS.tuningOffsetKHz, String(khz));
  },
  tuningHold(): boolean {
    return readLS(LS_KEYS.tuningHold) === "1";
  },
  setTuningHold(on: boolean) {
    writeLS(LS_KEYS.tuningHold, on ? "1" : "0");
  },
  tuningProto(): string {
    return readLS(LS_KEYS.tuningProto) ?? "p25-c4fm";
  },
  setTuningProto(p: string) {
    writeLS(LS_KEYS.tuningProto, p);
  },

  // Mixer plot view options (channel-baseband FFT — raw vs tuned).
  mixerOffsetKHz(): number {
    const raw = readLS(LS_KEYS.mixerOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setMixerOffsetKHz(khz: number) {
    writeLS(LS_KEYS.mixerOffsetKHz, String(khz));
  },
  mixerHold(): boolean {
    return readLS(LS_KEYS.mixerHold) === "1";
  },
  setMixerHold(on: boolean) {
    writeLS(LS_KEYS.mixerHold, on ? "1" : "0");
  },
  mixerProto(): string {
    return readLS(LS_KEYS.mixerProto) ?? "p25-c4fm";
  },
  setMixerProto(p: string) {
    writeLS(LS_KEYS.mixerProto, p);
  },

  // Symbol-histogram panel view options.
  histogramOffsetKHz(): number {
    const raw = readLS(LS_KEYS.histogramOffsetKHz);
    if (raw === null) return 0;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 0;
  },
  setHistogramOffsetKHz(khz: number) {
    writeLS(LS_KEYS.histogramOffsetKHz, String(khz));
  },
  histogramHold(): boolean {
    return readLS(LS_KEYS.histogramHold) === "1";
  },
  setHistogramHold(on: boolean) {
    writeLS(LS_KEYS.histogramHold, on ? "1" : "0");
  },
  histogramProto(): string {
    return readLS(LS_KEYS.histogramProto) ?? "p25-c4fm";
  },
  setHistogramProto(p: string) {
    writeLS(LS_KEYS.histogramProto, p);
  },

  /** Clear all GopherTrunk-owned keys. Used by Settings → "forget this device".
   *  That includes the connection of every other console mounted under this
   *  origin: the device is forgotten, not one mount. */
  clearAll() {
    for (const k of Object.values(LS_KEYS)) writeLS(k, null);
    for (const k of Object.values(SS_KEYS)) writeSS(k, null);
    removeScopedKeys(() => window.localStorage, MOUNT_SCOPED_LS);
    removeScopedKeys(() => window.sessionStorage, MOUNT_SCOPED_SS);
  },
};
