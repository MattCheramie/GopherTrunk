---
layout: page
title: Advanced
description: The full GopherTrunk surface — the TUI cockpit, signal scopes, offline analysis, every receiver, remote SDRs, and the APIs
nav_group: Getting Started
---

# Advanced & power-user features

This is the rest of GopherTrunk — the parts you reach for once you're running a
serious setup or want to integrate it with other tooling. The same single binary
that's been recording your calls also carries a terminal cockpit, a bench of
signal scopes, an offline analysis workbench, a dozen more decoders, and typed
APIs.

> **Before you start.** This guide assumes [Going further](guide-intermediate.html)
> — comfort with `config.yaml`, the terminal, and a multi-dongle pool. It's
> comfortable with command-line subcommands and a little signal-processing
> vocabulary.

## The terminal cockpit and signal scopes

The web console isn't the only front end. The **[TUI](tui.html)** is a
full-screen terminal cockpit with the same panels — ideal over SSH or on a
headless box. It also exposes GopherTrunk's **signal scopes**, the tools for
seeing *why* a signal does or doesn't decode:

- **[Constellation](constellation.html)** — the IQ scatter plot; tight clusters
  mean a clean signal.
- **[Eye diagram](eye-diagram.html)** and **[Symbol scope](symbol-scope.html)** —
  watch the demodulated symbols and how open the "eye" is.
- **[Plots](plots.html)**, **[Symbol histogram](histogram.html)**, and
  **[Tuning meters](tuning.html)** — spectrum, symbol distribution, and
  receiver health at a glance.

Use these to chase down a marginal site: too much gain, a frequency-error
offset, or a simulcast signal that needs a different demodulator.

## Offline analysis: SigLab and the workbench

Beyond the live daemon, the binary carries a workbench of subcommands for
working with **recorded captures** instead of a live radio:

- `gophertrunk capture` records raw IQ off a live dongle to a file.
- `gophertrunk replay` / `analyze` / `identify` decode a capture offline,
  auto-detect its protocol, and export the results to JSON / YAML / CSV.
- `gophertrunk test` grades a decode against expected results.

**[SigLab](siglab.html)** wraps this workbench in a terminal and a browser
console (`gophertrunk siglab` / `siglab serve`) so you can replay, inspect, and
grade decodes without a radio attached — the natural home for diagnosing a
tricky capture or building a regression fixture. The
[Architecture reference](architecture.html) describes the decode pipeline these
tools drive.

## Many more receivers

Trunked voice is just the start. GopherTrunk also decodes, each as an opt-in
receiver with its own log and console panel:

- **[ADS-B](adsb.html)** — aircraft transponders, with a live map.
- **[AIS](ais.html)** — marine vessel positions.
- **[APRS / AX.25](aprs.html)** — amateur packet, beacons, and messages.
- **[DSC](dsc.html)** — marine digital selective calling, including distress.
- **[MDC1200](mdc1200.html)** — Motorola in-band signaling (PTT IDs, emergency).
- **[FleetSync](fleetsync.html)** — Kenwood in-band signalling (fleet / unit ANI).
- **[ACARS](acars.html)** — the VHF air-band aircraft data link, off a scanner AM channel.
- **[M17](m17.html)** — the open digital-voice link layer.

Which of these are on by default, and how to enable the rest, lives in
[Opt-in features](opt-in-features.html).

## Following multiple systems and sites

GopherTrunk can follow several trunked systems at once, but how they map onto SDRs
depends on the path:

- **One control channel per SDR (classic path).** Each `system` in your config is
  followed by its own control receiver, so following *N* systems — or *N* sites of
  the same network, since each site is added as its own `system` with its own
  control-channel frequency — needs *N* SDRs with `role: control`.
