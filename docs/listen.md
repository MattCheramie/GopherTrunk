---
layout: page
title: Listen to a frequency (gophertrunk listen)
description: Tune a local, rtl_tcp or Pluto SDR to one frequency and hear it on the speakers, in a file or through a pipe, in the manner of rtl_fm
nav_group: Reference
---

# Listen to a frequency (`gophertrunk listen`)

`gophertrunk listen` tunes an SDR to one frequency, demodulates it, and sends
the audio to this computer's speakers, to a file, or to another program
through a pipe. It is a quick check that an SDR hears what you think it
hears, in the manner of `rtl_fm`. It is not a scanner: one frequency, no
squelch, no decoding.

It uses the same demodulators as the web console's
[Spectrum panel Listen control](spectrum.html#listen). The difference is who
owns the SDR. The web control plays a frequency inside the span a running
daemon is already receiving and never retunes anything. This command opens
the SDR itself, like `capture` and `power`, so it **cannot run while the
daemon is using that SDR**, and it reads no config file.

## Quick start

```sh
# A broadcast FM station on the speakers, until Ctrl-C
gophertrunk listen -f 96.3M -M wbfm

# A PMR446 channel for 30 seconds, to a WAV file
gophertrunk listen -f 446.00625M -e 30 -out pmr.wav

# The air band, piped into a player
gophertrunk listen -f 118.1M -M am - | aplay -t raw -f S16_LE -c 1 -r 16000

# A dongle behind an rtl_tcp server (another machine, or a driver app on a phone)
gophertrunk listen -rtltcp 192.168.1.50:1234 -f 145.5M -out 2m.wav

# An ADALM-Pluto / PlutoSky over its own iiod
gophertrunk listen -iio 192.168.2.1 -rate 1200000 -gain 400 -f 446.00625M -out pmr.wav

# An ESP32-S3 running the ESP-SDR firmware, on its native USB port (2.4 GHz)
gophertrunk listen -espsdr /dev/ttyACM0 -gain 600 -f 2350.5M -M usb

# An ESP32-S31 running the esp32s31-stream firmware, on the network
gophertrunk listen -espsdr 192.168.1.50 -gain 300 -f 2350.5M -M usb
```

Before the audio starts the command prints, on stderr, which SDR it opened,
where it put the tuner, and the audio's rate and destination. When it stops
it prints how much audio it wrote.

## Modes

`-M` picks the demodulator. The names `rtl_fm` uses are accepted.

| `-M` | For | Passes | Audio |
| --- | --- | --- | --- |
| `fm` (also `nfm`) | PMR446, amateur and business FM | ±8 kHz | 300 Hz to 4 kHz, 16 kHz |
| `wbfm` (also `wfm`) | Broadcast FM, 88 to 108 MHz | ±100 kHz | mono, de-emphasis, 32 kHz |
| `am` | The air band, AM broadcast | ±5 kHz | 100 Hz to 5 kHz, 16 kHz |
| `usb` / `lsb` | Single sideband | 300 Hz to 3 kHz above / below the frequency | 16 kHz |

Broadcast FM uses 50 µs de-emphasis; `-deemp 75` is for the Americas and
South Korea.

## Where the audio goes

| | |
| --- | --- |
| no `-out` | This computer's default audio output. `-volume` (0 to 1) sets the level. |
| `-out file.wav` | A WAV file. |
| `-out file` | A file of bare samples (see below). `-format wav` makes any name a WAV. |
| `-out -` | Standard output, for a pipe. Bare samples unless `-format wav`. |

A trailing file name or `-` works in place of `-out`, as with `rtl_fm`.

Bare samples are what `rtl_fm` writes: signed 16-bit little-endian, mono, no
header. The program reading them has to be told the rate: **16000 Hz, or
32000 Hz for `wbfm`**. `-r` resamples the output to another rate (8000 to
192000) for a program that wants a fixed one:

```sh
gophertrunk listen -f 145.5M -r 48000 - | play -t raw -e s -b 16 -c 1 -r 48000 -
```

`-format wav` on a pipe sends a WAV header first, so a player that reads WAV
from its input needs no rate: `gophertrunk listen -f 96.3M -M wbfm -format wav - | aplay`.

Where the computer has no audio output the command can open (a headless
server, for one), it says so and exits; give it `-out`.

The command never waits for whatever takes the audio. If a player or a pipe
falls more than a second behind, the audio it could not take is dropped and
the closing line says how much. Closing the player ends the command.

## Stopping

Ctrl-C, or `-e` with a length of audio (`-e 30`, `-e 5m`). `-e` counts
signal, so `-e 30` writes 30 seconds of audio however long the SDR took to
start.

## Where the tuner sits

A zero-IF tuner puts a line of its own at the exact centre of what it
delivers, and an overloaded one puts distortion products there too. So the
command tunes the SDR a few hundred kilohertz **below** the frequency you
asked for and shifts the signal back down itself; the first line it prints
says where. At 2.4 MS/s that is 518 kHz below.

`-offset` changes it: `-offset 0` tunes straight onto the frequency,
`-offset 250k` puts the tuner 250 kHz below, `-offset -250k` above. An SDR
running at a rate too low to leave room (under about 430 kS/s, or about
950 kS/s for broadcast FM) is tuned straight onto the frequency.

## Picking the SDR

| | |
| --- | --- |
| (nothing) | The one local SDR. |
| `-serial S` | A local SDR by serial, when more than one is attached. |
| `-rtltcp host:port` | A dongle behind an `rtl_tcp` server. |
| `-iio addr` | A Pluto / PlutoSky board's iiod. |
| `-espsdr port` | An ESP32-S3 running the ESP-SDR firmware, on its native USB serial port (`/dev/ttyACM0`, `COM5`). Not tested on hardware yet; see below. |
| `-espsdr addr` | An ESP32-S31 running the `esp32s31-stream` firmware, by network address (`192.168.1.50`, `http://esp-sdr.local`). Not tested on hardware yet; see below. |

`-rate` is the SDR's sample rate (default 2400000), `-gain` its gain in
**tenths of a dB** or `auto`, `-ppm` its frequency correction (a fraction
only on an SDR whose driver takes one, such as an ESP-SDR board), `-bias-tee`
switches the bias-tee on. The demodulator's cost grows with `-rate`: a lower
rate (`-rate 1200000`) is the first thing to try on a small computer.
Broadcast FM needs at least 150 kS/s.

Over a network the rate is also what the link has to carry: at 2.4 MS/s an
`rtl_tcp` server sends 38 Mbit/s and a Pluto's iiod 77 Mbit/s (it sends 16
bits where rtl_tcp sends 8). Samples a link cannot carry are lost at the
SDR and the audio has gaps, so over Wi-Fi or 100 Mbit Ethernet use a lower
`-rate`.

