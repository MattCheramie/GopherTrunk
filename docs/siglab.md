---
layout: page
redirect_from: /siglab
title: SigLab — offline signal workbench
description: Replay, analyze, identify, synthesize, and grade RF captures with no radio attached — gophertrunk siglab as a terminal app, a browser console, and a demod benchmark
nav_group: Operate
---

# SigLab — offline signal workbench

**SigLab** is GopherTrunk's standalone signal-analysis workbench. It runs
entirely offline against **recorded IQ captures** — no SDR, no daemon, no
network — so it is the natural home for diagnosing a marginal capture, proving
out a demod change, or building a regression fixture.

Everything SigLab shows comes from the *same* decode pipeline the live daemon
uses (see the [Architecture reference](architecture.html)), so what you see in
the lab is what you get on the air.

SigLab has three front-ends, all built from one binary:

| Surface | Command | Best for |
|---------|---------|----------|
| **Terminal app (TUI)** | `gophertrunk siglab` | quick one-capture replay + dashboard in a shell |
| **Browser console** | `gophertrunk siglab serve` | rich visualization, synthesis, and comparing captures |
| **Demod benchmark** | `gophertrunk siglab sweep` | measuring demodulator quality across an SNR ladder |

It needs no opt-in build tag and is part of the default install — on Windows the
installer also drops a **Signal Lab console** Start-Menu shortcut alongside the
standard and Config Builder consoles (see the
[Windows user guide](user-guide-windows.html)).

## What it does

- **Replay** a raw IQ capture (`u8` or `f32`) through the production decoder and
  watch live decode events stream past.
- **Identify** the protocol of an unknown capture — ranked candidates rather
  than a guess.
- **Grade** a decode against acceptance criteria (the `test` surface), the way
  you would build or check a regression fixture.
- **Synthesize** an idealized or deliberately impaired capture (SNR, carrier
  offset/drift, multipath, DC, I/Q imbalance) to use as a clean reference.
- **Capture** a fixed-length raw-IQ recording from a live tuner — only when the
  console is served by a running daemon with an SDR — then analyze it
  immediately and download the `.cfile`.
- **Visualize** the result: symbol histogram, [constellation](constellation.html),
  PSD, spectrogram/waterfall, [eye diagram](eye-diagram.html),
  [symbol scope](symbol-scope.html), sync-landscape heatmap, receiver-state
  series, grants, and an event timeline.
- **Measure** lab-grade modulation quality (VSA): carrier-frequency error,
  RMS/peak EVM split into magnitude and phase error, IQ gain imbalance and
  quadrature skew, origin offset, an EVM-vs-symbol trace, and an error-vector
  spectrum — plus spectral occupancy off the PSD (99% occupied bandwidth,
  channel power, adjacent-channel power ratio, spectral flatness).
- **Name the unknown**: when a capture or a surveyed carrier does not decode,
  a blind symbol-rate / modulation estimate is ranked against an offline
  signal-ID reference database, so an undecodable carrier is still named a
  best guess rather than dropped.
- **Dissect the data**: with `collect_pdus`, every P25 TSBK signaling block
  (decoded and CRC-failed alike) is surfaced as a field-level dissection —
  opcode, source/destination/talkgroup, FEC/CRC status, and raw payload —
  filterable in the console and exportable as `csv-pdus`.
- **Compare** several analyzed captures — overlay their power spectra and diff
  their metrics — against each other or against a synthesized ideal.
- **Export** the structured result (JSON / JSONL / YAML / CSV) from the engine's
  own serializers.

## Terminal app: `gophertrunk siglab`

A self-contained replay/analysis TUI for a single capture.

```bash
gophertrunk siglab -in capture.cfile -sample-rate 2400000
gophertrunk siglab -in capture.cfile -protocol p25p1 -format u8 -auto-tune
```

| Flag | Default | Meaning |
|------|---------|---------|
| `-in <path>` | *(required)* | raw IQ capture file |
| `-protocol <p>` | *(pick in the TUI)* | protocol to decode — empty prompts a picker |
| `-format u8\|f32\|wav` | `f32` | sample format (`wav` = 2-ch baseband, 16-bit PCM / 8-bit PCM / 32-bit float per its header; rate from header) |
| `-sample-rate <Hz>` | `2400000` | IQ sample rate of the capture |
| `-freq <Hz>` | `0` | informational nominal centre frequency |
| `-auto-tune` | off | estimate the carrier offset and tune to 0 Hz before demod |

