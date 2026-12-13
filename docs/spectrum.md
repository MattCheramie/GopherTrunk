---
layout: page
title: Spectrum waterfall
description: The wideband Spectrum panel — a live FFT analyzer and scrolling waterfall over a whole SDR's tuned span, with click-to-tune, bookmark markers and a Listen control that plays a signal inside the span
nav_group: Operate
---

# Spectrum waterfall

The **Spectrum panel** (web `/spectrum`) is GopherTrunk's **wideband
FFT view**: a live spectrum analyzer above a scrolling waterfall, drawn
over a whole SDR's tuned span rather than a single channel baseband. It
answers "what's on the air right now, and where?" — the wide-angle
counterpart to the per-channel [Plots](plots.html) scopes.

Unlike the [Mixer](mixer.html) and other plots (which tap a single
channelized receiver), the Spectrum panel streams the SDR's full FFT, so
it stays its own top-level tab instead of a `/plots` sub-tab.

## What you see

Two stacked, width-aligned views sharing one FFT-shifted bin → x mapping,
so a peak in the analyzer lines up vertically with its streak in the
waterfall below:

- **Spectrum analyzer** — the latest frame as a **Power (dBFS) vs
  Frequency** line plot across the tuned span.
- **Waterfall** — the last few hundred frames stacked newest-on-top, each
  frame one row. dBFS is colour-mapped on a fixed **[−100, 0] dB** range
  with a **blue → cyan → yellow → red** palette, so a hot carrier reads
  red against a blue noise floor.

Hovering reads out the **frequency and dBFS** under the cursor, and any
[bookmarks](bookmarks.html) whose frequency falls in view are drawn as
markers along the top of the waterfall.

| What you see | Reading |
| --- | --- |
| A red vertical streak | A steady carrier — click it to tune |
| Bursty streaks that come and go | Intermittent transmissions (voice/data) |
| A raised, textured noise floor | Broadband noise, gain too high, or a nearby overload |
| A flat blue field | Quiet span — nothing active, or the SDR isn't streaming |

## Click-to-tune

Clicking anywhere on the waterfall or analyzer retunes the selected SDR to
that frequency: the panel POSTs to
`/api/v1/spectrum/devices/{serial}/tune`, and downstream panels
(constellation, CC Activity, the per-channel scopes) follow the new centre.
Bookmark markers make known control/voice channels a single click away —
see [Bookmarks](bookmarks.html) for how the overlay is populated.

## Listen

The **Listen** row plays one frequency out of the span the selected SDR is
already receiving, so you can hear what a signal on the waterfall is. The
daemon demodulates it and the browser plays it; nothing is retuned, and the
decoders on that SDR keep reading their own copy of the IQ.

To hear a frequency without the daemon or a browser, from a terminal,
see [`gophertrunk listen`](listen.html): the same demodulators on an SDR the
command opens and tunes itself.

1. Pick a mode.
2. Give the frequency: type it in MHz, or **Shift+click** the spectrum. The
   **Pick on spectrum** button makes plain clicks do the same until you turn
   it off again (while it is on, a click does not retune the SDR).
3. Press **Listen**. **Stop** ends it.

A green line marks the frequency and a green band the width the mode
passes. A listen in progress follows the controls: a new mode or a picked
frequency at once, a typed frequency a moment after you stop typing.

| Mode | For | Passes | Audio |
| --- | --- | --- | --- |
| **NFM** | PMR446, amateur and business FM | ±8 kHz | 300 Hz to 4 kHz, 16 kHz WAV |
| **WFM** | Broadcast FM, 88 to 108 MHz | ±100 kHz | mono, 50 or 75 µs de-emphasis, 32 kHz WAV |
| **AM** | The air band, AM broadcast | ±5 kHz | 100 Hz to 5 kHz, 16 kHz WAV |
| **USB** / **LSB** | Single sideband | 300 Hz to 3 kHz above / below the frequency | 16 kHz WAV |

Broadcast FM de-emphasis is 50 µs in Europe and most of the world and 75 µs
in the Americas and South Korea; the selector appears when the mode is WFM.

What to expect:

- **It listens inside the span and never retunes.** The frequency has to be
  within 0.47 of the sample rate either side of the SDR's centre (the outer
  3 % at each edge is the tuner's filter roll-off). Outside that, the panel
  says so and names the span; tune the SDR closer first.
- **If the SDR is retuned under a listen** (click-to-tune, a hunting control
  SDR), the audio stays on the same radio frequency while it is still inside
  the span and is silent while it is not.
- **There is no squelch.** An empty frequency plays noise in every mode, at
  about the level of a signal, so turn the volume down before moving off one.
