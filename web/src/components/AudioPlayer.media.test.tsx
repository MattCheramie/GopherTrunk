import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { render, screen, fireEvent, waitFor, act } from "@testing-library/react";

// #1417: on Android the live player must play through the <audio> element
// with the daemon's between-call keepalive, and keep a media-session
// identity while no call is up. Desktop and token daemons keep Web Audio.
const webAudio: string[] = [];
const media: string[] = [];
vi.mock("../audio/streamPlayer", () => ({
  createStreamPlayer: (opts: { url: string }) => {
    webAudio.push(opts.url);
    return { start: vi.fn(), stop: vi.fn(), reconnect: vi.fn(), setVolume: vi.fn(), setMuted: vi.fn() };
  },
}));
vi.mock("../audio/mediaElementPlayer", async () => {
  const actual = await vi.importActual<typeof import("../audio/mediaElementPlayer")>(
    "../audio/mediaElementPlayer",
  );
  return {
    ...actual,
    createMediaElementPlayer: (opts: { url: string; element: HTMLAudioElement }) => {
      media.push(opts.url);
      expect(opts.element).toBeInstanceOf(HTMLAudioElement);
      return { start: vi.fn(), stop: vi.fn(), reconnect: vi.fn(), setVolume: vi.fn(), setMuted: vi.fn() };
    },
  };
});
vi.mock("../api/client", async () => {
  const actual = await vi.importActual<typeof import("../api/client")>("../api/client");
  return {
    ...actual,
    api: { activeCalls: vi.fn().mockResolvedValue([]), audio: vi.fn(() => new Promise(() => {})) },
  };
});

import { AudioPlayer } from "./AudioPlayer";
import { useShared } from "../store/shared";

const ANDROID = "Mozilla/5.0 (Android 14; Mobile; rv:133.0) Gecko/133.0 Firefox/133.0";
const DESKTOP = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0";

class FakeMetadata {
  constructor(public init: { title: string; artist: string; album: string }) {}
}
const session: { metadata: FakeMetadata | null; playbackState: string } = {
  metadata: null,
  playbackState: "none",
};

function setUA(ua: string) {
  Object.defineProperty(navigator, "userAgent", { value: ua, configurable: true });
}

describe("AudioPlayer mobile backend (#1417)", () => {
  const origUA = navigator.userAgent;
  beforeEach(() => {
    webAudio.length = 0;
    media.length = 0;
    session.metadata = null;
    session.playbackState = "none";
    Object.defineProperty(navigator, "mediaSession", { value: session, configurable: true });
    vi.stubGlobal("MediaMetadata", FakeMetadata);
    useShared.setState({ serverURL: "http://localhost:8080", token: null, activeCalls: [], audio: null });
  });
  afterEach(() => {
    setUA(origUA);
    vi.unstubAllGlobals();
  });

  it("plays through the <audio> element with keepalive on Android", async () => {
    setUA(ANDROID);
    render(<AudioPlayer />);
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(media).toHaveLength(1));
    expect(media[0]).toContain("keepalive=1");
    expect(webAudio).toHaveLength(0);
  });

  it("keeps a media-session identity between calls while enabled", async () => {
    setUA(ANDROID);
    render(<AudioPlayer />);
    expect(session.metadata).toBeNull();
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(session.playbackState).toBe("playing"));
    expect(session.metadata?.init.title).toBe("Live scanner audio");
    act(() => {
      fireEvent.click(screen.getByLabelText("Stop audio"));
    });
    expect(session.metadata).toBeNull();
    expect(session.playbackState).toBe("none");
  });

  it("keeps Web Audio on desktop, without keepalive", async () => {
    setUA(DESKTOP);
    render(<AudioPlayer />);
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(webAudio).toHaveLength(1));
    expect(webAudio[0]).not.toContain("keepalive");
    expect(media).toHaveLength(0);
  });

  it("keeps Web Audio on Android when the daemon needs a token", async () => {
    setUA(ANDROID);
    useShared.setState({ token: "secret" });
    render(<AudioPlayer />);
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(webAudio).toHaveLength(1));
    expect(media).toHaveLength(0);
  });
});

// #1417 follow-up: a pause the OS made (the lock-screen Pause button,
// another app taking audio focus), the lock-screen controls, and a failed
// stream must all leave a player the next tap can restart.
describe("AudioPlayer lock-screen controls (#1417)", () => {
  const origUA = navigator.userAgent;
  type Opts = { url: string; onStateChange: (s: string) => void; onError: (m: string) => void };
  let opts: Opts[] = [];
  let stops = 0;
  const handlers: Record<string, (() => void) | null> = {};
  const fakeSession = {
    metadata: null as FakeMetadata | null,
    playbackState: "none",
    setActionHandler: (a: string, h: (() => void) | null) => {
      handlers[a] = h;
    },
  };

  beforeEach(async () => {
    opts = [];
    stops = 0;
    for (const k of Object.keys(handlers)) delete handlers[k];
    fakeSession.metadata = null;
    fakeSession.playbackState = "none";
    Object.defineProperty(navigator, "mediaSession", { value: fakeSession, configurable: true });
    vi.stubGlobal("MediaMetadata", FakeMetadata);
    setUA(ANDROID);
    const mod = await import("../audio/mediaElementPlayer");
    vi.spyOn(mod, "createMediaElementPlayer").mockImplementation(((o: Opts) => {
      opts.push(o);
      return {
        start: vi.fn(),
        stop: vi.fn(() => {
          stops++;
          o.onStateChange("stopped");
        }),
        reconnect: vi.fn(),
        setVolume: vi.fn(),
        setMuted: vi.fn(),
      };
    }) as never);
    useShared.setState({ serverURL: "http://localhost:8080", token: null, activeCalls: [], audio: null });
  });
  afterEach(() => {
    setUA(origUA);
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("an OS pause shows the enable button, keeps a paused notification, and the next tap restarts", async () => {
    render(<AudioPlayer />);
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(opts).toHaveLength(1));
    act(() => opts[0].onStateChange("playing"));
    act(() => opts[0].onStateChange("paused"));
    expect(screen.getByLabelText("Enable audio")).toBeTruthy();
    expect(stops).toBe(1);
    expect(fakeSession.playbackState).toBe("paused");
    expect(fakeSession.metadata).not.toBeNull();
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(opts).toHaveLength(2));
  });

  it("lock-screen Pause stops the stream, Play starts it again, Stop turns audio off", async () => {
    render(<AudioPlayer />);
    expect(handlers.play).toBeTypeOf("function");
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(opts).toHaveLength(1));
    act(() => opts[0].onStateChange("playing"));
    act(() => handlers.pause!());
    expect(stops).toBe(1);
    expect(fakeSession.playbackState).toBe("paused");
    act(() => handlers.play!());
    await waitFor(() => expect(opts).toHaveLength(2));
    act(() => opts[1].onStateChange("playing"));
    expect(fakeSession.playbackState).toBe("playing");
    act(() => handlers.stop!());
    expect(fakeSession.playbackState).toBe("none");
    expect(fakeSession.metadata).toBeNull();
  });

  it("a failed stream is retried by the next tap", async () => {
    render(<AudioPlayer />);
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(opts).toHaveLength(1));
    act(() => opts[0].onError("stream error"));
    fireEvent.click(screen.getByLabelText("Enable audio"));
    await waitFor(() => expect(opts).toHaveLength(2));
  });
});
