import { afterEach, describe, expect, it } from "vitest";
import { detectedBaseURL, mountPath, mountRoot, underMount } from "./baseURL";

// Issue #1472: the console is served at "/" by the daemon or under a path
// prefix by a reverse proxy, and must find its own mount.
describe("mountPath", () => {
  it("is / at the origin root", () => {
    expect(mountPath("https://host/")).toBe("/");
    expect(mountPath("http://host:8080/")).toBe("/");
    expect(mountPath("https://host/index.html")).toBe("/");
  });

  it("keeps a reverse-proxy prefix", () => {
    expect(mountPath("https://host/sdr-scanner/1/")).toBe("/sdr-scanner/1/");
  });

  it("drops index.html, the query and the hash route", () => {
    expect(mountPath("https://host/sdr-scanner/2/index.html")).toBe("/sdr-scanner/2/");
    expect(mountPath("https://host/sdr-scanner/2/?x=1#/talkgroups/a/b")).toBe(
      "/sdr-scanner/2/",
    );
  });

  // The daemon answers an unknown path with index.html, and that page's
  // relative assets load from the parent directory. A last segment without a
  // slash is therefore a page in the mount, not a deeper mount.
  it("takes a last segment without a slash as a page, not a directory", () => {
    expect(mountPath("http://host:8080/scanner")).toBe("/");
    expect(mountPath("https://host/sdr-scanner/1/scanner")).toBe("/sdr-scanner/1/");
  });

  it("is / for a bundle opened from disk", () => {
    expect(mountPath("file:///tmp/gophertrunk-web/index.html")).toBe("/");
  });

  it("is / for a URL it cannot parse", () => {
    expect(mountPath("not a url")).toBe("/");
  });
});

describe("mountRoot", () => {
  it("is empty at the root, so root paths are unchanged", () => {
    expect(mountRoot("https://host/")).toBe("");
    expect(underMount("/config/", "https://host/")).toBe("/config/");
  });

  it("prefixes paths under a mount", () => {
    expect(mountRoot("https://host/sdr-scanner/1/")).toBe("/sdr-scanner/1");
    expect(underMount("/config/", "https://host/sdr-scanner/1/")).toBe(
      "/sdr-scanner/1/config/",
    );
    expect(underMount("siglab/", "https://host/gt/index.html")).toBe("/gt/siglab/");
  });
});

describe("detectedBaseURL", () => {
  it("is the origin at the root", () => {
    expect(detectedBaseURL("https://host/")).toBe("https://host");
    expect(detectedBaseURL("http://192.168.1.42:8080/")).toBe("http://192.168.1.42:8080");
  });

  it("keeps the reverse-proxy prefix", () => {
    expect(detectedBaseURL("https://host/sdr-scanner/1/")).toBe("https://host/sdr-scanner/1");
    expect(detectedBaseURL("https://host/sdr-scanner/2/index.html")).toBe(
      "https://host/sdr-scanner/2",
    );
  });

  it("is empty for a bundle opened from disk", () => {
    expect(detectedBaseURL("file:///tmp/gophertrunk-web/index.html")).toBe("");
  });
});

// The defaults read the live document, which is what the rest of the console
// calls. jsdom follows history.replaceState.
describe("mount of the current document", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  it("follows the page URL", () => {
    window.history.replaceState({}, "", "/sdr-scanner/3/");
    expect(mountPath()).toBe("/sdr-scanner/3/");
    expect(mountRoot()).toBe("/sdr-scanner/3");
    expect(detectedBaseURL()).toBe(`${window.location.origin}/sdr-scanner/3`);
    expect(underMount("/rfscope/")).toBe("/sdr-scanner/3/rfscope/");
  });

  it("is the root at the root", () => {
    window.history.replaceState({}, "", "/");
    expect(mountPath()).toBe("/");
    expect(mountRoot()).toBe("");
    expect(detectedBaseURL()).toBe(window.location.origin);
  });
});
