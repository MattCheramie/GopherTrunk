import { describe, it, expect, afterEach } from "vitest";
import {
  LISTEN_MODES,
  LISTEN_SPAN_FRACTION,
  listenSpan,
  listenStreamURL,
} from "./listen";

describe("listenStreamURL", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  it("names the device, the frequency in Hz and the mode", () => {
    const u = new URL(
      listenStreamURL(
        { baseURL: "http://host:8080", token: null },
        { serial: "rtl-1", freqHz: 446_006_250, mode: "nfm" },
      ),
    );
    expect(u.origin).toBe("http://host:8080");
    expect(u.pathname).toBe("/api/v1/spectrum/listen");
    expect(u.searchParams.get("device")).toBe("rtl-1");
    expect(u.searchParams.get("freq_hz")).toBe("446006250");
    expect(u.searchParams.get("mode")).toBe("nfm");
    expect(u.searchParams.has("deemph_us")).toBe(false);
  });

  it("escapes a serial that is not URL-safe", () => {
    const url = listenStreamURL(
      { baseURL: "http://host:8080", token: null },
      { serial: "soapy:driver=uhd&serial=3 1", freqHz: 100_000_000, mode: "am" },
    );
    const u = new URL(url);
    expect(u.searchParams.get("device")).toBe("soapy:driver=uhd&serial=3 1");
    expect(u.searchParams.get("mode")).toBe("am");
    expect([...u.searchParams.keys()].sort()).toEqual(["device", "freq_hz", "mode"]);
  });

  it("sends the de-emphasis for broadcast FM only", () => {
    const cfg = { baseURL: "http://host:8080", token: null };
    const wfm = new URL(
      listenStreamURL(cfg, { serial: "s", freqHz: 98_500_000, mode: "wfm", deemphUs: 75 }),
    );
    expect(wfm.searchParams.get("deemph_us")).toBe("75");
    const nfm = new URL(
      listenStreamURL(cfg, { serial: "s", freqHz: 98_500_000, mode: "nfm", deemphUs: 75 }),
    );
    expect(nfm.searchParams.has("deemph_us")).toBe(false);
    const plain = new URL(listenStreamURL(cfg, { serial: "s", freqHz: 98_500_000, mode: "wfm" }));
    expect(plain.searchParams.has("deemph_us")).toBe(false);
  });

  // #1472: a daemon behind a reverse proxy under a path prefix.
  it("stays under a reverse-proxy prefix", () => {
    const u = new URL(
      listenStreamURL(
        { baseURL: "https://host/sdr-scanner/2", token: null },
        { serial: "rtl-1", freqHz: 446_006_250, mode: "nfm" },
      ),
    );
    expect(u.host).toBe("host");
    expect(u.pathname).toBe("/sdr-scanner/2/api/v1/spectrum/listen");
    expect(u.searchParams.get("freq_hz")).toBe("446006250");
  });

  it("follows the page's own mount when no server address is set", () => {
    window.history.replaceState({}, "", "/sdr-scanner/1/");
    expect(
      listenStreamURL(
        { baseURL: "", token: null },
        { serial: "rtl-1", freqHz: 446_006_250, mode: "nfm" },
      ),
    ).toBe("/sdr-scanner/1/api/v1/spectrum/listen?device=rtl-1&freq_hz=446006250&mode=nfm");
    window.history.replaceState({}, "", "/");
    expect(
      listenStreamURL(
        { baseURL: "", token: null },
        { serial: "rtl-1", freqHz: 446_006_250, mode: "nfm" },
      ),
    ).toBe("/api/v1/spectrum/listen?device=rtl-1&freq_hz=446006250&mode=nfm");
  });
});

describe("listenSpan", () => {
  it("is the stretch of the SDR's span that can be listened to", () => {
    const span = listenSpan(446_000_000, 2_400_000);
    expect(span).not.toBeNull();
    expect(span!.lowHz).toBeCloseTo(446_000_000 - LISTEN_SPAN_FRACTION * 2_400_000, 3);
    expect(span!.highHz).toBeCloseTo(446_000_000 + LISTEN_SPAN_FRACTION * 2_400_000, 3);
  });

  it("is null for an SDR that is not tuned or not streaming", () => {
    expect(listenSpan(0, 2_400_000)).toBeNull();
    expect(listenSpan(446_000_000, 0)).toBeNull();
    expect(listenSpan(Number.NaN, 2_400_000)).toBeNull();
  });
});

describe("LISTEN_MODES", () => {
  it("lists each mode once with a passband that has width", () => {
    expect(LISTEN_MODES.map((m) => m.mode)).toEqual(["nfm", "wfm", "am", "usb", "lsb"]);
    for (const m of LISTEN_MODES) {
      expect(m.highHz).toBeGreaterThan(m.lowHz);
      expect(m.label).not.toBe("");
    }
  });
});
