---
layout: page
title: Power sweep logger (gophertrunk power)
description: Sweep a frequency range with a local or rtl_tcp SDR and log the averaged power spectrum as rtl_power-compatible CSV
nav_group: Reference
---

# Power sweep logger (`gophertrunk power`)

`gophertrunk power` steps an SDR across a frequency range, averages an FFT
power spectrum at each step, and writes the result as CSV in **rtl_power's
layout**. Tools built for rtl_power, such as `heatmap.py` and `flatten.py`,
read it unchanged.

Unlike rtl_power, it can sweep a dongle on **another machine** through an
`rtl_tcp` server, as well as a local USB SDR. That includes an rtl_tcp driver
app on an Android phone ([Termux guide](termux.html)).

## Quick start

```sh
# FM broadcast band in 10 kHz bins, one sweep every 10 s, until Ctrl-C
gophertrunk power -f 88M:108M:10k -out fm.csv

# The same from a remote dongle behind rtl_tcp
gophertrunk power -rtltcp 192.168.1.50:1234 -f 88M:108M:10k -out fm.csv

# From an ADALM-Pluto / PlutoSky over its own iiod (no SoapySDR or libiio)
gophertrunk power -iio 192.168.2.1 -f 88M:108M:10k -gain 400 -out fm.csv

# The 2.4 GHz band from an ESP32 board running the ESP-SDR firmware, in
# 100 kHz bins (bursts over a serial port; not tested on hardware yet)
gophertrunk power -espsdr /dev/ttyACM0 -f 2400M:2484M:100k -i 10 -out ism.csv

# The same band from an ESP32-S31 on the network, streaming 20 MS/s
# (not tested on hardware yet)
gophertrunk power -espsdr 192.168.1.50 -f 2390M:2490M:100k -rate 20000000 -i 10 -out ism.csv

# One sweep of the 2 m band to the terminal, integrating for 1 s
gophertrunk power -f 144M:148M:5k -i 1 -1

# Log 446 MHz PMR for an hour, a sweep every 30 s
gophertrunk power -f 446.0M:446.2M:1k -i 30s -e 1h -out pmr.csv
```

## Output

One CSV line per tuning step (a "hop"), with the same fields as rtl_power:

```
date, time, Hz low, Hz high, Hz step, samples, dB, dB, ...
2026-10-03, 21:30:05, 88000000, 89800000, 9375.00, 4000000, -61.20, -60.95, ...
```

- **date, time:** local time when the sweep started. Every hop of one sweep
  carries the same stamp.
- **Hz low:** the frequency of the line's first value. Value *k* is at
  `Hz low + k × Hz step`.
- **Hz high:** `Hz low + (number of values) × Hz step`.
- **Hz step:** the bin width. It is the requested bin size rounded down to
  `sample rate / FFT size`, where the FFT size is a power of two.
- **samples:** IQ samples averaged for this hop. A CPU that keeps up
  averages about `(interval ÷ hops − settle) × rate`: the samples real time
  delivers after the retune settle (50 ms on a local dongle, 250 ms over
  rtl_tcp). On a CPU too slow to FFT every sample (see below) it is lower.
- **dB:** averaged power per bin in **uncalibrated dBFS**. A carrier's
  power reads 1.8–3.2 dB low here (Hann window), so compare levels with
  each other, not against an absolute reference.

Hops abut exactly, so concatenating a sweep's lines gives one continuous
spectrum from the lower edge to the upper edge. A signal that sits right on
a hop boundary is therefore split: half of it ends one line and the rest
opens the next.

### Why "10k" gives 192 values of 9375 Hz

As with rtl_power, the bin size in `-f` is a **maximum**. For
`-f 88M:108M:10k` at the default 2.4 MS/s:

1. **Bin width.** The FFT is the smallest power of two whose bins are no
   wider than 10 kHz. 2,400,000 ÷ 128 = 18,750 Hz is too wide, and
   2,400,000 ÷ 256 = **9375 Hz** fits, so the FFT has 256 points.
