import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./client";

afterEach(() => vi.restoreAllMocks());

function mockFetch(bodyObj: unknown) {
  const fn = vi.fn(
    async (_input: RequestInfo | URL, _init?: RequestInit): Promise<Response> =>
      new Response(JSON.stringify(bodyObj), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
  );
  vi.stubGlobal("fetch", fn);
  return fn;
}

describe("RR client credential headers", () => {
  it("rrVerify POSTs with the X-RR-* login the user is editing (no app key)", async () => {
    const fetchMock = mockFetch({ ok: true, premium: true, username: "alice" });
    const r = await api.rrVerify({ user: "alice", pass: "pw" });
    expect(r.ok).toBe(true);
    expect(r.premium).toBe(true);

    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/v1/config/rr/verify");
    expect(init?.method).toBe("POST");
    const h = init?.headers as Record<string, string>;
    // The SOAP app key is built into the binary — never sent from the browser.
    expect(h["X-RR-Key"]).toBeUndefined();
    expect(h["X-RR-User"]).toBe("alice");
    expect(h["X-RR-Pass"]).toBe("pw");
  });

  it("omits empty/blank cred headers", async () => {
    const fetchMock = mockFetch({ results: [] });
    await api.rrStates({ user: "  ", pass: undefined });
    const h = fetchMock.mock.calls[0][1]?.headers as Record<string, string>;
    expect(h["X-RR-Key"]).toBeUndefined();
    expect(h["X-RR-User"]).toBeUndefined();
    expect(h["X-RR-Pass"]).toBeUndefined();
  });
});

// #1472: the builder is served by the daemon at /config/, or alone at the
// root, and either may be behind a reverse proxy under a path prefix. Its
// requests must go to the API under the same server root, not the origin's.
describe("API requests follow the server's root", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  async function requestedFrom(page: string): Promise<string> {
    window.history.replaceState({}, "", page);
    const fetchMock = mockFetch({ files: [] });
    await api.listFiles();
    return fetchMock.mock.calls[0][0] as string;
  }

  it("daemon at the origin root: unchanged", async () => {
    expect(await requestedFrom("/config/")).toBe("/api/v1/config/files");
  });

  it("served alone at the origin root: unchanged", async () => {
    expect(await requestedFrom("/")).toBe("/api/v1/config/files");
  });

  it("daemon behind a prefix", async () => {
    expect(await requestedFrom("/sdr-scanner/1/config/")).toBe(
      "/sdr-scanner/1/api/v1/config/files",
    );
  });

  it("served alone behind a prefix", async () => {
    expect(await requestedFrom("/tools/builder/")).toBe("/tools/builder/api/v1/config/files");
  });
});
