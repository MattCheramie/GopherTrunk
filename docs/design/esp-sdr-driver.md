---
layout: page
title: "Design: ESP32 boards running the ESP-SDR firmware"
description: A pure-Go driver for ESP32-family chips running ESPARGOS's ESP-SDR burst firmware over a serial port, what those radios can and cannot receive, and the plan for the rest of the firmware's features
nav_group: Reference
---

# Design: ESP32 boards running the ESP-SDR firmware

**Status:** phases 1 to 3 of 7 are implemented: `internal/serialport`,
`internal/sdr/espsdr`, `gophertrunk espsdr list` / `probe` / `survey`, and
`-espsdr` on `power` and `capture`, with tuning across the firmware's whole
accepted range (the ESP32-C5's 5 GHz band included); and in the daemon, an
`sdr.esp_sdr` config section, the Spectrum view (from the board's on-chip FFT
where it offers one) and Signal Lab capture. Every behaviour below that
involves a board is **not tested on hardware yet**: no board was available
when it was written. The protocol is pinned by literal vectors and a fake
board; nothing has been run against a real chip.
**Scope:** receive only. The stock ESP-SDR firmware (`ESPARGOS/esp-sdr`) in
burst mode, protocol version 6, on every chip it supports.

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
3. **Daemon and on-chip spectra** (this): an `sdr.esp_sdr` config section,
   the firmware's on-chip `SPC1` spectra, Spectrum / waterfall and Signal Lab,
   and the 64-bit frequency path through the daemon (its IQ brokers, Spectrum
   API and capture routes; moved here from phase 2, because the board joins
   the daemon in this phase).
4. **ESP32-S3 continuous IQ** as a streaming device (up to 250 kS/s), with gap
   accounting, 1 kHz tuning and spur avoidance.
5. **ESP32-S31 streaming over Ethernet** (HTTP control, `ESR2` over UDP).
6. **Board controls:** GPIO outputs (antenna switches), DC correction mode, a
   status view.
7. **(Optional) 2.4 GHz LoRa bandwidths** (203 / 406 / 812 / 1625 kHz) in the
   LoRa decoder.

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

## The tools

- `gophertrunk espsdr list` names the USB serial ports and what is behind them,
  without opening any (opening a port behind a bridge can reset its board).
- `gophertrunk espsdr probe -port <port>` reports the board, its firmware, its
  capabilities and limits, and takes one test burst (`-freq 0` skips it).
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
- `gophertrunk capture -espsdr <port>` writes the bursts back to back. The
  file is not a continuous recording: the sidecar's `burst_samples` says how
  long each burst is. Without `-seconds` it records 64 bursts; filtering
  options (`-bandwidth`, `-decimate`, `-centers`, `-bundle`) are refused,
  because a filter run across a gap smears one burst into the next. The
  recording ends with an error if the board sends nothing for 30 s.

What bursts cost: GopherTrunk's default burst of 8192 10-bit samples is
20,480 bytes, about 0.10 s at 2 Mbaud, 0.20 s at 1 Mbaud and about 31 ms over
USB Serial/JTAG, for 512 µs of signal at 16 MS/s. A burst board measures
levels and finds carriers; it cannot feed a decoder. Continuous IQ is phase 4
(S3) and phase 5 (S31).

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
  waterfall.

`gophertrunk espsdr probe` is the first instrument for each.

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
  [S31 streaming](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/s31-streaming.md),
  [spectra](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/spectrum.md),
  [ESP32-C2](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/esp32c2.md),
  [ESP32-H2](https://github.com/ESPARGOS/esp-sdr/blob/main/docs/esp32h2.md);
  the [project page](https://espargos.net/espsdr/).
- Host clients: [esp-web-sdr](https://github.com/ESPARGOS/esp-web-sdr) (the
  connection recipe), [SoapyESPSDR](https://github.com/ESPARGOS/SoapyESPSDR),
  [esp-sdr-bridge](https://github.com/z2labs/esp-sdr-bridge) (the converter
  demonstration), [sdrpp-esp-sdr-source](https://github.com/z2labs/sdrpp-esp-sdr-source)
  and its [measurements](https://github.com/z2labs/sdrpp-esp-sdr-source/blob/main/docs/MEASUREMENTS.md).
- Other firmwares the identity check tells apart: [eSpDR](https://github.com/h0m3us3r/eSpDR),
  [esp32-sdr-trx](https://github.com/jochenhammes/esp32-sdr-trx),
  [widscan58](https://github.com/CapnBry/widscan58).
- Tuning limits measured elsewhere: [esp-sdr-zephyr](https://github.com/cyber-murmel/esp-sdr-zephyr/blob/main/doc/radio/_tuning/01-chip-limits.md).
- The corrected range claim: [Hackaday, 13 October 2026](https://hackaday.com/2026/10/13/esp-sdr-can-now-transmit/).
