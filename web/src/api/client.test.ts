import { describe, it, expect, afterEach, vi } from "vitest";
import { api, eventsWebSocketURL, joinURL, type ClientConfig } from "./client";
import { diagWebSocketURL } from "./diag";
import { mixerWebSocketURL } from "./mixer";
import { streamWebSocketURL } from "./spectrum";
import { symbolWebSocketURL } from "./symbols";

// Regression coverage for issue #290: the WebSocket URL must always be
// a well-formed ws(s):// URL with a host — never "ws:/api/v1/events/ws".
describe("eventsWebSocketURL", () => {
  it("derives ws:// from an http base URL", () => {
    expect(
      eventsWebSocketURL({ baseURL: "http://host:8080", token: null }),
    ).toBe("ws://host:8080/api/v1/events/ws");
  });

  it("derives wss:// from an https base URL", () => {
    expect(eventsWebSocketURL({ baseURL: "https://host", token: null })).toBe(
      "wss://host/api/v1/events/ws",
    );
  });

  it("normalizes an uppercase scheme", () => {
    expect(eventsWebSocketURL({ baseURL: "HTTPS://host", token: null })).toBe(
      "wss://host/api/v1/events/ws",
    );
  });

  it("tolerates a trailing slash on the base URL", () => {
    expect(
      eventsWebSocketURL({ baseURL: "http://host:8080/", token: null }),
    ).toBe("ws://host:8080/api/v1/events/ws");
  });

  it("falls back to the document origin when baseURL is empty", () => {
    // Same-origin deployment: resolve against the current document.
    const expected = `${window.location.origin.replace(/^http/, "ws")}/api/v1/events/ws`;
    expect(eventsWebSocketURL({ baseURL: "", token: null })).toBe(expected);
  });

  // #1472: a daemon reached through a reverse proxy under a path prefix. The
  // old builder resolved "/api/…" against the base and lost the prefix, so
  // the status stayed Connecting while every HTTP request worked.
  it("keeps a reverse-proxy prefix", () => {
    expect(
      eventsWebSocketURL({ baseURL: "https://host/sdr-scanner/1", token: null }),
    ).toBe("wss://host/sdr-scanner/1/api/v1/events/ws");
    expect(
      eventsWebSocketURL({ baseURL: "http://host:8080/gt/", token: null }),
    ).toBe("ws://host:8080/gt/api/v1/events/ws");
  });
});

// #1472: every live stream has its own URL builder, and each one had the
// same defect. One base with a prefix, one without, through all five.
describe("stream WebSocket URLs under a reverse-proxy prefix", () => {
  const noop = () => {};
  const builders: Array<[string, (cfg: ClientConfig) => string, string]> = [
    ["events", (c) => eventsWebSocketURL(c), "/api/v1/events/ws"],
    ["iq", (c) => diagWebSocketURL(c, { serial: "s1", onFrame: noop }), "/api/v1/diag/iq"],
    [
      "spectrum",
      (c) => streamWebSocketURL(c, { serial: "s1", onFrame: noop }),
      "/api/v1/spectrum/stream",
    ],
    [
      "symbols",
      (c) => symbolWebSocketURL(c, { serial: "s1", onFrame: noop }),
      "/api/v1/diag/symbols",
    ],
    ["mixer", (c) => mixerWebSocketURL(c, { serial: "s1", onFrame: noop }), "/api/v1/diag/mixer"],
  ];

  for (const [name, build, path] of builders) {
    it(`${name}: stays under the prefix`, () => {
      const u = new URL(build({ baseURL: "https://host/sdr-scanner/2", token: null }));
      expect(u.protocol).toBe("wss:");
      expect(u.host).toBe("host");
      expect(u.pathname).toBe(`/sdr-scanner/2${path}`);
    });

    it(`${name}: is unchanged for a daemon at the origin root`, () => {
      const u = new URL(build({ baseURL: "http://host:8080", token: null }));
      expect(u.protocol).toBe("ws:");
      expect(u.host).toBe("host:8080");
      expect(u.pathname).toBe(path);
    });
  }
});

describe("joinURL", () => {
  const original = window.location.pathname;
  afterEach(() => {
    window.history.replaceState({}, "", original);
  });

  it("joins without doubling or dropping slashes", () => {
    expect(joinURL("http://host:8080", "/api/v1/health")).toBe("http://host:8080/api/v1/health");
    expect(joinURL("http://host:8080/", "api/v1/health")).toBe("http://host:8080/api/v1/health");
    expect(joinURL("https://host/sdr-scanner/1", "/api/v1/health")).toBe(
      "https://host/sdr-scanner/1/api/v1/health",
    );
  });

  // An empty base is "the daemon that serves this page". At the origin root
  // that is the path it always was.
  it("gives a root path for an empty base at the origin root", () => {
    window.history.replaceState({}, "", "/");
    expect(joinURL("", "/api/v1/health")).toBe("/api/v1/health");
  });

  it("gives a path under the mount for an empty base behind a prefix", () => {
    window.history.replaceState({}, "", "/sdr-scanner/1/");
    expect(joinURL("", "/api/v1/health")).toBe("/sdr-scanner/1/api/v1/health");
    const ws = eventsWebSocketURL({ baseURL: "", token: null });
    expect(new URL(ws).pathname).toBe("/sdr-scanner/1/api/v1/events/ws");
  });
});

// The daemon answers GET /api/v1/calls/history with {"calls":[…]} — see
// internal/api/handlers.go. Reading any other key silently yields an empty
// table via the `?? []` fallback, which is what made the History page look
// like "search by talkgroup is broken" when the filter was fine all along.
describe("api.history", () => {
  const cfg: ClientConfig = { baseURL: "http://host:8080", token: null };

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function stubFetch(body: unknown): ReturnType<typeof vi.fn> {
    const f = vi.fn().mockResolvedValue(
      new Response(JSON.stringify(body), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", f);
    return f;
  }

  it("unwraps the daemon's `calls` envelope", async () => {
    stubFetch({ calls: [{ id: 7, system: "250_013", group_id: 1020545 }] });
    const rows = await api.history(cfg, {});
    expect(rows).toHaveLength(1);
    expect(rows[0].group_id).toBe(1020545);
  });

  it("passes limit / system / group_id through as query params", async () => {
    const f = stubFetch({ calls: [] });
    await api.history(cfg, { limit: 200, system: "250_013", group_id: 1020545 });
    const url = new URL(f.mock.calls[0][0] as string);
    expect(url.pathname).toBe("/api/v1/calls/history");
    expect(url.searchParams.get("limit")).toBe("200");
    expect(url.searchParams.get("system")).toBe("250_013");
    expect(url.searchParams.get("group_id")).toBe("1020545");
  });

  it("returns an empty list when the daemon sends no calls key", async () => {
    stubFetch({});
    await expect(api.history(cfg, {})).resolves.toEqual([]);
  });

  // #1472: the CSV export builds its own URL; it must keep the base's prefix
  // and not double a trailing slash.
  it("requests the CSV export under the base's prefix", async () => {
    const f = stubFetch({});
    await api.historyCSV({ baseURL: "https://host/sdr-scanner/1/", token: null }, { limit: 5 });
    const url = new URL(f.mock.calls[0][0] as string);
    expect(url.pathname).toBe("/sdr-scanner/1/api/v1/calls/history");
    expect(url.searchParams.get("format")).toBe("csv");
  });
});
