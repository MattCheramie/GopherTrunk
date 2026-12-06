import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

vi.mock("../api/client", () => ({
  api: { history: vi.fn() },
}));

vi.mock("../api/write", () => ({
  writes: { sweepRetention: vi.fn() },
}));

import { api } from "../api/client";
import { useShared } from "../store/shared";
import type { CallRow } from "../api/types";
import { History } from "./History";

function resetStore() {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    connected: true,
    wsStatus: "idle",
    mutations: null,
    lastError: null,
    events: [],
    activeCalls: [],
    devices: [],
    systems: [],
    talkgroups: [],
    health: null,
    audio: null,
    scanner: null,
  });
}

function renderPanel(entry = "/history") {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <History />
    </MemoryRouter>,
  );
}

const row: CallRow = {
  id: 1,
  system: "250_013",
  protocol: "tetra",
  group_id: 1020545,
  source_id: 1005736,
  frequency_hz: 467912500,
  device_serial: "soapy-0",
  started_at: "2026-08-16T21:07:47Z",
};

describe("History panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // Regression: the client used to read the wrong envelope key, so every
  // History query rendered "No calls in the daemon's call log for this
  // filter" no matter what the daemon returned.
  it("renders the rows the daemon returned", async () => {
    vi.mocked(api.history).mockResolvedValue([row]);
    renderPanel();
    await waitFor(() => {
      expect(screen.getByText("1020545")).toBeInTheDocument();
    });
    expect(screen.queryByText(/No calls in the daemon's call log/)).toBeNull();
  });

  // #1379: a call's source_id is its LAST talker. A reply inside the hangtime
  // used to leave the row showing only the radio that answered.
  it("lists every radio heard in a call, in the order they spoke", async () => {
    vi.mocked(api.history).mockResolvedValue([
      { ...row, source_id: 315529, source_alpha: "Unit 29", talkers: [3200460, 315529] },
    ]);
    renderPanel();
    const first = await screen.findByRole("link", { name: "3200460" });
    const last = screen.getByRole("link", { name: "Unit 29" });
    expect(first).toHaveAttribute("href", "/rids/3200460");
    expect(last).toHaveAttribute("href", "/rids/315529");
    // Document order is speaking order.
    expect(
      first.compareDocumentPosition(last) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
  });

  it("shows the one source of a single-radio call", async () => {
    vi.mocked(api.history).mockResolvedValue([row]);
    renderPanel();
    const link = await screen.findByRole("link", { name: "1005736" });
    expect(link).toHaveAttribute("href", "/rids/1005736");
    expect(screen.getAllByRole("link")).toHaveLength(1);
  });

  it("seeds the filter from ?system= and ?group_id=", async () => {
    vi.mocked(api.history).mockResolvedValue([]);
    renderPanel("/history?system=250_013&group_id=1020545");
    await waitFor(() => {
      expect(api.history).toHaveBeenCalled();
    });
    expect(vi.mocked(api.history).mock.calls[0][1]).toMatchObject({
      system: "250_013",
      group_id: 1020545,
    });
  });

  it("seeds the filter from ?source_id= (the per-radio view)", async () => {
    vi.mocked(api.history).mockResolvedValue([]);
    renderPanel("/history?source_id=1005492");
    await waitFor(() => {
      expect(api.history).toHaveBeenCalled();
    });
    expect(vi.mocked(api.history).mock.calls[0][1]).toMatchObject({
      source_id: 1005492,
    });
  });

  // Regression: the Started column was a raw slice of the daemon's UTC
  // string, so an operator in UTC+3 saw History three hours behind the
  // activity feed and read it as "history stops updating".
  it("renders Started in the browser's local time, not UTC", async () => {
    vi.stubEnv("TZ", "Europe/Moscow"); // UTC+3
    try {
      vi.mocked(api.history).mockResolvedValue([
        { ...row, started_at: "2026-09-10T00:15:18Z" },
      ]);
      renderPanel();
      await waitFor(() => {
        expect(screen.getByText("2026-09-10 03:15:18")).toBeInTheDocument();
      });
      expect(screen.queryByText("2026-09-10 00:15:18")).toBeNull();
    } finally {
      vi.unstubAllEnvs();
    }
  });

  // Regression: History fetched once per filter change and never again, so
  // new calls appeared only on a page reload. A call.end in the live event
  // feed now triggers a (debounced) refetch.
  it("refetches after a call.end arrives in the event feed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      vi.mocked(api.history).mockResolvedValue([row]);
      renderPanel();
      await waitFor(() => {
        expect(api.history).toHaveBeenCalledTimes(1);
      });
      act(() => {
        useShared.getState().appendEvents([
          {
            kind: "call.end",
            timestamp: "2026-09-10T00:15:49Z",
            payload: { group_id: 1020545 },
          },
        ]);
      });
      // Not immediately — the refetch waits for the recorder's call.complete.
      expect(api.history).toHaveBeenCalledTimes(1);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(2_000);
      });
      await waitFor(() => {
        expect(api.history).toHaveBeenCalledTimes(2);
      });
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows the empty state when the filter matches nothing", async () => {
    vi.mocked(api.history).mockResolvedValue([]);
    renderPanel();
    await waitFor(() => {
      expect(
        screen.getByText(/No calls in the daemon's call log/),
      ).toBeInTheDocument();
    });
  });

  // Previous/next walk the table's filtered rows in TIME order, whatever the
  // table's sort, so an operator can follow an incident without closing the
  // modal.
  it("navigates previous/next through the filtered calls and persists auto-play", async () => {
    window.localStorage.clear();
    // Returned newest-first, matching the table's default Started-desc sort.
    vi.mocked(api.history).mockResolvedValue([
      { ...row, id: 13, group_id: 1003, talkgroup_alpha: "", started_at: "2026-09-10T00:00:03Z", has_recording: false },
      { ...row, id: 12, group_id: 1002, talkgroup_alpha: "", started_at: "2026-09-10T00:00:02Z", has_recording: false },
      { ...row, id: 11, group_id: 1001, talkgroup_alpha: "", started_at: "2026-09-10T00:00:01Z", has_recording: false },
    ]);
    renderPanel();

    fireEvent.click(await screen.findByText("1002"));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() =>
      expect(within(dialog).getByText("2 / 3")).toBeInTheDocument(),
    );

    // Next is the immediate FUTURE-time call (1003), regardless of the
    // table's newest-first display order.
    fireEvent.click(within(dialog).getByRole("button", { name: /next/i }));
    expect(within(dialog).getByText("TG 1003")).toBeInTheDocument();
    expect(within(dialog).getByText("3 / 3")).toBeInTheDocument();
    expect(
      within(dialog).getByRole("button", { name: /next/i }),
    ).toBeDisabled();

    // Previous walks back in time: 1003 -> 1002 -> 1001.
    fireEvent.click(within(dialog).getByRole("button", { name: /previous/i }));
    fireEvent.click(within(dialog).getByRole("button", { name: /previous/i }));
    expect(within(dialog).getByText("TG 1001")).toBeInTheDocument();
    expect(within(dialog).getByText("1 / 3")).toBeInTheDocument();
    expect(
      within(dialog).getByRole("button", { name: /previous/i }),
    ).toBeDisabled();

    fireEvent.click(within(dialog).getByLabelText(/auto-play next/i));
    await waitFor(() =>
      expect(window.localStorage.getItem("gt.history.autoplayNext")).toBe("1"),
    );
  });
  // With auto-play on, a recording that ends hands over to the next call IN
  // TIME that has a recording, skipping the ones without, and starts it.
  it("auto-plays the next recorded call when a recording ends", async () => {
    window.localStorage.clear();
    window.localStorage.setItem("gt.history.autoplayNext", "1");
    vi.mocked(api.history).mockResolvedValue([
      { ...row, id: 13, group_id: 1003, talkgroup_alpha: "", started_at: "2026-09-10T00:00:03Z", has_recording: true },
      { ...row, id: 12, group_id: 1002, talkgroup_alpha: "", started_at: "2026-09-10T00:00:02Z", has_recording: false },
      { ...row, id: 11, group_id: 1001, talkgroup_alpha: "", started_at: "2026-09-10T00:00:01Z", has_recording: true },
    ]);
    const blob = new Blob([new Uint8Array([1, 2, 3])], { type: "audio/wav" });
    const fetchMock = vi.fn(
      async (_url: string) =>
        ({ ok: true, status: 200, blob: async () => blob }) as unknown as Response,
    );
    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("URL", {
      ...URL,
      createObjectURL: vi.fn(() => "blob:mock-url"),
      revokeObjectURL: vi.fn(),
    });
    const play = vi.fn(() => Promise.resolve());
    const original = window.HTMLMediaElement.prototype.play;
    Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
      configurable: true,
      value: play,
    });
    try {
      renderPanel();
      // A plain row click opens the call but never starts audio.
      fireEvent.click(await screen.findByText("1001"));
      const dialog = await screen.findByRole("dialog");
      await waitFor(() =>
        expect(dialog.querySelector("audio")).toBeInTheDocument(),
      );
      expect(play).not.toHaveBeenCalled();

      fireEvent.ended(dialog.querySelector("audio") as HTMLAudioElement);
      // 1002 has no recording: the run goes straight to 1003 and plays it.
      await waitFor(() =>
        expect(within(dialog).getByText("TG 1003")).toBeInTheDocument(),
      );
      await waitFor(() => expect(play).toHaveBeenCalledTimes(1));
      expect(fetchMock.mock.calls.map((c) => c[0])).toEqual([
        "http://localhost:8080/api/v1/calls/11/audio",
        "http://localhost:8080/api/v1/calls/13/audio",
      ]);

      // 1003 is the last call: its end starts nothing more.
      fireEvent.ended(dialog.querySelector("audio") as HTMLAudioElement);
      expect(within(dialog).getByText("TG 1003")).toBeInTheDocument();
      expect(play).toHaveBeenCalledTimes(1);
    } finally {
      Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
        configurable: true,
        value: original,
      });
      vi.unstubAllGlobals();
    }
  });
});