An ESP-SDR board is listened to on the ESP32-S3's continuous stream, which
only that chip sends, and only over its native USB port: other chips and a
UART send gapped bursts, and `listen` refuses them. `-rate` defaults to
250000 there and takes 15625, 31250, 62500 or 125000 as well; the usable
band is about ±100 kHz at 250 kS/s, the tuner sits on the frequency (the
board keeps its own DC out of the band), and `-gain` selects an entry in
the chip's gain table ×10 (`-gain 600` is index 60), not tenths of a dB.
The chip receives about 1.85–2.75 GHz. Its crystal is specified at
±10 ppm, ±24 kHz at 2.4 GHz: `gophertrunk espsdr ppm` measures it, and the
result goes in `-ppm`. See [the design document](design/esp-sdr-driver.md)
and [the hardware page](hardware.md#esp32-boards-running-esp-sdr).

An ESP32-S31 on the network streams continuously at every rate, tuning
2150–2800 MHz. `-rate` defaults to 4000000 there and takes 16 or 20 MS/s or
a whole fraction of either from 1.25 MS/s. On a Gigabit link the board
streams 16 or 20 MS/s and GopherTrunk filters it down to `-rate`; on a
100 Mbit/s link `-rate 4000000` is the board's own, unfiltered 4 MS/s, in
which signals beside the band alias in (GopherTrunk warns). `-gain` is an
index ×10 here too.

## What differs from rtl_fm

- Gain is `-gain` in tenths of a dB (`-gain 280` is 28 dB), as everywhere in
  GopherTrunk, not `-g` in dB.
- `-rate` is the SDR's sample rate. The audio rate is fixed by the mode and
  changed with `-r`; there is no `-s`.
- No squelch (`-l`), so no scanning across several `-f` either. An empty
  frequency plays noise at about the level of a signal.
- No `-M raw`. `gophertrunk capture` records IQ.
- The narrow FM audio is filtered for listening (300 Hz to 4 kHz). A decoder
  that needs the discriminator's output down to DC, as pager decoders do, is
  not expected to work from it.
- With no output named, `rtl_fm` stops; this plays on the speakers.

## Limits

- One frequency per run.
- Broadcast FM is mono, with no RDS.
- A digital signal (DMR, P25, LoRa) is buzz or clicks through these
  detectors. That shows something is there; nothing here decodes it.

## Not verified on a radio

The command has been run against stand-in SDRs only: a simulated narrow-FM
transmitter behind the real `rtl_tcp` driver, to a WAV file and through a
pipe, where the tone it carries comes out at the right pitch and level. It
has not been run on a real SDR, and playing on the speakers has been run
only against a stand-in audio device. If it misbehaves on yours, the first
two lines it prints and the closing line are what to send.
