import { describe, it, expect, vi, beforeEach, type Mock } from "vitest";
import { act, render, screen, waitFor, fireEvent } from "@testing-library/react";

vi.mock("../api/spectrum", async (importOriginal) => ({
  // groupMemberAt is pure; keep the real one.
  groupMemberAt: (await importOriginal<typeof import("../api/spectrum")>()).groupMemberAt,
  fetchSpectrumDevices: vi.fn(),
  openSpectrumStream: vi.fn(),
  tuneSpectrumDevice: vi.fn().mockResolvedValue(undefined),
}));

vi.mock("../api/bookmarks", () => ({
  bookmarks: {
    list: vi.fn().mockResolvedValue([]),
    create: vi.fn(),
    update: vi.fn(),
    remove: vi.fn(),
  },
}));

// The listen control plays through the live stream player. Everything else in
// that module stays real; only the player itself is replaced, so a test can
// see what it was asked to play and report stream states back.
vi.mock("../audio/streamPlayer", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../audio/streamPlayer")>()),
  createStreamPlayer: vi.fn(),
}));

import {
  fetchSpectrumDevices,
  openSpectrumStream,
  tuneSpectrumDevice,
} from "../api/spectrum";
import {
  createStreamPlayer,
  type StreamPlayerOptions,
} from "../audio/streamPlayer";
import { useShared } from "../store/shared";
import { Spectrum, parseTuneMHz } from "./Spectrum";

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

