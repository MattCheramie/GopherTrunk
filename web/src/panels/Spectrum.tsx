import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { PageHeader } from "../components/ui/PageHeader";
import {
  LISTEN_MODES,
  listenSpan,
  listenStreamURL,
  type ListenMode,
} from "../api/listen";
import {
  createStreamPlayer,
  type PlayerState,
  type StreamPlayer,
} from "../audio/streamPlayer";
import { MAX_VOLUME } from "../audio/volume";
import {
  fetchSpectrumDevices,
  groupMemberAt,
  openSpectrumStream,
  tuneSpectrumDevice,
  type SpectrumDevice,
  type SpectrumFrame,
} from "../api/spectrum";
import {
  bookmarks as bookmarksAPI,
  type Bookmark,
} from "../api/bookmarks";
import { selectClientConfig, useShared } from "../store/shared";

// Spectrum waterfall panel. Operator picks an SDR from the daemon's
// broker pool; we open a WebSocket to /api/v1/spectrum/stream and
// render a scrolling waterfall on a canvas. Frames arrive at the
// negotiated FPS (10 by default); each frame becomes one row of the
// waterfall.
//
// dBFS values are colour-mapped on a fixed [-100, 0] dB range and a
// blue→cyan→yellow→red palette. Range and palette are deliberately
// hard-coded for v1 — operator preference toggles can come later.
const FFT_BINS = 2048;
const FPS = 15;
const HISTORY_ROWS = 256;
const DB_FLOOR = -100;
const DB_CEIL = 0;
// Internal pixel height of the spectrum-analyzer line plot drawn above
// the waterfall. Shares the waterfall's full-width layout and FFT-shifted
// bin→x mapping so a peak in the analyzer lines up vertically with its
// streak in the waterfall below.
const ANALYZER_H = 160;
// How long an open stream may go without a frame before the panel says so.
const STALL_MS = 4_000;
// How long the listen frequency field has to rest before a listen in
// progress moves to what was typed: "446.0063" is eight keystrokes, and each
// one is a frequency of its own.
const LISTEN_TYPING_MS = 300;

// Mirrors SocketStatus from api/reconnectingSocket. "gone" is terminal: the
// stream stopped retrying because the device is not coming back.
type ConnState = "connecting" | "open" | "closed" | "gone";

