// Live-audio player on a real <audio> element, for phones (#1417).
//
// The Web Audio player (./streamPlayer.ts) is the right tool on a desktop,
// but a Web Audio graph is not an OS media session: when an Android phone
// locks or turns its screen off, the browser suspends the graph, throttles
// the fetch, and the phone sleeps with the tab frozen. Waking it does not
// bring the stream back. A media element IS a media session: while it
// plays, Android shows the media notification and keeps the tab running
// through a lock. (Screen Wake Lock is no substitute: it needs a secure
// context, so it is undefined on a plain-HTTP LAN address, and it does not
// survive a manual lock either.)
//
// The element only stays `playing` while it receives audio its browser
// counts as audible, so the URL this player opens carries `keepalive=1`
// and the daemon fills the gaps between calls with an inaudible sub-bass
// waveform (internal/api/audio_keepalive.go).
//
// Limits, on purpose:
//   - A media element cannot send an Authorization header, so a daemon
//     with a token keeps the Web Audio player (AudioPlayer decides).
//   - HTMLMediaElement.volume stops at 100 %; the Web Audio player's
//     >100 % gain + limiter is desktop-only.
//   - #598: an open-ended WAV in a media element was unreliable in desktop
//     Chrome on macOS, which is why desktop stays on Web Audio.

import type { PlayerState, StreamPlayer } from "./streamPlayer";
import { clampVolume } from "./volume";

// Backoff before reopening a stream that ended on its own (a daemon
// restart), matching the Web Audio player.
const RECONNECT_DELAY_MS = 1000;

export interface MediaElementPlayerOptions {
  url: string;
  element: HTMLAudioElement;
  onError: (msg: string) => void;
  onStateChange: (state: PlayerState) => void;
}

// preferMediaElement reports whether the live player should use a media
// element on this browser: Android, where it was verified on the
// reporter's phone and tablet (#1417). iOS is deliberately NOT included:
// nobody has run the open-ended WAV in iOS Safari's <audio>, and iOS
// already plays through Web Audio while unlocked, so switching it would
// risk the working case for an untested one.
export function preferMediaElement(
  userAgent: string = typeof navigator === "undefined" ? "" : navigator.userAgent,
): boolean {
  return /Android/i.test(userAgent);
}

export function createMediaElementPlayer(
  opts: MediaElementPlayerOptions,
): StreamPlayer {
  const el = opts.element;
  let url = opts.url;
  let userStopped = true;
  let reconnectTimer: number | null = null;
  let volume = 1;
  let muted = false;
  // A play() rejected by an AbortError (the src was swapped while the
  // previous load was starting) leaves the element paused; the next
  // `loadedmetadata` / `loadeddata` / `canplay`, whichever comes first,
  // retries it once.
  let retryOnCanPlay = false;
  // loading is true from open() until the stream plays. A pause the
  // element reports in that window comes from its own load, not from the
  // operator or the OS.
  let loading = false;

  const clearReconnect = () => {
    if (reconnectTimer !== null) {
      window.clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
  };

  const play = () => {
    let p: Promise<void> | undefined;
    try {
      p = el.play();
    } catch (err) {
      fail(`playback failed: ${describe(err)}`);
      return;
    }
    if (!p || typeof p.catch !== "function") return;
    p.catch((err: unknown) => {
      if (userStopped) return;
      if (err instanceof DOMException && err.name === "AbortError") {
        retryOnCanPlay = true;
        return;
      }
      fail(`playback failed: ${describe(err)}`);
    });
  };

  const open = () => {
    clearReconnect();
    opts.onStateChange("connecting");
    loading = true;
    el.src = url;
    play();
  };

  const fail = (msg: string) => {
    opts.onError(msg);
    opts.onStateChange("error");
  };

  const onPlaying = () => {
    loading = false;
    if (!userStopped) opts.onStateChange("playing");
  };
  // A pause nobody here asked for: the lock-screen Pause button, or the
  // OS handing audio focus to another app (a phone call, a music app).
  // The stream is no longer playing, so say so (#1417): the console used
  // to keep showing a playing player, and its button then did nothing.
  // The end of the stream fires a pause too, just before "ended"; that
  // one is the reconnect's business.
  const onPause = () => {
    if (userStopped || loading || el.ended) return;
    opts.onStateChange("paused");
  };
  const onWaiting = () => {
    if (!userStopped) opts.onStateChange("connecting");
  };
  const onCanPlay = () => {
    if (userStopped || !retryOnCanPlay) return;
    retryOnCanPlay = false;
    play();
  };
  const onEnded = () => {
    if (userStopped) return;
    opts.onStateChange("stopped");
    clearReconnect();
    reconnectTimer = window.setTimeout(() => {
      reconnectTimer = null;
      if (!userStopped) open();
    }, RECONNECT_DELAY_MS);
  };
  const onError = () => {
    if (userStopped) return;
    const code = el.error?.code;
    fail(`stream error${code ? ` (media error ${code})` : ""}`);
  };

  el.addEventListener("playing", onPlaying);
  el.addEventListener("waiting", onWaiting);
  el.addEventListener("stalled", onWaiting);
  el.addEventListener("loadedmetadata", onCanPlay);
  el.addEventListener("loadeddata", onCanPlay);
  el.addEventListener("canplay", onCanPlay);
  el.addEventListener("pause", onPause);
  el.addEventListener("ended", onEnded);
  el.addEventListener("error", onError);

  const applyVolume = () => {
    // A media element's volume stops at 1.
    el.volume = Math.min(1, volume);
    el.muted = muted;
  };

  return {
    start() {
      // Called inside the user gesture, so play() is allowed.
      userStopped = false;
      applyVolume();
      open();
    },
    reconnect(newURL: string) {
      if (newURL === url && !userStopped && el.getAttribute("src")) return;
      url = newURL;
      if (userStopped) return; // start() opens it
      open();
    },
    stop() {
      userStopped = true;
      retryOnCanPlay = false;
      clearReconnect();
      el.pause();
      el.removeAttribute("src");
      el.load(); // drop the connection
      el.removeEventListener("playing", onPlaying);
      el.removeEventListener("waiting", onWaiting);
      el.removeEventListener("stalled", onWaiting);
      el.removeEventListener("loadedmetadata", onCanPlay);
      el.removeEventListener("loadeddata", onCanPlay);
      el.removeEventListener("canplay", onCanPlay);
      el.removeEventListener("pause", onPause);
      el.removeEventListener("ended", onEnded);
      el.removeEventListener("error", onError);
      opts.onStateChange("stopped");
    },
    setVolume(v: number) {
      volume = clampVolume(v);
      applyVolume();
    },
    setMuted(m: boolean) {
      muted = m;
      applyVolume();
    },
  };
}

function describe(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err);
}