describe("Spectrum panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
  });

  it("renders an empty-state when no SDRs are available", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([]);
    render(<Spectrum />);
    await waitFor(() => {
      expect(screen.getByText("No SDRs available")).toBeInTheDocument();
    });
    // No stream should be opened when there's no device.
    expect(openSpectrumStream).not.toHaveBeenCalled();
  });

  it("opens a stream against the first device returned by the daemon", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "rtl-1",
        driver: "rtlsdr",
        product: "NESDR",
        role: "control",
        center_hz: 851_012_500,
        sample_rate_hz: 2_048_000,
      },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });

    render(<Spectrum />);

    await waitFor(() => {
      expect(openSpectrumStream).toHaveBeenCalledTimes(1);
    });
    const callArgs = vi.mocked(openSpectrumStream).mock.calls[0]?.[1];
    expect(callArgs?.serial).toBe("rtl-1");
  });

  it("says what an ESP-SDR board's spectrum is: on chip, or snapshots of bursts", async () => {
    const board = {
      serial: "espsdr:ttyACM0",
      driver: "espsdr",
      role: "dedicated",
      center_hz: 2_440_000_000,
      sample_rate_hz: 16_000_000,
      burst_samples: 8192,
    };
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([{ ...board, on_chip_fft_sizes: [256, 2048] }]);
    const { unmount } = render(<Spectrum />);
    const note = await screen.findByTestId("burst-device-note");
    expect(note.textContent).toMatch(/computes the spectrum itself/);
    expect(note.textContent).toMatch(/Listening needs a continuous stream/);
    unmount();

    vi.mocked(fetchSpectrumDevices).mockResolvedValue([board]);
    render(<Spectrum />);
    expect((await screen.findByTestId("burst-device-note")).textContent).toMatch(/bursts of 8192 samples/);
  });

  it("shows no board note for a continuous SDR", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      { serial: "rtl-1", driver: "rtlsdr", role: "control", center_hz: 851_012_500, sample_rate_hz: 2_048_000 },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    render(<Spectrum />);
    await waitFor(() => expect(openSpectrumStream).toHaveBeenCalled());
    expect(screen.queryByTestId("burst-device-note")).toBeNull();
  });

  it("surfaces an error message when device discovery fails", async () => {
    vi.mocked(fetchSpectrumDevices).mockRejectedValue(new Error("kaboom"));
    render(<Spectrum />);
    await waitFor(() => {
      expect(screen.getByText(/kaboom/)).toBeInTheDocument();
    });
  });

  it("shows live status pill when the WebSocket reports open", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "rtl-1",
        driver: "rtlsdr",
        role: "control",
        center_hz: 100,
        sample_rate_hz: 2_048_000,
      },
    ]);
    vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
      opts.onStatus?.("open");
      return { close: vi.fn() };
    });

    render(<Spectrum />);
    await waitFor(() => {
      expect(screen.getByText("live")).toBeInTheDocument();
    });
  });

  it("streams an SDR group as one panorama: seams marked, member named, never tuned", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "group:south",
        driver: "group",
        role: "group",
        center_hz: 854_000_000,
        sample_rate_hz: 6_000_000,
        group: true,
        members: ["rtl-a", "rtl-b", "rtl-c"],
        seams_hz: [853_000_000, 855_000_000],
      },
    ]);
    vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
      opts.onFrame?.({
        ts_ns: 0,
        center_hz: 854_000_000,
        sample_rate_hz: 6_000_000,
        bins: [-80, -70, -60, -50, -40, -30, -20, -10],
      });
      return { close: vi.fn() };
    });

    render(<Spectrum />);

    // The panel asks the daemon for groups.
    await waitFor(() =>
      expect(vi.mocked(fetchSpectrumDevices).mock.calls[0]?.[1]).toEqual({ groups: true }),
    );
    expect(await screen.findByText(/group:south · 3 SDRs stitched/)).toBeInTheDocument();
    await waitFor(() => expect(screen.getAllByTestId("group-seam")).toHaveLength(2));
    expect(screen.getByLabelText(/tune the sdr to a centre frequency/i)).toBeDisabled();

    const canvas = await screen.findByLabelText(/spectrum waterfall — hover/i);
    canvas.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 320 }) as DOMRect;
    // xRatio 0.9 → 856.4 MHz, past the second seam: the third member.
    await waitFor(() => {
      fireEvent.mouseMove(canvas, { clientX: 90, clientY: 10 });
      expect(screen.getByText(/· rtl-c$/)).toBeInTheDocument();
    });
    fireEvent.click(canvas, { clientX: 90, clientY: 10 });
    expect(tuneSpectrumDevice).not.toHaveBeenCalled();
  });

  it("shows the frequency and signal level under the cursor on hover", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "rtl-1",
        driver: "rtlsdr",
        role: "control",
        center_hz: 153_000_000,
        sample_rate_hz: 2_048_000,
      },
    ]);
    // Push one frame so the panel has a center/sample-rate to map against
    // and a waterfall row to read the bin power from.
    vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
      opts.onFrame?.({
        ts_ns: 0,
        center_hz: 153_000_000,
        sample_rate_hz: 2_048_000,
        bins: [-80, -70, -60, -50, -40, -30, -20, -10],
      });
      return { close: vi.fn() };
    });

    render(<Spectrum />);

    const canvas = await screen.findByLabelText(/spectrum waterfall — hover/i);
    // Map cursor → frequency: at the canvas midpoint (xRatio 0.5) the
    // frequency equals the center, and the matching bin (index 4) is -40.
    canvas.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 320 }) as DOMRect;
    // Hover inside the retry: the frame is delivered by an effect after the
    // device list resolves, and on a slow CI runner a single early hover
    // lands before the panel has a frame to read, so the readout never
    // appears (PR #1308's web-test failure).
    await waitFor(() => {
      fireEvent.mouseMove(canvas, { clientX: 50, clientY: 10 });
      expect(screen.getByText(/153\.0000 MHz · -40\.0 dBFS/)).toBeInTheDocument();
    });

    // Leaving the canvas clears the readout.
    fireEvent.mouseLeave(canvas);
    await waitFor(() => {
      expect(screen.queryByText(/153\.0000 MHz · -40\.0 dBFS/)).toBeNull();
    });
  });

  it("renders the spectrum analyzer line plot and reads out on hover", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "rtl-1",
        driver: "rtlsdr",
        role: "control",
        center_hz: 153_000_000,
        sample_rate_hz: 2_048_000,
      },
    ]);
    vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
      opts.onFrame?.({
        ts_ns: 0,
        center_hz: 153_000_000,
        sample_rate_hz: 2_048_000,
        bins: [-80, -70, -60, -50, -40, -30, -20, -10],
      });
      return { close: vi.fn() };
    });

    render(<Spectrum />);

    // The analyzer canvas sits above the waterfall and shares the same
    // X→frequency mapping, so hovering it produces the same readout.
    const analyzer = await screen.findByLabelText(/spectrum analyzer/i);
    analyzer.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 160 }) as DOMRect;
    // Hover inside the retry, as above: the frame may arrive after the canvas.
    await waitFor(() => {
      fireEvent.mouseMove(analyzer, { clientX: 50, clientY: 10 });
      expect(screen.getByText(/153\.0000 MHz · -40\.0 dBFS/)).toBeInTheDocument();
    });
  });

  it("fetches and shows bookmark marker count", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "rtl-1",
        driver: "rtlsdr",
        role: "control",
        center_hz: 851_012_500,
        sample_rate_hz: 2_048_000,
      },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    const { bookmarks } = await import("../api/bookmarks");
    vi.mocked(bookmarks.list).mockResolvedValue([
      {
        id: 1,
        name: "marker-1",
        freq_hz: 851_500_000,
        mode: "FM",
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      },
      {
        id: 2,
        name: "marker-2",
        freq_hz: 851_800_000,
        mode: "FM",
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      },
    ]);

    render(<Spectrum />);
    await waitFor(() => {
      expect(bookmarks.list).toHaveBeenCalled();
    });
    await waitFor(() => {
      expect(screen.getByText(/2 visible/)).toBeInTheDocument();
    });
  });

  it("tunes the selected SDR to a typed frequency", async () => {
    // An SDR no decoder has tuned sits at 0 Hz, where click-to-tune cannot
    // reach a real band — the typed entry is the way out.
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      { serial: "00000001", driver: "rtlsdr", role: "control", center_hz: 0, sample_rate_hz: 2_400_000 },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    render(<Spectrum />);
    await waitFor(() => expect(openSpectrumStream).toHaveBeenCalled());

    const input = screen.getByLabelText(/tune the sdr to a centre frequency/i);
    fireEvent.change(input, { target: { value: "162,550" } });
    fireEvent.click(screen.getByRole("button", { name: "Tune" }));
    await waitFor(() => {
      expect(tuneSpectrumDevice).toHaveBeenCalledWith(expect.anything(), "00000001", 162_550_000);
    });

    fireEvent.change(input, { target: { value: "16x2" } });
    fireEvent.click(screen.getByRole("button", { name: "Tune" }));
    await waitFor(() => {
      expect(screen.getByText(/is not a frequency/)).toBeInTheDocument();
    });
    expect(tuneSpectrumDevice).toHaveBeenCalledTimes(1);
  });

  it("explains an open stream that delivers no frames on a voice SDR", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      vi.mocked(fetchSpectrumDevices).mockResolvedValue([
        { serial: "00000002", driver: "rtlsdr", role: "voice", center_hz: 0, sample_rate_hz: 2_400_000 },
      ]);
      vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
        opts.onStatus?.("open");
        return { close: vi.fn() };
      });
      render(<Spectrum />);
      await waitFor(() => expect(screen.getByText("live")).toBeInTheDocument());
      expect(screen.queryByRole("status")).toBeNull();
      // "live" renders as soon as the stream reports open, but the effect
      // that arms the stall timer for that render can still be pending — on
      // a loaded runner the advance below used to run first, and the timer,
      // armed after it, never fired within waitFor's budget. Flush pending
      // effects, then advance inside act.
      await act(async () => {});
      act(() => {
        vi.advanceTimersByTime(5_000);
      });
      await waitFor(() => {
        expect(screen.getByRole("status")).toHaveTextContent(/only streams while it is following a call/);
      });
    } finally {
      vi.useRealTimers();
    }
  });
});