export function Spectrum() {
  const cfg = useShared(selectClientConfig);
  const [devices, setDevices] = useState<SpectrumDevice[]>([]);
  // Bumped when an open stream gives up on the selected serial, forcing a
  // device re-enumeration. Without it the selection was set once and never
  // reconciled, so after a daemon restart with different hardware the panel
  // kept asking for a device that no longer existed.
  const [deviceEpoch, setDeviceEpoch] = useState(0);
  const [selected, setSelected] = useState<string | null>(null);
  const [latest, setLatest] = useState<SpectrumFrame | null>(null);
  const [conn, setConn] = useState<ConnState>("closed");
  const [error, setError] = useState<string | null>(null);
  const [bookmarkList, setBookmarkList] = useState<Bookmark[]>([]);

  const [hover, setHover] = useState<{ hz: number; db: number } | null>(null);
  // Free-form tune entry (MHz). Click-to-tune only reaches frequencies
  // inside the current span, so an SDR no decoder has tuned yet (centre
  // 0 Hz) needs a typed frequency to get anywhere.
  const [tuneText, setTuneText] = useState("");
  // True once the stream has been open for a while without a single frame.
  const [stalled, setStalled] = useState(false);

  // Listen: the daemon demodulates one frequency inside the span the SDR is
  // already receiving and this panel plays it. Nothing is retuned.
  const [listenMode, setListenMode] = useState<ListenMode>("nfm");
  const [deemphUs, setDeemphUs] = useState<50 | 75>(50);
  // The frequency to listen to, as typed (MHz).
  const [listenText, setListenText] = useState("");
  // While on, a click on the spectrum sets the listen frequency instead of
  // retuning the SDR.
  const [pickListen, setPickListen] = useState(false);
  // listening is "the operator wants audio"; listenState is what the player
  // reports about the stream.
  const [listening, setListening] = useState(false);
  const [listenState, setListenState] = useState<PlayerState>("idle");
  const [listenError, setListenError] = useState<string | null>(null);
  const [listenVolume, setListenVolume] = useState(1);
  // What the open stream is demodulating ("446.0063 MHz NFM"). It can differ
  // from the field while a frequency is being typed.
  const [listenPlaying, setListenPlaying] = useState("");
  // True once a listen has been connecting for a while with no audio.
  const [listenStalled, setListenStalled] = useState(false);

  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const analyzerRef = useRef<HTMLCanvasElement | null>(null);
  const rowsRef = useRef<Float32Array[]>([]);
  const latestRef = useRef<SpectrumFrame | null>(null);
  const bookmarksRef = useRef<Bookmark[]>([]);
  const listenPlayerRef = useRef<StreamPlayer | null>(null);
  // The URL the listen player is streaming.
  const listenURLRef = useRef<string | null>(null);
  // Whether the listen frequency last changed at the keyboard (debounced)
  // or by a pick on the spectrum (applied at once).
  const listenTypedRef = useRef(false);

  // Discover SDRs.
  useEffect(() => {
    let cancel = false;
    (async () => {
      try {
        const list = await fetchSpectrumDevices(cfg, { groups: true });
        if (cancel) return;
        setDevices(list);
        setError(null);
        // Re-pick when nothing is selected yet, or when the selection is no
        // longer one of the daemon's devices.
        const stale =
          selected != null && !list.some((d) => d.serial === selected);
        if (list.length > 0 && (selected == null || stale)) {
          setSelected(list[0].serial);
        }
      } catch (e) {
        if (cancel) return;
        setError(e instanceof Error ? e.message : String(e));
      }
    })();
    return () => {
      cancel = true;
    };
    // Re-fetch whenever the connection identity changes, and when an open
    // stream gives up on the selected serial.
  }, [cfg, selected, deviceEpoch]);

  // Fetch bookmarks for the click-to-tune + marker overlay. Refresh
  // on a long interval; SSE refresh is a follow-up.
  useEffect(() => {
    let cancel = false;
    const refresh = async () => {
      try {
        const list = await bookmarksAPI.list(cfg);
        if (cancel) return;
        bookmarksRef.current = list;
        setBookmarkList(list);
        // Re-render so the marker overlay updates against the latest
        // canvas state, even if no new frame has landed yet.
        if (latestRef.current) {
          renderWaterfall(
            canvasRef.current,
            rowsRef.current,
            latestRef.current,
            list,
          );
        }
      } catch {
        // bookmarks are best-effort here; silent failure keeps the
        // primary spectrum view alive when the daemon was started
        // without storage.
      }
    };
    refresh();
    const t = window.setInterval(refresh, 30_000);
    return () => {
      cancel = true;
      window.clearInterval(t);
    };
  }, [cfg]);

  // Open the WS stream for the selected SDR.
  useEffect(() => {
    if (!selected) return;
    // Clear history on device change so we don't render bins from a
    // different centre frequency on the same canvas row.
    rowsRef.current = [];
    latestRef.current = null;
    setLatest(null);
    // Blank the analyzer trace immediately; it otherwise keeps the last
    // device's curve painted until the first new frame lands.
    renderAnalyzer(analyzerRef.current, null);

    const stream = openSpectrumStream(cfg, {
      serial: selected,
      bins: FFT_BINS,
      fps: FPS,
      onFrame: (f) => {
        setLatest(f);
        latestRef.current = f;
        const row = new Float32Array(f.bins);
        rowsRef.current = [row, ...rowsRef.current.slice(0, HISTORY_ROWS - 1)];
        renderAnalyzer(analyzerRef.current, f);
        renderWaterfall(
          canvasRef.current,
          rowsRef.current,
          f,
          bookmarksRef.current,
        );
      },
      onStatus: setConn,
      onGone: () => setDeviceEpoch((n) => n + 1),
    });
    return () => stream.close();
  }, [cfg, selected]);

  // Flag a connected stream that delivers nothing, so the panel explains
  // the empty canvas instead of looking broken.
  useEffect(() => {
    setStalled(false);
    if (conn !== "open" || latest) return;
    const t = window.setTimeout(() => setStalled(true), STALL_MS);
    return () => window.clearTimeout(t);
  }, [conn, latest, selected]);

  const selectedDevice = devices.find((d) => d.serial === selected);
  // An sdr.groups panorama: its members hold their planned centres, so
  // nothing on this view retunes them.
  const isGroup = selectedDevice?.group === true;

  // Where the SDR is tuned: the newest frame says so, the device list until
  // one arrives.
  const viewCenterHz = latest?.center_hz ?? selectedDevice?.center_hz ?? 0;
  const viewRateHz = latest?.sample_rate_hz ?? selectedDevice?.sample_rate_hz ?? 0;
  const span = listenSpan(viewCenterHz, viewRateHz);
  const listenHz = parseTuneMHz(listenText);
  const listenModeInfo =
    LISTEN_MODES.find((m) => m.mode === listenMode) ?? LISTEN_MODES[0];

  // Why the frequency in the field cannot be listened to, or null. An empty
  // field is not a problem to report; there is just nothing to listen to.
  let listenProblem: string | null = null;
  if (selected && isGroup) {
    listenProblem =
      "Listening needs one SDR's stream: select a member of the group.";
  } else if (selected && listenText.trim() !== "") {
    if (listenHz == null) {
      listenProblem = `"${listenText}" is not a frequency. Enter MHz, e.g. 446.0063.`;
    } else if (span == null) {
      listenProblem =
        "This SDR is not tuned yet: tune it, then listen inside its span.";
    } else if (listenHz < span.lowHz || listenHz > span.highHz) {
      listenProblem = `${formatMHz(listenHz)} MHz is outside this SDR's span (${formatMHz(span.lowHz)} to ${formatMHz(span.highHz)} MHz). Listening does not retune the SDR.`;
    }
  }
  // The stream that would play what the controls say, or null when they
  // name nothing that can be listened to.
  const listenTargetURL =
    selected && listenHz != null && span != null && listenProblem == null
      ? listenStreamURL(cfg, {
          serial: selected,
          freqHz: listenHz,
          mode: listenMode,
          deemphUs,
        })
      : null;
  const listenTargetLabel =
    listenHz != null ? `${formatMHz(listenHz)} MHz ${listenModeInfo.label}` : "";

  const stopListening = useCallback(() => {
    const player = listenPlayerRef.current;
    listenPlayerRef.current = null;
    listenURLRef.current = null;
    player?.stop();
    setListening(false);
    setListenState("idle");
  }, []);

  // Runs inside the click (or Enter) that asked for audio: the player has to
  // resume its AudioContext within a user gesture.
  const startListening = () => {
    if (listenTargetURL == null) return;
    listenPlayerRef.current?.stop();
    setListenError(null);
    const player: StreamPlayer = createStreamPlayer({
      url: listenTargetURL,
      token: cfg.token,
      onError: (msg) => {
        if (listenPlayerRef.current === player) setListenError(msg);
      },
      onStateChange: (state) => {
        if (listenPlayerRef.current !== player) return;
        // A refused or failed stream is over: the player does not retry
        // it, so the control goes back to Listen with the reason on show.
        if (state === "error") stopListening();
        else setListenState(state);
      },
    });
    listenPlayerRef.current = player;
    listenURLRef.current = listenTargetURL;
    setListenPlaying(listenTargetLabel);
    setListening(true);
    setListenState("connecting");
    player.setVolume(listenVolume);
    player.start();
  };

  // A listen in progress follows the controls: a new mode or a frequency
  // picked on the spectrum at once, a typed frequency once the typing rests.
  // While the field holds nothing usable the stream stays where it was.
  useEffect(() => {
    if (!listening || listenTargetURL == null) return;
    if (listenTargetURL === listenURLRef.current) return;
    const apply = () => {
      listenURLRef.current = listenTargetURL;
      setListenError(null);
      setListenPlaying(listenTargetLabel);
      listenPlayerRef.current?.reconnect(listenTargetURL);
    };
    if (!listenTypedRef.current) {
      apply();
      return;
    }
    const t = window.setTimeout(apply, LISTEN_TYPING_MS);
    return () => window.clearTimeout(t);
  }, [listening, listenTargetURL, listenTargetLabel]);

  // A listen belongs to one SDR on one daemon: selecting another, or leaving
  // the panel, ends it.
  useEffect(() => stopListening, [cfg, selected, stopListening]);

  useEffect(() => {
    listenPlayerRef.current?.setVolume(listenVolume);
  }, [listenVolume]);

  // The WAV header arrives as soon as the daemon accepts the request, the
  // audio only once the SDR delivers IQ. Say so when it does not.
  useEffect(() => {
    setListenStalled(false);
    if (!listening || listenState !== "connecting") return;
    const t = window.setTimeout(() => setListenStalled(true), STALL_MS);
    return () => window.clearTimeout(t);
  }, [listening, listenState]);

  let listenStatus = "";
  if (listening) {
    if (listenState === "playing") listenStatus = `Playing ${listenPlaying}`;
    else if (listenState === "stopped")
      listenStatus = "The stream ended. Reconnecting…";
    else
      listenStatus = listenStalled
        ? "No audio yet. The daemon has audio only while this SDR delivers IQ: check its log if this stays silent."
        : `Connecting to ${listenPlaying}…`;
  }

  // Where the listen frequency and its mode's passband fall across the
  // view, in per cent of its width; null when there is nothing to mark.
  let listenMarker: { line: number; left: number; width: number } | null = null;
  if (listenHz != null && !isGroup && viewRateHz > 0) {
    const leftHz = viewCenterHz - viewRateHz / 2;
    const pct = (hz: number) => ((hz - leftHz) / viewRateHz) * 100;
    const line = pct(listenHz);
    if (line >= 0 && line <= 100) {
      const left = Math.max(0, pct(listenHz + listenModeInfo.lowHz));
      const right = Math.min(100, pct(listenHz + listenModeInfo.highHz));
      listenMarker = { line, left, width: Math.max(0, right - left) };
    }
  }

  const handleTuneSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selected || isGroup) return;
    const hz = parseTuneMHz(tuneText);
    if (hz == null) {
      setError(`"${tuneText}" is not a frequency — enter MHz, e.g. 162.550`);
      return;
    }
    try {
      await tuneSpectrumDevice(cfg, selected, hz);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };


  // Convert a click on the canvas into a centre frequency and post
  // it to the tune endpoint. Maps the click X position back through
  // the FFT-shifted bin layout: leftmost bin = (centerHz -
  // sampleRate/2), rightmost = (centerHz + sampleRate/2 -
  // sampleRate/N).
  const handleCanvasClick = async (e: React.MouseEvent<HTMLCanvasElement>) => {
    // currentTarget is whichever canvas was clicked — the analyzer line
    // plot or the waterfall. Both share the same full-width X→frequency
    // mapping, so click-to-tune works identically on either.
    const canvas = e.currentTarget;
    const frame = latestRef.current;
    if (!canvas || !frame || !selected || isGroup) return;
    const xRatio = cursorXRatio(canvas, e.clientX);
    if (xRatio < 0 || xRatio > 1) return;
    const targetHz = Math.round(xRatioToHz(frame, xRatio));
    if (targetHz <= 0) return;
    // In pick mode, or with Shift held, the click names the frequency to
    // listen to and the SDR stays where it is.
    if (pickListen || e.shiftKey) {
      listenTypedRef.current = false;
      setListenText(formatMHz(targetHz));
      return;
    }
    try {
      await tuneSpectrumDevice(cfg, selected, targetHz);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  };

  // Track the cursor over the waterfall and surface the frequency it
  // sits over plus the signal level of the underlying bin. Reuses the
  // same FFT-shifted X→frequency mapping as click-to-tune; the dBFS
  // value comes from the newest waterfall row (rowsRef.current[0])
  // using the same nearest-neighbor bin index renderWaterfall draws.
  const handleCanvasMove = (e: React.MouseEvent<HTMLCanvasElement>) => {
    const canvas = e.currentTarget;
    const frame = latestRef.current;
    if (!canvas || !frame) {
      setHover(null);
      return;
    }
    const xRatio = cursorXRatio(canvas, e.clientX);
    if (xRatio < 0 || xRatio > 1) {
      setHover(null);
      return;
    }
    const hz = xRatioToHz(frame, xRatio);
    const row = rowsRef.current[0];
    let db = NaN;
    if (row && row.length > 0) {
      const idx = Math.min(row.length - 1, Math.floor(xRatio * row.length));
      db = row[idx];
    }
    setHover({ hz, db });
  };

  const tuningLabel = useMemo(() => {
    if (!latest) return "";
    return `${(latest.center_hz / 1e6).toFixed(4)} MHz · ${(latest.sample_rate_hz / 1e6).toFixed(3)} MS/s · ${latest.bins.length} bins`;
  }, [latest]);

  return (
    <div className="space-y-3">
      <PageHeader
        title="Spectrum"
        actions={
        <div className="flex items-center gap-2 text-xs">
          <span className="text-muted">SDR:</span>
          <select
            className="bg-surface border border-border rounded px-2 py-1"
            value={selected ?? ""}
            onChange={(e) => setSelected(e.target.value || null)}
            disabled={devices.length === 0}
          >
            {devices.length === 0 && <option value="">No SDRs available</option>}
            {devices.map((d) => (
              <option key={d.serial} value={d.serial}>
                {d.group
                  ? `${d.serial} · ${d.members?.length ?? 0} SDRs stitched`
                  : `${d.serial} · ${d.role}`}
              </option>
            ))}
          </select>
          <form className="flex items-center gap-1" onSubmit={handleTuneSubmit}>
            <input
              className="bg-surface border border-border rounded px-2 py-1 w-24 font-mono"
              placeholder="MHz"
              inputMode="decimal"
              aria-label="Tune the SDR to a centre frequency in MHz"
              value={tuneText}
              onChange={(e) => setTuneText(e.target.value)}
              disabled={!selected || isGroup}
              title={isGroup ? "An SDR group's members hold their planned centres and are never retuned" : undefined}
            />
            <button
              type="submit"
              className="border border-border rounded px-2 py-1 hover:bg-surface"
              disabled={!selected || isGroup || tuneText.trim() === ""}
            >
              Tune
            </button>
          </form>
          <ConnPill state={conn} />
        </div>
        }
      />

      {error && (
        <div className="rounded border border-red-700/40 bg-red-900/20 text-red-200 text-xs px-3 py-2">
          {error}
        </div>
      )}

      {stalled && (
        <div
          role="status"
          className="rounded border border-amber-700/40 bg-amber-900/20 text-amber-200 text-xs px-3 py-2"
        >
          {selectedDevice?.role === "voice"
            ? "No IQ from this SDR yet: a voice SDR only streams while it is following a call. Pick the control SDR to watch the band, or wait for a call."
            : "No IQ from this SDR yet. The daemon starts its stream when you open this view; if nothing arrives, check the daemon log for an SDR or stream error."}
        </div>
      )}

      {selectedDevice?.burst_samples ? (
        <div
          role="note"
          data-testid="burst-device-note"
          className="rounded border border-border bg-surface text-muted text-xs px-3 py-2"
        >
          {(selectedDevice.on_chip_fft_sizes ?? []).includes(FFT_BINS)
            ? `This board computes the spectrum itself (a ${FFT_BINS}-point FFT on chip) and pauses it while Signal Lab captures IQ. Its LO tunes in whole megahertz, so the centre can sit up to 0.5 MHz from the frequency you asked for.`
            : `This board sends IQ in bursts of ${selectedDevice.burst_samples} samples with gaps between them, so each waterfall line is a snapshot.`}{" "}
          Listening needs a continuous stream and is not available on it.
        </div>
      ) : null}

      <form
        className="flex flex-wrap items-center gap-2 text-xs"
        aria-label="Listen to a frequency inside this SDR's span"
        onSubmit={(e) => {
          e.preventDefault();
          if (!listening) startListening();
        }}
      >
        <span className="text-muted">Listen:</span>
        <select
          className="bg-surface border border-border rounded px-2 py-1"
          aria-label="Demodulation mode"
          value={listenMode}
          onChange={(e) => {
            listenTypedRef.current = false;
            setListenMode(e.target.value as ListenMode);
          }}
          title={listenModeInfo.title}
        >
          {LISTEN_MODES.map((m) => (
            <option key={m.mode} value={m.mode} title={m.title}>
              {m.label}
            </option>
          ))}
        </select>
        {listenMode === "wfm" && (
          <select
            className="bg-surface border border-border rounded px-2 py-1"
            aria-label="Broadcast FM de-emphasis"
            value={deemphUs}
            onChange={(e) => {
              listenTypedRef.current = false;
              setDeemphUs(e.target.value === "75" ? 75 : 50);
            }}
            title="50 µs in Europe and most of the world, 75 µs in the Americas and South Korea"
          >
            <option value={50}>50 µs</option>
            <option value={75}>75 µs</option>
          </select>
        )}
        <input
          className="bg-surface border border-border rounded px-2 py-1 w-28 font-mono"
          placeholder="MHz"
          inputMode="decimal"
          aria-label="Frequency to listen to, in MHz"
          aria-invalid={listenProblem != null}
          value={listenText}
          onChange={(e) => {
            listenTypedRef.current = true;
            setListenText(e.target.value);
          }}
          disabled={!selected}
        />
        <button
          type="button"
          className={`border rounded px-2 py-1 ${
            pickListen
              ? "border-accent text-accent"
              : "border-border hover:bg-surface"
          }`}
          aria-pressed={pickListen}
          onClick={() => setPickListen((on) => !on)}
          disabled={!selected || isGroup}
          title="While on, a click on the spectrum sets the frequency to listen to instead of retuning the SDR. Shift+click does the same at any time."
        >
          Pick on spectrum
        </button>
        {/* The keys are load-bearing. Without them React rewrites one
            <button> in place, and a browser applies a click's default action
            to the element as it is after the re-render: the click on Stop
            would land on a submit button and start the listen again. */}
        {listening ? (
          <button
            key="stop"
            type="button"
            className="border border-border rounded px-2 py-1 hover:bg-surface"
            onClick={stopListening}
          >
            Stop
          </button>
        ) : (
          <button
            key="listen"
            type="submit"
            className="border border-border rounded px-2 py-1 hover:bg-surface"
            disabled={listenTargetURL == null}
          >
            Listen
          </button>
        )}
        <input
          type="range"
          className="w-24"
          aria-label="Listen volume"
          min={0}
          max={MAX_VOLUME}
          step={0.05}
          value={listenVolume}
          onChange={(e) => setListenVolume(Number(e.target.value))}
        />
        <span
          className="text-muted"
          data-testid="listen-status"
          aria-live="polite"
        >
          {listenStatus}
        </span>
      </form>

      {(listenProblem || listenError) && (
        <div
          data-testid="listen-problem"
          className="rounded border border-amber-700/40 bg-amber-900/20 text-amber-200 text-xs px-3 py-2"
        >
          {listenProblem ?? `Listen: ${listenError}`}
        </div>
      )}

      <div className="flex items-center justify-between gap-3 font-mono text-xs">
        <span className="text-muted">{tuningLabel || "—"}</span>
        <span className="text-accent">
          {hover
            ? `${formatHz(hover.hz)}${
                Number.isFinite(hover.db) ? ` · ${hover.db.toFixed(1)} dBFS` : ""
              }${
                selectedDevice && isGroup
                  ? ` · ${groupMemberAt(selectedDevice, hover.hz) ?? ""}`
                  : ""
              }`
            : ""}
        </span>
      </div>

      <div className="relative rounded border border-border bg-black overflow-hidden">
        {isGroup &&
          latest &&
          (selectedDevice?.seams_hz ?? []).map((hz) => {
            const left =
              ((hz - (latest.center_hz - latest.sample_rate_hz / 2)) /
                latest.sample_rate_hz) *
              100;
            if (!(left > 0 && left < 100)) return null;
            return (
              <div
                key={hz}
                data-testid="group-seam"
                className="pointer-events-none absolute top-0 bottom-0 border-l border-dashed border-white/20"
                style={{ left: `${left}%` }}
                title={`Seam between member SDRs at ${formatHz(hz)}`}
              />
            );
          })}
        {listenMarker && (
          <>
            <div
              data-testid="listen-band"
              className="pointer-events-none absolute top-0 bottom-0 bg-emerald-400/15"
              style={{
                left: `${listenMarker.left}%`,
                width: `${listenMarker.width}%`,
              }}
            />
            <div
              data-testid="listen-marker"
              className="pointer-events-none absolute top-0 bottom-0 border-l border-emerald-300"
              style={{ left: `${listenMarker.line}%` }}
              title={`Listen frequency: ${listenTargetLabel}`}
            />
          </>
        )}
        <canvas
          ref={analyzerRef}
          width={FFT_BINS}
          height={ANALYZER_H}
          className="block w-full cursor-crosshair border-b border-border"
          style={{ height: 160 }}
          onClick={handleCanvasClick}
          onMouseMove={handleCanvasMove}
          onMouseLeave={() => setHover(null)}
          aria-label="Spectrum analyzer — live signal power across frequency. Hover to read the frequency and signal level, click to tune the SDR to that frequency"
        />
        <canvas
          ref={canvasRef}
          width={FFT_BINS}
          height={HISTORY_ROWS}
          className="block w-full cursor-crosshair"
          style={{ imageRendering: "pixelated", height: 320 }}
          onClick={handleCanvasClick}
          onMouseMove={handleCanvasMove}
          onMouseLeave={() => setHover(null)}
          aria-label="Spectrum waterfall — hover to read the frequency and signal level, click to tune the SDR to that frequency"
        />
      </div>

      <div className="text-[11px] text-muted">
        Top: live signal power vs frequency ({DB_FLOOR} to {DB_CEIL} dBFS,
        grid every 20 dB). Bottom: waterfall history — {DB_FLOOR} dBFS (cold)
        → {DB_CEIL} dBFS (hot); new frames render at the top and scroll down.
        Hover either view to read the frequency and signal level under the
        cursor; {isGroup
          ? "this is a group of SDRs stitched into one view (dashed lines are the seams between members, the hover readout names the member), so click-to-tune is off."
          : "click anywhere to retune the SDR to that frequency."} Bookmark
        markers ({bookmarkList.length} visible) appear as cyan ticks along the
        top of the waterfall. Listen plays one frequency inside the span the
        SDR is receiving and never retunes it: type the frequency, or
        Shift+click the spectrum (or turn on "Pick on spectrum") to choose
        it; the green line and band mark what is being demodulated.
      </div>
    </div>
  );
}

