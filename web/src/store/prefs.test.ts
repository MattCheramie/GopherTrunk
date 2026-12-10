import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { applyTheme, prefs, themeAttr, themeColor, THEMES } from "./prefs";

// The theme axis (#1176 added "high-contrast"). These pin the two things
// that have to agree for a theme to render: the stored preference and the
// `data-theme` attribute the stylesheets key their token blocks on.
describe("prefs theme", () => {
  let meta: HTMLMetaElement;

  beforeEach(() => {
    window.localStorage.clear();
    delete document.documentElement.dataset.theme;
    meta = document.createElement("meta");
    meta.name = "theme-color";
    meta.content = "#0f172a";
    document.head.appendChild(meta);
  });

  afterEach(() => {
    meta.remove();
  });

  it("maps every theme to the attribute value its CSS block uses", () => {
    expect(themeAttr("dark")).toBe("dark");
    expect(themeAttr("monochrome")).toBe("mono");
    expect(themeAttr("light")).toBe("light");
    expect(themeAttr("high-contrast")).toBe("contrast");
  });

  it("lists high-contrast as a selectable theme", () => {
    expect(THEMES).toContain("high-contrast");
  });

  it("round-trips high-contrast through storage", () => {
    prefs.setTheme("high-contrast");
    expect(prefs.theme()).toBe("high-contrast");
    expect(window.localStorage.getItem("gt.ui.theme")).toBe("high-contrast");
  });

  it("falls back to dark on an unknown stored value", () => {
    window.localStorage.setItem("gt.ui.theme", "sepia");
    expect(prefs.theme()).toBe("dark");
  });

  it("applyTheme stamps data-theme and the theme-color meta", () => {
    applyTheme("high-contrast");
    expect(document.documentElement.dataset.theme).toBe("contrast");
    expect(meta.content).toBe(themeColor("high-contrast"));
    expect(meta.content).toBe("#ffffff");

    applyTheme("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(meta.content).toBe("#0f172a");
  });
});

// #1261: the live player's volume goes above 100 % (up to MAX_VOLUME), so the
// stored preference must keep a boosted value across reloads instead of
// discarding it as out of range and falling back to the 0.8 default.
describe("prefs audio volume", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  it("keeps a volume above 100 %", () => {
    prefs.setAudioVolume(2.5);
    expect(prefs.audioVolume()).toBe(2.5);
  });

  it("clamps to the player's range", () => {
    prefs.setAudioVolume(9);
    expect(prefs.audioVolume()).toBe(4);
    prefs.setAudioVolume(-1);
    expect(prefs.audioVolume()).toBe(0);
  });

  it("falls back to the default on a corrupt value", () => {
    window.localStorage.setItem("gt.audio.volume", "loud");
    expect(prefs.audioVolume()).toBe(0.8);
  });
});

// #1472: a reverse proxy can serve several consoles under one origin
// (/sdr-scanner/1/, /sdr-scanner/2/). Browser storage is per origin, so the
// stored connection has to be kept per mount, or every console talks to the
// daemon the first one connected to.
describe("prefs connection is kept per mount", () => {
  const originalPath = window.location.pathname;

  function at(path: string) {
    window.history.replaceState({}, "", path);
  }

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
  });

  afterEach(() => {
    at(originalPath);
    window.localStorage.clear();
    window.sessionStorage.clear();
  });

  it("keeps a separate server URL per mount", () => {
    at("/sdr-scanner/1/");
    prefs.setServerURL("https://host/sdr-scanner/1");
    expect(prefs.serverURL()).toBe("https://host/sdr-scanner/1");

    at("/sdr-scanner/2/");
    expect(prefs.serverURL()).toBeNull();
    prefs.setServerURL("https://host/sdr-scanner/2");
    expect(prefs.serverURL()).toBe("https://host/sdr-scanner/2");

    at("/sdr-scanner/1/");
    expect(prefs.serverURL()).toBe("https://host/sdr-scanner/1");
  });

  it("finds the same mount again from index.html and with a hash route", () => {
    at("/sdr-scanner/1/");
    prefs.setServerURL("https://host/sdr-scanner/1");
    at("/sdr-scanner/1/index.html#/talkgroups");
    expect(prefs.serverURL()).toBe("https://host/sdr-scanner/1");
  });

  it("keeps a separate token per mount, in both storage tiers", () => {
    at("/sdr-scanner/1/");
    prefs.setToken("token-one", true);
    at("/sdr-scanner/2/");
    expect(prefs.token()).toBeNull();
    expect(prefs.rememberToken()).toBe(false);
    prefs.setToken("token-two", false);
    expect(prefs.token()).toBe("token-two");

    at("/sdr-scanner/1/");
    expect(prefs.token()).toBe("token-one");
    expect(prefs.rememberToken()).toBe(true);
  });

  // A console at the origin root must still find what an older build stored.
  it("keeps the plain keys at the origin root", () => {
    at("/");
    prefs.setServerURL("https://host");
    prefs.setToken("root-token", true);
    expect(window.localStorage.getItem("gt.server.url")).toBe("https://host");
    expect(window.localStorage.getItem("gt.token.persistent")).toBe("root-token");
    expect(window.localStorage.getItem("gt.token.persist")).toBe("1");
    prefs.setToken("tab-token", false);
    expect(window.sessionStorage.getItem("gt.token.session")).toBe("tab-token");
  });

  // The daemon answers an unknown path with index.html; that page is still
  // the console at the root, so it shares the root's connection.
  it("treats a page name at the root as the root", () => {
    at("/");
    prefs.setServerURL("http://host:8080");
    at("/scanner");
    expect(prefs.serverURL()).toBe("http://host:8080");
  });

  it("clearAll forgets every mount's connection", () => {
    at("/");
    prefs.setServerURL("https://host");
    at("/sdr-scanner/1/");
    prefs.setServerURL("https://host/sdr-scanner/1");
    prefs.setToken("token-one", true);
    at("/sdr-scanner/2/");
    prefs.setServerURL("https://host/sdr-scanner/2");
    prefs.setToken("token-two", false);
    window.localStorage.setItem("someone.elses.key", "kept");

    prefs.clearAll();

    for (const p of ["/", "/sdr-scanner/1/", "/sdr-scanner/2/"]) {
      at(p);
      expect(prefs.serverURL(), p).toBeNull();
      expect(prefs.token(), p).toBeNull();
    }
    expect(window.localStorage.getItem("someone.elses.key")).toBe("kept");
  });
});