Pick a protocol (if you didn't pass one), watch the decode run, read the
signal-quality dashboard, and press **`e`** to export a JSON report.

If the reported **effective baud** drifts more than ~2 % from the protocol's
expected symbol rate, the capture's true sample rate probably doesn't match
`-sample-rate` — fix the rate and re-run before trusting the metrics.

## Browser console: `gophertrunk siglab serve`

A standalone, fully offline web console served at `http://127.0.0.1:8099/`. It
ships the same RF analysis bundled into the binary — no Node.js at runtime, no
CDN assets — and is the richest way to *visualize* and *compare* captures.

```bash
gophertrunk siglab serve              # serve on 127.0.0.1:8099
gophertrunk siglab serve -open        # ...and open it in your browser
gophertrunk siglab serve -addr 0.0.0.0:9000
```

| Flag | Default | Meaning |
|------|---------|---------|
| `-addr host:port` | `127.0.0.1:8099` | listen address |
| `-open` | off | open the console in the system browser once it is up |
| `-tmp-dir <dir>` | fresh temp dir | directory for staged capture uploads |
| `-max-upload <bytes>` | `512 MiB` | maximum capture upload size (`0` = default) |

A typical session: **upload** (or **synthesize**) a capture, **configure** the
engine (protocol, sample rate, tune, auto-tune, conjugate, IQ-correct, P25 deep
knobs), **run** it with a live event stream, read the results dashboard, then
**compare** it against another capture or a synthesized ideal and **export**.

The running daemon mounts the same `/api/v1/siglab/*` routes, so if you already
have a daemon up you can reach the console (and the live-capture surface) there
instead of starting a separate server.

### Recording several frequencies together (sample-synchronous slices)

The **Capture from tuner** form (and `POST /api/v1/siglab/capture`) can carve
several narrowband slices from the same live stream in one grab: list the
centres comma-separated in *Center MHz* (`442.3875, 443.2375`) with a
*Bandwidth kHz*, or send `centers_hz: [...]` + `bandwidth_hz` in the request
body. Every slice is fed the same IQ chunks through an identical down-converter
(same rate, same bandwidth, hence the same group delay), so the staged files
are **sample-synchronous by construction**: sample *N* of one file is the same
instant as sample *N* of every other. That is what makes two small `.flac`
recordings of two IPSC repeaters, or a P25 control channel plus a few voice
channels, line up without any post-hoc alignment. Each slice is its own staged
capture (its own download and metadata sidecar); the sidecars share a
`capture_group` id, carry `capture_group_index` / `capture_group_size`, and
stamp `capture_started_at` so the group lines up with the daemon log. The
response lists every slice under `captures` and mirrors the first into the
usual top-level fields. Up to 8 slices per grab; all share one bandwidth. The
CLI equivalent is `gophertrunk capture -centers 442387500,443237500 -bandwidth 25000`.

A live capture from a tuner is bracketed in the daemon's log so it lines up with
the decode log without guesswork: `siglab: capture started` (serial, centre and
sample rate the file is recorded at, the tuner's own centre/rate for a narrowband
slice, bandwidth, format, requested seconds, staged path) and `siglab: capture
ended` (samples, `recorded_seconds`, elapsed) — or `siglab: capture aborted` with
the error when the tuner stopped streaming or the request was cancelled.

### What a slice cannot show (`gophertrunk capture -center … -bandwidth …`)

A slice keeps a narrow channel of what the SDR delivers, so the file alone
cannot show two things, and `capture` checks both on the SDR's own stream while
it records:

- **Overload.** The share of the SDR's samples at the ADC rail is counted
  before the slice is cut. A slice is filtered and decimated, so its own samples
  never reach the rail however hard the front end clipped; until #1261 a slice
  capture counted those and could never warn.
- **Where the signal was.** The whole span is looked at every 100 ms, and
  `capture` prints the strongest signal in it (frequency and level over the
  span's noise floor). When that signal is outside the slice and the slice holds
  nothing within 10 dB of it, it warns: the file does not contain the
  transmission, so check the radio's frequency or set `-center` to it. A
  transmitter close enough to overload the SDR spreads energy across the whole
  span, which raises the slice's level evenly with no carrier in it.

Both go into the sidecar as `capture_check` (`adc_clip_pct`, `span_peak_hz`,
`span_peak_db`, `slice_peak_db`, `span_peak_in_slice`), so a file sent on for
analysis carries them even when the console output does not travel with it.

### Burst captures (`gophertrunk capture -espsdr …`)

An ESP32 board running the ESP-SDR firmware captures short bursts with gaps
between them (see the [design document](design/esp-sdr-driver.md); not tested
on hardware yet). `capture -espsdr` writes the bursts back to back, so the file
is not a continuous recording: its sidecar carries `burst_samples`, the length
of each burst, and every `burst_samples` samples the signal jumps to a later
moment. Such a file is for looking at levels and spectra; a decoder replaying it
sees a discontinuity at every burst edge.

The same holds for a live capture of a board configured under `sdr.esp_sdr`:
Signal Lab records the full band (a `center_hz` / `bandwidth_hz` slice is
refused, because its filter would run across the joins) for the seconds asked,
counted on the clock, since the board delivers a small share of its rate. The
staged capture is marked `bursts of N`, carries `burst_samples` in its sidecar
and its JSON, and the run, identify and wideband routes refuse it; download it
instead. While the capture runs, the board's on-chip spectrum in the Spectrum
view pauses.

An ESP32-S3 on its native USB port, set to one of its continuous-stream rates
(`sample_rate` 15625 to 250000 under `sdr.esp_sdr`, or `capture -espsdr …
-sample-rate 250000`), sends no bursts: its captures are continuous recordings like
any SDR's, slices included. A board that loses samples on the link says so as
IQ drops, as other SDRs do.

So does an ESP32-S31 on the network (`host` under `sdr.esp_sdr`, or
`capture -espsdr 192.168.1.50 …`): continuous 8-bit IQ at up to 20 MS/s, at
16 or 20 MS/s or a whole fraction of either (filtered down on the host).
Without `-sample-rate`, `capture` takes the rate the board is set to. Samples
lost on the board or the network are counted from the packets' positions and
reported as IQ drops; not tested on hardware yet.

## Demod benchmark: `gophertrunk siglab sweep`

Synthesizes P25 Phase 1 at a ladder of injected SNRs on both demod paths,
decodes each through the production pipeline, and prints the measured
demod-quality curve (lock, EVM, estimated SNR) against the theoretical
symbol-error-rate reference. It's the on-demand companion to the gated sweep
regression test — the answer to *"did my demod change actually help?"*

```bash
gophertrunk siglab sweep                                            # both paths, 2–30 dB
gophertrunk siglab sweep -snr-min 6 -snr-max 20 -snr-step 1 -csv sweep.csv
```

| Flag | Default | Meaning |
|------|---------|---------|
| `-snr-min <dB>` | `2` | minimum injected SNR |
| `-snr-max <dB>` | `30` | maximum injected SNR |
| `-snr-step <dB>` | `2` | SNR step |
| `-seed <n>` | `0x5175` | AWGN seed (reproducible draws) |
| `-csv <path>` | *(none)* | also write the sweep as CSV |

See [Demod calibration](demod-calibration.html) for how to read the curve.

## SigLab vs. the bare subcommands

SigLab wraps a workbench of lower-level subcommands that you can also drive
directly when scripting:

- `gophertrunk capture` — record raw IQ off a live SDR to a `.cfile`.
- `gophertrunk replay` / `analyze` — decode a capture offline and export it.
- `gophertrunk identify` — auto-detect a capture's protocol, then analyze it.
- `gophertrunk gen` — synthesize a test IQ capture + metadata.
- `gophertrunk test` — grade a decode against acceptance criteria.
- `gophertrunk spectrum` — a capture's power spectrum and detected carriers.

The TUI and browser console are friendlier front-ends onto exactly these. To
discover and map an *unknown* trunked system from captures, reach for
[Hunt](hunt.html) instead.

## Supported protocols

SigLab decodes every protocol the engine knows, including P25 Phase 1/2, DMR
(Tier I/II/III), NXDN, dPMR, YSF, TETRA, EDACS, MPT-1327, D-STAR, and LTR. Pass
the protocol name to `-protocol`, or let `identify` / the TUI picker rank the
candidates for you.

## Notes & gotchas

- **Match the sample rate.** Most "it won't lock" surprises are a wrong
  `-sample-rate`. Watch the effective-baud deviation warning.
- **The capture, not the rate, decides quality.** Both down-converters normalize
  to the per-protocol channel rate, so the decode path is rate-invariant to the
  capture rate. A symptom that only appears at a higher capture rate but
  reproduces in offline replay points at the *captured samples* (front-end
  overload / intermod / gain staging), not GopherTrunk's DSP.
- **`f32` vs `u8` vs `wav`.** GopherTrunk's own `capture` writes interleaved
  `f32`; many SDR tools (and `.cu8`/`.cfile` from `rtl_sdr`) write `u8`; SDRtrunk
  and SDR++ baseband recordings (and GopherTrunk's own narrowband recordings)
  are two-channel 16-bit `wav`, and SDR# ("SDRSharp") baseband recordings are
  two-channel 32-bit float (or 8-bit) `wav` — all three decode as `wav`, the
  fmt chunk decides. Set `-format` to match. For `wav` the sample rate
  comes from the file header, so `-sample-rate` is ignored (and `-auto-tune` is
  rejected — a baseband WAV is already channelized; use `-tune-hz` for a small
  residual offset).
- **Shrink a fat capture for sharing.** Add `-record-ddc <out.wav>` to any replay
  run to tee the post-DDC narrowband stream (the exact channelized IQ the receiver
  decodes, 144 kHz for TETRA / ~48 kHz for the C4FM family) to a small
  two-channel 16-bit WAV. That file replays identically with `-format wav` and is
  orders of magnitude smaller than the wideband capture — the offline counterpart
  of the live `baseband.record` `tap: ddc` option. A rate that is not an integer
  multiple of the symbol rate (e.g. a 39 kHz SDR++ decimation of a 2.5 MS/s
  capture — only 2.17 samples/symbol for TETRA's 18 kbaud) will lock poorly;
  record the DDC output (a clean 8 samples/symbol) instead.
