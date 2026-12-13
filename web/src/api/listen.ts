// Listen: the Spectrum panel's "what is that signal" control. The daemon
// demodulates one frequency out of the IQ an SDR is already receiving and
// streams it as an open-ended WAV body (GET /api/v1/spectrum/listen, see
// internal/api/spectrum_listen.go); the browser plays it with the same
// stream player as the live call audio.

import { type ClientConfig, joinURL } from "./client";

export type ListenMode = "nfm" | "wfm" | "am" | "usb" | "lsb";

export interface ListenModeInfo {
  mode: ListenMode;
  label: string;
  /** What the mode is for, shown as the option's tooltip. */
  title: string;
  /** The edges of what the mode passes, in Hz relative to the listen
   *  frequency. The marker on the spectrum shades this band. They mirror
   *  the channel filters in internal/listen. */
  lowHz: number;
  highHz: number;
}

export const LISTEN_MODES: ListenModeInfo[] = [
  { mode: "nfm", label: "NFM", title: "Narrow FM: PMR446, amateur and business radio", lowHz: -8_000, highHz: 8_000 },
  { mode: "wfm", label: "WFM", title: "Broadcast FM, 88 to 108 MHz (mono)", lowHz: -100_000, highHz: 100_000 },
  { mode: "am", label: "AM", title: "AM: the air band, AM broadcast", lowHz: -5_000, highHz: 5_000 },
  { mode: "usb", label: "USB", title: "Upper sideband: 300 to 3000 Hz above the frequency", lowHz: 300, highHz: 3_000 },
  { mode: "lsb", label: "LSB", title: "Lower sideband: 300 to 3000 Hz below the frequency", lowHz: -3_000, highHz: -300 },
];

// How far from an SDR's centre, as a fraction of its sample rate, a
// frequency can sit and still be listened to. The daemon applies the same
// figure (listen.SpanFraction) and refuses anything outside it; the panel
// checks first so the button can say why instead of the request failing.
export const LISTEN_SPAN_FRACTION = 0.47;

export interface ListenSpan {
  lowHz: number;
  highHz: number;
}

// listenSpan is the range of frequencies that can be listened to on an SDR
// tuned to centerHz at sampleRateHz, or null for one that is not tuned yet.
export function listenSpan(centerHz: number, sampleRateHz: number): ListenSpan | null {
  if (!(centerHz > 0) || !(sampleRateHz > 0)) return null;
  const half = LISTEN_SPAN_FRACTION * sampleRateHz;
  return { lowHz: centerHz - half, highHz: centerHz + half };
}

export interface ListenOptions {
  serial: string;
  freqHz: number;
  mode: ListenMode;
  /** Broadcast FM de-emphasis: 50 µs (the daemon's default) or 75 µs (the
   *  Americas, South Korea). Sent for wfm only; no other mode uses it. */
  deemphUs?: 50 | 75;
}

// listenStreamURL composes the listen stream's URL under the same base as
// every other API request, so it stays under a reverse proxy's path prefix.
export function listenStreamURL(cfg: ClientConfig, opts: ListenOptions): string {
  const q = new URLSearchParams({
    device: opts.serial,
    freq_hz: String(Math.round(opts.freqHz)),
    mode: opts.mode,
  });
  if (opts.mode === "wfm" && opts.deemphUs != null) {
    q.set("deemph_us", String(opts.deemphUs));
  }
  return joinURL(cfg.baseURL, `/api/v1/spectrum/listen?${q.toString()}`);
}
