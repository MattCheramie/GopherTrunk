---
layout: page
title: "Design: ESP32 boards running the ESP-SDR firmware"
description: A pure-Go driver for ESP32-family chips running ESPARGOS's ESP-SDR firmware over a serial port (bursts on every chip, the ESP32-S3's continuous IQ stream) and the ESP32-S31's stream over Ethernet, what those radios can and cannot receive, LoRa at 2.4 GHz from them, and the plan the work followed
nav_group: Reference
---

# Design: ESP32 boards running the ESP-SDR firmware

**Status:** all seven phases are implemented: `internal/serialport`,
`internal/sdr/espsdr`, `gophertrunk espsdr list` / `probe` / `survey` /
`ppm` / `status` / `gpio`, and `-espsdr` on `power`, `capture` and `listen`, with tuning across
the firmware's whole accepted range (the ESP32-C5's 5 GHz band included); in
the daemon, an `sdr.esp_sdr` config section, the Spectrum view (from the
board's on-chip FFT where it offers one) and Signal Lab capture; the
ESP32-S3's continuous IQ stream (15.625 to 250 kS/s over its native USB
port) as an ordinary streaming SDR, which `listen` and the single-channel
decoders can use; and the ESP32-S31's stream over Ethernet (up to 20 MS/s
delivered), an `sdr.esp_sdr` entry with a `host`, `-espsdr <address>` on the
tools and `espsdr probe -host`; and the board controls: GPIO outputs, the
S31's DC correction, and a status view (the web console's Devices page,
`GET /api/v1/devices/{serial}/status`, `espsdr status`); and the LoRa
decoder's 2.4 GHz bandwidths, for an S31 (or, marginally, an S3) under
`lora.channels`. Every behaviour below that
involves a board is **not tested on hardware yet**: no board was available
when it was written. The protocol is pinned by literal vectors and fake
boards; nothing has been run against a real chip.
**Scope:** receive only. The stock ESP-SDR firmware (`ESPARGOS/esp-sdr`) in
burst mode, protocol version 6, on every chip it supports; its `IQS1`
stream on the ESP32-S3; and the separate `esp32s31-stream` firmware's
`ESR2` stream (protocol 2) on the ESP32-S31, over Ethernet only.

## What these boards are

ESP-SDR is firmware for Espressif's Wi-Fi / Bluetooth / 802.15.4 chips that
reads the radio's own baseband samples and sends them to a host. The chip
becomes a receive-only, zero-IF sampler with 8- or 10-bit components. One
firmware runs as three products, each with its own wire protocol:

| Product | Chips | Samples | Host link | GopherTrunk phase |
| --- | --- | --- | --- | --- |
| Burst capture (text protocol v6) | every supported chip | bursts of up to 16,380 samples, gaps between them | USB serial or UART | 1, 2 |
| Continuous IQ (`IQS1`) | ESP32-S3 | gapless, 15.6–250 kS/s | USB Serial/JTAG | 4 |
| Streaming (`ESR2`, protocol 2) | ESP32-S31 | gapless 8-bit, 4–40 MS/s | Gigabit Ethernet (UDP) | 5 |

### What they receive

**The firmware accepts tuning commands from 100 to 6000 MHz, but the radios
receive about 1.85–2.95 GHz, depending on the chip, plus 5.18 to about
5.95 GHz on the ESP32-C5.** `RANGE?` answers `RANGE 100 6000 1`; upstream
calls these "software attempt limits". The chips' PLLs lock only around their
own bands, and the firmware reports no lock state, so a tune outside them
returns samples as if nothing were wrong. The widely repeated "100 MHz to
6 GHz" figure traces to a Hackaday article of 13 October 2026 that was
corrected the same day. Nothing has been received directly below about
1.77 GHz, at 3050 MHz, at 4500 MHz on the C5, or above about 5.96 GHz. The
only reception below 1.8 GHz on record went through an external converter
(a moRFeus with its LO at 2259.1 MHz moving 90.9 MHz FM to 2350 MHz in front
of an ESP32-S3), which this plan leaves out.

Expected reception is what the firmware's authors measured with a test tone in
October 2026, one board per chip. Other projects measured edges tens of
megahertz different, in both directions.

| Chip | Expected reception, MHz | Burst rates, MS/s | Host link | Notes |
| --- | --- | --- | --- | --- |
| ESP32 | 1850–2850 | 80, 40, 16 | UART only | |
| ESP32-C2 | 1850–2950 (widest) | 80, 40, 16 | UART only | bursts of 8,190 samples |
| ESP32-C3 | 1850–2750 | 80, 40, 16 | USB Serial/JTAG, UART | one outside report says its IQ is not mirrored |
| ESP32-C5 | 2200–2650 and 5180–5800 | 80, 40, 20, 10, 8, 4 | USB Serial/JTAG, UART | the only 5 GHz chip |
| ESP32-C6 | 1950–2850 | 80, 40, 16 | USB Serial/JTAG, UART | |
| ESP32-C61 | 2200–2850 | 80 down to 4 | USB Serial/JTAG, UART | |
| ESP32-H2 | 2300–2650 | 32, 16, 10.667, 6.4 | USB Serial/JTAG, UART | 4–11 MHz bandwidth |
| ESP32-S2 | 1850–2750 | 80, 40, 16 | USB-OTG serial, UART | bursts of 12,284 samples |
| ESP32-S3 | 1850–2750 | 80, 40, 16 | USB Serial/JTAG, UART | also continuous IQ (phase 4) |
| ESP32-S31 | about 2150–2850 | 80 down to 4 | USB Serial/JTAG, UART | also Ethernet streaming (phase 5) |

Other facts the driver is built around:

- **Receiver quality** has been measured with instruments on one ESP32-S3
  only: noise figure about 11 dB; narrowband FM at 12 dB SINAD down to
  −114 dBm at 2350 MHz; hard clipping near −64 dBm at high gain; gain falling
  about 17 dB from 2.2 to 2.64 GHz.
- **Gain** is an index into the chip's PHY gain table, not decibels, and is
  not calibrated. The hardware AGC is built for Wi-Fi packets and does not
  protect the converter from a strong continuous signal.
- **Crystals** are specified at ±10 ppm: ±24 kHz at 2.4 GHz, ±58 kHz at
  5.8 GHz. Measured boards ran from about 1 to 21 ppm. The firmware has no
  frequency correction.
- **The DC spike** sits 35 to 45 dB over the floor.
- **Reduced rates alias.** Below 80 MS/s most chips drop samples with no
  digital filter, so only the analog filter (where the chip has one) protects
  the band.
- **The link is the ceiling.** USB Serial/JTAG has been measured at about
  0.65 MB/s, a UART at 2 Mbaud carries 200 kB/s.

## The plan

Seven phases, one pull request each (revision 3 of the plan, approved
20 December 2026):

