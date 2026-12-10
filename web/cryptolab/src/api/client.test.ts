import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./client";

// #1472: Crypto Lab is served by the daemon at /cryptolab/, or alone by
// `cryptolab serve` at the root, and either may be behind a reverse proxy
// under a path prefix. Its requests must go to the API under the same server
// root, not the origin's.
describe("API paths follow the server's root", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
    vi.unstubAllGlobals();
  });

  function at(page: string) {
    window.history.replaceState({}, "", page);
  }

  async function requested(): Promise<string> {
    const f = vi.fn(
      async (_input: RequestInfo | URL, _init?: RequestInit): Promise<Response> =>
        new Response("[]", { status: 200, headers: { "Content-Type": "application/json" } }),
    );
    vi.stubGlobal("fetch", f);
    await api.tools();
    return f.mock.calls[0][0] as string;
  }

  it("daemon at the origin root: unchanged", async () => {
    at("/cryptolab/");
    expect(await requested()).toBe("/api/v1/cryptolab/tools");
    expect(api.eventsURL("j1")).toBe("/api/v1/cryptolab/jobs/j1/events");
    expect(api.artifactURL("j1", "a b.bin")).toBe("/api/v1/cryptolab/jobs/j1/artifacts/a%20b.bin");
  });

  it("served alone at the origin root: unchanged", async () => {
    at("/");
    expect(await requested()).toBe("/api/v1/cryptolab/tools");
  });

  it("daemon behind a prefix", async () => {
    at("/sdr-scanner/1/cryptolab/");
    expect(await requested()).toBe("/sdr-scanner/1/api/v1/cryptolab/tools");
    expect(api.eventsURL("j1")).toBe("/sdr-scanner/1/api/v1/cryptolab/jobs/j1/events");
    expect(api.artifactURL("j1", "out.bin")).toBe(
      "/sdr-scanner/1/api/v1/cryptolab/jobs/j1/artifacts/out.bin",
    );
  });

  it("served alone behind a prefix", async () => {
    at("/tools/crypto/");
    expect(await requested()).toBe("/tools/crypto/api/v1/cryptolab/tools");
  });
});
