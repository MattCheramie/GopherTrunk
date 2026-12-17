<p align="center">
  <img src="docs/assets/gophertrunk-logo.png" alt="GopherTrunk logo" width="220">
</p>

<h1 align="center">GopherTrunk</h1>

<p align="center">
  <strong>Pure-Go digital-trunking radio scanner engine for RTL-SDR · HackRF · Airspy · Airspy HF+.</strong><br>
  P25 · DMR · TETRA · NXDN · Motorola Type II · EDACS · LTR · MPT 1327 · dPMR · D-STAR · YSF.<br>
  Zero CGO, single static binary, headless daemon + Bubbletea TUI cockpit + browser web console.
</p>

<p align="center">
  <a href="https://github.com/MattCheramie/GopherTrunk/actions/workflows/ci.yml"><img src="https://github.com/MattCheramie/GopherTrunk/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/MattCheramie/GopherTrunk/releases"><img src="https://img.shields.io/github/v/release/MattCheramie/GopherTrunk?include_prereleases&sort=semver&color=155799" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-155799" alt="License"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/MattCheramie/GopherTrunk?color=155799" alt="Go version"></a>
  <a href="https://goreportcard.com/report/github.com/MattCheramie/GopherTrunk"><img src="https://goreportcard.com/badge/github.com/MattCheramie/GopherTrunk" alt="Go Report Card"></a>
  <a href="https://gophertrunk.org"><img src="https://img.shields.io/badge/docs-gophertrunk.org-155799" alt="Docs"></a>
</p>

---

## What is this?

GopherTrunk is a software-defined-radio scanner that follows digital
trunked-radio voice calls and decodes them to audio. It runs on a
pool of RTL-SDR (every osmocom tuner), HackRF (One / Jawbreaker /
Rad1o), Airspy R2 / Mini, and Airspy HF+ dongles, has no C
dependencies at build or runtime (no `librtlsdr` / `libhackrf` /
`libairspy` / `libairspyhf` / `libusb` / `libasound2` /
`libmp3lame`), and ships as a single ~10 MB static binary for Linux,
macOS 13 (Ventura) or later, and Windows.