1. **Foundation and burst capture** (done, PR #1579): serial-port layer, burst
   protocol, identity and firmware checks, gain / bandwidth / ppm,
   `espsdr probe`, `-espsdr` on `power` and `capture`, this document.
2. **Wide tuning** (done, PR #1582): a 64-bit frequency path through the drivers and the
   one-shot tools (GopherTrunk frequencies were 32-bit Hz, which ends at
   4.29 GHz, below the C5's 5 GHz band), accepted and expected ranges with
   warnings, and `espsdr survey` to map where a given board receives.
3. **Daemon and on-chip spectra** (done, PR #1583): an `sdr.esp_sdr` config section,
   the firmware's on-chip `SPC1` spectra, Spectrum / waterfall and Signal Lab,
   and the 64-bit frequency path through the daemon (its IQ brokers, Spectrum
   API and capture routes; moved here from phase 2, because the board joins
   the daemon in this phase).
4. **ESP32-S3 continuous IQ** (done, PR #1584) as a streaming device (up to 250 kS/s),
   with gap accounting, 1 kHz tuning, spur warnings, `listen` and the
   single-channel decoders on the stream, and `espsdr ppm` to measure a
   board's crystal against a known carrier.
5. **ESP32-S31 streaming over Ethernet** (done, PR #1586): HTTP control, `ESR2` over
   UDP, epoch and position loss accounting, socket buffer sizing, a filter on
   the host below 16 MS/s and from 40 to 20 MS/s, and a check on the stream
   for the firmware builds before 8 November 2026.
6. **Board controls** (done, PR #1587): GPIO outputs (antenna switches), DC
   correction mode, a status view.
7. **(Optional) 2.4 GHz LoRa bandwidths** (this): 203.125 / 406.25 / 812.5 /
   1625 kHz in the LoRa decoder, with the SX1280's reduced-rate rule and its
   long-interleaving header recognised.

Out of scope: any change to GopherTrunk's shared USB layer (so no S31 USB
streaming and no ESP-SDR boards under Android / Termux), external converters
and bands below about 1.8 GHz, and trunking through these boards (every
trunking band GopherTrunk decodes is below that).

## The burst protocol as the driver speaks it

ASCII command lines ending in `\n`, one reply line each; a reply starting
`ERR` is an error (`ERR busy`, `ERR gain`, `ERR capture_timeout`, …). The
firmware ignores empty lines and `\r`, holds a 128-byte line buffer, and
discards a partial line older than 3 s. The first command takes a **lease**
on the board; a command on its other port gets `ERR busy` until `RELEASE` or
5 s of silence.

| Command | Reply | Used for |
| --- | --- | --- |
| `SYNC <nonce>` | the line echoed | finding the reply boundary after open and after a damaged transfer |
| `INFO` | `S3SDR 6 burst 16380` | family, protocol, mode, largest burst |
| `CAPS` | unordered flags | gating every optional command |
| `TRANSPORT?` | `TRANSPORT USB 0` / `TRANSPORT UART <baud>` | the report (needs `UARTBAUD`) |
| `RANGE?` | `RANGE 100 6000 1` | accepted tuning, whole MHz |
| `LIMITS?` | JSON: gain, bandwidth, rates, bits | the device's settings |
| `GAIN?` | `GAIN HARDWARE\|MANUAL <idx> <min> <max> <flag>` | the gain at open |
| `VERSION?` | JSON: revision, build date, profile | the firmware gate |
| `FREQ <MHz>` | `OK …` | tuning |
| `GAIN HARDWARE` / `GAIN MANUAL n` | `OK …` | gain |
| `BANDWIDTH n` | `OK …` | analog filter (0 = widest) |
| `CAP16 n code` / `CAP20 n code` | `DATA <n> <crc32> <µs>` then the payload | one burst |
| `RELEASE` | `OK` | handing the lease back on close |

Rate codes 0–9 are 80, 40, 20, 10, 8, 4, 16, 32, 10.667 and 6.4 MS/s. A
burst's payload is `ceil(n × bits × 2 / 8)` bytes, checked with the zlib
CRC-32. **CAP16** is a signed byte of I then one of −Q (scale 1/128).
**CAP20** packs 20 bits per sample least significant bit first with no
padding, I in bits 0–9 and −Q in bits 10–19, each signed 10-bit (scale 1/512).
The firmware sends **(I, −Q)** on every chip; the driver negates Q back, so a
signal above the tuned frequency comes out at a positive frequency.

## What the driver does

### Connecting (`connect.go`)

GopherTrunk had no serial-port code; `internal/serialport` is new, pure Go
on Linux (termios), macOS (termios, `IOSSIOSPEED` for 2 Mbaud) and Windows
(Win32 comm API), with deadlines, DTR / RTS and a USB VID:PID lookup (sysfs,
the port name on macOS, the registry on Windows). It does not touch
GopherTrunk's USB layer. How a board is started depends on what is behind the
port, which the driver reads from its USB IDs (`-reset` overrides it):

| Port | IDs | On open |
| --- | --- | --- |
| USB-UART bridge (CP210x, CH34x, FTDI, PL2303) | 10c4, 1a86, 0403, 067b | reset pulse: DTR low with RTS high for 100 ms, then both low; tries 2 Mbaud, then 1 Mbaud |
| ESP32-S2 native USB-OTG serial | 303a:0002 | DTR low, then RTS low (reboots it), wait 200 ms |
| USB Serial/JTAG (C3, C5, C6, C61, H2, S3, S31) | 303a:1001 | talk first; only a board that stays silent is reset (DTR falling while RTS is high), then waited for 1.5 s |

Then `SYNC <nonce>` is tried (2 s each, three times, four on USB
Serial/JTAG), and the driver negotiates in order: `INFO`, `CAPS`,
`TRANSPORT?` (if `UARTBAUD`), `RANGE?`, `LIMITS?`, `GAIN?` (if `GAIN`),
`VERSION?` (if `VERSION`). It never sends a command it did not negotiate:
several forks add transmit and memory-write commands.

### Identity and firmware gate

- **Only the stock firmware.** `INFO` must read `<family>SDR 6 burst <n>`.
  Several firmwares look like ESP-SDR boards but speak other protocols
  (eSpDR and esp32-sdr-trx are binary; widscan58 boots silent in a lap-timer
  protocol). A binary firmware never answers `SYNC`; any other `INFO` reply is
  refused with the reply quoted (widscan58 by name).
- **`RXLIMITS` and `TUNEEXT` are required:** without them the board cannot
  report its rates or tune the accepted range.
- **A build of 14 November 2026 or later**, read from `VERSION?`. The capture
  defects fixed up to then: a manual gain that did not take (8 Nov), fixed-point
  IQ on the ESP32 (9 Nov) and a clock stall on the C5 and C61 (14 Nov). A
  board with no `VERSION` is treated as too old. `espsdr probe` reports an old
  board instead of refusing it, so an owner can see it working before
  updating it.

### Samples

Each burst is decoded, conjugated, has **its own mean removed** (the DC
spike; a per-burst mean also follows a gain change), and is mixed by the host
for the part of the tuning the board cannot do:

- **Tuning.** `FREQ` takes whole MHz. The driver sends the nearest whole MHz
  and mixes the remainder (up to ±0.5 MHz) on the host. It tunes anywhere in
  the accepted range (`RANGE?`, 100–6000 MHz on the stock firmware) through
  `sdr.WideTuner` (below). Outside the chip's expected reception (the table
  above) it tunes all the same and logs one warning each time the tuning
  leaves that range, naming the range and `espsdr survey`.
- **ppm.** The firmware has none, so the driver applies `SetPPM` itself: the
  board's LO is taken to run at `MHz × (1 + ppm·10⁻⁶)` and its sample clock at
  `rate × (1 + ppm·10⁻⁶)`, and the whole-MHz choice and the remainder follow.
  Fractions are allowed (`SetPPMFloat`, `Spec.PPM`, `sdr.esp_sdr` `ppm`): at
  2.4 GHz one ppm is 2.4 kHz.
- **Bandwidth.** The narrowest analog filter at or above the sample rate in
  MHz, or the widest above the chip's largest. A rate below 16 MS/s, or one
  wider than its filter, logs one aliasing warning.
- **Gain.** `SetGain(tenths)` selects index `tenths / 10` (`-gain 200` is
  index 20); −1 is the chip's AGC (`GAIN HARDWARE`). An index outside
  `LIMITS?` is refused with the range in the error.
- **Defaults.** Rate: the lowest at or above 16 MS/s, else the highest.
  Burst: the largest power of two the chip takes (8192 on most, 4096 on the
  C2), so power-of-two FFT frames never straddle a gap. Bits: 10 where offered.
- **Stale bursts.** Every setting change closes a channel the burst was
  captured under, so a burst captured before a retune is never delivered
  after it.

### Errors

A burst is tried up to four times. `ERR gain` re-applies the gain;
`ERR capture_timeout` / `_incomplete` / `_overrun` capture again; a payload
with a bad CRC or one that stalls for 1 s is resynchronized with `SYNC` and
captured again (counted as damaged). `ERR busy` (another program holds the
lease) and any other `ERR` end the stream, as does the port going away
(unplugged). `Close` stops the stream, sends `RELEASE` and closes the port.

### 64-bit frequencies

`sdr.Device.SetCenterFreq` takes a `uint32` in Hz, which ends at
4294.967295 MHz. Rather than change that method on every driver, two optional
interfaces carry the rest: `sdr.WideTuner` (`SetCenterFreqHz(uint64)`) and
`sdr.WideFreqRanger` (`FreqRangeHz()`). `sdr.TuneHz` and `sdr.TuneRangeHz` use
them where a driver has them and fall back to the 32-bit methods, refusing a
frequency above 4294.967295 MHz on a driver without them by name. The ESP-SDR
and HackRF drivers implement both (the HackRF's own tuning command was always
64-bit; it now tunes to its 6 GHz). `power`, `capture`, `listen`, the offline
`spectrum` report and capture sidecars (`center_freq_hz`) carry 64-bit Hz.
`power -f` checks the sweep against the device's range before tuning: a
driver without the interfaces is refused above 4294.967295 MHz, one with them
outside its range; a 32-bit driver's own `FreqRange` is not checked, as it was
not before. In the daemon (phase 3) the IQ broker keeps the tuning as 64-bit
Hz (`SetCenterFreqHz`, `CenterFreqHz`), and the Spectrum frames, the device
list, the Spectrum view's tune box and route, and the Signal Lab capture
routes, sidecars and staged captures carry it; `CenterHz` on the broker stays
32-bit for the decoders and reads 0 above 4294.967295 MHz, where no decoder
runs.

### The survey

The firmware accepts every tune in its range and reports no PLL lock, so
where a board receives has to be read from its samples.
`gophertrunk espsdr survey` steps across a range and at each step takes two
looks: tuned to f, then to f + Δ (Δ an eighth of the sample rate in whole MHz,
at least 1; below f at the top of the range). Each look is a Hann-windowed
1024-point power spectrum averaged over a few bursts. Each spectrum is taken
over its median (the floor), what lies below is set to zero and so are the
bins around DC, and the two are cross-correlated over shifts up to 2Δ:

- **follows:** the best agreement (at least 0.5) is at the tune's shift,
  within two bins: what is on the air moved with the tune, so the board
  receives there;
- **stuck:** the best agreement is at no shift: the spectrum stayed put, as
  it does when the LO stays where it last locked;
- **quiet:** nothing stands 6 dB over the floor, so the step cannot be judged;
- **unclear:** something is there but agrees best at neither shift;
- **refused:** the firmware answered `ERR` to the tune or the capture.

It prints a line per step and a summary of where the spectrum followed the
tune beside the chip's expected reception; `-out` writes a CSV. The limits are
the method's: a band with nothing on the air in it is quiet (a Wi-Fi router or
a signal generator near the board gives it something to see); a spur of the
board's own, fixed in its baseband, that outweighs everything on the air reads
as stuck where the board does receive (each step's peak offset and both
agreement figures are reported to tell the two apart); a signal wider than
half the window becomes the floor; and an edge is known to within a step,
the top edge's own step reading stuck because its second look is past the
edge. What the stock firmware's LO does after a failed lock is not known
(another firmware keeps the previous LO): a fake board that keeps the
previous LO is what the tests use.

### In the daemon

`sdr.esp_sdr` lists boards by serial port (`config.ESPSDRConfig`). Each one
opens in the SDR pool **dedicated**: its IQ arrives in bursts with gaps
between them, which no decoder, scanner, hunt or voice chain can use, so no
by-role consumer may take it, and validation refuses a serial that an
`sdr.devices` entry or a decoder section names. A board with no
`sample_rate` keeps the rate it opened at (`sdr.Hint.OwnRate`; no chip has
`sdr.sample_rate`'s 2.4 MS/s), `sdr.input_sample_rate`'s decimator and
`baseband.record` skip it (`sdr.BurstDevice`), `center_freq_hz` tunes it at
start-up through its broker, and an empty `gain` leaves the board's own (a
chip with no hardware AGC refuses `auto`). Listening, the audio mixer and
the symbol panels refuse it with the reason; the Spectrum view and Signal Lab
reach it through the viewer pump like any idle SDR.

A board whose `sample_rate` is one of the ESP32-S3's stream rates (15625,
31250, 62500, 125000, 250000) opens streaming instead (below). It is still
dedicated, but nothing about it is a burst any more (`BurstSamples` is 0, so
`sdr.IsBurstDevice` is false): listening, the mixer, the symbol panels,
`baseband.record` and Signal Lab treat it as any SDR, and validation lets a
single-channel decoder section (APRS, M17, …) name its serial. Another chip,
or an S3 on its UART, refuses the rate, and the pool leaves the board out
with the driver's reason in the log. A decoder that finds its SDR still
delivering bursts does not start (`runSingleChannelDecoder`, the last guard).
The `ppm` rides the driver spec, not the pool hint, because the pool applies
a hint's ppm in whole ppm.

### On-chip spectra

Firmware that advertises `SPEC SPECN SPECCAPS` computes spectra itself. The
facts the driver relies on, from upstream `docs/spectrum.md` and the
firmware's `spectrum.c` / `spectrum_math.h`:

- `SPECINFO?` answers `SPECINFO` and JSON: `continuous`, `transports`, and
  `profiles` of `[rate_hz, rate_code, fft_bins, stride, units_per_frame,
  continuous]`, the sixth field optional (a five-field profile takes the top
  level's). The reply describes the connection it was asked on: a C6 offers
  continuous 256-bin spectra on native USB and snapshots over a UART; S3
  spectra need native USB. It can run to about 1 KiB, so the client's longest
  reply line is now 8 KiB.
- `SPEC 0 <stride> <units> 0 <rate_code> <bins>` runs until any byte arrives
  (the driver sends `\n`); 0 is the mean detector. The firmware refuses a
  stride other than 1 or more than 8 units. It answers
  `SPEC <bins> <rate_hz> <bins> <MHz>`, then binary frames.
- `SPC1` frame: the marker, sequence (u32), first sample index (u64), samples
  spanned (u32), FFTs (u16), flags (bit 0 max-hold, 1 skipped work, 2 an
  earlier frame dropped, 3 gaps between FFTs), gain byte, drop count (u16),
  log₂ bins, the dB step (2), one byte per bin in natural FFT order, and a
  CRC-32 over all of it; little-endian. A record whose length, marker bytes
  or CRC do not check is skipped a byte at a time.
- A code is `20·log10` of the bin's power, so code / 2 is `10·log10|X|²`, with
  `X = FFT(IQ10 · 64 · w) / n`, `w` the periodic Hann window, on the samples
  as the board holds them (Q not negated), clamped to 0..255.
- `SPECEND` and twelve numbers end a run: status (0 normal), detail, units,
  pairs, elapsed µs, latest lateness, longest work, frames, drops, abandoned
  work, FFTs, stopped by host. An end report inside a frame's span means the
  frame was cut short. When the end cannot be found the stream's boundary is
  unknown; the driver resynchronizes with `SYNC` and treats a failure as a
  board to reopen.

On the host, GopherTrunk's sample is the board's with Q negated, so host bin
k is board bin −k: `SpectrumFrame.PowerDB` mirrors the bins, puts DC in the
middle and maps a code to what `spectrum.PowerDB` computes from the same
samples: `code/2 + 10·log10(8 / (3·2³⁰))` dB (a full-scale tone reads
−1.76 dB on both). A run gives the serial line back for every command:
retuning, gain, rate or ppm stop it, send the command and start it again
(frames carry the LO of their own run, in whole megahertz with the crystal
error applied, so a view shows where its bins are); an IQ stream pauses it
until the stream ends; a run the board ends on its own is started again,
three times in ten seconds at most. Several Spectrum views share one run; the
board computes one size at a time, so a view at another size is refused while
it runs. The frames that arrive between two display frames are averaged in
power, weighted by their FFT counts (a board can send hundreds a second).

The Spectrum view uses the board's FFT when the board offers the view's size
(2048) at its current rate and no IQ stream holds the board; otherwise it
computes from the bursts and refuses an FFT longer than a burst (every
chip's burst is at least 4096 samples). `spectrum: bursts` keeps a board on
the bursts. Max-hold and the statistics records (`SPS1`, parsed) are not
requested.

### Signal Lab

A capture of a board records whole bursts back to back for the seconds asked,
counted on the clock: the board delivers a small share of its rate, so a
count of samples would never be reached. The full band only: a slice's
filter would run across the joins. The sidecar and the staged capture carry
`burst_samples`; the run, identify and wideband routes refuse such a capture,
which is for levels and carriers, downloaded. A capture pauses on-chip spectra
for its length.

### The ESP32-S3 stream (`IQS1`)

The S3 firmware streams gapless, decimated IQ over its native USB port. The
facts the driver relies on, from upstream `docs/iq-stream.md`, the firmware's
`receiver.c` / `ring_capture.c` and esp-sdr-bridge's measurements:

- `IQS <ms> <dec> <bits> <rate_code> [shift] [mode]`: the decimation is a
  power of two from 64 to 1024, bits 4, 8 or 16, the shift at most 24
  (default `15 − bits`, 0 for 16 bits), mode 0 or 2. Only ring rate code 6
  (16 MS/s) is practical (about 12 cycles per input pair on a 240 MHz core),
  so the output rates are 15.625, 31.25, 62.5, 125 and 250 kS/s. `ms` 0 runs
  until any byte arrives from the host, or until output has been blocked
  for 2 s. Anywhere but native USB the answer is `ERR transport`.
- The start line is `IQS <ring_rate_hz> <dec> <bits> <shift> <mode> <MHz>`
  (the first field is the ring's rate, 16000000). The end is `IQSEND` and the
  twelve fields of `SPECEND`.
- An `IQS1` frame: the marker, sequence (u32, from 0 a run, not advanced by a
  dropped frame), first sample index (u64, need not start at 0), samples
  (u16), bits, flags (bit 0 a gap before it, bit 1 frames dropped before it),
  decimation (u16), the gain byte (the ring word >> 20), the shift, then up to
  1024 bytes of interleaved I, Q (int8 or int16; 4 bits: I in the low nibble,
  Q in the high, both signed) and a CRC-32 over the header and payload;
  little-endian.
- The filter's output is the 10-bit sample × 32, so full scale is
  `16384 >> shift` and one count is worth `2^shift / 16384` of the ±1 a CAP20
  burst is scaled to. The board sends (I, −Q), as in a burst; the driver
  negates Q.
- Mode 2 multiplies the ring by `j^n` (+fs/4) before the filter, with the LO
  tuned a quarter of the ring rate (4 MHz) below the centre, so the board's
  DC and LO leakage fall outside the output band. The driver always uses it
  and so removes no DC.
- `FOFS <kHz>` (−1000 to 1000) offsets the PLL from the next `FREQ`, giving
  1 kHz steps. Neither `FOFS` nor `IQS` is in `CAPS`; both are S3-only and in
  every build since 2 October 2026, before the 14 November minimum. The board
  keeps `FOFS` until it reboots, whatever program set it.

What the driver does with them:

- **Stream mode is a rate.** `SetSampleRate` with a stream rate puts an S3 on
  its native USB port into stream mode; every other board refuses it with
  the reason. Switching between bursts and the stream while `StreamIQ` runs
  is refused. 250 kS/s streams 8-bit samples, the lower rates 16-bit: 16-bit
  at 250 kS/s was measured to deliver only about 80 % of its samples, and
  8-bit at 250 kS/s and 16-bit at 125 kS/s to be gapless (60 s runs).
- **Tuning.** The LO goes to `centre/(1 + ppm·10⁻⁶) − 4 MHz` in whole MHz
  (`FREQ`) plus kilohertz (`FOFS`), and the host mixes the rest (under
  500 Hz) with a phase that follows the board's sample index, so the mix is
  continuous across frames and gaps. The first tune of a session always
  sends `FOFS`, since another program may have left one set; an S3 taking
  bursts sends `FOFS 0` once for the same reason, and no other chip is ever
  sent it.
- **Spurs.** With the LO on a multiple of 20 MHz a PLL spur hump sits at the
  band's centre (seen at 2.2–2.4 GHz), and the crystal's harmonics sit at
  multiples of 40 MHz (2400, 2440, 2480 MHz). Mode 2 pins the band's centre
  to the LO plus 4 MHz, so the LO cannot be moved off the grid without
  moving the band: the driver keeps the quarter-rate mode (DC out of band)
  and warns when the LO is within 250 kHz of the grid or a harmonic falls in
  the band, once each time the warning changes.
- **Gaps.** A jump in the sample index is samples the board lost (abandoned
  work, a dropped frame) or a frame damaged on the line. The driver delivers
  what came before the jump, counts the samples lost and the gap
  (`StreamStats`) and calls `sdr.NotifyIQDrop`, so a chunk never spans a gap.
  Chunks are about 20 ms; when the consumer falls more than 24 behind, the
  newest is dropped and counted.
- **Settings.** Every command stops the run (any byte, then `IQSEND`, or
  `SYNC` when the end is lost), is sent, and starts it again with the new
  settings: a retune costs a gap of about the 80 ms the bridge measured. A
  run the board ends on its own is started again, three times in ten
  seconds at most. `ERR gain` re-applies the gain once. On-chip spectra pause
  while the stream runs, as for bursts.
- **The crystal.** The bridge measured one S3 at about 1 ppm with a ±0.1 ppm
  sawtooth from `FOFS`'s 1 kHz steps. `espsdr ppm` measures a board against a
  carrier of known frequency: it tunes the stream 31.25 kHz below the
  carrier (bursts 1 MHz below, on another chip), takes a coarse peak from an
  averaged spectrum, then the median phase advance between 10 ms blocks
  mixed down by it (a gap spoils one step only), and reports the board's
  whole error with a standard error; a carrier under 15 dB over the noise is
  refused rather than read.

8 bits a component leave about 48 dB between full scale and one count, and
the usable band is about ±100 kHz at 250 kS/s (the filter's edge).

### The ESP32-S31 stream over Ethernet (`ESR2`)

The S31 runs a separate firmware build, `esp32s31-stream`, which speaks
neither the burst protocol nor `IQS1`. The facts the driver relies on, from
upstream `docs/s31-streaming.md`, the firmware's `streaming/control.c`,
`network.c` and `receiver.c`, and SoapyESPSDR's transport:

- **Control** is `POST /api/rx` with a JSON body of 1 to 511 bytes; any other
  size is HTTP 400 with the plain text `Invalid request size`, and a refusal
  is HTTP 400 with `{"error": …}`. The operations are `status`, `configure`,
  `start` (with the UDP `port`) and `stop`; every one but `status` takes
  settings: `frequency` (2150 to 2800 MHz in whole MHz), `rate` (4, 8, 16, 20
  or 40 MS/s), `gain` (an index up to the status's `gain_max`), `agc`,
  `dc_correction` and `bandwidth` (0 to follow the rate, else 13 to 54 MHz).
  Numbers must be whole; keys the firmware does not know are ignored.
- **Status** names the product (`ESP-SDR RX`), protocol 2, the transport
  that owns the receiver (`idle`, `ethernet` or `usb`), the epoch, every
  setting, the board's own drop counters (`capture_drops`,
  `capture_overruns`, `ring_drops`, `transport_drops`), its IP address and
  its Ethernet link speed. It reports no firmware version.
- **The stream** goes to the address the `start` request came from, at the
  `port` it names, from source port 54609. Each UDP datagram is 1376 bytes:
  `ESR2`, version 2, 8 bits, the epoch (u32), the rate (u32), the position of
  its first sample in the epoch (u64), the board's clock in microseconds at
  that sample (u64), then 672 int8 (I, Q) pairs, little-endian. The pairs are
  true I + jQ (no negation, unlike a burst or `IQS1`); full scale is 128.
- **Epochs.** Every `configure`, `start` or `stop` begins a new epoch with
  positions from 0, and the board begins one on its own when its receive
  calibration goes stale. The clock field is the start of the epoch plus the
  position at the rate, so the time between two epochs can be read from it.
- **Refusals that matter:** `Receiver is owned by the other transport` (a
  program streams over USB), and `Invalid UDP destination`, which the board
  returns when its ARP cache does not hold the host yet; the refusal itself
  sends an ARP request.
- **Rates.** The converter's samples reach memory through a parallel port
  clocked off 80 MHz; the lower rates take every n-th sample with no digital
  filter, and the analog filter is at least 13 MHz wide, so 4 and 8 MS/s
  alias. Only 8-bit samples are offered.
- **Firmware before 8 November 2026** (upstream issue #21, commits ddc31f9
  and 89193f1) misplaced part of each DMA block by one ring lap with every
  drop counter at zero; 89193f1 also stopped the PHY's packet-search
  watchdog, which held I and Q still for about 1.7 µs every 139 ms. Since the
  firmware reports no version, the host has to look at the samples.

What the driver does with them (`s31.go`, `s31_stream.go`, `s31_check.go`,
`s31_halfband.go`):

- **Opening** reads the status and changes nothing: the board keeps its
  rate, frequency and gain until a stream starts. A board that names another
  product is warned about, one that speaks another protocol refused. The
  serial is `espsdr:` and the host (its port when not 80).
- **Rates.** GopherTrunk takes at most 20 MS/s. 16 and 20 MS/s stream as
  they are. A lower rate is filtered down on the host from the first of 16
  or 20 MS/s it divides when the link carries that (4 and 8 MS/s therefore
  come from 16), because the firmware's own 4 and 8 alias; the firmware's 4
  and 8 are used as they are only on a link that carries nothing faster,
  with one warning. A board found at 40 MS/s is delivered at 20, filtered
  down; `board_rate` (or `Spec.BoardRate`) pins the board's rate. Halving
  steps use a 39-tap half-band filter (Kaiser β 6, flat over the inner 80 %
  of each output band), cascaded for 4 and 8; other ratios use the general
  polyphase filter (Kaiser β 8). 40 to 20 MS/s costs about 12 µs a packet on
  a 2.1 GHz server core, against 16.8 µs of real time; 16 to 4 about 13 µs
  against 42.
- **Tuning.** The board tunes whole MHz; the driver picks the nearest within
  2150 to 2800 MHz (after the crystal's ppm) and mixes the rest, up to half a
  MHz, on the host with a phase taken from the packet's position, so the mix
  runs on across packets and losses. The residual must stay within 0.45 of
  the delivered rate, which is why nothing below 1.25 MS/s is offered. A
  retune within the same MHz sends nothing to the board.
- **Gain:** −1 is the AGC (`agc: 1`), anything else index `tenths / 10`
  with `agc: 0`, refused above `gain_max`.
- **DC.** The firmware calibrates its DC at each start in manual gain; the
  host removes what is left with a 10 Hz one-pole tracker, started from the
  first packet's mean and again at each epoch.
- **Starting.** The driver asks for the status, refuses a stream the link
  cannot carry (more than 95 % of the link: 1442 bytes on the wire a packet,
  so 40 MS/s needs about 687 Mbit/s and a 100 Mbit/s link carries about
  5.8 MS/s) and one another program owns over USB, opens a UDP port, asks
  the system for a 32 MiB receive buffer and warns (with the Linux sysctl)
  when what it grants holds less than 20 ms, then sends `start` with every
  setting and the port, retrying `Invalid UDP destination` three times.
- **Settings while streaming** go out as one `configure`. While a request of
  the driver's own is in flight, packets of any other epoch are dropped; a
  newer epoch the driver did not ask for is the board's own restart (or
  another client's change): its lost time is read from the board's clock
  and counted, and settings another client changed are put back.
- **Loss.** Within an epoch a position that jumps forward is board samples
  lost (on the board or the network), counted with the gap and reported
  through `sdr.NotifyIQDrop`; a position that goes back is a duplicate and
  an older epoch is stale, both dropped and counted (`StreamStats`). Chunks
  of 5 ms are delivered; 400 ms may wait for the consumer before the newest
  is dropped and counted. The reader takes 32 packets a batch from a pool of
  256 batches, so a slow consumer costs counted drops, never a blocked
  socket.
- **Stalls.** After 1.5 s with no packet the driver asks for the status: the
  receiver gone to USB is an error, an idle or restarted board is started
  again (three times in 30 s at most), and nothing ever arriving gets a hint
  about a firewall in front of UDP. A board that does not answer for 10 s
  ends the stream with an error. The stalled time is counted as lost.
- **The check for old firmware** runs on the first second of each stream
  at 16 MS/s or more (`StreamCheck`): it looks for one I/Q value held for at
  least 60 % of 1.7 µs (8 samples or more, values at the converter's limit
  excluded) three times or more, and reports `old-firmware` with a warning
  naming the minimum build. Where chance could produce such holds (a
  repeating signal, too few samples in a hold below 16 MS/s) the verdict is
  `inconclusive`. It detects the watchdog's hold, which the same fix
  removed, not the misplaced samples themselves.
- **In the daemon** a board with a `host` opens dedicated like every other
  board; a single-channel decoder that names its serial may use it, as the
  Spectrum view, Signal Lab and Listen may.

### Board controls

The facts the driver relies on, from upstream `docs/rx-controls.md`,
`docs/protocol.md` and the firmware's `main/common/burst_gpio.c` and
`streaming/control.c`:

- **GPIO outputs** are a burst-firmware feature on every chip, advertised by
  `GPIO` in `CAPS?`. `GPIO?` answers one line with each spare pin and its
  state, in pin order (`GPIO 0:Z 1:Z 2:Z 3:0 4:Z 14:1`; a chip with no spare
  pin answers `GPIO` alone). `GPIO <pin> <Z|0|1>` sets one and answers
  `OK GPIO <pin> <state>`; a malformed command is `ERR gpio_args` and a
  failed drive `ERR gpio_io`. The firmware compares the command with its
  canonical form, so the driver sends exactly that: a decimal pin with no
  leading zero, an upper-case `Z`, single spaces. Every pin is `Z` after the
  chip starts; a setting outlives a retune and the host closing the port,
  and is lost when the chip restarts.
- **Applied at every open.** Opening the port of a board behind a USB-UART
  bridge (or an ESP32-S2) restarts it, so the driver sends the configured
  states each time it opens a board, after `GPIO?`: `gpio` in an
  `sdr.esp_sdr` entry (`["4=1", "14=0"]`; states `Z`/`off`, `0`/`low`,
  `1`/`high`), or `-gpio` on `power`, `capture` and `listen`. A pin the
  board does not offer is an error that names the ones it does, and so is a
  setting for firmware with no GPIO. While a stream or a spectrum run holds
  the line, a change from the API pauses it the way a retune does
  (`SetGPIO`), because the firmware reads commands only between them.
- **The S31 streaming firmware has no GPIO** (no such operation in its
  control code), so `gpio` on an entry with a `host` is refused by the
  config check, and `-gpio` with an address by the tools.
- **DC correction** is the S31's `dc_correction` setting (default on): an
  analog calibration the firmware runs whenever reception starts under a
  manual gain. `dc_correction` in an entry with a `host` sends it with every
  start and puts it back if another client changed it, like the other
  settings. Its status reply carries the offsets the last run measured
  (`dc_before_i/q`, `dc_after_i/q`, in 8-bit sample units) and its steps,
  shown in the status view. The burst firmware has no such setting (bursts
  remove their own mean) and the S3 stream keeps DC out of its band with
  an fs/4 shift, so `dc_correction` on a serial board is refused.
- **The gain each frame was taken at.** Bits 20 to 27 of each captured
  sample word hold the gain index in force; the firmware copies it into
  every `IQS1` frame (byte 22) and `SPC1` spectrum frame (byte 23). The
  driver keeps the last one, so the status shows what the AGC chose. Bursts
  do not carry it.
- **The status view** (`espsdr.Status`, from `Device.Report` and
  `NetDevice.Report`) is what the board reported, the settings in force,
  the GPIO pins, and its bursts' or stream's counters; for an S31 it asks
  the board for its status reply as well (link, owner and epoch, drop
  counters, DC calibration), and says why when the board does not answer.
  The driver implements two optional interfaces from `internal/sdr`,
  `sdr.StatusReporter` and `sdr.GPIOController`, which the API finds through
  any wrapper with `sdr.Extension`. `GET /api/v1/devices/{serial}/status`
  serves the status; `POST /api/v1/devices/{serial}/gpio` drives one pin
  (`{"pin": 4, "state": "1"}`, a mutation behind `api.auth` like the
  others); the web console's Devices page shows the status in an ESP-SDR
  board's detail, with Z / 0 / 1 buttons for an operator who may write. A
  pin driven there lasts until the board is next opened.

### LoRa at 2.4 GHz

A board on a continuous stream feeds `lora.channels` like any SDR; this
phase gives the decoder the 2.4 GHz air format, from Semtech's SX1280 /
SX1281 datasheet (Rev 3.2, March 2020):

- **Bandwidths** (Table 14-48): 1625.0, 812.5, 406.25 and 203.125 kHz, the
  chip's 52 MHz crystal over 32, 64, 128 and 256; the datasheet's own names
  (`LORA_BW_1600` / `800` / `400` / `200`) and many other sources round
  them. The modem runs at bandwidth × oversample, so a rounded value moves
  the chirp rate: 812000 for 812500 decodes nothing (measured on the fake
  S31, 835 frames and no CRC passed). `lora.Snap2G4` takes a value within
  2 % of one of the four for that one, and the daemon says so in a start-up
  warning.
- **Reduced rate** (low data rate optimisation). The SX1280 has no setting
  for it. Its time-on-air formula (section 7.4.4.1) counts payload symbols
  at 4·SF bits for SF5 to SF10 and 4·(SF−2) "if SF > SF10", at every
  bandwidth, and section 6.2.7.2 relaxes the frequency drift it tolerates
  16-fold "in SF11 & SF12". So the SX1280 sends SF11 and SF12 at the reduced
  rate whatever the symbol time, where the sub-GHz rule (a symbol of 16 ms
  or more) leaves it off for SF11 at all four bandwidths and SF12 at all
  but 203.125 kHz. `AutoLDRO` applies the rule of the family the bandwidth
  names (no sub-GHz chip offers these bandwidths). RadioLib's SX128x
  time-on-air code forces the same for SF > 10, citing the same section, so
  it is not an independent source; no capture confirms it.
- **Long interleaving** (Table 14-49): coding-rate codes 5, 6 and 7 are
  4/5, 4/6 and 4/8 with "a new interleaving scheme ... The FEC has been
  kept the same", and the code is "signaled in header. Previously, only
  values 0x0 to 0x4 were valid." Semtech does not document that
  interleaver, so `ParseHeader` marks a header whose checksum passes with
  one of those codes (`Header.LongInterleaving`) and the frame is counted,
  logged once per sub-channel as a warning, and not decoded. Whether a real
  long-interleaving frame's header block is laid out as the legacy one is
  not known.
- **Carrier offset.** The SX1280 tolerates ±25 % of the bandwidth (section
  6.2.7.1); the decoder's sync reads ±BW/4 as well (half the SFD's bin,
  centred). A board's ±10 ppm crystal is ±24 kHz at 2.4 GHz, inside even
  203.125 kHz's ±50 kHz.
- **Sync word**: the SX1280's default registers (0x944 = 0x14, 0x945 =
  0x24) are the sub-GHz private 0x12 in the same nibble layout, so
  `sync_word: 0x12` applies.
- **Not covered**: SF5 and SF6 (a different preamble and header layout,
  and GopherTrunk's decoder starts at SF7; `lora.channels` refuses them),
  the implicit header, and the chip's FLRC, GFSK and Bluetooth modes.

Which boards can carry it: an S31, at any whole fraction of 16 or 20 MS/s
from 1.25 MS/s above bandwidth × oversample (2 MS/s for 812.5 kHz, 4 MS/s
for 1625 kHz); an S3's 250 kS/s stream only 203.125 kHz at oversample 1,
with the signal across the stream's whole usable band (about ±100 kHz),
so marginal; a burst board not at all (`runSingleChannelDecoder` refuses
one for every decoder).

Measuring this phase's receiver turned up three defects that were not
specific to 2.4 GHz, fixed in their own commits: the receiver was built for
`sdr.sample_rate` instead of its SDR's own rate (the #1316 defect); frames
that started between two chips often failed to sync (35 of 144 on a
125 kHz grid at 14 to 34 dB SNR); and the preamble search computed one FFT
per chip, which made the receiver 14 times slower than real time at
125 kHz with the spreading factor detected and 107 times at 812.5 kHz
(now 0.06 and 0.2 times).

## The tools

- `gophertrunk espsdr list` names the USB serial ports and what is behind them,
  without opening any (opening a port behind a bridge can reset its board).
- `gophertrunk espsdr probe -port <port>` reports the board, its firmware, its
  capabilities and limits, whether it can stream (and why not), and takes one
  test burst (`-freq 0` skips it). `-stream 5s` then runs an S3's stream and
  reports the samples that arrived, those lost on the board or the line, the
  host's drops, damaged frames and restarts.
- `gophertrunk espsdr probe -host <address>` reports an ESP32-S31 on the
  network: its status (link speed and what it carries, the transport that
  owns the receiver, tuning, rate, gain, bandwidth, DC calibration, the
  board's drop counters), then runs a test stream (2 s by default, at
  16 MS/s on a Gigabit link and 4 MS/s on a slower one; `-rate`, `-freq`,
  `-gain`, `-stream`) and reports what arrived, what was lost and where, the
  level, the share of samples at the converter's limit and the check for old
  firmware, whose verdict `old-firmware` exits 1.
- `gophertrunk espsdr ppm -port <port> -carrier 2412.5M` measures the
  crystal (above) and prints the `ppm:` line for the board's entry.
- `gophertrunk espsdr status -port <port>` (or `-host <address>`) opens a
  board, prints its status (`-json`: the API's shape) and closes it; asking
  an S31 changes nothing on it. A board the daemon holds is busy here: its
  status is on the Devices page.
- `gophertrunk espsdr gpio -port <port> [4=1 14=0 …]` lists the board's
  GPIO pins, or drives the ones named and lists them again. On a board that
  restarts when its port opens, the setting does not outlast the next
  program to open it, which is why `gpio` and `-gpio` exist.
- `-gpio 4=1,14=0` on `power`, `capture` and `listen` drives the pins when
  the board opens; without `-espsdr <port>` it is refused, not ignored.
- `gophertrunk espsdr survey -port <port>` maps where the board receives
  (above). Defaults: the whole accepted range in 10 MHz steps, the board's
  default rate, the chip's AGC, 2 bursts a look. Over USB Serial/JTAG a step
  takes about four bursts, a fraction of a second; the full range at 10 MHz is
  591 steps, so `-from` / `-to` around the bands of interest are quicker.
  Ctrl-C keeps the steps measured.
- `gophertrunk power -espsdr <port>` sweeps, for example
  `-f 2400M:2484M:100k`. Without `-rate` it uses the board's default rate.
  A plan whose FFT is longer than a burst is refused with the bin width that
  fits. Each hop averages far fewer samples than real time gives; the note
  says so and the CSV's `samples` column has each hop's count.
- `gophertrunk listen -espsdr <port> -f 2350.5M` plays an S3's stream, at
  250 kS/s unless `-rate` names another stream rate; a board that cannot
  stream, or a burst rate, is refused.
- `-espsdr <address>` (an IPv4 address with an optional HTTP port, or
  `http://` and a host name) on `power`, `capture` and `listen` streams from
  an ESP32-S31 instead of a serial board. Without a rate `power` and
  `capture` take the rate the board is set to (20 MS/s from a board at 40)
  and `listen` takes 4 MS/s; the S31 streams like any SDR, so nothing is
  refused for gaps.
- `-ppm` on `power`, `capture` and `listen` takes a fraction on a driver that
  does (an ESP-SDR board); a driver that takes whole ppm refuses one.
- `gophertrunk capture -espsdr <port>` writes the bursts back to back. The
  file is not a continuous recording: the sidecar's `burst_samples` says how
  long each burst is. Without `-seconds` it records 64 bursts; filtering
  options (`-bandwidth`, `-decimate`, `-centers`, `-bundle`) are refused,
  because a filter run across a gap smears one burst into the next. The
  recording ends with an error if the board sends nothing for 30 s.

What bursts cost: GopherTrunk's default burst of 8192 10-bit samples is
20,480 bytes, about 0.10 s at 2 Mbaud, 0.20 s at 1 Mbaud and about 31 ms over
USB Serial/JTAG, for 512 µs of signal at 16 MS/s. A burst board measures
levels and finds carriers; it cannot feed a decoder. An S3 at a stream rate
records, sweeps and captures continuously like any SDR, and so does an S31
on the network, at up to 20 MS/s.

## Tests

- **Literal vectors** (`protocol_test.go`): CAP16 and CAP20 samples worked out
  by hand from the documented packing, the CRC-32 of 40,950 zero bytes
  (`ac7cc730`, checked against Python's zlib), and stock reply lines for every
  parser.
- **A fake board** (`espsdrtest`): an in-memory serial line that answers the
  protocol as the stock firmware does, with its own encoder (it does not
  import the driver), a tone on the air, a DC offset, a crystal error, and
  faults on request (bad CRC, a stalled payload, `ERR` replies, a silent
  USB Serial/JTAG board, a bridge at the wrong baud). It fails a test on any
  line it does not understand.
- **Each correction fails its test when removed:** without the Q negation, the
  DC removal, the host mix or the stale-burst check, a test fails (checked by
  removing each).
- **The commands:** `power -espsdr` sweeps the fake board and finds its tone in
  the right bin, at 2.4 GHz and at 5.8 GHz on a fake C5; `capture`'s stall
  timeout and burst settings; `probe` on a board that is too old; `survey`'s
  output and CSV.
- **Wide tuning:** a C5 tuned to 5805.25 MHz is sent `FREQ 5805` and its tone
  lands at DC; the out-of-band warning fires once per excursion; the HackRF's
  tuning command for 5805.25 MHz is pinned byte for byte; `power`, `capture`,
  `listen` and `spectrum` carry frequencies above 4294.967295 MHz.
- **The survey** on a fake board whose PLL locks only at 1850–2750 MHz (it
  keeps the previous LO outside, the fake's `Lock`) with tones at irregular
  spacing: follows inside, stuck outside and at the top edge's step; quiet on
  noise alone; a refused step; the second look below at the top of the range;
  a cancel keeps the steps measured. The verdict rule is pinned on hand-built
  spectra, a wide signal included. Swapping the looks at the top or widening
  the shift tolerance fails a test (checked).
- **On-chip spectra:** `SPECINFO` replies (the upstream document's example,
  five-field and boolean profiles, refusals); `SPC1` / `SPS1` / `SPECEND`
  fed in any pieces, with noise, a damaged frame, a frame cut short and a
  frame of another size; the bin mirror and dB mapping on literal codes. The
  fake board computes its spectra as the firmware does (its own FFT, the
  periodic Hann window scaled to 32767, the shift, the 20·log10 code) from
  the same air as its bursts, and an on-chip spectrum of two tones matches
  `spectrum.PowerDB` of a burst bin for bin within 0.6 dB (a wrong mirror or a
  1 dB offset fails it, checked). Retune / ppm / gain restart the run; a rate
  without the size ends the stream; an IQ stream pauses and resumes it; a
  damaged frame is skipped, a lost `SPECEND` resynchronized, a run the board
  ends restarted up to the limit.
- **The daemon:** a board opens dedicated at its own rate, tuned to
  `center_freq_hz` (5805 MHz too), unwrapped by the input decimator; a gain
  index reaches it and an empty gain sends none; the pool gate registers the
  driver from `sdr.esp_sdr` alone; validation of every field and serial
  clash. The Spectrum provider takes 2048 bins from the board's FFT with no
  bursts, shares the run between views and refuses another size; takes 128
  from bursts; refuses 16384 and listening; a Signal Lab capture of one second
  writes whole bursts, pauses the on-chip view and lets it resume.
- **The S3 stream:** literal `IQS1` frames worked out by hand at 4, 8 and 16
  bits (the Q negation and the scale), the start line, the tuning arithmetic
  (`FREQ`, `FOFS` and the host's remainder, a fractional ppm, an LO past the
  top of the range), the spur notes, and the decoder fed in pieces with
  noise, a damaged frame, a frame of another format and a frame cut short. The fake board streams paced frames from
  the same air as its bursts, quarter-rate offset included, with dropped and
  damaged frames, runs it ends itself and lost ends on request: a tone lands
  where it is on the air to well under a hertz and its phase runs on across
  frames; a 125 kS/s run is 16-bit at the right level; gaps are counted from
  the index and reported as IQ drops; a retune, a rate change and a run the
  board ends restart it; a UART, a C6 and a mode switch under a running
  stream are refused; `Close` ends it. Without the Q negation, with the host
  mix restarted each frame, with `FOFS` never sent or with the 16-bit scale
  halved, a test fails (checked). `espsdr ppm` recovers the fake board's
  crystal on the stream (to 0.02 ppm, whatever correction it was opened
  with) and on a C6's bursts, and refuses an absent or far-off carrier;
  flipping the correction's sign or dropping the SNR check fails a test
  (checked). `probe -stream` reports a dropped frame as one gap. `listen
  -espsdr` plays a 1 kHz tone from the stream; the daemon feeds a
  single-channel decoder from a board at 250 kS/s and refuses one on a burst
  board; validation takes stream rates, fractional ppm and a decoder on a
  streaming board.
- **The S31 stream:** a literal `ESR2` header worked out by hand; the link
  arithmetic (1442 bytes a packet on the wire, 686.7 Mbit/s at 40 MS/s,
  5.8 MS/s on 100 Mbit/s); addresses and serials; the rate plan, link speed
  included. A fake board (`espsdrtest.S31Board`, its own encoder, no import
  of the driver) answers `/api/rx` as the firmware does, refusing what the
  firmware refuses and failing a test on any key or operation it does not
  know, and streams paced packets from the same air (a tone, noise, a DC
  offset, a crystal error) with faults on request: dropped, duplicated,
  stale and malformed packets, a restart of its own with a gap on its clock,
  a change by another client, a board that stops, ARP misses, a USB owner, a
  100 Mbit/s link and the old firmware's holds. Against it: a tone lands
  where it is on the air, the DC is gone and the start carries only what the
  firmware takes; ppm moves the tone right; every kind of loss is counted
  as such; a retune loses nothing and one within the MHz sends nothing; a
  restart of the board's own costs exactly its gap (to tens of samples); a
  changed setting is put back; a stopped board is started again; an ARP
  miss is retried; a slow link and a USB owner are refused with the reason;
  a 40 MS/s board folds less than −40 dB into its 20 MS/s, and so does
  4 MS/s filtered from 16, while the firmware's own 4 MS/s on a 100 Mbit/s
  link aliases and is warned about once; the half-band filter matches a
  direct convolution in any chunking; the check flags the old firmware's
  holds, passes noise and rail clipping and is inconclusive at 4 MS/s.
  Without the filter, the rail exclusion, or with a retune taken for the
  board's own restart, a test fails (checked); `power` at 4 MS/s found the
  aliasing before the filter below 16 MS/s existed. `power`, `capture`,
  `listen` and `espsdr probe -host` run against the fake board, and the
  daemon opens it dedicated under the serial its config derives, tunes it
  to `center_freq_hz` and feeds a single-channel decoder from it.
- **Board controls:** `GPIO?` replies parsed from upstream's own example
  and refused when malformed; the command's canonical form pinned literally,
  and the fake board answers a non-canonical one with `ERR gpio_args`, as
  the firmware does. Against the fake board: configured pins are driven at
  open and again after the board restarts; a pin the board lacks, firmware
  without GPIO and `ERR gpio_io` are refused with their reasons; a pin set
  during a stream pauses it and the stream goes on; the S31 is sent
  `dc_correction` at start, has it put back after another client changes
  it, refuses GPIO, and reports its DC offsets and drop counters, or why the
  board did not answer. The status' JSON keys are pinned. The config check
  and the driver's parser accept and refuse the same settings
  (`TestGPIOSettingsAgreeWithConfig`); `-gpio`, `espsdr status` and the
  daemon (pins driven at open; status and GPIO found through the pool entry;
  `dc_correction` reaching the S31) run against the fakes. The API answers
  404 / 501 / 503 with reasons and gates the GPIO write; the web component
  shows both kinds of board and drives a pin only for an operator who may
  write. Without the apply at open, without `dc_correction` in the start, or
  without it in the check that puts settings back, a test fails (checked).
- **LoRa at 2.4 GHz:** the four bandwidths pinned to the datasheet's
  values and to 52 MHz / 32 to 256; the reduced-rate rule over SF7 to SF12
  at each (without the SX1280 branch, the rule test and a round trip fail,
  checked); round trips at each bandwidth; the receiver decoding a frame
  at each bandwidth from rates an S31 or S3 streams at, with a carrier
  offset, resampled by the test's own interpolator; a long-interleaving
  header recognised, counted, warned about once and skipped past, with
  the next frame decoded; `lora.channels` refusing a bandwidth written in
  kHz and SF outside 7 to 12. End to end, the daemon decodes a 2.44 GHz
  812.5 kHz frame from the fake S31 (which now plays a looped signal,
  `Air`), configured as 812000 and corrected with a warning; without the
  correction no frame passes its CRC (checked).
- **The serial layer** runs on pseudo-terminals on Linux (raw mode with all
  256 byte values, deadlines, close, hang-up, baud). macOS and Windows build
  and vet; their serial code is not tested on hardware yet.

## What only a board can settle

All of the following are not tested on hardware yet:

- whether each reset policy starts each kind of board, and whether a bridge
  holds 2 Mbaud;
- whether the conjugation is right on every chip (the ESP32-C3 report above);
- whether a per-burst mean removes the DC spike well enough at every gain;
- the real burst time over each link;
- how a tune outside a chip's band looks in the data, and so whether the
  survey's verdicts hold: the stock firmware's LO after a failed lock, and
  whether a board's own spurs outweigh what is on the air;
- macOS and Windows control-line behaviour on each USB serial driver;
- the on-chip spectra: whether the dB mapping matches the bursts' on a real
  chip, how fast each chip sends frames over each link, whether a stop byte
  always ends a run cleanly, and what a snapshot chip's gaps look like in the
  waterfall;
- the S3 stream: whether the driver's scale and Q sign match a real board's
  (a tone on a known frequency settles both), how much a retune really
  costs, how often a busy host loses frames at 250 kS/s over each operating
  system's USB stack, how strong the grid spur and the crystal harmonics are
  in the band, and how well `espsdr ppm` agrees with a counter.

- the S31 stream: whether the samples are I + jQ as the documents say (a
  tone on a known frequency settles it), how often a restart of the board's
  own costs samples and how many, whether `Invalid UDP destination` clears
  within the retries on each network, how much a busy host loses at 16 and
  20 MS/s with each operating system's socket buffers, whether 40 to 20
  MS/s keeps up on smaller computers, and whether the old-firmware check
  ever fires on a current build (or misses an old one).
- the board controls: which pins each board's firmware offers and whether
  driving them disturbs reception (a pin shared with the board's own
  hardware, or switching noise in the band), whether a setting survives
  closing the port on each kind of USB link as the documents say, whether
  the per-frame gain index tracks the AGC as described, and how well the
  S31's DC calibration removes the offset at each gain.

- LoRa at 2.4 GHz: whether an SX1280 sends SF11 and SF12 at the reduced
  rate at every bandwidth as its datasheet's formula says, whether its
  long-interleaving header block is laid out as the legacy one, and how
  much of a 203.125 kHz signal an S3's 250 kS/s stream passes.

`gophertrunk espsdr probe` (with `-stream` on an S3, or `-host` for an S31)
is the first instrument for each, and `espsdr status` for the controls.

## Licence

ESP-SDR and its host clients are GPL-3.0-or-later; GopherTrunk is Apache-2.0.
The driver is written from the protocol's documentation and the documented
behaviour of the firmware and its clients; no upstream code is copied, and the
fake board's encoder is GopherTrunk's own statement of the format.

## Sources

Read 20 December 2026, upstream firmware at commit 3ab3b65.

- ESP-SDR firmware: [README](https://github.com/ESPARGOS/esp-sdr/blob/main/README.md),
  [protocol](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/protocol.md),
  [receive controls](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/rx-controls.md),
  [firmware version](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/firmware-version.md),
  [continuous IQ](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/iq-stream.md),
  [S31 streaming](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/s31-streaming.md)
  and its fixes of 8 November 2026 ([ddc31f9](https://github.com/ESPARGOS/esp-sdr/commit/ddc31f9),
  [89193f1](https://github.com/ESPARGOS/esp-sdr/commit/89193f1), issue
  [#21](https://github.com/ESPARGOS/esp-sdr/issues/21)),
  [spectra](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/spectrum.md),
  [ESP32-C2](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/esp32c2.md),
  [ESP32-H2](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/esp32h2.md);
  the [project page](https://espargos.net/espsdr/).
- Host clients: [esp-web-sdr](https://github.com/ESPARGOS/esp-web-sdr) (the
  connection recipe), [SoapyESPSDR](https://github.com/ESPARGOS/SoapyESPSDR),
  [esp-sdr-bridge](https://github.com/z2labs/esp-sdr-bridge) (the converter
  demonstration), [sdrpp-esp-sdr-source](https://github.com/z2labs/sdrpp-esp-sdr-source)
  and its [measurements](https://github.com/z2labs/sdrpp-esp-sdr-source/blob/main/docs/MEASUREMENTS.md);
  esp-sdr-bridge's [S3 stream measurements](https://github.com/z2labs/esp-sdr-bridge/blob/main/docs/MEASUREMENTS.md)
  (rates, retune time, crystal error, the grid spur).
- Other firmwares the identity check tells apart: [eSpDR](https://github.com/h0m3us3r/eSpDR),
  [esp32-sdr-trx](https://github.com/jochenhammes/esp32-sdr-trx),
  [widscan58](https://github.com/CapnBry/widscan58).
- Tuning limits measured elsewhere: [esp-sdr-zephyr](https://github.com/cyber-murmel/esp-sdr-zephyr/blob/main/doc/radio/_tuning/01-chip-limits.md).
- The corrected range claim: [Hackaday, 13 October 2026](https://hackaday.com/2026/10/13/esp-sdr-can-now-transmit/).
- 2.4 GHz LoRa: Semtech's [SX1280 / SX1281 datasheet](https://www.semtech.com/products/wireless-rf/lora-connect/sx1280),
  Rev 3.2, March 2020 (bandwidths Table 14-48, coding rates Table 14-49,
  time on air section 7.4.4.1, offset and drift tolerance sections 6.2.7.1
  and 6.2.7.2, sync word registers 0x944 / 0x945); RadioLib's
  [SX128x driver](https://github.com/jgromes/RadioLib/blob/master/src/modules/SX128x/SX128x.cpp)
  for the time-on-air rule as a driver applies it.
