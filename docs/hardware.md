---
layout: page
title: Hardware setup
description: RTL-SDR, HackRF and Airspy dongles, udev rules, DVB blacklist, and supported USB chipsets
nav_group: Install
---

# Hardware Setup

GopherTrunk ships with pure-Go drivers for three SDR families — no
`librtlsdr`, `libhackrf`, `libairspy`, `libusb`, or C toolchain on
the build host. All three drivers share the same pure-Go USB
transport (USBDEVFS on Linux, IOKit on macOS, WinUSB on Windows).

This page is about making a radio work: drivers, permissions, and
settings. If you are choosing one to buy, start with
[Best SDR for GopherTrunk](/best-sdr-for-gophertrunk/) and the
[hardware checklist](/what-do-i-need-for-gophertrunk/); the
[build lists](/gophertrunk-build-lists/) are complete parts lists by
setup.

## Supported devices

| Family | Driver | USB IDs | Status |
| --- | --- | --- | --- |
| **RTL-SDR** (RTL2832U / RTL2838U + R820T / R820T2 / R828D / E4000 / FC0012 / FC0013 / FC2580) | `rtlsdr` | `0x0bda:0x2832` · `0x0bda:0x2838` | Production — on-air-validated across Linux / macOS / Windows. |
| **HackRF One / Jawbreaker / Rad1o / Pro** | `hackrf` | `0x1d50:0x6089` · `0x1d50:0x604b` · `0x1d50:0xcc15` | Wire-protocol-complete; exercised and fixed against attached hardware in the field (Pro board-ID, `fpga_dc_block`, `dc_avoid`, `rf_amp`), with a hardware-gated harness (`internal/sdr/hackrf/hackrf_real_test.go`, `GOPHERTRUNK_HACKRF_REAL`). |
| **Airspy R2 / Airspy Mini** | `airspy` | `0x1d50:0x60a1` | Wire-protocol-complete; exercised against attached hardware in the field (macOS async bulk-IN, native-rate behaviour), with a hardware-gated harness (`internal/sdr/airspy/airspy_real_test.go`, `GOPHERTRUNK_AIRSPY_REAL`). |
| **HydraSDR RFOne** | `hydrasdr` | `0x38af:0x0001` · `0x1d50:0x60a1` (older units, told apart from an Airspy by the USB Product string) | Wire-protocol-complete against the vendor's `hydrasdr-host` library (#1325); shares the Airspy driver's stream path and real-to-IQ converter. Not yet run against attached hardware. |
| **Airspy HF+ Discovery / HF+ Dual Port / legacy HF+** | `airspyhf` | `0x03eb:0x800c` | Wire-protocol-complete; HF (9 kHz – 31 MHz) + VHF (60 – 260 MHz). A hardware-gated harness now exists (`internal/sdr/airspyhf/airspyhf_real_test.go`, `GOPHERTRUNK_AIRSPYHF_REAL`); on-air validation against attached hardware is still pending. |
| **rtl_tcp remote** (any librtlsdr-shipped server) | `rtltcp` | TCP | Remote RTL-SDR mounted over the network. See [Remote rtl_tcp SDRs](#remote-rtl_tcp-sdrs). |
| **ADALM-Pluto / PlutoSky** (Pluto-firmware AD936x boards) | `iio` | TCP | Talks to iiod, the libiio daemon on the board itself (port 30431); no SoapySDR or libiio on the host. 12-bit RX, 260.4 kS/s–61.44 MS/s. Probe and sample read confirmed on a PlutoSky; decode not yet confirmed on air. See [ADALM-Pluto, PlutoSky and other AD936x boards](#adalm-pluto-plutosky-and-other-ad936x-boards). |
| **ESP32-family boards running ESP-SDR** (ESP32, C2, C3, C5, C6, C61, H2, S2, S3, S31) | `espsdr` | USB serial / UART; Ethernet (S31) | The chip's own Wi-Fi radio as a receive-only sampler, about 1.85–2.95 GHz depending on the chip. Bursts on every chip: `power -espsdr`, `capture -espsdr`, and in the daemon (`sdr.esp_sdr`) the Spectrum view and Signal Lab capture. An ESP32-S3 on its native USB port also streams continuous IQ at up to 250 kS/s, for `listen -espsdr` and the single-channel decoders, and an ESP32-S31 running the `esp32s31-stream` firmware streams up to 20 MS/s over Ethernet. GPIO outputs for an antenna switch, and a status view on the Devices page. Not tested on hardware yet. See [ESP32 boards running ESP-SDR](#esp32-boards-running-esp-sdr). |
| **SoapySDRServer remote** (USRP / LimeSDR / bladeRF / ADALM-Pluto & PlutoSky / HackRF / Airspy / RTL-SDR / SDRplay …) | `soapyremote` | TCP | Any SoapySDR-supported radio mounted over the network with 16/32-bit IQ + control. Field-tested on air against USRP X310 and B210 rigs (single-branch; MRC diversity combining is still experimental). See [Remote SoapySDRServer SDRs](#remote-soapysdrserver-sdrs). |

The HackRF and Airspy / Airspy HF+ drivers speak the documented
libhackrf, libairspy, and libairspyhf USB vendor protocols directly
(transceiver / receiver mode, frequency, sample rate, LNA / VGA /
mixer / amp / attenuator / bias-tee, bulk-IN sample reaper with
real-time decode of HackRF int8 IQ and Airspy / HF+ INT16_IQ into
`complex64`). Their wire protocols are exercised by unit tests
against `usb.MockTransport`. SDRPlay, USRP and BladeRF require
vendor C libraries and are out of scope for the zero-CGO build.

At enumeration time each driver reports the canonical model name
rather than echoing whatever the USB descriptor happens to carry:
HackRF maps the PID to `HackRF One` / `HackRF Jawbreaker` / `Rad1o`,
Airspy R2/Mini reads the firmware banner (VERSION_STRING_READ:
`AirSpy MINI …` / `AirSpy NOS …`, once per board, and never from a board
this process already has open) to emit `R820T (Airspy Mini)` or
`R820T (Airspy R2)`, since both boards' descriptors say `AIRSPY`; on Open
the rate table settles it (6 / 3 MS/s Mini, 10 / 2.5 MS/s R2). The HF+
driver distinguishes Discovery / Dual Port / legacy units the same
way. On Open, the HackRF driver also reads the firmware's
BOARD_ID_READ + VERSION_STRING_READ control transfers, so the
operator-visible `TunerName` field carries the running firmware
version and a `+ PortaPack` tag when a PortaPack / Mayhem build is
detected. The HF+ driver appends its firmware version the same way.

### RTL-SDR tested combinations

| Device | Tuner | Notes |
| --- | --- | --- |
| **NooElec NESDR Smart v5** | R820T2 | 0.5 ppm TCXO, software-controllable bias-tee. Use `bias_tee: true` in config to power an external LNA via the SMA. |
| NooElec NESDR Smart (v4 and earlier) | R820T2 | TCXO; no bias-tee on early units. |
| Generic RTL-SDR Blog v3 / v4 | R820T2 / R828D | Bias-tee on most units. |
| Plain RTL2832U DVB-T sticks | R820T | No TCXO; expect a few ppm offset — set `ppm:` in config after measuring. |

> **"RTL2838U" dongles are already supported.** Many economy SDRs are
> marketed or labelled by their demodulator/USB-bridge chip — the
> **RTL2838U** — which is a variant of the RTL2832U, *not* a tuner.
> These units enumerate as `0x0bda:0x2838` (and usually report
> `RTL2838UHIDIR` in `gophertrunk sdr list`); the actual tuner inside is
> an R820T2 or R828D, both supported above. If your dongle says "RTL2838",
> it works out of the box — no extra driver needed.

If you have a v5 (or any modern dongle with a bias-tee) and want to
power an LNA, the config snippet looks like:

```yaml
sdr:
  devices:
    - serial: "00000001"      # whatever `gophertrunk sdr list` shows
      role: control            # or voice / auto
      ppm: 0                   # 0 is fine for TCXO-equipped units
      gain: "auto"             # TENTHS of a dB, not dB — "496" = 49.6 dB
      bias_tee: true           # 5V on the SMA — only enable if you want it
```

> **Always set `gain:` explicitly.** A device listed in
> `sdr.devices[]` with no `gain:` key opens at whatever the librtlsdr
> default chose for the tuner — typically a middle-range fixed value
> that's too low for many LNA + antenna combinations. The field
> symptom is "voice grants land on a Voice SDR but every call ends
> `reason=timeout` with an empty WAV" (issue #356 follow-up). The
> daemon now surfaces this at startup with `sdr: no gain configured
> for device ...`; if you see that line, set `gain: "auto"` for AGC
> or pick a tenth-dB value that matches your front-end.

> **`gain:` is in TENTHS of a dB, not whole dB.** This is the most
> common first-run footgun for operators coming from SDRTrunk / OP25 /
> gqrx, which all take whole dB. In GopherTrunk `"320"` = 32 dB and
> `"496"` = 49.6 dB; a bare `"32"` is parsed as **3.2 dB**, which the
> driver then snaps to the bottom of the tuner's gain ladder, leaving
> the radio effectively deaf (no control-channel lock, no decodes).
> Multiply your usual dB figure by 10, or use `"auto"`. The daemon now
> warns at startup (`gain looks like dB, not tenths-of-dB ...`) when a
> bare integer gain parses to ≤ 5.0 dB, and logs the applied gain in dB
> on every device (`sdr: gain set ... gain_db=...`). A decimal form like
> `"32.0"` is taken as whole dB, so that works too.

> **Multi-site `role: wideband` dongles: prefer `gain: "auto"`.** Every
> tap on a wideband dongle shares one antenna, one centre and one gain.
> A single *fixed* gain can't serve sites of differing strength: a value
> chosen so the strongest site doesn't clip leaves weaker co-tenants
> under-amplified, sitting dead and flat at the ADC noise floor — and the
> receiver's own post-discriminator AGC can't recover SNR that was lost
> at the converter. AGC (`gain: "auto"`) lets the front end run the band
> hot enough for weak sites to clear the floor; in field testing it took
> a co-tenant control channel from zero decoded TSBKs to hundreds (issue
> #749). The daemon warns at startup when a multi-tap wideband dongle is
> pinned to a fixed gain. A genuinely weak/distant site may still not
> survive a shared capture even under AGC — give it its own dongle.

### HackRF tested combinations

| Device | PID | Coverage | Gain chain | Bias-tee | Notes |
| --- | --- | --- | --- | --- | --- |
| **HackRF One** | `0x6089` | 1 MHz – 6 GHz, half-duplex 8/10/20 MSPS | RF amp (on/off, +14 dB) + LNA (0–40 dB / 8 dB steps) + VGA (0–62 dB / 2 dB steps) | +3.3 V on `ANT` (HW rev 6+) | Single SMA antenna port. PortaPack add-on (Mayhem firmware) is auto-detected via the VERSION_STRING_READ control transfer — `gophertrunk sdr list` then shows `HackRF One + PortaPack`. |
| HackRF Jawbreaker | `0x604b` | 30 MHz – 6 GHz prototype | Same as One (MAX2837 + MAX5864) | None | Pre-production batch; functional but rarely seen in the field. |
| Rad1o | `0xcc15` | 50 MHz – 4 GHz | Same as One | None | Chaos Communication Camp 2015 badge; same firmware family as HackRF One, identical wire protocol. |

The HackRF has no hardware AGC. Passing `gain: "auto"` selects a
safe fixed split (LNA = 16 dB, VGA = 20 dB, RF amp off); positive
tenth-dB values are distributed across the three stages. The
firmware-reported board ID (BOARD_ID_READ) is the canonical model
identifier and takes precedence over the USB descriptor when the
two disagree.

```yaml
sdr:
  sample_rate: 8_000_000          # HackRF baseband; filter follows automatically
  devices:
    - serial: "0000000000000000a06064c8333819cf"
      role: control
      gain: "400"                  # 40 dB target distributed across LNA + VGA
      bias_tee: false              # set true to power an external LNA
```

### Airspy tested combinations

| Device | PID | Coverage | Max sample rate | Gain chain | Bias-tee | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| **Airspy R2** | `0x60a1` (`airspy`) | 24 – 1700 MHz | 10 MSPS | R820T LNA + Mixer + VGA (each 0–15) with per-stage AGC | +4.5 V on SMA | Most common variant. Identified by the USB Product string `Airspy R2`. Sample packing is switched off on every open, as on the HydraSDR: the firmware keeps it while powered, and another program that left it on would otherwise hand GopherTrunk samples it reads near full scale. |
| **Airspy Mini** | `0x60a1` (`airspy`) | 24 – 1700 MHz | 6 MSPS | Same as R2 | +4.5 V on SMA | Identified by its firmware banner (`AirSpy MINI …`) or its 6 / 3 MS/s rate table; the USB Product string reads `AIRSPY` on both boards. Same R820T tuner; smaller form factor and lower max rate. Packing is switched off on open, as on the R2. |
| **HydraSDR RFOne** | `0x38af:0x0001` or `0x1d50:0x60a1` (`hydrasdr`) | 24 – 1800 MHz | 10 MSPS | R828D LNA (0–14) + Mixer + VGA (each 0–15) with LNA / mixer AGC | +4.5 V on the ANT port | Airspy R2 successor with the same 12-bit real-sampling design. A `0x1d50:0x60a1` unit is listed under `hydrasdr` when its USB Product string names HydraSDR, under `airspy` otherwise. Frequency is sent as a 64-bit value and the bias tee uses the RFOne's own command, so it is not driven as an Airspy. Firmware that reports per-rate ADC widths (8–16 bit) is honoured; older firmware is 12-bit at every rate. Sample packing is switched off on every open (the firmware remembers it while powered, so an app that left it on would otherwise hand GopherTrunk a packed stream), and on firmware with selectable IF bandwidths the narrowest one covering the sample rate is set when streaming starts, as the vendor library does. The ANT port is used (CABLE1/CABLE2 selection is not exposed). On macOS no driver install is needed. |
| **Airspy HF+ Discovery** | `0x800c` (`airspyhf`) | 9 kHz – 31 MHz HF + 60 – 260 MHz VHF | 768 kSPS | HF AGC (firmware-managed) + HF attenuator 0–48 dB (6 dB steps) + +6 dB LNA preamp | +4.5 V on HF SMA | Most popular HF receiver. `gain: "auto"` enables firmware HF AGC; numeric values map to attenuator step + LNA preamp. |
| Airspy HF+ Dual Port | `0x800c` (`airspyhf`) | Same as Discovery | 768 kSPS | Same as Discovery | +4.5 V on the HF SMA only | Identified by the `DUAL` substring. The VHF SMA does not carry bias voltage. |
| Legacy Airspy HF+ | `0x800c` (`airspyhf`) | Same as Discovery | 768 kSPS | Same as Discovery | Hardware-revision dependent | Pre-Discovery hardware; uncommon. |

**Airspy R2 / Mini / HydraSDR `gain` values.** The number is not a true dB
figure. GopherTrunk divides it into steps of 30 (one stage step, nominally 3 dB)
and fills the three tuner stages **in order**: LNA first, then mixer, then VGA,
each 0–15. So `gain: 1350` is the maximum (15/15/15), `1320` is 15/15/14, and
`400` is LNA 13 with the mixer **and** the VGA at 0. A low value starves the
mixer and IF amplifier entirely, and the signal can fall to the ADC's noise floor
(a flat spectrum, no control-channel lock) even though the LNA is nearly at full
gain (#1321). Start near the top (`1200`–`1350`) and step down by 30–90 while the
decode holds, rather than starting low. `gain: auto` turns on the LNA and mixer
AGC with the VGA at a fixed mid value. The HydraSDR's LNA tops out at 14.
A fixed gain outside `1200`–`1350` is still applied as written, but logs a
startup WARN naming the LNA / MIX / VGA split it produces (#1431), so a
receiver that opens and never locks says why.

**Frequency correction (Airspy R2 / Mini, Airspy HF+, HackRF).** These
drivers ignore `ppm`: the frequency error has to be corrected in the radio.
An Airspy R2 or Mini keeps a correction in its own flash, written with
`airspy_calibrate` from the Airspy host tools (power-cycle afterwards). A
board whose correction was never written can sit several ppm off: in issue
#1438 two Minis were +4.4 and +4.5 ppm off (+3.4 kHz at 770 MHz): the
control channel locked, and P25 Phase 2 voice decoded nothing until the
receiver was changed to measure the carrier after the key-up. It now copes
with that much, but not with 4 kHz. The daemon now warns by itself when an
SDR's voice calls all sit the same ppm off, 1 kHz or more, and names the
remedy for its driver: see
[The SDR clock warning](voice-diagnostics.md#the-sdr-clock-warning). To see
how far off a radio is before that, turn on
[`log.voice_diagnostics`](voice-diagnostics.md): each call's record gives
the carrier offset in Hz and ppm, and the P25 `control channel locked`
line gives the control channel's.

**Per-stage gain (Airspy R2 / Mini / HydraSDR).** `gain_elements` sets the
tuner stages by name after `gain` is applied, as SoapyAirspy does: `LNA`, `MIX`
and `VGA`, each 0–15 (the HydraSDR's LNA is capped at 14). A stage left out
keeps what `gain` set, and `gain` still chooses the mode: with `gain: auto` the
LNA and mixer stay on AGC and a `VGA` value replaces the fixed mid value; with a
number the radio stays manual. The range WARN above is skipped when
`gain_elements` is set. Other SDRs ignore the key with a startup warning, so a
config shared between radios still opens.

```yaml
sdr:
  devices:
    - serial: "AIRSPY SN:..."
      role: wideband
      gain: "auto"            # LNA + mixer AGC
      gain_elements:
        VGA: 5                # instead of auto's fixed VGA 10
```

SoapyAirspy's own "auto" does not write the VGA at all, so it keeps whatever
VGA a previous manual setting left. When comparing GopherTrunk with a
SoapyAirspy run, set the VGA explicitly on both sides.

**Mixing an Airspy HF+ with RTL-SDRs (scanner only).** `sdr.sample_rate` is
shared by every SDR, and an HF+ cannot run an RTL-SDR's 2.4 MS/s. Give the HF+
its own rate with `sample_rate` on its `sdr.devices` entry (for example
`sample_rate: 768000`) and point the scan-list channels it should scan at it
with `device:`. This works only for a `role: voice` SDR that
`scanner.conventional` channels name, because the scanner then owns that radio
outright. The rate must be one the radio's firmware offers; otherwise the
radio is not used, and the log names the rate it would have run at. (Issue
#1260.)

**A narrow control SDR beside a wide voice SDR.** `sample_rate` on an
`sdr.devices` entry also works on a `role: control` SDR and on a `role:
wideband` SDR (#1411). An Airspy Mini tops out at 6 MS/s, an R2 runs 10 MS/s,
and a control channel decodes best at a moderate rate (see "Choosing a sample
rate" below). So run the Mini as the control SDR at 2.5 MS/s and the R2 as a
**voice-only** wideband SDR at 10 MS/s: `voice_taps` and no `channels:`, so it
records the grants the Mini decodes anywhere in its 10 MHz window. Every
reader of each radio's IQ is built from that radio's own rate, and
`GET /api/v1/devices` reports it as `sample_rate_hz`. Not on an `sdr.groups`
member (the group planner tiles every member at `sdr.sample_rate`), a shared
voice SDR or `role: auto`, and not with `sdr.input_sample_rate`.

```yaml
sdr:
  sample_rate: 2_400_000           # default for SDRs without their own rate
  devices:
    - serial: "MINI-SERIAL"
      role: control
      sample_rate: 2_500_000
    - serial: "R2-SERIAL"
      role: wideband
      sample_rate: 10_000_000
      center_freq_hz: 855_368_750  # every grant must fall within ±4.5 MHz
      voice_taps: 3                # no channels: the Mini supplies the grants
```

The R2 / Mini driver pins the device to `INT16_IQ` sample mode at
open-time and reads the firmware's advertised sample-rate table —
`SetSampleRate` then picks the closest available rate, so a
`sample_rate: 10_000_000` config selects the 10 MSPS slot on R2 and
a `sample_rate: 6_000_000` config selects the 6 MSPS slot on Mini
without per-device overrides. **For a single narrowband control
channel, don't reach for the top native rate** — see "Choosing a
sample rate" below. The HF+ driver does the same; it also reads
VERSION_STRING_READ to expose the firmware version in `TunerName`.

```yaml
sdr:
  sample_rate: 768_000             # HF+ Discovery max
  devices:
    - serial: "3652b46d6e6f8867"
      role: control
      gain: "auto"                 # firmware HF AGC handles the HF band well
      bias_tee: false              # set true to power an active HF antenna
```

### Choosing a sample rate

A wideband front-end like the Airspy R2 advertises native rates up to
10 MSPS, but a trunking **control channel is only ~12.5 kHz wide** and the
down-converter normalises it to 48 kHz before decode. Capturing at the top
native rate buys nothing for a single narrowband channel — and on some
units it actively *hurts*.

On an R2 captured at its native 10 MSPS, the same control channel — same
antenna, gain, and centre frequency — carried roughly **16 dB worse
in-channel SNR** than the identical signal captured at 2.5 MSPS (issue
#771: EVM 22.5% / demod SNR 9.5 dB versus 7.4% / 19.7 dB). The penalty
sits *inside* the channel, co-band with the signal, so no downstream
filtering removes it, and it is independent of gain (the same deficit shows
at 60 dB and 30 dB). The cause is front-end clock phase noise / reciprocal
mixing at the higher native clock — not clipping, and not GopherTrunk's
DSP, which is rate-invariant. The 2.5 MSPS capture locked; the 10 MSPS one
did not.

> **For a control-channel role, prefer a moderate native rate
> (~2.4–2.5 MSPS).** The `gophertrunk capture` default is `2_400_000` for
> this reason, and the tool prints a one-line hint if you ask for a high
> rate on a narrowband capture. Reach for a high native rate only when you
> genuinely need the wide IQ window — a wideband survey or several
> repeaters at once — and even then verify lock, because the same
> phase-noise penalty can still bite a narrowband channel sitting inside a
> wide capture. (TETRA's 25 kHz channels still decode fine at a moderate
> rate; the down-converter normalises them to 144 kHz.)

```yaml
sdr:
  sample_rate: 2_400_000           # moderate native rate for narrowband CC decode
  devices:
    - serial: "..."                # whatever `gophertrunk sdr list` shows
      role: control
      gain: "auto"
```

#### Will a different radio (e.g. Airspy Mini at 6 MSPS) avoid the deficit?

There is no way to promise this in advance — it has to be measured on the
radio in hand — but the physics narrows it down. The #771 deficit has two
possible sources and the two radios share one of them:

- The **Airspy Mini uses the same R820T2 tuner** as the R2, so the tuner's
  LO phase noise — the reciprocal-mixing term — is common to both. If that
  term dominates the deficit, a Mini will inherit it.
- The two radios **sample on different clocks** (the Mini's top native rate
  is 6 MSPS, the R2's is 10 MSPS). If the deficit is instead dominated by
  phase noise on the *sampling* clock, the Mini's lower top rate could be
  cleaner. That part is genuinely untested.

The one thing the #771 data does settle: **the deficit only appeared at the
R2's *top* native rate.** The same R2's decimated 2.5 MSPS slot was clean
and locked; only the native 10 MSPS was ~16 dB worse. 6 MSPS is the Mini's
*top* native rate, i.e. the same regime that bit the R2 — so it is exactly
the case you cannot assume is clean without checking. For a **single**
control channel on any of these R820T2 radios the safe answer is unchanged:
capture at a moderate/decimated rate (~2.4–2.5 MSPS) and it behaves like the
R2 did at 2.5 MSPS. If the goal is a **wide window covering several sites at
once** (the reason to reach for 6 MSPS at all), measure the top-rate capture
before relying on it — an RTL-SDR already covering that span in wideband
mode is a proven fallback that needs no new hardware.

#### Measuring the in-channel deficit on your own hardware

You don't have to guess whether a given radio/rate carries the deficit —
`replay -diag` reports the in-channel demod quality, so you can measure it
directly. Capture the *same* control channel at a moderate rate and at the
rate under test (same antenna, gain, and centre frequency — only
`-sample-rate` differs), then replay each with `-diag`:

```
# Same CC, two rates, on the radio under test (example: an Airspy Mini)
gophertrunk capture -freq 420900000 -sample-rate 2400000 -gain 600 -seconds 10 \
  -format f32 -out cc_lo.cfile -serial ""
gophertrunk capture -freq 420900000 -sample-rate 6000000 -gain 600 -seconds 10 \
  -format f32 -out cc_hi.cfile -serial ""

gophertrunk replay -in cc_lo.cfile -format f32 -sample-rate 2400000 \
  -protocol p25p1 -demod c4fm -tune-hz -812500 -diag
gophertrunk replay -in cc_hi.cfile -format f32 -sample-rate 6000000 \
  -protocol p25p1 -demod c4fm -tune-hz -812500 -diag
```

Compare the `demod` line each run prints:

```
siglab: demod (c4fm): EVM=7.4%  SNR≈19.7 dB  (n=… symbols)
```

A radio that is *clean at the higher rate* reports near-identical EVM/SNR at
both rates. A radio that is phase-noise-limited at its top rate reports the
higher rate several dB worse — on the R2, EVM went 7.4%→22.5% and demod SNR
19.7→9.5 dB (issue #771). The `-diag` line is emitted whether or not the
channel locks, so it works even when the higher rate no longer decodes.

## Linux

No package install is needed for the build itself; the driver only
needs USB-device permissions at runtime.

Add a udev rule so non-root processes can claim each dongle. One
file per family is fine:

```
# /etc/udev/rules.d/20-rtlsdr.rules
SUBSYSTEM=="usb", ATTRS{idVendor}=="0bda", ATTRS{idProduct}=="2832", MODE="0666"
SUBSYSTEM=="usb", ATTRS{idVendor}=="0bda", ATTRS{idProduct}=="2838", MODE="0666"

# /etc/udev/rules.d/21-hackrf.rules
SUBSYSTEM=="usb", ATTRS{idVendor}=="1d50", ATTRS{idProduct}=="6089", MODE="0666"
SUBSYSTEM=="usb", ATTRS{idVendor}=="1d50", ATTRS{idProduct}=="604b", MODE="0666"
SUBSYSTEM=="usb", ATTRS{idVendor}=="1d50", ATTRS{idProduct}=="cc15", MODE="0666"

# /etc/udev/rules.d/22-airspy.rules
SUBSYSTEM=="usb", ATTRS{idVendor}=="1d50", ATTRS{idProduct}=="60a1", MODE="0666"

# /etc/udev/rules.d/22-hydrasdr.rules (older RFOne units use the Airspy rule above)
SUBSYSTEM=="usb", ATTRS{idVendor}=="38af", ATTRS{idProduct}=="0001", MODE="0666"

# /etc/udev/rules.d/23-airspyhf.rules
SUBSYSTEM=="usb", ATTRS{idVendor}=="03eb", ATTRS{idProduct}=="800c", MODE="0666"
```

Reload udev (`sudo udevadm control --reload && sudo udevadm trigger`) and
unplug/replug the dongle.

Blacklist the kernel's DVB driver — only matters for RTL-SDR, but
the file is harmless to ship even on HackRF / Airspy-only hosts:

```
# /etc/modprobe.d/blacklist-dvb_usb_rtl28xxu.conf
blacklist dvb_usb_rtl28xxu
```

See [`install-linux.md`]({{ '/install-linux.html' | relative_url }})
for the full step-by-step including systemd service setup.

## macOS

IOKit lets user-space claim USB devices without rebinding the kernel
driver, so there's no kext to install and no driver swap to perform.
Plug in the dongle and run `gophertrunk sdr list`. See
[`install-macos.md`]({{ '/install-macos.html' | relative_url }}) for
the full step-by-step including the Gatekeeper bypass and launchd
service setup.

## Windows

Bind each dongle to **WinUSB** with Zadig (bundled in the Windows
installer — Start Menu → GopherTrunk → "Install RTL-SDR driver
(Zadig)") once per device. The same Zadig walkthrough also works
for HackRF, Airspy and Airspy HF+ — pick the device in the
dropdown, choose the WinUSB driver, click Replace. See
[`install-windows.md`]({{ '/install-windows.html' | relative_url }})
for the click-by-click walkthrough.

Airspy R2 / Mini in particular: the official Airspy installer
typically binds **libusbK**, which is not the in-box WinUSB.sys
GopherTrunk talks to. If `sdr list` shows the device but
`gophertrunk -config …` fails on open with `winusb: device rejected
request (ERROR_GEN_FAILURE …)`, re-bind to WinUSB via Zadig — the
hardware is reachable but the function driver is mismatched.

## Verifying the build

```sh
make build
./bin/gophertrunk sdr list
```

You should see one row per attached dongle with index, serial,
tuner type, and the supported gain values:

- **RTL-SDR** dongles report a `R820T2` / `R828D` / `E4000` / `FC0012` /
  `FC0013` / `FC2580` `TunerName` depending on what the driver detects
  on the RTL2832U.
- **HackRF** dongles report `MAX2839+MAX5864 (fw <version>)` —
  `<version>` is what the firmware returns via `VERSION_STRING_READ`,
  e.g. `git-2024.02.1`. A `+ PortaPack` suffix appears in `Product`
  when a Mayhem build is detected.
- **Airspy R2 / Mini** report `R820T (Airspy R2)` or
  `R820T (Airspy Mini)`; the variant is inferred from the USB
  descriptor's Product string.
- **HydraSDR RFOne** reports `R828D (HydraSDR RFOne)`.
- **Airspy HF+** reports `Airspy HF+ Discovery` /
  `Airspy HF+ Dual Port` / `Airspy HF+` (with a firmware suffix when
  available) for both `Product` and `TunerName` — there's no
  conventional tuner chip to name.

The `Driver` column reads `rtlsdr`, `hackrf`, `airspy`, `hydrasdr`,
or `airspyhf` for each row.

## Sharing one dongle across multiple repeaters

A single SDR can monitor several conventional DMR Tier II repeaters as
long as every carrier falls inside the dongle's IQ bandwidth. The
dongle is pinned to a centre frequency; an internal channelizer
extracts one narrow-band IQ stream per repeater and feeds an
independent T2 decoder for each. No extra hardware is needed beyond
the one dongle, and there is no per-repeater hardware re-tune.

Add a `role: wideband` entry to `sdr.devices` in your config:

```yaml
sdr:
  sample_rate: 2_400_000
  devices:
    - serial: "00000003"
      role: wideband
      center_freq_hz: 453_500_000
      channels:
        - frequency_hz: 453_125_000
          system: "regional-dmr-t2"
        - frequency_hz: 453_275_000
          system: "regional-dmr-t2"
        - frequency_hz: 453_775_000
          system: "regional-dmr-t2"
        - frequency_hz: 454_100_000
          system: "regional-dmr-t2"

trunking:
  systems:
    - name: "regional-dmr-t2"
      protocol: dmr-tier2
      # Tier II is conventional, but trunking.System.Validate()
      # requires a non-empty control_channels list. List the same
      # repeater carriers - the wideband engine ignores them when
      # choosing the state machine.
      control_channels:
        - 453_125_000
        - 453_275_000
        - 453_775_000
        - 454_100_000
      talkgroup_file: "/etc/gophertrunk/talkgroups-dmr.csv"
```

The daemon programs the dongle's tuner to `center_freq_hz` once, opens
a single IQ stream, and routes one decimated 48 kHz IQ stream per
configured `channels[].frequency_hz` into a separate DMR state
machine. Grants and `cc.locked` events fire per repeater frequency
just like they do for a dedicated dongle.

### Mixing DMR Tier II and Tier III on one dongle

A wideband dongle can host a DMR Tier III control-channel tap
alongside Tier II conventional carriers. Use `protocol: dmr` for the
T3 system, list the T3 control frequency under `control_channels`,
and have one of the dongle's `channels[]` entries point at that
frequency:

```yaml
sdr:
  devices:
    - serial: "00000003"
      role: wideband
      center_freq_hz: 851_500_000
      channels:
        - frequency_hz: 851_037_500    # T3 CC
          system: "regional-dmr-t3"
        - frequency_hz: 852_125_000    # T2 conventional carrier
          system: "neighbour-dmr-t2"

trunking:
  systems:
    - name: "regional-dmr-t3"
      protocol: dmr                    # Tier III trunked
      control_channels: [851_037_500]  # MUST include the wideband channel above
      dmr_band_plan:                   # REQUIRED for T3 voice (LCN → Hz)
        linear: { base_hz: 851_012_500, spacing_hz: 25_000, offset: 1 }
    - name: "neighbour-dmr-t2"
      protocol: dmr-tier2              # Tier II conventional
      control_channels: [852_125_000]
```

The engine picks the right state machine per channel (Tier III's
`ControlChannel` for `protocol: dmr`, Tier II's `ConventionalChannel`
for `protocol: dmr-tier2`).

A DMR Tier III voice-grant CSBK identifies its traffic channel by a
12-bit Logical Channel Number (LCN), not an absolute frequency, so the
T3 system **must** carry a `dmr_band_plan` to resolve LCN → downlink
Hz. Provide exactly one of:

- `linear` — a regular grid: `freq = base_hz + (lcn - offset) × spacing_hz`.
  Set `offset: 1` for sites that number LCNs from 1 (the common case).
- `table` — an explicit list of `{ lcn, freq_hz }` pairs for irregular
  sites.

Without it, T3 control-channel monitoring still works but every voice
grant is dropped with `decode.error stage=no-bandplan` (and the daemon
logs a warning at startup). Tier II carries its repeater frequency
directly and needs no band plan.

### P25 trunked control channel on a wideband dongle

A wideband dongle can also host a P25 control channel — Phase 1 (C4FM
or CQPSK / LSM) or Phase 2 (H-DQPSK TDMA). The configuration
mirrors the DMR Tier III case: the wideband channel sits on the
system's declared `control_channels`, and the engine decodes the TSBK
(Phase 1) or MAC PDU (Phase 2) chain inline. Voice grants ride on the
existing physical voice pool — see the "Limits" section below.

```yaml
sdr:
  devices:
    - serial: "00000003"
      role: wideband
      center_freq_hz: 851_500_000
      channels:
        - frequency_hz: 851_037_500       # P25 Phase 1 CC
          system: "regional-p25"

trunking:
  systems:
    - name: "regional-p25"
      protocol: p25                       # Phase 1
      control_channels: [851_037_500]     # MUST include the wideband channel above
      # For a system that actually transmits a linear/CQPSK waveform
      # (Linear Simulcast Modulation) rather than C4FM, opt in to the
      # linear-CQPSK demod path. NOTE: simulcast alone does NOT require
      # this — most simulcast systems are C4FM; set cqpsk only when a
      # strong, clean signal won't lock in C4FM (issue #935):
      # p25_phase1_demod_mode: cqpsk
```

For P25 Phase 2 use `protocol: p25-phase2`; the same per-system
`p25_phase2_*` knobs (trellis / RS / interleave / scrambler / clock
mode) that apply to a dedicated CC SDR apply to the wideband channel
too — see the trunking systems section of `config.example.yaml`.

### One SDR for control + voice (virtual voice pool)

Voice grants can also be decoded on the same wideband dongle that's
hosting the CC tap, as long as the grant frequency falls inside the
dongle's IQ window. Set `voice_taps: N` on the wideband entry; the
daemon spins up `N` per-grant DDC tuners that subscribe to the
dongle's IQ stream on demand and emit 48 kHz IQ centred on the grant
frequency — exactly what the existing P25 / DMR voice composer
chains expect. The result is a single SDR doing both jobs, with no
physical `role: voice` dongle required (for grants that fit in the
window).

```yaml
sdr:
  devices:
    - serial: "00000003"
      role: wideband
      center_freq_hz: 851_500_000
      voice_taps: 4               # allow up to 4 concurrent voice calls
      channels:
        - frequency_hz: 851_037_500
          system: "regional-p25"

trunking:
  systems:
    - name: "regional-p25"
      protocol: p25
      control_channels: [851_037_500]
```

This works identically for **DMR Tier III** — point the channel at a
`protocol: dmr` system instead. The only extra requirement is that the
T3 system carry a `dmr_band_plan` (see "Mixing DMR Tier II and Tier III
on one dongle" above): the voice composer can only follow a grant once
the decoder has resolved its LCN to a frequency, so a T3 system without
a band plan emits no voice grants for the taps to serve.

**Which SDR a call takes when two spans overlap.** A free `role: voice`
SDR is used first, as before. Otherwise a grant takes a voice tap on the
wideband SDR that decodes its system's control channel (`channels:`,
`control_hunt` / `control_system`, or `control_hunts:`), even when a
wideband SDR listed earlier in `sdr.devices` also covers the frequency
(#1602). That SDR is usually the one aimed at the site: on the report
that led to this, the other SDR received the same calls 19 dB weaker.
When that SDR has no free tap that can reach the frequency, the call
takes the first free one that can, in `sdr.devices` order, so the
preference never drops a call. A system no wideband SDR decodes keeps
that order.

**Timeslots count as separate calls.** A DMR carrier is 2-slot TDMA, so
one 12.5 kHz repeater can run *two* independent voice calls at once —
one on TS1, one on TS2. GopherTrunk treats `(frequency, timeslot)` as
the call identity: each slot's grant binds its own voice tap (or
`role: voice` SDR) and is tracked, recorded, and logged as a distinct
call. To follow both slots of a carrier simultaneously you therefore
need at least **two** voice taps/devices that cover the frequency; with
only one, the engine serves whichever slot it bound first and the other
slot waits for a free tap (or preempts by priority). Per-slot recordings
are disambiguated by a `_ts1` / `_ts2` suffix on the WAV filename, and
the slot is carried through the call log (`timeslot` column) and the
REST/SSE/gRPC call APIs.

The 2-slot interleaved voice decoder is the **default** for DMR
Tier II conventional and Tier III trunked systems: rather than relying
on the tap to isolate one slot, each call decodes its own timeslot from
the carrier's interleaved burst stream and is routed by the embedded
Link Control's talkgroup. DMR Tier I direct-mode is genuinely
single-slot and stays on the single-slot decoder. The per-system
`dmr_interleaved_voice` key is a tri-state override — leave it unset
for the per-protocol default, or set `true` / `false` to force it. A
few embedded-signalling constants (de-interleave order, EMB FEC, CRC
polynomial) still await a real-capture cross-check (see
[docs/status.md](status.md)).

How spillover works: when a grant's frequency lands *outside* the
wideband IQ window (more common on geographically spread P25 systems
than on a single-site DMR T3 cluster), the virtual tuner returns
out-of-band and the engine binds a physical `role: voice` SDR
instead — if one is configured. So a typical mixed setup keeps a
single physical voice SDR around as the spillover fallback while the
wideband dongle handles the in-window majority. With no physical
voice SDR present, out-of-window grants are dropped and the daemon
logs a one-shot warning that the grant frequency falls outside every
voice device's tuning window — widen `sample_rate` or move
`center_freq_hz` so the repeaters fit, or add a `role: voice` SDR to
cover the spillover (issues #379, #422).

CPU is roughly linear in `voice_taps`: each tap runs one NCO mixer +
polyphase resampler at the SDR rate during its call's lifetime;
between calls the tap consumes no CPU. The validator caps the value
at 8 to keep one wideband dongle bounded.

**An SDR whose clock is off.** The control channel and the voice taps share
the wideband SDR's one reference, and the control channel measures how far
off it is. Once a P25 control channel on the SDR shows its carrier and its
symbol rate off by the same ppm, the voice taps are moved by each channel's
frequency times that error, so voice arrives centred instead of a few kHz
off (P25 Phase 2 voice stops decoding about 3.4 kHz off, 4.4 ppm at
770 MHz). It is on by default; `sdr.clock_correction: false` switches it
off. Calibrating the SDR is still the real fix. See
[voice taps that follow the clock error](voice-diagnostics.md#voice-taps-that-follow-the-clock-error).

### Picking a centre frequency and bandwidth

The usable IQ band is `center_freq_hz ± sample_rate/2` with a 5 %
guard at each edge. At `sample_rate: 2_400_000` that's ±1.08 MHz of
usable spectrum either side of the centre. Put the centre frequency
such that every repeater you care about fits inside that window. The
config validator rejects out-of-band channels at load time with a
message that names the offending entry.

### Tuner strategy

`tuner_strategy` chooses how the dongle's wide IQ stream is sliced:

- `auto` (default) — picks `ddc` for ≤ 6 channels, `polyphase` above.
- `ddc` — one independent NCO mixer + rational resampler per channel.
  Linear cost in channel count; no constraint on the spacing between
  repeaters. Best for a handful (≤ 6) of repeaters.
- `polyphase` — one shared M-channel polyphase channelizer amortises
  the wide-band filter across all channels; a per-channel fine-tune
  DDC cleans up the residual. Wins on CPU once you have 7+ channels.
- `ols` — overlap-save. One shared FFT of the wide IQ per 20 ms block;
  each channel is then a small inverse FFT of the bins around it, so the
  cost grows little with the number of channels. It helps when one
  wideband SDR carries several channels, and TETRA channels (which force
  `ddc` otherwise). The device's voice taps and P25 Phase 2 signalling
  taps read the same transform: a call costs one small inverse FFT per
  block instead of its own down-converter over the whole wide stream. The
  SDR clock correction, the voice diagnostics record (`tap.converter:
  overlap-save`) and the lost-IQ count work as they do on the
  down-converter. While a hunt borrows the SDR, the engine skips its IQ
  and a call's shared tap gets none; the call counts that stretch as lost
  IQ, so its recording is marked partial. The cost is latency:
  output comes in 20 ms blocks, plus a 2.5 ms filter delay. It works
  with `control_hunt` / `control_hunts` and with TETRA channels.

  `ols` is opt-in: `auto` never picks it. It needs `sample_rate`/40 to
  be a whole number with only the factors 2, 3 and 5 (2.4 MS/s,
  2.048 MS/s, 3.2 MS/s and 10 MS/s all fit). A rate that does not fit
  gets a warning in the log and among the startup warnings, and the
  device runs `ddc` (its voice taps then keep their own down-converters).
  `ols` has had one overnight on-air run so far (four P25 Phase 1 sites
  on an Airspy R2 at 10 MS/s, no IQ dropped on any call); please report
  what you see.

### Limits

- **DMR + P25 + NXDN + TETRA.** Wideband supports `protocol: dmr-tier2`
  (Tier II conventional), `protocol: dmr` (Tier III trunked control
  channel), `protocol: p25` (P25 Phase 1 trunked control channel — C4FM
  and CQPSK / LSM), `protocol: p25-phase2` (P25 Phase 2 H-DQPSK trunked
  control channel), `protocol: nxdn`, and `protocol: tetra` (a TETRA
  channel is channelised to its own 144 kHz tap, which forces the
  per-tap `ddc` strategy, and gets four same-carrier voice taps so its
  timeslot voice follows on that tap). Two TETRA systems whose control
  channels both sit inside one span (e.g. 467.9125 and 467.875 MHz in a
  200 kS/s capture) decode concurrently this way — on a single
  `role: control`/`auto` tuner the hunter follows systems one at a time
  and camps on the first that locks.
- **Trunked voice on the same wideband dongle.** With `voice_taps`
  set, the daemon allocates per-grant DDC tuners from the dongle's
  IQ stream so DMR T3 / P25 Phase 1 / P25 Phase 2 voice grants
  decode inline without a physical `role: voice` SDR — see the
  "One SDR for control + voice" section above. Voice grants whose
  frequency falls **outside** the wideband IQ window still spill
  over to a physical `role: voice` SDR (when configured), so a
  single backup voice dongle covers the edge cases on
  geographically spread systems. Setups with `voice_taps: 0` (or
  unset) keep the legacy behaviour where every voice grant routes
  to the physical pool. DMR Tier III additionally requires the
  system's `dmr_band_plan` (LCN → frequency) before any voice grant
  — virtual or physical — can be followed.
- **DDC-with-real-signal RX limits.** The wideband engine's per-tap
  DDC (when the SDR sample rate is higher than 48 kHz) uses the same
  Kaiser anti-alias prototype as the single-channel ccdecoder path,
  so live captures with the same SNR characteristics that lock on a
  dedicated dongle also lock here. The in-package end-to-end test
  exercises the engine wiring at the bank's native per-tap rate
  (48 kHz) where the resampler is a no-op; full validation at a
  decimating wideband rate against a TX-side filter cascade that
  mirrors the RX matched filter is a planned follow-up.
- **CPU scales with channel count.** Eight DDC taps at 2.4 MS/s is a
  few percent of one modern x86 core; the polyphase mode lands lower
  at the same count.

## Remote rtl_tcp SDRs

`rtl_tcp` ships with librtlsdr and exposes a single RTL-SDR dongle
over a TCP socket. GopherTrunk's `rtltcp` driver consumes the same
wire protocol SDR++, Gqrx, and OpenWebRX speak, so any host with a
USB-attached RTL-SDR can publish its radio to the daemon.

Typical layout:

- **Antenna host** (Raspberry Pi / Mac mini at the antenna, USB
  range from the antenna minimised): run `rtl_tcp -a 0.0.0.0 -p 1234`
  against the local dongle.
- **Daemon host** (the box with CPU + storage for decode): list the
  endpoint under `sdr.rtl_tcp` in `config.yaml`.

```yaml
sdr:
  sample_rate: 2_400_000
  rtl_tcp:
    - addr: "192.168.1.50:1234"
      serial: "antenna-pi"   # generator fills this from addr when blank
      role: control           # control | voice | auto
      ppm: 0
      gain: "auto"            # "auto" or tenths-of-dB ("496" = 49.6 dB)
      bias_tee: false
      connect_timeout_ms: 3000
```

Each entry becomes a pool device alongside any local USB dongles —
the engine roles them via the same hint matcher (`control` /
`voice` / `auto`) and the broker / fan-out path is the same as
local SDRs, so the live spectrum panel, baseband recorder, and CC
decoder all work against remote sources.

**Limitations:**

- One client per `rtl_tcp` endpoint (the upstream protocol is
  single-tuner).
- Plaintext over TCP. Keep it on a trusted network, or tunnel it
  through SSH / WireGuard / Tailscale before exposing it.
- Bias-tee + advanced rtlsdr-only knobs (direct sampling, offset
  tuning, IF gain) are wired through but rely on the remote
  running librtlsdr ≥ 0.7. Servers that ignore those commands
  silently no-op them.

`gophertrunk power -rtltcp host:port` sweeps an rtl_tcp dongle and logs
rtl_power-style CSV without the daemon ([Power sweep](power-sweep.html)),
and the [Termux builds](termux.html) run against an rtl_tcp driver app on an
Android phone.

**Diagnostics:** the daemon logs `rtltcp: connected addr=... tuner=...`
on each successful Open, `dial: connection refused` if the remote
isn't listening, and `header magic = "..."` if the address points
at something that isn't an `rtl_tcp` server.

## Remote SoapySDRServer SDRs

`rtl_tcp` is hardcoded to 8-bit unsigned IQ, so it throws away the
dynamic range of professional hardware. For high-bit-depth radios —
Ettus USRP, LimeSDR, bladeRF, HackRF, Airspy, RTL-SDR, SDRplay, and
anything else with a SoapySDR driver — GopherTrunk's `soapyremote`
driver speaks the [SoapyRemote](https://github.com/pothosware/SoapyRemote)
wire protocol directly, in pure Go with no CGO and no SoapySDR C
libraries. It carries 16-bit (`CS16`) or 32-bit float (`CF32`) IQ and
controls frequency, sample rate, and gain over SoapyRemote's RPC.

Typical layout:

- **Antenna host**: install SoapySDR + the device's Soapy module and
  run `SoapySDRServer --bind` against the local radio (default port
  55132).
- **Daemon host**: list the endpoint under `sdr.soapy_remote` in
  `config.yaml`.

```yaml
sdr:
  sample_rate: 2_400_000
  soapy_remote:
    - addr: "192.168.1.60:55132"  # bare host gets :55132 appended
      driver: "uhd"               # SoapySDR device key (blank = first device)
      args: ""                    # extra make() kwargs "k=v,k=v" (see below)
      master_clock_rate: 0        # USRP master clock in Hz; 0 = device default
      serial: "usrp-roof"         # generator fills this from addr when blank
      role: control               # control | voice | auto
      format: "CS16"              # CS16 (16-bit, default) or CF32 (float)
      stream_protocol: "tcp"      # tcp (default/only for now)
      stream_mtu: 0               # stream endpoint MTU in bytes; 0 = default 1500
      ppm: 0                      # best-effort (driver-dependent)
      gain: "auto"                # "auto" or tenths-of-dB ("300" = 30.0 dB)
      bias_tee: false             # best-effort (driver-dependent)
      connect_timeout_ms: 3000
```

Each entry becomes a pool device alongside any local USB dongles and
`rtl_tcp` endpoints, roled through the same hint matcher, with the same
broker / fan-out path.

#### Wideband, DC-avoid and the rest of `sdr.devices` on a network SDR

A network entry (`sdr.soapy_remote`, `sdr.rtl_tcp`, `sdr.iio`,
`sdr.ka9q_radio`, `sdr.sidecar`) says how to reach a radio. What the radio
*does* is said by an `sdr.devices` entry with the **same serial**, which then
becomes that radio's plan (#1404). The plan takes everything `sdr.devices`
supports: `role: wideband` with `center_freq_hz`, `channels:`,
`conventional:`, `voice_taps`, `tuner_strategy`, `control_hunt` and
`control_hunts`; an
`sdr.groups` membership; `sample_rate`; and `dc_avoid`, `iq_correct` and
`iq_invert` on a control SDR. A LimeSDR Mini covering a P25 site's
2.35 MHz with two voice taps:

```yaml
sdr:
  sample_rate: 3_200_000
  soapy_remote:
    - addr: "127.0.0.1:55132"
      driver: "lime"
      serial: "lime-mini"
      format: "CS16"
      gain: "450"
      antenna: ["LNAW"]
  devices:
    - serial: "lime-mini"           # the same radio: this is its plan
      role: wideband
      center_freq_hz: 770_781_250
      voice_taps: 2
      tuner_strategy: ddc
      channels:
        - { frequency_hz: 769_606_250, system: "King George County" }
        - { frequency_hz: 770_806_250, system: "King George County" }
```

Or the minimum fix for a zero-IF control channel on a network radio:
`{ serial: "lime-mini", role: control, dc_avoid: true }` under `devices:`.

The two entries are one radio. Put `role` on the plan only, and set `gain` /
`ppm` on either entry (the plan's wins if it sets one; set both only if they
agree). USB-only keys (`blog_v4`, `narrowband_filter`, `fpga_dc_block`) are
refused on a plan. Like any `sdr.devices` entry, a plan makes the list an
allowlist for local USB SDRs: an attached dongle that no entry names is left
closed (it may belong to another program). Network SDRs in their own sections
open either way. Serials are matched the way the pool matches them (case and
surrounding spaces ignored), so two entries that would bind the same radio
cannot pass as different ones.

### USRP B210 (UHD) — local setup

There is no native/local UHD backend — USRP support goes through the
`soapyremote` driver above, because UHD needs vendor C libraries that
are out of scope for the zero-CGO build. That path works fine on a
**single machine**: run `SoapySDRServer` locally and point GopherTrunk
at `127.0.0.1`, so the daemon still talks pure-Go SoapyRemote over a
loopback socket while UHD drives the B210.

On Ubuntu 24.04:

```sh
# 1. Install SoapySDR + the UHD module + UHD itself.
sudo apt install soapysdr-tools soapysdr-module-uhd uhd-host
sudo uhd_images_downloader           # one-time FPGA/firmware images for the B210

# 2. Confirm UHD sees the B210 through SoapySDR.
SoapySDRUtil --find="driver=uhd"     # should list your B210 by serial

# 3. Serve it on loopback (leave running; default port 55132).
SoapySDRServer --bind=127.0.0.1:55132
```

Then in `config.yaml`:

```yaml
sdr:
  sample_rate: 6_144_000            # exact ÷10 of the 61.44 MHz master clock below
  soapy_remote:
    - addr: "127.0.0.1:55132"
      driver: "uhd"
      master_clock_rate: 61_440_000 # B210: makes sample_rate an exact divisor
      role: control                 # control | voice | auto
      format: "CS16"                # 16-bit IQ (keeps the B210's dynamic range)
      gain: "auto"                  # or TENTHS of a dB — "300" = 30.0 dB, not "30"
      # args: "antenna=RX2"         # non-default port / subdev via make() kwargs
```

B210 specifics worth knowing before the first run:

- **Master clock / sample rate.** A USRP only delivers rates that are
  integer decimations of its master clock; UHD silently *coerces* a
  non-divisor request to the nearest achievable rate. GopherTrunk reads
  the delivered rate back over the RPC and clocks every down-converter
  and symbol loop from it, so a coerced rate stays decode-correct — but
  for a clean exact-divisor stream, set `master_clock_rate: 61_440_000`
  and pick a `sample_rate` that divides it (e.g. `6_144_000` = ÷10,
  `2_048_000` = ÷30). Issues #402 / #550.
- **Gain is in TENTHS of a dB** (like every device here) — `"300"` is
  30 dB, a bare `"30"` is parsed as 3.0 dB. Use `"auto"` for AGC where
  the front end supports it.
- **Antenna / subdev** on a multi-port B210 go through the free-form
  `args` string as SoapySDR `make()` kwargs (e.g.
  `args: "rx_subdev_spec=A:0,antenna=RX2"`), since there is no dedicated
  `antenna:` key.
- The SoapyRemote path is wire-protocol-complete, unit-tested against a
  mock server, and **field-tested on air against real USRP X310 and B210
  rigs** (single-branch reception; MRC diversity combining is still
  experimental pending a broader on-air A/B). Field reports from other
  SoapySDR-supported radios are welcome.

> **macOS loopback caps the stream MTU — bind to your NIC IP, not
> `127.0.0.1`.** macOS limits the MTU on the loopback interface (`lo0`),
> so a local `SoapySDRServer` bound to `127.0.0.1` can't negotiate a jumbo
> `stream_mtu` — the stream falls back to the small loopback frame size and
> a high-rate USRP can overrun. The workaround, even when the server and
> GopherTrunk run on the **same** Mac, is to bind `SoapySDRServer` to the
> host's real NIC address and point `addr:` at that same IP:
> `SoapySDRServer --bind=192.168.1.50:55132` with
> `addr: "192.168.1.50:55132"`. Linux loopback has no such cap, so
> `127.0.0.1` is fine there. This is only relevant when you raise
> `stream_mtu` above the ~1500-byte default (issue #876).

For a B210 the `args` string is where the UHD device selection lives, e.g.
`args: "type=b200,num_recv_frames=512,recv_frame_size=16384"` alongside
`master_clock_rate: 61_440_000` and `sample_rate: 6_144_000`.

### Field-tested example: networked USRP X310

The B210 recipe above runs `SoapySDRServer` on loopback, but the same driver
works over the network — the antenna host runs `SoapySDRServer` bound to the
radio's NIC and the daemon connects across the LAN. This config, contributed
from real field use of a networked X310 (issue #876), shows a full UHD
`args` string driving subdev/antenna selection, a GPSDO clock/time reference,
and the bias tee — all passed through to the remote `make()`:

```yaml
sdr:
  sample_rate: 6_250_000              # ÷32 of the X310's 200 MHz default clock
  soapy_remote:
    - addr: "10.110.162.1:23313"      # antenna host running SoapySDRServer
      driver: "uhd"
      # UHD device-selection kwargs go here (num_recv_frames/recv_frame_size
      # are fine too). But remote:mtu / remote:window are SoapyRemote STREAM
      # args — set the MTU under stream_mtu below, not in args (config load
      # rejects remote:* here).
      args: "addr=10.110.162.17,rx_subdev_spec=A:0,antenna=RX1,clock_source=gpsdo,time_source=gpsdo"
      format: "CS16"
      role: "auto"
      gain: "750"                     # 75.0 dB, set manually — see gain note below
      bias_tee: true                  # do NOT also put enable_bias_tee=1 in args (duplicate)
      stream_mtu: 8192                 # jumbo-frame link; sizes SETUP_STREAM + window
      connect_timeout_ms: 20000
```

**Per-channel antenna selection (`antenna:`).** Set the RX antenna port with the
dedicated `antenna:` list, applied in channel order via SoapySDR `setAntenna`
after the device opens — **not** with `antenna=` in `args`. An `antenna=` in the
flat args string only reaches the device `make()`, and on drivers like SoapyUHD
`antenna` is a per-channel *runtime* setting, so the make kwarg is silently
dropped and the port never changes (an X310 stays on its default RX port
regardless of what you write). GopherTrunk now rejects `antenna=` in `args` and
points you here.

Use `antenna:` for both cases — a single receiver and MRC diversity:

```yaml
  soapy_remote:
    # Single receiver (non-diversity): pin the one RX channel's port. Pair with
    # rx_subdev_spec in args to pick the daughterboard (SoapyUHD maps channel 0
    # onto it); antenna: sets that channel's port.
    - addr: "10.110.162.1:23313"
      driver: "uhd"
      args: "addr=10.110.162.17,rx_subdev_spec=A:0,clock_source=gpsdo,time_source=gpsdo"
      antenna: [RX1]                  # RX1 on the single RX channel
      format: "CS16"
      gain: "750"

    # MRC diversity: two RX channels A:0 B:0 (a space inside a value is fine —
    # args only split on commas). RX1 on channel 0, RX2 on channel 1.
    - addr: "10.110.162.1:23314"
      driver: "uhd"
      args: "addr=10.110.162.17,rx_subdev_spec=A:0 B:0,clock_source=gpsdo,time_source=gpsdo"
      diversity: mrc                  # opens RX0+RX1, phase-coherent combine
      antenna: [RX1, RX2]             # RX1→channel 0, RX2→channel 1
      format: "CS16"
      gain: "750"
```

`antenna:` accepts at most two entries; more than one requires `diversity: mrc`
(only one RX channel is opened otherwise). `antennas:` (plural) is the legacy
spelling and still works, but setting both — or putting `antenna=` in `args` — is
rejected. Pick one.

Port names are device-specific and do **not** transfer between radios: a B210
offers `TX/RX` and `RX2`, a TwinRX offers `RX1` and `RX2`. GopherTrunk checks the
requested name against the device's own `listAntennas` and fails to open naming
the ports that exist, then reads the antenna back after setting it — so the log
line reports what the radio did, not what was asked for.

**Checking that both diversity branches are alive.** Under `diversity: mrc`
GopherTrunk logs a per-branch line when the stream starts and every 30 s
afterwards:

```
soapyremote: MRC diversity branches addr=… branch_dbfs="ch0=-31.2 ch1=-33.8" \
  reference_branch=0 calibrated=true coherence=0.93 branch_gain_db=-1.8 \
  branch_phase_deg=41.2 mode=tracking updates=812 holds=3
```

Read it in this order:

- **`coherence`** is the one that matters. It is |rho| between the two branches,
  measured on the whole wideband stream, and it answers "are these two receivers
  seeing the same signal?". Roughly, |rho| = SNR/(1+SNR) for the whole span, so
  it is diluted by every kHz of noise-only bandwidth around your carrier — a
  narrow strong channel in a wide quiet span reads low even when it decodes
  perfectly. That is fine: the lock gate scales with the estimation window (the
  WARN prints the actual `lock_gate`), so the combiner calibrates whenever the
  estimate is trustworthy, not when the number looks impressive. If coherence
  sits at the gate's floor, the antennas are seeing different things (wrong band,
  wrong polarisation, far enough apart that each carrier arrives with its own
  phase — see the limitation below) — or one branch is buried under its own
  front-end noise floor: check `branch_dbfs`, and if one branch sits far below
  the other, fix that branch's gain staging (raising ITS gain genuinely helps in
  that case, because a converter floor does not scale with RF gain).
- **`branch_dbfs`** — both branches should sit within a few dB of each other. If
  one is far down the line becomes a WARN naming the dead branch: an antenna,
  connector or per-channel-gain problem on that receiver, not a decode problem.
  The second receiver is gained automatically (`gain:` is applied to every open
  RX channel), so a branch is never left at the driver default.
- **`branch_phase_deg`** tells you which kind of front end you have, with no
  capture needed. On a shared-LO single-chip radio (B210/AD9361) it is a
  constant. On two receivers with independent PLLs — an X310 with two TwinRX
  cards, `rx_subdev_spec=A:0 B:0` — it walks, because they are frequency-locked
  to a common reference but their relative phase is random at each lock. That
  walk is why `mrc` re-estimates and smooths rather than freezing a constant.
- **`holds`** climbing while `updates` stays flat means windows are being
  rejected by the coherence gate — the same story as a low `coherence`.

A WARN about receiving fewer channels than requested means the remote streamed
only one channel despite the 2-channel request: check the device really has a
second RX channel and that the `SoapySDRServer` accepted the request (its debug
log is in the diagnostics note below).

**`diversity: mrc-static`** is an escape hatch that estimates the branch gain
once and freezes it — the pre-tracking behaviour. Use it to A/B the update policy
in isolation on hardware where the phase really is constant.

**Capturing the branches for offline work (`diversity_capture`).** Every other IQ
tap in GopherTrunk sits *downstream* of the combiner, so an ordinary capture has
already had one combiner applied and cannot be replayed through a different one.
`diversity_capture` is the only tap that sees the branches before they are
combined:

```yaml
  soapy_remote:
    - addr: "10.110.162.1:23313"
      diversity: mrc
      diversity_capture: "iq/mrc/x310"   # path PREFIX
      diversity_capture_seconds: 5       # 1..1200; two CS16 branches are tens of MB/s
                                         # at high rates (1 GiB/branch cap regardless)
      diversity_capture_format: flac     # optional: cs16 (default) or flac
```

It writes `x310.br0.cs16`, `x310.br1.cs16` and `x310.diversity.json` once per
stream. Each branch file is a plain headerless cs16 capture, so it plays through
`gophertrunk replay -format cs16` on its own. A datagram that did not carry both
branches is dropped from *both* files and counted in the sidecar, so sample *i*
of one file is always simultaneous with sample *i* of the other.

`diversity_capture_format: flac` swaps the container for lossless two-channel
FLAC (`x310.br0.flac`, …), typically 30–50% smaller — useful for the long
narrowband captures the offline A/B wants (120 s at 200 kS/s is ~96 MB per
branch as cs16). It is bit-exact: a `.flac` branch decodes to the identical
int16 samples its `.cs16` twin would carry, the alignment invariant is
unchanged, the replay driver mounts `.flac` by content sniffing, and the
diversity harness reads either container. FLAC needs a capture rate ≤ 1 MS/s
(the STREAMINFO ceiling, and the encode runs on the stream goroutine); above
that the capture falls back to cs16 with a warning.

Replay it to compare combiners and measure the phase drift directly:

```
GT_DIVERSITY_CAPTURE=iq/mrc/x310.diversity.json \
GT_DIVERSITY_TUNE_HZ=-87500 \
  go test ./cmd/gophertrunk -run TestDiversityCombinerReplay -v
```

That prints two coherence traces and decodes eight arms, all scored by
CRC-clean BSCH count. Decode yield is the verdict; do not conclude anything from
EVM or from how the constellation looks.

**The two coherence traces are the important part.** The first is measured on
the wideband stream — what the driver's combiner actually sees. The second is
measured after each branch goes through the per-channel DDC. If narrowband
coherence is high where wideband coherence is low, the branches *do* agree on
the target channel and the single wideband gain is the limitation, exactly as
the note under Limitations predicts for widely separated antennas; no amount of
tracking will rescue it, and the `nb-*` arms are the ones to look at. If
narrowband coherence is also low, the two receivers are not seeing the same
signal at all and no combiner will help.

The arms:

| Arm | What it is |
| --- | --- |
| `branch0-only`, `branch1-only` | each receiver alone — the baseline any combiner has to beat |
| `wb-static`, `wb-tracking` | today's driver behaviour: one complex gain for the whole span, frozen or tracked |
| `wb-irc-blind` | MMSE-IRC on the wideband stream. Expected to match `wb-tracking`: without a training sequence the channel estimate is a power-weighted blend of every signal in the span, so the null is steered at a mixture. Carried so that claim is checked against real air rather than assumed |
| `nb-static`, `nb-tracking` | one gain per narrowband channel, combined **after** the DDC — the per-channel combining the wideband limitation calls for, not built into the daemon |
| `nb-branch0-only` | the narrowband baseline the `nb-*` arms have to beat |

Nothing here changes what the daemon does. These are measurements; a combiner
becomes a default only after a capture says it earns it.

Two operational notes from that deployment:

- **Prefer a manually chosen gain over AGC.** On UHD front ends, dial in the
  gain with a familiar SDR app first (e.g. SDR++), then set that value here in
  tenths of a dB — a bare integer is ALWAYS tenths, so `gain: "750"` is 75.0 dB
  and `gain: "820"` is 82.0 dB (write it as `"82.0"` if you prefer whole dB).
  `gain: "auto"` requests the device's
  AGC where it exists, but a fixed, known-good gain is more predictable for
  survey work where you want comparable signal levels run to run.
- **`SoapySDRServer` can be unstable.** Independent of GopherTrunk, the server
  has been observed to crash under load or on some devices; run it under a
  supervisor that restarts it, and see the diagnostics note below for turning on
  its debug log.

Once it is streaming, the whole toolset works against it — trunked
decode, plus the user-defined frequency-range survey in
[`hunt.md`]({{ '/hunt.html' | relative_url }}): `gophertrunk hunt
-survey -band 144:148 -band 420:470 …` sweeps the bands you name,
classifies every carrier, and streams the inventory to
`-survey-ndjson`. See that page for the SDR-selection and sweep flags.

**Limitations:**

- Receive only. One RX channel (channel 0), or channels 0 and 1 combined into
  one stream with `diversity: mrc`.
- MRC combines the **wideband** stream, so the single complex gain it estimates
  maximises SNR across the whole span rather than for one channel. That is exact
  only when the branches differ by a frequency-flat constant. Two antennas metres
  apart give each carrier its own phase difference, which one scalar cannot align
  — the symptom is a `coherence` stuck around 0.3-0.5 that no amount of tracking
  improves. Co-located, co-polarised antennas are the intended case.
- The IQ stream uses SoapyRemote's in-order **TCP** transport
  (`stream_protocol: tcp`), which opens two sockets to the server (a stream
  socket and a status socket, matching `SoapySDRServer`'s setup). UDP
  streaming with the windowed flow-control is a planned follow-up.
- `stream_mtu` sets the SoapyRemote stream endpoint MTU in bytes. It is sent
  to the server as the `remote:mtu` *stream* argument (the equivalent of
  `SoapySDR`'s `remote:mtu` knob) and used to size the client's flow-control
  window so both ends agree. Because it's a stream argument, not a `make()`
  kwarg, it cannot be expressed via `args`. Leave it `0` for SoapyRemote's
  default of 1500; raise it (e.g. `8192`) on jumbo-frame or high-throughput
  links.
- `stream_window` is worth setting explicitly on macOS servers. Left at `0`,
  GopherTrunk does not send `remote:window` and the **server** picks its own
  default socket-buffer size — which is host-dependent. `SoapySDRUtil --probe`
  reports it: one operator's Linux host defaulted to ~44 MB while their macOS
  host defaulted to **16 KiB**, and `SoapySDRServer` duly logged
  `Configured sender endpoint: … window=16 KiB`. At 1 MS/s CS16 over two
  diversity channels that is about 2 ms of buffer, so any scheduling hiccup on
  the server stalls its sender. If the probe shows a small window, set
  `stream_window` (e.g. `8388608`) rather than relying on the default.
- `args` passes extra SoapySDR device kwargs to the remote `make()` as a
  `"key=value,key2=value2"` string, merged with `driver` (an explicit
  `driver=` in `args` wins). Use it for server-side device selection and
  configuration that `driver` alone can't express — e.g. a USRP TwinRX needs
  `args: "rx_subdev_spec=A:0,antenna=RX1"`, and a UHD device can take
  `rx_subdev_spec`, `antenna`, `clock_source`/`time_source` (e.g. `gpsdo`),
  `enable_bias_tee`, and receive-buffer sizing like
  `num_recv_frames`/`recv_frame_size`. This is distinct from the top-level
  `serial`, which only names the virtual pool device locally.
  **Stream arguments do not belong here.** `remote:mtu`, `remote:window`, and
  `remote:prot` configure SoapyRemote's *stream* setup, which GopherTrunk builds
  itself — anything `remote:*` placed in `args` reaches `make()` and is silently
  dropped for streaming (you stay on the 1500-byte default). Config load now
  rejects those keys in `args` and points you at the dedicated `stream_mtu`,
  `stream_window`, and `stream_protocol` keys that actually take effect
  (issue #876).
- `ppm` (frequency correction) and `bias_tee` map to SoapySDR's
  `setFrequencyCorrection` / `writeSetting` and silently no-op on
  drivers that don't implement them.
- **USRP sample rates and the master clock.** A USRP only delivers rates that
  are integer decimations of its master clock, so UHD silently *coerces* a
  request that isn't an exact divisor to the nearest achievable rate. GopherTrunk
  reads the delivered rate back over the RPC (`getSampleRate`) and builds every
  per-channel down-converter / symbol clock from it — not from the requested
  value — so a coerced rate stays decode-correct instead of drifting the symbol
  clock (issues #402, #550). For a clean exact-divisor stream, pick a
  `sample_rate` that divides the master clock, and set `master_clock_rate` when
  the default clock doesn't divide your target: an X310's 200 MHz default already
  divides `6_250_000` (÷32), while a B210 needs `master_clock_rate: 61_440_000`
  to stream `6_144_000` (÷10) exactly. `master_clock_rate` is a convenience for
  putting `master_clock_rate=…` in `args`; an explicit value in `args` wins.
- `gain` is applied as a manual overall gain. AGC is disabled first on a
  best-effort basis, so a numeric gain still applies on front-ends that have
  no AGC at all (e.g. a USRP TwinRX, which rejects `set_rx_agc()`); use
  `gain: "auto"` to request AGC where the radio supports it.
- Plaintext over TCP. Keep it on a trusted network, or tunnel it
  through SSH / WireGuard / Tailscale.
- The RPC, stream framing, and TCP stream-setup choreography are byte-matched
  to SoapyRemote's source and exercised by the driver's tests; validate
  against a live `SoapySDRServer` before production use.

**Diagnostics:** the daemon logs `soapyremote: connected addr=...
format=... proto=...` on each successful Open, `make device:` with the
remote exception text when the server can't open the requested device,
and `dial: connection refused` if the server isn't listening.

On the server side, start `SoapySDRServer` with SoapySDR's debug log enabled to
see what UHD is doing with the device and stream setup:

```sh
SOAPY_SDR_LOG_LEVEL=DEBUG SoapySDRServer --bind=10.110.162.17:23313
```

(bind to the radio host's LAN address for a networked SDR, or `127.0.0.1` for
the loopback B210 recipe above). This is the first place to look when a device
opens but never streams, or when the server crashes on a client connect.

> **Note — upstream server crashes.** Some radios were observed crashing
> `SoapySDRServer` itself (a `zsh: segmentation fault` inside `libuhd`) when the
> client mis-spoke the stream protocol. A server should never crash on a client
> RPC, so that is an upstream UHD / `SoapySDRServer` robustness bug. GopherTrunk
> no longer provokes it now that the TCP `SETUP_STREAM` handshake and stream
> flow-control ACKs are byte-matched to SoapyRemote (issue #542). If you can
> still reproduce a server crash, please report it upstream at
> <https://github.com/pothosware/SoapyRemote/issues> with the server-side log.

### ADALM-Pluto, PlutoSky and other AD936x boards

PlutoSDR-class radios (Analog Devices' ADALM-Pluto, and Zynq + AD9361/AD9363
boards running Pluto-compatible firmware, such as OpenSourceSDRLab's PlutoSky,
issue #1329) can be reached two ways.

#### Native: `sdr.iio` (no SoapySDR, no libiio)

The board runs **iiod**, libiio's network daemon, on TCP port 30431, over
Ethernet or its USB-network link (`192.168.2.1` by default). GopherTrunk
speaks iiod's text protocol directly, so nothing has to be installed or built
on the host:

```yaml
sdr:
  sample_rate: 2_400_000
  iio:
    - addr: "192.168.2.1"     # or a hostname, host:port, or "ip:192.168.2.1"
      serial: "plutosky"
      role: control
      gain: "400"             # 40 dB (RX range about 0-73 dB); "auto" = AD9361 AGC (slow_attack)
      # rf_bandwidth_hz: 0    # 0 = follow sample_rate
      # rf_port: "A_BALANCED"
```

Check the board before starting the daemon. This changes no setting on it:

```sh
gophertrunk iio probe -addr 192.168.2.1 -out board.xml
```

It prints the iiod version, board model and firmware, the IIO devices with
their sample formats, whether `sdr.iio` can use the board (and if not, why),
the current RX LO, sample rate, bandwidth and gain, and the level of one
buffer of samples (RMS, peak, and the share at the ADC rail). `-out` saves the
board's device list (iiod's `PRINT` XML), which is what to attach to a bug
report. `-samples 0` skips the sample read. It exits non-zero when the board
can't be reached or `sdr.iio` would refuse it. Without GopherTrunk at hand,
`nc 192.168.2.1 30431` and typing `VERSION` also shows whether iiod answers.

What the driver does, all pinned to libiio v0.25 and SoapyPlutoSDR's source:

- **Devices.** It reads the board's context (`PRINT`) and needs the standard
  `ad9361-phy` and `cf-ad9361-lpc` IIO devices. A board without them, or whose
  RX sample format is not 16-bit little-endian signed (`le:S12/16>>0` on a
  Pluto), is refused at open with the reason.
- **Tuning** writes the RX LO (`altvoltage0` `frequency`); the range comes
  from the board's own `frequency_available`.
- **Sample rate** writes `ad9361-phy` and `cf-ad9361-lpc` `sampling_frequency`.
  Below 25 MHz/12 (≈2.083 MS/s) the PHY runs at 8× and the RX core decimates,
  as SoapyPlutoSDR does. Without a FIR filter the floor is 25 MHz/96
  (≈260.4 kS/s); config validation rejects a lower `sdr.sample_rate`. The RX
  analog bandwidth (`rf_bandwidth`) follows the sample rate unless
  `rf_bandwidth_hz` pins it.
- **Gain**: `auto` selects `slow_attack`; otherwise `manual` plus
  `hardwaregain` in whole dB. Under `auto` the AD9361 raises whatever it
  receives, noise included, to its own target level, so an absolute
  threshold such as a scan-list channel's `squelch_dbfs` screens nothing
  there. FM scan-list channels also need a carrier (their noise squelch),
  AM channels use carrier-to-noise and the digital modes their own frames,
  so a scan list works under either setting; a fixed gain is still the
  better choice for reading levels.
- **12-bit samples**, full scale 2048. Levels in dBFS, `squelch_dbfs` and the
  overload checks read like any other SDR.
- **No ppm trim.** A `ppm` hint is logged and ignored; the decoder's measured
  carrier offset is the correction to read.
- Samples stream on a second TCP connection, so a retune never waits behind
  sample data.
- **Another program's retune is undone.** iiod takes a retune from every
  program connected to the board and tells none of the others. While it
  streams, the driver reads the RX LO back every 2 s. If it is more than
  1 kHz from where GopherTrunk put it, the driver logs a WARN naming both
  frequencies, tunes the board back, and counts it. Up to 2 s of IQ before
  that came from the other program's frequency, so give each program its own
  board. `capture` prints the count and writes it to the sidecar
  (`capture_check.foreign_retunes`). `power` keeps the board where it is and
  measures the hop again instead (see `docs/power-sweep.md`).
- **Stopping a stream hands the buffer back.** The consumer's stream ends at
  once. Behind it the driver reads the transfer in flight to its end, sends
  the board `CLOSE` and waits for the answer, then closes the connection.
  It waits for as long as the board is still sending, so a slow link is not
  cut off in the middle of a buffer; a board that sends nothing for 300 ms,
  or is still sending after 2 s, is dropped.
  Closing the device waits for this, so `power`, `capture` and the daemon
  leave the board with no client. Before, the connection was dropped in the
  middle of a transfer, and a board that missed that one reset went on
  sending to the dead connection.
- **`open RX buffer: … i/o timeout` with a board that answers ping** means
  the board's iiod is still sending samples to another client that has
  stopped taking them, and it cannot answer a new `OPEN` until that client
  is gone. The other client is a paused or hung program with the receiver
  open, or an earlier session whose connection was cut without the board
  hearing of it (a cable or link-speed change, a host that was suspended or
  lost power). The board drops a dead client by itself, after anything from
  a few seconds to about 15 minutes, so try again; to clear it at once,
  close the other program or power-cycle the board. A second program that
  is reading normally does not cause this. `EBUSY` means another program
  holds the receiver in a mode that shuts others out.
- **The link to the board limits the rate.** iiod sends 32 bits per sample,
  so 2.4 MS/s needs about 77 Mbit/s and 4.8 MS/s about 154 Mbit/s. Samples
  the link cannot carry are lost on the board between buffers, so the IQ has
  holes and decodes suffer. Nothing on the host is dropped, so no drop
  counter sees it. The stream measures what arrives, and when it stays under
  90 % of the rate it logs once `iio …: the board delivers X MS/s of the
  Y MS/s configured`, with the rate that fits. In #1230 a PlutoSky on the LAN
  delivered about 2.3 MS/s of 4.8. Use wired gigabit Ethernet for high
  rates, or lower `sample_rate`.

The `iio: connected` log line prints the iiod version, `hw_model`,
`fw_version`, the RX device, its sample format and the full scale.

The one-shot tools take the board on the command line, since they read no
config file: `gophertrunk power -iio 192.168.2.1 …` sweeps it
([power sweep](power-sweep.html)) and `gophertrunk capture -iio 192.168.2.1
-freq …` records IQ from it. An `sdr.iio` entry in `config.yaml` is for the
daemon only.

What is confirmed on a real board (#1329, a PlutoSky on Pluto v0.38 and on
tezuka-v0.3.24 firmware): the probe connects, reads the device list, the
current settings and one buffer of samples at the right level, over the USB
link and over the LAN, from Linux with and without libiio and from Termux
over WLAN. The board's own device list is the driver's test fixture
(`internal/sdr/iio/testdata/plutosky_rev_c_context.xml`), and every
attribute the driver writes is checked against it. The daemon's decode path
(tune, stream, lock a control channel) is not yet confirmed on air
(#764/#771); reports are welcome on #1329. Design notes:
`docs/design/native-pluto-driver.md`.

#### Through SoapySDR: `sdr.soapy_remote`

If you already run SoapySDR, the **SoapyPlutoSDR** module wraps libiio: run
`SoapySDRServer` with that module on a host that can see the board, and point
`soapy_remote` at the server.

```sh
# On the host the board is plugged into (or that can reach it on the network):
# install SoapySDR, libiio and the SoapyPlutoSDR module, then check it is seen.
SoapySDRUtil --find="driver=plutosdr"
SoapySDRServer --bind=0.0.0.0:55132
```

```yaml
sdr:
  sample_rate: 2_400_000
  soapy_remote:
    - addr: "192.168.1.60:55132"   # the host running SoapySDRServer
      driver: "plutosdr"
      args: "uri=ip:192.168.2.1"     # the board's libiio URI: ip:<addr> or usb:<bus.dev>
      serial: "plutosky"
      role: control
      format: "CS16"
      gain: "400"                   # 40.0 dB of the RX gain's 0-73 dB range; "auto" = AD9361 AGC (slow_attack)
```

What the SoapyPlutoSDR module reports, so a config that disagrees fails for a
known reason (all from its source):

- **Device selection** is `uri=` (any libiio URI, e.g. `ip:192.168.2.1` or
  `usb:1.5.5`) or `hostname=` in `args`; with neither, libiio's default context
  is used. The board must expose the standard `ad9361-phy` and `cf-ad9361-lpc`
  IIO devices, which Pluto-compatible firmware does.
- **Tuning** 70 MHz to 6 GHz; **sample rates** from 25e6/96 ≈ 260.4 kS/s
  (25e6/384 ≈ 65.1 kS/s when the module is built with libad9361) up to
  61.44 MS/s. A board on USB 2.0 cannot sustain the top of that range; the
  ADALM-Pluto is usually run at a few MS/s.
- **One RX antenna port** (`A_BALANCED`), so leave `antenna:` unset.
- **One gain element** (`PGA`), 0–73 dB on RX; `gain: "auto"` selects the
  AD9361's `slow_attack` AGC.
- **12-bit samples.** The native RX format is CS16 with a full scale of
  **2048**, not 32768 (12-bit values, LSB-aligned). GopherTrunk reads the full
  scale the server reports and normalises by it, as SoapyRemote's own client
  does, so levels in dBFS, `squelch_dbfs` and the ADC-overload checks read
  correctly. Builds before issue #1329 divided by 32768 and read every Pluto
  signal 24 dB low. The `soapyremote: connected` log line prints
  `native_format`, `native_full_scale` and `cs16_full_scale`; on a Pluto
  `cs16_full_scale` should read `2048`.

Not yet confirmed on air with a Pluto or PlutoSky (#764/#771); reports are
welcome on #1329.

### Tracing the RPC conversation from GopherTrunk's side

The SoapyRemote wire carries no schema: a message is a call id followed by bare
tagged values, and the server dispatches on the id alone. When it logs

```text
[ERROR] ~SoapyRPCUnpacker: Unconsumed payload bytes 9
```

it is saying "the handler I dispatched to wanted fewer arguments than arrived" —
and it does not say which call, so from the server log alone you are guessing.
That guessing is how `SET_ANTENNA` sat on opcode 600 (`HAS_DC_OFFSET_MODE`)
through a release: the server logged unconsumed bytes, replied with a bool, and
the bool passed as success while no antenna was ever set.

`verbose_debug` on a `soapy_remote` source logs the other half of the
conversation — every request and response, decoded, plus the raw frame:

```yaml
log:
  level: debug              # the trace is emitted at DEBUG
sdr:
  soapy_remote:
    - addr: 10.110.162.1:23313
      verbose_debug: true   # diagnostic only; leave off for normal operation
```

```text
level=DEBUG msg="soapyremote: rpc >" addr=10.110.162.1:23313 seq=7
  call=SET_ANTENNA(501) args="call SET_ANTENNA(501), char 0x01, i32 0, str \"RX1\""
  bytes=41 hex="53 52 50 43 ..."
level=DEBUG msg="soapyremote: rpc <" addr=10.110.162.1:23313 seq=7
  call=SET_ANTENNA(501) args="void" bytes=1 hex="0e"
```

The decoded `args` are the useful part: line them up against the matching
handler in upstream's `common/ClientHandler.cpp` and an argument-shape or
opcode mismatch is visible directly. The `seq` pairs a request with its reply.
It is per endpoint, so a multi-radio config can trace one server at a time.

## ESP32 boards running ESP-SDR

ESPARGOS's [ESP-SDR](https://github.com/ESPARGOS/esp-sdr) firmware turns an
Espressif chip's own Wi-Fi / Bluetooth radio into a receive-only sampler.
GopherTrunk talks to the stock firmware's burst protocol over the board's
serial port, to the ESP32-S3's continuous IQ stream, and to an ESP32-S31
running the separate `esp32s31-stream` firmware over Ethernet, with nothing
installed on the host. **None of this is tested on
hardware yet**; the [design document](design/esp-sdr-driver.md) has the
protocols, the per-chip table and the sources.

What to expect:

- **About 1.85–2.95 GHz, depending on the chip.** The firmware accepts tuning
  from 100 to 6000 MHz, but the radio receives only around its own band, and
  nothing reports a failed tune. The ESP32-C5 also receives 5.18–5.8 GHz,
  which `power`, `capture` and the daemon tune to. Tuned outside
  the chip's measured band, GopherTrunk warns once; `gophertrunk espsdr survey`
  measures where a given board receives.
- **Bursts on every chip.** The board records up to 16,380 samples at 4 to
  80 MS/s, sends them, then records again. That suits power sweeps, the
  Spectrum view and snapshot captures, not decoding.
- **A continuous stream on the ESP32-S3**, over its native USB port only:
  15.625, 31.25, 62.5, 125 or 250 kS/s (8-bit samples at 250 kS/s, 16-bit
  below), about ±100 kHz usable at 250 kS/s. That is narrowband listening and
  decoding at 2.4 GHz. 8 bits leave about 48 dB between full scale and one
  count, a retune costs a gap of about 80 ms, and with the board's LO on a
  multiple of 20 MHz a spur sits at the band's centre (GopherTrunk warns).
- **A gain index, not decibels**, and a ±10 ppm crystal (±24 kHz at 2.4 GHz)
  with no correction on the board; GopherTrunk applies `-ppm` (fractions
  allowed) itself, and `gophertrunk espsdr ppm` measures it against a carrier
  of known frequency.
- **Firmware from 14 November 2026 or later.** Earlier builds have capture
  defects; flash a current build with the ESP-SDR browser installer.

```sh
gophertrunk espsdr list                       # USB serial ports, none opened
gophertrunk espsdr probe -port /dev/ttyACM0   # chip, firmware, limits, one test burst
gophertrunk espsdr probe -port /dev/ttyACM0 -stream 5s   # an S3: also 5 s of its stream
gophertrunk espsdr survey -port /dev/ttyACM0 -from 1700 -to 3100 -out survey.csv
gophertrunk espsdr ppm -port /dev/ttyACM0 -carrier 2412.5M -gain 300
gophertrunk power -espsdr /dev/ttyACM0 -f 2400M:2484M:100k -i 10 -out ism.csv
gophertrunk capture -espsdr /dev/ttyACM0 -freq 2440000000 -format cs16 -out ism.raw
gophertrunk listen -espsdr /dev/ttyACM0 -f 2350.5M -M usb -gain 600   # an S3's stream
```

In the daemon, list the board under `sdr.esp_sdr` (every key is in
`config.example.yaml`):

```yaml
sdr:
  esp_sdr:
    - port: "/dev/ttyACM0"
      center_freq_hz: 2_440_000_000
```

The board joins the SDR pool reserved (`dedicated`): no scanner or hunt
takes it. It runs at its own rate (the lowest of 16 MS/s or more its chip
offers, unless `sample_rate` names another), not `sdr.sample_rate`. At a
burst rate a decoder section may not name it. In the
**Spectrum** view it shows the board's own FFT when the firmware offers the
view's size at that rate (`spectrum: auto`; the board's LO tunes in whole
megahertz, so the view's centre can sit up to 0.5 MHz from the frequency
typed), otherwise a spectrum of each burst; the waterfall is snapshots
either way on most chips. **Signal Lab** captures the full band as bursts
back to back for the seconds asked; the capture is marked `bursts of N` and
cannot be decoded there (download it). A capture pauses the on-chip
spectrum for its length. Listening and the demodulating panels refuse the
board.

An ESP32-S3 on its native USB port can stream instead: give it one of the
stream rates, and a single-channel decoder section can name it (here M17 at
2400.5 MHz):

```yaml
sdr:
  esp_sdr:
    - port: "/dev/ttyACM0"
      serial: "esp-s3"
      sample_rate: 250000
      gain: "600"
      ppm: -1.07          # gophertrunk espsdr ppm measures it
m17:
  channels:
    - serial: "esp-s3"
      frequency_hz: 2_400_500_000
```

Streaming, the board is an ordinary SDR to the live views, Signal Lab and
`baseband.record`. Another chip, or an S3 on its UART, refuses a stream rate
and is left out of the pool, with the reason in the log.

### An ESP32-S31 on the network

The ESP32-S31 with the `esp32s31-stream` firmware is reached by address, not
port: it takes JSON over HTTP and sends 8-bit IQ in UDP packets to the
computer that started the stream. What to expect:

- **2150–2800 MHz** in whole MHz on the board; GopherTrunk mixes the rest.
- **Up to 20 MS/s**, GopherTrunk's limit. The board streams 4, 8, 16, 20 or
  40 MS/s, but its 4 and 8 MS/s take every n-th sample with no filter, so
  signals beside the band alias in. On a Gigabit link GopherTrunk streams the
  board at 16 or 20 MS/s and filters a lower rate down itself: any whole
  fraction of 16 or 20 MS/s from 1.25 MS/s (4, 2, 2.5 MS/s …). A board set to
  40 MS/s is filtered down to 20 (`board_rate: 40000000` asks for that).
- **Gigabit Ethernet for the higher rates.** A packet of 672 samples is
  1442 bytes on the wire: 16 MS/s needs about 275 Mbit/s, 40 MS/s about
  687. A 100 Mbit/s link carries about 5.8 MS/s, so there GopherTrunk takes
  the board's own, unfiltered 4 MS/s, and warns once.
- **UDP must reach this computer** from the board (a firewall that drops it
  shows as a stream that never starts; GopherTrunk says so). On Linux the
  receive buffer is capped by `net.core.rmem_max`; GopherTrunk warns when
  what the system grants holds less than 20 ms of stream
  (`sudo sysctl -w net.core.rmem_max=33554432`).
- **Firmware built on or after 8 November 2026.** Earlier builds misplaced
  samples without counting them (ESP-SDR issue #21), and the firmware
  reports no version: `espsdr probe -host` runs a test stream and checks it
  for the old build's signature.
- One program at a time: a board streaming over USB to another program is
  refused; one streaming over Ethernet to another computer is taken over,
  with a warning.

```sh
gophertrunk espsdr probe -host 192.168.1.50            # status and a 2 s test stream
gophertrunk power -espsdr 192.168.1.50 -f 2390M:2490M:100k -rate 20000000 -i 10 -out ism.csv
gophertrunk capture -espsdr 192.168.1.50 -freq 2412000000 -sample-rate 4000000 -seconds 10 -format cs16 -out wifi1.raw
gophertrunk listen -espsdr 192.168.1.50 -f 2350.5M -M usb -gain 300
```

```yaml
sdr:
  esp_sdr:
    - host: "192.168.1.50"   # or "http://esp-sdr.local", ":8080" for another HTTP port
      serial: "esp-s31"
      sample_rate: 20_000_000
      center_freq_hz: 2_440_000_000
```

In the daemon it joins the pool reserved like every ESP-SDR board, streams
to the Spectrum view, Signal Lab, Listen and `baseband.record`, and a
single-channel decoder section may name it.

Ports are `/dev/ttyACM*` (native USB) or `/dev/ttyUSB*` (a USB-UART bridge)
on Linux, `/dev/cu.usbmodem*` or `/dev/cu.usbserial*` on macOS, and `COMn` on
Windows. On Linux the user needs access to the port (the `dialout` group on
most distributions). Only one program can hold a board: the firmware answers
another with `ERR busy`, and `probe` says so.

### LoRa at 2.4 GHz from a board

Not tested on hardware yet.

`lora.channels` decodes 2.4 GHz LoRa as Semtech's SX1280 / SX1281 send it,
at its four bandwidths: 203125, 406250, 812500 and 1625000 Hz (the
datasheet's LORA_BW_200 / 400 / 800 / 1600; other sources round them). Give
the exact value: a chirp rate 0.06 % off decodes nothing, so a value written
rounded (812000, 1600000) is decoded at the exact one with a start-up
warning. It needs a continuous stream faster than bandwidth × `oversample`
(2 unless set):

- **An ESP32-S31** filters to any whole fraction of 16 or 20 MS/s from
  1.25 MS/s: 2 MS/s holds 812.5 kHz, 4 MS/s 1625 kHz, 1.25 MS/s 203.125 or
  406.25 kHz.
- **An ESP32-S3's 250 kS/s stream** holds only 203.125 kHz, with
  `oversample: 1`, and that signal fills the stream's whole usable band
  (about ±100 kHz), so expect it to be marginal.
- **A board at a burst rate** cannot decode at all.

What is decoded: SF7 to SF12, the explicit header, coding rates 4/5 to 4/8
and the payload CRC. `low_data_rate_optimize: auto` follows the SX1280,
which sends SF11 and SF12 at the reduced rate at every bandwidth (its
datasheet, section 7.4.4.1); the sub-GHz rule (a symbol of 16 ms or more)
would leave it off at most of these bandwidths. The decoder follows a
carrier up to a quarter of the bandwidth off, as the chip does: at
203.125 kHz that is ±50 kHz, against a board crystal's ±24 kHz at 2.4 GHz.

Not decoded: SF5 and SF6, the implicit header, and the SX1280's
long-interleaving coding rates (its header's codes 5 to 7, whose
interleaver Semtech does not document). A long-interleaving frame is counted
and logged once per sub-channel (`lora: frames on this channel use the
SX1280's long interleaving`), then at debug level. The chip's FLRC, GFSK
and Bluetooth modes are not LoRa and are not decoded.

```yaml
sdr:
  esp_sdr:
    - host: "192.168.1.50"
      sample_rate: 2_000_000
      center_freq_hz: 2_440_000_000
lora:
  channels:
    - serial: "espsdr:192.168.1.50"
      center_hz: 2_440_000_000
      bandwidth: 812_500
      sub_channels:
        - offset_hz: 200_000       # off the board's DC
          spreading_factor: 0      # detect SF7 to SF12
```

### Board controls: GPIO, DC correction, status

Not tested on hardware yet.

- **GPIO outputs.** The burst firmware lets the host drive a board's spare
  GPIO pins, for an antenna switch or a filter bank: each is `Z` (off, high
  impedance), `0` or `1`, and all are `Z` when the chip starts. Which pins a
  chip offers depends on the firmware; `gophertrunk espsdr gpio -port
  /dev/ttyACM0` lists them. A board behind a USB-UART bridge restarts when a
  program opens its port, so set the pins where the board is used: `gpio` in
  its `sdr.esp_sdr` entry, or `-gpio` on `power`, `capture` and `listen`;
  both drive them every time the board opens. The S31 streaming firmware has
  no GPIO.
- **DC correction** (`dc_correction`, an S31 entry only, on unless set
  false) is the S31's analog DC calibration, which runs when a stream starts
  under a manual gain. The status shows the offset before and after.
- **Status.** The web console's **Devices** page shows an ESP-SDR board's
  status in its detail: chip and firmware, mode and rate, the gain (and the
  index the last stream frame was taken at, which shows what the AGC chose),
  what the bursts or the stream lost, an S31's link, drop counters and DC
  calibration, and the GPIO pins, with Z / 0 / 1 buttons when write access
  is on. The same is at `GET /api/v1/devices/{serial}/status`, and
  `POST /api/v1/devices/{serial}/gpio` drives a pin. A pin set there lasts
  until the board is next opened.

```yaml
sdr:
  esp_sdr:
    - port: "/dev/ttyACM0"
      gpio: ["4=1", "14=0"]    # an antenna switch on GPIO 4 and 14
    - host: "192.168.1.50"
      dc_correction: false
```

```sh
gophertrunk espsdr gpio -port /dev/ttyACM0             # list the pins
gophertrunk espsdr gpio -port /dev/ttyACM0 4=1 14=0    # drive two, list again
gophertrunk espsdr status -port /dev/ttyACM0           # or -host 192.168.1.50; -json
gophertrunk power -espsdr /dev/ttyACM0 -gpio 4=1 -f 2400M:2484M:100k -out ism.csv
```

## USB disconnect recovery

A dongle that physically disconnects from the USB bus mid-run (flaky
cable, marginal hub power, EMI burst, a brief brown-out on a laptop
running on battery) no longer takes the daemon down: the disconnect is
recoverable in-process when the device re-enumerates under the same
serial. Five independent paths cover the states a device can be in when
the disconnect lands.

### 1. Control SDR — in-stream IQ death

The ccdecoder's `Decoder.Run` surfaces the stream death as
`ErrIQStreamClosed`. The retry loop backs off, calls `Pool.Reacquire`,
swaps the fresh `Device` into `ccDecoderOpts.IQ`/`Tuner`, rebuilds the
decoder, and hands the cchunt supervisor the new tuner via `SwapTuner`.
A reopened SDR is tuned to nothing and the rebuilt decoder has no
protocol pipeline, so the swap starts the hunt again: a system that was
locked is announced lost (`cc.lost`) and hunted first, and a lock on the
reopened SDR follows within a dwell when the control channel is still
there:

```text
WARN  daemon: ccdecoder: IQ stream died; retrying attempt=1 max_attempts=4 backoff=1s
       err="ccdecoder: IQ stream closed unexpectedly: rtl2832u: write block=1 ... usb: device disconnected"
INFO  sdr: reacquired driver=rtlsdr serial=76361606 role=control old_index=0 new_index=1
INFO  daemon: ccdecoder: control SDR reacquired serial=76361606
INFO  cchunt: control tuner swapped (reacquired); hunting again on the reopened SDR was_locked=[Metro]
INFO  cc-hunt: trying system=Metro freq_hz=859237500
INFO  cc-hunt: locked system=Metro freq_hz=859237500
```

Bounded by the existing 1 s / 2 s / 5 s / 10 s retry budget and the
60 s "healthy run" window that resets the attempt counter.

If a system was locked when the SDR dropped and no control channel
locks within two minutes of the reopen, the daemon exits like an
exhausted retry budget, so a process supervisor starts a clean one:

```text
ERROR daemon: ccdecoder: the control SDR was reopened and no control channel has locked since; escalating to fatal
       serial=76361606 was_locked=[Metro] waited=2m0s
```

Up to v1.4.9 the swap did not restart the hunt for a locked system:
the log ended at `control tuner swapped (reacquired)` and nothing was
decoded until the daemon was restarted (#1487).

### 1b. Wideband SDR — in-stream IQ death

A `role: wideband` SDR runs the same loop around its engine. A reopen
that does not find the dongle yet (it has left the bus and not
re-enumerated) is waited out and tried again on the same budget, and
the engine is started again only on a handle that opened:

```text
WARN  daemon: widebandt2: IQ stream died; retrying serial=20918818 attempt=1 max_attempts=4 backoff=1s
       err="widebandt2: IQ stream closed unexpectedly: ... usb: device disconnected"
WARN  daemon: widebandt2: SDR reacquire failed; will retry serial=20918818 attempt=1 max_attempts=4 next_backoff=2s
       err="sdr: Reacquire: serial \"20918818\" not present after rtlsdr re-enumerate"
INFO  sdr: reacquired driver=rtlsdr serial=20918818 role=wideband old_index=1 new_index=1
INFO  daemon: widebandt2: SDR reacquired serial=20918818
```

An SDR that stays away for the whole budget (about 18 s) ends the
daemon with a fatal, as on the control path. Up to v1.4.9 one failed
reopen ended the wideband engine and the daemon ran on with no voice
path: the control channel kept granting, and every call was started
and ended with no audio (#1487).

Up to v1.5.0 a wideband SDR with two or more channels (16 or more with
`tuner_strategy: polyphase`), on a host with at least four CPUs, was
reopened and streamed again but decoded nothing after that: the
restarted engine waited forever on worker threads it had stopped on its
way out, and a shutdown waited on it in turn (#1487). If a wideband SDR
logs `SDR reacquired` and its channels stay silent on an older build,
restart the daemon.

The engine also gives up a stream that stays open and delivers nothing.
After 45 s without IQ it ends the stream and the loop above reopens the
SDR:

```text
WARN  daemon: widebandt2: IQ stream died; retrying serial=AIRSPY... attempt=1 max_attempts=4 backoff=1s
       err="widebandt2: IQ stream closed unexpectedly: the stream stayed open and delivered no IQ for 45s"
```

A stream is expected to end when its device goes away, and the 45 s is
past the 30 s after which the network drivers end a quiet stream
themselves. It is the backstop for one that does not: up to v1.5.4 an
Airspy, HackRF or Airspy HF+ handle closed while the engine was
streaming from it left the stream open and silent, and the engine
waited on it until the daemon was restarted by hand, with the service
up and nothing in the log (#1613). An SDR whose stream stalls again
after every reopen uses the retry budget up and ends the daemon with a
fatal, as one that never comes back does.

### 1c. Single-channel decoder SDR — in-stream IQ death

An SDR reserved for a single-channel decoder (APRS, AIS, DSC, POCSAG,
FLEX, M17, MDC1200, FleetSync, LoRa, ADS-B, a `paging.wideband` group:
`role: dedicated`) is reopened by the decoder that drives its stream
when that stream ends on its own. A decoder that finds the SDR's tuning
failing three times in a row while nothing streams it reopens it too.
Every decoder on the SDR then receives IQ from the reopened handle:

```text
WARN  aprs: decoder stopped — restarting serial=00000003 freq_hz=144390000 err=<nil> ran_for=41m2.3s stream_ended=true retry_in=500ms
WARN  aprs: SDR reopen failed — retrying serial=00000003 freq_hz=144390000 retry_in=1s
       err="sdr: Reacquire: serial \"00000003\" not present after rtlsdr re-enumerate"
INFO  sdr: reacquired driver=rtlsdr serial=00000003 role=dedicated old_index=2 new_index=2
INFO  aprs: SDR reopened serial=00000003
INFO  aprs: receiving again serial=00000003 freq_hz=144390000
```

Unlike the control and wideband paths there is no retry budget and no
fatal: the decoder keeps trying, its wait growing to 30 s, for as long
as the daemon runs. Up to v1.5.3 these decoders restarted on the
dropped handle, which can never stream again, and decoded nothing until
the daemon was restarted.

### 2. Voice SDR — stale at next call

A voice dongle that disconnected while idle leaves the trunking
engine holding a stale `Tuner` handle. The next time the engine
calls `VoicePool.Bind`, `SetCenterFreq` fails. The pool's reacquire
hook (wired by the daemon to `sdr.Pool.Reacquire`) opens a fresh
handle for the same serial, swaps it into the `VoiceDevice`, and
retries the tune once before the call drops:

```text
INFO  sdr: reacquired driver=rtlsdr serial=00000002 role=voice old_index=1 new_index=2
```

If the reacquire fails (device truly gone), Bind returns the
original `SetCenterFreq` error joined with the reacquire failure so
the operator gets the full story. The call drops and the next grant
on that talkgroup will retry.

### 3. Periodic watchdog — idle devices

A background watchdog ticks every `sdr.watchdog_interval_ms` (default
30 s, opt-out via `-1`), re-enumerates every registered driver, and
acts on serial-level state transitions:

- A serial the pool expects but the enumerate doesn't see transitions
  to "missing"; one `KindSDRDetached` event surfaces the gap so the
  API / TUI / web snapshot reflect it.
- A serial that was missing in the previous tick and is now back
  triggers `Pool.Reacquire` so the next consumer (a voice call or a
  ccdecoder retry) touches a live handle instead of paying the
  reacquire round-trip mid-use.

```text
WARN  sdr: watchdog: device missing from USB enumerate serial=76361606
INFO  sdr: watchdog: device reappeared; reacquiring serial=76361606
INFO  sdr: reacquired driver=rtlsdr serial=76361606 role=control old_index=0 new_index=1
```

The watchdog never reacquires a device that's been continuously
present (no spurious churn on healthy hardware), and it leaves alone a
device that something else has reopened since the watchdog last found
it missing. An SDR that was streaming when it dropped is reopened by
its own consumer (sections 1 to 2 above), which is decoding from the
new handle by the watchdog's next tick:

```text
WARN  sdr: watchdog: device missing from USB enumerate serial=AIRSPY...
INFO  daemon: widebandt2: SDR reacquired serial=AIRSPY...
INFO  sdr: watchdog: device reappeared; its consumer has already reopened it serial=AIRSPY...
```

Up to v1.5.4 the watchdog reopened such a device a second time. That
closed the handle its consumer was streaming from, 23 s after the
recovery in the report, and the device's IQ broker was left on the
closed handle (#1613). If the log of an older build shows
`watchdog: device reappeared; reacquiring` after `SDR reacquired` for
the same serial and that SDR's systems go quiet, restart the daemon;
`sdr.watchdog_interval_ms: -1` avoids it until you can upgrade, at the
cost of the idle-device reopen.

A tick on which a driver cannot list its devices at all (the operating
system's USB listing failed) says nothing about where they are, so the
watchdog leaves that driver's SDRs as they were: not marked missing,
not reopened. Up to v1.5.4 such a tick read as every one of them
having left the bus, and the next tick reopened each, including SDRs
that had been streaming the whole time. One failed listing is logged
at debug level only. After three in a row the watchdog says that it is
not watching those SDRs, and says so again when the listing works:

```text
WARN  sdr: watchdog: cannot list this driver's devices; its SDRs are not being checked for USB drops driver=rtlsdr failed_passes=3 sdrs=2 err="rtlsdr: enumerate: ..."
INFO  sdr: watchdog: the driver lists its devices again; its SDRs are being checked driver=rtlsdr failed_passes=7
```

An SDR that is streaming is still recovered by its own consumer while
that warning stands; what is lost is the reopen of an idle one.

### Common contract

What happens inside every `Pool.Reacquire` call, regardless of the
caller (one call at a time per SDR; a second caller waits for the
first):

1. The original `Device` handle is `Close`d best-effort — a dead
   handle's Close return is logged and ignored.
2. The driver's `Enumerate()` re-scans the USB bus and finds the
   matching serial at its new index.
3. `Driver.Open(idx)` returns a fresh `Device` against the
   re-enumerated USB transport.
4. The configured sample rate (`sdr.sample_rate` in YAML) and the
   original hint state (PPM, gain, bias-tee) are re-applied to the
   fresh handle — the operator's tuning survives the disconnect.
5. The new `Device` is swapped into the `PoolEntry` in place, so any
   later `Pool.FindBySerial` / API snapshot returns the live handle.
   The SDR's IQ broker is pointed at it in the same step, whoever asked
   for the reopen, so everything that streams the SDR through the
   broker reads the new handle.
6. `KindSDRDetached` then `KindSDRAttached` are published so the API
   (`GET /api/v1/devices`), the TUI device line, and the web console
   reflect the gap and the recovery.

### Unrecoverable cases

If the device stays gone after re-enumerate, or if `Driver.Open()`
fails (kernel hasn't finished re-binding the USB descriptor, a
permissions race, the dongle is genuinely dead), the in-stream paths
exhaust their retry budget and the daemon escalates to a clean fatal
exit. A process supervisor (`systemd`, `docker`, the GopherTrunk
launcher's `-headless` mode) then restarts the daemon, which
re-discovers the SDR by serial on next `pool.Open()`. The watchdog
keeps logging "missing from USB enumerate" until the device returns
but never escalates on its own — it's the safety net, not the
authority.

### Voice calls that receive no samples

One warning covers the case where a voice path's stream is not running
for a reason the paths above did not catch (for example a wideband SDR
that was not connected when the daemon started, so its engine never
ran, while the control SDR decodes grants):

```text
WARN  composer: voice calls on this SDR are receiving no IQ samples at all, so they are started and
       nothing can be decoded or recorded. The SDR's sample stream is not running: ...
       sdr=20918818 device=wb:20918818:tap-0 calls_without_iq=3 since=2026-12-09T10:50:41Z
```

It is logged after three calls in a row on one SDR ended without a
single sample reaching the voice chain, repeats every ten minutes
while that goes on, and is followed by one `receiving IQ again` line
when samples return. It counts samples, not signal: an empty channel
still delivers noise, so a weak or absent transmission never sets it
off.

### A control channel that goes quiet with the SDR streaming

Everything above is about an SDR that stops delivering samples. A
control channel that leaves the air, or moves to another frequency,
while the SDR keeps streaming is a different case. A control decoder
on a `role: control` SDR notices it from its own decoding: once a
locked control channel has gone 10 s of received signal without a
single frame passing its checks, the lock is declared lost and the
hunt runs again, so a site that moved its control channel is found on
its next frequency.

```text
WARN  ccdecoder: control channel is locked but has decoded nothing; declaring it lost so the hunt can
       find it again (the carrier left the air or moved to another control channel frequency)
       system=County freq_hz=859237500 silent_s=10.0 frames_decoded=48211
```

- This covers P25 (Phase 1 and Phase 2), Motorola, EDACS, MPT 1327,
  NXDN, DMR Tier III and dPMR, whose control channels transmit
  without pause. TETRA has its own rule (5 s without a decode).
- It does not apply to channels that are silent between
  transmissions: conventional DMR (Tier I and II), YSF, D-STAR,
  TETRA DMO and LTR.
- The 10 s are counted in signal the decoder processed, not on the
  clock. A host too busy to keep up, or an SDR that stops delivering,
  never ends a lock this way; the second is the reacquire path above.
- A system with one control channel is hunted again on the same
  frequency, and locks again as soon as the carrier is back.

A `role: wideband` SDR with `control_hunt` / `control_hunts` follows a
P25 control channel the same way (it judges loss on decoded frames).
The **Retune** button beside a system on the Scanner page, or
`POST /api/v1/scanner/hunt/{system}/retune`, still restarts a hunt by
hand.

### Operator note

If you see these log shapes on a hardware unit, the daemon is doing
the right thing — but the cause is almost always physical: a
marginal USB-A cable, an unpowered hub, EMI from a nearby switching
supply, or a thermal trip on a poorly-ventilated dongle. The on-board
recovery keeps the stream live across one or two events per hour, but
it isn't a substitute for fixing the underlying USB-link instability.

## Capturing IQ for replay

GopherTrunk has two replay paths.

**Wideband baseband replay** — record the full IQ stream of any
attached tuner with a `baseband.record` config entry (see
[`opt-in-features.md`]({{ '/opt-in-features.html' | relative_url }})),
then mount the resulting two-channel 16-bit WAV (or one of
SDRtrunk's baseband recordings — same layout) as a virtual tuner via
`baseband.replay`. The replay loops on EOF, so a short capture
becomes a continuous source.

**Raw cfile mock driver** — the legacy mock driver replays raw u8-IQ
files (`.cfile` format) generated with `gqrx`, `csdr`, or any tool
that produces interleaved unsigned-8-bit samples. Drop `.cfile`
files under `testdata/iq/` to use them through the mock driver. The
baseband replay path above is the preferred option for new work;
the cfile mock stays around for the existing integration tests.

**P25 Phase 1 offline decoder** — `gophertrunk replay` runs a raw
IQ capture through the production receiver + control-channel chain
and prints every lock / grant / decode-error event the daemon would
emit, plus the per-frame NID-decoder diagnostics. Reuses the real
`internal/radio/p25/phase1/receiver` and `phase1.ControlChannel`,
so what it decodes is what the daemon decodes — a replay-lock
implies an on-air lock, and a replay-fail makes the capture a
reproducible test fixture for the protocol path. Built for
[issue #275](https://github.com/MattCheramie/GopherTrunk/issues/275)
investigations where on-site retests round-trip too slowly.

```
gophertrunk replay -in capture.iq -sample-rate 960000 -demod c4fm
gophertrunk replay -in cbd.cfile -format f32 -sample-rate 960000 -demod cqpsk
```

Flags:

- `-format u8|f32` — `u8` is the rtl_sdr default (interleaved 8-bit
  unsigned IQ); `f32` is GNU Radio's interleaved-float32 cfile.
- `-sample-rate Hz` — the capture's sample rate. The decoder prints
  the effective baud at EOF; if it deviates >2% from 4800 the
  capture's true sample rate doesn't match this flag.
- `-demod c4fm|cqpsk` — modulation. C4FM restricts the FSW + NID
  rotation search to physically-meaningful {0,2} rotations; CQPSK
  / π/4-DQPSK keeps the all-rotation default.
- `-freq Hz` — informational; reported alongside the events.
- `-nid-search-span N` — NID-alignment grid radius in dibits
  (default 6, matching the production ccdecoder). Widen to 12 / 18
  / 36 on a stubborn capture to bisect a span-bounded failure (errs
  drop at the new optimum) from a demod-quality-bounded one (errs
  stay at the BCH(63,16,11) correction ceiling regardless of
  alignment).
- `-diag` — after EOF, dump the dibit-value histogram, the
  pre-slicer soft-sample magnitude distribution, the FSW
  correlation landscape per rotation (Hamming-distance histogram +
  hit count), the FSW positions and inter-hit deltas, the raw
  NID + first 24 TSBK dibits at the first 5 perfect-distance
  FSWs, and the trellis-decoded 12-byte TSBK info block with its
  augmented-CRC check (a clean TSBK shows `crc=0x0000`). The
  off-path diagnostic that pinpoints which stage of the C4FM
  demod chain produces wrong dibits — see the
  `cmd/gophertrunk/iqdiag.go` package comment for the failure-mode
  interpretation table.
