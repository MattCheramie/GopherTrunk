import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { createMediaElementPlayer, preferMediaElement } from "./mediaElementPlayer";
import type { PlayerState } from "./streamPlayer";

// A stand-in <audio>: jsdom does not implement media playback. It records
// what the player does to it and lets the test fire media events.
class FakeAudio extends EventTarget {
  src = "";
  volume = 1;
  muted = false;
  error: { code: number } | null = null;
  ended = false;
  plays = 0;
  paused = true;
  playResult: () => Promise<void> = () => Promise.resolve();
  play() {
    this.plays++;
    this.paused = false;
    return this.playResult();
  }
  pause() {
    this.paused = true;
  }
  load() {}
  getAttribute(name: string) {
    return name === "src" && this.src ? this.src : null;
  }
  removeAttribute(name: string) {
    if (name === "src") this.src = "";
  }
  fire(type: string) {
    this.dispatchEvent(new Event(type));
  }
}

function setup(url = "/api/v1/audio/stream?keepalive=1") {
  const el = new FakeAudio();
  const states: PlayerState[] = [];
  const errors: string[] = [];
  const player = createMediaElementPlayer({
    url,
    element: el as unknown as HTMLAudioElement,
    onError: (m) => errors.push(m),
    onStateChange: (s) => states.push(s),
  });
  return { el, states, errors, player };
}

describe("preferMediaElement (#1417)", () => {
  it("picks the media element on Android only", () => {
    expect(
      preferMediaElement("Mozilla/5.0 (Android 14; Mobile; rv:133.0) Gecko/133.0 Firefox/133.0"),
    ).toBe(true);
    expect(preferMediaElement("Mozilla/5.0 (Linux; Android 13; Pixel 7) Chrome/131 Mobile")).toBe(true);
    expect(preferMediaElement("Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) Chrome/131")).toBe(false);
    expect(preferMediaElement("Mozilla/5.0 (Windows NT 10.0; Win64; x64) Firefox/133.0")).toBe(false);
    // iOS has not been run on the open-ended WAV; it keeps Web Audio.
    expect(preferMediaElement("Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)")).toBe(false);
  });
});

describe("createMediaElementPlayer (#1417)", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it("plays the stream on start and reports playing", () => {
    const { el, states, player } = setup();
    player.start();
    expect(el.src).toContain("keepalive=1");
    expect(el.plays).toBe(1);
    el.fire("playing");
    expect(states).toEqual(["connecting", "playing"]);
  });

  it("retries play() once after an AbortError, on canplay", async () => {
    const { el, errors, player } = setup();
    el.playResult = () => Promise.reject(new DOMException("aborted", "AbortError"));
    player.start();
    await Promise.resolve();
    await Promise.resolve();
    el.playResult = () => Promise.resolve();
    el.fire("canplay");
    expect(el.plays).toBe(2);
    el.fire("canplay");
    expect(el.plays).toBe(2); // only once
    expect(errors).toEqual([]);
  });

  it("reports a rejected play() that is not an abort", async () => {
    const { el, errors, states, player } = setup();
    el.playResult = () => Promise.reject(new DOMException("no", "NotAllowedError"));
    player.start();
    await Promise.resolve();
    await Promise.resolve();
    expect(errors[0]).toContain("playback failed");
    expect(states.at(-1)).toBe("error");
  });

  it("reopens the stream after it ends (daemon restart)", () => {
    const { el, player } = setup();
    player.start();
    el.fire("ended");
    expect(el.plays).toBe(1);
    vi.advanceTimersByTime(1000);
    expect(el.plays).toBe(2);
  });

  it("re-points on reconnect and not for the same URL", () => {
    const { el, player } = setup("/s?keepalive=1");
    player.start();
    player.reconnect("/s?keepalive=1");
    expect(el.plays).toBe(1);
    player.reconnect("/s?device=A&keepalive=1");
    expect(el.src).toBe("/s?device=A&keepalive=1");
    expect(el.plays).toBe(2);
  });

  it("stop pauses, drops the source and ignores later events", () => {
    const { el, states, player } = setup();
    player.start();
    player.stop();
    expect(el.paused).toBe(true);
    expect(el.src).toBe("");
    expect(states.at(-1)).toBe("stopped");
    el.fire("ended");
    vi.advanceTimersByTime(5000);
    expect(el.plays).toBe(1);
  });

  it("caps volume at 1 and maps mute", () => {
    const { el, player } = setup();
    player.setVolume(3);
    expect(el.volume).toBe(1);
    player.setVolume(0.4);
    expect(el.volume).toBeCloseTo(0.4);
    player.setMuted(true);
    expect(el.muted).toBe(true);
  });

  it("retries play() after an AbortError on loadedmetadata too", async () => {
    const { el, player } = setup();
    el.playResult = () => Promise.reject(new DOMException("aborted", "AbortError"));
    player.start();
    await Promise.resolve();
    await Promise.resolve();
    el.playResult = () => Promise.resolve();
    el.fire("loadedmetadata");
    expect(el.plays).toBe(2);
    el.fire("canplay");
    expect(el.plays).toBe(2);
  });

  // #1417: the lock-screen Pause button, or another app taking audio
  // focus, pauses the element behind the player's back. The console kept
  // showing a playing stream, and its button then did nothing.
  it("reports a pause the OS made", () => {
    const { el, states, player } = setup();
    player.start();
    el.fire("playing");
    el.fire("pause");
    expect(states.at(-1)).toBe("paused");
  });

  it("ignores the pauses that are not the OS's", () => {
    const { el, states, player } = setup();
    player.start();
    el.fire("pause"); // the element's own load, before it plays
    expect(states).toEqual(["connecting"]);
    el.fire("playing");
    el.ended = true;
    el.fire("pause"); // the stream ended: the reconnect handles it
    expect(states.at(-1)).toBe("playing");
    el.ended = false;
    player.stop();
    el.fire("pause");
    expect(states).not.toContain("paused");
  });
});