// cursorXRatio maps a pointer's clientX to a 0..1 position across the
// canvas. Values outside [0, 1] mean the pointer is off the canvas edge.
function cursorXRatio(canvas: HTMLCanvasElement, clientX: number): number {
  const rect = canvas.getBoundingClientRect();
  return (clientX - rect.left) / rect.width;
}

// xRatioToHz maps a 0..1 X position across the waterfall back through the
// FFT-shifted bin layout to a frequency in Hz: leftmost edge =
// (center - sampleRate/2), rightmost edge = (center + sampleRate/2).
// Shared by click-to-tune and the hover readout so both agree.
function xRatioToHz(frame: SpectrumFrame, xRatio: number): number {
  const sampleRate = frame.sample_rate_hz;
  return frame.center_hz - sampleRate / 2 + sampleRate * xRatio;
}

// parseTuneMHz parses a typed centre frequency in MHz ("162.55", or with a
// decimal comma "162,55") to Hz. Returns null for anything that is not a
// positive finite number — never a silent fallback (a NaN that quietly
// became "no change" is how a typed frequency got lost in Signal Lab).
// Frequencies above 4294.967295 MHz pass: an SDR that tunes there (a
// HackRF, an ESP32-C5 at 5 GHz) takes them, and the daemon refuses one
// the SDR cannot tune with the driver's reason.
export function parseTuneMHz(text: string): number | null {
  const t = text.trim().replace(",", ".");
  if (!/^\d+(\.\d+)?$/.test(t)) return null;
  const mhz = Number(t);
  if (!Number.isFinite(mhz) || mhz <= 0) return null;
  const hz = Math.round(mhz * 1e6);
  return hz > MAX_TUNE_HZ ? null : hz;
}