- **Broadcast FM is mono**, and needs an SDR running at 150 kS/s or more.
- **One SDR at a time.** An [SDR group](sdr-groups.html) view cannot be
  listened to; select one of its members.
- **A trunking voice SDR** only carries IQ while it follows a call, and that
  IQ does not pass through the stream this view reads, so it cannot be
  listened to. Pick a control, wideband or dedicated SDR.
- **Up to four listens at once** across all browsers; a fifth is refused
  until one ends.
- **Each listen costs the daemon CPU in proportion to the SDR's sample
  rate**, because it filters the whole stream down to one channel. On a
  2.1 GHz x86 core one listen at 2.4 MS/s took about 7 % of a core (13 % for
  broadcast FM); expect several times that share on a Raspberry Pi, and
  more at 6 or 10 MS/s. It runs on its own reader of the IQ, so a slow listen loses its
  own audio and not the decoders' samples, but on a machine that is already
  short of CPU it competes with them like any other work.
- It is separate from the live call audio player, with its own volume, so
  one does not stop the other.
- It plays through Web Audio on every platform. The live call player uses an
  `<audio>` element on Android to keep playing with the screen locked; the
  listen does not, so expect it to stop when a phone locks. This has not
  been tried on a phone.

The audio is one HTTP request,
`GET /api/v1/spectrum/listen?device=<serial>&freq_hz=<Hz>&mode=nfm|wfm|am|usb|lsb`
(`&deemph_us=50|75` for `wfm`): an open-ended 16-bit mono WAV body, like
`/api/v1/audio/stream`, so `mpv`, `ffplay` or VLC can play the same URL. It
reads only, so it is not behind the API's write guard. A request the daemon
cannot serve gets a JSON error that says why (400 for a bad parameter, a
frequency outside the span or an SDR that cannot be listened to, 404 for an
unknown SDR, 429 when four listens are open).

## Controls

Pick the SDR from the daemon's broker pool; the panel opens a stream to
that device and starts filling the waterfall. Because the view is the
device's full span, there is no per-channel **Offset/Mode** here — those
belong to the single-channel [Plots](plots.html). Use click-to-tune (or a
bookmark) to move the centre frequency.

## How it works

- The panel discovers SDRs with `GET /api/v1/spectrum/devices`, then opens
  `WS /api/v1/spectrum/stream?device=...&fps=...&bins=...`. Frames arrive
  as JSON text messages at the negotiated rate (default **10 fps**, a
  **4096-bin** FFT; both are query-tunable, and the server pings every
  30 s to keep idle proxies from reaping the socket).
- Each frame is an FFT-shifted dBFS array computed by the shared
  `internal/dsp/spectrum` helpers — the same `PowerDB` normalization the
  [Mixer](mixer.html) plot uses, so absolute dBFS levels are comparable
  across the two views.
- Retunes go through `POST /api/v1/spectrum/devices/{serial}/tune`, gated
  by the API's write guard.
- A listen is one more reader of the SDR's IQ fan-out, like the view
  itself: `GET /api/v1/spectrum/listen` mixes the frequency to the centre,
  decimates, filters to the mode's channel, demodulates and resamples to
  16 kHz (32 kHz for broadcast FM). Where the frequency sits in the stream
  is worked out again for every block of IQ from the SDR's current centre.
  When an SDR's sample rate cannot reach those audio rates exactly, the WAV
  header carries the rate the audio really has, rounded to the hertz.

## Implementation

| Path | Role |
| --- | --- |
| `internal/dsp/spectrum/spectrum.go` | `PowerDB` — shared windowed-FFT dBFS helper |
| `internal/api/spectrum.go` | `devices` / `stream` / `tune` handlers |
| `internal/api/server.go` | Route registration for `/api/v1/spectrum/*` |
| `cmd/gophertrunk/spectrum_provider.go` | Daemon provider over the SDR broker pool |
| `internal/listen/` | The listen receiver: SDR IQ in, mono PCM out, per mode |
| `internal/api/spectrum_listen.go` | `listen` handler: validation, session limit, WAV stream |
| `cmd/gophertrunk/spectrum_listen.go` | Listen session on an SDR's IQ fan-out |
| `cmd/gophertrunk/listen.go` | `gophertrunk listen`, the console command on the same demodulators |
| `web/src/api/spectrum.ts` | Device list, stream, and tune API client |
| `web/src/api/listen.ts` | Listen modes, span check and stream URL |
| `web/src/panels/Spectrum.tsx` | Spectrum-analyzer line plot + scrolling waterfall canvas, Listen row |