// A stand-in for the stream player: it records what it was asked to do, and
// a test drives the stream's state through the callbacks it was given.
interface FakePlayer {
  opts: StreamPlayerOptions;
  start: Mock<() => void>;
  reconnect: Mock<(url: string) => void>;
  stop: Mock<() => void>;
  setVolume: Mock<(v: number) => void>;
  setMuted: Mock<(muted: boolean) => void>;
}

describe("Spectrum panel: listen", () => {
  // An SDR at 446 MHz and 2.4 MS/s shows 444.8 to 447.2 MHz, of which
  // 444.872 to 447.128 MHz can be listened to.
  const CENTER = 446_000_000;
  const RATE = 2_400_000;
  const players: FakePlayer[] = [];

  const device = (serial: string) => ({
    serial,
    driver: "rtlsdr",
    role: "control",
    center_hz: CENTER,
    sample_rate_hz: RATE,
  });

  // Mounts the panel on the given SDRs, each delivering one frame at CENTER.
  async function mountTuned(devices = [device("rtl-1")]) {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue(devices);
    vi.mocked(openSpectrumStream).mockImplementation((_cfg, opts) => {
      opts.onFrame?.({
        ts_ns: 0,
        center_hz: CENTER,
        sample_rate_hz: RATE,
        bins: [-80, -70, -60, -50, -40, -30, -20, -10],
      });
      return { close: vi.fn() };
    });
    const view = render(<Spectrum />);
    await waitFor(() => expect(openSpectrumStream).toHaveBeenCalled());
    return view;
  }

  const listenField = () =>
    screen.getByLabelText("Frequency to listen to, in MHz") as HTMLInputElement;
  const listenButton = () => screen.getByRole("button", { name: "Listen" });
  const listenButtonOrNull = () =>
    screen.queryByRole("button", { name: "Listen" });
  const typeListen = (text: string) =>
    fireEvent.change(listenField(), { target: { value: text } });
  const listenURL = (query: string) =>
    `http://localhost:8080/api/v1/spectrum/listen?${query}`;

  // Types a frequency and presses Listen once the panel accepts it.
  async function startListening(text: string) {
    typeListen(text);
    await waitFor(() => expect(listenButton()).toBeEnabled());
    fireEvent.click(listenButton());
  }

  beforeEach(() => {
    vi.clearAllMocks();
    resetStore();
    players.length = 0;
    vi.mocked(createStreamPlayer).mockImplementation((opts) => {
      const p: FakePlayer = {
        opts,
        start: vi.fn<() => void>(),
        reconnect: vi.fn<(url: string) => void>(),
        stop: vi.fn<() => void>(),
        setVolume: vi.fn<(v: number) => void>(),
        setMuted: vi.fn<(muted: boolean) => void>(),
      };
      players.push(p);
      return p;
    });
  });

  it("plays the typed frequency through the stream player, and Stop ends it", async () => {
    await mountTuned();
    await startListening("446.0063");

    expect(createStreamPlayer).toHaveBeenCalledTimes(1);
    expect(players[0].opts.url).toBe(
      listenURL("device=rtl-1&freq_hz=446006300&mode=nfm"),
    );
    expect(players[0].opts.token).toBeNull();
    expect(players[0].start).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("listen-status")).toHaveTextContent(
      "Connecting to 446.0063 MHz NFM…",
    );
    // Listening never retunes the SDR.
    expect(tuneSpectrumDevice).not.toHaveBeenCalled();

    act(() => players[0].opts.onStateChange("playing"));
    expect(screen.getByTestId("listen-status")).toHaveTextContent(
      "Playing 446.0063 MHz NFM",
    );

    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    expect(players[0].stop).toHaveBeenCalledTimes(1);
    expect(listenButton()).toBeEnabled();
    expect(screen.getByTestId("listen-status")).toBeEmptyDOMElement();
  });

  // A browser applies a click's default action after the click's handlers
  // have run and React has re-rendered, to the element as it is by then. If
  // React turns the Stop button into the Listen button in place, the click
  // that stopped the listen lands on a submit button: the form is submitted
  // and the listen starts again (seen in Chromium: Stop did nothing). jsdom
  // cannot show the restart itself, because act() holds the re-render back
  // until the click is over, so this pins the cause: the button that took
  // the click is removed, and never becomes the form's submit button.
  it("Stop does not turn into the form's submit button under the click", async () => {
    await mountTuned();
    await startListening("446.0063");
    act(() => players[0].opts.onStateChange("playing"));

    const listen = listenButtonOrNull();
    expect(listen).toBeNull();
    const stop = screen.getByRole("button", { name: "Stop" }) as HTMLButtonElement;
    expect(stop.type).toBe("button");
    fireEvent.click(stop);

    expect(stop.type).toBe("button");
    expect(stop.isConnected).toBe(false);
    expect(listenButton()).not.toBe(stop);
    // What the browser does next with the element the click landed on.
    if (stop.isConnected && stop.type === "submit" && stop.form) {
      fireEvent.submit(stop.form);
    }
    expect(createStreamPlayer).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("listen-status")).toBeEmptyDOMElement();

    // And the other way round: the Listen button that started a listen is
    // not the Stop button that follows it.
    const again = listenButton() as HTMLButtonElement;
    fireEvent.click(again);
    expect(createStreamPlayer).toHaveBeenCalledTimes(2);
    expect(again.isConnected).toBe(false);
    expect(again.type).toBe("submit");
  });

  it("sends the server's token and the chosen volume to the player", async () => {
    useShared.setState({ token: "s3cret" });
    await mountTuned();
    fireEvent.change(screen.getByLabelText("Listen volume"), {
      target: { value: "0.5" },
    });
    await startListening("446.0063");
    expect(players[0].opts.token).toBe("s3cret");
    expect(players[0].setVolume).toHaveBeenLastCalledWith(0.5);

    fireEvent.change(screen.getByLabelText("Listen volume"), {
      target: { value: "2" },
    });
    expect(players[0].setVolume).toHaveBeenLastCalledWith(2);
  });

  it("rejects text that is not a frequency, visibly, and offers nothing to play", async () => {
    await mountTuned();
    for (const bad of ["44x6", "446.0.1", "-446", "1e3", "446 MHz"]) {
      typeListen(bad);
      expect(screen.getByTestId("listen-problem")).toHaveTextContent(
        `"${bad}" is not a frequency`,
      );
      expect(listenButton()).toBeDisabled();
      expect(listenField()).toHaveAttribute("aria-invalid", "true");
    }
    // A decimal comma is a frequency, as it is in the tune field.
    typeListen("446,0063");
    await waitFor(() => expect(listenButton()).toBeEnabled());
    expect(screen.queryByTestId("listen-problem")).toBeNull();
    fireEvent.click(listenButton());
    expect(players[0].opts.url).toBe(
      listenURL("device=rtl-1&freq_hz=446006300&mode=nfm"),
    );
  });

  it("says a frequency is outside the SDR's span and does not offer to listen", async () => {
    await mountTuned();
    // Wait for the frame: until then the panel has only the device list.
    typeListen("446.0000");
    await waitFor(() => expect(listenButton()).toBeEnabled());

    for (const outside of ["448.5", "444.8", "447.2", "88.5"]) {
      typeListen(outside);
      const problem = screen.getByTestId("listen-problem");
      expect(problem).toHaveTextContent(
        "outside this SDR's span (444.8720 to 447.1280 MHz)",
      );
      expect(problem).toHaveTextContent("does not retune");
      expect(listenButton()).toBeDisabled();
    }
    // Both ends of the span itself can be listened to.
    for (const inside of ["444.872", "447.128"]) {
      typeListen(inside);
      expect(screen.queryByTestId("listen-problem")).toBeNull();
      expect(listenButton()).toBeEnabled();
    }
    expect(createStreamPlayer).not.toHaveBeenCalled();
  });

  it("does not offer to listen on an SDR that is not tuned", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      { serial: "rtl-1", driver: "rtlsdr", role: "control", center_hz: 0, sample_rate_hz: RATE },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    render(<Spectrum />);
    await waitFor(() => expect(openSpectrumStream).toHaveBeenCalled());

    typeListen("446.0063");
    expect(screen.getByTestId("listen-problem")).toHaveTextContent("not tuned yet");
    expect(listenButton()).toBeDisabled();
  });

  it("does not offer to listen on a group of SDRs", async () => {
    vi.mocked(fetchSpectrumDevices).mockResolvedValue([
      {
        serial: "group:south",
        driver: "group",
        role: "group",
        center_hz: CENTER,
        sample_rate_hz: 6_000_000,
        group: true,
        members: ["rtl-a", "rtl-b", "rtl-c"],
        seams_hz: [445_000_000, 447_000_000],
      },
    ]);
    vi.mocked(openSpectrumStream).mockReturnValue({ close: vi.fn() });
    render(<Spectrum />);
    await screen.findByText(/group:south · 3 SDRs stitched/);

    typeListen("446.0063");
    await waitFor(() =>
      expect(screen.getByTestId("listen-problem")).toHaveTextContent(
        "select a member of the group",
      ),
    );
    expect(listenButton()).toBeDisabled();
    expect(screen.getByRole("button", { name: "Pick on spectrum" })).toBeDisabled();
  });

  it("moves a listen in progress when the mode changes, and when typing rests", async () => {
    await mountTuned();
    await startListening("446.0063");

    // A mode is one choice: it applies at once.
    fireEvent.change(screen.getByLabelText("Demodulation mode"), {
      target: { value: "am" },
    });
    expect(players[0].reconnect).toHaveBeenCalledTimes(1);
    expect(players[0].reconnect).toHaveBeenLastCalledWith(
      listenURL("device=rtl-1&freq_hz=446006300&mode=am"),
    );
    expect(screen.getByTestId("listen-status")).toHaveTextContent("446.0063 MHz AM");

    // A typed frequency waits for the typing to rest: nothing has moved
    // when the change returns, and the stream follows afterwards.
    typeListen("446.1");
    expect(players[0].reconnect).toHaveBeenCalledTimes(1);
    await waitFor(
      () =>
        expect(players[0].reconnect).toHaveBeenLastCalledWith(
          listenURL("device=rtl-1&freq_hz=446100000&mode=am"),
        ),
      { timeout: 10_000 },
    );
    expect(players[0].reconnect).toHaveBeenCalledTimes(2);

    // Text that names nothing playable leaves the stream where it is.
    typeListen("446.1x");
    typeListen("450");
    expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument();
    expect(players[0].reconnect).toHaveBeenCalledTimes(2);
    expect(players[0].stop).not.toHaveBeenCalled();
    // One player for the whole listen: its audio context is reused.
    expect(createStreamPlayer).toHaveBeenCalledTimes(1);
  });

  it("asks for broadcast FM with the chosen de-emphasis", async () => {
    await mountTuned();
    expect(screen.queryByLabelText("Broadcast FM de-emphasis")).toBeNull();
    fireEvent.change(screen.getByLabelText("Demodulation mode"), {
      target: { value: "wfm" },
    });
    fireEvent.change(screen.getByLabelText("Broadcast FM de-emphasis"), {
      target: { value: "75" },
    });
    await startListening("446.5");
    expect(players[0].opts.url).toBe(
      listenURL("device=rtl-1&freq_hz=446500000&mode=wfm&deemph_us=75"),
    );
  });

  it("picks the listen frequency on the spectrum without retuning; a plain click still tunes", async () => {
    await mountTuned();
    const canvas = await screen.findByLabelText(/spectrum waterfall — hover/i);
    canvas.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 320 }) as DOMRect;

    // A plain click retunes, as it always has. Retried because the frame
    // that maps the click to a frequency can land after the canvas does.
    await waitFor(() => {
      fireEvent.click(canvas, { clientX: 75, clientY: 10 });
      expect(tuneSpectrumDevice).toHaveBeenCalledWith(
        expect.anything(),
        "rtl-1",
        446_600_000,
      );
    });
    const tunes = vi.mocked(tuneSpectrumDevice).mock.calls.length;
    expect(listenField().value).toBe("");

    // Shift+click names the frequency to listen to.
    fireEvent.click(canvas, { clientX: 25, clientY: 10, shiftKey: true });
    expect(listenField().value).toBe("445.4000");
    expect(tuneSpectrumDevice).toHaveBeenCalledTimes(tunes);

    // So does a plain click while pick mode is on, on either view.
    const pick = screen.getByRole("button", { name: "Pick on spectrum" });
    expect(pick).toHaveAttribute("aria-pressed", "false");
    fireEvent.click(pick);
    expect(pick).toHaveAttribute("aria-pressed", "true");
    fireEvent.click(canvas, { clientX: 50, clientY: 10 });
    expect(listenField().value).toBe("446.0000");
    const analyzer = screen.getByLabelText(/spectrum analyzer/i);
    analyzer.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 160 }) as DOMRect;
    fireEvent.click(analyzer, { clientX: 60, clientY: 10 });
    expect(listenField().value).toBe("446.2400");
    expect(tuneSpectrumDevice).toHaveBeenCalledTimes(tunes);

    // With pick mode off again a click retunes.
    fireEvent.click(pick);
    fireEvent.click(canvas, { clientX: 50, clientY: 10 });
    await waitFor(() =>
      expect(tuneSpectrumDevice).toHaveBeenCalledTimes(tunes + 1),
    );
    expect(listenField().value).toBe("446.2400");
  });

  it("a pick moves a listen in progress at once", async () => {
    await mountTuned();
    const canvas = await screen.findByLabelText(/spectrum waterfall — hover/i);
    canvas.getBoundingClientRect = () =>
      ({ left: 0, top: 0, width: 100, height: 320 }) as DOMRect;
    await startListening("446.0063");

    fireEvent.click(canvas, { clientX: 25, clientY: 10, shiftKey: true });
    expect(players[0].reconnect).toHaveBeenCalledTimes(1);
    expect(players[0].reconnect).toHaveBeenLastCalledWith(
      listenURL("device=rtl-1&freq_hz=445400000&mode=nfm"),
    );
    expect(tuneSpectrumDevice).not.toHaveBeenCalled();
  });

  it("marks the listen frequency and the mode's passband on the spectrum", async () => {
    await mountTuned();
    expect(screen.queryByTestId("listen-marker")).toBeNull();

    // 446.6 MHz is three quarters of the way across 444.8 to 447.2 MHz.
    typeListen("446.6");
    const marker = await screen.findByTestId("listen-marker");
    expect(marker.style.left).toBe("75%");
    // NFM passes 8 kHz either side: 16 kHz of a 2.4 MHz view.
    let band = screen.getByTestId("listen-band");
    expect(parseFloat(band.style.left)).toBeCloseTo(75 - (8_000 / RATE) * 100, 3);
    expect(parseFloat(band.style.width)).toBeCloseTo((16_000 / RATE) * 100, 3);

    // Broadcast FM is 200 kHz wide.
    fireEvent.change(screen.getByLabelText("Demodulation mode"), {
      target: { value: "wfm" },
    });
    band = screen.getByTestId("listen-band");
    expect(parseFloat(band.style.width)).toBeCloseTo((200_000 / RATE) * 100, 3);

    // The upper sideband sits above the frequency, the lower below it.
    fireEvent.change(screen.getByLabelText("Demodulation mode"), {
      target: { value: "usb" },
    });
    band = screen.getByTestId("listen-band");
    expect(parseFloat(band.style.left)).toBeGreaterThan(75);
    fireEvent.change(screen.getByLabelText("Demodulation mode"), {
      target: { value: "lsb" },
    });
    band = screen.getByTestId("listen-band");
    expect(parseFloat(band.style.left) + parseFloat(band.style.width)).toBeLessThan(75);

    // A frequency off the view has nothing to mark.
    typeListen("440");
    expect(screen.queryByTestId("listen-marker")).toBeNull();
    expect(screen.queryByTestId("listen-band")).toBeNull();
  });

  it("goes back to Listen with the daemon's reason when the stream is refused", async () => {
    await mountTuned();
    await startListening("446.0063");

    act(() => {
      players[0].opts.onError(
        "stream HTTP 429: 4 listen streams are already open, which is the limit; stop one first",
      );
      players[0].opts.onStateChange("error");
    });
    expect(screen.getByTestId("listen-problem")).toHaveTextContent(
      "Listen: stream HTTP 429: 4 listen streams are already open, which is the limit; stop one first",
    );
    expect(listenButton()).toBeEnabled();
    expect(players[0].stop).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("listen-status")).toBeEmptyDOMElement();

    // Trying again clears the old reason and starts a fresh player.
    fireEvent.click(listenButton());
    expect(screen.queryByTestId("listen-problem")).toBeNull();
    expect(createStreamPlayer).toHaveBeenCalledTimes(2);
    expect(players[1].start).toHaveBeenCalledTimes(1);
  });

  it("says so when the stream ends on its own, and when no audio arrives", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      await mountTuned();
      await startListening("446.0063");
      expect(screen.getByTestId("listen-status")).toHaveTextContent("Connecting to");

      // Flush the effect that arms the no-audio timer, then let it run.
      await act(async () => {});
      act(() => {
        vi.advanceTimersByTime(5_000);
      });
      await waitFor(() =>
        expect(screen.getByTestId("listen-status")).toHaveTextContent(
          "No audio yet",
        ),
      );

      act(() => players[0].opts.onStateChange("playing"));
      expect(screen.getByTestId("listen-status")).toHaveTextContent("Playing");
      act(() => players[0].opts.onStateChange("stopped"));
      expect(screen.getByTestId("listen-status")).toHaveTextContent(
        "The stream ended. Reconnecting…",
      );
      // The player reconnects by itself; the control still offers Stop.
      expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("stops listening when another SDR is selected, and when the panel goes away", async () => {
    const view = await mountTuned([device("rtl-1"), device("rtl-2")]);
    await startListening("446.0063");
    expect(players[0].stop).not.toHaveBeenCalled();

    fireEvent.change(screen.getByDisplayValue("rtl-1 · control"), {
      target: { value: "rtl-2" },
    });
    await waitFor(() => expect(players[0].stop).toHaveBeenCalledTimes(1));
    expect(listenButton()).toBeInTheDocument();

    // The frequency stays in the field; listening on the other SDR is a
    // new stream that names it.
    await waitFor(() => expect(listenButton()).toBeEnabled());
    fireEvent.click(listenButton());
    expect(players[1].opts.url).toBe(
      listenURL("device=rtl-2&freq_hz=446006300&mode=nfm"),
    );

    view.unmount();
    expect(players[1].stop).toHaveBeenCalledTimes(1);
    expect(players[0].stop).toHaveBeenCalledTimes(1);
  });
});

describe("parseTuneMHz", () => {
  it("parses MHz with a decimal point or comma", () => {
    expect(parseTuneMHz("162.55")).toBe(162_550_000);
    expect(parseTuneMHz(" 442,3875 ")).toBe(442_387_500);
    expect(parseTuneMHz("851")).toBe(851_000_000);
  });
  it("passes frequencies above 4294.967295 MHz (an ESP32-C5 at 5 GHz)", () => {
    expect(parseTuneMHz("5805.25")).toBe(5_805_250_000);
  });
  it("rejects anything that is not a positive frequency", () => {
    for (const bad of ["", "abc", "-5", "0", "1e3", "16x2", "2000000"]) {
      expect(parseTuneMHz(bad)).toBeNull();
    }
  });
});