// MAX_TUNE_HZ is the highest frequency the tune box sends (1000 GHz, the
// daemon's own ceiling for a sweep range).
const MAX_TUNE_HZ = 1e12;

// formatHz renders a frequency for the hover readout. Mirrors the
// formatter used by the scanner panels (MHz with 4 decimals in the
// VHF/UHF range operators care about here).
function formatHz(hz: number): string {
  if (!Number.isFinite(hz)) return "—";
  if (hz >= 1_000_000) return `${(hz / 1_000_000).toFixed(4)} MHz`;
  if (hz >= 1_000) return `${(hz / 1_000).toFixed(3)} kHz`;
  return `${Math.round(hz)} Hz`;
}

// formatMHz renders a frequency as MHz with four decimals (100 Hz steps),
// the form the listen frequency field takes and shows.
function formatMHz(hz: number): string {
  return (hz / 1_000_000).toFixed(4);
}

function ConnPill({ state }: { state: ConnState }) {
  if (state === "open")
    return <span className="pill-ok">live</span>;
  if (state === "connecting")
    return <span className="pill-warn">connecting</span>;
  return <span className="pill-err">offline</span>;
}

// dbToY maps a dBFS magnitude to a canvas Y coordinate for the analyzer
// line plot: DB_CEIL (0 dBFS, strongest) sits at the top (y=0), DB_FLOOR
// (weakest) at the bottom (y=height). Out-of-range values clamp to the
// edges. Same [-100, 0] dB span as the waterfall colormap so the two
// views read consistently.
function dbToY(db: number, height: number): number {
  let t = (db - DB_FLOOR) / (DB_CEIL - DB_FLOOR);
  if (t < 0) t = 0;
  else if (t > 1) t = 1;
  return (1 - t) * height;
}

