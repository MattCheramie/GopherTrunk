import { describe, it, expect } from "vitest";
import { SW_NAVIGATE_FALLBACK_DENYLIST } from "./swDenylist";
import { NAV_ITEMS, externalHref } from "../nav/registry";

function denied(path: string): boolean {
  return SW_NAVIGATE_FALLBACK_DENYLIST.some((re) => re.test(path));
}

// Every `external` nav item is a daemon-served sibling console living at a
// subpath under the main console's service-worker scope, opened in a new
// tab via a plain <a href> navigation. If such a path is not on the SW's
// navigateFallbackDenylist, the SW answers the navigation with our own cached
// index.html and the console opens blank (the RFScope/SigLab blank-page bug;
// previously seen and fixed for /config/). This pins that invariant so adding
// a new external console without denylisting it fails CI.
describe("SW navigateFallbackDenylist", () => {
  it("denylists every external console path so the SW doesn't shadow it", () => {
    const external = NAV_ITEMS.filter((i) => i.external);
    expect(external.length).toBeGreaterThan(0);
    for (const item of external) {
      expect(denied(item.to), `${item.to} must be on the SW navigateFallbackDenylist`).toBe(true);
    }
  });

  // #1472: behind a reverse proxy the console (and its service worker's
  // scope) sits under a path prefix, and so do its siblings and the API.
  // Patterns anchored at the origin root matched none of them there.
  it("denylists the same paths under a reverse-proxy prefix", () => {
    const original = window.location.pathname;
    try {
      window.history.replaceState({}, "", "/sdr-scanner/1/");
      for (const item of NAV_ITEMS.filter((i) => i.external)) {
        const href = externalHref(item);
        expect(href.startsWith("/sdr-scanner/1/")).toBe(true);
        expect(denied(href), `${href} must be on the SW navigateFallbackDenylist`).toBe(true);
      }
    } finally {
      window.history.replaceState({}, "", original);
    }
    expect(denied("/sdr-scanner/1/api/v1/hunt/export?format=bundle")).toBe(true);
    expect(denied("/sdr-scanner/1/metrics")).toBe(true);
  });

  it("still denylists the API and metrics at the origin root", () => {
    expect(denied("/api/v1/calls/history?format=csv")).toBe(true);
    expect(denied("/metrics")).toBe(true);
  });

  // The static release bundle keeps the consoles in folders beside the main
  // console's index.html; the Config Builder's is configbuilder/, not config/.
  it("denylists the sibling consoles' folders in the static bundle", () => {
    for (const p of ["/configbuilder/", "/siglab/", "/rfscope/", "/sdr-scanner/1/configbuilder/"]) {
      expect(denied(p), `${p} must be on the SW navigateFallbackDenylist`).toBe(true);
    }
  });

  // The daemon redirects /config to config/. A navigation the service worker
  // answers itself never gets that redirect, so the slash-less form has to
  // reach the network too (seen in Chromium: /sdr-scanner/1/config showed the
  // main console once the worker was installed).
  it("denylists a console's directory without its trailing slash", () => {
    for (const item of NAV_ITEMS.filter((i) => i.external)) {
      const bare = item.to.replace(/\/$/, "");
      expect(denied(bare), `${bare} must be on the SW navigateFallbackDenylist`).toBe(true);
      expect(denied(`/sdr-scanner/1${bare}`)).toBe(true);
      expect(denied(`${bare}?x=1`)).toBe(true);
    }
  });

  // The console's own navigations must keep their offline fallback: the mount
  // directory, with or without index.html, at the root and under a prefix.
  it("leaves the console's own pages to the fallback", () => {
    for (const p of [
      "/",
      "/index.html",
      "/sdr-scanner/1/",
      "/sdr-scanner/1/index.html",
      "/metrics-ui/",
      // Names that only begin like a console's.
      "/configs/",
      "/siglab2/",
      "/sdr-scanner/config-1/",
    ]) {
      expect(denied(p), `${p} must keep the navigate fallback`).toBe(false);
    }
  });
});
