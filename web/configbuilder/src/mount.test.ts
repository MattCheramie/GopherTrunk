import { afterEach, describe, expect, it } from "vitest";
import { daemonPath, daemonRoot, pageDir } from "./mount";

// Issue #1472. This file is the same in every sibling console that has a
// test runner (web/consoles_sync_test.go compares the copies).
describe("daemonRoot", () => {
  it("is empty when the daemon serves the console at the origin root", () => {
    expect(daemonRoot("config", "http://host:8080/config/")).toBe("");
    expect(daemonRoot("siglab", "https://host/siglab/index.html")).toBe("");
    expect(daemonPath("config", "/api/v1/runtime", "http://host:8080/config/")).toBe(
      "/api/v1/runtime",
    );
  });

  it("is empty when the console is served alone at the origin root", () => {
    expect(daemonRoot("config", "http://127.0.0.1:8090/")).toBe("");
    expect(daemonRoot("siglab", "http://127.0.0.1:8090/index.html")).toBe("");
  });

  it("is the proxy prefix when the daemon is served under one", () => {
    expect(daemonRoot("config", "https://host/sdr-scanner/1/config/")).toBe("/sdr-scanner/1");
    expect(daemonRoot("rfscope", "https://host/sdr-scanner/1/rfscope/index.html")).toBe(
      "/sdr-scanner/1",
    );
    expect(daemonPath("cryptolab", "/api/v1/cryptolab/tools", "https://host/gt/cryptolab/")).toBe(
      "/gt/api/v1/cryptolab/tools",
    );
  });

  it("is the bundle's root when the console is a folder of the static bundle", () => {
    // gophertrunk-web/ holds the config builder in configbuilder/, not config/.
    // At the origin root this must stay "/api/v1/…", as before #1472.
    expect(daemonRoot("config", "https://host/configbuilder/")).toBe("");
    expect(daemonPath("config", "/api/v1/config/files", "https://host/configbuilder/")).toBe(
      "/api/v1/config/files",
    );
    expect(daemonRoot("config", "https://host/sdr-scanner/1/configbuilder/index.html")).toBe(
      "/sdr-scanner/1",
    );
    expect(daemonRoot("siglab", "https://host/sdr-scanner/1/siglab/")).toBe("/sdr-scanner/1");
    // Only the config builder has a second folder name.
    expect(daemonRoot("siglab", "https://host/x/configbuilder/")).toBe("/x/configbuilder");
  });

  it("is the console's own directory when it is served alone under a prefix", () => {
    expect(daemonRoot("config", "https://host/tools/builder/")).toBe("/tools/builder");
    expect(daemonPath("config", "/api/v1/config/files", "https://host/tools/builder/")).toBe(
      "/tools/builder/api/v1/config/files",
    );
  });

  it("only strips this console's own directory name", () => {
    // Signal Lab served alone under a prefix that ends in another console's
    // name is not the daemon's /config/.
    expect(daemonRoot("siglab", "https://host/x/config/")).toBe("/x/config");
    // A prefix that merely ends with the same letters is not it either.
    expect(daemonRoot("config", "https://host/myconfig/")).toBe("/myconfig");
  });

  it("strips one level only", () => {
    // The daemon proxied under /config/ serves its builder at /config/config/.
    expect(daemonRoot("config", "https://host/config/config/")).toBe("/config");
  });

  it("ignores the query, the hash and a page name", () => {
    expect(daemonRoot("siglab", "https://host/gt/siglab/?x=1#/captures/a/b")).toBe("/gt");
    // The server answers an unknown path with index.html; its assets load
    // from the console's directory, so that is still where it is mounted.
    expect(daemonRoot("config", "https://host/gt/config/anything")).toBe("/gt");
  });

  it("is empty for a page that is not served over http(s)", () => {
    expect(daemonRoot("config", "file:///tmp/config/index.html")).toBe("");
    expect(pageDir("not a url")).toBe("/");
  });
});

describe("daemonRoot of the current document", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  it("follows the page URL", () => {
    window.history.replaceState({}, "", "/sdr-scanner/2/siglab/");
    expect(pageDir()).toBe("/sdr-scanner/2/siglab/");
    expect(daemonRoot("siglab")).toBe("/sdr-scanner/2");
    expect(daemonPath("siglab", "/config/")).toBe("/sdr-scanner/2/config/");
  });
});
