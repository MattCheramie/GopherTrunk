import { afterEach, describe, expect, it } from "vitest";
import { api, joinURL } from "./client";

// #1472: Signal Lab is served by the daemon at /siglab/, or alone by
// `siglab serve` at the root, and either may be behind a reverse proxy under
// a path prefix. With no explicit base its requests go to the API under the
// same server root, not the origin's.
describe("joinURL", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  function at(page: string) {
    window.history.replaceState({}, "", page);
  }

  it("daemon at the origin root: unchanged", () => {
    at("/siglab/");
    expect(joinURL("", "/api/v1/siglab/protocols")).toBe("/api/v1/siglab/protocols");
  });

  it("served alone at the origin root: unchanged", () => {
    at("/");
    expect(joinURL("", "/api/v1/siglab/protocols")).toBe("/api/v1/siglab/protocols");
  });

  it("daemon behind a prefix", () => {
    at("/sdr-scanner/1/siglab/");
    expect(joinURL("", "/api/v1/siglab/protocols")).toBe(
      "/sdr-scanner/1/api/v1/siglab/protocols",
    );
  });

  it("served alone behind a prefix", () => {
    at("/tools/lab/");
    expect(joinURL("", "/api/v1/siglab/protocols")).toBe("/tools/lab/api/v1/siglab/protocols");
  });

  it("an explicit base wins and keeps its own path", () => {
    at("/sdr-scanner/1/siglab/");
    expect(joinURL("https://other/gt/", "/api/v1/siglab/protocols")).toBe(
      "https://other/gt/api/v1/siglab/protocols",
    );
  });

  // The URLs handed to the browser itself (EventSource, <a download>) are
  // built by the same function.
  it("puts the browser-native URLs under the prefix too", () => {
    at("/sdr-scanner/1/siglab/");
    const cfg = { baseURL: "", token: null };
    expect(api.jobEventsURL(cfg, "j1")).toBe("/sdr-scanner/1/api/v1/siglab/jobs/j1/events");
    expect(api.captureDownloadURL(cfg, "c1")).toBe(
      "/sdr-scanner/1/api/v1/siglab/captures/c1/download",
    );
  });
});