Completed calls stream to Broadcastify Calls, RdioScanner, OpenMHz,
and live Icecast / ShoutCast mountpoints out of the box. Why does
this exist? Read **[The Story of GopherTrunk](https://gophertrunk.org/story.html)**.

> **New to radio or SDR?** Start with the **[Learn RF & SDR path](https://gophertrunk.org/learn/rf-sdr/)** —
> a free, structured course that takes you from "what is a radio wave?" to decoding
> digital trunked systems with GopherTrunk, one short lesson at a time.

## Quick start

```sh
# Linux x86_64 — see https://gophertrunk.org/downloads.html for macOS, Windows, ARM64.
VERSION=v1.5.2
curl -L -o gophertrunk.tar.gz \
  https://github.com/MattCheramie/GopherTrunk/releases/download/${VERSION}/gophertrunk-${VERSION}-linux-amd64.tar.gz
tar xzf gophertrunk.tar.gz && cd gophertrunk-${VERSION}-linux-amd64
cp config.example.yaml config.yaml
./gophertrunk version
# Plain `./gophertrunk` (no subcommand, on a TTY) drops into the
# interactive launcher: pick [1] TUI, [2] Web, or [3] Headless.
# Skip the prompt with -tui / -web / -headless.
./gophertrunk -config config.yaml
```

Windows users get a one-click installer that bundles Zadig for
WinUSB driver setup; macOS users get notarised tarballs for Apple
Silicon and Intel. Full per-OS recipes at
**[gophertrunk.org/downloads.html](https://gophertrunk.org/downloads.html)**.

> **No radio yet?** The **[hardware checklist](https://gophertrunk.org/what-do-i-need-for-gophertrunk/)**
> lists the dongle, antenna, and cables for a first rig, and the
> **[build lists](https://gophertrunk.org/gophertrunk-build-lists/)** are complete parts lists
> for a PC, a Raspberry Pi, a rooftop station, a portable kit, and a multi-dongle setup.

## Features

- **Trunked control-channel decoders** — P25 Phase 1 + Phase 2 (full
  TIA-102 chain), DMR Tier II + Tier III (vendor-aware: Capacity
  Plus / Capacity Max grants and rest-channel tracking), NXDN,
  Motorola Type II / SmartZone, EDACS / GE-Marc, LTR, MPT 1327,
  dPMR Mode 3, TETRA TMO (plus experimental TETRA DMO / direct-mode
  monitoring, `protocol: tetra-dmo`). Amateur-radio: D-STAR and
  Yaesu System Fusion.
- **POCSAG + FLEX paging** — protocol + DSP for the two dominant
  pager protocols, both decoding straight off the air and sharing
  the `pager_log` table / `/pager` panel (tagged by `protocol`).
  POCSAG (CCIR 584): BCH(31,21) FEC, batch carve-up, numeric
  (5 BCD/codeword) + alphanumeric (7-bit packed ASCII), 512 /
  1200 / 2400 bps. FLEX: 1600 / 3200 / 6400 bps (2- and 4-level FSK,
  one to four phases), detected per frame — frame sync → frame-info
  word → block de-interleave → BCH(31,21) → BIW / address / vector /
  message-word walk → alphanumeric / numeric pages, long addresses
  and multi-frame messages included. Pin SDRs via `paging.pocsag` / `paging.flex`.
  Foundation for fire / EMS dispatch text alongside the
  trunked-voice pipeline. See [docs/pocsag.md](docs/pocsag.md).
- **APRS / AX.25 packet** — end-to-end pipeline for the
  amateur-radio APRS metadata bus (position beacons, messages,
  bulletins, status, Mic-E mobile-tracker compressed format).
  Bell-202 AFSK DSP frontend (FM demod → FFSK tone discriminator
  → symbol-time recovery → NRZI → HDLC framer), AX.25 frame
  parser with CRC-16-CCITT, APRS info-field decoders including
  full Mic-E (lat/lon, speed, course, altitude, message code),
  plus `events.KindAPRSPacket` bus event, SQLite `aprs_log`,
  `GET /api/v1/aprs/packets`, and `/aprs` web panel.
  See [docs/aprs.md](docs/aprs.md).
- **AIS marine** — end-to-end pipeline for the Automatic
  Identification System every commercial vessel broadcasts on
  marine VHF 87B / 88B (161.975 / 162.025 MHz). 9600 Bd GMSK DSP
  frontend (FM demod → GFSK matched filter at BT = 0.4 →
  symbol-time recovery → NRZI → HDLC framer → CRC-CCITT
  validation), ITU-R M.1371-5 message-type dispatch (Class A
  position reports 1/2/3, Class B 18 + 19 extended, base-station
  4, static + voyage 5, Class B static 24 A + B), signed-integer
  lat/lon decoder (1/600000 minute resolution), 6-bit ASCII text
  fields (vessel name, call-sign, destination), spec
  "not-available" sentinels. Plus `events.KindAISMessage` bus
  event, SQLite `vessel_log`, `GET /api/v1/ais/vessels`, and
  `/ais` web panel. See [docs/ais.md](docs/ais.md).
- **MDC1200 signaling** — end-to-end pipeline for Motorola's
  analog FFSK data burst keyed at the head / tail of a
  transmission on conventional VHF / UHF voice channels. 1200-baud
  CCIR FFSK DSP frontend (FM demod → FFSK discriminator at
  1200 / 1800 Hz → Mueller-Müller timing → NRZ slicer), 40-bit
  sync framer with polarity tolerance, 16×7 de-interleave, op /
  arg / unit-ID decode with CRC-16-CCITT check, and an op/arg
  table (PTT ANI, emergency, status, radio check, call alert,
  selective call). Plus `events.KindMDC1200Message` bus event,
  SQLite `mdc1200_log`, `GET /api/v1/mdc1200/messages`, and
  `/mdc1200` web panel. See [docs/mdc1200.md](docs/mdc1200.md).
- **DSC marine distress** — protocol layer for the GMDSS Digital
  Selective Calling system that fires every marine VHF channel-
  70 distress alert. ITU-R M.493-15 format dispatch (Distress,
  All-Ships, Individual, Group, Geographic, Auto-Individual),
  BCH(10,7) syndrome check, position decoder with quadrant
  hemisphere flip, nature-of-distress table. Plus
  `events.KindDSCMessage` bus event, SQLite `dsc_log`,
  `GET /api/v1/dsc/messages`, and `/dsc` web panel (rows tint
  by category — distress=red, urgency=orange, safety=blue).
  **DSP frontend** decodes straight off the air: FM demod →
  FFSK discriminator (1200 Bd, 1300/2100 Hz tones) →
  symbol-timing recovery → direct-FSK slicer → BCH(10,7)
  character sync → ITU-R M.493 parser. Pin an SDR via
  `dsc.channels`. See [docs/dsc.md](docs/dsc.md).
- **ADS-B aviation** — end-to-end pipeline for the 1090 MHz
  Mode-S transponder broadcasts every commercial flight emits.
  ICAO Annex 10 Vol IV / DO-260B parser (CRC-24 + DF dispatch +
  type-code dispatch for identification, airborne / surface
  position with 12-bit Q-bit altitude, airborne velocity);
  globally-unambiguous CPR position decoder + per-ICAO
  even+odd pair tracker. **BEAST upstream** consumes Mode-S
  frames from any dump1090 / readsb / BeastSplitter via TCP —
  most 1090 MHz receive chains already run one, GopherTrunk
  decodes its output. **Native PPM DSP frontend** is the
  alternative: pin an SDR (>= 2 Msps) to 1090 MHz via
  `adsb.channels` and GopherTrunk demodulates Mode-S itself —
  magnitude envelope → 8 µs preamble correlation → PPM bit
  slice → CRC/DF dispatch — feeding the same decode/track path
  the BEAST upstream uses. Plus `events.KindAircraftReport` bus
  event, SQLite `aircraft_log`, `GET /api/v1/adsb/aircraft`,
  and `/adsb` web panel. See [docs/adsb.md](docs/adsb.md).
- **M17 link layer** — metadata decoder for the open, Codec2-based
  M17 digital voice mode (4FSK, 4800 sym/s). C4FM demod → symbol
  timing → 4FSK slice → sync hunt → LICH reassembly (Golay(24,12),
  six chunks) → Link Setup Frame parse: source / destination
  base-40 callsigns, mode (voice / data / packet), channel-access
  number, CRC-16. Recovers "who's talking to whom" from an
  in-progress transmission without decoding audio (Codec2 voice is
  a planned follow-up). `events.KindM17LinkSetup` bus event, SQLite
  `m17_log`, `GET /api/v1/m17/linksetups`. Pin an SDR via
  `m17.channels`. See [docs/m17.md](docs/m17.md).
- **Live map** — Shared Leaflet map at the top of each
  position-bearing panel (APRS / AIS / DSC / ADS-B) renders
  decoded positions over OpenStreetMap tiles, colour-coded per
  protocol (blue / cyan / red-distress / purple), with marker
  tooltips and camera auto-fit. Same `<PositionMap>` component
  drives all four panels.
- **Pure-Go voice path** — IMBE (P25 Phase 1) and AMBE+2 (P25
  Phase 2 / DMR) vocoders in Go, no DVSI / mbelib dependency.
  Per-call WAV + raw-frame sidecars; live PCM playback via direct
  ALSA / WASAPI / CoreAudio.
- **Pure-Go SDR drivers** — RTL-SDR, HackRF, Airspy R2 / Mini,
  Airspy HF+ family. USB transport on Linux (USBDEVFS), Windows
  (WinUSB), macOS (IOKit). USB-disconnect self-healing recovers
  dongles that drop off the bus and re-enumerate without
  restarting the daemon. See
  [docs/hardware.md](docs/hardware.md).
- **Remote rtl_tcp SDRs** — Mount any number of `rtl_tcp`
  endpoints as virtual tuners alongside local USB dongles. The
  SDR can live on a Raspberry Pi at the antenna while the daemon
  runs on a beefier host; one entry per remote in `sdr.rtl_tcp`.
- **Remote SoapySDRServer SDRs** — Mount professional / high-bit-depth
  hardware (USRP, LimeSDR, bladeRF, HackRF, Airspy, SDRplay, …) over the
  network via the [SoapyRemote](https://github.com/pothosware/SoapyRemote)
  protocol, in pure Go with no CGO. Carries 16/32-bit IQ with native
  frequency / sample-rate / gain control; one entry per remote in
  `sdr.soapy_remote`. See [docs/hardware.md](docs/hardware.md).
- **Live spectrum / waterfall** — In-browser FFT waterfall served
  off the same IQ stream the trunking decoder consumes. New
  `internal/sdr/iqtap` multi-consumer fan-out lets future
  trunking-adjacent decoders (paging, AIS, ADS-B, ...) tap the
  same source without disturbing CC decode. `GET /api/v1/spectrum/devices`
  + `WS /api/v1/spectrum/stream`; web panel under `/spectrum`. The panel's
  **Listen** row plays one frequency inside the span an SDR is already
  receiving (NFM, broadcast FM, AM, USB, LSB) without retuning it:
  `GET /api/v1/spectrum/listen`, an open-ended WAV stream. See
  [docs/spectrum.md](docs/spectrum.md).
- **CC Activity panel** — focused web view of the trunked control-
  channel chatter (grants, affiliations, registrations, patches,
  talker aliases, CC lock / loss). Pure filter over the events
  stream with per-row payload rendering; web panel at `/cc`. RIDs
  in the feed are clickable chips that pivot into the per-radio
  detail view.
- **Radio IDs panel** — per-radio (subscriber-unit) entity browser
  with the same shape as Talkgroups. Merges the operator-configured
  alias catalogue (per-system `rid_alias_file` CSV or JSON: alias,
  owner, tag, group, priority, lockout, watch) with the live
  affiliation tracker (last talkgroup, last seen, call count,
  decoded talker alias). Detail modal pulls the last 50 calls for
  the RID from the persisted call log. Web panel at `/rids`; REST
  at `/api/v1/rids`; gRPC `RIDService`. Talker-alias decoders
  cover the Motorola vendor TSBK form (control channel) and the
  Motorola voice-channel LCs (P25 Phase 1 LDU1 LCO 0x15 header
  + N × LCO 0x17 data blocks, run through Motorola's
  reverse-engineered alias cipher).
- **Constellation viewer** — live IQ scatter visualization that
  taps the same broker the trunking decoder reads. Useful for
  identifying signal shape (PSK / QPSK / FSK / C4FM / AM /
  noise), spotting frequency offset, and checking demod /
  equalizer health. Decimated to 2 ksps for the wire; canvas
  scatter with energy banner. Web panel at `/constellation`.
- **Symbol scope** — live oscilloscope of the demodulated symbol
  stream (OP25's "Symbol" plot): the pre-slicer soft waveform for
  P25 C4FM and the sliced dibit decisions for CQPSK, driven off the
  production receiver. Shares the constellation's offset / Hold /
  follow-active-call controls. Web panel at `/symbols`; offline view
  in SigLab. See [docs/symbol-scope.md](docs/symbol-scope.md).
- **Bookmarks / frequency manager** — UI-managed conventional
  channel list (marine VHF, NOAA weather, FRS/GMRS, repeater
  outputs, public-safety fall-back channels) stored in the
  daemon's SQLite database. Edit / create / delete from the web
  panel under `/bookmarks`; REST at `/api/v1/bookmarks`.
- **One dongle, many carriers** — `role: wideband` pins a single
  SDR to a centre frequency and runs an internal channelizer so
  one dongle decodes every DMR Tier II conventional repeater, DMR
  Tier III control channel, P25 Phase 1 control channel, AND P25
  Phase 2 control channel that fit inside its IQ bandwidth (e.g.
  several 12.5 kHz carriers inside a 2.4 MHz IQ window). Mix
  protocols on the same dongle.
- **One dongle, control + voice** — with `voice_taps: N` on a
  wideband entry, the daemon allocates per-grant DDC tuners from
  the dongle's IQ stream so trunked voice grants (DMR T3, P25
  Phase 1, P25 Phase 2) decode inline on the same SDR that's
  already hosting the control channel — no separate `role: voice`
  dongle needed for grants inside the wideband window. Out-of-
  window grants spill over to a physical voice SDR when present.
  DMR Tier III is **2-slot TDMA**, so a single carrier can run two
  simultaneous calls — TS1 and TS2 are tracked, recorded (with a
  `_ts1` / `_ts2` filename suffix), and logged as distinct calls,
  each binding its own voice tap. See
  [docs/hardware.md](docs/hardware.md) and
  [samples/dmr-tier2-multichannel/](samples/dmr-tier2-multichannel/).
- **DSP** — Polyphase channelizer, Kaiser / RRC / Gaussian FIRs,
  FM / C4FM / GFSK / FFSK / DQPSK / π/4-DQPSK / π/8-H-DQPSK
  demods, Mueller-Müller + Gardner clock recovery, LMS + CMA
  equalizers, diversity combining.
- **APIs** — gRPC + HTTP/SSE + WebSocket; optional TLS +
  bearer-token auth on mutations; Prometheus `/metrics`; pure-Go
  SQLite call log; in-process pub/sub event bus.
- **Hamlib `rigctld` integration** — optional TCP server speaking
  the standard Hamlib wire protocol so loggers, satellite
  trackers, and amateur-radio tooling (Cloudlog, GridTracker,
  PSTRotator, `rigctl(1)`) can read and set the control SDR's
  frequency. RX-only backend; see
  [docs/rigctld.md](docs/rigctld.md).
- **Outbound call streaming** — Broadcastify Calls, RdioScanner,
  OpenMHz, live Icecast / ShoutCast with pre-encoded silence keep-alive.
  Pure-Go MP3 encoder. See `internal/broadcast`.
- **Alerts** — rule-driven notifications (talkgroup key-up, emergency,
  encrypted call, tone-out match, control channel lost, radio inhibit /
  deny, transcript keywords …) to Discord, Slack, ntfy, Pushover,
  Telegram, Gotify, a webhook, a local command or an MQTT broker (with an
  optional full event mirror). See [docs/alerts.md](docs/alerts.md).
- **Transcription** — finished recordings posted to any
  OpenAI-compatible Whisper server (OpenAI, whisper.cpp, faster-whisper,
  LocalAI); transcripts on the call, searchable, exportable, alertable.
  See [docs/transcription.md](docs/transcription.md).
- **Known-key decryption** — P25 ADP (RC4), DES-OFB, Triple-DES and
  AES-128/256, and DMR Enhanced Privacy (RC4), decrypted in-process from
  operator-supplied keys; `recordings.mute_encrypted` silences what no key
  covers. No key recovery. See [docs/dmr-encryption.md](docs/dmr-encryption.md).
- **Scanner controls** — talkgroup hold, timed avoid, scan lists,
  priority preemption, lockout, CTCSS / DCS gating, control-channel hunt
  hold / retune, conventional dwell / lockout — from the web console, the
  TUI and the REST API.
- **Baseband recording + offline replay** — Two-channel 16-bit WAV
  capture and a replay driver that mounts captures back into the
  SDR pool as virtual tuners. Looping replay simulates a
  continuous source.
- **Operator surfaces** — Bubbletea TUI cockpit with 11 panels,
  pure-browser React SPA web console, runtime config editing via
  `PATCH /api/v1/settings`, RadioReference PDF / CSV importer with
  a config-builder wizard.
- **Site/system hunting** — `gophertrunk hunt` maps a previously
  undocumented trunked system from one or more control-channel IQ
  captures: auto-identifies the protocol, accumulates identity
  (P25 NAC / WACN / SYSID / RFSS / Site, and per-protocol ids),
  per-site control channels and observed talkgroups, then exports a
  GopherTrunk import bundle, a trunk-recorder config stanza, and a
  ready-to-paste RadioReference submission package — with an
  optional read-only RadioReference duplicate check so you don't
  submit a system that already exists. See [docs/hunt.md](docs/hunt.md).
- **Location + affiliation** — NMEA-0183 GGA / RMC over the air
  decoded into a SQLite `location_log`; protocol-agnostic
  affiliation tracker fed from grants / registrations / affiliation
  events.

For the full per-protocol FEC chain reference, receiver internals,
frame layouts, and API routes, see
[docs/architecture.md](docs/architecture.md) and
[docs/opt-in-features.md](docs/opt-in-features.md).

## Status snapshot

Once a `grant` event lands on the bus, the engine + recorder pipeline
runs end-to-end: voice device is allocated, the composer pulls IQ →
PCM, the recorder writes a WAV, the call is logged to SQLite, and
the API + TUI surfaces all light up. Every trunked control
modulation in the Features list has an end-to-end IQ → CC chain
shipping. SDRtrunk-parity subsystems (outbound streaming, baseband
recording, GPS / location, affiliation tracking, decoded-message
log, per-talkgroup policy) all ship.

**Remaining gaps:**

- **Digital-voice composer chains.** FM, DMR, P25 Phase 1 / 2, TETRA
  TMO + DMO (clean-room ACELP), NXDN, dPMR, and D-STAR decode to
  audio — TETRA verified bit-exact against the ETSI EN 300 395-2
  reference codec (reproducible via the env-gated harness in
  `internal/voice/acelp/etsi_reference_test.go`; the ETSI vectors are
  copyrighted and not committed). NXDN voice is checked on real
  captures. dPMR and D-STAR voice follow their air formats as
  reference decoders have them but have not decoded a real
  transmission yet. A dPMR call starts from a `dpmr` scan-list channel
  or a Mode 3 beacon's Goto Channel (see [docs/status.md](docs/status.md)).
  TETRA DMO records audio through the same ACELP vocoder but is
  experimental: call source / destination identity is not decoded
  (recordings file under group 0) and the chain still awaits its
  on-air A/B (issue #1003). YSF voice (plus EDACS ProVoice) is
  followed and logged but not yet turned into PCM.
- **DMR 2-slot interleaved voice + embedded-LC labelling.** Both
  timeslots of a carrier are tracked, recorded, and logged as separate
  calls; a stride-2 interleaved superframe decoder
  (`voice.NewInterleavedDecoder`) separates the two slots and
  reassembles each slot's embedded Link Control (EMB → variable
  BPTC(128,72) → talkgroup/source) so a slot is routed to its call by
  talkgroup. This is the **default** for DMR Tier II conventional and
  Tier III trunked (Tier I direct-mode is genuinely single-slot and
  stays on the single-slot decoder); `dmr_interleaved_voice` is a
  tri-state override to force it on or off per system. The same-slot
  cadence (264 dibits vs 288 with an inter-burst CACH) is
  auto-detected per call and re-locks on a later CRC-valid embedded
  LC. Each slot's calls are visible per-timeslot in the TUI / web
  active-call views and in the
  `gophertrunk_dmr_voice_calls_total{system,timeslot}` metric. What
  still wants a real IQ capture is narrow: cross-checking the exact
  ETSI embedded-signalling de-interleave order, the EMB QR(16,7) FEC,
  and the 5-bit CRC polynomial — internally consistent today but not
  yet validated against captured traffic. Drop a capture into the
  skip-gated `internal/voice/composer/dmr_2slot_realair_test.go`
  (`-tags integration`, `GOPHERTRUNK_DMR_2SLOT_CFILE`) — see
  [docs/status.md](docs/status.md).
- **Additional SDR validation.** HackRF / Airspy / HF+ drivers
  implement the documented USB vendor protocols under unit tests
  against a mock transport. HackRF (Pro board-ID detection,
  `fpga_dc_block`, `dc_avoid`, `rf_amp`) and Airspy (macOS async
  bulk-IN rework, native-rate behaviour) have since been exercised
  and fixed against attached hardware in the field, and all three
  backends now have hardware-gated harnesses
  (`internal/sdr/{airspy,airspyhf,hackrf}/*_real_test.go`, gated on
  `GOPHERTRUNK_{AIRSPY,AIRSPYHF,HACKRF}_REAL`; `make test-*-real`).
  The remaining gaps: Airspy **HF+** has had no attached-hardware
  exercise at all (its harness has never been run against a real
  unit), and MRC diversity combining over SoapyRemote (field-tested
  on USRP X310 / B210) is still experimental pending a broader
  on-air A/B.
- **FEC inner-layer real-air validation.** The NXDN per-protocol
  interleaver + puncture chain is verified only against synthetic
  vectors — no real NXDN capture exists in `samples/nxdn/`, so the
  skip-gated real-air harnesses stay dormant. TETRA TMO on-air
  recovery margins are now **characterised** against a committed
  marginal-signal capture
  (`internal/scanner/ccdecoder/testdata/tetra_cc_sync_loss_2s_144k.cs16`,
  pinned in CI by the equalizer tests: ~12% → ~100% CRC-clean BSCH
  with the blind CMA equalizer, ~1.9× TCH/S yield with soft-decision
  decoding); the remaining TETRA item is the DMO on-air A/B above.
- **Vocoder level calibration.** The comparison harness
  (`internal/voice/calibrate/`, CLI: `cmd/voice-calibrate`) and the
  AMBE+2 capture fixture (`internal/voice/ambe2/testdata/dmr-voice.raw`)
  ship; still missing are the DSD-FME / OP25 **reference WAVs**
  (`internal/voice/imbe/testdata/p25-p1-voice{.raw,-dsdfme.wav}` and
  `internal/voice/ambe2/testdata/dmr-voice-dsdfme.wav`). The
  spec-faithful §6.2 spectral-amplitude enhancement now ships
  default-on (`recordings.spec_amplitude_enhance`); the reference
  WAVs are what gates its final quality sign-off.

The long-form status, per-protocol detail, and shipping-vs-pending
checklist live in **[docs/status.md](docs/status.md)**. Near-term
plans live in **[docs/roadmap.md](docs/roadmap.md)**. Released work
lives in **[CHANGELOG.md](CHANGELOG.md)**.

## Build from source

```sh
make dist     # SPA + daemon — single binary that serves the web console at /
make build    # Go-only — fast iteration; daemon shows a helpful 404 at / until bundled
make test     # go test -race ./...
make vet      # go vet ./...
make integration  # daemon end-to-end test (no SDR required)
```

The per-protocol "lights up" integration tests
(`make integration-cc-<proto>`) and the DVSI hardware-backend tests
(`make test-dvsi`) are documented in
[`CONTRIBUTING.md`](CONTRIBUTING.md).

A bare `go build ./cmd/gophertrunk` works too — the binary
auto-stamps its version line from Go's built-in VCS info. Useful
when attaching a log to an issue and you want the commit hash in
the build-info line.

### Docker

```sh
docker compose up -d
curl -s http://localhost:8080/api/v1/health
curl -s http://localhost:8080/metrics | grep gophertrunk_build_info
```

USB pass-through recipe and the operator hardening playbook (TLS,
bearer-token auth, Prometheus catalogue, smoke tests) live in
[docs/hardening.md](docs/hardening.md).

## Documentation

Operator-facing docs live at **[gophertrunk.org](https://gophertrunk.org)**
(rendered from this `docs/` tree):

- **Install** — [Downloads](https://gophertrunk.org/downloads.html) ·
  [Hardware](docs/hardware.md) ·
  [Linux](docs/install-linux.md) ·
  [macOS](docs/install-macos.md) ·
  [Windows](docs/install-windows.md)
- **Operate** — [Launcher](docs/launcher.md) ·
  [Windows user guide](docs/user-guide-windows.md) ·
  [TUI](docs/tui.md) ·
  [Web console](docs/web.md) ·
  [Live config editing](docs/live-edits.md) ·
  [Import (PDF / CSV)](docs/import.md) ·
  [Hunt (discover unknown systems)](docs/hunt.md) ·
  [Constellation](docs/constellation.md) ·
  [Symbol scope](docs/symbol-scope.md) ·
  [Hardening](docs/hardening.md)
- **Reference** — [Architecture](docs/architecture.md) ·
  [Vocoders](docs/vocoders.md) ·
  [Voice calibration](docs/voice-calibration.md) ·
  [DMR & P25 encryption](docs/dmr-encryption.md) ·
  [Alerts](docs/alerts.md) ·
  [Transcription](docs/transcription.md) ·
  [Competitive feature assessment](docs/competitive-feature-assessment.md) ·
  [Opt-in features](docs/opt-in-features.md) ·
  [Status](docs/status.md) ·
  [Roadmap](docs/roadmap.md) ·
  [Cutting a release](docs/release.md)
- **Project metadata** — [CHANGELOG](CHANGELOG.md) ·
  [CONTRIBUTING](CONTRIBUTING.md) ·
  [SECURITY](SECURITY.md) ·
  [THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES.md)

## Support the project

GopherTrunk is developed in the open and powered entirely by
community support. If it's useful to you, please consider chipping
in:

- [Sponsor on GitHub](https://github.com/sponsors/MattCheramie)
- [Tip on Ko-fi](https://ko-fi.com/Mrcheramie)

More ways to help: [docs/support.md](docs/support.md).

## License & Terms of Service

The code is licensed under [Apache 2.0](LICENSE). Using GopherTrunk
additionally requires acknowledging the short
[Terms of Service](TERMS_OF_SERVICE.md) — the usual open-SDR ground
rules (lawful monitoring only, no defeating encryption, not for
safety-of-life use, no warranty). The Windows installer asks during
setup; on every other platform the CLI asks once on first run.
Unattended installs (services, containers, CI) accept with
`gophertrunk terms accept` or `GOPHERTRUNK_ACCEPT_TERMS=1`; nothing is
ever sent anywhere — acceptance is recorded in a local marker file.