- **Many systems on one wideband SDR.** A `role: wideband` device can follow
  several carriers at once from a single dongle, as long as they all fit in its IQ
  band. This wideband multi-system path covers **DMR (Tier II/III)**, **P25 (Phase
  1/2)**, and **TETRA** control channels — so multiple TETRA sites/systems can now
  share one wideband SDR. A TETRA channel is channelized to its own 144 kHz tap
  (DMR/P25 use 48 kHz), and each wideband TETRA control channel also gets four
  per-timeslot **same-carrier voice taps** on that tap (the wideband twin of the
  control SDR's `cc:same-carrier` taps), so its voice follows on the same dongle
  through the shared per-carrier demux — no `role: voice` SDR needed. This is
  the supported way to monitor two TETRA systems at once from one SDR: with a
  single `role: control`/`auto` tuner the hunter is a time multiplexer that
  camps on the first system that locks, and the daemon now warns at startup
  when several systems share one control SDR.
  Each wideband system is listed in `GET /api/v1/scanner` (`systems`) beside
  the hunted ones, with `wideband_serial` naming its dongle. Its `state` is
  `locked` while one of its control channels decodes, otherwise `listening`
  (`camped` for conventional DMR and other channels that are silent between
  transmissions). The decode chip on the Dashboard, Scanner and Plots reads
  `decode_quality` from it: the share of P25 TSBKs or TETRA BSCH bursts that
  failed over the last 30 seconds, as clean (≤ 1 %), fair (≤ 10 %), marginal
  (≤ 25 %) or poor (#1603: a working CQPSK control channel often loses 5 to
  20 % of its TSBKs with calls still fine, which the old 5 % line read as
  poor).
  The number behind it is beside the chip (`TSBK err 20.3%`, `BSCH err` on
  TETRA; the tooltip gives the attempt count), and in the row as
  `decode_error_rate_pct` and `decode_error_attempts` once 20 frames have been
  attempted (#1600). A hunted system shows the same, counted since the decoder
  tuned its control channel rather than over 30 seconds. The number is what
  tells two channels in one bucket apart, and what to compare when trying a
  gain, an antenna or C4FM against CQPSK on the same site. Other protocols do not count their failures, so their chip stays
  `decode: —` while the state reads `locked`. Hold, resume and retune do not apply to a
  wideband system: nothing hunts it.
  Every system row also carries `symbol_proto`, the symbol receiver its own
  configuration calls for (`p25-c4fm`, `p25-cqpsk`, `tetra`, ...; empty for a
  protocol with no symbol receiver). The per-system signal meters read it, so
  a C4FM and a CQPSK system whose control channels share one SDR's passband
  each get their own receiver. An SDR's row in `GET /api/v1/spectrum/devices`
  can name only one system: the one that SDR is decoding, with
  `control_channel_hz`, `symbol_proto` and `p25_modulation` all describing
  that same channel.
- **A P25 system whose control channel rotates, on one wideband SDR.** A
  `channels:` entry is a tap that runs all the time, so following a site that
  moves its control channel among eleven frequencies took eleven taps to listen
  to one, and the CPU to match. `control_hunt: true` gives the system **one**
  retunable control tap instead (#1412). It walks the system's
  `control_channels` like a `role: control` SDR's hunter: it tries each for
  `control_dwell_ms` (default 5000), parks on the first that decodes, and moves
  on when the parked one goes 10 s without a decoded frame. The tap moves
  digitally inside the IQ window and the SDR is never retuned, so the voice
  taps keep recording through a rotation:

  ```yaml
  sdr:
    devices:
      - serial: "00000009"
        role: wideband
        sample_rate: 10_000_000
        center_freq_hz: 855_368_750   # every candidate inside the IQ window
        voice_taps: 3
        control_hunt: true
        # control_system: "Spotsylvania"  # needed with more than one system
  ```

  Leave the system out of `channels:` (the hunt owns its control channels), and
  use `tuner_strategy` `auto`, `ddc` or `ols` (not `polyphase`, which cannot
  retune a tap). P25 Phase 1 and Phase 2 only. While it
  walks, `GET /api/v1/scanner` reports the system as `hunting` with
  `attempted_freq_hz`, `attempt_index` and `total_candidates`, as for a hunted
  system; once it parks, `locked`.

- **Two or more such systems on one wideband SDR.** `control_hunt` follows one
  system. `control_hunts:` is a list, one entry per system, and gives **each**
  system its own retunable control tap (#1467). Each tap walks only its own
  system's `control_channels`, and each parks, loses its channel and moves on
  by itself: when one site rotates, the other system's tap stays where it is.

  ```yaml
  sdr:
    devices:
      - serial: "00000009"
        role: wideband
        sample_rate: 10_000_000
        center_freq_hz: 771_875_000   # every candidate of both systems inside the IQ window
        voice_taps: 4
        control_hunts:
          - system: "County North"
          - system: "County South"
            dwell_ms: 3000            # optional, per system; 0 or absent = 5000
  ```

  - Use one form or the other on a device: `control_hunts:` is refused beside
    `control_hunt` / `control_system` / `control_dwell_ms`.
  - A listed system has no `channels:` entry on that device, and two listed
    systems may not share a control channel frequency: a control tap parks on
    whatever control channel decodes there, so it could not tell them apart.
  - The voice taps are one pool for every system on the device.
  - Each hunt is one more tap that runs all the time, the same cost as the
    fixed `channels:` tap it replaces. If the log shows
    `sdr: dropping live IQ chunks`, the host cannot keep up at this sample
    rate with this many taps: lower `voice_taps` or the sample rate.
  - `GET /api/v1/scanner` has one row per system, each `hunting` or `locked`
    with its own candidate count, and the log lines
    (`widebandt2: control hunt tuned` / `locked` / `lost the control channel`)
    name the system.
- **A scan list on one system and everything on another.** `scanner.scan_mode`
  is one switch for the whole daemon. A system can set its own with
  `scan_mode` under its `trunking.systems` entry (#1476), on any kind of SDR:

  ```yaml
  trunking:
    systems:
      - name: "County North"
        talkgroup_file: "county-north.csv"
        scan_mode: list     # only County North's Scan talkgroups
      - name: "County South"
        scan_mode: all      # every grant on County South
      - name: "State"       # no scan_mode: uses scanner.scan_mode
  scanner:
    scan_mode: list         # the mode of every system without its own
  ```

  - The runtime toggle (TUI `m`, the web console's flip,
    `PATCH /api/v1/scanner`, `scanner_scan_mode` in
    `PATCH /api/v1/settings`) changes `scanner.scan_mode`. A system with its
    own `scan_mode` keeps it. `GET /api/v1/scanner` lists those systems in
    `system_scan_modes`, and the TUI and web Scanner pages name them.
  - To change a system's own mode, edit the file and reload it (`SIGHUP`; on
    Windows, restart the daemon): the reload reports
    `trunking.systems.scan_mode` as applied and the next grant uses it. No
    restart, as long as the list of systems is the same.
  - A talkgroup heard for the first time is added with `Scan` off on a `list`
    system (traffic never widens a curated list) and on on an `all` system.
  - Each system's `talkgroup_file` is that system's catalogue (#1510): two
    systems that use one talkgroup number keep a record each, with their
    own alpha tag and their own `Scan`, `Lockout`, `Priority`, `Stream`,
    `Record` and `Mute`. A system with no `talkgroup_file` of its own (the
    conventional scanner's, or systems that share one file) sees the record
    of the one system that has the number. See
    [Talkgroups shared between systems](#talkgroups-shared-between-systems).
  - Lockout, emergency grants, hold and avoid work as before: an emergency
    grant and a held talkgroup pass a system's own list as they pass the
    global one.
- **Many conventional channels on one wideband SDR, all at once.** List them
  under the device's `conventional:` key (the same fields as a
  `scanner.conventional` channel, and every scan-list mode: `fm`, `nfm`, `am`,
  `p25`, `dmr`, `nxdn`, `nxdn48`, `dstar`, `ysf`, `dpmr`). Each channel gets its own tap, squelch, tone gate
  and hangtime, so overlapping transmissions on different channels record as
  separate, simultaneous calls; nothing scans, so a long call on one channel
  never hides another. They can sit on the same dongle as trunked `channels:`
  entries, and they need no trunking system:

  ```yaml
  sdr:
    devices:
      - serial: "00000008"
        role: wideband
        center_freq_hz: 460_500_000
        conventional:
          - { label: "Fire Dispatch", frequency_hz: 460_100_000, mode: nfm, squelch_dbfs: -50 }
          - { label: "EMS", frequency_hz: 460_200_000, mode: nfm, tone: { mode: ctcss, ctcss_hz: 123.0 } }
  ```

  An `fm` / `nfm` channel here has the scan list's noise squelch too: it
  opens only on a carrier, not on noise above `squelch_dbfs`
  (`noise_squelch: false` switches that off).

  An AM channel (air band) squelches on its carrier-to-noise ratio
  (`squelch_cn_db`, default 12 dB) measured from its own tap, exactly as on the
  scan list, so `squelch_dbfs` does not apply to it and the threshold does not
  move with the dongle's gain. `decoders: [acars]` works on an AM channel here
  too. An airport's tower, ground and ATIS on one dongle at 2.4 MS/s:

  ```yaml
        center_freq_hz: 119_000_000
        conventional:
          - { label: "Tower", frequency_hz: 118_300_000, mode: am }
          - { label: "Ground", frequency_hz: 119_900_000, mode: am }
          - { label: "ATIS", frequency_hz: 119_450_000, mode: am, squelch_cn_db: 15 }
  ```

  Each recording starts where the carrier came up, not where the call was
  declared: a CTCSS / DCS channel opens only once its tone is confirmed (up to
  about half a second into the transmission), so each channel keeps the last
  second of its IQ and the recording picks up from the start of the
  transmission. An untoned channel opens on its first chunk above squelch, so
  its recordings gain no lead-in of noise.

  Several entries may share **one frequency** when each has a tone gate that
  tells its transmissions apart, for example two agencies on one repeater
  output, one on CTCSS 100.0 Hz and one on DCS 023. The carrier is extracted
  once, and each entry records only the transmissions carrying its own tone:

  ```yaml
        conventional:
          - { label: "Fire North", frequency_hz: 460_400_000, mode: nfm, tone: { mode: ctcss, ctcss_hz: 100.0 } }
          - { label: "Fire South", frequency_hz: 460_400_000, mode: nfm, tone: { mode: dcs, dcs_code: "023" } }
  ```

  Config validation refuses a shared frequency it could not tell apart: an
  entry with no tone (it would open on every transmission), the same tone
  twice, CTCSS tones under 2 Hz apart (150.0 / 151.4 Hz leak into each other),
  a DCS alias (023N is the same bits on air as 047I), different modes, and
  `decoders` on more than one of the entries (data decoders ignore the tone
  gate, so two would decode every burst twice). Each entry's calls run under
  the frequency's serial plus its tone, e.g.
  `wb:<dongle serial>:conv:460400000:ctcss100.0`; a channel alone on its
  frequency keeps the plain serial. Two transmitters keying up on the same
  frequency at the same moment still collide on air: tones decide which
  channel a transmission belongs to, they cannot separate two at once.

  The web and TUI Scanner panels list these channels in a section of their
  own, **Wideband conventional channels**, with each channel's mode, tone,
  dongle, active/idle state and last call. That section is read-only: dwell and
  lockout are scan-list controls, and these channels never scan. The API
  carries them as `conventional.wideband_channels` in `GET /api/v1/scanner`,
  next to (not inside) the scan list's `channels`, so the scan list's indexes
  are unchanged. Their calls appear in the call list and history like any
  other, under the serial `wb:<dongle serial>:conv:<frequency>`.

  The digital modes work as they do on the scan list, only continuously: a
  `p25` channel takes `nac` and `p25_phase1_demod_mode` and opens only on its
  own NAC (#1262), or on any P25 frame when it has no `nac`, a `dmr` channel opens only on a call, not on a repeater's
  idle beacons, a `ysf` channel only on a System Fusion frame sync, not on an
  analog carrier (#1261), a `dpmr` channel only once its frames decode (#1374), and each call runs the same voice chain as a scan-list
  call. P25 channels may share one frequency when each sets its own `nac`
  (not F7E / F7F), the P25 counterpart of a tone gate: an operator's own units
  and another agency's on one frequency record as two channels. Their serials
  end in the NAC (`…:conv:460100000:nac293`). The other digital modes have
  nothing to tell transmissions apart, so they cannot share a frequency.

  If the dongle's stream stops (USB loss, a wedged driver), every open call
  on its conventional channels ends within about 3 s with end reason `error`
  rather than staying open with no audio, and the wideband engine reopens the
  dongle as it does for its trunked channels. `/metrics` carries
  `gophertrunk_conventional_channels_configured` / `_active` by kind and
  `_stalled` for these channels; each channel's IQ-flow `health` (`ok`,
  `stalled`, `suspended`, `no_iq` — never derived from the air, so a quiet
  channel stays `ok`) shows on the Scanner page and in `GET /api/v1/scanner`;
  and an
  external consumer can catch up on finished recordings after downtime from
  `GET /api/v1/recordings` (see the API events reference).

  Per-channel `gain` and `device` do not apply: every tap shares the dongle's
  gain. Issue #1288.

Either way, when the same call is heard on several networked or simulcast sites,
**cross-site call deduplication** saves it once instead of once per site: enable
`recordings.dedup` (a call with the same talkgroup + source already recorded from
another monitored system within the window — default 60 s — is skipped). Live
follow and monitoring are unaffected; the gate is recording-only.

### Talkgroups shared between systems

Two systems often use the same talkgroup number for different talkgroups.
Each system's `talkgroup_file` is its own catalogue, so they never mix
(#1510; before it, the file loaded last owned the number for every system,
and in `scan_mode: list` a `Scan=N` in one system's file stopped the other
system's talkgroup being followed).

A call on a system uses, in order:

1. that system's own record for the number;
2. a record that applies to every system (one with no system, which an
   operator creates from the API or the consoles, or a stored name saved
   before this change);
3. only for a system with no catalogue of its own (no `talkgroup_file`, no
   named or edited talkgroups; discovered ones do not count), the record of
   the one system that has the number. This keeps the conventional
   scanner's channels and several systems configured with one file working
   as before.

Where a talkgroup is named:

- `GET /api/v1/talkgroups` returns a row per system and talkgroup, each with
  its `system`; `?system=<name>` keeps that system's rows and the shared
  ones. The web console and the TUI show a System column.
- `GET` and `PATCH /api/v1/talkgroups/{id}` take `?system=<name>`. Without
  it, an ID that more than one system has is refused with `409 Conflict`
  naming the systems, so an edit never lands on another system's talkgroup.
  `?system=` with no value names the record every system shares. A PATCH
  for a system that has no record of its own creates one, starting from
  what that system sees for the number.
- A name saved from a console is stored under the row's system (the
  `labels` table) and goes back on that system's record at start-up. A name
  stored with no system (every name saved before this change) goes on each
  record with the number.
- Hold and avoid from the Talkgroups page name the row's system.
- Live audio: `GET /api/v1/audio/stream?talkgroup=100&system=<name>` (gRPC
  `StreamAudio`: `systems`) plays one system's talkgroup 100; with
  `talkgroup` alone it plays talkgroup 100 on every system.
- The talkgroup CSV export (`/api/v1/labels/export?kind=talkgroup`) adds a
  trailing `System` column when its rows come from more than one system.

## Remote and recorded sources

Your dongle doesn't have to be on the same machine — or even a physical radio:

- **Remote SDRs** — drive a dongle on another host over `rtl_tcp`, or
  professional hardware (USRP, LimeSDR, bladeRF, SDRplay) over SoapyRemote.
- **Baseband IQ record / replay** — capture the wideband IQ stream to disk and
  later mount the recording as a *virtual* dongle, so you can re-run decodes
  against the exact same RF.

## APIs and integrations

The daemon is built to be driven by other tools. Everything the consoles do runs
over public APIs:

- **HTTP REST + Server-Sent Events + WebSocket** — the same API the web console
  uses; point your own scripts and dashboards at it.
- **gRPC** — typed clients for calls, talkgroups, and radio IDs.
- **Prometheus `/metrics`** — scrape GopherTrunk into your monitoring stack.
- **[rigctld integration](rigctld.html)** — speak the Hamlib wire protocol so
  amateur-radio logging tools (Cloudlog, GridTracker, satellite trackers) can
  read and set frequency.

## Squeeze out every decode

When you're chasing the last few percent of a difficult system:

- **[Vocoders](vocoders.html)** and **[Voice calibration](voice-calibration.html)**
  — how GopherTrunk turns digital voice frames into audio, and how to tune it.
- **[DMR encryption](dmr-encryption.html)** — supply keys to decode protected
  DMR traffic you're authorised to monitor.
- **FEC opt-outs** — per-protocol error-correction toggles, documented in
  [Opt-in features](opt-in-features.html), for matching pre-stripped captures.

## You now have the complete picture

From "what is this?" to driving the APIs, you've seen the whole of GopherTrunk:
the conceptual map, a first call, everyday operation, a richer setup, and the
power-user surface. Where to from here:

- **[Architecture](architecture.html)** — the full design: the multi-consumer IQ
  fan-out, the DSP chain, the voice pipeline.
- **[Status](status.html)** and **[Roadmap](roadmap.html)** — what ships today
  and what's coming.
- **[Support](support.html)** — where to get help and how to report issues.

← Back to the start: [What is GopherTrunk?](getting-started.html)