2. **Bins per line.** `-crop 0.25` drops a quarter of the FFT (an eighth at
   each edge, where the tuner's filter rolls off), leaving
   256 × 0.75 = **192 bins**, or 192 × 9375 Hz = 1.8 MHz per hop.
3. **Hops.** 20 MHz is 2134 bins of 9375 Hz, which takes **12 hops**, so a
   sweep is 12 lines. The first 11 have 192 values each and the last has the
   remaining 22, ending at 108 MHz.

`power` prints this breakdown on stderr whenever the bins come out narrower
than you asked for. For exactly 10 kHz bins, pick a rate that divides into
them, for example `-rate 2560000` (2,560,000 ÷ 256 = 10,000 Hz), provided
your dongle runs that rate without dropping samples.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `-f lower:upper:bin` | (required) | Range and bin size, with `k` / `M` / `G` suffixes. |
| `-i` | `10s` | Integration interval. One sweep starts every interval, and each hop integrates `interval ÷ hops` of it, less the retune settle. A bare number is seconds. |
| `-e` | (none) | Stop after this long. It is checked between sweeps, so a sweep is never cut short: `-i 30 -e 5m` gives exactly 10 complete sweeps. Without it, sweeps run until Ctrl-C. |
| `-1` | off | Run one sweep, then exit. |
| `-out` | stdout | CSV path. A trailing positional file name also works, as with rtl_power. |
| `-rtltcp host:port` | (none) | Sweep the dongle behind an rtl_tcp server instead of a local SDR. |
| `-iio addr` | (none) | Sweep an ADALM-Pluto / PlutoSky through the iiod on the board (`192.168.2.1` on the USB link, or its LAN address) instead of a local SDR. The one-shot tools read no config file, so an `sdr.iio` entry in `config.yaml` does not apply here; name the board on the command line. |
| `-espsdr port` | (none) | Sweep an ESP32 board running the ESP-SDR firmware on this serial port (`/dev/ttyACM0`, `/dev/cu.usbmodem1101`, `COM5`), or an ESP32-S31 running the `esp32s31-stream` firmware at this network address (`192.168.1.50`), instead of a local SDR. See [ESP-SDR boards](#esp-sdr-boards). Not tested on hardware yet. |
| `-serial` | (none) | Pick a local SDR when several are attached. |
| `-gain` | `auto` | `auto`, or tenths of a dB as everywhere in GopherTrunk: `280` is 28 dB, and `28.0` also reads as 28 dB. |
| `-ppm` | `0` | Frequency correction; a fraction only on an SDR whose driver takes one (an ESP-SDR board). |
| `-rate` | `2400000` | Sample rate. Each hop covers `rate × (1 − crop)` Hz. |
| `-crop` | `0.25` | Fraction of each FFT dropped at the edges, where the tuner's filter rolls off. |
| `-settle` | 50 ms local and ESP32-S31, 250 ms rtl_tcp / iio, 10 ms ESP-SDR bursts | Samples discarded after each retune. |
| `-keep-dc` | off | Leave the tuner's DC spike at the centre of every hop in the output (see below). |
| `-fill-dc` | off | When part of that spike is still at a hop's centre after the removal, fill those three bins in from the bins beside them, as rtl_power does. It also hides a narrowband signal that sits exactly on a hop's centre (see below). |
| `-dc-check` | off | Measure every hop that has something at its centre a second time, with the tuner moved a quarter of a hop, and say whether it is on the air or the tuner's own (see below). Takes a fifth of each hop's integration time. |
| `-dc-report` | off | Print, on stderr, what each hop measured of the tuner's DC spike. |
| `-bias-tee` | off | Power an LNA through the antenna port. |

Each sweep's lines are flushed as soon as the sweep finishes, so you can
`tail -f` a long log, and Ctrl-C loses at most the sweep in progress.

## ESP-SDR boards

An ESP32-family chip running ESPARGOS's ESP-SDR firmware samples its own
Wi-Fi radio, so `-espsdr` sweeps the band that radio receives: about
1.85–2.95 GHz depending on the chip (the firmware accepts tuning from 100 to
6000 MHz, but the radio does not lock outside its band, and nothing says so).
The ESP32-C5 also receives 5.18–5.8 GHz, and `-f 5725M:5875M:100k` sweeps it.
Tuned outside the chip's measured band, `power` warns once;
`gophertrunk espsdr survey -port <port>` measures where a given board
receives. All of this is not tested on hardware yet; the
[design document](design/esp-sdr-driver.md) has the details and sources.

- **The board captures bursts.** It records one burst (8192 samples by
  default, 512 µs at 16 MS/s), sends it over the serial link, then records the
  next. Each hop therefore averages far fewer samples than real time gives:
  the levels are not affected, but a signal on the air only between bursts is
  missed, and `power` says so once. A longer `-i` gives each hop more bursts.
- **Bins must fit in a burst.** An FFT frame cannot span the gap between two
  bursts, so a bin narrower than `rate ÷ 8192` (1953 Hz at 16 MS/s) is
  refused with the width that fits.
- **`-rate`** defaults to the board's lowest rate of 16 MS/s or more; the
  board takes only the rates `gophertrunk espsdr probe` lists. An ESP32-S3
  on its native USB port also takes its continuous-stream rates (15625 to
  250000): no gaps, but a hop of at most a few hundred kilohertz.
- **`-gain`** selects an entry in the chip's gain table, written ×10:
  `-gain 200` is index 20, not 20 dB. `auto` is the chip's AGC, which is built
  for Wi-Fi packets and does not protect the converter from a strong
  continuous signal; a manual index avoids clipping.
- **`-ppm`** is applied by GopherTrunk, fractions allowed: the firmware has
  no frequency correction. Crystals are specified at ±10 ppm, ±24 kHz at
  2.4 GHz; `gophertrunk espsdr ppm` measures a board against a known
  carrier.
- Check a board first with `gophertrunk espsdr probe -port <port>`: it reports
  the chip, the firmware (a build from 14 November 2026 or later is needed)
  and one test burst.

An **ESP32-S31** running the `esp32s31-stream` firmware is named by address
(`-espsdr 192.168.1.50`) and streams without gaps, so none of the burst
limits above apply. It tunes 2150–2800 MHz. Without `-rate` the sweep runs
at the rate the board is set to (20 MS/s from a board at 40); with one, at
16 or 20 MS/s or a whole fraction of either from 1.25 MS/s. Below 16 MS/s
the board streams 16 or 20 and GopherTrunk filters down, because the
board's own 4 and 8 MS/s take every n-th sample with no filter and a signal
in the next hop's band folds into this one; only on a 100 Mbit/s link,
which carries about 5.8 MS/s, does `power` take the board's unfiltered
4 MS/s (and warn). Each retune begins a new epoch of the board's stream and
nothing from the old frequency reaches the sweep, so the local settle
applies. `gophertrunk espsdr probe -host <address>` checks the board first,
the old-firmware check included.

## Things to know

- **`power` reads no config file.** Name a network radio on the command line
  (`-iio`, `-rtltcp`). If `power` finds no local SDR and the config file the
  daemon would load lists network radios, the error names the flag for each,
  for example `sdr.iio lists a Pluto / PlutoSky at 192.168.1.179: run
  gophertrunk power -iio 192.168.1.179 ...`. `capture` does the same.
- **Only one program can use the dongle.** Stop the daemon, or any other
  rtl_tcp client, before sweeping the same SDR.
- **An rtl_tcp server serves one client at a time.** If `power` (or
  `wmbus` / `capture -rtltcp`) reports that the server accepted the
  connection but sent no header, another client or an earlier run still holds
  it, or the server has lost its dongle. If it reports that the server closed
  the connection, the server ended the session, for example because a phone's
  rtl_tcp driver app lost the dongle or was stopped. Either way, restart the
  rtl_tcp server or driver app, then run the command again.
- **rtl_tcp needs a longer settle.** The server keeps streaming while the
  retune command crosses the network, so samples from the previous frequency
  are still in flight. If a strong carrier shows up one hop away from where
  it belongs, raise `-settle`.
- **The tuner's DC spike is removed.** A tuner leaks a little of its own
  local oscillator into its output, which a spectrum shows as a narrow
  carrier at exactly the tuned frequency. A sweep retunes for every hop, so
  that carrier used to appear at the centre of every line, three bins wide,
  although nothing was transmitting there: a PlutoSky sweep of the FM band
  in #1230 had one every 3.6 MHz, 11 dB over the noise.

  `power` now removes it. The spike is the same value in every FFT it
  averages, where anything received changes from one FFT to the next, so
  for the three centre bins it reports only the part that changed. Noise and
  real signals there read as before.

  Two things it also takes out, because they look the same: an unmodulated
  carrier that sits within about a sixteenth of a bin of a hop's centre
  frequency, or exactly one bin either side of it. A modulated signal is
  not affected. `-keep-dc` leaves the spike in if you need to check. With
  an `-i` so short that a hop averages a single FFT, the three centre bins
  are filled in from the bins beside them, as rtl_power does with its DC
  bin.
- **If the spike is still there, the tuner's offset moved.** The removal
  takes out what holds still from one FFT to the next. On a tuner whose
  offset jumps while a hop is being measured, part of the spike stays. An
  AGC that keeps changing its gain does this: a PlutoSky in #1230 came out
  clean in hops with one strong station and kept the whole spike, 7 dB
  over the noise, in a hop with two equally strong ones. The same sweep at
  a fixed `-gain 400` came out clean in all six hops, which confirmed the
  AGC as the cause.

  **On a Pluto / PlutoSky (`-iio`) with `-gain auto`, `power` now holds the
  AGC's gain for each hop.** After each retune the AGC sets the gain as
  before. `power` then switches the board to manual gain at that same value
  while the hop is measured, and hands the gain back to the AGC before the
  next retune. Each hop still gets the gain the AGC chose for it, but the
  gain no longer moves during the hop, so the removal takes the whole spike.
  `power` says so at start-up, and `-dc-report` names each hop's held gain:

  ```
  power: -gain auto: the tuner's AGC sets each hop's gain after the retune, and that gain is held while the hop is measured, so the tuner's DC line stands still and is removed
  power: dc 98.8000–102.4000 MHz (centre 100.6000): … : clean; gain held at 41 dB
  ```

  Each hop spends one extra settle time (`-settle`) on the switch to manual
  gain, so it measures a little less of its share of the interval. The
  other tuners have no way to hold their AGC's gain from `power`, so the
  rest of this section still applies to them.

  This has run on a PlutoSky (#1230, v1.4.9, 4.8 MS/s over gigabit
  Ethernet, `-gain auto -dc-check`). In an FM-band sweep every hop held its
  gain (54 to 69 dB). The four whole hops with nothing on their centre came
  out with the centre bin within 2 dB of the bins around it. The hop centred
  on a station at 89.8 MHz was measured a second time 0.9 MHz higher and
  reported on the air.

  `power` tells you when it happens, once per run:

  ```
  power: note — sweep 1: after the tuner's DC line was removed, a line of its shape is still at the centre of 1 of 6 hops (100.6000 MHz; up to 7.3 dB over the bins beside it). …
  ```

  There are two ways to get rid of a spike the tuner left:

  - **A fixed gain**, for example `-gain 400`. The gain no longer moves, so
    the offset holds still and the removal takes all of it. This also makes
    the hops comparable with each other: with `auto`, every hop is measured
    at whatever gain the AGC chose for it.
  - **`-fill-dc`.** The three bins at the centre of such a hop are filled in
    from the bins beside them, as rtl_power does with its DC bin.

  A third way, `-dc-check`, is described in the next section: it measures
  which of the two it is instead of assuming.

  `-fill-dc` is not the default because it cannot tell the leftover spike
  from a **narrowband signal that sits exactly on a hop's centre**: both are
  narrow, both are alike from one FFT to the next, and neither turns. A
  recording in this repository has such a signal, 12 dB over the bins beside
  it, and `-fill-dc` erases it. A carrier off the centre turns from one FFT
  to the next and is left alone: from about a hundredth of a bin for a
  steady carrier on a hop of a few thousand FFTs, and from about a tenth of
  a bin for a modulated one. Anything wider than the spike, such as a
  broadcast station, is left alone too.

  `-dc-report` prints one line per hop with the measurements: how much held
  still and was removed, how far the centre still stands over the bins
  beside it, and whether what is left turns. Post those lines with a report
  and the cause can usually be read from them.
- **On the air, or the tuner's own? `-dc-check` measures it.** One tuning
  cannot answer that for a hop's centre: a leftover of the tuner's spike and
  a narrowband signal exactly there look the same in the three bins, and an
  unmodulated carrier exactly there is removed with the spike. Moving the
  tuner can. A signal on the air stays at its frequency. The tuner's spike
  moves with the tuner.

  With `-dc-check`, every hop that has something at its centre (left there
  after the removal, or removed because it held still) is measured a second
  time with the tuner a quarter of a hop higher. The hop's centre is then an
  ordinary frequency well away from the new centre. `power` prints the
  result once per run, and `-dc-report` prints it for every hop of every
  sweep. (The lines below come from a test scene with made-up stations at
  97.0 and 100.6 MHz, not from a real band.)

  ```
  power: note — sweep 1: 6 of 6 hops had something at their centre and were measured a second time with the tuner 0.9000 MHz away (-dc-check). On the air (by how far it stands over the bins around it): 97.0000 MHz (+8.5 dB), 100.6000 MHz (+19.6 dB). The tuner's own, not on the air: 89.8000 MHz, 93.4000 MHz, 104.2000 MHz, 107.8000 MHz. The centre bins of those hops are the second measurement's. -dc-report prints every sweep's.
  power: dc 95.2000–98.8000 MHz (centre 97.0000): … : a line like the tuner's is left; second look, tuned 0.9000 MHz higher: +8.5 dB over the bins around it: it stands there too, so it is on the air
  ```

  In the CSV, the three centre bins of those hops are the second
  measurement's, set to the level of the first by the bins either side that
  both measured. So a signal stays in at its own level, also when the
  tuner's spike sat on top of it, and a leftover spike is gone. A hop whose
  spike was removed cleanly, with nothing on the air under it, keeps its
  first measurement.

  What it costs: one more retune per such hop, and the hop's own
  measurement gets four fifths of the time it had (the second one a fifth),
  so sweeps still start every `-i`. On a tuner with a spike, that is every
  hop. It needs hops of 64 bins or more, and it replaces `-fill-dc` where
  both are given. On a Pluto / PlutoSky with `-gain auto`, the second
  measurement is taken at the gain held for the hop.

  You can make the same check by hand without the flag: sweep the band
  twice with different hop centres (another `-rate`, or a lower edge moved
  by half a hop) and compare the two files at the frequency in doubt. That
  is how the question was settled in #1230. A PlutoSky sweep of the FM band
  at 4.8 MS/s and one at 2.4 MS/s, two minutes apart, put their hop centres
  on different stations. Every centre that one sweep had reported as a
  signal showed the same thing in the other sweep, where it was not a
  centre:

  | Frequency | At 2.4 MS/s (a hop centre) | At 4.8 MS/s (not a hop centre) |
  |---|---|---|
  | 96.1 MHz | 7.9 dB | 8.0 dB |
  | 101.5 MHz | 4.5 dB | 5.0 dB |
  | 103.3 MHz | 1.7 dB | 2.1 dB |

  (Each figure is that bin over the median of the bins 6 to 20 either side
  of it.)

  Each has the same shape in both files, the shape of the band's broadcast
  stations (a bump about three bins either side of the 100 kHz channel
  frequency), a few dB over the receiver's noise in a 9.4 kHz bin. Summed
  over a 200 kHz channel they are 1 to 10 dB under the noise, where the
  station that could be heard (89.8 MHz) is 12 dB over it: far too weak to
  listen to on any receiver. One of them (103.3 MHz) had been reported as
  "a line like the tuner's is left" in a later sweep, and `-fill-dc` would
  have erased it. Checking a frequency by ear tells you whether a station is
  strong enough to listen to, not whether the sweep measured something
  real.

  "On the air" has a limit, with `-dc-check` and by hand alike: it means the
  signal sits at that radio frequency wherever the tuner is, so it is not
  the tuner's line. A product that a receiver's front end makes out of two
  or three strong stations sits at a fixed radio frequency as well, and
  neither check tells it from a distant station.
- **A slow CPU averages fewer samples; it doesn't slow the sweeps.** Each hop
  gets its share of the interval. If the FFT can't keep up with the sample
  rate, as on older phones, the hop stops at that time limit with whatever
  it averaged, so sweeps still start every `-i`. `power` prints a note on
  stderr when a sweep averages under 90 % of what real time delivered, and
  the `samples` column shows how many each hop used. The note names the
  cause:
  - *"the FFT can't keep up … (N IQ chunks dropped)"*: samples arrived
    faster than the CPU could take them. A lower `-rate` (for example
    `1024000`) needs less CPU but takes more hops.
  - *"no IQ was dropped on the way to the FFT, so the CPU kept up: the SDR
    delivered about N MS/s"*: the CPU took every sample the SDR sent, and
    the SDR sent too few. For a network SDR (`-iio`, `-rtltcp`) the note
    also gives the link throughput this took and what the rate needs: the
    link (Wi-Fi, 100 Mbit Ethernet, a USB network link) is the usual limit,
    and what it cannot carry is lost at the SDR. The levels are not
    affected, each hop just averaged fewer frames. The note names the rate
    that fits and the halved `-rate` that keeps the same bins. In #1230 a
    PlutoSky over iiod delivered about 2.3 MS/s of 4.8 (74 Mbit/s of the
    154 that 4.8 MS/s needs at 32 bits per sample).

  The FFT was rewritten for speed (about 3–4× faster, measured on 32-bit
  and 64-bit x86). Measured on phones in #1230: a Galaxy S5 kept up at
  2.4 MS/s from its fourth hop on, while a Galaxy S5 Neo managed about 38 %
  and needs a lower `-rate`.
- **One board, one program.** The iiod on a Pluto / PlutoSky takes a
  retune from every program connected to it and tells none of the others,
  so two programs sweeping one board file each other's spectra under their
  own frequencies. In #1230 two `power` runs on one PlutoSky did exactly
  that: hop *k* of one run matched hop *k*−1 of the other. With `-iio`,
  `power` now reads the board's receiver frequency back after each hop. If
  another program moved it, the hop is measured again and a note on stderr
  says so, once. If the board is found moved at the end of three
  measurements of one hop, `power` stops with an error rather than write
  the other program's frequencies to the CSV. Give each program its own
  board, or stop the other one. The daemon and `capture` check it too, and
  tune the board back. Local SDRs and `-rtltcp` cannot be read back, and are
  not checked.
- **Differences from rtl_power:** the default crop is 0.25 (rtl_power's is
  0), gain is in tenths of a dB, and there is no `-w` window choice (Hann is
  used) or `-F` downsampling filter.
