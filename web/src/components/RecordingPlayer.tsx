import { useEffect, useRef, useState } from "react";
import type { ClientConfig } from "../api/client";

// RecordingPlayer plays back one finished call's recording.
//
// It deliberately does NOT point a bare <audio src> at the API URL. That is the
// same failure #598 documents for the live stream: a media element pointed at
// the daemon endpoint can fail silently in Chrome (the operator sees a dead
// "0:00 / 0:00" player and no playback), and — on an auth-gated daemon — a bare
// <audio>/<a download> cannot attach the Authorization header, so both 401 with
// no visible error. Instead we fetch the finite recording through fetch() (which
// carries the bearer token), materialise it as an object URL, and hand THAT to
// the <audio> element. The whole file is small (seconds of 8 kHz mono PCM), so a
// one-shot fetch is cheap and sidesteps every range/streaming quirk; a failed
// fetch surfaces as a visible message rather than a silent dead player.
const PLAYBACK_SPEEDS = [0.75, 1, 1.25, 1.5, 2];
const SPEED_KEY = "gt.recordingPlayer.speed";

export function RecordingPlayer({
  cfg,
  callId,
  autoPlay = false,
  onEnded,
}: {
  cfg: ClientConfig;
  callId: number;
  /** Start playing as soon as the blob is loaded (History auto-play-next). */
  autoPlay?: boolean;
  /** Fired when the recording finishes (History auto-play-next). */
  onEnded?: () => void;
}) {
  const audioRef = useRef<HTMLAudioElement | null>(null);
  // Playback speed is remembered across recordings in this tab: skimming a
  // long shift of calls at 1.5× is how every call-playback app is used.
  const [speed, setSpeed] = useState<number>(() => {
    try {
      const v = Number(window.localStorage.getItem(SPEED_KEY));
      return PLAYBACK_SPEEDS.includes(v) ? v : 1;
    } catch {
      return 1;
    }
  });
  useEffect(() => {
    try {
      window.localStorage.setItem(SPEED_KEY, String(speed));
    } catch {
      // storage unavailable (private window) — speed stays per-mount
    }
  }, [speed]);
  const [objURL, setObjURL] = useState<string | null>(null);
  const [ext, setExt] = useState<"wav" | "mp3" | "flac">("wav");
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  // Track the current object URL so the cleanup revokes exactly what is live,
  // even across a callId change that starts a second fetch.
  const urlRef = useRef<string | null>(null);
  // Which call the object URL on screen belongs to. Previous/next changes
  // callId on a mounted player, and for one render the old call's audio is
  // still there with its URL already revoked: auto-play must not start that.
  const [loadedFor, setLoadedFor] = useState<number | null>(null);
  // The browser refused a play() that no click started (Safari; Chrome on a
  // tab the operator has not touched yet).
  const [autoBlocked, setAutoBlocked] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    setAutoBlocked(false);
    const controller = new AbortController();
    const headers: Record<string, string> = {};
    if (cfg.token) headers["Authorization"] = `Bearer ${cfg.token}`;

    fetch(`${cfg.baseURL}/api/v1/calls/${callId}/audio`, {
      headers,
      credentials: "include",
      signal: controller.signal,
    })
      .then(async (res) => {
        if (!res.ok) {
          // Surface the daemon's own {"error": "..."} detail when present:
          // the server distinguishes "no recording for this call" /
          // "recording unavailable" / "recording file is gone", and showing
          // only a guessed retention message hid a path-validation bug where
          // the file was on disk the whole time.
          let detail = "";
          try {
            const body = (await res.json()) as { error?: string };
            if (typeof body?.error === "string") detail = body.error;
          } catch {
            // non-JSON error body — fall through to the generic message
          }
          throw new Error(
            res.status === 404
              ? `recording is unavailable (${detail || "it may have been swept by retention"})`
              : `recording request failed (${res.status}${detail ? `: ${detail}` : ""})`,
          );
        }
        const blob = await res.blob();
        if (cancelled) return;
        const url = URL.createObjectURL(blob);
        urlRef.current = url;
        // The download name follows the served Content-Type (the daemon sends
        // audio/flac for recordings.format: flac), so a FLAC recording is not
        // saved under a lying .wav name.
        setExt(
          blob.type === "audio/mpeg"
            ? "mp3"
            : blob.type === "audio/flac"
              ? "flac"
              : "wav",
        );
        setObjURL(url);
        setLoadedFor(callId);
        setLoading(false);
      })
      .catch((e: unknown) => {
        if (cancelled || (e instanceof DOMException && e.name === "AbortError"))
          return;
        setError(e instanceof Error ? e.message : "recording failed to load");
        setLoading(false);
      });

    return () => {
      cancelled = true;
      controller.abort();
      if (urlRef.current) {
        URL.revokeObjectURL(urlRef.current);
        urlRef.current = null;
      }
    };
  }, [cfg, callId]);

  // Auto-play the next call in a History run, once THIS call's recording is
  // loaded. The run starts from the operator's click, so the browser normally
  // allows the play(); when it refuses, the controls stay and a note says why
  // nothing is playing.
  useEffect(() => {
    if (!autoPlay || !objURL || loading || loadedFor !== callId) return;
    const a = audioRef.current;
    if (!a) return;
    let stale = false;
    const p = a.play();
    if (p && typeof p.catch === "function") {
      p.catch((e: unknown) => {
        if (stale) return;
        if (e instanceof DOMException && e.name === "NotAllowedError")
          setAutoBlocked(true);
      });
    }
    return () => {
      stale = true;
    };
  }, [autoPlay, objURL, loading, loadedFor, callId]);

  if (error) {
    return (
      <p className="text-xs text-err" role="alert">
        {error}
      </p>
    );
  }
  if (loading || !objURL) {
    return <p className="text-xs text-muted">Loading recording…</p>;
  }
  return (
    <>
      <audio
        ref={audioRef}
        controls
        preload="metadata"
        className="w-full"
        src={objURL}
        onLoadedMetadata={(e) => {
          e.currentTarget.playbackRate = speed;
        }}
        onPlay={() => setAutoBlocked(false)}
        onEnded={onEnded}
      />
      {autoBlocked && (
        <p className="text-xs text-warn mt-1" role="status">
          The browser blocked automatic playback. Press play to start this
          recording.
        </p>
      )}
      <div className="flex items-center gap-3 mt-1 text-xs">
        <a
          className="inline-block text-accent hover:underline"
          href={objURL}
          download={`call-${callId}.${ext}`}
        >
          Download recording
        </a>
        <label className="flex items-center gap-1 text-muted">
          Speed
          <select
            className="input py-0 px-1 text-xs"
            value={speed}
            onChange={(e) => {
              const v = Number(e.target.value);
              setSpeed(v);
              if (audioRef.current) audioRef.current.playbackRate = v;
            }}
            aria-label="Playback speed"
          >
            {PLAYBACK_SPEEDS.map((v) => (
              <option key={v} value={v}>
                {v}×
              </option>
            ))}
          </select>
        </label>
      </div>
    </>
  );
}