// renderAnalyzer draws the live power-vs-frequency trace (the "spectrum
// analyzer" curve, like SDR#'s top panel) for the most recent frame.
// Horizontal grid lines mark every 20 dB across the [-100, 0] dBFS span;
// the trace is the frame's dBFS bins resampled to the canvas width with
// the same nearest-neighbor mapping the waterfall uses, so a peak here
// lines up vertically with its streak in the waterfall below. A null
// frame blanks the plot (device change / no data yet).
function renderAnalyzer(
  canvas: HTMLCanvasElement | null,
  frame: SpectrumFrame | null,
) {
  if (!canvas) return;
  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  const width = canvas.width;
  const height = canvas.height;

  ctx.fillStyle = "#000";
  ctx.fillRect(0, 0, width, height);

  // Horizontal dB grid every 20 dB.
  ctx.strokeStyle = "rgba(255, 255, 255, 0.08)";
  ctx.lineWidth = 1;
  for (let db = DB_CEIL; db >= DB_FLOOR; db -= 20) {
    const y = Math.round(dbToY(db, height)) + 0.5;
    ctx.beginPath();
    ctx.moveTo(0, y);
    ctx.lineTo(width, y);
    ctx.stroke();
  }

  const bins = frame?.bins;
  if (!bins || bins.length === 0) return;

  // Trace path (reused for the fill and the stroke).
  const trace = () => {
    ctx.beginPath();
    for (let x = 0; x < width; x++) {
      const srcIdx = Math.floor((x * bins.length) / width);
      const y = dbToY(bins[srcIdx], height);
      if (x === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    }
  };

  // Subtle fill under the curve.
  trace();
  ctx.lineTo(width, height);
  ctx.lineTo(0, height);
  ctx.closePath();
  ctx.fillStyle = "rgba(52, 211, 153, 0.12)";
  ctx.fill();

  // Trace stroke on top.
  trace();
  ctx.strokeStyle = "#34d399";
  ctx.lineWidth = 2;
  ctx.stroke();
}

// renderWaterfall draws the current history onto the canvas. Newest row
// at the top. dBFS → palette mapping is linear from DB_FLOOR (blue) to
// DB_CEIL (red). Off-canvas (canvas not yet mounted) is a no-op.
//
// frame is the most-recent SpectrumFrame (used for the bookmark-axis
// mapping); bookmarks is the operator's bookmark list — markers are
// drawn as 4-pixel cyan ticks across the top of the waterfall where
// any bookmark's freq_hz falls inside the visible band.
function renderWaterfall(
  canvas: HTMLCanvasElement | null,
  rows: Float32Array[],
  frame: SpectrumFrame | null,
  bookmarks: Bookmark[],
) {
  if (!canvas) return;
  const ctx = canvas.getContext("2d");
  if (!ctx) return;
  const width = canvas.width;
  const height = canvas.height;
  const img = ctx.createImageData(width, height);
  for (let y = 0; y < height; y++) {
    const row = rows[y];
    const base = y * width * 4;
    if (!row || row.length === 0) {
      // Fill with transparent-black.
      for (let x = 0; x < width; x++) {
        const i = base + x * 4;
        img.data[i] = 0;
        img.data[i + 1] = 0;
        img.data[i + 2] = 0;
        img.data[i + 3] = 255;
      }
      continue;
    }
    // Bin count may not equal canvas width; resample with nearest-neighbor.
    for (let x = 0; x < width; x++) {
      const srcIdx = Math.floor((x * row.length) / width);
      const db = row[srcIdx];
      const [r, g, b] = dbToColor(db);
      const i = base + x * 4;
      img.data[i] = r;
      img.data[i + 1] = g;
      img.data[i + 2] = b;
      img.data[i + 3] = 255;
    }
  }
  ctx.putImageData(img, 0, 0);

  // Bookmark markers along the top edge — drawn after putImageData so
  // they sit on top of the pixel data. Only render bookmarks whose
  // frequency lands inside the visible band; outside-band bookmarks
  // are simply omitted from this view (they're still listed on the
  // /bookmarks panel).
  if (frame && bookmarks.length > 0) {
    const sampleRate = frame.sample_rate_hz;
    if (sampleRate > 0) {
      const minHz = frame.center_hz - sampleRate / 2;
      const maxHz = frame.center_hz + sampleRate / 2;
      ctx.fillStyle = "rgba(120, 220, 255, 0.95)";
      for (const b of bookmarks) {
        if (b.freq_hz < minHz || b.freq_hz > maxHz) continue;
        const x = Math.round(((b.freq_hz - minHz) / sampleRate) * width);
        // 6 px tall, 2 px wide tick.
        ctx.fillRect(x - 1, 0, 2, 6);
      }
    }
  }
}

// dbToColor maps a dBFS magnitude to a 5-stop palette:
//   ≤-100 dBFS → black
//   -100..-70  → black → blue
//   -70..-50   → blue → cyan
//   -50..-30   → cyan → yellow
//   -30..0     → yellow → red
function dbToColor(db: number): [number, number, number] {
  if (db <= DB_FLOOR) return [0, 0, 0];
  if (db >= DB_CEIL) return [255, 0, 0];
  const t = (db - DB_FLOOR) / (DB_CEIL - DB_FLOOR); // 0..1
  if (t < 0.3) {
    // black → blue
    const k = t / 0.3;
    return [0, 0, Math.round(255 * k)];
  }
  if (t < 0.5) {
    // blue → cyan
    const k = (t - 0.3) / 0.2;
    return [0, Math.round(255 * k), 255];
  }
  if (t < 0.7) {
    // cyan → yellow
    const k = (t - 0.5) / 0.2;
    return [Math.round(255 * k), 255, Math.round(255 * (1 - k))];
  }
  // yellow → red
  const k = (t - 0.7) / 0.3;
  return [255, Math.round(255 * (1 - k)), 0];
}
