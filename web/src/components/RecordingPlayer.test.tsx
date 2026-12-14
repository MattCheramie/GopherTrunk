import { describe, it, expect, beforeEach, afterEach, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { RecordingPlayer } from "./RecordingPlayer";

const cfg = { baseURL: "http://localhost:8080", token: null };

describe("RecordingPlayer", () => {
  beforeEach(() => {
    // jsdom lacks the object-URL APIs; stub them so the component can run.
    vi.stubGlobal("URL", {
      ...URL,
      createObjectURL: vi.fn(() => "blob:mock-url"),
      revokeObjectURL: vi.fn(),
    });
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("fetches the recording with the bearer token and plays the blob", async () => {
    const blob = new Blob([new Uint8Array([1, 2, 3])], { type: "audio/wav" });
    // A minimal Response stand-in: jsdom's real Response.blob() is unreliable,
    // and the component only touches ok/status/blob().
    const fetchMock = vi.fn(
      async (_url: string, _init?: RequestInit) =>
        ({ ok: true, status: 200, blob: async () => blob }) as unknown as Response,
    );
    vi.stubGlobal("fetch", fetchMock);

    render(
      <RecordingPlayer cfg={{ baseURL: "http://localhost:8080", token: "sekret" }} callId={5202} />,
    );

    await waitFor(() =>
      expect(document.querySelector("audio")).toBeInTheDocument(),
    );
    // The <audio> plays the object URL, never the raw API URL — so a media
    // element quirk / missing auth header can't silently kill playback.
    expect(document.querySelector("audio")?.getAttribute("src")).toBe(
      "blob:mock-url",
    );
    // The fetch carried the Authorization header the bare element can't.
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("http://localhost:8080/api/v1/calls/5202/audio");
    expect(init?.headers).toMatchObject({
      Authorization: "Bearer sekret",
    });
  });

  it("shows a visible message instead of a dead player when the recording is gone", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          ({
            ok: false,
            status: 404,
            blob: async () => new Blob(),
          }) as unknown as Response,
      ),
    );

    render(<RecordingPlayer cfg={cfg} callId={9} />);

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(/unavailable/i),
    );
    expect(document.querySelector("audio")).not.toBeInTheDocument();
  });

  it("can auto-play on load and reports the end of the recording", async () => {
    const blob = new Blob([new Uint8Array([1, 2, 3])], { type: "audio/wav" });
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          ({ ok: true, status: 200, blob: async () => blob }) as unknown as Response,
      ),
    );
    const play = vi.fn(() => Promise.resolve());
    const original = window.HTMLMediaElement.prototype.play;
    Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
      configurable: true,
      value: play,
    });
    const onEnded = vi.fn();
    try {
      render(<RecordingPlayer cfg={cfg} callId={7} autoPlay onEnded={onEnded} />);
      await waitFor(() =>
        expect(document.querySelector("audio")).toBeInTheDocument(),
      );
      await waitFor(() => expect(play).toHaveBeenCalled());
      const audio = document.querySelector("audio") as HTMLAudioElement;
      fireEvent.ended(audio);
      expect(onEnded).toHaveBeenCalledTimes(1);
    } finally {
      Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
        configurable: true,
        value: original,
      });
    }
  });

  // Previous/next keeps one player mounted while the call id changes. The old
  // call's audio is still on screen for a moment, with its object URL already
  // revoked; auto-play must wait for the NEW call's blob.
  it("waits for the new call's recording before it auto-plays", async () => {
    const blob = new Blob([new Uint8Array([1, 2, 3])], { type: "audio/wav" });
    let releaseSecond: (r: Response) => void = () => {};
    const second = new Promise<Response>((resolve) => {
      releaseSecond = resolve;
    });
    const ok = { ok: true, status: 200, blob: async () => blob } as unknown as Response;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => (url.endsWith("/calls/8/audio") ? second : ok)),
    );
    const play = vi.fn(() => Promise.resolve());
    const original = window.HTMLMediaElement.prototype.play;
    Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
      configurable: true,
      value: play,
    });
    try {
      const { rerender } = render(<RecordingPlayer cfg={cfg} callId={7} />);
      await waitFor(() =>
        expect(document.querySelector("audio")).toBeInTheDocument(),
      );
      expect(play).not.toHaveBeenCalled();

      rerender(<RecordingPlayer cfg={cfg} callId={8} autoPlay />);
      // Call 8 is still loading: nothing may play yet.
      await waitFor(() =>
        expect(screen.getByText(/Loading recording/)).toBeInTheDocument(),
      );
      expect(play).not.toHaveBeenCalled();

      releaseSecond(ok);
      await waitFor(() => expect(play).toHaveBeenCalledTimes(1));
    } finally {
      Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
        configurable: true,
        value: original,
      });
    }
  });

  // Safari, and Chrome on a tab with no interaction yet, refuse a play() that
  // no click started. The run then stops; the operator has to be told why.
  it("says so when the browser blocks automatic playback", async () => {
    const blob = new Blob([new Uint8Array([1, 2, 3])], { type: "audio/wav" });
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          ({ ok: true, status: 200, blob: async () => blob }) as unknown as Response,
      ),
    );
    const play = vi.fn(() =>
      Promise.reject(new DOMException("play() was blocked", "NotAllowedError")),
    );
    const original = window.HTMLMediaElement.prototype.play;
    Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
      configurable: true,
      value: play,
    });
    try {
      render(<RecordingPlayer cfg={cfg} callId={7} autoPlay />);
      await waitFor(() =>
        expect(screen.getByRole("status")).toHaveTextContent(/blocked/i),
      );
      // Pressing play clears the notice.
      fireEvent.play(document.querySelector("audio") as HTMLAudioElement);
      expect(screen.queryByRole("status")).not.toBeInTheDocument();
    } finally {
      Object.defineProperty(window.HTMLMediaElement.prototype, "play", {
        configurable: true,
        value: original,
      });
    }
  });

  it("surfaces the daemon's own error detail instead of guessing retention", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          ({
            ok: false,
            status: 404,
            json: async () => ({ error: "recording file is gone" }),
            blob: async () => new Blob(),
          }) as unknown as Response,
      ),
    );

    render(<RecordingPlayer cfg={cfg} callId={9} />);

    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(
        /recording file is gone/i,
      ),
    );
    // The speculative retention hint must not override the server's reason.
    expect(screen.getByRole("alert")).not.toHaveTextContent(/retention/i);
  });
});
