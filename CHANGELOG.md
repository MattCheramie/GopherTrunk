# Changelog

All notable user-visible changes land here, newest first.
Format adapted from [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
The project follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html)
for tagged releases.

## [Unreleased]
### Added
- **A `fair` decode tier, and `poor` now starts above 25 % (#1603, from
  mmiller7's field figures).** The decode chip and `decode_quality` /
  `control_channel_decode_quality` read clean up to 1 % of P25 TSBKs or TETRA
  BSCH bursts failed, `fair` up to 10 %, marginal up to 25 % and poor above;
  it was clean / marginal up to 5 % / poor, placeholder values from #858. A
  working CQPSK control channel loses 5 to 30 % of its TSBKs with calls still
  fine, and every one read poor in red. `fair` is green like clean; marginal
  stays amber and poor red. The numbers behind the chip are unchanged. A
  script that reads the bucket will see the new `fair` value.
- **TETRA: traffic on a cell whose grants cannot be read is reported (#1607,
  requested by cents71).** A cell with air-interface encryption encrypts the
  channel allocation with the rest of its signalling, so no grant was
  published and the cell looked idle while it was busy. Every downlink slot
  still names, in clear, the usage marker of the traffic channel it carries
  (the access-assignment channel), so a run of slots on one timeslot with one
  marker is one call. GopherTrunk now reports each run that no decoded grant
  accounts for: the events `traffic.start` and `traffic.end` (system,
  frequency, timeslot, usage marker, start time, duration, and whether the
  cell was sending encrypted signalling), `GET /api/v1/traffic` (runs in
  progress and recent ones), rows in the web console's CC Activity panel,
  two INFO log lines a run, and both events as alert-rule kinds
  (`encrypted: only` and `min_duration_ms` apply). It is not decryption:
  there is no talkgroup or radio ID, and nothing is followed or recorded. A
  call with a decoded grant is unchanged and produces no traffic event. Only
  the carrier being decoded is covered. On by default, no setting, no extra
  decode work. Checked on a real-air recording that carries such a timeslot
  (reported as one run on timeslot 3) and on one with control channels only
  (nothing reported); not yet run against a live encrypting cell. See
  [TETRA traffic activity](docs/tetra-traffic-activity.md).
- **The control channel's frame-error rate as a number, beside the decode chip
  (#1600, from mmiller7's patch).** The Dashboard, Scanner and Plots pages
  showed only `decode: clean / marginal / poor`, and everything above 5 % read
  `poor`: a CQPSK control channel at 20 % and the same site's C4FM at 44 % looked
  the same. The chip now carries `TSBK err 20.3%` (P25; `BSCH err` on TETRA),
  with the attempt count and the measurement span in its tooltip. `GET
  /api/v1/scanner` adds `decode_error_rate_pct` and `decode_error_attempts` to
  each system row once 20 frames have been attempted, so a real `0.0%` is
  sent and "no reading yet" leaves both out. A wideband SDR's channel is
  measured over its rolling 30 s span; a hunted system's count runs from when
  the decoder tuned that control channel, across resyncs and relocks on the
  same frequency, so after hours on one channel it moves slowly. The chip and
  its thresholds are unchanged.
- **System Fusion: V/D mode 1 and Voice Full Rate ("VW") calls are decoded
  (#1261).** A `ysf` channel decoded only V/D mode 2, the "DN" mode radios use
  by default; a call in either other voice mode was logged and recorded
  nothing. The mode is read from each frame, so there is nothing to set. V/D
  mode 1 carries the same AMBE+2 half-rate frames as DN. Voice Full Rate
  carries the IMBE frames of P25 Phase 1 under its own interleave, so a
  `ysf` recording now picks its vocoder from the frames it is handed
  (`ambe2-dmr` or `imbe`), and a VW call's `.raw` file decodes with
  `gophertrunk decode -vocoder imbe`. The Voice Full Rate layout is held to
  frames from OP25's own encoder, and both layouts to two reference decoders.
  Neither mode has been tried on a real transmission: please report a call in
  one of them that records noise or nothing. The chain's end-of-call line
  gains `vd1_frames` and `voice_fr_frames`; `undecoded_mode_frames` is now
  `data_frames` (Data FR, which carries no voice).

### Changed
- **The wideband engine meters its input in one pass (#1321).** Every sample
  a wideband SDR delivers is measured for power and checked against the ADC
  rail before anything is decimated. That was two loops over each chunk, and
  the power sum was stored and loaded again on every sample. It is one loop
  now, with the sum held in a register: 9.8 → 3.5 µs per 4096 samples on its
  own, and about 4 % less CPU for two TETRA cells at 3 MS/s (4.29 → 4.11 s per
  40 s of stream on one thread, medians of 12 alternating runs, faster in 10).
  The power and clip readings are the same, bit for bit. Measured on an x86
  server; not on a Raspberry Pi.
- **A trunked call records from the wideband SDR that decodes its system's
  control channel (#1602, from mmiller7's patch).** With two wideband SDRs
  whose spans overlap, every call took a voice tap on the first SDR listed in
  `sdr.devices`, whichever system granted it. On the report, every call of one
  system was recorded from the other system's SDR, 19 dB weaker and with
  about four times the AMBE bit errors, while its own SDR's taps sat idle. A
  grant now takes a free tap on the SDR that decodes its system's control
  channel (`channels:`, `control_hunt` or `control_hunts:`) when that tap can
  reach the frequency, and otherwise the first free tap as before; a free
  `role: voice` SDR is still used first. No new settings.
- **The resampler is about twice as fast, with identical output (#1321).**
  Every channel GopherTrunk takes out of an SDR's stream goes through a
  resampler: wideband taps, control-channel down-converters, the scan list's
  channel front ends, `sdr.input_sample_rate`. It now computes four output
  samples side by side and steps over input samples that produce no output.
  Each output is the same sum of the same products in the same order, so
  the result is identical bit for bit; a test holds it to the original loop.
  Measured on one 2.6 GHz Xeon core of a cloud machine: the stage ahead of
  3 MS/s wideband taps 2.0x, a 144 kHz TETRA tap taken straight from 3 MS/s
  2.3x, and a whole wideband SDR with four or five TETRA cells at 3 MS/s
  spends about 20 % less time per chunk (median 305 to 247 microseconds with
  four cells). The slowest chunks are no faster: those are the receivers' own
  block work. Not measured on a Raspberry Pi.

### Fixed
- **The USB watchdog no longer reopens healthy SDRs after a tick on which it
  could not list them.** When a driver's device listing fails outright (the
  operating system's USB listing returned an error), that tick says nothing
  about where the driver's SDRs are. The watchdog read it as every one of them
  having left the bus: it announced them detached, and on the next tick it
  reopened each, closing handles that had been streaming the whole time (a
  stream restart of a second or two since #1614; before it, the hang of
  #1613). Such a tick now leaves those SDRs as they were. After three failed
  listings in a row the watchdog warns once that it is not watching them, and
  says when it is again. Found by reading the code, not in a log, and tested
  with stand-in drivers only. Not covered: on macOS a failed USB listing is
  reported as an empty list, which the watchdog cannot tell from the devices
  having left.
- **A wideband SDR no longer goes silent for good after a USB drop
  (#1613, reported and diagnosed by mmiller7).** His wideband Airspy left
  the bus for six seconds. The engine's retry loop reopened it and was
  decoding again; 23 s later the pool's USB watchdog, which had seen the
  serial missing on one tick and found it back on the next, reopened it a
  second time. That closed the handle the engine was streaming from, and an
  Airspy handle closed under a stream left the stream open and silent: the
  engine waited on it for 2 h 37 min, and after a restart for 9 h 11 min,
  with the service up, the other systems decoding and no line in the log.
  Three changes, each of which alone ends it:
  - Closing an Airspy, HackRF or Airspy HF+ ends the stream that is
    running on it, so whatever reads that stream sees it end and reopens
    the SDR. (The RTL-SDR driver already did.)
  - The watchdog leaves alone an SDR that something else has reopened since
    it last found the SDR missing; it logs `device reappeared; its consumer
    has already reopened it`. It still reopens an idle SDR that comes back.
    Reopens of one SDR now run one at a time, and each one, the watchdog's
    included, moves the SDR's IQ broker to the new handle: after a watchdog
    reopen the broker used to stay on the handle that had just been closed.
  - A wideband engine whose stream stays open and delivers nothing for 45 s
    ends the stream and has the SDR reopened (`the stream stayed open and
    delivered no IQ for 45s` in the `IQ stream died; retrying` line).

  The same watchdog race could close the handle under a control-channel
  decoder or a voice call; the first two changes cover those. On an older
  build, `sdr.watchdog_interval_ms: -1` avoids it. Tested against stand-in
  USB transports and SDRs; not run on a dongle that drops.
- **TETRA: a call's timeslot is the one its grant assigns.** The channel
  allocation's "timeslot assigned" element is a bit map (1000 = timeslot 1,
  0100 = 2, 0010 = 3, 0001 = 4; EN 300 392-2 Table 21.87 and clause
  23.5.4.2.1). It was read as a number, which is right for timeslots 1 and 3
  only: a call on timeslot 2 was shown as timeslot 1 and one on timeslot 4
  as timeslot 2 (call rows, events, sidecars, the `{ts}` file-name token, the
  voice diagnostics record).
  Two calls on timeslots 1 and 2 of one carrier got the same label, and
  since a second grant on an active call's frequency and timeslot is taken
  for a repeat of that call, the second call was not followed. A channel of
  several timeslots is named by its first. Audio was not affected: the voice
  chains pick their slot by usage marker. Also, an allocation that assigns
  no timeslot (0000, "go to the common control channel", sent to end a call
  for a radio) is no longer published as a grant on timeslot 1; it is
  counted as `chan_alloc_to_control` in the TETRA decode-status line. From
  the standard's text and one captured grant (0001, now timeslot 4); not
  yet checked against a live call on a known timeslot.

## [v1.5.4] — 2026-12-24
### Added
- **2.4 GHz LoRa in the LoRa decoder (ESP-SDR phase 7 of 7; not tested on
  hardware yet).** `lora.channels` takes the SX1280's four bandwidths,
  `203125`, `406250`, `812500` and `1625000` Hz, for an ESP32-S31 streaming
  from 1.25 MS/s up (or, marginally, an ESP32-S3's 250 kS/s stream at
  203.125 kHz with `oversample: 1`). A value written rounded, as many
  sources print them (812000, 1600000), is decoded at the exact bandwidth
  with a start-up warning; rounded, nothing decodes.
  `low_data_rate_optimize: auto` follows the SX1280 at these bandwidths:
  SF11 and SF12 always at the reduced rate (its datasheet's time-on-air
  formula), where the sub-GHz 16 ms rule leaves most of them off. A frame
  whose header names one of the SX1280's long-interleaving coding rates is
  recognised, counted and logged once per sub-channel, not decoded
  (Semtech does not document that interleaver). `lora.channels` now refuses
  a bandwidth written in kHz and a spreading factor outside 7 to 12, which
  used to start a receiver that decoded nothing. See the hardware guide's
  "LoRa at 2.4 GHz from a board" and the design document.
- **ESP-SDR board controls: GPIO outputs, the S31's DC correction, and a
  status view (ESP-SDR phase 6 of 7; not tested on hardware yet).** The
  burst firmware's spare GPIO pins (Z, 0 or 1, for an antenna switch or a
  filter) are driven by `gpio: ["4=1", "14=0"]` in an `sdr.esp_sdr` entry or
  `-gpio 4=1,14=0` on `power`, `capture` and `listen`, every time the board
  opens (a board behind a USB-UART bridge restarts when its port opens);
  `gophertrunk espsdr gpio -port <port> [4=1 …]` lists or drives them. An
  ESP32-S31 entry takes `dc_correction`, sent with every stream start and
  put back if another client changes it. The web console's Devices page
  shows an ESP-SDR board's status in its detail (firmware, mode, gain and
  the index the last stream frame was taken at, what the bursts or stream
  lost, an S31's link, drop counters and DC calibration, and the GPIO pins
  with Z / 0 / 1 buttons when write access is on), served by the new
  `GET /api/v1/devices/{serial}/status`; `POST /api/v1/devices/{serial}/gpio`
  drives one pin and is gated like every mutation. `gophertrunk espsdr
  status -port <port>` (or `-host <address>`, `-json`) prints the same.
- **The ESP32-S31's stream over Ethernet (ESP-SDR phase 5 of 7; not tested
  on hardware yet).** An ESP32-S31 running the `esp32s31-stream` firmware is
  named by network address: `host` under `sdr.esp_sdr`, `-espsdr
  192.168.1.50` on `power`, `capture` and `listen`, and `gophertrunk espsdr
  probe -host <address>`. It tunes 2150–2800 MHz and delivers continuous 8-bit
  IQ at 16 or 20 MS/s, or a whole fraction of either from 1.25 MS/s. The
  board's own 4 and 8 MS/s take every n-th sample with no filter, so on a
  Gigabit link GopherTrunk streams it at 16 or 20 MS/s and filters down
  itself; a board set to 40 MS/s (or `board_rate: 40000000`) is filtered to
  20, GopherTrunk's limit. Samples lost on the board or the network are
  counted from the packets' positions and reported as IQ drops, a restart
  the board makes on its own is counted from its clock, settings another
  program changed are put back, and a stalled stream is started again.
  Starting refuses a rate the board's link cannot carry (a 100 Mbit/s link
  carries about 5.8 MS/s) and warns when the system's UDP receive buffer
  holds less than 20 ms. The firmware reports no version, and builds before
  8 November 2026 misplaced samples without counting them: `espsdr probe
  -host` runs a test stream (2 s by default) and checks it for the old
  build's signature, and the daemon checks the first second of every stream.
  In the daemon the board opens reserved like every ESP-SDR board, and a
  single-channel decoder section may name it.
- **The ESP32-S3's continuous IQ stream, and `gophertrunk espsdr ppm`
  (ESP-SDR phase 4 of 7; not tested on hardware yet).** An ESP32-S3 running
  the ESP-SDR firmware streams gapless IQ over its native USB port, and
  GopherTrunk now takes it as an ordinary streaming SDR at 15.625, 31.25,
  62.5, 125 or 250 kS/s (8-bit samples at 250 kS/s, 16-bit below; about
  ±100 kHz usable at 250 kS/s). The board's LO goes in 1 kHz steps with the
  host mixing the rest, the board's own DC stays out of the band, samples the
  board or the link lost are counted and reported as IQ drops, and a warning
  names a known spur in the band (the LO on a multiple of 20 MHz, a crystal
  harmonic). `listen -espsdr <port>` plays it, `capture` and `power` record
  and sweep it with `-espsdr` at a stream rate, and under `sdr.esp_sdr` a
  `sample_rate` of 15625 to 250000 makes a board one a single-channel
  decoder section (APRS, M17, …) may name. `espsdr probe` says whether a
  board can stream and why not, and `-stream 5s` runs the stream and counts
  what arrived and what was lost. `gophertrunk espsdr ppm -port <port>
  -carrier <frequency>` measures a board's crystal against a carrier of known
  frequency and prints the `ppm:` line for its entry; `sdr.esp_sdr` `ppm` and
  `-ppm` on `power`, `capture` and `listen` take fractions (one ppm is
  2.4 kHz at 2.4 GHz), and a driver that takes whole ppm refuses a fraction
  rather than rounding it.
- **ESP-SDR boards in the daemon, with their on-chip spectra (phase 3 of 7;
  not tested on hardware yet).** A new `sdr.esp_sdr` section mounts boards
  by serial port (`port`, `serial`, `baud`, `reset`, `sample_rate`,
  `center_freq_hz`, `gain`, `ppm`, `bandwidth_mhz`, `spectrum`). A board
  opens as a dedicated SDR, so no trunking, voice or decoder role ever
  takes it. The Spectrum view and waterfall show it: when the firmware
  offers on-chip spectra (`SPEC`) at the view's FFT size, the board computes
  the spectrum itself and sends frames of power codes, which GopherTrunk
  averages and shows at the same level a host FFT of the board's bursts
  would read; otherwise the view takes snapshots from the bursts. Signal
  Lab records a board's full band for the seconds asked, marks the staged
  capture `bursts of N` and refuses to run, identify or survey it; listening,
  the mixer, the symbol scope, slices and `baseband.record` are refused for
  a burst board, each saying why. The daemon's frequency path (IQ brokers,
  the Spectrum API, Signal Lab capture) is now 64-bit, so a board tunes to
  the ESP32-C5's 5 GHz band there too, and the Spectrum view's frequency
  entry takes frequencies above 4.29 GHz. A view on a board tuned to a fraction of a megahertz shows
  the on-chip spectrum around the whole megahertz the board's LO sits on.
- **Tuning above 4.29 GHz, and `gophertrunk espsdr survey` (ESP-SDR phase 2
  of 7; not tested on hardware yet).** GopherTrunk frequencies were 32-bit Hz,
  which ends at 4294.967295 MHz. The ESP-SDR and HackRF drivers now tune
  through a 64-bit path (`sdr.WideTuner`), and `power`, `capture`, `listen`
  and the offline `spectrum` report carry it, so `power -espsdr <port> -f
  5725M:5875M:100k` sweeps the ESP32-C5's 5 GHz band and a HackRF tunes to
  its 6 GHz. `power` now refuses a sweep above what the SDR tunes before it
  starts, naming the limit. An ESP-SDR board tuned outside where its chip was
  measured to receive warns once, as the firmware accepts the tune and
  reports no lock. `gophertrunk espsdr survey -port <port>` steps across a
  range and checks whether what is on the air moves with the tune, reading
  each step as follows / stuck / quiet / unclear / refused, so a board's own
  reception band can be measured; `-out` writes a CSV. The daemon (Spectrum,
  Signal Lab capture, its IQ brokers) is still 32-bit; that moves to phase 3.
- **ESP32 boards running the ESP-SDR firmware, as a burst source for `power`
  and `capture` (phase 1 of 7; not tested on hardware yet).** ESPARGOS's
  ESP-SDR firmware turns an Espressif chip's own radio into a receive-only
  sampler; GopherTrunk now speaks its burst protocol (version 6) over the
  board's serial port, with nothing installed on the host. `gophertrunk
  espsdr list` names the USB serial ports without opening them, `gophertrunk
  espsdr probe -port <port>` reports the chip, its firmware, its limits and
  one test burst, and `-espsdr <port>` on `power` and `capture` takes the
  board instead of a local SDR. The firmware accepts tuning from 100 to
  6000 MHz, but the chips receive about 1.85–2.95 GHz (plus 5.18–5.8 GHz on
  the C5), and a board captures short
  bursts with gaps between them, so it measures levels and does not feed a
  decoder. Firmware built before 14 November 2026 is refused (`probe` still
  reports it). GopherTrunk's first serial-port layer (`internal/serialport`,
  Linux, macOS, Windows) came with it. The research, the protocol and the
  plan for the other six phases are in `docs/design/esp-sdr-driver.md`.
- **`capture` names the strongest signal in the span when it records a slice
  (#1261).** With `-center` / `-bandwidth` (or `-centers`) the file keeps one
  channel and cannot show the rest. `capture` now looks at the whole span
  every 100 ms while it records, prints the strongest signal it saw and its
  level over the noise floor, and warns when that signal is outside the slice
  and the slice holds nothing within 10 dB of it. The #1261 YSF capture was
  such a file: the slice rose 19 dB, evenly, with no carrier in it. The
  sidecar records the same checks as `capture_check`.
- **The web Config Builder sets the recording format.** `recordings.format`
  and `baseband.record[].format` (`wav` or `flac`) now have a selector in the
  Recordings and Baseband sections. The test that holds the builder to the
  configuration checked a field name anywhere in the builder's types, so
  these passed on the SDR settings' `Format`; it now checks each field in its
  own section's type.
- **A digital scan-list channel says when a signal never opens it (#1261).**
  A `dmr`, `ysf`, `nxdn`, `dstar` or `dpmr` channel held above its squelch
  for two seconds with its call gate shut logs `conv: a signal held this
  channel above squelch with no <evidence> heard …` once, then at most every
  ten minutes. A keyed radio that never opened a `ysf` channel used to leave
  nothing in the log at all.

### Changed
- **Single-channel decoders log a line when their stream opens (#1329).**
  `<decoder>: receiving` names the SDR, the channel, where the SDR is tuned
  and the sample rate, and `receiving again` follows a restart. ADS-B and
  LoRa, which run on the SDR's whole stream, used to start with no line at
  all, so a log could not show whether they were running.
- **The D-STAR voice chain's start line no longer calls it unverified on
  air (#1261).** A live D-STAR call has been decoded (278 voice frames,
  "muffled but intelligible"); the docs say so too.
- **Web panels that show the same channel's symbols share one receiver.**
  Each symbol stream (`/api/v1/diag/symbols`) used to build its own
  down-converter from the SDR's full rate and its own receiver, and one
  browser tab opens three or four of them for the same channel (the
  Dashboard, Scanner and Plots pages each measure signal quality, and the
  Histogram opens another). Streams that ask for the same SDR, protocol
  and offset now read one engine, which stops when the last of them
  closes. A slow browser still drops only its own frames.
- **A `p25` scan-list channel without `nac` opens only on P25 frames.** It
  used to squelch on its level alone, so any signal above `squelch_dbfs` (an
  analog FM carrier, a DMR or NXDN transmission, a neighbour, an
  automatic-gain noise floor) opened a "p25" call and recorded it. An empty
  `nac` now works as `F7E`: any NAC, but the channel opens and holds only
  while it decodes P25 frame syncs and NIDs, as every other digital mode on
  the scan list already does. On synthetic signals with added noise, the
  gate and the P25 voice chain lose frame sync at the same signal level, so
  a call too weak to open the channel would not have decoded either. The NAC
  gate (with or without `nac`) now lengthens only its own channel's scan
  window, to half a second while that channel hears a signal, instead of
  every channel's visit on a list that has one. A p25 channel held open by a
  signal with no P25 frames logs the call-gate note the other digital modes
  log.
- **The four P25 Phase 2 channel-coding settings now say they are ignored.**
  `p25_phase2_trellis_mode`, `p25_phase2_rs_mode`, `p25_phase2_interleave_mode`
  and `p25_phase2_scrambler_mode` switched the stages of an old model of the
  Phase 2 framing (a trellis code, an RS(24,16,9) outer code, a block
  interleaver and a PN44 option) that never matched real air. Phase 2 has
  decoded on the real TDMA air format, whose coding is fixed, since v1.3.1,
  and no decoder has read these keys since. A config that sets one still
  loads, but the daemon now logs one warning per system at start-up and on
  reload naming the keys and saying they can be removed. The old model's
  code, which only its own tests still used, is removed. Decoding is
  unchanged.
- **`gen` and the P25 Phase 2 test signals are shaped by the standard's
  transmit filter.** They used a 0.20 root-raised-cosine, which ends at
  3.6 kHz, where a real Phase 2 carrier (TIA-102.BBAB 4.2.1, and the one in
  `samples/mmr`) is 6 dB down with as far again to run. The new shaping is
  within 0.6 dB of the real carrier's spectrum from 3 to 6 kHz; the old one
  was 21-23 dB low from 4 kHz up. Moving the fixtures is what found the
  carrier-seed multipath defect listed under Fixed.

### Fixed
- **System Fusion (YSF) decodes a real radio (#1261).** The first recording
  of a Yaesu handheld in DN mode framed nothing: the YSF receiver sliced its
  symbols on a fixed scale with no symbol AGC, unlike the P25, DMR and NXDN
  receivers, and that radio deviates about ±2.8 kHz, so every inner symbol
  read as an outer one. The receiver now runs the shared symbol AGC, and
  takes its symbol timing and level from the preamble each keyup sends
  (alternating outer symbols, which the timing loop and the AGC's running
  mean both misread), so the header frame is not lost. On that recording
  every frame now decodes: 3 headers, 138 voice frames, 2 terminators. The
  YSF control-channel path also gains the carrier correction the voice chain
  and the scan-list gate already ran; without it, at that radio's 0.3–0.5 kHz
  offset it lost a third of the frames and the terminators, so a call's
  grant never cleared. The `TestYSFReplay` harness now reports a
  transmitter's symbol levels in hertz.
- **The LoRa receiver ran many times slower than real time, and lost
  frames behind a failed one.** Its preamble search computed one
  full-symbol FFT per chip: measured on noise, 14x real time at 125 kHz
  with the spreading factor detected (the default) and 7x at SF12, so an
  SDR feeding it dropped most of its IQ. It now steps one symbol at a time,
  which also stops a single payload chirp passing for a preamble; a search
  that started inside a frame, as it does after a frame that failed,
  locked on it and then skipped the rest of the buffer. The same IQ now
  takes 0.06x real time at 125 kHz and 0.2x at 812.5 kHz, and frames
  decode at least as well near the sensitivity floor.
- **LoRa frames that started between two chips often failed to decode.**
  The preamble search slid in from noise one chip at a time and locked on a
  window holding only the preamble's first chips, whose bin read up to 3
  off under noise, and the timing solve dropped the preamble's fractional
  bin, so a frame starting about half a chip off the sample grid read every
  symbol half a chip late. Real frames start at any instant: on a 125 kHz
  test grid at 14 to 24 dB SNR, 35 of 144 frames at SF7 to SF10 failed
  through the receiver; none fail now.
- **A LoRa receiver on an SDR with its own `sample_rate` decoded nothing.**
  `lora.channels` built its tuner bank for the shared `sdr.sample_rate`
  rather than the rate the pinned SDR streams at (the #1316 defect, fixed
  for paging but left in LoRa), so every sub-channel sat at the wrong
  offset and chip rate, with no warning.
- **The web console's Devices page shows each SDR's tuner and gain.** It
  read `tuner` and `gain` from `GET /api/v1/devices`, which sends
  `tuner_name`, `gain_tenth_db` and `gain_auto`, so the Tuner column and the
  detail's Gain read "—" for every SDR.
- **Single-channel decoders come back after their SDR drops off USB.**
  APRS, AIS, DSC, POCSAG, FLEX, M17, MDC1200, FleetSync, LoRa, ADS-B and
  `paging.wideband` groups restarted on the dropped handle, which can never
  stream again, and decoded nothing until the daemon was restarted. The
  decoder that drives the SDR's stream now reopens the SDR when the stream
  ends (and keeps trying while the dongle is still off the bus), as the
  control and wideband SDRs already did (#1487); every decoder on the SDR
  then receives IQ from the reopened handle. Only an SDR reserved for these
  decoders (`role: dedicated`) is reopened this way.
- **A wideband paging group no longer puts a channel on the tuner's DC
  spike.** With `center_freq_hz` left at 0 the group was centred on the
  midpoint of its channels, so an odd number of evenly spaced channels put
  the middle one exactly on the DC spike of an RTL-SDR or HackRF, which
  can be stronger than a weak pager. The automatic centre is now the one
  nearest the midpoint that keeps every channel at least 30 kHz from it,
  inside the SDR's window (a start-up warning when the window is too
  narrow). A `center_freq_hz` you set is kept, with a warning when a
  channel is within 30 kHz of it. Tested with a fake SDR whose DC line is
  stronger than the pager; not run on a dongle.
- **`capture` warns about overload on a slice capture (#1261).** It counted
  ADC-rail samples on the slice it wrote, and a slice is filtered and
  decimated, so its samples never sit at the rail however hard the front end
  clipped: `-center` / `-bandwidth` captures could never warn. The share is
  now counted on the SDR's own stream, for every capture.
- **P25 Phase 1 CQPSK voice decodes a transmitter that keys up after the
  grant, and the call's EVM / SNR leave out the empty channel (#1492,
  #1438).** A voice chain starts at the grant, and the CQPSK receiver took
  its coarse carrier measurement once, from its first 2048 samples. Before
  key-up that is noise, so the call kept only the fine loop's ±600 Hz: with
  the carrier 900 Hz or more off and 0.3 s or more of noise ahead, 26 % of
  dibits came out right (chance). The receiver now measures every window for 3 s
  and one every 0.25 s after that until a window holds a carrier: 99.8 %.
  A window after the first is used only when the decoded symbols agree with
  it, because on simulcast a window can pass the carrier gates several
  hundred hertz off. The decode-quality line reports `carrier_seed`. The
  call's EVM and SNR came from its first 8192 symbols, which could be the
  empty channel before key-up or after the last unkey; they are now
  measured only between decoded voice frames (a CQPSK call keyed up 1 s
  after the grant: 71 % / 99 dB before, 5.8 % / 25.2 dB now, the same call
  with no lead 5.8 % / 25.3 dB). Synthetic signals only.
- **`power -iio`: a sweep no longer files another program's frequencies
  under its own (#1230).** The iiod on a Pluto / PlutoSky takes a retune
  from every program connected to it and tells none of the others: two
  `power` runs on one PlutoSky each wrote the other's spectra into their CSV
  (hop *k* of one matched hop *k*−1 of the other). `power` now reads the
  board's receiver frequency back after each hop and its second look
  (`-dc-check`). A hop the board was moved under is measured again, with a
  note on stderr once per run. Found moved after three measurements of one
  hop, the sweep stops with an error rather than write the other program's
  frequencies. Local SDRs and `-rtltcp` cannot be read back and are not
  checked; neither are the daemon and `capture`. Not run on a board.
- **A call that moves to another channel keeps its talker.** When the
  control channel moved a call to a new channel, the engine replaced the
  call's grant with the new one. A grant that names no radio (the P25 update
  forms carry none) set the talker back to 0, so the radio disappeared from
  the active-call view and from the call's History row, which takes the
  radio from the grant at the call's end. The call now keeps its talker
  unless the new grant names one, and keeps an emergency flag or priority
  the voice channel reported.
- **`encrypted_calls: ignore` on a system with `encryption_keys` no longer
  ends an encrypted call the instant it starts.** A grant flagged encrypted
  is let through on such a system so that the voice channel can name the
  call's key first, but the policy then ran on the grant, which names no
  key, and ended the call at once, so a call you hold the key for was never
  recorded. The call is now followed until its key is named: your key keeps
  it, another key ends it as before. A call whose key is never named (no
  encryption sync decoded) is followed to its end. `metadata` mode is
  unchanged.
- **`hunt` lists every neighbour of a DMR Tier III or Motorola site.** It
  merged neighbour sites by RFSS and site number, which these protocols
  do not have, so every neighbour after the first counted as the same site
  and was dropped. A neighbour with no RFSS or site is now told apart by
  its Tier III System Identity, or by its control channel, and the export
  names it that way instead of "RFSS 0/Site 0". P25 and EDACS neighbours
  are merged as before.
- **DMR: a Motorola Capacity Max site with RAS on decodes (#1567).** The
  site authenticates its signalling: each CSBK's CRC, the RS(12,9) parity
  of each Voice LC Header and Terminator, and each embedded link control's
  checksum is replaced by a MAC from a site key, and the block says so in
  its BPTC reserved bits. GopherTrunk threw all of them away, so the
  control channel never locked and the traffic channels logged
  `voiceheader-rs` errors instead of calls. Blocks are now checked against
  the key Capacity Max ships with (dsd-fme's `{RAS Okay}`, on a run
  given no key of your own, means the site uses it), following dsd-fme's construction; voice links with the
  Capacity Max opcodes (`0x10`, `0x20`, `0x23` under FID `0x10`) are read
  as voice calls; and a FID `0x10` `C_ALOHA` / `C_BCAST` is parsed with the
  standard layout (it was read through an invented one that took the
  backoff for the system identity). A site with a key of its own gets a
  warning instead of a silent channel; there is no setting for such a key.
  `ras_blocks` in the DMR decode-activity line counts what this accepts.
  Built from a reference decoder's source, not checked against a capture.
- **NXDN: empty SACCH blocks no longer count as CRC failures (#1261).**
  On a scrambled call the Kenwood radios on the reporter's captures send
  an all-zero SACCH block in both FACCH frames of every other superframe,
  about a quarter of all blocks. Such a block can never pass the CRC and
  carries nothing; it is not an RF error. The voice chain's ended line
  read `sacch_fail=17` on a clean call because of them; it now counts
  them in a new `sacch_empty` and leaves `sacch_fail` for the blocks the
  channel broke. Decoding is unchanged.
- **A P25 Phase 1 call's recording no longer opens with noise that matched
  the frame sync.** A voice chain starts at the grant, before the
  transmitter keys up, and noise there can match the frame sync. A unit
  whose NID did not decode was then handed to the vocoder as an LDU, 180 ms
  of noise at the head of the recording (one call in a replay of 360,
  #1528). At the start of a call such a unit is now voice only when the
  next frame sync is one LDU later, the rule that already applied after a
  terminator.
- **P25 Status Update: user status and unit status were swapped (#1455,
  by @atmatthewat).** TIA-102.AABC-D section 2.3.29 puts User Status in the
  upper 8 bits of the Status field and Unit Status in the lower 8, and
  SDRTrunk's current decoder reads them in that order too; the parser read
  them the other way round. The two values now swap places in `unit.status`
  events, alert details (`unit status N, user status M`), the API and the
  CC Activity panel, so an alert rule written against one of the values
  needs to be checked.
- **TETRA: the receiver seeds its symbol timing instead of waiting for the
  timing loop to pull in.** The TETRA receiver had no feed-forward timing
  acquisition (the DMR, YSF and P25 Phase 2 receivers do), so its Gardner
  loop started at whatever sub-symbol phase the stream began on. From near
  half a symbol it could stay there for most of a capture: the real 2 s
  control-channel capture in the repository, started at 400 sample offsets,
  decoded 0-29 CRC-clean BSCH at five of them (one none) and 31-36 at the
  rest. The receiver now measures the symbol instant from the
  constant-modulus eye on the first windows of signal and seeds the loop
  (the Phase 2 receiver's method): 31-36 at all 400, median 36 either way.
  On for the control channel (single-tuner and wideband) and both TMO voice
  chains, at start and after every resync. Real-air capture and synthetic
  tests only; not run live.
- **A P25 CQPSK call measured on an empty channel no longer reads the best
  SNR there is (#1496).** The SNR estimator for CQPSK symbols (second and
  fourth moments) has no answer on noise, and it returned its maximum there:
  99 dB, beside an EVM of 50-70 % that said the opposite. Such a call is now
  stored with its EVM and no SNR, siglab reports `no SNR (the symbols read as
  noise)` (`"snr_estimate_db": null` in its JSON, "no signal" in the Signal
  Lab console) and a `min_snr_db` bound fails, as the web's symbol meter
  already said "no signal" for the same points. Readings on a signal are
  unchanged.
- **The daemon and `capture` tune an iio board back when another program
  retunes it (#1230).** iiod takes a retune from every program connected to
  a Pluto / PlutoSky and tells none of the others. Only `power` read the
  tuning back, so a daemon or a capture sharing the board went on decoding
  or recording the other program's frequency with nothing in the log. While
  it streams, the iio driver now reads the RX LO back every 2 s. When it is
  more than 1 kHz from where GopherTrunk put it, the driver logs a WARN
  (first at once, then at most once a minute), writes its own frequency
  again and counts it. `capture` prints the count and writes it to the
  sidecar (`capture_check.foreign_retunes`). `power` turns this off and
  keeps its own check, which measures a moved hop again. Tested against a
  fake iiod; not run on a board.
- **P25 Phase 2: a simulcast echo no longer sets the carrier seed 1 kHz
  off.** The coarse carrier seed checked each window against the multipath
  bias of #492 by the symbols' modulus alone. That threshold was set on a
  test transmitter narrower than a real one: a carrier shaped by the
  standard's transmit filter (TIA-102.BBAB 4.2.1) passes it behind a
  half-symbol echo of 0.4 to 0.95, and the seed took the channel's
  680-1020 Hz bias for a carrier offset, past what the carrier loop can
  pull back, so a call on such a channel decoded at 72 % symbol errors. A
  window within 2 kHz of the tuned frequency now also has to agree with
  the symbols' own reading of the carrier left after the seed, as the
  Phase 1 CQPSK seed does. Further out the old check stays: there the
  channel filter's edge pulls the estimate toward the tuned frequency in a
  way that reading cannot tell from an echo, and the carrier loop takes up
  that error, so a carrier 3-4 kHz off still decodes. Synthetic signals
  only; no simulcast Phase 2 site has run it.

## [v1.5.3] — 2026-12-19
### Added
- **P25 Phase 1: Motorola extended function, queued and acknowledge TSBKs
  are decoded (#1532).** MFID 0x90 opcodes 0x04, 0x06 and 0x08 were logged
  as unhandled and published nothing; they now publish `unit.function`,
  `unit.queued` and `unit.ack` like the standard 0x24 / 0x21 / 0x20, with
  the target and source radios. Function class 2 of both extended function
  commands is named "individual regroup command / cancel" (it was "group
  regroup create / cancel supergroup"), and `unit.function` carries the
  regroup's talkgroup as `group_id`. Per TIA-102.AABH it regroups one radio,
  so it does not add or remove patches. Not verified on air.
- **TETRA: a message sent over the advanced link is decoded (#1531).**
  LLC PDU types 8 to 15 (EN 300 392-2 §21.2.3) were dropped. A TL-SDU the
  advanced link split into segments is now put back together from their
  numbers, its FCS is checked across the segments, and it goes to the same
  call control, mobility management and MLE handling as a basic-link one.
  Repeated segments are recognised. A TL-SDU that fails its FCS is dropped;
  one an extended link sent without an FCS is counted but not decoded. The
  debug decode-status line counts advanced-link segments, link PDUs and
  rebuilt TL-SDUs, and the MAC-END channel allocations followed and turned
  down. Not seen on air: no capture here holds an advanced-link PDU.
- **A TETRA control channel now steps its AFC out of a wrong alias bucket from the sync burst's
  own evidence (#1464, by @atmatthewat).** When the AFC's smoothed carrier estimate sits a whole f_sym/4 (4500 Hz) bucket
  off, the BSCH still decodes (at a non-zero rotation) while every SCH fails: locked but deaf.
  Two CRC-valid sync bursts agreeing on the same non-zero rotation now move the estimate by the
  whole buckets that rotation names (rotation 1 = one bucket high, 3 = one low, 2 = two), and a
  rotation-0 burst within the last three multiframes holds the bucket against a coarse-stage
  bias. Wired into both the single-channel and wideband TETRA control channels; the status line
  and the #815 offset warning carry `afc_bucket_steps`. On the real-air marginal CC capture with
  a +13.5 kHz tone at the signal's level: main latches the wrong bucket in 1.0 s and decodes no
  SCH after it; this build takes 1 step (tone from the start) or none (tone on an established
  track) and keeps decoding. The same capture shifted 6 kHz, with no tone, decodes no SCH on
  main and 266 to 290 blocks in 6 s here. The AFC's own re-prime and the step no longer both
  correct one error. Faults built on a real capture; not run on air.

### Changed
- **A scan-list channel's `label` is its alpha tag when the talkgroup
  catalogue has no entry for it (from #1248, by @LinuxBozo).** The Active
  calls panel and the call log read a call's name from the talkgroup
  catalogue, and a `scanner.conventional` channel has no catalogue entry
  unless the operator loads a CSV or names it through the API, so its
  configured `label` reached only broadcast uploads and alert rules. The
  scanner's call now falls back to the label; a catalogue entry still wins,
  and the fallback is not added to the catalogue. **This moves where such a
  channel's new recordings are filed:** `<recordings.dir>/scanner/<label>/`,
  not `<recordings.dir>/scanner/<talkgroup id>/`, the `{alpha}` file-name
  field is the label, and the sidecar's `talkgroup_tag` is filled in.
  Recordings already on disk are not moved.
- **P25: a vendor TSBK no longer logs a standard opcode name (#1532).** The
  `p25: unhandled tsbk` line named every opcode from the standard list, so a
  Motorola (MFID 0x90) opcode 0x04 read `name=UU_V_CH_GRANT`, 0x06
  `UU_V_CH_GRANT_UPDT` and 0x08 `TELE_INT_CH_GRANT`, which look like
  unit-to-unit or telephone grants GopherTrunk failed to decode. The name is
  now logged only under a standard MFID. Signal Lab's PDU inspector labels a
  vendor opcode by its MFID (`MFID90(0x0A)`), and the three Motorola opcodes
  decoded above by their TIA-102.AABH names (`MOT_EXT_FNCT_CMD`,
  `MOT_QUE_RSP`, `MOT_ACK_RSP_FNE`).
- **A clear P25 Phase 1 transmission after an encrypted one is no longer
  treated as encrypted (#1470, by @atmatthewat).** Once an LDU2 Encryption
  Sync named an algorithm, the call stayed encrypted to its end: a clear
  reply in the same call was muted under `mute_encrypted`, deleted under
  `skip_encrypted`, and with a key configured it was "decrypted" into noise.
  Encryption is now decided per transmission: the terminator resets it, the
  first ES of the next transmission is trusted at once, and a change in the
  middle of a transmission (a missed terminator) needs two agreeing ES, so
  one misread ES changes nothing. The recorder keeps the state per file: a
  clear over is recorded and played, and a file that already holds clear
  audio is kept when the call turns encrypted later (also when that clear
  audio followed a dropped encrypted stretch, which the PR as submitted
  deleted). Limits: the recorder learns the state from the event bus, so
  about 360 ms at the start of an over that changes state is handled as the
  previous state was; under `encrypted_calls.mode: ignore` a call still
  ends at its first encrypted state.
  **Changes for API consumers of `call.encryption`:** it is now also
  published with `algorithm_id` 128 (clear) when a Phase 1 call is or goes
  clear, as Phase 2 already did, and for a call's first state and each
  change, not on every LDU2 (the message indicator can no longer be followed
  through the event); alert rules with `encrypted: only` do not match the
  clear ones. **Phase 2 recordings change too:** the recorder now acts on
  any clear `call.encryption`, so a Phase 2 call flagged encrypted whose
  sync says clear is un-muted, and recorded under `skip_encrypted`. Tested
  on synthetic calls only: no live call mixing clear and encrypted overs
  has been run.
- **P25: a Motorola patch expires when the system stops announcing it, and
  keeps every member it was announced with (#1532).** A patch stayed until
  restart unless a MOT_GRG_DEL_CMD was heard, so a site that ended it another
  way left later grants on the supergroup attributed to the old members, and
  passing the scan-list gate on them. TIA-102.AABH §3.2.1 has the system
  repeat MOT_GRG_ADD_CMD while a patch lasts; a member now leaves the patch
  three repeat intervals (at least 60 s) after the last add that named it,
  and the log says `patch group expired` when the whole patch goes. An add
  now adds its members to the patch instead of replacing the list, so a
  patch of more than three talkgroups, which takes several adds, no longer
  flips between them. Not seen on air.

### Fixed
- **Survey: the blind DCS scan tries the 104 codes most radios offer, and
  645 (#1533, by @atmatthewat).** It had the 83 of the TIA-603 table, so an
  analog carrier on one of the other 22 (036, 122, 645 and more) was reported
  active with no `dcs_code`. 645 sends the same stream as 526 and is reported
  as 526. The eight further codes some Motorola radios offer (006, 007, 015,
  017, 021, 050, 141, 214) are still not scanned. A carrier with no DCS takes
  about a quarter longer to survey (105 codes tried, not 83).
- **TETRA: a channel allocation in a MAC-END is followed (#1531).** A
  message too long for one block carries its allocation only in the
  MAC-END (EN 300 392-2 §23.5.4.1), and GT read it only to skip it, so a
  fragmented D-SETUP never started a call. It is now followed for the group
  or radio the first fragment was addressed to: when the LLC FCS passes, or,
  with no FCS, when the rebuilt message is call control and not a release.
  Never for an encrypted chain, a failed FCS, or a D-RELEASE /
  D-DISCONNECT. Not seen on air: none of the available captures has one.
- **DMR BPTC(196,96) blocks are accepted on whether they decoded, not on
  how the decode went (#1444, by @atmatthewat).** Every CSBK, Voice LC
  Header, Terminator with LC, PI header, data header and idle burst goes
  through this decoder, and its accept rule was wrong at both ends. It
  rejected a block if any row or column decode failed in any pass, even when
  a later pass repaired it, and it never checked that the result was a
  codeword, so it accepted 9.5 % of random noise as a valid block. A block is
  now accepted when every data row checks, at most one column does not, and
  the codeword of the decoded data is within 14 bits of what was received;
  the returned count is that distance. Measured on 300,000 blocks per bit
  error rate, right / wrong decodes at 1, 2, 3 and 5 %: 294,819 / 195,
  278,731 / 2,799, 250,303 / 11,561 and 162,835 / 50,124 before;
  299,623 / 72, 294,626 / 1,060, 277,476 / 4,211 and 194,347 / 12,917 after.
  Random words accepted: none of 3 million. On the committed captures: one
  wrong Voice LC Header and two noise blocks that main accepted are now
  rejected, each direct-mode capture gains one right header, and nothing is
  lost. Not measured on a live weak signal.
- **DMR embedded Link Control decodes on weaker signals (#1443, by
  @atmatthewat).** The embedded LC (talkgroup and radio ID carried across
  voice bursts B to E) is seven Hamming rows and a row of column parity, and
  the decoder used only part of that: one bit error in the parity row
  rejected the whole LC, and a row with two errors was never rebuilt from
  the column parity. All eight rows are now Hamming-decoded, and one row
  with two errors is rebuilt from the other seven when they needed at most
  two corrections between them and the rebuilt row differs from the received
  one in at most two cells. That last test was added in review: without it a
  row holding three errors was "corrected" to another codeword and copied
  into the rebuilt row, and the block passed as a Link Control nobody sent
  (on a real-air block with five flipped bits: talkgroup 99 kept, source
  3024109 read as 5127405). Measured over 1,000,000 LCs per random bit error
  rate, right / wrong decodes at 1, 2, 3 and 5 %: 789,137 / 0, 545,052 / 0,
  338,112 / 0 and 101,192 / 1 before; 988,278 / 0, 888,769 / 4, 683,633 / 17
  and 268,270 / 40 after. On the committed direct-mode capture: embedded LC
  in 2 of 2 superframes, where main had 1 of 2. Not measured on a live weak
  signal.
- **TETRA: the downlink MAC-END header is read with its "position of grant"
  bit (#1531).** The bit (EN 300 392-2 Table 21.59) was missing, so the
  length indication, the slot-granting and channel-allocation flags and the
  start of the last fragment were read one bit early, and every TM-SDU
  completed by a MAC-END was rebuilt wrong from that seam on. Not seen on
  air: none of the available captures has a MAC-END.
- **DMR Tier III: the Aloha beacon's System Identity Code was read from the
  wrong bits (#1441, by @atmatthewat).** `ParseAloha` took CSBK bits 32-47
  as the system id. The code is at bits 40-55 (ETSI TS 102 361-4 Table 7.19,
  as the contributor reads it); bits 32-39 are the end of NRand_Wait, Reg
  and Backoff. So the id was half access-control state, and because the lock
  is keyed on it, `cc.locked` was published again with a new `sysid` every
  time the site changed its backoff. On the committed real-air control
  channel capture the Aloha now reads 0x4015, the code the two committed
  off-air C_BCAST blocks carry at the same bits; the old code read 0xF140.
  **A Tier III system's logged and reported `sysid` changes with this fix**
  (61760 becomes 16405 on that site). The other Aloha fields follow the
  table too. Not run against a live Tier III site.
- **DMR Tier III: C_BCAST Adjacent Site and General Site Parameters were
  read from the wrong bits (#1447, by @atmatthewat).** Every C_BCAST carries
  the sending site's System Identity Code at CSBK bits 40-55; an adjacent
  site is named by the top 14 bits of its own code (bits 21-34) and its
  channel is a 12-bit logical channel number at bits 68-79. The old parsers
  read a "system", "RFSS", "site", "LCN" and "color code" from byte-aligned
  octets the messages do not carry: on the committed off-air Gen_Site_Params
  block they read system 0x00B1 where the block carries 0x4015, and every
  neighbor was stored under the serving site's code, so the topology kept
  one. DMR Tier III topology no longer reports an RFSS or site number, and a
  neighbor's `system_id` is its 14-bit identity. The shared fields are
  confirmed on two off-air blocks; no capture holds an Adjacent Site
  announcement, so that layout rests on the standard's table alone.
- **A DMR Tier III grant naming LPCN 4095 is no longer followed to a made-up
  frequency (#1454, by @atmatthewat).** That channel number means "the
  absolute Tx/Rx frequencies follow in an appended MBC block" (ETSI TS 102
  361-4, as the contributor reads it; no capture here holds one). It was
  resolved through the band plan like any channel (base + 4094 x spacing,
  about 51 MHz up on a 12.5 kHz plan) and fed to the band-plan learner. Such
  grants are now dropped with a WARN at most once per ten minutes per
  channel, since the appended block is not decoded yet: calls granted that
  way are not followed.
- **TETRA: a MAC PDU after a MAC-END in the same block is read (#1530,
  #1531).** The walk over a block's PDUs stopped at a MAC-END because its
  length was read one bit early; with the header read as Table 21.59 lays
  it out, a MAC-RESOURCE that follows a MAC-END (a grant or a release) is
  handled like one that follows another MAC-RESOURCE. Not seen on air.
- **P25 Phase 1 terminator link control (TDULC) decodes on real air (#1459,
  by @atmatthewat; refs #376, #1438).** The TDULC protects its link control
  with the (24,12,8) extended Golay code of TIA-102.BAAA-B Table 3. The
  decoder used `framing.GolayDecode24_12`, a different (24,12) code (4094 of
  its 4096 codewords differ, and its minimum distance is 4), so no real
  TDULC could decode; the round-trip tests passed because the encoder used
  the same wrong code. The Table 3 code is the one two other decoders in
  this repository already use (mbelib's for DMR voice, MMDVMHost's for YSF:
  0 of 4096 codewords differ), and a committed run of eight real-air TDULCs
  holds 96 exact codewords under it. On that run: 0 frames decoded before,
  all of them now, with no bit corrections. The talker alias and source ID
  the voice chain reads from a TDULC can now reach it; no TDULC carrying
  either has been seen on air yet.
- **P25 Phase 1 link control and encryption sync: wrong Hamming(10,6,3)
  parity table (#1469, by @atmatthewat).** Each symbol of the LDU1 link
  control and the LDU2 encryption sync is protected by a (10,6,3) Hamming
  word, and the parity table used for it matched no reference. It now
  follows TIA-102.BAAA-B Table 4. A clean word decoded under either table,
  which is why real encrypted calls decoded and this went unseen; a word
  with a bit error was often handed to the outer Reed-Solomon code as a
  wrong symbol. In simulation, right decodes of 50,000 at 4 % bit errors:
  link control 33,824 before, 49,994 after; encryption sync 15,460 before,
  49,613 after. Wrong decodes do not rise. The evidence for the table is an
  off-air encryption sync whose 24 words are all codewords of it (17 of 24
  under the old one) and the contributor's own recordings.
- **P25 Phase 1 link control and encryption sync: Reed-Solomon erasures from
  the inner code (#1469, by @atmatthewat).** A Hamming word that cannot be
  corrected is now reported as such, and when the errors-only Reed-Solomon
  decode fails, the symbols of up to four such words are tried as erasures,
  with parity held back so the check on the result stays as strong. The
  gain is small and sits where the signal is already poor (link control at
  10 % bit errors: 33,673 right of 50,000 against 31,187). Wrong decodes do
  not rise: 143 of 200,000 random encryption-sync fields accepted with and
  without it, 0 link-control fields.
- **TETRA: an LLC basic-link PDU with an FCS is now checked against it (#1530).**
  The 32-bit FCS on BL-DATA / BL-ADATA / BL-UDATA / BL-ACK "with FCS"
  was stripped and never checked, so a corrupt or spliced PDU still
  reached call control: a garbled D-RELEASE could end a live call. A PDU
  whose FCS fails is now dropped (EN 300 392-2 §22.3.1.5, annex C), and
  the debug decode-status line counts `llc_fcs_pass` / `llc_fcs_fail`.
- **TETRA: every MAC-RESOURCE in a MAC block is read, not just the first (#1530).**
  A block can carry several MAC PDUs back to back (EN 300 392-2 §23.4.2.3),
  and the control channel stopped after the first, dropping any grant or
  release in the PDUs after it. A real SCH/F block from the 467.913 MHz SCBS
  capture is a D-CONNECT to the calling radio followed by the D-SETUP for its
  talkgroup: only the D-CONNECT was published. The walk follows a PDU only
  across a valid length indication and stops at a Null PDU, fill bits, a
  reserved or overlong length, or a MAC-FRAG / MAC-END.
- **P25 uplink frequencies from a 700/800/900 MHz band plan had the wrong
  sign (#1448, by @atmatthewat).** The Transmit Offset of the Identifier
  Update (TSBK 0x3D and Phase 2 MAC 0x7D) is a high/low flag plus an 8-bit
  magnitude in 250 kHz steps, and was read as a two's complement number. An
  800 MHz site sending "45 MHz below" showed its uplinks 45 MHz above the
  downlink, and a 700 MHz "+30 MHz" read as -34 MHz, which is no band's
  split. Only the transmit offset and the uplinks derived from it (network
  report, hunt report and export, Systems and Hunt panels) change; downlink
  and voice frequencies were never affected. The VHF/UHF and TDMA forms and
  `p25_band_plan` entries were already read this way. No committed capture
  carries the message.
- **A failed P25 Phase 1 TSBK block no longer throws away the blocks after
  it (#1449, by @atmatthewat).** A trunking data unit carries up to three
  TSBK blocks, each with its own CRC, but one bad block ended the decode of
  the whole unit. The decoder now goes on to the next block positions. A
  block reached after a failure may not exist (the failed block's Last Block
  flag is lost), so it must pass its CRC with no more than 20 trellis
  corrections, which none of 3,000,000 random blocks did, and its failure is
  not counted in the frame-error figures (so that figure reads lower on a
  bad channel). On the nine real-air MMR captures with white noise added,
  TSBKs before / after: 318 / 327 at -6 dB, 212 / 248 at -4 dB, 75 / 128 at
  -3 dB; unchanged on the clean captures.
- **Encrypted P25 control messages are no longer read as clear ones (#1450,
  by @atmatthewat).** A Phase 1 TSBK and a Phase 2 MAC PDU carry a Protected
  (P) bit that says their contents are encrypted. GopherTrunk ignored it and
  parsed the ciphertext by opcode, so a protected message could become a
  grant, a band plan entry, a neighbor site, a talker or the end of a
  transmission. A protected message is now discarded: it still counts as a
  decoded frame and keeps the lock alive, and each control channel or call
  logs the first one at INFO. Phase 1 adds a `TSBKProtected` counter. None
  of the 1783 TSBKs and 1464 MAC PDUs in the committed real-air captures is
  protected, so nothing there changes. The Phase 2 bit (bit 0 of the PDU
  header) is read as the contributor reads TIA-102.BBAD-A; no capture here
  has it set. If a Phase 2 control channel holds its lock and grants
  nothing after this change, look for that INFO line.
- **P25 Phase 2 Motorola talker aliases sent with a non-zero sequence number
  now decode (#1461, by @atmatthewat; refs #773, #1438).** The alias
  header's 4-bit sequence sits in the high nibble of its ninth octet; GT
  read it from the octet before, which is always zero, so every header
  looked like sequence 0 and the data blocks of any other sequence were
  dropped. Sites step the sequence with each alias they send, so most
  aliases never completed; the capture GT was pinned on happens to be
  sequence 0. A committed on-air alias with sequence 9 is not published on
  main and is published, CRC-valid, here. The contributor measured 2 alias
  events from 72 headers before and 68 after on nine live call slices
  (attachments not reachable from here).
- **P25 Phase 1: a frame header naming a data unit no P25 frame carries is
  rejected (from #1157, by @spinkham).** The NID's BCH(63,16) code corrects
  a mis-aligned or noise-filled candidate into some codeword, and the
  per-DUID flag bit rejects only half of those. Nine of the sixteen DUID
  values belong to no Phase 1 data unit; a NID carrying one is now refused
  (`ErrNIDReservedDUID`) before a block's worth of trellis work is spent on
  it. Equal to main within one TSBK per run on the real-air MMR control
  channel at every noise level tried. The rest of #1157 (the
  decision-directed AFC on the control channel) is not taken: it gains
  about 5 % at the weak edge and loses about two seconds of control channel
  after a 100 Hz carrier step.
- **The P25 Phase 1 control channel decodes the channel it is tuned to, and
  weaker signals (#1442, by @atmatthewat).** The C4FM control-channel
  receiver had no channel filter: its FM discriminator saw the whole 48 kHz
  stream, two neighbour channels either side and four times the noise a
  12.5 kHz channel needs, so the strongest carrier in the stream won,
  whatever the tuned frequency. The real-air MMR captures hold control
  channels of one system on a 12.5 kHz raster: tuned to a weaker one, the
  old receiver decoded the strong site next door (or nothing), and tuned to
  an empty channel beside the strong site it decoded that site. The receiver
  now filters to ±6.25 kHz ahead of the discriminator, with an oscillator
  ahead of the filter that follows the carrier. Each of those channels now
  decodes its own site (331 to 347 TSBKs over nine captures, where the
  strong site gives 348) and the empty one decodes nothing. With white noise
  added to the strong site, TSBKs before / after: 75 / 328 at -3 dB, 0 / 245
  at -1 dB, 0 / 152 at 0 dB. On in the control-channel decoder, the wideband
  engine, the symbol scope and Signal Lab replays.
  **What it costs: a control channel now needs the tuner within about
  ±6 kHz** (reliable to 6-7 kHz, uneven at 8, nothing by 9-10 kHz). The old
  receiver locked a strong site with the tuner up to about 18 kHz off. That
  is about 8 ppm at 850 MHz, 15 ppm at 460 MHz and 45 ppm at 155 MHz, so an
  SDR with an uncorrected frequency error that locks today may not. Set
  `ppm` (or calibrate the SDR); for one that cannot be corrected,
  `p25_phase1_channel_filter: off` on the system puts the old receiver back.
  CPU per control channel rises by about a third. Replayed real captures,
  with added noise; no live run.
- **TETRA: fragmented messages on two control timeslots no longer get mixed
  up (#1530).** GT kept one reassembly for the whole carrier, so a start
  fragment on a common SCCH discarded the MCCH's half-built message, and the
  MCCH's MAC-END then completed the SCCH's message under the wrong group and
  timeslot. Each timeslot now has its own chain (EN 300 392-2 §23.4.3.1.1
  reassembles "on this control channel"). A failed slot on another timeslot
  no longer abandons a chain, and a continuation on another timeslot no
  longer completes one.
- **P25 Phase 2 decodes weak signals better: the receive filter's roll-off
  is 1.0, was 0.20 (#1456, by @atmatthewat; refs #1438).** TIA-102.BBAB
  4.2.1 shapes the transmitter with a raised cosine (α = 1) that is 6 dB
  down at 3.6 kHz and runs to 7.2 kHz. The real carrier in `samples/mmr`
  follows it: its spectrum is 3.4 dB down at 3 kHz, 13.4 dB at 5 kHz and
  23 dB at 6 kHz. The receive filter was the Phase 1 value and cut the
  signal off at 3.6 kHz. With white noise 1 dB above the carrier's power,
  112 of 136 signalling bursts decode CRC-valid against 58 before; the clean
  captures decode the same. The synthetic test signals still use a 0.20
  transmit filter, so their sensitivity figures are lower than before.
- **P25 Phase 2 and Phase 1 CQPSK: the fine carrier loop tracks frequency
  only (#1468, by @atmatthewat; refs #1438).** The loop also stepped its
  de-rotation phase by a proportional term every symbol. The detector after
  it is differential and needs no carrier phase, so the step only added the
  noise of the last two symbols to the next one (about 5 % more noise
  variance). The time constant is unchanged. On the real MMR Phase 2 carrier
  with white noise at -1 dB, 910 of 1800 signalling bursts decode against
  786 before; the synthetic Phase 1 CQPSK sweep reaches 1 % symbol errors
  0.2 dB sooner. Phase 1 CQPSK is measured on synthetic signals only.
- **P25 Phase 2 carrier pull-in is centred on the carrier (#1457, by
  @atmatthewat; refs #1438).** The receiver modelled the H-DQPSK phase steps
  as π/8 + k·π/2; TIA-102.BBAB 4.2.1 makes them ±π/4 and ±3π/4. Its carrier
  loop therefore ran 375 Hz above the carrier (the 375 Hz that #1438 took
  out of the reported offset) and pulled in from -1125 to +375 Hz, not
  ±750 Hz. The receiver now uses the standard's steps and the report needs
  no correction. On the real MMR carrier with noise at its own power, moved
  400 Hz up: no signalling burst decoded before, 50 now; moved 400 Hz down:
  67 before, 60 now. The docs and two web panel labels called the waveform
  "π/8-shifted DQPSK" and now say what the standard does. Signal Lab's
  identification (also used by `hunt` and RF Scope) now credits Phase 2 sync
  words only when they are whole 180-dibit packets apart: with the corrected
  steps a 2-FSK carrier reaches the sync search as two dibits a quadrant
  apart, which is what the sync word is made of, and random 2-FSK at ±1200
  or ±600 Hz was named P25 Phase 2 at 0.45 to 0.62 confidence (floor 0.40).
  With the check it is inconclusive (0.23 at most) and the real MMR carrier
  is still identified at 0.72.
- **P25 Phase 2 framer and Phase 1 CQPSK sync find a carrier a quarter turn
  off (#1463, by @atmatthewat; first reported in #1154 by @spinkham; refs
  #1438, #915).** A carrier error of a multiple of 1500 Hz (the symbol
  rate / 4) turns every differential symbol by whole quarter turns, which
  the fine carrier loop cannot see, so the framer searches its sync word
  under four rotations. Its table was (d + r) mod 4, but the receiver hands
  it canonical TIA dibits, where a quarter turn is the cycle 0 → 1 → 3 → 2 →
  0 and a half turn is 3 - d. A carrier 1500 Hz from the loop's lock was
  never framed, and at 3000 Hz the sync word matched under the wrong
  rotation and every packet was de-rotated into garbage. On the real MMR
  carrier with the coarse seed held off and the carrier moved ±1500 Hz: 0 of
  33 bursts framed before, 33 now, all 6 signalling bursts CRC-valid. The
  Phase 1 CQPSK / LSM sync search had the same table (a quarter turn there
  is 1200 Hz): synthetic only, 0 of 40 TSBKs before, 40 now. The C4FM path
  is unchanged.
- **P25 Phase 2: the first bursts after the carrier seed lands are kept
  (#1490, by @atmatthewat; refs #1438).** On a call whose carrier is more
  than about 750 Hz off, the framer can lock on a turned copy of the frame
  sync before the receiver's coarse carrier seed lands. The seed then turns
  the dibit stream back on the same timeslot grid, and the framer cut
  garbage until the next sync word: about three bursts (90 ms) lost at the
  start of the call. The framer now reads a missed ISCH under the other
  three rotations on its own grid and carries on, timeslot count included.
  The two new places that turn a packet use the quarter-turn table of #1463;
  as the two branches were written they merged without a conflict and
  de-rotated such a packet wrongly, which no test of either caught. A
  carrier step is also no longer counted as a break in the symbol stream
  (`GridChanges`).
- **A P25 Phase 2 call whose carrier is late or weak no longer stays at 0 Hz
  for good (#1462, by @atmatthewat; refs #1438).** The receiver measured
  windows for a carrier for 3 s and then settled on 0 Hz for the rest of the
  stream, so a talker who keyed up more than 3 s after the grant on an SDR
  more than a few hundred Hz off decoded nothing. After 3 s it now measures
  one window every 0.25 s and seeds on the first that holds a carrier. On
  the real MMR carrier with 3.5 s of noise ahead of it, at +3.4 kHz,
  -3.4 kHz, +1.2 kHz and +300 Hz: none of 33 sync words before, 31 to 34 of
  34 with this set of changes. Noise alone is never taken for a carrier.
- **P25 Phase 2 voice on a dedicated SDR no longer loses calls to an
  adjacent channel (#1473, by @atmatthewat; refs #1438).** A dedicated
  (non-wideband) voice SDR's front end decimates to 48 kHz with a filter
  designed at the input rate, so at 2.4 MS/s it passes everything within
  ±24 kHz: the channel select a wideband tap's stream gets was never
  applied, and a P25 channel 12.5 kHz away pulled the receiver's carrier
  estimate off or onto itself. The receiver now selects ±6.25 kHz around
  the carrier after its coarse correction, and measures that correction
  through the same filter, so a carrier the tuner put a few kHz off is not
  cut. On the real MMR carrier with a synthetic neighbour 12.5 kHz away:
  none of 6 signalling bursts decoded without the select, 4 to 6 with it;
  with no neighbour the decode is unchanged. The wideband-tap path is
  unchanged. No capture with a real adjacent channel has been through it.
- **TETRA: a missed control-channel burst now discards a partial TM-SDU
  (#1530).** A burst whose training sequence was not detected produced no
  slot, so nothing abandoned the fragment chain and a MAC-END one frame
  later completed it across the lost continuation (EN 300 392-2
  §23.4.3.1.1 b) ii)). A continuation is now refused when any slot of the
  chain's control channel since its previous piece brought no burst (a
  decoded sync burst counts as one). Skipped under MCCH sharing, where slot 1
  is silent in other cells' frames.
- **The conventional scanner no longer needs `recordings.dir` (from #1249, by
  @LinuxBozo).** The scanner, and the conventional channels on a wideband SDR
  (#1288), were built only when the file recorder existed, which needs
  `recordings.dir`. A config with a scan list and a voice SDR but no
  recordings directory built no scanner (silently until #1329, with a
  warning since). Trunked systems already fell back to a decoder that writes
  no files; the scanner now uses the same one, so scanning, live audio and
  the call log work without recordings.
- **TETRA: encrypted control-channel messages are no longer read as clear
  ones (#1530).** On an air-interface-encrypted cell (security class 2 or 3) the
  control channel decoded the ciphertext as if it were plain signalling, so
  random bytes could end a real call, log a phantom talker, or lock onto an
  invented cell identity. Encrypted messages are now skipped (counted as
  `encrypted_tmsdus` in the debug decode-status line).
- **The TETRA "locked but deaf" escape fires when the AFC sits one alias
  bucket off (#1465, by @atmatthewat).** With the carrier estimate 4500 Hz (a quarter of the symbol
  rate) wrong, every symbol is turned 90°: the sync burst still decodes,
  because it is searched under all four rotations, and every signaling
  block fails. The 12 s no-signaling watchdog added for that state (#1111)
  also counted the sync burst's own SYSINFO block, which kept decoding at
  the turned rotation, so the watchdog never started and the lock looked
  healthy forever. That block now counts only when it decodes unturned.
  On the committed marginal capture with a synthetic tone holding the AFC
  in the wrong bucket, the first resync now fires 12 s after the last
  signaling block, and the third, 36 s after, drops the lock for a
  re-hunt; before, nothing fired in 180 s.
- **`wmbus -log` keeps logging when the terminal dies (#1256).** A run
  started through `su` keeps going when Termux is restarted under it, but
  every write to the dead terminal fails, and the first failure stopped the
  log too: the reporter's 17 Dec run decoded and saved snippets for another
  97 s with nothing more in its log, not even the stop line. The screen and
  the log are now written separately; the log gets one line saying the
  screen went away (and the screen one line if the log fails). A second run
  started while that one still holds the dongle now says the dongle is
  claimed by another process instead of a bare "device or resource busy",
  and the start line names the gain (`gain auto`, `gain 10.0 dB`).
- **NXDN: a call's VCALL can no longer be pieced together from two SACCH
  superframes (#1536, by @atmatthewat; refs #1261).** When exactly four SACCH
  blocks in a row failed their CRC or their frames were lost, the first half
  of one superframe was joined to the second half of the next, and that VCALL
  could name a cipher or key id the call does not use: a clear call read as
  scrambled, which `recordings.skip_encrypted` turned into a deleted
  recording. A CRC failure, a lost frame or a non-superframe SACCH now starts
  the assembly over. On the real-air clear Kenwood slice with a 160 ms hole
  cut into it, main announced "scrambler, key 13" for a clear call; this
  build announces nothing from the damaged stretch. The two known-key
  scrambler captures decode as before. Not run on air.
- **NXDN: frames on a composite control channel (RTCH_C) are no longer
  read as control-channel (CAC) messages (#1535, by @atmatthewat).** They
  carry voice and SACCH / FACCH1, like a traffic channel; a frame that passed
  the CAC check by chance (about 1 in 65 536) could lock the control channel
  on a garbage site or publish a garbage grant. The real-air control channel
  slice decodes as before; no composite control channel capture exists.

## [v1.5.2] — 2026-12-16

### Added
- **`tuner_strategy: ols` (overlap-save) for wideband SDRs** (#1509). One
  shared FFT of the wide IQ per 20 ms block, and each channel a small
  inverse FFT of the bins around it, so the cost grows little with the
  number of channels. TETRA channels and control hunts (`control_hunt`,
  `control_hunts`) can run on it; until now both forced `ddc`. Output comes in
  20 ms blocks plus a 2.5 ms filter delay. Opt-in only (`auto` still picks
  `ddc` up to 6 channels and `polyphase` above); `sample_rate`/40 must be a
  whole number with only factors 2, 3 and 5, or the device warns and uses
  `ddc`. On air so far for minutes only (P25 Phase 1 on an Airspy R2).
- **Wideband voice taps on the overlap-save bank** (#1509). With
  `tuner_strategy: ols`, a wideband voice tap or a P25 Phase 2 signalling
  tap on the same SDR opens a tap on the engine's bank for the call (one
  small inverse FFT per 20 ms block) instead of running its own
  down-converter over the whole wide stream. The SDR clock correction
  (#1438), the voice diagnostics record (`tap.converter: overlap-save`)
  and the lost-IQ count (#1288) work as before; the stretch a hunt
  borrows the SDR for counts as lost IQ. The 48 kHz filter is designed
  when the taps are bound at start-up, not by the first call. With `ddc`
  or `polyphase` nothing changes. On air so far for minutes only (P25
  Phase 1 on an Airspy R2).

### Fixed
- **Airspy R2 / Mini: sample packing is switched off on open (#1518).** The firmware
  keeps packing on while powered, so after another program left it on,
  GopherTrunk read the packed 12-bit samples as 16-bit words: every sample
  near full scale (+14.5 dBFS, 94 % at the rail on an R2 here), a
  "wideband front end overloaded" warning that no gain setting cleared, and
  nothing decoded until the radio was power-cycled or another program
  turned packing off. The HydraSDR path already did this.
- **`make test` no longer fails `TestCQPSKPointFixtureMatchesTheEngine` on
  arm64 (reported on #1518).** It held one 800-symbol window of the CQPSK
  receiver's empty-channel output to the web fixture's, but that output is
  not the same from machine to machine (arm64 fuses multiply-adds), and
  about once every 4 s of noise the receiver's equalizer overshoots for a
  few symbols. The noise case is now checked against a longer run. Test
  only; the receiver is unchanged.
- **macOS and Windows live audio: oto v3.3.3 → v3.4.1 (reported on #1518).**
  On macOS, oto v3.3.3 starts its audio output with a data race (`-race`
  reports it, inside oto): the code that opens the output and the code
  that tells it the output is ready both use one variable. If the
  scheduler ran them in the wrong order, opening the audio output would
  wait for good and the daemon would hang at start-up with
  `audio.enabled: true`. Nobody has reported that hang. v3.4.0 fixed the
  race. The bump changes two other things that were not tried on a Mac or
  a Windows PC: oto no longer pauses the audio output on macOS sleep and
  resumes it on wake, and oto's player `Close` does nothing now, so the
  player is paused when live audio is closed. Linux plays through ALSA
  and does not use oto.
- **`cmd/gophertrunk` tests no longer open the computer's audio output
  (#1518).** Two reload tests built a daemon from a config with
  `audio.enabled: true`, which opened the real output device (ALSA on
  Linux, oto elsewhere). On macOS that is where `make integration` failed
  under `-race`. A guard in the package's `TestMain` gives every test an
  output that takes its samples and plays nothing.
- **`wmbus`: a frame that is only the sender (L = 9) prints its sender
  (#1256).** ista heat cost allocators send frames that end after the data
  link header, with no CI field. The parser needed the CI byte, so they
  printed `error: wmbus: telegram shorter than the data link header` with no
  sender, and `-save-frames` named their snippets `unknown_unknown`. They now
  print `link header only (no application data)` with the manufacturer, ID,
  version and device type (`"link_only": true` in `-json`). Found on the
  reporter's 15 Dec run: two CRC-valid frames from ista 61086486 and
  61086473.
- **P25 Phase 1 voice: "voice IQ has holes" no longer fires on terminators
  and data PDUs (#1522).** After an over a site sends a train of TDULCs 216 dibits
  apart, and often a data PDU ahead of it. The LDU assembler took a PDU, or a
  TDULC whose NID did not decode, for an 864-dibit LDU: it handed that window
  to the voice path and counted the next terminator's sync as IQ lost
  upstream. It now skips PDUs and TSDUs after their NID, and treats a unit
  with an undecodable NID as a terminator when the next frame sync arrives
  in the first half of an LDU's length. On 360 calls captured off the air
  the warning went from 18 calls to 1 with the same voice frames decoded.
- **P25 Phase 1 voice: a call's recording no longer ends with noise after
  its terminators (#1522).** When the carrier dropped after the train of
  TDULCs at the end of an over, the noise that followed could match the
  frame sync with an NID that did not decode, and went to the recording as
  voice: up to 180 ms at the end of a call, or a short recording of its own
  holding nothing else. After a terminator, such a unit is now taken for an
  LDU only when the next frame sync follows exactly one LDU later, as it
  does for a real one. An LDU right after a terminator whose NID did not
  decode AND whose next unit was lost is now dropped too.

## [v1.5.1] — 2026-12-15

### Fixed
- **`wmbus -s1` no longer reports chance matches as S1 telegrams (#1256).**
  S1's access code is 24 chips with one allowed wrong, which noise matches
  about once in 10 s. On the reporter's 14 Dec walk all 78 S1 "telegrams"
  were such matches: every block failed its CRC, the sender's included. An
  S1 frame whose first block fails its CRC, after the usual repair, is now
  dropped 6 ms in instead of being read for up to 140 ms and reported.
  `-save-frames` also cut S1 snippets far too short: they were sized with
  T1 / C1's chip rate, a quarter of an S1 telegram's air time, so a saved
  S1 snippet could not be replayed. Not yet run on a phone.

### Changed
- **`wmbus` repairs more C mode telegrams hit by bursts of noise (#1256).**
  When a block fails its CRC, the decoder tries flipping the bits it was
  least sure of. A bit is now counted as less sure when both FSK tones carry
  energy at its chip, which is what a short burst of noise does, and not
  only when the two tones' difference is small. On the reporter's 11 Dec
  walk the noise between telegrams came in bursts about every 175 µs, three
  times as many as on earlier walks, and telegrams decoded about 6 dB worse
  than on the 1 Dec walk at the same signal-to-noise ratio. Replayed, that
  walk's 171 saved telegrams decode 94 in sequence (86 before); over five
  walks (2,306 telegrams) 1,835 (1,782). The repair tries the same number of
  candidates as before, so the chance of passing a damaged block is
  unchanged. Not yet run on a phone.
- **The Windows portable ZIPs no longer carry the `gophertrunk-web\`
  folder** (#1460). Microsoft Defender removed the v1.4.8 portable ZIP
  while it downloaded, as `Program:Script/Wacapew.A!ml`: a machine-learning
  verdict on script content. The only scripts in that ZIP were the
  standalone web consoles' JavaScript, and `gophertrunk.exe` already serves
  the same consoles from its own built-in copy. The standalone copy is now
  a separate download, `gophertrunk-<version>-web-consoles.zip`; the
  installer and the Linux and macOS archives still include it. The release
  build (and the pull-request build) fails if a script file gets back into
  a portable ZIP. Whether this is enough for Defender is not known: no one
  has run Defender on the new archive yet.

- **Go 1.27 is now required, and macOS 13 (Ventura) is the oldest supported
  macOS** (#1501). `go.mod` moves to `go 1.27.1` with the toolchain pinned to
  1.27.5 (the newest patch release, as before for the stdlib advisories),
  and CI, the release workflows and the Docker builder follow. Go 1.26 was
  the last Go release to support macOS 12, so the macOS binaries are now
  supported on macOS 13 or later; the README, download page and macOS
  install guide say so. Building from source needs Go 1.27.1 or later (an
  older `go` downloads the pinned toolchain).
- **Every FFT now comes from the go-fft library** (#1501, PR #1502;
  `github.com/go-fft/fft`, pure Go, BSD-3-Clause). `internal/dsp/fft` was a thin wrapper over gonum's
  `complex128` FFT, with a hand-written `complex64` radix-2 transform beside
  it for `gophertrunk power`, and the cryptolab spectral randomness test and
  band inversion carried FFTs of their own. All of them now go through
  `internal/dsp/fft`, backed by go-fft: the spectrum and waterfall, Welch
  and averaged spectra, hunt and survey sweeps, the polyphase channelizers,
  LoRa demodulation, AM carrier tracking and squelch, the DMR LCN onset
  detector, the symbol scope mixer, Signal Lab, the SDR group seam check,
  the IMBE / AMBE unvoiced synthesis and the `power` sweep. The transforms
  keep their conventions (forward unnormalized, inverse divided by the
  length) and agree with a direct DFT to 1e-12 (double precision) at every
  length tested, primes included; results differ from before only in the
  last bits, and on amd64 those bits can differ between CPUs (the library
  uses FMA where the CPU has it). go-fft's plans are safe to share between
  goroutines, which gonum's were not, and `fft.New` now hands out one shared
  plan per length, so call sites that asked for a plan on every call (the
  vocoders, once per frame) no longer build one each time. go-fft runs its
  inner passes in assembly on arm64 (NEON) and amd64 (AVX2). Measured on
  one core, Apple M4 Pro / a
  2-vCPU AMD Zen 2 VM (64-bit): a 1024-point `complex128` transform
  7× / 12× faster, a `power` hop 2× / 3.4 to 4.5×, a 4096-point Welch
  spectrum 2.2× / 3.8×, IMBE / AMBE unvoiced synthesis 4× / 7× per frame,
  the polyphase channelizer bank 1.0 to 1.2× / 1.2 to 1.4×. On the same VM
  as a 32-bit build, where the library has no assembly: Welch 1.9×,
  unvoiced synthesis 5×. `gophertrunk power` is the exception there: with
  the library a hop measured 7 to 25 % slower than the radix-2 transform
  written for the #1230 phones, so on architectures other than arm64 and
  amd64 the sweep keeps that transform (now internal to
  `internal/dsp/fft`) and runs at its old speed. Not measured on a 32-bit
  ARM phone.

### Fixed
- **Stopping the daemon no longer waits up to 5 s for a connection that
  never sent a request.** Go's HTTP server counts such a connection as busy
  until it is 5 s old, so a browser's preconnect, or an HTTP client's spare
  connection, could hold the daemon's shutdown for up to 5 s. The API server
  now closes those connections when it shuts down: none of them has
  delivered a request. Found while moving to Go 1.27 (#1501), whose HTTP
  client leaves such a connection behind in the daemon's own shutdown test
  about one run in twenty.
- **Two systems that use the same talkgroup number keep a talkgroup each**
  (#1510). The talkgroup catalogue was keyed by the number alone, so the
  system whose `talkgroup_file` loaded last owned it for every system: its
  alpha tag and its `Scan`, `Lockout`, `Priority`, `Stream`, `Record` and
  `Mute` applied to the other system's calls too. With `scan_mode: list`, a
  `Scan=N` in one system's file stopped the other system's talkgroup with
  the same number from ever being followed or recorded. Each system's
  file is now its own catalogue. A system with no file of its own (the
  conventional scanner's channels, or a system whose talkgroups are listed
  only in another system's file) still sees a number's record when exactly
  one system has it.
  `GET /api/v1/talkgroups` returns a row per system with its `system`;
  `GET` and `PATCH /api/v1/talkgroups/{id}` take `?system=` and answer
  `409 Conflict` without it when more than one system has the number, so
  an edit can no longer change another system's talkgroup. Names saved
  from the consoles are stored under the row's system; names saved before
  this release apply to every system's record with the number, as they
  did. The web console and the TUI show a System column and send the
  row's system with edits, hold and avoid; live audio takes `?system=`
  (gRPC `StreamAudio`: `systems`) beside `?talkgroup=`. gRPC
  `TalkGroup` gains `system`, and `GetTalkgroupRequest` takes one.
- **A wideband SDR that drops off USB decodes again once it is reopened**
  (#1487, fix by PR #1503). After the reopen the daemon runs the same
  wideband engine again, but the engine had stopped its tuner bank's worker
  threads on the way out. The restarted engine waited on them forever on
  its first chunk of IQ: the SDR streamed, no channel received any of it,
  and the daemon could not stop that part of itself on shutdown. This hit
  DDC banks with two or more channels and polyphase banks with 16 or more,
  on hosts with at least four CPUs. A bank now starts its workers again on
  the next chunk after a stop. Tested with a stand-in SDR that drops off
  the bus; not yet seen on a real one.
- **P25 Phase 1 control channels no longer panic on 32-bit ARM** (#1504,
  fix by PR #1505). The control channel's frame counters were plain `int64`
  fields updated with `sync/atomic`, at offsets that are not 8-byte aligned
  on 32-bit platforms, so the `termux-armv7` build stopped with `panic:
  unaligned 64-bit atomic operation` as soon as a P25 Phase 1 control
  channel counted a frame. The counters are now `atomic.Int64`, which Go
  always aligns. CI now also runs the unit tests as a 32-bit build
  (`make test-32bit`), and a source check refuses the function-style 64-bit
  atomics anywhere in the program. The 32-bit run found no other crash.
- **A locked control channel that stops decoding is now declared lost and
  hunted again** (#1487). On a `role: control` SDR only TETRA ever ended
  its own lock; a P25, Motorola, EDACS, MPT 1327, NXDN, DMR Tier III or
  dPMR control channel that left the air, or moved to another of the
  site's frequencies, while the SDR kept streaming stayed "locked" with
  nothing decoded until someone pressed Retune. Now, once a locked control
  channel has gone 10 s of received signal without a frame passing its
  checks, the decoder logs a WARN and ends the lock, and the hunt runs
  again. Counted in signal processed, not on the clock, so a busy host
  never ends a good lock. Channels that are silent between transmissions
  (conventional DMR, YSF, D-STAR, TETRA DMO, LTR) are not affected.
  Tested on modulated Motorola and P25 control channels; not yet seen on
  air.

## [v1.5.0] — 2026-12-12

### Added
- **VHF/UHF SmartNet / SmartZone band plans.** The Motorola decoder knew
  only the fixed 800/900 MHz channel→frequency formulas; VHF (136–174 MHz)
  and UHF (380–512 MHz) SmartNet systems each define their own, so an
  operator can now supply it: `motorola_band_plan: custom` (aliases `obt`,
  `400`, `vhf`, `uhf`) plus a `motorola_custom_band_plan` block with
  `base_hz`, `high_hz`, `spacing_hz` and `offset`. A channel number `ch`
  resolves to `base_hz + spacing_hz × (ch − offset)`; `high_hz` bounds which
  command values read as channel numbers, since a SmartNet grant is
  "group + channel" with no opcode. Verified end to end against a modulated
  OSW stream. See `docs/reference/smartnet-smartzone.md`.
- **DMR Hytera Basic Privacy decryption** (known-key). A 40-bit static
  keystream XORed onto the FEC-decoded AMBE+2 payload — no Message Indicator,
  re-anchored per superframe. Configured like any other key with
  `algorithm: hytera-bp` under a DMR system's `encryption_keys`; without a
  matching key the call still records as ciphertext and its privacy header is
  surfaced. GopherTrunk performs no key recovery — the operator supplies a key
  they hold. **Reference-derived from DSD-FME and pinned against its keystream
  construction, but not yet verified on air** (#764/#771): a known-key Hytera
  Basic Privacy capture is needed to confirm it, and only the 40-bit key is
  claimed. The gate fails safe — on any algorithm octet other than the
  expected one, Basic Privacy does not engage and the call records as
  ciphertext. See `docs/dmr-encryption.md`.
- **A live symbol SNR for P25 CQPSK systems, and the SNR on the Scanner
  page** (#1496, requested with a patch by @mmiller7). The symbol reading
  beside a system (Dashboard, Scanner, Histogram) had an SNR for C4FM only;
  a CQPSK system showed a symbol balance and no number. The console now
  works one out from the equalized symbol points the daemon already
  streams, with a fourth-moment (M2M4) estimate that needs no decisions.
  - Measured through the production CQPSK receiver, the reading is about
    2 dB under the channel's Es/N0 from 10 to 20 dB (20 dB reads 18, 15
    reads 13, 10 reads 8), 3 dB under at 25, and levels off near 27 dB on
    a clean signal. The chip turns from clean to marginal under 18 dB and to
    poor under 10 dB, the same limits as C4FM. Those limits are a guide,
    not a decode threshold: the receiver had 0.04 % symbol errors at a
    reading of 13 dB and 5 % at 8 dB.
  - On an empty channel it says **no signal** and the chip reads poor. The
    estimate has no answer when the symbols look like noise, and the usual
    convention of returning the maximum there would show an empty channel
    as a perfect one.
  - TETRA and P25 Phase 2 keep their balance reading. Their points are
    products of two consecutive symbols, so this estimate reads 3 to 4 dB
    low on them and has no answer below about 5 dB, where it is needed
    most.
  - The Scanner page shows the SNR beside each system's symbol chip, as
    the Dashboard does. It showed the chip alone.

  The number is computed in the browser; nothing changes in the daemon, the
  API or the per-call EVM / SNR in History. Checked against the receiver on
  synthetic signals, not on a CQPSK site. On a build without the #1492
  fix an empty CQPSK channel stops the symbol stream within seconds, so
  "no signal" shows only once both are in.
- **A warning when voice calls receive no samples at all** (#1487). When
  three calls in a row on one SDR end without a single IQ sample having
  reached their voice chain, the daemon logs one WARN naming the SDR and
  what to look for (`composer: voice calls on this SDR are receiving no IQ
  samples at all ...`), repeats it every ten minutes while that goes on, and
  logs one line when samples return. It counts samples, not signal, so a
  weak or absent transmission never sets it off: an empty channel still
  delivers noise. It covers a voice path whose stream is not running for a
  reason the recovery loops did not catch, such as a wideband SDR that was
  not connected when the daemon started.
- **Wideband voice taps follow the SDR's measured clock error** (#1438). An
  SDR whose reference is a few ppm off receives every channel off frequency
  by the same ppm. Its control channel still locks, but voice has to find
  the carrier afresh at every key-up, and P25 Phase 2 voice finds one only
  to about 3.4 kHz (4.4 ppm at 770 MHz): past that, calls on an uncalibrated
  SDR record nothing while the control channel looks healthy. On a
  `role: wideband` SDR the voice taps now use what the control channel
  measures. Once a P25 control channel on the SDR shows its carrier and its
  symbol rate off by the same ppm, over at least 10 s of lock (a wrong
  frequency moves the carrier alone, and never starts this), each call bound
  to one of that SDR's `voice_taps` or `signalling_taps` has its tap moved by
  the channel's frequency times that error. Through the production chain on
  a synthetic call, with the SDR 6.5 ppm off (carrier 5.0 kHz off at
  770 MHz) and 12 ppm off (9.2 kHz): 0 of 176 voice frames before, 174 with
  the tap following. The estimate is the median of the control channel's last
  three readings, follows a drifting SDR back to zero, is held while the
  control channel is not decoding, and is dropped when two readings in a row
  have the symbol rate disagree with the carrier; each change is logged. A
  call's record still shows the SDR's whole error in `carrier_offset_hz`,
  with the tap's share in the new `sdr.carrier_tap_hz` and
  `tap.ddc.clock_correction_hz` / `clock_ppm`, and the clock warning still
  appears (it now says the taps follow), because nothing else the SDR feeds
  is corrected. On by default; `sdr.clock_correction: false` leaves every tap
  on its nominal frequency, and the key is applied on a config reload. Not
  covered: a `role: voice` SDR (its own reference), an SDR whose control
  channel is not P25 (no symbol timing), an error under about 3 ppm (the two
  readings cannot be told apart there, and the voice chains pull that much in
  alone). Measured for this on a real control-channel capture: the wideband
  P25 Phase 1 control tap decodes the same with its carrier from 8 kHz below
  to 8 kHz above the configured frequency and reads the offset to within its
  own few Hz. Synthetic-verified only; no SDR with a known clock error has
  been through it. See
  [docs/voice-diagnostics.md](docs/voice-diagnostics.md#voice-taps-that-follow-the-clock-error).
- **`talkgroup_id` on scan-list channels in `GET /api/v1/scanner`** (#1479,
  patch by @mmiller7). Each `conventional.channels[]` entry now carries the
  ID its calls are filed and streamed under: `scanner.conventional[].talkgroup_id`
  when set, otherwise `0x80000000 |` the channel's place in
  `scanner.conventional`. A client needs it for
  `/api/v1/audio/stream?talkgroup=<id>` and to match a channel to its calls,
  and could not work it out: `index` is the channel's place in the status
  list, which differs from its place in the config once the scan list is
  split across SDRs, and an explicit `talkgroup_id` was not visible at all.
  `conventional.wideband_channels[]` already had the field. Additive; nothing
  else in the status changes.
- **Listen to a signal from the Spectrum panel** (#1483). The web console's
  Spectrum panel has a Listen row: pick a mode (NFM, broadcast FM with 50 or
  75 µs de-emphasis, AM, USB, LSB), type a frequency in MHz or Shift+click it
  on the spectrum, and the daemon demodulates that frequency out of the span
  the SDR is already receiving and the browser plays it. Nothing is retuned
  and the decoders on that SDR are not disturbed; a frequency outside the
  span is refused with the span named. A green line and band mark what is
  being demodulated. The audio is `GET /api/v1/spectrum/listen`, an
  open-ended 16-bit mono WAV stream (16 kHz, 32 kHz for broadcast FM) that
  other players can open too; up to four at once. There is no squelch,
  broadcast FM is mono, and an SDR group or an idle trunking voice SDR cannot
  be listened to. The demodulators are tested on synthetic signals, and the
  panel was driven in Chromium against a daemon replaying a synthetic IQ
  recording; this has not been run on an SDR. Modes and limits:
  [`docs/spectrum.md`](docs/spectrum.md#listen).
- **`gophertrunk listen`: hear one frequency from a terminal** (#1483). The
  console half of the Spectrum panel's Listen control, in the manner of
  `rtl_fm`: `gophertrunk listen -f 96.3M -M wbfm` tunes an SDR to a
  frequency, demodulates it (narrow FM, broadcast FM, AM, USB, LSB) and plays
  it on this computer's audio output; `-out file.wav` writes a WAV instead,
  and `-out -` (or a trailing `-`) writes bare signed 16-bit samples to
  stdout for a pipe, as `rtl_fm` does (`-format wav` for a WAV stream, `-r`
  to resample to a fixed rate, `-e` to stop after a length of audio). Like
  `power` and `capture` it opens the SDR itself (a local one, `-rtltcp
  host:port`, or `-iio addr` for a Pluto / PlutoSky) and reads no config
  file, so it cannot share an SDR with a running daemon; the web control is
  for that. The tuner is put a few hundred kilohertz beside the frequency
  (518 kHz below at 2.4 MS/s; `-offset` changes it) so the tuner's own DC
  line is not in the channel. There is no squelch, no scanning and no
  undemodulated mode, and the narrow FM audio is filtered for listening, not
  for feeding a pager decoder. Run against stand-in SDRs only (a simulated
  FM transmitter behind the real `rtl_tcp` driver, to a file and through a
  pipe); not yet on a real SDR, and the speaker path only against a stand-in
  audio device. [docs/listen.md](docs/listen.md).
- **Web consoles behind a reverse proxy under a path** (#1472, patch by
  @mmiller7). The console assumed it sat at the root of its host name, so at
  `https://host/sdr-scanner/2/` the connect screen offered `https://host`, the
  live event, spectrum, IQ, symbol and mixer WebSockets opened at the host
  root (the status stayed Connecting / Offline), and every mount on one host
  shared one stored server address, so a second mount silently used the first
  one's daemon. The console now takes its mount from the address of its own
  page, keeps HTTP and WebSocket traffic under it, and stores the server
  address and token per mount. The same goes for the Config Builder, Signal
  Lab, RF Scope and Crypto Lab, the links between the consoles, the
  no-trailing-slash redirects (`/config` now answers with a relative
  `Location`), and the service worker, which no longer answers another
  console's address (with or without its trailing slash) with the main
  console's page. Nothing is configured for this and nothing changes for a
  console served at `/`. Both layouts are covered: the whole path forwarded
  to the daemon, or the static bundle with only `<path>/api/` forwarded.
  Checked in Chromium behind a prefix-stripping test proxy; not run behind
  nginx, Caddy or Apache. Examples and limits:
  [`docs/web.md`](docs/web.md#behind-a-reverse-proxy-under-a-path-optional).
- **Wideband: one control hunt per system on one SDR** (#1467, patch by
  @mmiller7). `control_hunt` gave ONE P25 system a retunable control tap, so
  a second system on the same wideband SDR needed a fixed `channels:` tap and
  was lost when its site rotated its control channel. `control_hunts:` is a
  list, one entry per system (`system`, optional `dwell_ms`), and gives each
  listed system its own tap that walks only that system's `control_channels`.
  The hunts are independent: when one site goes quiet only its tap moves on,
  and the other stays parked. Use it instead of `control_hunt` /
  `control_system` / `control_dwell_ms` (both on one device is refused); the
  single form is unchanged. A listed system has no `channels:` entry on the
  device, two listed systems may not share a control channel frequency, and
  every candidate must be inside the device's IQ window. Each hunt is one
  always-on tap, the cost of the fixed tap it replaces, and the voice taps
  stay one pool for all systems. `GET /api/v1/scanner` reports each system's
  own hunt state. The web Config Builder has an editor for the list, under
  the wideband device. Pinned on a real two-site capture: one site removed
  from the air, its hunt leaves and returns, the other tap never moves.
  Reported working on the reporter's two systems with the patch as posted;
  not yet run on air from this build.
- **A scan mode per trunking system** (#1476, patch by @mmiller7).
  `scanner.scan_mode` was one switch for the whole daemon, so a rig with a
  curated system and an uncurated one had to pick `list` (and lose the
  second) or `all` (and lose the list). `trunking.systems[].scan_mode` takes
  `all` or `list` for that system alone; a system without it uses
  `scanner.scan_mode` as before, and a config without the key behaves exactly
  as it did. A talkgroup heard for the first time gets `Scan` off on a `list`
  system and on on an `all` system. The runtime toggle (TUI `m`, the web
  console's flip, `PATCH /api/v1/scanner`, `scanner_scan_mode`) changes
  `scanner.scan_mode` only: a system with its own mode keeps it.
  `GET /api/v1/scanner` lists those systems in a new `system_scan_modes`
  field, and the TUI and web Scanner pages name them. A config reload
  (`SIGHUP`) applies a changed per-system mode without a restart while the
  list of systems is the same. The Config Builder (web and TUI) has a
  **Scan mode** control on each system. The talkgroup catalogue is still one
  table for all systems: a talkgroup ID two systems share has one `Scan`
  flag. The reporter ran their patch on two systems on air; this build has
  not been run on a radio.

### Changed
- **Windows `gophertrunk.exe` carries a version resource and an application
  manifest** (#1460). Microsoft Defender removed the v1.4.8 portable `.zip`
  on download while accepting the installer from the same release. The
  builds are unsigned, and a Go program has no version information or
  manifest unless a resource is linked in, so the binary was anonymous to
  anything that looked: Properties → Details was empty. The release and PR
  workflows now generate the resource (`scripts/windows-resource.sh`, a
  pinned `go-winres`), link it into the amd64 and arm64 binaries, and fail
  the build if either lacks it or carries another version
  (`scripts/check-windows-resource.py`). The manifest asks for no elevation
  and enables long paths; the program behaves as before. This is not a
  code signature, and whether it changes Defender's verdict is NOT known:
  the detection name was not reported, and no scanner was run. The install
  guide now says what to do when Defender removes a download (use the
  installer, or restore the file and check it against `SHA256SUMS`, and
  report the detection name), and docs/release.md what to do on the
  project's side.
- **The clock diagnostics can now tell an SDR that is off from a frequency
  that is wrong** (#1438). An SDR has one reference, and both its tuning
  and its sample rate come from it, so an SDR that is off shows the same
  ppm in the carrier and in the received symbol rate; a band plan with the
  wrong base, a channel typed off its raster or a transmitter that is
  itself off moves the carrier alone. Until now only the carrier was
  measured, and the two cases read the same.
  - *Symbol timing.* The voice record's `sdr` part gains
    `symbol_timing_ppm`, `symbol_timing_err_ppm` and
    `symbol_timing_span_s`: the received symbol rate against the nominal
    one, read from the receiver's timing loop over an unbroken stretch of
    decoded signal (3 s at least, after 1.5 s of settling), on P25 Phase 1
    C4FM and P25 Phase 2 calls. In tests a 4.4 ppm clock error read
    +4.2 ppm over 4.8 s of a call, and a carrier 3.4 kHz off on a good
    clock read -0.1.
  - *Each reading says how far to trust it.* A line through a timing loop
    always gives a number, and two things make it wrong without making it
    look wrong. The P25 Phase 1 C4FM loop wanders on a weak signal: a true
    0 ppm read up to 6 ppm off from 5 s at 17 dB C/N (0.2 ppm over 30 s;
    the Phase 2 loop stays within 0.5 ppm at every level tried). And IQ
    lost on the way shortens the stream by no whole number of symbols: one
    dropped chunk in a 9.5 s stretch read 0 ppm as -10. So
    `symbol_timing_err_ppm` is estimated from how well a straight line
    describes the stretch, and every break the daemon knows of ends the
    stretch being fitted (IQ loss counted for the stream or the driver, a
    short P25 Phase 1 LDU, a P25 Phase 2 slot grid laid down again, a
    timing re-seed, a pause in decoded frames). The clock warning uses a
    reading only when its estimate is within the tolerance it is compared
    at.
  - *How the offset was removed.* `carrier_coarse_hz` and `carrier_afc_hz`
    split `carrier_offset_hz` into what the receiver's one-shot acquisition
    took out and where its tracking loop sat on top of that (P25 Phase 1,
    P25 Phase 2, DMR). A call with nothing in the first and hundreds of
    hertz in the second was pulled in by the loop alone.
  - *DMR and TETRA calls report their carrier offset*, so both feed the
    clock warning. A TETRA call reports it only while its speech frames
    decode, since the TETRA estimate can sit a quarter of the symbol rate
    off when nothing confirms it.
  - *A control channel carrier line.* `control channel carrier: …` (INFO)
    gives each locked control channel's offset in Hz and ppm, with its
    symbol timing over the latest 30 s on P25: a few seconds into the lock,
    once more when the symbol timing has 10 s behind it, and again when the
    offset has moved by 250 Hz. It is logged for P25 and TETRA control
    channels on the single-channel decoder and for P25 channels on the
    wideband engine, and needs no setting. `GET /api/v1/scanner` fills
    `carrier_offset_hz` on a wideband P25 system's row as well.
  - *The clock warning uses both.* When the symbol rate is off by the
    carrier's ppm, the warning says so. When the carrier is off and the
    symbol rate is not, a different warning says the SDR's clock does not
    look like the cause and points at the frequencies, with no ppm remedy
    (following one would detune a good SDR). And a P25 control channel can
    now raise the warning alone, from 10 s of lock, which covers an SDR
    that hosts only a control channel and one so far off that no voice
    chain ever finds a carrier. A first warning that could not name a cause
    is followed by one more when the symbol timing settles it.

  Not measured: symbol timing on DMR, TETRA, NXDN, dPMR and the P25
  Phase 1 CQPSK demodulator (its equalizer takes up timing drift before the
  loop sees it); any carrier reading from YSF, D-STAR or TETRA DMO voice.
  A short or weak P25 Phase 1 call seldom measures its symbol timing
  tightly enough to settle a small clock error; Phase 2 calls and the
  control channel's 30 s windows do. None of this has been seen on a real
  SDR yet: it is pinned on synthetic signals resampled to a known clock
  error, with white noise for the weak-signal figures. See
  [Per-call voice diagnostics](docs/voice-diagnostics.md).

### Fixed
- **The History page no longer fails with a JSON parse error** (#1492,
  reported by @mmiller7). `GET /api/v1/calls/history` answered `200` with an
  empty body as soon as one call in the result had an infinite EVM, SNR or
  signal level, and the web console showed `JSON.parse: unexpected end of
  data`. Four things changed. A call's measured level and demod quality are
  stamped only when they are finite numbers, so a call that could not be
  measured reads as unmeasured. The call log stores no non-finite value, and
  reads one that an earlier version stored as unmeasured, so a database that
  already holds such rows works without any repair (the CSV export shows an
  empty cell there). Every JSON response is now encoded before its status
  line is sent: a value JSON cannot represent is sent as 0 and logged, and a
  body that cannot be encoded at all answers `500` with an error message.
  Before, any endpoint that met such a value answered with its success
  status and no body.
- **P25 Phase 1 CQPSK: a call no longer goes silent after the transmitter
  keys up** (found while tracing #1492). On a `p25_phase1_demod_mode: cqpsk`
  system the receiver's blind equalizer overflowed whenever the signal level
  jumped by a few tens of dB, and on an empty channel within seconds. Its
  state then stayed invalid: the receiver produced nothing usable until it
  was rebuilt, which for a voice call means until the call ended. A voice
  chain starts at the grant, so a transmitter that keyed up after it hit
  this in every case tested, and a later over of the same call after a
  pause is exposed the same way. In a test of the first case the chain
  decoded 0 of 108 voice frames before and 90 after (99 when the same call
  has no empty channel ahead of it), and such
  calls were the source of the infinite EVM values above. The equalizer now
  detects that it has diverged and starts again from pass-through, and the
  carrier loop ignores a symbol that is not a number. The first voice frames
  after a key-up can still be lost while the level control and the equalizer
  settle. A control channel came back only when its decoder was reset after
  two seconds without a decode; it now recovers by itself. The call's
  `composer: p25p1 decode quality` line gains `equalizer_reseeds`. The web
  console's symbol panels had the same fault on a CQPSK system: opened on a
  channel with nothing on it, the constellation, eye and histogram stopped
  updating within seconds and stayed that way until the panel was opened
  again, because no frame after the overflow could be sent (845 of 902 in a
  12 second test; none now). Checked on synthetic signals only, not on a
  CQPSK site. The default C4FM path was tested the same way and never had
  the fault.
- **A wideband SDR that dropped off USB could take the voice path with it
  until the daemon was restarted by hand** (#1487). After an IQ stream
  death the retry loop waits and reopens the SDR. When that reopen did not
  find the dongle yet (it had left the bus and not re-enumerated, the usual
  state one second after a drop), the loop went back into the engine anyway.
  The engine's tune on the closed handle failed with an error the loop did
  not retry, the wideband engine ended, and the daemon ran on: the control
  channel kept granting and about 1,450 calls were started and ended with no
  audio over two outages, with nothing at WARN after the first three lines.
  A failed reopen is now waited out and tried again on the same 1 / 2 / 5 /
  10 s budget, the engine is started again only on a handle that opened, a
  restarted engine that fails for any reason is retried too, and an SDR that
  stays away for the whole budget ends the daemon with a fatal so a process
  supervisor restarts it, as the control path already did.
- **A CQPSK system is no longer shown with a C4FM symbol reading when
  another system's control channel is in the same SDR's passband** (#1495,
  reported with a patch by @mmiller7). An SDR's row in
  `GET /api/v1/spectrum/devices` took its `p25_modulation` and
  `symbol_proto` from the first configured system with a control channel in
  the passband, and its `control_channel_hz` from the nearest control channel
  being decoded anywhere in the daemon. With a C4FM system at 769.60625 MHz
  listed ahead of a CQPSK one at 774.18125 MHz, the CQPSK system's 10 MS/s
  SDR was labelled C4FM, and while its own channel was not decoding it was
  also handed the other system's channel. The Dashboard then opened a C4FM
  receiver for the CQPSK system and showed an SNR for it; the constellation,
  eye, symbol-scope and mixer panels could open the wrong receiver the same
  way. Decoding and audio were never affected. Three changes:
  - The three fields are resolved together, per SDR: a channel that SDR is
    decoding, then one it is tapped on but not decoding, then one another
    SDR is decoding inside the passband, then the configured control channel
    nearest the centre (the reporter's rule). The receiver is always that
    channel's system's.
  - Every system row in `GET /api/v1/scanner` carries its own
    `symbol_proto`, from its configuration, and the per-system signal meters
    on the Dashboard and Scanner read that. An SDR's row can name only one
    receiver, so one wideband SDR carrying both systems (`control_hunts`)
    could not have been labelled right for both.
  - A wideband system's meter reads the SDR that decodes it
    (`wideband_serial`), not whichever SDR's centre is nearest its channel.

  One difference outside P25: `control_channel_hz` is now also set from a
  configured control channel of a TETRA, DMR or NXDN system that nothing is
  decoding yet (it was P25-only there), so the panels rest on that channel
  instead of the SDR's centre. Checked with tests built on the report's two
  systems and SDR tunings; not run on that rig.
- **A control SDR that dropped off USB while its system was locked came back
  and decoded nothing** (#1487). The reopened SDR is tuned to nothing and
  the rebuilt control decoder has no protocol pipeline; both come from a
  hunt round. The hunt, parked on the lock, waited for a "control channel
  lost" event that only the decoder's pipeline publishes, and that pipeline
  no longer existed. The log ended at `cchunt: control tuner swapped
  (reacquired)`, the SDR streamed, the heartbeat looked healthy, and nothing
  was decoded for 17 hours. The swap now ends the lock (and publishes
  `cc.lost` with the lock's own payload, so metrics and alerts see it),
  hunts that system first on the reopened SDR, and clears the back-off of a
  system whose last round failed on the handle that died. The decoder is
  rebuilt before the hunt is handed the new tuner, so it cannot miss the
  round. If a system was locked and no control channel locks within two
  minutes of the reopen, the daemon exits with a fatal, like an exhausted
  retry budget. Both defects were reproduced with a stand-in SDR that drops
  and re-enumerates; neither fix has run on a dongle that actually drops.
- **An FM scan-list channel could be passed over with its carrier up, on a
  machine slower than real time.** The channel's noise squelch needs about
  25 ms of signal for its first reading, and the scan window waited for it
  by the clock: one 60 ms extension. A scanner that processed its IQ slower
  than real time (a loaded Raspberry Pi) reached the end of that with the
  reading still to come, and moved on. The window now waits for the reading
  for as long as samples keep arriving, until the squelch has had 60 ms of
  signal; a stream that stops still ends it. Found as a test that failed on
  a loaded CI runner, not in a field report.
- **Go toolchain moved to 1.26.12, `golang.org/x/net` to v0.64.0**, for five
  advisories published on 8 December that the `vulncheck` CI job began
  failing every pull request on: GO-2026-7037 and GO-2026-7051 (a request
  could make `net/http` spend memory or CPU parsing a media type or an
  internationalised host name), GO-2026-7039 (`mime/multipart` kept large
  `Content-Disposition` headers in memory), GO-2026-7049 (an HTTPS proxy's
  HTTP/2 connection reused for another host) and GO-2026-7052 (CPU spent on
  trailers; this one needs the `x/net` half too, which brings `x/sys` v0.50.0
  and `x/text` v0.44.0). An older `go` downloads 1.26.12 automatically; CI's
  `setup-go` pins the same version.
- **Pluto / PlutoSky (`sdr.iio`, `-iio`): a stopped stream now hands its
  buffer back to the board, and an `OPEN` the board does not answer says
  why** (#1230). The driver ended every stream by dropping the connection
  in the middle of a transfer and never sent the board `CLOSE`. The board's
  iiod sends samples with a lock held that every `OPEN` needs, and waits
  for the client with no timeout, so a board that missed that one reset
  packet answered no `OPEN` until its TCP gave up on the dead connection.
  That is one way to get what a reporter saw after changing the link speed:
  `power -iio` failed with `open RX buffer: … i/o timeout` while the board
  answered ping, until a reboot. A stream now reads the transfer in flight
  to its end, sends `CLOSE`, waits for the answer and then closes, and
  closing the device waits for it, so `power`, `capture` and the daemon
  leave the board with no client. The stop waits for as long as the board
  is still sending, so a slow link is not cut off in the middle of a
  buffer; it gives up when nothing arrives for 300 ms, or after 2 s. The consumer's stream still
  ends at once. An `OPEN` that times out now explains what holds the board
  and that a retry after a short wait, or a power cycle of the board,
  clears it. The cause is read from iiod's source (`iiod/ops.c`, the same file in
  libiio v0.25 and v0.26, the two versions the board has reported) and not
  reproduced on a board.
- **TETRA voice recorded nothing on a dedicated voice SDR or a wideband
  voice tap** (#1438). The TETRA receiver had the defect fixed for P25
  Phase 2 in the next entry: it was built for a whole number of samples per
  symbol (8 at 144 kHz), and only the control-channel paths hand it
  144 kHz. The voice chain of a dedicated voice SDR divides the SDR rate by
  a whole number, so it got 144 kHz only at rates 144 kHz divides (1.152,
  1.44, 2.88 MS/s): 2.4 and 3 MS/s both give 150 kHz, 2.048 MS/s 146286 Hz.
  A wideband voice tap streams 48 kHz. On any of those the call was granted
  and followed, and every burst failed its CRC. Calls on the control
  channel's own carrier were not affected. The receiver now resamples such
  a stream to a whole number of samples per symbol itself, wherever one is
  built (the voice chains, the control channels, the web symbol panels); a
  stream already at 144 kHz is processed exactly as before. The
  `composer: tetra voice follow started` line gains `demod_rate_hz`.
  Measured: a synthetic call of real TCH/S bursts through the voice chain
  recorded 0 of 80 speech frames before and 76 now, on a 2.4 MS/s voice SDR
  and on a 48 kHz tap; a real control-channel capture heard at 150 kHz,
  146286 Hz and 48 kHz decoded no sync burst before and 35 or 36 now, as
  at 144 kHz. The DMR, NXDN, dPMR, YSF and D-STAR voice chains were
  measured at the same rates and are not affected. Not yet run on an SDR,
  and no real TETRA voice recording has been through it.
- **The Phase 2 capture replay misread a cs16 capture named `.cfile`**
  (#1438, found by @atmatthewat). `gophertrunk capture -format cs16` with
  the default output name writes 16-bit samples to `capture.cfile`, and
  the replay harness chose the format by the name, so it read such a file
  as 32-bit float and reported NaN levels and a wrong verdict. It now
  reads the format from the file's contents and prints which it read;
  `GT_P25P2_FORMAT=cs16|f32` overrides it. The replay also prints the
  capture's symbol timing in ppm beside its carrier offset, the two
  readings that tell an SDR clock error from a wrong frequency, so a
  capture can show both offline.
- **A P25 control channel on the CQPSK demodulator logged a 0 Hz carrier
  offset** (#1438). The `control channel locked` line read the C4FM AFC,
  which does nothing in `p25_demod_mode: cqpsk`; it now adds the CQPSK
  carrier loop's reading, on the single-channel and the wideband decoders.
- **P25 Phase 2 voice recorded little or nothing on a dedicated voice SDR at
  most sample rates** (#1438). The Phase 2 receiver was built for a whole
  number of samples per symbol (8 at 48 kHz), and the voice chain of a
  dedicated voice SDR divides the SDR rate by a whole number, so it got
  48 kHz only at rates 48 kHz divides (2.4, 1.92, 2.88, 6 MS/s). At 3 MS/s
  it got 48387 Hz and at 2.048 MS/s 48762 Hz: no burst was framed and a call
  recorded nothing. At 2.5 and 10 MS/s (48077 Hz) most of each call was
  lost. The control channel has its own down-converter and stayed locked, so
  the site looked healthy. A wideband voice tap whose resampling ratio is
  approximate (a 6.25 MS/s polyphase tap is 594 ppm off 48 kHz) lost part of
  every call the same way. The receiver now resamples such a stream to a
  whole number of samples per symbol itself, which covers every place one is
  built: the voice chain, the Phase 2 control channel, the signalling
  follower and the web symbol panels. A stream already at 48 kHz is
  processed exactly as before. The `composer: p25p2 call census` line gains
  `channel_rate_hz`, and `demod_rate_hz` when the stream was resampled.
  Measured on a real Phase 2 carrier resampled to each rate, bursts framed
  of 33: 3 MS/s and 2.048 MS/s 0 before and 33 now, 2.5 / 10 MS/s 9 and 33,
  the 6.25 MS/s tap 26 and 33. A synthetic call modulated at 3 MS/s through
  the voice chain recorded 0 of 110 voice frames before and 108 now. Not
  yet run on an SDR.
- **Config TUI: opening an SDR device crashed the editor.** `sdr.devices[]`
  has a signed field the editor treated as a carrier frequency
  (`dc_avoid_offset_hz`), and drawing it panicked, so no device could be
  opened at all. The same fault crashed `recordings.enhance` (its four audio
  corner frequencies) and a LoRa sub-channel (`offset_hz`). Those six fields
  are now plain numbers in Hz, which is also what they are: an offset can be
  negative, and 300 Hz is not a carrier. Found while adding `control_hunts`
  (#1467). A new test draws and commits every row of every config struct.
- **One encrypted P25 transmission is no longer followed again on every
  repeat of its grant** (#1475 follow-up). A P25 control channel repeats a
  call's grant for as long as the call is up, mostly in the update form,
  which carries no service options and so looks clear. The engine kept no
  record of a call the `encrypted_calls` policy had turned away, so each
  repeat started the transmission again: under `ignore` one transmission
  became a string of calls about 0.4 s long in History (in an engine test, a
  10 s transmission with a grant each second was 10 calls; it is now 2), and
  under `metadata` each repeat started another follow window, which held the
  voice SDR for 11.2 s of a 12 s transmission (now 3.75 s). The engine
  now remembers a transmission it found encrypted, by system, talkgroup,
  timeslot and frequency, for `encrypted_calls.recheck_ms` (new, default
  4000 ms, `-1` = off) and does not follow a matching grant. A grant that
  names another radio, says the call is clear in a form that carries service
  options, is an emergency, or is on another channel is followed at once,
  and when the time is up the next grant is followed again whatever it says,
  so a clear reply that nothing announced is heard at most `recheck_ms`
  late. OP25 skips an encrypted talkgroup for 4 s in the same way. On a
  system with `encryption_keys`, a call ended before the voice channel named
  its key is not remembered. P25 only; other protocols are followed as
  before. Tested in the engine only: not yet run on a radio, and how each
  system announces a new talker inside a conversation decides how often the
  backstop is what picks up a clear reply. See
  [`docs/reference/encrypted-call-handling.md`](docs/reference/encrypted-call-handling.md).
- **A call whose encryption only showed on the voice channel was logged as
  clear** (#1475, report and patch by @mmiller7). On some P25 systems the
  grant does not say a call is encrypted; the voice channel's encryption
  sync does. The engine took the algorithm and key id from that sync but
  never marked the call encrypted. With `encrypted_calls: {mode: ignore}`
  it then ended the call as encrypted, and the History row read
  `end_reason: encrypted` beside `encrypted: false`, so encrypted traffic
  could not be filtered or counted. The reporter counted 28,846 such rows
  in 24 hours on one system. The call is now marked encrypted when the sync
  names a cipher, in every mode: the Active calls list shows it while the
  call runs, and `call.end`, the call log and History carry it. That covers
  `metadata` mode's timed release, a followed call that ends normally, and
  scan-list calls. A clear sync (P25 Phase 2 sends one for clear calls)
  marks nothing. A call ended as encrypted is also marked encrypted when a
  grant moved it to another channel first, which used to drop the mark.
- **A call that changed channel lost what its voice channel had shown about
  its encryption** (#1475 follow-up). When a followed call was granted
  another channel, the engine replaced everything it knew about the call
  with that grant, which usually does not say whether the call is
  encrypted. History then listed an encrypted call as clear. The key id
  went too, so on a system with `encryption_keys` the engine no longer saw
  that the operator holds the key, and `encrypted_calls` mode `ignore` or
  `metadata` could end a call it is meant to keep. The call now keeps its
  encrypted mark, algorithm and key id across the move, unless the new
  grant names its own.
- **`recordings.skip_encrypted` left a vocoder open** when a call's
  encryption showed before any audio was written, as it does at key-up on
  a P25 Phase 2 channel (#1475, found by @mmiller7). The built-in decoders
  hold nothing, so this only mattered on a build with the DVSI hardware
  vocoder, where the dongle's transport stayed open.
- **History rows that ended as encrypted but were stored as clear are
  repaired** (#1475 follow-up). A row with `end_reason: encrypted` beside
  `encrypted: false` is marked encrypted the first time this version opens
  the database, and the daemon logs how many rows it changed. Only the
  encrypted-call policy writes that end reason, so every such row was an
  encrypted call. The repair runs once per database. If the database is
  locked, it is skipped with a warning and tried again at the next start.

## [v1.4.9] — 2026-12-06

### Added
- **History: Previous / Next and auto-play next in the call window** (#1446,
  patch by @mmiller7). Following an incident used to mean closing the call,
  finding the next row and opening it. The call window now has **Previous**
  and **Next**, which step through the calls of the current filter (the
  table's search box included) in time order whatever the table's sort, with
  the position shown as `n / total`. With **Auto-play next** ticked, Previous
  and Next start the recording, and a recording that ends hands over to the
  next call in time that has one. A plain row click still never starts audio.
  The setting is remembered per browser. If the browser refuses to start a
  recording on its own, the player says so instead of sitting silent.
- **Per-call voice diagnostics** (#1438, requested by @mmiller7).
  `log.voice_diagnostics: true` writes one record per voice call at its end:
  the grant (frequency, channel id and number, timeslot, NAC, descramble
  seed), the IQ the voice chain received (chunks, samples, dropped chunks,
  RMS and peak dBFS, first and last chunk, the longest gap, and for a
  wideband voice tap the SDR, centre, DDC offset and rates), the chain's own
  decode counters, and what ended the call (`voice_hangtime`,
  `no_voice_window`, `foreign_talkgroup` or `engine`). It is one INFO line,
  `composer: voice call diagnostics`, and the last 256 records are served at
  `GET /api/v1/diag/voice` and `GET /api/v1/diag/voice/{call_id}`. Off by
  default (no record is built and nothing extra is logged), and it applies
  on reload from the next call. Two smaller changes are always on: the
  P25 Phase 2 call census now prints the voice bursts per logical channel
  (`voice_bursts_by_lch`) beside the grant's timeslot, so voice on the other
  slot is visible on its own, plus `last_burst_ms`; and a call ended by the
  no-voice startup window logs that window and the elapsed time (the engine
  logged it as a plain `timeout`). New page:
  [Per-call voice diagnostics](docs/voice-diagnostics.md).
- **Voice calls and P25 control channels report the carrier offset they
  measure** (#1438). The `log.voice_diagnostics` record has a new `sdr`
  part: the physical SDR the call's IQ came from (the parent of a wideband
  tap), its configured `sdr.ppm`, and the offset of the received carrier
  from the grant frequency in Hz and in ppm, from the P25 Phase 1 and
  Phase 2, NXDN and dPMR voice chains. The no-voice-window line carries the
  same fields (`carrier_offset="not measured"` when the chain never found a
  carrier), the P25 Phase 2 call census prints the carrier measurement
  (`carrier_seed`, `carrier_seed_hz`, `carrier_seed_ms`,
  `carrier_offset_hz`), and the P25 `control channel locked` line prints
  `carrier_offset_hz` / `carrier_offset_ppm`. The wideband engine's P25
  control channels now fill `control_channel_carrier_offset_hz` on
  `/api/v1/sites`, which only the single-channel decoder did before.
- **The daemon warns when an SDR's clock is off** (#1438). An SDR whose
  reference is a few ppm out receives every carrier off frequency by the
  same ppm; on the reporter's uncalibrated Airspy Minis (+4.4 ppm, +3.4 kHz
  at 770 MHz) the control channel locked, P25 Phase 2 voice decoded nothing,
  and it took raw IQ and an FFT to find out why. Now, when at least three of
  an SDR's last five voice calls measured a carrier offset, the readings
  agree within 1 ppm, and their median is 1 kHz or more, one WARN names the
  SDR, the error in ppm and Hz, the frequencies it was seen on, and a remedy
  that works on its driver (`sdr.ppm` for RTL-SDR, rtl_tcp and SoapyRemote;
  `airspy_calibrate` for an Airspy; and so on for the drivers that ignore
  `sdr.ppm`). It needs no setting, is given once per SDR until the error
  changes, and is fed by the P25 Phase 1 and Phase 2, NXDN and dPMR voice
  chains. Scan-list calls count only across two frequencies, since one
  channel may be one handheld that is itself off. A P25 Phase 2 call's
  `carrier_offset_hz` is now the last reading made on the carrier: the chain
  kept updating it through the hangtime after the transmitter unkeyed, when
  the carrier loop runs on noise (up to 430 Hz of drift in 4 s on the test
  capture). Also new: a skip-guarded
  harness that replays a narrow IQ recording of a P25 Phase 2 voice channel
  through the voice chain's receiver and reports the carrier it measured,
  the sync words and the bursts
  ([Replaying a voice-channel capture](docs/voice-diagnostics.md#replaying-a-voice-channel-capture)).
  Not yet seen on a real SDR: the warning is pinned on synthetic calls
  3.4 kHz off.
- **A Pluto / PlutoSky that cannot deliver its sample rate now says so**
  (#1230). iiod returns one whole buffer per request while the board keeps
  filling its own, so a link that carries less than the rate (32 bits a
  sample: 4.8 MS/s needs about 154 Mbit/s) loses the rest on the board as
  holes between buffers, and nothing on the host counted it. The iio stream
  now measures what arrives and logs one WARN when it stays under 90 % of
  the rate, naming the delivered rate, the link throughput and the rate that
  fits. `power`'s note for a sweep the SDR under-delivered now gives the
  delivered rate, the Mbit/s for a network SDR (`-iio`, `-rtltcp`) instead
  of blaming "a USB link or driver", says the levels are unaffected, and
  names the `-rate` that fits with the same bins. The reporter's PlutoSky
  delivered about 2.3 MS/s of 4.8 in every run.
- **`power -dc-check`: a second measurement that tells a signal on a hop's
  centre from the tuner's own DC line** (#1230). One tuning cannot tell
  them apart: a leftover of the tuner's line and a narrowband signal exactly
  on a hop's centre look the same in the three centre bins, and an
  unmodulated carrier exactly there is removed with the line. With
  `-dc-check`, every hop that has something at its centre is measured again
  with the tuner a quarter of a hop higher, where a signal on the air is
  still at its frequency and the tuner's line is not. `power` prints which
  hop centres hold something on the air (and how far it stands out) and
  which held only the tuner's line, `-dc-report` adds the result to each
  hop's line, and the CSV's three centre bins for those hops are the second
  measurement's, levelled to the first: a signal stays in at its own level
  and a leftover line is gone. It takes a fifth of each hop's integration
  time, needs hops of 64 bins or more, and keeps the gain held for the hop
  on a Pluto / PlutoSky at `-gain auto`. The note about a line left at a
  hop's centre now offers it beside `-fill-dc`. Checked on synthetic scenes
  and on a recording in the repository whose centre holds a real narrowband
  channel; not yet run on a PlutoSky.
- **The daemon says when an SDR is open but nothing will decode with it**
  (#1329). A role: voice SDR is used only by trunking.systems (call grants)
  and scanner.conventional (the scan list); with neither configured it was
  opened and then sat idle with nothing in the log, so a config that could
  never hear anything looked the same as a quiet band. Each such SDR now
  gets a start-up WARN naming the sections that would use it, and a config
  that decodes nothing at all gets one summary WARN. A single-channel
  decoder (aprs, pocsag, …) whose `serial:` names an SDR that is not open
  now lists the SDRs that are (`open_sdrs`), and a scan list skipped for
  want of a recorder now says so. New beginner page,
  [How a config fits together](docs/config-structure.md): where SDRs are
  declared, which section uses which SDR, and three complete examples (a
  PlutoSky scan list, a PlutoSky APRS decoder, one RTL-SDR on a trunked
  system).
- **Airspy per-stage gain, and a warning for a fixed gain that starves the
  tuner** (#1431, from @mmiller7's patch). `sdr.devices[].gain_elements`
  sets the R820T stages by name after `gain`, like SoapyAirspy: `LNA`,
  `MIX`, `VGA`, each 0–15 (Airspy R2 / Mini / HydraSDR; other SDRs ignore
  it with a warning). `gain: auto` plus `VGA: 5` keeps LNA / mixer AGC with
  that VGA. A fixed gain outside the documented `1200`–`1350` (e.g. `500`,
  which is LNA 15 / MIX 1 / VGA 0 and never locks) is still applied but now
  logs a startup WARN with the stage split. config.example.yaml no longer
  gives `0–500` as the Airspy gain range.
- **`data_calls` policy: data grants no longer have to take a voice SDR**
  (#1429, from @mmiller7's patch). A data grant (today: P25 Phase 1 SNDCP
  data channel grants) carries no audio, but it bound a voice SDR or
  wideband tap for the whole call like a voice grant; on the reporter's
  system data calls outnumbered clear voice calls about 3 to 1. Per system,
  `data_calls.mode` is `follow` (the default, unchanged), `metadata` (never
  take a voice SDR; log each data grant once at INFO) or `ignore` (never
  take one; DEBUG only). The grant stays on the events stream and grant
  webhook either way, and emergency grants are always followed.

### Fixed
- **P25 Phase 2 voice decodes on an SDR whose clock is a few ppm off**
  (#1438). On an uncalibrated Airspy Mini (+4.4 ppm, +3.4 kHz at 770 MHz)
  the control channel locked but no Phase 2 call decoded, while every call
  decoded once the dongle was calibrated. The voice chain starts at the
  grant, before the radio keys up, and its receiver measured the carrier
  once, on the first 85 ms of IQ: that was noise, so it settled on 0 Hz for
  the rest of the call, and the fine carrier loop only pulls in ±750 Hz. It
  now keeps measuring until a window holds a carrier (for up to 3 s), and
  the symbol-timing acquisition likewise ignores windows with no signal in
  them. Measured on the real MMR Phase 2 carrier with the key-up 200 ms
  after the grant and the carrier 3.4 kHz off either way: at most 1 of its
  17 sync words before, 16 now. At 4 kHz off it still loses the carrier,
  so a tuner that far off needs `sdr.ppm` (on drivers that apply it) or a
  calibration.
- **The P25 Phase 2 carrier offset read 375 Hz high** (#1438). The
  receiver's carrier loop locks the constellation onto GT's π/8-rotated
  grid, which the decoder then takes back out, and the reported offset
  included that rotation (symbol rate / 16). On the real MMR carrier, at
  +43.9 Hz by its 4th- and 8th-power lines, it read +419 Hz; it now reads
  +44.2 Hz. This is the Phase 2 control channel's offset in the
  control-carrier-offset WARN and the scanner status, the symbol scope's
  carrier readout on a Phase 2 carrier, and the new voice diagnostics.
  Decoding was not affected.

- **Trunked analog recordings no longer end with seconds of static**
  (#1408). On a Motorola Type II / SmartNet system (and LTR, MPT 1327,
  analog EDACS) nothing on the control channel says when the transmitter
  unkeys, and the voice chain had no squelch of its own, so every recording
  closed with the open channel at full scale, louder than the speech before
  it, until the control channel gave the call up (about 3 s later on the
  reporter's system). The chain now watches its channel for a carrier, the
  way the scan list's noise squelch does, and records and streams only what
  a carrier covers; the call ends `voice_hangtime_ms` after the carrier
  drops. Replayed over the reporter's ten captured call endings: 4.8-5.1 s
  recorded, 0.8-1.0 s of it at over half scale, before; 2.2-3.0 s and none
  after. A voice SDR tuned onto its channel also has the tuner's DC line in
  it, which read as a weak carrier; the squelch removes it first. On by
  default with no setting; `recordings.fm_trunk_squelch: false` records the
  open channel as before. A grant that never has a carrier now records
  nothing and logs one line saying so. Checked on captures, not yet on air.
- **`voice_iq_debug` with `format: flac` wrote empty files from a physical
  voice SDR** (#1408). FLAC cannot carry a sample rate above 1 048 575 Hz,
  so at 2.4 MS/s the container failed to open and each call left a 0-byte
  `.flac` and a sidecar marked truncated. Such a tap is now captured as
  cs16 (the sidecar records `requested_format: flac`) with one WARN;
  wideband-derived 48 kHz taps still get FLAC.

## [v1.4.8] — 2026-12-03

### Added
- **A quiet scan list says what it is doing** (#1329). The conventional
  scanner logged nothing while no channel opened, so a run that heard
  nothing looked the same as a scanner that never started, and a scan
  list with every channel locked out idled with no word. It now logs
  `conv: scanning` at start-up (SDR, channel count, locked-out channels),
  one `conv: first scan pass` line once every unlocked channel has been
  scanned (the quietest and loudest channel's level against
  `squelch_dbfs`, and how many sat above it: with nothing transmitting,
  that is the noise floor at the current gain), and a WARN when every
  channel is locked out.

### Fixed
- **`sdr list` labels an Airspy Mini as a Mini, not an R2** (#1428). Both
  boards report the same USB IDs and the Product string `AIRSPY`, so every
  Airspy was labelled `R820T (Airspy R2)`. The board now comes from its
  sample-rate table (6 / 3 MS/s on a Mini, 10 / 2.5 MS/s on an R2) or its
  firmware banner (`AirSpy MINI …` / `AirSpy NOS …`, what `airspy_info`
  prints). Enumeration reads the banner once per board, and never from a
  board this process already has open; if it can't be read (another
  program holds the board, permissions), the label stays as before.
  Device order and serials are unchanged.
- **`power -iio` with `-gain auto` no longer leaves the tuner's DC line in
  busy hops** (#1230). On a PlutoSky the AD9361's AGC kept stepping its gain
  in hops with two strong stations, and each step moved the board's DC
  offset, so its spike stayed in the CSV. The reporter's sweep at a fixed
  `-gain 400` came out clean in every hop, which confirmed the cause. With
  `-gain auto` on a Pluto / PlutoSky, `power` now lets the AGC set each hop's
  gain after the retune and holds that gain while the hop is measured. It
  says so at start-up, and `-dc-report` names each hop's held gain.

### Fixed
- **The Config Builder's CSV / PDF import works on a daemon started without
  a config file** (#1403). Uploading a RadioReference CSV or PDF answered
  `config: import parser not wired`, because the daemon wired its importer
  only when `-config` named a file. Parsing an upload writes nothing, and a
  daemon on built-in defaults is where the builder makes a first config, so
  the importer is now always wired. Committing an import still needs a file:
  without one it now says so, and once the builder has loaded a config the
  commit merges into it.

## [v1.4.7] — 2026-12-02

### Added
- **wM-Bus: decrypt your own meters** (#1256): `gophertrunk wmbus -key
  ID:KEY` (repeatable) or `-keys FILE` decrypts the telegrams of meters whose
  AES-128 key you have, and prints their readings like an unencrypted meter's.
  Covers OMS security mode 5 (AES-CBC with IV), mode 7 (AES-CBC under an
  AES-CMAC-derived key and the authentication layer's message counter), the
  encrypted extended link layer (AES-CTR) and Qundis's encrypted walk-by block.
  A wrong key is detected by each scheme's own check and reported, never
  printed as readings; `-json` gains `decrypted` / `decrypt_error`. Tested on
  real encrypted telegrams from wmbusmeters' test set with their published keys.
  An extended link layer with a security value other than 1 (AES-CTR) is
  reported as not supported rather than as a wrong key, and a key file entry
  may carry a trailing `# comment`.
- **wM-Bus: Qundis walk-by data sets** (#1256): Qundis heat cost allocators and
  water/heat meters that send their readings in the manufacturer-specific
  0D FF 5F record (101 of the 126 QDS telegrams on the reporter's 23 Nov walk)
  now print the current reading, the readings at the last and the month-end set
  day, and their dates. Checked against wmbusmeters' qcaloric values and against
  a meter on the walk that sent both this block and a standard telegram: the
  readings agree.
- **wM-Bus mode S1** (#1256): `gophertrunk wmbus -s1` also decodes S mode
  meters (868.3 MHz, 32.768 kchip/s Manchester). Live it tunes to 868.625 MHz,
  so one stream carries T1, C1 and S1. Synthetic-verified only; no S1 capture
  has been decoded yet.

### Fixed
- **TETRA same-carrier calls no longer lose most of their bursts as soon as
  a second timeslot keys up** (#1001). The shared voice demux routes each
  burst by its AACH usage marker. A burst whose marker did not decode went to
  the call through the TCH/S CRC gate when only one call was up. With two or
  more busy slots it was dropped, so each call kept only its marker-decoded
  bursts, and the audio garbled under load. A field log showed
  `undecoded_drops=24784` against `tch_frames=7052`. Each call now learns its
  position in the TDMA frame from its own marker-routed bursts (training
  sequence index modulo 1020 dibits, from the receiver's continuous dibit
  count, not the SB slot index). A marker-less or stray-marker burst then goes
  to the one call whose slot it rode. A burst on a slot GT is not following
  still reaches nobody. The shared demux's ended line gains `phase_routed`.
  Synthetic-verified only; a live run on a busy carrier is the check.
- **An `sdr.devices` list that holds only the plan of a network SDR no
  longer opens every local SDR** (#1404, regression in v1.4.6). The pool's
  "only the devices I listed" mode counted local USB hints only, so a config
  naming just a LimeSDR plan also opened an attached Airspy as a control SDR
  and tried to set every RTL-SDR to `sdr.sample_rate` (`set sample rate
  failed`). Any `sdr.devices` entry, plan or local, now keeps unlisted local
  SDRs closed, as v1.4.5 did. Network SDRs named in their own section still
  open whether or not they have a plan.

- **Live audio on an Android phone keeps playing when the phone locks**
  (#1417). The web console's live player now uses an `<audio>` element on
  Android, which the OS keeps running as a media session; the Web Audio
  player was suspended when the screen went off and did not come back. The
  element asks for the new `?keepalive=1` on `/api/v1/audio/stream`, which
  fills the gaps between calls with an inaudible sub-bass waveform so the
  media notification stays up before the first call and between calls.
  Desktop, iOS and daemons with a token keep the Web Audio player; the
  stream is unchanged for clients that do not ask for the keepalive.

- **A system's whole RadioReference download set imports as one system**
  (#1403). RadioReference's download page offers a sites CSV, a talkgroups
  CSV, a printable PDF and the same PDF sorted by talkgroup; selected
  together they imported as three systems, two of them with the same name,
  and the commit refused. Files of one upload that name the same System ID,
  or a bare CSV export that shares most of a system's control channels (or
  talkgroups), are now merged under the PDF's name and System ID. A CSV that
  is neither a RadioReference export nor a GopherTrunk bundle (such as the
  DSD-formatted downloads) is refused with a message that says so.

- **A TETRA cell whose lock keeps dropping now says so** (#1321). A weak
  cell whose sync bursts decode only now and then locks, falls silent past
  the 5 s stale timeout, loses the lock and locks again: the reporter's
  weakest cell did it nine times in ten minutes with nothing in the log but
  lock / lost INFO pairs, because the `iq power very low` WARN stays quiet
  for a channel that decodes at all. Three losses within ten minutes now
  raise one `tetra cc lock keeps dropping` WARN (repeated at most every
  30 minutes) with the loss count, and say whether any of the cell's
  SYSINFO broadcasts has decoded: when none has, its location area is
  unknown and its calls cannot be followed.

- **Live audio: the lock-screen controls work, and a stopped stream can be
  restarted** (#1417). On Android the notification's Pause / Play / Stop
  now stop, restart and turn off the stream; before, Pause only paused the
  `<audio>` element behind the console's back. A pause from the OS (a phone
  call, another app taking audio focus) now shows **Tap to enable audio**
  instead of a player that looks like it is playing. And **Audio failed —
  tap to retry** retries: on desktop and Android alike, the tap used to do
  nothing because the failed player was kept and reconnecting it to the
  same stream was a no-op.

## [v1.4.6] — 2026-11-29

### Fixed
- **A Motorola Type II analog call now ends when the control channel says
  it has** (#1408). On a busy SmartNet / SmartZone system a call stayed
  open, and held its voice SDR, for minutes: the analog voice chain keeps
  the call alive on any audio that passes squelch, and the system hands a
  finished call's channel straight to the next talkgroup, so audio never
  stopped. Every other grant meanwhile logged `no voice device available
  for grant`, and a later grant for the same talkgroup was taken as the old
  call moving channel. Now a Motorola call ends when its voice channel is
  granted to another talkgroup (`voice channel granted to another
  talkgroup; ending the call it carried`), and 3 s after the control
  channel last repeated its grant (`call's grant is no longer repeated on
  the control channel`), trunk-recorder's rule for SmartNet. A grant that
  arrives after that starts a new call. P25 and the other protocols are
  unchanged. Not yet confirmed on air.

## [v1.4.5] — 2026-11-27

### Changed
- **A system's RadioReference talkgroup CSV and sites CSV now import as
  one system** (#1403). Selected together they used to become two
  systems, one with talkgroups and no control channels and one the other
  way round, and the web console's Import page refused the pair because
  the talkgroup half had no control channel. `trs_tg_<id>.csv` and
  `trs_sites_<id>.csv` with the same id are joined; so are a lone
  talkgroup CSV and a lone sites CSV whose names do not name two different
  systems. This applies to `import-pdf -csv … -csv …`, the web console's
  Import page and the Config Builder's import dialog. A CSV imported on
  its own is unchanged.

### Fixed
- **Importing a system with a RadioReference login now brings in its
  control channels and talkgroups** (#1403). The import created a blank
  system and reported nothing: it looked for `<siteList>`, `<siteFreq>` and
  `<tgList>` in the service's replies, elements RadioReference's WSDL does
  not define, and dropped the errors of the two calls that fetch sites and
  talkgroups. It now reads the replies as the WSDL describes them, sends
  `getTrsTalkgroups` its full parameter list, and fails with the service's
  own message when a call is refused.
  - The system type is a number in the service's replies. It was matched
    as text, so every system imported as `p25`; it is now looked up, and
    search results show the type's name.
  - A system that imports with no sites or no talkgroups, or whose type
    could not be read, says so. One with neither is an error.
  - `GOPHERTRUNK_RR_DUMP=<dir>` saves every reply the service sends, for a
    bug report. The files hold no password and no application key.
  - Checked against RadioReference's published WSDL only: no account was
    available to run it against the live service.
- **The live audio stream no longer presents itself as a 2 GiB file**
  (#1405). `GET /api/v1/audio/stream` answered an open-ended
  `Range: bytes=0-`, which VLC, mpv, ffmpeg and a browser's `<audio>` all
  send, with `206` and `Content-Range: bytes 0-2147483690/2147483691`.
  Players then showed a seekable file 37 hours long, and ffmpeg
  reconnected with a second range request, discarding the first four
  seconds of audio it had read. An open-ended range is now ignored: the
  reply is the `200` chunked stream a request without a Range header
  gets, so a player sees a live stream. The bounded header probe
  (`bytes=0-1`) still gets `206`. Checked with VLC 3.0.20, mpv 0.37,
  ffmpeg 6.1.1 and Chromium's `<audio>`; all four played before and
  after. One cost: a page using Chromium's `<audio autoplay>` starts
  about four seconds later than before (18 s against 14 s on a steady
  tone); with a `play()` call the start is unchanged. Not run in Safari
  or Firefox.

## [v1.4.4] — 2026-11-24

### Added
- **dPMR Mode 3 trunking** (#1374): a `protocol: dpmr` system now decodes
  a real Mode 3 beacon channel and follows its calls. It locks on the beacon's
  System Identity Code (from the Aloha or SYScast1) and turns each Goto Channel
  for a voice call into a grant: the called party or talkgroup, the calling
  party from the SYScasts that follow it, the emergency flag, and the traffic
  channel's frequency, which the message carries itself, so no band plan is
  needed (the standard's "custom" band excepted). The beacon format is decoded
  per ETSI TS 102 658, with the message field's coding checked against dsdcc's
  own routines. Not yet run on a real dPMR beacon.
- **dPMR channels in the scan list** (#1374): `mode: dpmr` on a
  `scanner.conventional` entry, or on a wideband dongle's `conventional:` list,
  decodes 6.25 kHz dPMR, such as the licence-free dPMR446 handhelds on
  446.1–446.2 MHz, through the dPMR voice chain. Until now nothing on the air
  could start a dPMR call: the voice chain ran only on a grant from the dPMR
  Mode 3 control channel, which could not decode a real beacon until the entry
  above. The channel opens only once
  the dPMR framer locks onto a transmission: a sync word followed by a valid
  control channel. Analog FM, NXDN48 (the same modulation, different frames)
  and noise are skipped. It closes on the radio's end frame, so the hangtime
  starts when the transmitter releases. The scanner may stay on a `dpmr` channel
  whose carrier is up for up to a second while it checks. Experimental: checked
  against the standard and two decoders, not yet on a real dPMR radio.
- **More in the Phase 2 end-of-call log line** (`composer: p25p2 call
  census`), for two things the first on-air Phase 2 log could not explain:
  - `voice_errs_by_frame` and `voice_errs_by_timeslot`: where the voice
    error corrections fell. All in one position or one timeslot points at
    the decoder; spread evenly is the signal.
  - `iq_seconds`, `dibits` and `first_burst_ms`: whether a call that framed
    nothing (`air_bursts=0`) was fed any signal at all.
  - `ess_syncs`: encryption syncs read from the voice bursts.

### Security
- **gorilla/websocket upgraded past GO-2026-6278** (math/rand WebSocket mask
  keys). The advisory names no tagged release with the fix, so the module now
  pins the upstream commit `d67f41855da4` (`v1.5.4-0.20240701034025-…`),
  which draws mask keys from crypto/rand. GopherTrunk only serves WebSockets
  (mask keys are generated by clients), but the CI vulncheck gate blocks the
  finding either way. Two upstream server changes come along: a request
  without an `Upgrade: websocket` header to a WebSocket route now gets
  426 Upgrade Required instead of 400, and the connection is hijacked through
  `http.ResponseController`, which also reaches wrapped response writers.

### Fixed
- **P25 Phase 2: a call granted before the site's identity was known decoded
  nothing** (#1364). A Phase 2 traffic channel is scrambled with a seed made
  from the site's WACN, System ID and NAC, which a control channel learns from
  its Network Status Broadcast. Until the first one, both Phase 2 control
  channel decoders used a seed built from values the configuration never sets
  (and the site number in place of the NAC), and a hybrid site's Phase 1
  control channel built one from zeros. A call granted in those first seconds
  was handed that wrong seed and stayed silent for its whole length, with no
  warning. Such a grant now carries no seed. The voice chain holds the call's
  bursts (up to 10 s) and decodes them once the control channel publishes the
  site's identity, and the signalling follower adopts the seed the same way.
  The call census reports `descramble_seed_late` and the held and dropped
  burst counts. siglab's Phase 2 FEC tally takes the seed from the capture's
  own Network Status Broadcast.
- **P25 Phase 2 signalling decodes on weaker signals** (#1364). A signalling
  burst whose Reed-Solomon decode fails is retried with its least reliable
  symbols erased (the receiver's soft decisions now reach the decoder on the
  voice chain, both control-channel decoders and the signalling follower).
  On the real MMR Phase 2 carrier with noise added, it decodes 76 bursts where
  the hard decode got 50 (at -1 dB wideband SNR) and 137 against 125 (at
  0 dB), and every extra decode matches the clean capture's content. No
  random burst out of 200 000 decodes, with or without the retry. The call
  census reports how many bursts needed it (`mac_pdus_soft`).
- **wM-Bus: a telegram that starts while another is being received is no
  longer lost** (#1256). The framer stopped looking for a new telegram once it
  had found one, until that one's last byte. Where many meters are in range,
  one keys up during another, the stronger signal takes over the receiver, and
  the stronger telegram went unheard while only the weaker one's CRC failure
  was logged. A frame that starts inside another is now framed too, and
  delivered when its header passes its CRC (a chance match inside the other
  frame's data does not). On the reporter's 23 Nov run (721 saved telegrams)
  two hidden telegrams now decode CRC-valid and two more, cut off by the end of
  their snippets, have a valid header; all four are meters the run also hears
  on their own. CRC-valid frames when the snippets are replayed in sequence
  go from 630 to 639, with no more garbled-header frames than before (31).
- **The dPMR Mode 3 control channel could not decode a real beacon** (#1374).
  It was built on an invented model: 48-bit sync words that are not dPMR's, an
  80-bit "CSBK" dPMR does not have, and a channel-number band plan, all agreeing
  only with its own test fixtures. It is replaced by the beacon format above,
  and the pipeline now runs the receiver the voice chain uses (carrier tracking,
  and the timing seed without which a lock took up to 3 s or never came). The
  reference pages on dPMR frame sync, "CSBK" and channel coding, which described
  the invented model, are rewritten from the standard.
- **A dPMR call could decode nothing at all, depending on when the voice chain
  started** (#1374). The chain's timing loop starts at an arbitrary point in the
  signal's symbol timing and could sit at a wrong point for a whole call.
  Started at twenty points within one symbol, a call decoded nothing from five
  of them and only part of the call from five more. The receiver now measures
  the symbol timing at the start of a transmission and starts the loop there,
  so the call decodes from every start point, including a radio that re-keys
  within the hangtime. The call's end log line now reports `timing_seeds`.
- **P25 Phase 2 signalling messages were read from a table that did not match
  the air** (#1364). #1290 rebuilt how a Phase 2 signalling burst is framed
  and error-corrected, and that part is confirmed on real air. The table that
  says what each decoded message *is* was still an older model's. Checked
  against two decoders that receive Phase 2 (SDRTrunk, OP25) and against a
  real capture already in the repository:
  - *A site's clock was read as an encryption key.* Message 0x70 is the
    Synchronization Broadcast (date, time, superframe count). It was parsed as
    an "encryption sync", so a clock whose first byte happened to equal a
    registered algorithm number put that algorithm and a made-up key on the
    call. A call's algorithm and key are now read only where they are sent.
  - *Motorola patches were decoded one byte off.* A real MMR burst announces
    supergroup 3202 patching talkgroup 201; it decoded as supergroup 2828 with
    talkgroups 33280 and 51456. Fixed, and a patch is no longer cancelled by
    message 0x83, which is a patched call in progress, not a delete (that is
    0x89).
  - *The talker of a private call or a patched call was never read.* Those
    calls name their talker in their own messages (0x02 / 0x22, and Motorola
    0x80 / 0xA0), not in the group message. Both now fill in the call's
    source radio.
  - *On a Phase 2 (TDMA) control channel:* a unit-to-unit grant (0x44) came
    out as a group grant on a talkgroup read from the called radio's ID; the
    explicit group grant (0xC0) and all four grant updates (0x42, 0xC3, 0x05,
    0x25), which is how a receiver finds a call whose grant it missed, were
    not parsed; affiliation and registration responses were looked for at
    0x4C / 0x4D (they are 0x68 / 0x6C).
  - *Log names.* `p25p2 mac pdu` lines printed 0x05 (a grant update) as
    `MAC_HANGTIME`, 0x02 as `MAC_END`, 0x03 as `MAC_IDLE`, and 0x42 / 0x7C as
    bare numbers. Every standard message is now named, a manufacturer message
    is named with its manufacturer (`Motorola.GroupRegroupAdd`), and the line
    carries `opcode_hex`.
  - Two parsers that no reference has were removed: a "Harris regroup" and a
    plain-text talker alias (0x81 / 0x82). The real Motorola alias (0x91 /
    0x95) is unchanged.
- **A P25 Phase 2 call joined after its key-up had no encryption algorithm or
  key** (#1364). They were read only from the burst a radio sends as it keys
  up. They also ride the voice itself, every 360 ms; that copy is now decoded
  (four parts in the voice bursts, with Reed-Solomon parity that fills in a
  lost burst), so `call.encryption` is published for such a call. One event
  per change of algorithm or key, not one per repeat.
- **A P25 Phase 2 call was one recording however many radios keyed** (#1364).
  `trunking.voice_call_grouping: transmission`, the default, promises one
  file per over for every protocol; Phase 1 and TETRA calls did that and
  Phase 2 calls did not, because the burst a radio sends as it releases its
  PTT (MAC_END_PTT) was ignored. It now ends the file, so each over is its
  own recording with its own talker. `conversation` mode is unchanged.
- **A P25 Phase 2 control channel could take a second to start decoding, or
  miss a whole scan dwell** (#1364). The receiver starts at an arbitrary point
  in the carrier's symbol timing; from about one start in four its timing loop
  was slow to settle. #1377 fixed this for voice calls. The control-channel
  decoder and the wideband engine now use the same fix, at start-up and after
  every re-sync. On a real Phase 2 carrier, from the eight possible start
  points: before, one of them decoded nothing in the 1.09 s capture; now all
  eight decode 10 to 14 messages.

## [v1.4.3] — 2026-11-21

### Added
- **The daemon warns about config keys that nothing reads.** A section
  indented one level too far, or a misspelled key, used to load without a word
  and leave its feature at the default. At start-up (and on a config reload)
  each such key is now logged and pinned with the other start-up warnings, for
  example `config line 38: "log" under trunking.systems[] is not a setting and
  is ignored: "log" is a top-level section, so it is indented too far here;
  move it to the left margin`. The file still loads, as before. This is what
  hid a support request's diagnostics: `log:`, `recordings:` and `baseband:`
  were pasted under the trunking system, so the debug log and the voice IQ
  capture never switched on.

### Fixed
- **dPMR voice could not decode a real transmission** (#1374). Three things
  were wrong, each of which alone left a call silent or garbled:
  - *The vocoder frame layout.* The 72 bits of each voice frame were split
    into their FEC sub-vectors in order, a placeholder. dPMR uses the AMBE+2
    layout DMR and NXDN use, bit for bit, and the decoder now reads it that
    way. (#1376 had already fixed the Golay code underneath.)
  - *The framing.* The voice path looked for 48-bit sync words and a 48-bit
    control field that are not in the standard. It now follows ETSI
    TS 102 658: the 24-bit FS2 sync word, the channel code, the 72-bit
    control channel (CRC7, Hamming (12,8), interleave, scrambler) and four
    vocoder frames per 80 ms frame, to the end frame. It locks only on a
    sync word the frames behind it confirm, takes either signal polarity,
    and finds the frame grid again at once after dropped IQ.
  - *The receiver.* It had no carrier correction, and dPMR's inner symbols
    sit only 350 Hz from the carrier: a call 400 Hz off frequency decoded
    nothing. The voice chain now uses the receiver NXDN48 uses, which is the
    same modulation, with carrier tracking and a channel filter.

  The call's calling ID is now published as its source, and an end frame
  rolls the recording in per-transmission mode. The format is checked against
  the standard and two decoders that receive dPMR on the air, **not yet
  against a real transmission**. And nothing on the air can start a dPMR call
  yet: the voice chain runs only on a grant from the dPMR Mode 3 control
  channel, which is still an older model that cannot frame a real beacon, and
  the scan list has no dPMR channel mode.
- **P25 Phase 2 voice came out as garbled noise, "as if it is encrypted".**
  The recorder decoded Phase 2 voice with the wrong AMBE table set: the
  3600x2400 one, which only D-STAR uses. Phase 2 carries the AMBE+2 3600x2450
  half-rate vocoder, the same one as DMR and NXDN. The two layouts share the
  top four pitch bits and nothing else, so every call sounded like speech-shaped
  noise while the same system played fine in DSD+. Phase 2 now uses the
  `ambe2-dmr` decoder. Found on the first on-air Phase 2 report: the frames in
  the reporter's `.raw` files decode to the same pitch, voicing and gain as
  mbelib's 3600x2450 decoder, frame for frame. The rest of the Phase 2 voice
  path from #1273 (timeslot framing, PN44 descramble, voice frame positions,
  MAC decode) was correct on that system: 175 of 175 signalling bursts decoded
  on a clean call. Notes:
  - Recordings made before this fix can be recovered if you kept the `.raw`
    sidecar (`recordings.write_raw: true`):
    `gophertrunk decode -in call.raw -out call.wav -vocoder ambe2-dmr`.
  - A Phase 2 call's `.json` sidecar now says `"vocoder": "ambe2-dmr"`.
  - `decode -h` and the docs told you to decode DMR frames with
    `-vocoder ambe2`, which has the same effect. They now name `ambe2-dmr`
    for P25 Phase 2, DMR, NXDN, dPMR and YSF, and `ambe2` for D-STAR only.
  - The Settings panel's vocoder table (`vocoder_map` in
    `GET /api/v1/runtime`) showed `ambe2` for P25 Phase 2 and `—` for YSF. It
    now shows what the recorder loads.
- **A P25 Phase 2 call flooded the log and the event stream with
  `call source update`.** A Phase 2 traffic channel repeats the talker's ID on
  every signalling burst, about every 60 ms, and each copy was logged at INFO
  and published as a `call.source` event: 79 lines in four seconds across three
  calls in the first on-air Phase 2 log, and the same number of rows in the web
  activity feed. The voice chain now passes a source update only when the
  talker, or the call's encryption / emergency / priority, changes. The DMR
  chain already did this.
- **A build from source named itself `v0.0.0-N-g<sha>`** (reported on #1321).
  On 20 November the release workflow was first started with the placeholder
  its form pre-filled as the version. It published a `v0.0.0` pre-release and
  put that tag on the v1.4.2 commit, and `git describe` then picked `v0.0.0`
  over `v1.4.2` for every later commit. `make build` and `make dist` now leave
  that tag out, so a source build reads `v1.4.2-N-g<sha>` again. The v1.4.2
  release was not affected. The binaries attached to the `v0.0.0` pre-release
  are the v1.4.2 code under the wrong version label; use v1.4.2.
- **The release workflow checks the version before it builds anything.** Its
  first job refuses a version that is not a well-formed `vX.Y.Z`, that names a
  tag sitting on another commit, or that is not newer than every release
  already in the released commit's history, so `v0.0.0`, a repeated version
  and an older one all stop the run before an artifact exists. The form no
  longer pre-fills a version. On a run started from the Actions tab the tag
  is now created on the commit that was built, not on whatever `main` points
  at when the release is published. See "The version check" in
  `docs/release.md`.
- **`config validate`, `doctor` and the web config builder accepted a trunking
  system the daemon then refused to start on** (#1379 follow-up). The daemon
  requires each system to have at least one control channel within
  25–1300 MHz and stops at start-up with `trunking: at least one
  control_channel frequency is required` otherwise, but config validation
  never checked it. It now reports the same problem as
  `trunking.systems[N].control_channels`, before you start the daemon. This is
  not a new requirement: the daemon has refused such a system since May. A
  conventional DMR system (`dmr-tier2` / `dmr-tier1`) whose carriers are
  channels of a `role: wideband` device still needs no `control_channels`,
  as before; the daemon and the validator now share that rule.

### Documentation
- **Recording `segment` numbers can have gaps** (#1379). They count a call's
  transmissions, and a transmission whose file was discarded (under
  `recordings.min_duration_ms`, or with no decoded audio) keeps its number,
  so `GET /api/v1/recordings` can list segments 1 and 3 of a call with no 0
  or 2.

## [v1.4.2] — 2026-11-20

### Fixed
- **The decode chip read `decode: —` on a setup with only a wideband SDR.**
  On a `role: wideband` dongle, the Dashboard, Scanner and Plots showed
  `decode: —` beside a control channel that was decoding cleanly, because
  `GET /api/v1/scanner` listed only the systems the control-channel hunter
  follows, and a wideband-only setup has no hunter (`systems: []`).
  - **Each wideband system is now listed**, with `wideband_serial` naming its
    dongle. It reads `locked` while a control channel decodes, otherwise
    `listening` (or `camped` for conventional DMR and other channels that are
    idle between transmissions).
  - **The chip shows the channel's decode quality:** P25 TSBKs and TETRA BSCH
    bursts failed over the last 30 seconds, with the same clean / marginal /
    poor limits as a dedicated control SDR. Other protocols show the lock and
    the level, with no quality they could not measure.
  - The per-system symbol chip and level bar now have the locked frequency and
    level to read too.
  - Hold, resume and retune are not offered for a wideband system, in the web
    console or the TUI: nothing hunts it.
- **Wideband paging decoded only while the Spectrum view was open.** On a
  paging-only setup (one SDR, no trunking system, a `paging.wideband` group)
  pages arrived only while a live view was open in the web console, and the
  log showed the SDR starting and stopping with the view. The group listened
  for the SDR's samples but never started the SDR's stream itself; the only
  thing that did was a live view, which streams an otherwise idle SDR for as
  long as it is open. The single-frequency `paging.pocsag` / `paging.flex`
  entries were not affected.
  - **A `paging.wideband` group now runs its SDR from start-up** and keeps
    it running. The log says `paging.wideband: group starting` with the
    centre, sample rate and channel list, and opening or closing a live view
    no longer starts or stops the SDR.
  - A failed tune or stream open at start-up is retried, where it used to
    end the group until the daemon was restarted.
  - **A decoder whose SDR stream ended never got it back.** After a stream
    stopped under a decoder that owns its SDR (paging, APRS, AIS, DSC, M17,
    MDC1200, FleetSync, LoRa, ADS-B), the log said `decoder stopped —
    restarting` and the decoder then waited for ever without reopening the
    stream. It reopens it now. A dongle that was unplugged still needs a
    daemon restart.
  - A wideband group on an SDR with its own `sample_rate` was set up for the
    shared `sdr.sample_rate` and decoded nothing; it now uses that SDR's
    rate.
  - A channel outside the SDR's tuning window (centre ± half the sample
    rate, less a 5 % guard) is reported as a startup warning and skipped. It
    used to be a log line only.

  Checked against a simulated SDR carrying a FLEX page, including the whole
  daemon on the reported configuration; not yet run on a real dongle.
- **Symbol panels opened on an unused frequency on a `role: wideband` SDR
  (#557 follow-up).** The control channel the Constellation, Eye diagram,
  Symbol scope and Histogram panels rest on was the *configured* control
  channel nearest the tuner's centre. One wideband passband can hold dozens
  of configured control channels — a site list imported from RadioReference
  puts every frequency of every site in the config — so the panels could
  open on a frequency nothing is transmitting on, while the control channel
  being decoded sat a few hundred kHz away. The Plots health banner reads
  the same field, so it showed `symbol: poor` with an unhelpfully healthy
  level balance (noise sliced into four bins is evenly distributed) beside a
  control channel decoding at 0.000% TSBK error. A control channel being
  decoded **now** wins: one the control-channel hunter holds locked, or a
  wideband channel that decoded within the last 15 seconds, the same two
  sources the decode chip reads. One that decoded earlier and has since
  gone quiet no longer counts. The configured nearest-to-centre P25
  choice remains the fallback before a lock and after one is lost.
  - **This applies to every protocol.** On a TETRA, DMR or NXDN setup the
    panels used to open on the SDR's centre; they now open on the
    decoding control channel.
- **Scan list: an FM channel opened a call on noise and recorded it for as
  long as the daemon ran (#1329).** A scan-list channel's `squelch_dbfs` is
  an absolute level and was an FM channel's only test. On the reporter's
  PlutoSky the empty channel's noise sat above the threshold, so a call
  opened 100 ms after start-up and recorded noise for 33 and 41 minutes;
  under automatic gain (`gain: auto`) a tuner raises its noise above almost
  any threshold, so no setting would have helped.
  - **`fm` / `nfm` channels now have a noise squelch**, on by default: the
    channel opens, and a call stays open, only while a carrier quiets the FM
    discriminator, as well as clearing `squelch_dbfs`. Receiver noise never
    does, at any gain or sample rate, so the call also ends when the
    transmitter drops even if the level never falls. It measures a ratio, so
    there is nothing to set.
  - A signal opens the squelch from about 0 dB carrier-to-noise in the
    channel, which is too weak to understand, so it takes nothing that could
    be heard. A channel now opens about 25 ms after its carrier comes up,
    where the level alone opened on the first samples.
  - `GET /api/v1/scanner` carries `quieting_db` per FM channel (about 0 on
    noise, 3 where the squelch opens, 15 and up on a usable signal), each
    call logs `conv: squelch opened` with the level, the threshold and the
    quieting it measured, and a channel that sits above `squelch_dbfs` with
    no carrier on it says so once.
  - **`noise_squelch: false`** on a channel (new, also in the config
    builders) restores the level-only squelch, for a channel listed as `fm`
    to record something that is not FM.

  Measured on the real receiver noise and FM transmissions in the
  repository's captures at 48 kHz and 2.4 MS/s; not yet run on a PlutoSky.
  AM and the digital modes already had level-independent squelches and are
  unchanged.
- **`power`: a tuner's DC spike that survives the removal is reported, and
  `-fill-dc` takes it out (#1230).** v1.4.1 removes the spike at the centre
  of every hop by taking out what holds still from one FFT to the next. On
  the reporter's PlutoSky retest that cleared the hops with one strong
  station and left the whole spike, 7 dB over the noise, in a hop with two
  equally strong ones, and `power` said nothing: the offset had moved
  during the hop, as it does when an AGC keeps changing its gain (inferred
  from the sweep, not confirmed on the board).
  - `power` now prints a note, once per run, naming the hops where a spike
    of the tuner's shape is left and the two remedies.
  - **A fixed `-gain`** keeps the offset still, so the removal takes all of
    it.
  - **`-fill-dc`** (new) fills the three centre bins of such a hop in from
    the bins beside them, as rtl_power does. It is off by default because it
    also hides a narrowband signal that sits exactly on a hop's centre; a
    real capture in the repository has one, and a test pins that it is kept
    by default.
  - **`-dc-report`** (new) prints what each hop measured, so a field run
    shows whether an offset moved or a carrier sits near the centre.

  The default CSV is unchanged. Checked on a modelled jumping offset and on
  real RTL-SDR noise; not checked on a PlutoSky.
- **Every recording of a multi-radio call was attributed to the call's last
  radio (#1379).** A reply that keys inside `voice_hangtime_ms` stays in the
  same call, and with `voice_call_grouping: transmission` each over gets its
  own file. The call row's `source_id` is updated as each radio keys, so it
  ends as the last talker, and the recording files carried no radio of their
  own: on a two-over call both files were presented as the second radio.
  Each file now stores the radio heard in it.
  - `GET /api/v1/recordings` carries `source_id` per file.
  - A call row with more than one radio lists them in `talkers`, in the order
    each first spoke, and the web History panel shows them all.
    `source_id` keeps its meaning (the last talker).
  - `GET /api/v1/calls/history?source_id=` and `/api/v1/rids/{id}/history`
    also find a call through its files' radios, so a radio that opened a call
    another radio answered is no longer missing from its own history.

  Recordings made before this change have no per-file radio. If an over's own
  radio ID never decodes, its file keeps the previous over's radio. Thanks to
  @Damien0505 for the report and the storage change (#1380).
- **HackRF and AirspyHF: a decoder that fell behind stopped the radio being
  read, and the lost IQ was never counted (#1375).** Both drivers handed each
  USB transfer to the stream through an 8-chunk buffer and waited when it was
  full. The USB transport only asks for the next transfer after that hand-off
  returns, so a slow decoder stopped the reads: samples were lost at the
  radio, and on macOS the stream could stop with no error (the fault the
  Airspy driver had before #1335). The buffer was also small: 6.6 ms of IQ on
  a HackRF at 10 MS/s. Both now hold 400 ms at the stream's rate, like the
  Airspy, RTL-SDR, SoapyRemote and Pluto drivers, and shed a chunk instead of
  waiting when even that is full. Every shed chunk is counted, so
  `iq_underruns_total`, the "host can't keep up" warning and the partial-
  recording marking now see it. Not checked on hardware.
- **dPMR voice decoded every AMBE+2 frame to the wrong vocoder parameters
  (#1374).** The dPMR voice FEC corrected the C0 and C1 sub-vectors with
  `framing.GolayDecode23_12`, a different (23,12) Golay code from the
  mbelib one AMBE+2 uses, so even a clean frame came out wrong in its 24
  most important bits and was reported as needing no correction. It now
  uses the mbelib Golay the DMR decoder carries (the same defect D-STAR had
  until #1365), pinned against MMDVMHost's DMR silence frame. dPMR audio is
  still unverified on air: the frame's on-air interleave remains a
  placeholder until a dPMR voice capture confirms it.
- **P25 Phase 2 calls could lose their first second, including the burst
  that names the talking radio (#1364).** The Phase 2 voice chain and the
  signalling follower start at the grant, at an arbitrary point in the
  symbol timing of a carrier that is already up. From about one start in
  four the timing loop took 0.15 s to 1 s to pull in, and MAC_PTT (the
  call's source radio) is sent at key-up. The receiver now measures the
  symbol timing directly over the first ~35 ms and starts the loop there.
  Measured on a real Phase 2 carrier from 72 cold starts: every one synced
  within 0.12 s (before: up to 1 s, and two not within the 1.09 s capture).
- **P25 Phase 2: after a hole in the IQ (dropped USB buffers, a lagging
  subscriber) the decoder handed out garbage for up to 0.7 s (#1364).** The
  burst framer kept cutting on its old timeslot grid until two superframes
  passed without a recognised sync, so ~20 bursts came out with random
  types (voice among them) and the signalling in them was lost. It now looks
  for the moved grid as soon as one burst misses its sync. On the real
  carrier, decoded control messages rose from 218 to 386 across the same 72
  starts.
- **The `composer: p25p2 call census` line repeated `duid_reserved`.** Each
  reserved DUID value now has its own key (`duid_reserved_5`).

### Added
- **The first real-air test of the rebuilt P25 Phase 2 decode (#1364).**
  `samples/mmr` holds an idle Phase 2 voice channel (MMR, 420.650 MHz) next
  to the site's Phase 1 control channel. Its SACCH bursts decode with the
  scrambling seed built from the control channel's own identity and with no
  other, and carry the same Motorola supergroup patch the control channel
  announces. A source radio from a live call is still unconfirmed: there is
  no call in the capture.

## [v1.4.1] — 2026-11-17

### Fixed
- **`power` showed a carrier at the centre of every hop that was not on the
  air (#1230).** A tuner leaks a little of its own oscillator into its
  output, and a sweep retunes for every hop, so the leak appeared as a
  three-bin spike in the middle of every CSV line: 11 dB over the noise
  every 3.6 MHz on the reporter's PlutoSky. It is now removed. The spike is
  identical in every FFT a hop averages, so the three centre bins report
  only what changed between FFTs; noise and real signals there read as
  before. An unmodulated carrier within about a sixteenth of a bin of a
  hop's centre (or exactly one bin either side) goes with it. `-keep-dc`
  leaves the spike in. Checked on synthetic IQ and on real RTL-SDR IQ, not
  yet on a PlutoSky.
- **Pluto / PlutoSky: a sample rate read back one hertz low is no longer
  taken as a different rate (#1230).** The AD9361 driver reports 4 800 000
  as 4 799 999. `power` then laid its bins out on that, so each hop started
  a hertz further off (91599999, 95199999, 98799998 …), and every start
  printed a note that the SDR had "quantized" its rate.

### Changed
- **`wmbus` takes about a fifteenth of the CPU on a quiet channel
  (#1256).** A meter is on the air for a few milliseconds every few
  minutes, and the decoder demodulated everything in between as well. It
  now watches the channel's power and demodulates only the IQ around a
  burst that rises out of the noise, starting 1.3 ms before it: 0.004 of a
  desktop core at 1.6 MS/s where it took 0.06. That is for the reporter's
  phone, which dropped IQ for minutes at a time whenever it slowed the
  process down. On their 16 Nov walk the same 602 of 770 saved telegrams
  decode one by one with and without the gate, and 605 against 606 in
  sequence; the weakest that decodes is 4.6 dB over the noise where the
  gate opens at 1.5 dB. The progress line now says `5 access codes in 41
  bursts`: the trickle of access codes found in noise is gone, and the
  burst count is what shows the receiver hears the channel. `-no-gate`
  runs the decoder on all of the IQ, as before. Not yet run on a phone.
- **`wmbus` rings the terminal bell with every dropped-IQ warning
  (#1256)**, which Termux turns into a vibration, so a warning is noticed
  with the phone in a pocket.

### Fixed
- **`wmbus` printed a date a meter has not set as `invalid date FFFF`
  (#1256).** All ones is the standard's "no value", for example the day of
  an error that never happened. It now prints `not set`.
- **TETRA: a lost control-channel lock is now logged, and the lock carries
  the cell's location area (#1321).** Three things a weak cell showed:
  - When a locked cell fell silent for 5 s the lock was dropped with no log
    line, so the log showed `tetra cc locked` again and again with nothing
    between. Every loss now writes `tetra cc lost` with the reason and how
    long the cell had been silent.
  - The lock line read `la=0` whatever the cell's location area was. On air
    the location area arrives in SYSINFO, not in the sync burst that locks
    the channel, and it never reached the lock. It now does, once two
    SYSINFO broadcasts agree: a `tetra cc location area learned` line
    follows the first lock, later lock and loss lines carry `la=`, and the
    Systems panel shows the location area instead of 0.
  - On a wideband SDR, the `channel iq power very low` warning told the
    operator the carrier was probably mistuned or outside the passband even
    after that channel had decoded. It now says the carrier is tuned
    correctly but too weak to hold, and shows how long ago it last decoded.
- **Removing or locking out a scan-list channel while the scanner was
  tuning to it could crash the daemon (#1321 follow-up).** The scanner
  only registered its visit to a channel once that channel's IQ stream was
  open, so a remove landing during the tune found nothing to stop; the
  scanner then measured, and could open a call on, a channel that no longer
  existed (index out of range). The visit is now registered in the same
  step that picks the channel.
- **`wmbus` decodes far more telegrams from meters near the noise
  (#1256).** The decoder now reads each bit by comparing the energy at the
  two FSK tones, where it used to FM-demodulate the signal first, which
  breaks down when a meter is not well above the receiver's noise. The
  reporter's "strong telegrams that still fail" were such meters: their
  tuner's noise floor is high, so a telegram that looked strong had only
  about 13 dB to spare. On their five walks (2,005 saved telegrams) the
  CRC-valid count goes from 1,190 to 1,418 in the order heard, and from
  947 to 1,392 decoded one at a time, with 350 different meters instead of
  296. CPU use is about the same. Checked on saved telegrams, not yet on a
  live walk.
- **Same-carrier voice calls are marked partial when IQ was lost (#1363).**
  TETRA calls on a control carrier share one decode stream, and other calls
  followed on the control channel's own carrier report through a tap with no
  loss count, so a recording made across dropped IQ was announced as
  complete. Each such call is now charged the stream's loss during its own
  span (`iq_lost_chunks`, `partial`, `recordings_partial_total`): chunks its
  tap dropped, chunks the SDR's driver dropped, and chunks the control
  decoder shed when it fell behind. A call that starts after the loss is not
  charged. Checked with tests only, not on a live rig.
- **D-STAR: joining a call under way no longer loses its first second
  (#1261).** From one start timing in ten the voice receiver took one or two
  sync cycles to lock, so 1.0–1.7 s of a call the scanner had just opened
  was never decoded. The voice chain now runs two receivers half a symbol
  apart, as the scan-list gate does, and decodes from every timing within
  0.04 s. It also recovers the speech it had already received before the
  first slow-data sync (up to 0.42 s per join), which used to be dropped.
  The `composer: dstar voice chain ended` line reports `lane_switches`.
  Measured on synthetic transmissions; not yet checked on a real D-STAR
  capture.

## [v1.4.0] — 2026-11-14

### Added
- **`wmbus` repairs three-bit CRC errors (#1256).** The soft repair now also
  tries every triple of a C mode block's 8 least reliable bits, after the
  one- and two-bit search fails. On the reporter's five walks (2,005 saved
  telegrams) it decodes 36 more one by one and 11 more in sequence, every
  one from a meter the same walk heard without it. A garbage block now
  passes about 1 in 410 instead of 1 in 487.
- **`squelch_open_ms` on scan-list channels (#1321).** How long a channel
  must stay above its squelch before a call opens: the leading-edge twin of
  `activity_debounce_ms`. On a channel with impulsive noise, a click above
  `squelch_dbfs` used to open a hangtime-length "call" (a 1.5 s recording of
  one tick); with e.g. `squelch_open_ms: 60` it doesn't, so the squelch can
  sit lower and still hear weak signals. `0` (default) opens at once, as
  before; at most 1000. On scan-list channels the first `squelch_open_ms`
  of a transmission is not recorded, so keep it short (30–80 ms). Also on wideband conventional channels and in
  `POST /api/v1/scanner/manual_tune`.
- **`GET /api/v1/scanner` reports each scan-list channel's live level
  (#1321):** `level_dbfs` (or `level_cn_db` on AM) beside the
  `squelch_dbfs` / `squelch_cn_db` it is compared with, smoothed over about
  200 ms, plus `level_at`. Set the squelch from it instead of computing the
  in-channel power from the spectrum.

### Fixed
- **D-STAR rebuilt to the on-air format (#1261).** GopherTrunk could never
  decode a real D-STAR transmission: the frame and slow-data sync words, the
  header FEC (code, interleaver, scrambler), the header CRC and the voice
  frame's bit schedule were all invented, and the synthetic tests built
  their signals from the same inventions. The decoder now follows the MMDVM
  firmware that D-STAR hotspots and repeaters run (and DSD's voice
  schedule), and is pinned by header bursts that firmware's own encoder
  produced and by its null AMBE frame. The voice FEC also used the wrong
  Golay(23,12) code. Both polarities are decoded, and the end-of-
  transmission pattern ends the voice cadence. `dstar_fec_mode` now
  defaults to `on` (the on-air header format; `off` reads unencoded header
  bits). FLAG1's emergency bit is the urgent bit 0x08 (GT read 0x04, part
  of the repeater-control code). Not yet checked on a real D-STAR capture.
- **D-STAR scan-list channels open only on a D-STAR transmission
  (#1261).** A `dstar` channel squelched on power alone, so any carrier
  opened a call that recorded nothing. It now opens on a header with a
  valid CRC or on two slow-data syncs one or two cycles apart (joining a
  transmission under way), and closes on the end pattern. It may stay on a
  `dstar` channel with a carrier up for up to 1.2 s while it checks.
- **NXDN scan-list channels open only on an NXDN call (#1261).** An `nxdn`
  or `nxdn48` channel squelched on in-channel power alone, so any carrier
  on the frequency (an analog FM radio, a keyed carrier, a trunked site's
  NXDN control channel) opened a call that recorded nothing. The channel
  now opens only when it hears NXDN traffic frames: two frame syncs one
  frame apart with a valid traffic-channel LICH. Checked on the reporter's
  own recordings: both voice calls (NXDN96 and NXDN48) open, the control
  channel and the analog-tone recording don't. A channel set to the wrong
  width now never opens instead of recording silence.

- **Removing a manual-tune channel, or locking out a channel, now leaves it
  at once (#1321).** `DELETE /api/v1/scanner/manual_tune/<i>` on a channel
  that was dwelling ended the call but left the scanner on the old
  frequency with the old squelch until hangtime, and recordings kept coming
  from it (with the squelch below the noise floor, until a restart); a
  replacement manual tune was never tuned. Locking out a dwelling channel
  had the same hole. Removing a manual-tune channel while it was still
  being measured could also crash the daemon when a carrier appeared.
- **`power` / `capture` say how to reach the network radio in your config
  (#1230).** Both tools read no config file, so an `sdr.iio` (Pluto /
  PlutoSky) or `sdr.rtl_tcp` entry did nothing and the run ended in a bare
  "no SDRs found". When no local SDR is found, they now check the config the
  daemon would load and name the flag for each network radio it lists
  (`-iio 192.168.1.179`, `-rtltcp host:port`); a `sdr.soapy_remote` entry is
  reported as daemon-only.
- **TETRA: `tetra: SYSINFO cell parameters` no longer floods the log on
  encrypted cells (#1350).** A cell with air-interface encryption alternates
  one SYSINFO field between the hyperframe number and the CCK id, and every
  alternation was read as a parameter change, so the INFO line was written on
  every SYSINFO (about 1.2 M lines / 424 MB overnight on a 4-cell group). It
  is now logged on the first decode, on a real parameter change, and when the
  CCK id first appears or changes; the line keeps carrying the last CCK id.
- **`recordings.write_raw: false` now applies to TETRA and DMR calls (#1321).**
  The recorder wrote a `.raw` vocoder-frame sidecar for every TETRA (TMO and
  DMO) and DMR call whatever the setting said, a leftover from before those
  protocols had built-in vocoders. If you use those sidecars, set
  `write_raw: true`. EDACS ProVoice, which has no built-in vocoder, still
  always gets one.
- **`gophertrunk decode` reports the real audio length (#1321).** The summary
  line assumed 20 ms per frame, so a `tetra-acelp` decode (30 ms frames)
  reported two thirds of the WAV's length. It now counts the samples written.

### Documentation
- **Airspy / HydraSDR `gain` values (#1321).** `docs/hardware.md` now explains
  how the number is split across the LNA, mixer and VGA stages (filled in that
  order, 30 per step, 1350 = maximum), and why a low value such as `400` leaves
  the mixer and VGA at 0 and can lose the signal entirely. The `decode
  -legacy-synthesis` help now says it affects the IMBE/AMBE vocoders only:
  TETRA ACELP output is identical with or without it.

## [v1.3.9] — 2026-11-12

### Added
- **`gophertrunk power -iio` and `gophertrunk capture -iio`** sweep or record
  from an ADALM-Pluto / PlutoSky through the iiod on the board, like `-rtltcp`
  for an rtl_tcp dongle (#1329, #1230). The one-shot tools read no config
  file, so an `sdr.iio` entry did nothing for them and a sweep ended in "no
  SDRs found". The iio driver's test fixture is now the #1329 reporter's real
  PlutoSky device list (it replaces a reconstructed one that numbered the
  devices differently), and every attribute the driver writes is checked
  against it.

### Fixed
- **Go toolchain moved to 1.26.11** for GO-2026-6859: an HTTP/1 server using
  `MaxBytesReader` could crash on a header race when a handler read the
  request body while writing its response header. An older `go` downloads
  1.26.11 automatically; CI's `setup-go` pins the same version.
- **A `ysf` scan-list channel opens only on a System Fusion frame sync
  (#1261).** It squelched on in-channel power alone, so an analog FM carrier
  on the frequency (the reporter's first "YSF" capture was a 1 kHz test tone,
  57 % of its samples at the ADC rail) opened a "ysf" call that recorded
  nothing and said nothing about why. The channel now opens the way a `dmr`
  channel does, on the protocol's own sync, and may dwell up to half a second
  on a carrier to hear one. The YSF receiver also seeds its symbol timing
  feed-forward when started on a running transmission (the first frame sync
  came 0.6–1.2 s in from three of ten start timings; now 0.11 s from all), and
  the `composer: ysf voice chain ended` line carries `sync_hits` and
  `adc_rail_pct`, with a WARN when a call had no frame sync at all.
  `TestYSFReplay` (`GT_YSF_IQ`) is the capture harness.
- **`wmbus`: a noise spike no longer knocks the chip clock off a strong
  telegram (#1256).** A crossing of the slicing threshold within half a chip
  of the previous one cannot be a chip edge, but the clock took it as one and
  pulled its phase and period toward it. On a clean −16.8 dBFS heat-cost-
  allocator telegram from the reporter's 8 Nov walk one such spike, right
  before a 107-chip run of zeros, drifted the clock through that run and the
  next, failing the last two CRC blocks (the same telegram decoded when
  replayed alone). The clock now ignores such crossings; the telegram decodes
  and the walk's 417 snippets give 240 CRC-valid in sequence (was 239) and
  170 cold (was 171). Pinned by `clock_longrun_test.go` on that telegram.
- **`wmbus`: a lost SDR that stays away is said so, loudly (#1256).** Once a
  live run has waited a minute for its SDR the waiting line says whether the
  dongle is still on the USB bus at all and asks for a replug (a phone's OTG
  port stays off after a disconnect until then), and every waiting line rings
  the terminal bell, which Termux turns into a vibration. On the 8 Nov walk
  the run polled "no SDRs found" for 19 minutes in a pocket.
- **The web player's REC button switched recordings off on its first click
  (#1351).** Nothing in the web console loaded the daemon's audio state, so
  the button always rendered as "off" and its first click sent
  `recording_enabled: false`, which looked like turning recording on while
  turning it off. The player now loads `GET /api/v1/audio`, follows
  `audio.state` events and PATCH replies, shows the real state (red = on),
  and is disabled until that state is known.

### Added
- **The web player says why nothing plays.** Its status reads the call being
  played, `waiting for a call`, or `no decoded audio yet` when the daemon has
  decoded no voice since it started. `GET /api/v1/audio` gains
  `stream_samples_total` (decoded PCM received by the live path, counted
  whether or not anything was listening) and `last_audio_at` for that.
  `gophertrunk audio list` now says what its entries are: host outputs for
  `audio.enabled`, with `null` playing nothing, and none of them used by the
  web player.

## [v1.3.8] — 2026-11-04

### Added
- **Recordings are marked partial when IQ was lost during them (#1288).**
  A recording made while its voice tap dropped IQ to a lagging consumer, or
  while the SDR's driver dropped IQ, used to be announced like a complete one.
  Now each recording file is charged with the IQ its call lost while that
  file was being written, so with `transmission` grouping every over says
  whether its own audio has gaps, not only the call's last file. It appears
  on the `call.complete` event (`IQLostChunks`), in the `.json` sidecar
  (`iq_lost_chunks`), and in `GET /api/v1/recordings` (`partial`,
  `iq_lost_chunks`). The `gophertrunk_recordings_partial_total` metric counts
  these recordings, and the daemon logs a `recorder: recording is partial`
  WARN for each. Covered: wideband conventional channels, wideband virtual
  voice taps, the sequential scanner and physical voice SDRs. Not yet covered:
  same-carrier voice taps (TETRA and the single-channel CC decoder's), whose
  calls share one demux stream.
- **`gophertrunk iio probe` checks a Pluto / PlutoSky without changing it
  (#1329).** It connects to the board's iiod and reports what `sdr.iio`
  would see: iiod version, board model and firmware, the IIO devices and
  sample formats, whether the board is usable (and if not, why), the current
  RX LO / sample rate / bandwidth / gain, and the level of one buffer of
  samples. `-out board.xml` saves the board's device list for a bug report.
  No libiio, SoapySDR or netcat needed.
- **Native ADALM-Pluto / PlutoSky driver, `sdr.iio` (#1329).** Pluto-firmware
  AD936x boards are reached through iiod, the libiio daemon running on the
  board (TCP 30431), so the host no longer needs SoapySDR, SoapyPlutoSDR or
  libiio. Tuning, sample rate (260.4 kS/s to 61.44 MS/s, with the x8
  decimation path below 2.083 MS/s), RX bandwidth, AGC or manual gain, and
  12-bit samples at full scale 2048. Config: `sdr.iio: [{addr: "192.168.2.1",
  serial, role, gain}]`; see `docs/hardware.md`. Not yet confirmed on air.

## [v1.3.7] — 2026-11-03

### Fixed
- **NXDN: one misread VCALL no longer turns a clear call into an encrypted
  one (#1261).** On the reporter's 27 Oct log, a clear call (all 104 voice
  frames released as clear) decoded one late VCALL as "scrambler, key 0".
  That call failed 12 of its 52 SACCH blocks, and a SACCH block's CRC is only
  6 bits. The one VCALL published `call.encryption`, and with
  `recordings.skip_encrypted` the recorder deleted the clear recording. The
  first VCALL of a call still takes effect at once. A later VCALL that
  differs now takes effect only when the next superframe agrees. The voice
  chain's ended line gains `clear_frames`, plus `vcall_unconfirmed` when a
  VCALL was ignored.
- **`wmbus`: a telegram cut by dropped IQ now says so (#1256).** On the
  reporter's 1 Nov walk the phone dropped 626 s of IQ in a 21.6-minute run,
  and a CRC-failed warm-water meter (`header OK`, blocks 3-5 failed, at
  -27.7 dBFS) read exactly like one too weak to decode; its snippet holds
  3.3 ms of a 6.7 ms telegram, then noise. A live run now notes where each
  run of dropped chunks fell. A CRC-failed telegram that one overlapped is
  marked `cut by dropped IQ` (`iq_gap` in `-json` and in the snippet's
  metadata), and the progress lines count them.
- **Airspy / HydraSDR: "dropping live IQ chunks" on short consumer pauses
  (#1321).** Each USB transfer carries only 16 KiB (~1.4 ms of IQ at 3 MS/s),
  and the driver's output buffer held 8 of them, so any downstream pause over
  ~11 ms (a garbage-collection cycle, a TETRA resync, a busy scheduler) shed
  IQ even with the CPU mostly idle: the residual ~9 drops/min a Raspberry Pi 4
  showed with an Airspy Mini and 4 TETRA cells. The driver's buffers now hold
  400 ms of IQ at the stream's rate, like the RTL-SDR driver's. Not yet run on
  a Pi.
- **HydraSDR RFOne: packing and IF bandwidth now set as the vendor library
  sets them (#1325).** Checked against the current `hydrasdr-host` while
  answering a macOS user on firmware v1.0.2. The driver never sent
  `SET_PACKING`, and the firmware keeps the packing state while powered, so
  an RFOne last used by an application that turned 12-bit packing on (common
  at 10 MS/s) would have streamed packed samples GopherTrunk reads as noise;
  packing is now switched off on every open, as libhydrasdr does. On firmware
  with selectable IF bandwidths, the narrowest one at least as wide as the
  sample rate is now set once RX starts (the firmware applies its own default
  at that point), matching libhydrasdr's auto-bandwidth. Old firmware is
  unaffected. Not yet run on an RFOne.
- **`wmbus` decoded fewer telegrams on v1.3.5 than on v1.3.4 (#1256).** The
  FM click limit was tuned when the receiver ran at 8 samples per chip;
  halving that for the S5's CPU (v1.3.5) gave each click twice the weight in a
  bit decision, so the old limit let strong clicks flip bits. Replayed through
  one receiver in order, the reporter's 25 Oct walk (945 saved telegrams)
  decoded 543 on v1.3.5 against 570 on v1.3.4; with the limit lowered from
  64 to 48 kHz it decodes 582, and the 20 / 23 Oct walks go from 133 / 78 to
  134 / 83. T mode telegrams and the rtl-wmbus sample captures decode as
  before. The dropped-chunk warning and `docs/wmbus.md` no longer recommend
  `-rate 1200000`: since v1.3.5 the decoder costs about the same at any rate
  from 1.024 to 1.6 MS/s, so a lower rate does not help a slow phone.

### Added
- **Encryption keys per talkgroup (#1261).** An `encryption_keys` entry takes
  an optional `talkgroup`, for systems that give every talkgroup the same key
  ID but a different key (a reporter's NXDN site: TG 21 and TG 10 both on key
  ID 0, with different scrambler keys, so only one could ever decode). A key
  scoped to the call's talkgroup wins over an entry without one for the same
  `key_id`, and is never used for another talkgroup; entries without
  `talkgroup` behave as before. Works for NXDN scrambler, DMR Enhanced Privacy
  and P25 keys, on trunking systems and scan-list channels, and
  `recordings.skip_encrypted` honours it. See `docs/dmr-encryption.md`.

## [v1.3.6] — 2026-10-30

### Fixed
- **Airspy Mini on a Raspberry Pi 4 saturated one core at 3 MS/s with two TETRA
  cells ("dropping live IQ chunks", #1321).** Three things on the wideband
  pump, each a measured win on the dual-TETRA 3 MS/s benchmark
  (`TestEngineDualTETRA200kThroughput`, `GT_WB_BENCH_RATE=3000000`): the DDC
  bank's shared decimator now engages below its old 2.5 MS/s floor whenever the
  channel plan fits — two TETRA taps within ±200 kHz of a 3 MS/s centre run off
  375 kHz instead of the raw stream, each ~8× cheaper; the per-tap chains run on
  worker goroutines (two taps, two cores) instead of one pump thread; and the
  polyphase resampler no longer walks every commutator phase per input sample
  (bit-identical output). Wall-clock per 10 s of IQ fell 0.39× → 0.18× real
  time on a 2.8 GHz x86 core, CPU time by ~40 %. The Airspy real→IQ converter
  (one goroutine per stream, 6 M real samples/s on a Mini) is ~2× faster:
  symmetric-pair FIR over a wrap-free window, unrolled mix cycle. Not yet
  measured on a Pi 4; the reporter's run is the gate.
- **`wmbus -log` now records why a live run stopped (#1256).** The reason
  (`wmbus: IQ stream ended: …` with the SDR's or rtl_tcp server's own cause),
  SDR / USB driver warnings, the stop hints and any fatal error went to the
  screen only, so a run that stopped by itself in the field left a log that
  just ended. Everything `wmbus` prints now also goes to the `-log` file, as
  `{"status": …}` lines with `-json`.
- **`recordings.skip_encrypted` no longer discards calls a configured key
  decrypts (#1261).** With it on, an encrypted call was dropped (at the grant,
  or aborted the moment a mid-call VCALL / Encryption Sync / PI header named
  the cipher) even when an `encryption_keys` entry covered it and the voice
  chain was producing clear audio, so no decrypted NXDN scrambler call ever
  recorded (`recorder: aborted mid-call encrypted recording` right after
  `call is encrypted … key_configured=true`). It now skips only calls no key
  decrypts, the same test `mute_encrypted` already used.
- **APRS, AIS, DSC, POCSAG, FLEX, M17, MDC1200 and FleetSync now channel-filter
  before demodulating (#1316).** Every single-channel decoder ran its FM
  discriminator on the SDR's full-rate IQ — 2.4 MHz of noise around a 12.5 kHz
  channel — so an ordinary APRS signal decoded as garbage with `fcs_ok: false`.
  They now share one channel front end: the dongle is tuned a clip-safe offset
  below the channel (518 kHz at 2.4 MS/s) so the RTL-SDR's DC spur misses it,
  and the channel is mixed back, decimated to 48 kHz and filtered to ±8 kHz.
  The startup log names the LO and offset. A failed tune or stream open at
  start-up is retried for the daemon's lifetime for every single-channel
  decoder (ADS-B and LoRa included), instead of leaving the receiver dead.
- **ADS-B: address/parity frames no longer flood the aircraft log (#1316).**
  DF 0/4/5/16/20/21 were accepted as `crc_valid` by construction, so an
  unfiltered dongle produced ~440 "aircraft" a second with random ICAOs. They
  are now reported only when the ICAO was proven by a CRC-checked DF 11/17/18
  within the last 60 s (the dump1090 / readsb rule). DF 11 replies carrying an
  interrogator ID are now accepted.
- **Dongles pinned to a single-channel decoder are reserved (#1316).** A
  serial named by `aprs`/`ais`/`dsc`/`adsb`/`paging`/`m17`/`mdc1200`/
  `fleetsync`/`lora` opens as the new `role: dedicated`, whatever
  `sdr.devices` says, so the trunking voice pool, the manual-tune scanner's
  spare-SDR heuristic, a live hunt and rigctld can no longer retune it.
  `role: dedicated` can also be written explicitly.
- **RadioReference "Project 25 Phase II" systems import as `protocol: p25`
  (#1316).** Their control channel is Phase 1 FDMA; `p25-phase2` is the TDMA
  control-channel pipeline and never locked on them.
- **The Hunt page distinguishes the browser's Write-mode toggle from a
  read-only daemon (#1316)** and links to Settings instead of asking for a
  daemon restart.

### Added
- **Per-transmission P25 Phase 1 decode quality (#1242).** Each over now
  logs `composer: p25p1 transmission quality` with the radio that keyed it
  (`src`), its LDUs, corrected bit errors and `errs_per_ldu`, uncorrectable
  counts, `short_ldus` and the carrier offset. The existing `decode quality`
  line is cumulative over the voice chain, and with
  `voice_call_grouping: conversation` one chain spans every over on the
  talkgroup, so errors climbing during a long call could not be pinned on
  one distant radio or on the receiver. An over ends at its terminator,
  when the next LDU1 names a different radio (the terminator between two
  overs can be lost), or at the end of the call. See
  `docs/voice-calibration.md`.
- **HydraSDR RFOne support (#1325).** A new `hydrasdr` driver opens the
  RFOne on its official USB IDs (`0x38af:0x0001`) and on the historic Airspy
  IDs (`0x1d50:0x60a1`) when the USB Product string names HydraSDR; any other
  `0x1d50:0x60a1` device stays an Airspy. It reuses the Airspy driver's
  stream path and real-to-IQ converter and applies the RFOne's protocol
  differences from the vendor's `hydrasdr-host` library: a 64-bit SET_FREQ,
  the RF bias command for the bias tee, an LNA capped at 14, and the per-rate
  ADC width (8–16 bit) that newer firmware reports. Pinned against the
  library's wire constants; not yet run against attached hardware.
- **NXDN scrambler decryption (#1261).** An NXDN call whose SACCH VCALL
  names cipher type 1 (the 15-bit "scrambler" privacy of Kenwood / Icom
  radios) is descrambled in-process when an `encryption_keys` entry with
  `algorithm: scrambler` and the VCALL's `key_id` holds the radio's decimal
  key — on the trunking system, or on the scan-list channel itself
  (`scanner.conventional[].encryption_keys`, new). The register and its
  reseed schedule were pinned on the reporter's two known-key captures; a
  brute force over all 32768 keys ranks the programmed key first on both.
  Every NXDN call now logs its VCALL (source, destination, cipher, key ID)
  and publishes `call.encryption` for a scrambled one, so the call log and
  `recordings.mute_encrypted` see it. `TestNXDNScramblerReplay` is the
  offline harness (`GT_NXDN_SCR_IQ`, `GT_NXDN_SCR_KEY`, `GT_NXDN_SCR_BRUTE`).
  The SACCH CRC-6 was also wrong (register preset / polynomial) and
  verified only all-zero blocks; it now matches MMDVMHost and DSD-FME.
- **A dongle pinned to a single-channel decoder may run its own
  `sample_rate` (#1316)**, e.g. 240 kS/s for an APRS-only stick; validation
  used to allow that only on a scan-list voice SDR.

## [v1.3.5] — 2026-10-25

### Added
- **`gophertrunk ekc` writes and edits key containers (#1305).** `create`,
  `add`, `remove`, `passwd` and `import` manage KFDtool `.ekc` containers, so
  GopherTrunk is a native keystore for every key type it decrypts (DMR
  Enhanced Privacy RC4 included, stored as ADP 0xAA) and the containers stay
  readable by KFDtool. `import` moves a system's plain-text `encryption_keys`
  into a container and prints the `encryption_key_files` entry to use
  instead. Keys are typed at a no-echo prompt or read from an environment
  variable, never passed as arguments; files are rewritten atomically, mode
  0600, keeping KFDtool's item numbers and key groups. The listing gains an
  `ITEM` column.
- **Recording outcome metrics and a minimum recording length (#1288).**
  `/metrics` now counts every recording's fate:
  `gophertrunk_recordings_completed_total`,
  `gophertrunk_recordings_discarded_total{reason}` (`empty`, `no_speech`,
  `too_short`, `encrypted`), `gophertrunk_recording_errors_total{stage}`
  (`open`, `write`, `close`, `normalize`, `sidecar` — a full or failing disk
  used to show only in the log), `gophertrunk_recordings_truncated_total`
  (finalized on the drain timeout) and the
  `gophertrunk_recording_finalize_seconds` histogram. New
  `recordings.min_duration_ms` (default 0, off) discards a recording whose
  decoded audio is shorter, so key-ups and one-frame false grants stop
  reaching History, the feeds and the transcriber.
- **Wideband conventional channel health (#1288).** Each continuous channel
  reports its tap's IQ flow — `health` (`ok` / `stalled` / `suspended` /
  `no_iq`), `last_iq_at` and `iq_drops` in `GET /api/v1/scanner` — and the
  Scanner page and TUI flag a stalled tap. Health never reads the air, so a
  quiet channel is not a fault. `gophertrunk_conventional_channels_stalled`
  counts them. `docs/hardening.md` maps the issue's six health layers to the
  signals that cover each.
- **Finalized-recording feed: `GET /api/v1/recordings` (#1288).** Lists every
  recording the recorder finished, in completion order, each with its call's
  metadata and an `audio_url` serving the original WAV / FLAC / MP3
  (`GET /api/v1/recordings/{id}/audio`). An external consumer keeps the last
  `id` and passes `?after=` to catch up on whatever finished while it was
  down; a replay returns the same ids, so duplicates are recognisable.
- **Conventional-channel and delivery metrics (#1288).** `/metrics` now
  carries `gophertrunk_conventional_channels_configured` / `_active` by kind
  (`scan`, `wideband`), and the outbound feeds' counters:
  `gophertrunk_delivery_sent_total` / `_failures_total` by backend (grant
  webhooks as `grant_webhook:<name>`), `_dropped_total` and `_queue_depth`.
  Conventional calls were already counted by `calls_*` under their protocol.
- **Digital conventional channels on a wideband SDR (#1288).** An
  `sdr.devices[].conventional` channel can now be any scan-list mode:
  `p25`, `dmr`, `nxdn`, `nxdn48`, `dstar` and `ysf` as well as FM and AM,
  monitored continuously on its own tap with the scan list's per-mode gates
  (a P25 channel opens only on its `nac`, a DMR channel only on a call) and
  voice chains. P25 channels may share one frequency when each sets its own
  `nac`, recording an operator's own units and another agency's as two
  channels. The Scanner panels show a P25 channel's NAC.
- **Several wideband conventional channels on one frequency, told apart by
  tone (#1288).** `sdr.devices[].conventional` entries may now share a
  frequency when each has a CTCSS or DCS gate that tells its transmissions
  apart (two agencies on one carrier). The carrier is extracted once, and
  each entry records only the transmissions carrying its own tone, under
  its own serial (`wb:<serial>:conv:<hz>:<tone>`) and talkgroup. Validation
  refuses what it could not tell apart: an untoned entry on a shared
  frequency, the same tone twice, CTCSS tones under 2 Hz apart, a DCS alias
  (023N = 047I), mixed modes, and decoders on more than one entry. The
  Scanner panels show each channel's tone.
- **Wideband conventional channels in the Scanner panel (#1288).** The
  continuous `sdr.devices[].conventional` channels now have their own
  read-only section in the web and TUI Scanner panels: label, frequency,
  mode, dongle, active/idle and last call. `GET /api/v1/scanner` carries
  them as `conventional.wideband_channels`, a separate list, so the scan
  list's channel indexes (which dwell / lockout / tune take) are unchanged.
- **Web live-audio volume up to 400 % (#1261).** The web player's volume
  slider used to stop at 100 %, the level the daemon sends, so it could only
  turn audio down. It now goes to 400 % (+12 dB), shows its percentage, and
  remembers a boosted setting. Above 100 % a peak limiter keeps loud calls
  from clipping. Recordings and the daemon's `audio.volume` are unchanged.
- **AM channels on a wideband SDR (#1288).** A `sdr.devices[].conventional`
  channel can now be `mode: am`, so one dongle can monitor a whole air-band
  span (tower, ground, ATIS, ACARS with `decoders: [acars]`) at once, each
  channel recording its own calls. An AM channel squelches on its
  carrier-to-noise ratio (`squelch_cn_db`, default 12 dB) measured on its own
  tap, as on the scan list. The digital conventional modes still belong on
  the scan list.
- **Decryption keys from KFDtool key containers (`.ekc`) (#1305).** A
  system's `encryption_key_files` lists `.ekc` files exported by the open
  KFDtool keyloader, so operator keys stay encrypted at rest instead of
  sitting in the YAML. The daemon decrypts each at startup with
  `password_env`, `password`, or a terminal prompt, and adds its traffic
  keys (DES-OFB, TDES, AES, ADP; KEKs skipped; the active keyset wins on a
  shared key ID) to the system's keys. An `encryption_keys` entry with the
  same key ID wins. Decrypted keys stay in memory and are never written
  back. `gophertrunk ekc -in keys.ekc` lists what a container holds and what
  would load, without printing key material. The reader is pinned against a
  container written by KFDtool's own code.

### Fixed
- **The config builder API no longer sends decryption keys (#1305).**
  `GET /api/v1/config/file` is an open read, and it returned every
  plain-text `encryption_keys` key and key-container `password` in the
  config to any client that could reach the API. They now go out as
  `<redacted>`. Saving restores the stored values (by system name and
  `key_id`, or container `path`) and refuses a placeholder it cannot
  restore, so editing a config in the builder neither leaks nor loses its
  keys. The web builder masks the key field.
- **Closing a daemon that never ran no longer hangs with metrics on.**
  `Metrics.Close` waited for its event loop unconditionally, so a daemon
  built with `metrics.enabled` and closed before `Run` (a startup error
  after the metrics were built, or a test) blocked forever. It now waits
  only for a loop that started.
- **`power` no longer blames the CPU when the dongle is what fell short
  (#1230).** A short sweep was always put down to a slow FFT, so the
  reporter's Galaxy S5 was told it could not keep up when only the first
  three hops of its first sweep came up short and every later hop filled.
  `power` now counts the IQ dropped between the dongle and the FFT: a short
  sweep with drops is the CPU (the note gives the count), one without is
  the SDR delivering fewer samples than its rate. Each kind of note prints
  once and names the sweep it happened in.
- **`wmbus`, `capture` and `power` can be stopped when Ctrl-C never reaches
  them (#1256).** Started as root through `su` on Termux, the process has no
  terminal of its own (`ps` shows its TTY as `?`), so the terminal's Ctrl-C
  goes to `su` and the run carried on until it was `kill`ed. It now detects
  that, says so at start, and stops on `q` + Enter.

### Improved
- **`wmbus` needs half the CPU (#1256).** The S5 phone in #1256 could not
  keep up at 1.6 MS/s and dropped IQ, and a telegram across a gap is lost.
  The receiver now demodulates at 4 samples per chip instead of 8, with a
  shorter resampler and the carrier correction after it: 0.06 of an x86
  core instead of 0.13 at 1.6 MS/s, with the same or more CRC-valid
  telegrams on all of that reporter's captures and saved telegrams. The
  drop warning now suggests `-rate 1200000`, the cheapest rate to decode;
  `-rate 1024000` costs about twice as much.

## [v1.3.4] — 2026-10-23

### Fixed
- **Wideband conventional recordings start at the start of the
  transmission (#1288).** A `sdr.devices[].conventional` channel with a
  CTCSS / DCS gate declares its call only once the tone is confirmed, up to
  about half a second after keyup, and its voice chain subscribed to the tap
  only then, so every recording lost its first words (240 ms on a synthetic
  CTCSS transmission). Each conventional tap now keeps a 1 s ring of its IQ,
  the channel's scanner marks where the carrier came up, and the call's voice
  chain starts there. An untoned channel opens on its first chunk above
  squelch, so its recordings gain no lead-in of noise. Scan-list channels are
  unchanged (a retuning SDR has no earlier IQ for the channel).
- **The Motorola 0x05 / 0x09 log line no longer looks like undecoded call
  grants (#1273).** A Motorola-built P25 site sends these opcodes
  continuously with a few constant payloads, and GopherTrunk logged
  `MOTOROLA_OSP_TRAFFIC_CHANNEL_ID … named, not field-decoded` at INFO up to
  64 times per opcode, which read as "here are your grants, undecoded". The
  call grants are standard TSBKs (logged as `p25: grant` at Debug). The line
  now says `site broadcast, not a call grant` and appears once per distinct
  payload.
- **`power` no longer says the CPU can't keep up when it can (#1230).** Each
  hop asked for its whole `interval ÷ hops` share of samples but had only
  that share less the 50 ms retune settle (250 ms over rtl_tcp) to collect
  them, so every hop stopped at ~98 % (rtl_tcp: ~90 %) and the note blamed
  the CPU, even on an idle PC. Each hop now asks for what real time delivers
  after the settle, and the note appears only when a sweep gets under 90 %
  of that. On a CPU that keeps up, the CSV `samples` column now reads about
  `(interval ÷ hops − settle) × rate`.

### Improved
- **wM-Bus decodes more weak telegrams (#1256).** At low signal levels the
  FM discriminator throws "click" spikes that flip a chip with a large
  margin; the receiver now limits each sample to 64 kHz either side of the
  carrier. A C mode CRC block that then fails on one or two bits is
  repaired by flipping its least reliable bits, and the telegram is accepted
  only if the CRC passes (the CRC detects every error of up to five bits in a
  block, so the repair is unique). Repaired telegrams print
  `(CRC repaired: N bits)`, carry `corrected_bits` in `-json`, and are
  counted in the progress line. On the reporter's 156 saved telegrams:
  128 → 133 CRC-valid (97 → 110 decoded one at a time).

## [v1.3.3] — 2026-10-22

### Fixed
- **Live audio plays at the right speed whatever the sample-rate settings
  (#1242).** Decoded digital voice is always 8 kHz and analog FM runs at
  `recordings.sample_rate`, but every live consumer assumed one rate. With
  `audio.sample_rate` or `recordings.sample_rate` set to anything but 8000,
  digital calls played on the web live stream at the wrong speed (six times
  fast at 48000: a whistle), analog PCM was labelled 8000 on gRPC, analog on
  the host speaker played wrong when `audio.sample_rate` differed from
  `recordings.sample_rate`, and the tone-out detector mis-tuned on digital
  calls. Each live feed is now resampled to the rate its consumer runs at,
  and gRPC labels the stream's real rate. The default (8000 everywhere) is
  unchanged. Recordings were never affected: a digital call is always
  recorded at 8 kHz, so `recordings.sample_rate` only applies to analog
  recordings, which the example config, the Windows guide and the config
  editors now say.
- **The NXDN band plan can be entered in both config editors (#1261).** The
  TUI crashed on opening `nxdn_band_plan`'s linear or table mode (its drill
  path stepped onto the band-plan pointer and panicked; the DMR band plan,
  same shape, crashed the same way), and the web builder had no NXDN band
  plan editor at all. Both now edit it: the TUI walks through the pointer
  and titles table rows by channel (DMR rows by LCN), and the web builder's
  system editor has an NXDN band plan section (none / linear / table) like
  the DMR one.
- **The NXDN voice chain's end-of-call line says more (#1261).** It adds
  `carrier_offset_at_voice_hz` (the tracked offset at the last voice frame,
  so a tracker that drifted after the speech ended shows as two different
  numbers) and `iq_samples` (so a chain that got no IQ can be told from one
  that heard no NXDN).
- **wM-Bus follows the tuner's frequency error (#1256).** The reporter's
  S5 + RTL-SDR heard every meter about 50 kHz (58 ppm) low, so the receiver's
  wide channel filter, needed to keep the far FSK tone, let in noise from the
  other side of the band. A CRC-valid telegram now re-centres the receiver on
  its carrier and narrows the filter around it; later CRC-valid telegrams
  refine the estimate, and two minutes without one widens the filter again.
  On the reporter's 156 saved walk-test telegrams: 128 CRC-valid, up from 97
  (74 on v1.3.1, before the mid-chip clock). `-json` lines carry
  `carrier_offset_hz`, the progress line shows the carrier once it is found
  (with a `-ppm` hint past 20 ppm), saved snippets record it, and with
  `-json` the progress lines in a `-log` file are JSON objects too
  (`{"status": …}`), so a script can parse every line. `docs/wmbus.md` has a
  Perl example for reading telegrams.

## [v1.3.2] — 2026-10-20

### Added
- **Continuous conventional FM on a wideband SDR (#1288, phase 1).** A
  `role: wideband` device takes a `conventional:` list of analog FM / NFM
  channels (scan-list channel fields, mode fm or nfm). Each gets its own tap,
  squelch, CTCSS/DCS gate, hangtime and call under its own serial, so
  overlapping transmissions on several channels record as separate
  simultaneous calls instead of one scanner dwelling on one channel. They mix
  with trunked `channels:` on the same dongle and need no trunking system.
  Not yet: AM / digital modes on this path, pre-roll, Scanner panel listing.

### Fixed
- **Go toolchain moved to 1.26.10** for GO-2026-6809: `crypto/x509` now
  refuses known compromised intermediate certificates where the system trust
  store hasn't been updated. An older `go` downloads 1.26.10 automatically.
- **`gophertrunk spectrum` reads the capture's `.metadata.json` (#1256).** It
  defaulted to f32 at 2 MS/s and ignored the sidecar, so a u8 1.6 MS/s capture
  printed `rms=NaN` and 153 NaN "carriers". Format, rate and centre now come
  from the sidecar unless given as flags, wav/flac files are read from their
  container, and a file whose samples are not finite numbers in the chosen
  format is refused with a pointer to `-format u8`.
- **wM-Bus manufacturer-specific records print as hex (#1256).** Qundis heat
  cost allocators send binary data in a VIF 0xFF record that is marked as
  text; it printed as control characters and broken UTF-8. Non-printable
  variable-length data now prints as hex, and the record reads
  `manufacturer-specific VIFE 5F …`.
- **`capture`, `power` and `wmbus` stop on SIGTERM and SIGHUP, and don't hang
  closing the SDR (#1256).** `pkill gophertrunk` and a closed terminal now stop
  a run like Ctrl-C does, with its summary, and a close stuck in a USB transfer
  gives up after 5 s instead of leaving the process alive holding the dongle.
  Not yet confirmed on the reporter's phone.
- **Trunked NXDN control channels lock on real air (#1261).** The control
  channel searched for a frame sync word and CAC coding that no NXDN
  transmitter sends, so a real control channel never locked or granted. It now
  decodes the real air format: every CAC on the reporter's NXDN96 control
  channel (453.775 MHz) passes its CRC, and the channel locks on the site its
  SITE_INFO / SRV_INFO announce, logged as `nxdn: site info` (system code,
  site code, control channels). VCALL_ASSGN voice grants are decoded from the
  same messages; that part is not yet confirmed on air. The control-channel
  receiver also runs the carrier tracker now: this capture sat about 650 Hz
  off and decoded nothing without it. `LockState.SystemID` and the topology
  IDs are now 32-bit, because a Local-category system code is 17 bits.
- **NXDN voice keeps decoding as the dongle drifts (#1261).** The NXDN voice
  receiver corrected the carrier offset only after its symbol-timing loop,
  which still saw the raw offset. On real-air captures NXDN48 decoded only
  within about ±700 Hz (failing again around ±750-1250 Hz) and NXDN96 within
  about ±1.5 kHz. An RTL-SDR warming up drifts a ppm or two (450 Hz per ppm at
  450 MHz), so decoding stopped a few minutes into a session until `ppm` was
  changed. A carrier tracker now recentres the signal ahead of the channel
  filter and timing loop, and holds on noise. Both NXDN48 and NXDN96 decode
  across ±3 kHz. `composer: nxdn voice chain ended` logs the
  `carrier_offset_hz` it tracked.
- **P25 Phase 1 voice: a gap in the IQ no longer costs two LDUs, and the
  log now says when IQ went missing (#1242).** An LDU is always 864 symbols,
  so samples lost between the radio and the decoder make the next frame sync
  arrive early. The LDU assembler took a fixed 864-symbol window after each
  sync, so it swallowed that early sync and dropped the frame after the hole
  too. It now re-anchors on the early sync. `composer: p25p1 decode quality`
  carries `short_ldus` and `missing_symbols`, and a call that had holes ends
  with a `voice IQ has holes` WARN. A garbled call (noise, tones, whistle)
  whose log shows that WARN lost IQ upstream; one without it points at the
  signal.
- **DMR "bound by phase fallback" log no longer says the embedded LC failed
  when it decoded (#753).** On a networked amateur repeater the first
  superframes can carry talker-alias (or GPS) embedded LCs before the call's
  own LC. Those decode fine, but the line read "embedded LC did not decode;
  embedded signalling is capture-pending (see #644)". It now says which
  happened, and carries `metadata_lcs`. Recording behaviour is unchanged.
- **`wmbus` no longer loses the rest of a telegram to one noise glitch
  (#1256).** The receiver counted bits from the time between level changes,
  so a glitch inside a run of equal bits added bits and failed every CRC
  block after it, which hit long telegrams hardest. Each bit is now decided at
  the middle of its slot: on simulated 192-byte C mode telegrams at 13 dB SNR,
  40 of 40 pass their CRC (6 before), and the rtl-wmbus sample captures gain a
  telegram.

## [v1.3.1] — 2026-10-19

### Added
- **`wmbus -all` names the CRC block that failed (#1256).** A failed
  telegram now prints e.g. `CRC FAILED (block 1 of 4; block 1 is the header,
  so the sender shown is unreliable)`, and `-json` adds `crc_blocks`,
  `crc_failed_blocks`, `header_crc_ok` and `raw`, so a damaged payload can be
  told from a damaged header (whose manufacturer / ID / type are garbage).

### Fixed
- **P25 Phase 2 signalling decodes the real TDMA air format (#1273, #915).**
  The MAC messages on a Phase 2 voice channel (talker alias, in-call source,
  encryption sync), the signalling follower and the Phase 2 control channel all
  ran on a working model of the framing and channel coding that matched no
  reference, so on air they decoded nothing. They now use the same timeslot
  framer as voice and the reference coding (OP25 / SDRTrunk): a shortened,
  punctured RS(63,35) decoded with errors and erasures, then a CRC-12 (FACCH /
  SACCH) or CRC-16 (LCCH), with MAC messages split by OP25's length table. The
  key-up MAC_PTT now supplies the call's encryption sync and its source radio. A
  voice chain takes only its own logical channel's signalling. The control
  channel bootstraps its descramble seed from a clear-LCCH Network Status
  Broadcast. The `p25_phase2_trellis_mode`, `_rs_mode`, `_interleave_mode` and
  `_scrambler_mode` settings are still accepted but no longer read, and the
  end-of-call census reports `mac_bursts`, `mac_pdus` and a per-DUID histogram in
  place of the superframe / slot-type counters. Not yet verified on air.
- **The Gardner symbol-timing loop settled on the zero crossing, not the eye
  centre.** Its error was applied with the wrong sign, so from any starting
  phase it walked half a symbol off and closed the eye. On P25 Phase 2 (the
  receiver that runs it by default) every call fell apart a few seconds in. The
  opt-in Gardner paths on TETRA and P25 Phase 1 CQPSK share the fix.
- **P25 Phase 2 Network Status Broadcast parsed the wrong bytes.** It read the
  Color Code from the channel field, so a site's own NSB replaced the PN44
  descramble seed with a wrong one. The explicit (0xFB) and implicit (0x7B)
  forms now follow SDRTrunk / OP25.
- **P25 Phase 2 voice records only the granted timeslot, and decodes the real
  TDMA air format (#1273).** A Phase 2 carrier holds two calls, one per logical
  channel, and the voice chain recorded every voice burst on the carrier into the
  one call. Doing the filter properly needed the real framing: the voice path now
  frames timeslots from the S-ISCH / I-ISCH, reads the DUID, descrambles with the
  PN44 sequence and takes the AMBE+2 frames from their on-air positions, all pinned
  against OP25 and SDRTrunk. The PN44 scrambler itself tapped a mirrored polynomial
  and produced the wrong sequence after its first 49 bits. A grant without a
  timeslot follows the first logical channel that carries voice. The end-of-call
  census gains `air_bursts`, `voice_bursts`, `other_slot_voice_bursts`,
  `logical_channel` and `descramble_seed_known`. Not yet verified on air.

- **RTL-SDR: a stuck control pipe no longer kills the conventional scanner
  until a replug (#753).** Retunes now wait for a cancelled IQ stream to
  finish tearing down instead of racing it, and a control transfer that
  still fails with broken pipe or a timeout while no stream is running
  triggers one USB reset plus the normal bring-up, restores rate / ppm /
  gain / bias tee / frequency, and retries (at most every 30 s, never while
  a stream is live). Logged as `rtlsdr: control transfer failed with no IQ
  stream running; resetting the dongle …`.

## [v1.3.0] — 2026-10-17

### Added
- **Per-device `sample_rate` for scanner SDRs (#1260).** `sdr.devices[].sample_rate`
  runs one SDR at its own IQ rate instead of `sdr.sample_rate`, so a radio
  that cannot reach the shared rate (an AirspyHF at 768 kS/s) can scan
  beside 2.4 MS/s RTL-SDRs. Supported on a `role: voice` SDR that
  `scanner.conventional` channels name with `device:`; the scanner, its LO
  offset, data decoders and each call's voice chain all use that rate.
  Config validation rejects it elsewhere, and the pool refuses a radio that
  cannot run the exact rate (the AirspyHF driver now reports the rate it
  snapped to).
- **`p25_band_plan` entries take `slots_per_carrier` (#1273).** Set it to
  2 or 4 to seed a TDMA (Phase 2 voice) channel ID the site never
  announces; its grants then resolve to the right carrier and timeslot and
  route to the Phase 2 voice chain.
- **NXDN48 (6.25 kHz) scan-list channels (#1261).** `mode: nxdn48` on a
  `scanner.conventional` entry decodes the very-narrow NXDN mode many
  radios call "narrow"; `mode: nxdn` stays the 12.5 kHz NXDN96 mode.
- **`wmbus` live progress, `-log` and `help <command>` (#1256).** A live
  run prints a progress line every `-status` (default 30 s) with frames,
  CRC-valid / CRC-failed, access codes and IQ chunks the SDR dropped, and
  warns when it drops any. `-log FILE` appends every telegram and progress
  line as it happens. `gophertrunk help wmbus` (or any subcommand) lists
  its flags.

### Fixed
- **LoRa now uses the real Semtech bit format (#586).** The LoRa decoder's
  whitening, payload CRC, explicit header, Hamming code, interleaver and
  symbol mapping were invented, and the built-in modulator used the same
  invented format, so self-tests passed while no real LoRa radio's frame
  could decode: the header checksum failed on every one. The bit layer now
  follows the air format, including the reduced-rate 4/8 first block that
  carries the header. It is pinned by chip vectors from gr-lora_sdr and
  jkadbear/LoRaPHY (two independent implementations, each validated against
  Semtech radios, which agree on 2,916 random cases). Not yet tested on a
  live off-air frame.
- **D-STAR and System Fusion voice tolerate a real radio's frequency error
  (#1261).** Neither voice receiver corrected the carrier offset: on a
  synthetic stream D-STAR decoded nothing from ~150 Hz off frequency and YSF
  failed from ~200 Hz, while a real radio is routinely a few hundred hertz
  off. Neither had a channel filter either, so a neighbouring channel reached
  the demodulator. Both now run carrier correction and a channel filter
  (±4 kHz D-STAR, ±6.25 kHz YSF); a transmission 400 Hz off with a
  same-power neighbour one channel away went from 0 decoded voice frames to
  41 of 42 (D-STAR) and 35 of 40 (YSF). Not yet confirmed on air.
- **NXDN voice now rejects the neighbouring channel (#1261).** The NXDN
  voice chain had no channel-select filter: at a 2.4 MS/s SDR rate its
  front end barely band-limits, so the FM discriminator saw ±24 kHz around
  a signal only ±2 kHz (NXDN48) or ±5 kHz (NXDN96) wide. On the reporter's
  captures, a same-power neighbour one channel away cut decode to 0
  (NXDN96) and 12 of 56 (NXDN48) voice frames. The receiver now filters at
  ±6.25 kHz (NXDN96) / ±3.5 kHz (NXDN48), chosen automatically from the
  channel's mode.
- **`wmbus -save-frames` no longer stalls a live run (#1256).** Its IQ
  history copied the whole 0.5 s window on every chunk, which on a phone
  is slower than real time: the decoder fell behind, the SDR dropped IQ
  and nothing was saved. It is now a ring buffer.
- **A DMR scan-list channel no longer stops the scan on a repeater's idle
  beacon (#1261).** A keyed but idle DMR repeater held the scanner on its
  channel and opened empty calls, because the squelch judged only carrier
  power. DMR channels now open only on call evidence (a Voice LC Header,
  a PI header or a voice-burst sync), decoded from the channel itself. The
  idle bursts and CSBKs a beacon sends are not counted. The gate works with
  either discriminator polarity.
- **A YSF control channel now publishes grants (#1261).** The control
  channel locked on the frame sync but never granted a call. Its FICH
  decoder modelled a frame layout that no real radio sends, and nothing on
  the live path fed it. It now decodes the real FICH: a header or
  communications frame grants on its DG-ID, a terminator ends the call,
  and individual and data calls are skipped. The made-up decoder is gone.
- **NXDN voice decodes (#1261).** The NXDN voice path searched for a frame
  sync word and frame layout that NXDN doesn't use, and decoded the AMBE+2
  frames with a placeholder bit order, so a real NXDN call never produced
  usable audio. It now follows the real air format (20-bit sync, symbol
  scrambler, LICH, DMR's AMBE+2 layout) and corrects a few hundred Hz of
  carrier offset. Checked against a reporter's NXDN96 and NXDN48
  recordings, which now decode to speech.
- **`wmbus -in` reads a headerless capture's sample rate from its
  `.metadata.json` (#1256).** A `.cu8`/`.raw`/`.bin` recorded by
  `gophertrunk capture` at anything but 1.6 MS/s used to decode at the
  1.6 MS/s default and find no frames (a 30 s capture at 2.8 MS/s reported
  "52.5 s of IQ, 0 frames"). The rate, format and centre frequency now come
  from the sidecar unless given on the command line, and `-sample-rate` is
  accepted as another name for `-rate`.
- **P25 TDMA (Phase 2 voice) channel numbers resolve to the right carrier
  everywhere (#1273).** A Phase 2 control channel now learns its TDMA
  channel IDs (identifier update opcodes 0x73 / 0xF3) instead of
  publishing every grant at 0 Hz, and the network report, the hunt's
  discovered band plan and grant/neighbour frequencies divide a TDMA channel
  number by the slots per carrier, like the decoders do.
- **`wmbus`, `power` and `capture` now say why a local SDR's stream died
  (#1256).** When a USB dongle stopped mid-run they printed only
  `IQ stream ended`; they now add the USB error the driver recorded.
- **rtl_tcp: stopping a stream no longer occasionally hangs for 30 s.**
  A cancel that arrived just before the read timeout was renewed could be
  lost.
- **A DMR direct-mode over on a scan-list channel is now one call (#1261).**
  A simplex DMR radio is on the air for 27.5 ms of every 60 ms frame, and
  the scanner treated each gap as the end of the transmission, so one over
  was saved as a string of 1.5–2.5 s recordings. DMR channels now bridge
  those gaps; the call ends after the radio stops for `hangtime_ms`.
- **RTL-SDR: no more `stream already active` when the scanner changes
  channel (#1261).** Reopening the stream right after closing the last
  one could fail while the old stream was still shutting down; the driver
  now waits for it.
- **Docs: NXDN is the 12.5 kHz NXDN96 mode only (#1261).** The 6.25 kHz
  NXDN48 mode is not decoded; the NXDN page wrongly said it was
  auto-detected.

## [v1.2.9] — 2026-10-15

### Added
- **System Fusion (YSF) channels in the conventional scan list (#1261).**
  `mode: ysf` scans a C4FM repeater or simplex channel and records its
  V/D mode 2 ("DN") voice through the AMBE+2 vocoder. YSF had no voice
  decode at all before: this adds a frame decoder that reads the FICH and
  V/D mode 2 voice channels as MMDVMHost does. V/D mode 1 and Voice Full
  Rate ("VW") calls are recognised but not decoded. Experimental until
  confirmed on air.
- **DMR, NXDN and D-STAR channels in the conventional scan list (#1261).**
  A `scanner.conventional` entry takes `mode: dmr`, `mode: nxdn` or
  `mode: dstar`, so one scanner SDR can hop between analog, P25 and these
  digital conventional channels. Each squelches on in-channel power and
  is decoded by that protocol's existing voice chain. On a DMR repeater
  the channel records the timeslot that carries voice first: the DMR
  chain used to route slots by the grant's talkgroup, which a scan-list
  channel's synthetic ID never matches, so nothing would have recorded.
  NXDN voice decode is still experimental. There is no `mode: ysf` yet:
  System Fusion has no voice decode.
- **The conventional scanner can run on several SDRs at once (#1260).** A
  `scanner.conventional` entry takes `device: "<serial>"`, naming the
  `role: voice` SDR it runs on. Channels naming the same SDR are that
  SDR's scan list, and every SDR scans in parallel with its own hangtime,
  priority rotation and gain, so air-band AM, VHF FM and UHF can each have
  their own dongle and antenna. A named SDR is taken out of the trunking
  voice pool. Channels without `device` run on the shared scanner SDR, as
  before. The Scanner panel and the API show every SDR's channels as one
  list, each row naming its SDR.

### Fixed

- **RTL-SDR on Android (direct USB): dropped IQ chunks at low CPU load
  (#1256).** The reporter's drop counts put each dropped chunk near 1.7k
  samples, not 8k: the phone's USB host completes RTL-SDR reads short, and
  each took a whole entry of the driver's 32-entry delivery queue, so the
  queue held ~30 ms of IQ instead of ~160 ms. The pure-Go driver now packs
  short reads into full chunks whenever the consumer falls behind (no added
  latency while it keeps up), and sizes the queue to 400 ms at the stream
  rate. `capture` reports the mean USB packet size alongside a drop warning.
- **The user guide no longer calls D-STAR scan-list decode verified.**
  Like NXDN, D-STAR voice decode is still unconfirmed on air.

## [v1.2.8] — 2026-10-13

### Added
- **NAC filter and CQPSK demod for P25 conventional scan-list channels
  (#1262).** A `mode: p25` entry in `scanner.conventional` takes
  `nac: "293"` (three hex digits): the scanner decodes the P25 NID on the
  channel itself and opens, or holds, the channel only while frames carry
  that NAC, so another system's P25 traffic on the frequency is skipped
  like a wrong CTCSS tone, and a radio with a different NAC keying up
  mid-call ends the dwell at once. `"F7E"` accepts any NAC but only P25.
  `p25_phase1_demod_mode: cqpsk` selects the linear (LSM) demod for both
  the NAC check and the call's voice decode, as on a trunked system. Both
  are in the config builder.
- **`gophertrunk capture -rtltcp host:port` (#1256).** `capture` can record
  through an rtl_tcp server, such as an rtl_tcp driver app on a phone, like
  `power` and `wmbus` already could. It used to reject the flag, so on a
  phone a capture needed a laptop. `capture` now also notes when fewer
  samples per second arrived than the rate asked for: the capture stops on a
  sample count, so a source that drops samples makes it run long, and the
  delivered rate is how to find the highest rate a phone or dongle sustains.

### Fixed
- **A lost rtl_tcp session is reported, not hidden (#1230, #1256).** When
  the rtl_tcp server closed the connection mid-stream, `power` failed with a
  bare `unexpected EOF`, `wmbus` exited with no message at all, and `capture`
  said only that the stream ended. All three now say the rtl_tcp server
  closed the connection (or stopped sending), after how long and how much
  IQ, and to restart the server or driver app. The rtl_tcp driver also logs
  it as a warning in the daemon. A connection the server accepted without
  sending its header (`read header: i/o timeout`) now explains that rtl_tcp
  serves one client at a time, so another client or an earlier run may still
  hold it.
- **Wideband voice taps no longer drop IQ on a short pause (#1242).** Every
  IQ broker subscriber (wideband voice taps, Signal Lab captures, the scopes)
  had a buffer of 16 *chunks*. That was ~60 ms for an RTL-SDR's 16 KiB
  transfers but only ~2.4 ms for a SoapyRemote stream at 2.4 MS/s, whose
  datagrams carry ~360 samples. Any longer pause in a voice tap's DDC
  goroutine silently cut a hole in the call's IQ. On the reporter's Raspberry
  Pi every captured P25 call was missing 2–3.5 % of its samples in 8–14 ms
  gaps, hitting about a third of the LDUs and garbling the IMBE frames, while
  the control channel decoded cleanly. The buffer is now sized in time:
  400 ms of IQ at the stream rate, the same cushion the SoapyRemote driver
  keeps. A voice tap that still drops logs a `wbvoice: voice tap dropped
  wideband IQ` warning with the chunk count when the call ends; drops used
  to leave no trace.

## [v1.2.7] — 2026-10-12

### Changed
- **`gophertrunk power` FFT is 3–4× faster (#1230).** The sweep now uses a
  radix-2 FFT on `complex64` instead of gonum's `complex128` FFT, writes its
  windowed input straight into the transform's bit-reversed order, and does
  the butterflies in float32 (Go evaluates a `complex64` product in float64,
  and the conversions dominated on 32-bit CPUs). Measured per-sample
  throughput at 256 / 1024 / 8192 points: 32-bit x86 23 / 18 / 14 → 82 /
  74 / 40 MS/s, amd64 32 / 24 / 18 → 93 / 80 / 59 MS/s. On the reporter's
  32-bit phones, which managed ~1.3 MS/s before, each hop should now average
  every sample a 2.4 MS/s dongle delivers. The spectrum reads within 0.01 dB
  of the previous float64 path.

### Added
- **`gophertrunk wmbus -save-frames DIR` (#1256).** Keeps the IQ around each
  decoded telegram, as a small IQ WAV (typically 100–400 KB) plus a
  `.metadata.json` naming the telegram, so an operator can share what a meter
  sent without a whole capture (30 s at 1.6 MS/s is ~96 MB as 8-bit IQ). It works live,
  including through rtl_tcp (where `gophertrunk capture` cannot record), and
  on a capture file, and each snippet replays with `wmbus -in`.
- **Per-channel audio gain on the conventional scanner (#1239).** A
  `scanner.conventional` entry takes `audio_gain_db` (±30 dB, default 0),
  applied to that channel's recovered audio in the recording, the live
  stream and broadcast uploads alike. It balances a mixed scan list: digital
  voice (P25) is levelled by the vocoder's AGC, while analog AM/NFM audio
  follows the transmitter's modulation, so each channel otherwise arrives at
  its own level. Also in the config builder.

### Fixed
- **`voice_iq_debug` sidecars name the radio the voice channel decoded
  (#1242).** The per-call `.metadata.json` took `source_id` from the grant
  alone, so on a site that sets calls up with Group Voice Channel Update –
  Explicit (no source unit) every capture read `"source_id": "0"` while the
  log showed the keyed radio from link control. The first radio the voice
  chain decodes now fills a zero `source_id`, and a new `source_ids` field
  lists every radio heard on the call, in order. P25 Phase 1, P25 Phase 2
  and DMR chains all feed it.

## [v1.2.6] — 2026-10-11

### Added
- **Wireless M-Bus meter decoder: `gophertrunk wmbus` (#1256).** Decodes
  EN 13757-4 telegrams from 868 MHz utility meters (heat cost allocators,
  water, gas, heat and electricity meters; OMS), modes T1 and C1 (frame
  formats A and B), live from a local or rtl_tcp SDR or from a capture file.
  It prints each meter's manufacturer, ID and device type, and the readings
  of unencrypted meters (EN 13757-3 data records). Encrypted meters (OMS
  security modes 5 and 7) show their header and security mode only; there is
  no decryption. Verified against rtl-wmbus's real-air sample captures and
  wmbusmeters' decoded test telegrams. See `docs/wmbus.md`.
- **P25 conventional channels in the scan list (#1239).** A
  `scanner.conventional` entry now takes `mode: p25` for a P25 Phase 1
  conventional channel, such as the national P25 interoperability channels.
  It squelches on in-channel power like an FM channel, and the call is
  decoded by the same P25 Phase 1 voice chain as a trunked call. Any
  talkgroup keyed on the channel is recorded: conventional grants are no
  longer gated on the channel's synthetic talkgroup ID, which no on-air
  link control carries. `tone` and `decoders` are rejected on a P25
  channel. Also selectable from the web Scanner panel's manual tune and
  the config builder.

## [v1.2.5] — 2026-10-10

### Changed
- **`gophertrunk power` explains its bin layout (#1230).** As with rtl_power,
  the `-f` bin size is a maximum, so `-f 88M:108M:10k` gives 9375 Hz bins and
  192 values per CSV line, which read as a bug. When the bins come out narrower
  than requested, the startup banner now shows how they were derived
  (`2400000 S/s ÷ 256 = 9375.0 Hz`, 192 of 256 bins kept after the 25 % crop).
  `docs/power-sweep.md` walks through the same calculation and notes that `-e`
  never cuts a sweep short.

### Security
- **Go toolchain moved to 1.26.9 and `golang.org/x/net` to v0.60.0.** Twelve
  October 2026 Go advisories (GO-2026-6603..6617: HTTP/1 and HTTP/2 request
  desync, an HPACK encoder race, HTTP/2 flow-control and memory issues,
  unbounded Range / MIME header parsing, a crypto/tls ECH check) affect the
  daemon's HTTP API. They are fixed only in Go 1.26.9 / 1.27.2, since Go 1.25
  no longer gets releases. Building from source now needs Go 1.26 or later;
  an older `go` downloads 1.26.9 automatically.

### Fixed
- **P25 Phase 1 recordings lost the first LDU (180 ms) of every over (#1242).**
  The voice path collected 864 dibits, an LDU's length, after every frame
  sync. Each over opens with a 396-dibit header (HDU), so that window swallowed
  the first LDU1's frame sync. LDU1 was lost every time, and the header bits
  went to the vocoder as if they were nine voice frames. A reply that keyed
  up within 180 ms of a terminator lost its header and LDU1 the same way. The
  assembler now reads each frame's NID and frames headers, terminators and
  LDUs at their own on-air lengths.
- **Short weak-signal P25 Phase 1 overs were recorded as pure silence (#1242).**
  The call-start squelch, which mutes the receiver's startup burst until a run
  of stable-pitch voiced frames confirms speech, only gave up after 100 frames
  (2 s). On a weak signal that run never forms, so any over shorter than 2 s
  came out all zeros (`rms=0` in the recorder's `voice audio quality` line).
  The limit is now 30 frames (0.6 s), which still covers the measured 0.15–0.55 s
  startup burst.
- **`gophertrunk power` sweeps overran their interval on a slow CPU (#1230).**
  Each hop waited until it had FFT'd its full share of samples, so on a phone
  whose FFT runs below real time a `-i 30` sweep took about a minute, and the
  terminal filled with a per-second `hunt: decode falling behind real time`
  warning borrowed from the hunt command. Each hop now stops at its share of
  the interval with whatever it averaged (the CSV `samples` column reports
  how many), and `power` prints one note instead of the warning flood.
- **P25 Phase 1 calls set up by an explicit channel update logged no radio ID
  (#1242).** Opcode 0x03 (Group Voice Channel Update – Explicit) carries no
  source unit, so those grants arrive with source 0. The keyed radio is named in
  the voice channel's LDU1 link control, which the Phase 1 voice chain already
  decoded but never published. It now publishes a `call.source` update whenever
  the talker changes, as the DMR and P25 Phase 2 chains do, so the call log,
  live view and recording sidecar carry the radio ID.
- **Recording sidecars reported the call's span as its audio length (#1242).**
  `call_length`, `call_length_ms` and `freqList[].len` in the `.json` sidecar
  were filled from the call's wall-clock span, so a call held open by a long
  hangtime claimed 35 s for a 1.6 s WAV. They now give the length of the audio
  in the file, as trunk-recorder's do; `start_time` / `stop_time` still give
  the span.
- **A `voice_hangtime_ms` longer than `call_timeout_ms` never took effect
  (#1242).** The engine's inactivity watchdog (30 s by default) ended held calls
  first. The daemon now raises the watchdog to the hangtime plus 5 s and logs a
  warning when it does.

## [v1.2.4] — 2026-10-06

### Fixed
- **P25 explicit-channel voice updates were followed to the band plan's base
  frequency (#1242).** Opcode 0x03 (Group Voice Channel Update – Explicit)
  was decoded with the group voice grant's layout, so the channel was read
  from the reserved byte: every explicit update resolved to channel ID 0 and a
  near-zero channel number (450.000 MHz on the reporter's UHF site) with a
  garbage talkgroup and source, and the call timed out on an empty carrier. It
  now reads the downlink channel and group at their real positions (SDRTrunk /
  OP25 layout); the update carries no source unit.
- **The Termux builds died on start-up with `SIGSYS: bad system call` (#1230).**
  They were Linux binaries, and Android's app sandbox kills a process that
  makes the `faccessat2` system call, which Go's Linux build uses whenever it
  looks up an installed program. The clipboard library does that at start-up
  for `termux-clipboard-set`, so any phone with the Termux:API package crashed
  before `version` printed. The `termux-arm64` / `termux-armv7` tarballs are
  now built as native Android executables (`GOOS=android`, linked with the
  Android NDK, Android 5.0 or later), where Go never makes that call. Host
  names should now resolve too, through Android's own resolver.
  `make termux-build` needs `ANDROID_NDK_HOME`, and `scripts/check-android.sh`
  fails CI and the release if a Termux binary is not an Android executable or
  links the `faccessat2` call.

## [v1.2.3] — 2026-10-03

### Added
- **`gophertrunk power`: an rtl_power-style sweep logger that also works
  over rtl_tcp (#1230).** It steps a local SDR, or a dongle behind an rtl_tcp
  server, across `-f lower:upper:bin` and writes the averaged power spectrum
  in rtl_power's CSV layout (`date, time, Hz low, Hz high, Hz step, samples,
  dB…`), so rtl_power tooling reads it unchanged. It supports rtl_power's
  `-i` / `-e` / `-1`. See docs/power-sweep.md.
- **Android / Termux builds (#1230).** Releases now include static
  `termux-arm64` and `termux-armv7` tarballs (`make termux-build`). The
  regular Linux binary links glibc's `libdl` to load ALSA for live audio, so
  it cannot start on Android. The Termux build uses `-tags nolibasound` and
  CI checks that it stays statically linked. See docs/termux.md.
- **Per-channel gain on the conventional scanner (#1239).**
  `scanner.conventional[].gain` (`"auto"` or tenths of a dB, like
  `sdr.devices[].gain`) is written to the scanner SDR before the channel is
  tuned, so a mixed scan list (VHF FM, air-band AM, UHF) can give each channel
  the gain it needs. A channel without one runs at the device's configured
  gain. If no channel sets a gain, the scanner never touches it.

### Fixed
- **Conventional scanner: FM squelch now measures the channel, not the SDR's
  whole span (#1239).** `squelch_dbfs` was compared against the RMS power of
  the entire span (2.4 MHz on an RTL-SDR), so any other carrier in the span,
  or the noise floor an auto-gain tuner holds near full scale, kept
  "carrier present" true on every channel. Untoned channels then opened calls
  on empty air, and toned channels were gated by the CTCSS/DCS detector alone
  instead of carrier AND tone. The squelch now reads the channel's power
  through the same ±8 kHz channel filter the tone detectors use. A real
  on-channel signal reads the same level as before, so existing thresholds
  keep their meaning; only signal outside the channel stops counting.

## [v1.2.2] — 2026-10-03

### Added
- **`replay -key` and `replay -format disc`: check an encrypted recording
  offline through the daemon's own voice path, with the release binary
  (#1187).** `-key ALG:KEYID:HEXKEY` (repeatable; `rc4` for DMR Enhanced
  Privacy, `adp` for P25 ADP) gives `replay -record-voice` / `-audio-out` the
  same decryption keys `trunking.systems[].encryption_keys` gives the daemon,
  so an encrypted call records as clear audio. `replay` records only calls it
  can grant: a conventional DMR recording grants itself, but a P25 call needs
  its control channel in the capture. `-format disc` reads a
  DSD-style discriminator-audio recording (mono or stereo WAV, 8/16-bit or
  float, or 16-bit mono FLAC; `-disc-dev` sets the full-scale deviation) and
  prints whether it looks like a real discriminator tap. Pinned by an
  end-to-end test that carries the #1187 reporter's real on-air ciphertext
  through `replay`: all 54 frames record as the clear speech with the key, and
  as the untouched ciphertext without it.
- **Competitive feature assessment + the gap series it drove.** `docs/competitive-feature-assessment.md`
  catalogs SDRTrunk, Trunk Recorder, OP25, DSD-FME / dsd-neo, DSDPlus, Unitrunker,
  Uniden / Whistler scanner firmware, the call-sharing ecosystem and general SDR apps
  across scanning, trunking, audio, recording and encryption, maps GopherTrunk's gaps
  and lists what is still open with its blocker. The items below closed the tractable gaps.
- **P25 DES-OFB, Triple-DES and AES-128/256 voice decryption with operator keys.**
  `encryption_keys` accepts `algorithm: des | tdes | aes` (the key length selects the
  variant); the Phase 1 voice chain descrambles with OP25's on-air layout (one cipher
  block discarded, then ADP's frame mapping) and the TIA LFSR MI→IV expansion. Reference-
  pinned, not capture-pinned — a DES/AES capture through `TestP25ADPReplay` is the gate.
- **`recordings.mute_encrypted`** records and streams silence for an encrypted call no
  configured key decrypts (what every hardware scanner, SDRTrunk, trunk-recorder and
  DSD-FME do) instead of the vocoder's rendering of ciphertext; sidecars keep the
  ciphertext, the call is logged / uploaded as before, `muted_frames` is logged.
- **Alerts (`alerts:`).** Rules watch bus events (call.start / end / complete, grant,
  tone.alert, cc.locked / lost, affiliation, registration, patch, call.encryption,
  talker.alias, location, the new unit-signalling kinds, call.transcript) filtered by
  system / talkgroup / radio / emergency / encrypted / tone profile / duration / keywords
  with a cooldown and an optional Go-template message, and deliver to **Discord, Slack,
  ntfy, Pushover, Telegram, Gotify, a generic webhook, a local command or an MQTT broker**
  (dependency-free MQTT 3.1.1 publisher; `mirror_events: true` publishes every bus event
  to `<prefix>/events/<kind>`). Recordings attach on Discord / Telegram / webhook.
  `GET /api/v1/alerts`, `POST /api/v1/alerts/test/{channel}`. See docs/alerts.md.
- **Talkgroup hold and timed avoid.** `POST/DELETE /api/v1/scanner/hold` pins following to
  one talkgroup; `POST/DELETE /api/v1/talkgroups/{id}/avoid` locks one out for a duration
  (default 30 min). Emergency grants still pass; a held talkgroup bypasses list mode.
  Shown / controlled on the Scanner and Talkgroups web panels and from the TUI Talkgroups
  panel (`h` hold / release, `a` avoid 30 min / clear).
- **Conventional scanner lockouts persist across restarts** (keyed by frequency in the
  `conv_lockouts` table, so re-ordering the scan list cannot lock out the wrong channel)
  whenever `storage.path` is set; without storage they stay runtime-only as before.
- **Conventional priority scan.** `scanner.priority_interleave: N` revisits the next
  channel carrying a `priority` after every N ordinary channels, so priority channels are
  sampled several times per lap the way a hardware scanner's priority check does.
- **Alerts & transcription status card** on the web Dashboard, with a per-channel Test
  button (`POST /api/v1/alerts/test/{channel}`); alert messages resolve `{{source_alias}}`
  from the RID catalogue (template field `.SourceAlpha` / `.SourceLabel`).
- **P25 unit signalling decoded into events:** `unit.status`, `unit.message`, `call.alert`,
  `unit.ack`, `unit.queued`, `unit.deny` (with the TIA reason tables), `unit.function`
  (radio check / inhibit / uninhibit / detach + acks, regroup) and `unit.monitor`, from
  TSBKs 0x18 / 0x1C / 0x1F / 0x20 / 0x21 / 0x27 / 0x24 / 0x1D, layouts pinned against
  SDRTrunk's field positions. CC Activity rows, Dashboard summaries, alertable.
- **Transcription (`transcription:`).** Finished recordings are converted to 16 kHz WAV and
  posted to any OpenAI-compatible Whisper endpoint (OpenAI, whisper.cpp server,
  faster-whisper / Speaches, LocalAI); the text is stored on the call, shown in History,
  matched by the search, exported in the CSV, published as `call.transcript` and usable
  as alert `keywords`. `GET /api/v1/transcription`. See docs/transcription.md.
- **Call history search and export.** `GET /api/v1/calls/history` gains `q` (alias /
  system / protocol / transcript substring, exact TG / RID when numeric), `protocol`,
  `encrypted=` / `emergency=` and `format=csv`; the History panel gains a search box,
  from / to range, flag select and a CSV export; rows carry `priority`.
- **Playback speed** (0.75–2×, remembered) on the recording player.
- **`GET /api/v1/patches`** serves the live patch / supergroup table (with system + protocol).
- **Motorola P25 talker aliases decode to the radio's real display name
  (#773).** The proprietary per-byte alias cipher was recovered by clean-room
  reverse engineering and enabled (`CipherVerified = true`) in v1.0.8 (#1123)
  but never announced here: it reproduces a held-out reference set
  byte-for-byte (1242/1242 characters) and decodes the real #376 capture
  (RID 200062) to "CRIO 0062" with a valid CRC-16/GSM. Nothing to configure —
  the name appears in the **Radio IDs** panel's *Talker alias* column, on
  `GET /api/v1/rids`, and as the `talker.alias` event, on every path that
  follows a Phase 2 call (voice receivers, wideband `voice_taps`, and the
  `signalling_taps` harvester) and on the Phase 1 LC / vendor-TSBK carriers.
  New operator guide: docs/talker-alias.md.
- **ACARS decoding on conventional-scanner AM channels (#1231).** A
  `scanner.conventional` entry with `mode: am` and `decoders: [acars]`
  decodes the VHF air-band aircraft data link (131.550 / 131.525 /
  130.025 MHz …): 2400 bit/s MSK on an AM carrier, demodulated coherently,
  with odd-parity / block-check error repair. Blocks land in a new
  `acars_log` table, `GET /api/v1/acars/messages`, an **ACARS** web panel and
  the `acars.message` event, tagged with the channel frequency. The scanner
  holds the channel up to 1 s while a block is being framed. Verified
  against acarsdec in both directions: GopherTrunk decodes all seven
  real-air messages in acarsdec's test recording to the same fields, and
  acarsdec decodes GopherTrunk's synthesised blocks. Not yet confirmed on a
  live scanner run. See docs/acars.md.

### Fixed
- **`replay -record-voice` lost the start of every call, and whole short
  calls (#1187).** The decode runs far faster than real time, and every IQ
  chunk decoded between the grant and the voice chain subscribing was
  dropped. That window held the headers, the DMR Privacy Indicator header
  that names the key, and the first P25 LDUs, and on a short over the whole
  call. The replay voice source now keeps a 1 s pre-roll for each new chain
  and, once a grant is decoded, holds the decode until a chain is listening.
- **A data race between a recording call and the engine watchdog.**
  `VoicePool.Active()` handed out the pool's live call entries, so the
  watchdog and the REST/gRPC active-calls views read `LastHeardAt` and the
  signal fields with no lock while the voice chain updated them on every
  frame. It now returns copies. Found by the race detector on the #1187
  replay test.
- **Retention now sweeps the per-call sidecars** (`.json`, `.imb`, `.amb`, `.mp3`) with the
  audio they describe; they used to outlive it and pile up.
- **The per-call JSON sidecar carries `algorithm_id` / `key_id`** on encrypted calls.
- **The cryptolab AES keystream used a left-justified MI as the IV**; it is now the TIA
  LFSR expansion (MI ‖ LFSR64(MI)) OP25 and DSD-FME use on air.
- **Motorola talker-alias fragments are now read at their fixed on-air
  lengths, so the alias decodes on the LIVE path, not just in fixtures
  (#773).** A Phase 2 MAC PDU after FEC removal is 144 bits (18 bytes), one
  byte longer than the SDRTrunk MSG dumps the unit tests were built from, and
  the alias parsers took the fragment as "everything to the end of the
  payload". Live, that appended a trailing byte to the header fragment and to
  every data fragment; each landed mid-stream and shifted the cipher region,
  so the radio ID still parsed (it leads the header fragment) while the name
  decoded to garbage and was dropped — the reporter's exact "RID resolves,
  Talker Alias: —" symptom. Fragments are now sliced to the header's 64 bits
  and each data block's 100 bits (the structural constants SDRTrunk's
  assembler uses). Pinned failing-first by
  `TestMotorolaAliasAssemblerDecodesFromLiveLengthPDUs` and an end-to-end
  dispatcher test that carries the real #376 PDUs on 144-bit sub-frames.
- **RadioReference sites CSVs (`trs_sites_<id>.csv`) now import (#849).**
  The importer used to reject them, first with an opaque "data at line 1
  before any # Section marker" error and later with a "can't import
  directly yet" message. It now reads the site table: RFSS, site number
  (decimal, or hex), description, county, and every frequency. The export
  names only the first frequency column and spills the rest into unnamed
  trailing cells, and all of them are read, with `c`-suffixed entries as
  control channels. Pinned against the reporter's own 75-site export.
  Also fixed: a native RadioReference CSV uploaded through the web
  importer was named after its tempfile (`gophertrunk-import-<n>`); it now
  takes the uploaded file's name.
- **AM (air band) channels recorded thin, distorted audio when the carrier
  sat a few kHz off the configured frequency (#1219).** The AM chain's
  ±4.5 kHz channel filter was centred on the tuned frequency, so a carrier
  off by the SDR's ppm error, the transmitter's tolerance, or a mis-entered
  frequency kept its carrier but lost the far sideband: the envelope
  detector then saw carrier + one sideband, and audio above ~1 kHz came out
  at half level with distortion. The reporter's first on-air captures
  (tuned 123.453 MHz) carry the carrier at −3315 Hz; the transmitter was
  really at ≈123.4497 MHz, so 123.450 was the right setting and GopherTrunk
  itself shifts nothing. The chain now finds the carrier (FFT peak within
  ±4.5 kHz, the same window the AM squelch opens on) and mixes it to DC
  before the channel filter, and logs `carrier_offset_hz` at call end when
  it is ≥ 1 kHz so the operator can correct `frequency_hz` / `sdr.ppm`. On
  both captures the as-captured decode now matches a re-centred decode
  (audio correlation 1.000 / 0.999, was 0.954 / 0.886). Replay harness:
  `GT_AM_IQ=<voice .cs16> go test ./internal/voice/composer -run
  TestAMCaptureReplay -v`.
- **MDC1200 never decoded a real radio — the receiver read the tones as
  the data (#1220).** MDC1200 is XOR-precoded MSK: the radio sends one
  cycle of 1200 Hz when a data bit equals the previous one and 1.5 cycles
  of 1800 Hz when it changed, so the data stream is the running XOR of the
  tone decisions. The front end sliced the tone sequence straight into the
  sync hunt as if the line code were plain NRZ, and its own tests encoded
  the same way, so every synthetic round-trip was green while the 40-bit
  sync word could never match on air. The first on-air run (a Kenwood lab
  decoding FleetSync through the identical DSP chain) showed it: FleetSync
  8/8, MDC1200 "never locked". The tone decision now feeds a running XOR
  (and slices at a fixed zero threshold, the FleetSync lesson), the format
  is pinned literal-for-literal against the reference MDC1200 encoder
  (26-byte burst layout and 208-bit tone sequences for two packets), and
  audio the reference encoder produced decodes through the production
  chain (`internal/radio/mdc1200/afsk/testdata`). Both the dedicated
  `mdc1200.channels` path and the scanner-channel `decoders: [mdc1200]`
  path share the fix. New `TestMDC1200Replay` (`GT_MDC1200_IQ`) replays a
  capture through the production front end. **On-air verified 28 Sep:**
  the reporter's live run decoded eleven PTT ID bursts (start and end,
  unit 0x1777, narrow and wide FM) on a scanner-channel decoder, and a
  channelized slice of their IQ recording is now the committed real-air
  regression (`internal/radio/mdc1200/afsk/testdata`).

## [v1.2.1] — 2026-09-27

### Added
- **AM on the conventional scanner, for the VHF air band (#1219).**
  `mode: am` on a `scanner.conventional` entry (and in the manual-tune
  VFO) demodulates double-sideband AM. The detector divides the
  envelope by the tracked carrier level, so it outputs the modulation
  depth: the carrier is the gain reference, and a weak and a strong
  station record at the same level. The chain uses a ±4.5 kHz channel
  filter (rejecting an 8.33 kHz neighbour by ~68 dB in the test) and a
  3 kHz voice low-pass, and skips FM de-emphasis and the FM equalizer.
  AM channels squelch on the carrier's **carrier-to-noise ratio**
  measured from the channel's own spectrum (`squelch_cn_db`, default
  12 dB; noise alone reads ~3–7 dB), never on absolute dBFS, so a gain
  change doesn't move it. `squelch_dbfs` is ignored on AM channels.
  The Config Builder offers the mode and the C/N field. Still needs an
  on-air test.

- **MDC1200 and FleetSync decode on `scanner.conventional` channels — no
  dedicated SDR needed (#1220).** A scan-list entry can now name the data
  decoders to run on its own IQ: `decoders: [mdc1200, fleetsync]`. Bursts
  land in the same logs, REST endpoints and web panels as the
  `mdc1200.channels` / `fleetsync.channels` receivers, stamped with the
  scanner's SDR serial and the channel frequency. The scanner decimates to
  one ~48 kHz channel behind a channel filter before the decoder sees it:
  fed the raw 2.4 MS/s stream, the FM discriminator is swamped by the whole
  band's noise (measured on the #1184 real-air FleetSync slices with
  band-wide noise: 0/2 bursts raw, 2/2 through the channel front end). A
  decoder that has heard a sync word holds the channel until the burst is
  framed, so the scanner neither hops away nor ends the call on hangtime
  mid-burst. The dedicated-SDR sections are unchanged. MDC1200 bursts now
  also carry `serial` / `frequency_hz` (new `mdc1200_log` columns, migrated
  in place; a Channel column on the `/mdc1200` panel). Config builder field:
  "Data decoders". Still needs an on-air test.

### Changed
- **DCS gates now open only on the configured polarity — new
  `tone.dcs_polarity` (#1184, on-air follow-up).** The reporter's Kenwood
  NX-300/NX-5000 run pinned the convention the detector was logging for:
  a radio set to **D025N** reads `nrz_inverted=false`, **D025I** reads
  `nrz_inverted=true`. So a DCS channel now accepts `normal` (the default —
  the radio's N setting), `inverted` (I) or `both` (the previous behaviour).
  A plain `dcs_code: "023"` gate therefore no longer opens for a radio set to
  023I, nor for 047N (the same bit pattern on air). 023N and 047I remain one
  bit pattern, so a 023 gate still opens on 047I — no receiver can tell them
  apart. If the configured code is heard in the other polarity the gate stays
  shut and the scanner logs one `conv: DCS code heard with the opposite
  polarity` WARN per channel naming the fix. **Upgrade note:** a channel whose
  radios transmit the inverted code needs `dcs_polarity: inverted` (or `both`).
  The config builder has a DCS polarity selector.

### Fixed
- **CTCSS tones open on the right tone, narrowband radios open the gate, and
  DCS squelch now detects codes (#1184, on-air follow-up).** Three defects in
  the conventional scanner's tone gates:
  - *Wrong tone.* The Goertzel bin was rounded to a 5 Hz grid, so the
    "162.2 Hz" bin was really 160 Hz: the reporter's 162.2 Hz gate stayed shut
    on its own tone and opened on 159.8 Hz, and 19 pairs of adjacent EIA tones
    cross-opened. Bins are now evaluated at the exact frequency, the block is
    250 ms (4 Hz resolution), and the adjacent EIA tones are reverse bins, so a
    transmission on the next tone up or down the table can't open the gate.
  - *Narrowband FM never opened.* The fixed magnitude threshold needed ~540 Hz
    of tone deviation; an NFM radio sends ~350 Hz. The threshold is now derived
    from a 100 Hz minimum deviation. On the reporter's captures the 100 Hz tone
    is now detected in 100% of chunks (was 81%); no other tone opens on it and
    none opens on the tone-free transmission.
  - *DCS never matched a real radio.* The codeword put the code in the high
    bits with an invented "100" trailer and read bits in the wrong order, and
    the test synthesizer transmitted the same invented layout, so every unit
    test passed. The codeword is now built in on-air order and pinned against
    the published DCS parity equations for all 512 codes (023 = 0x763813). The
    detector now uses the CTCSS channelized front end, slices at the midpoint
    of the recent high and low (a carrier offset used to pin every bit), and
    integrates at four bit-clock phases. Both polarities still match; the new
    `conv: DCS gate opened` line reports which one did.
  Tone-gated channels now dwell at least 350 ms (CTCSS) / 600 ms (DCS) so the
  detector can report.

## [v1.2.0] — 2026-09-24

### Fixed
- **Conventional-scanner CTCSS tone squelch now detects tones (#1184).** On air
  the tone gate never opened on any configured CTCSS tone. The detector's
  magnitude threshold was calibrated in radians-per-sample at 48 kHz, but the
  scanner feeds it the SDR's full 2.4 MS/s stream, where the same deviation
  reads 50x smaller: a real tone (a few hundred Hz of deviation) sat ~3000x
  below the threshold, and the discriminator also saw the whole unfiltered
  band. The detector now decimates to ~48 kHz behind an anti-alias filter,
  band-limits to ±8 kHz, and normalises the discriminator to the calibration
  rate. On the reporter's 447.100 MHz captures: 100 Hz tone detected in 81% of
  chunks on the Radtel and 81% on the NX-300 (0% before; the misses are the
  first 200 ms Goertzel block and the gaps around each keyup), adjacent codes
  94.8/103.5/107.2 Hz and the tone-free transmission stay closed. Pinned
  failing-first by `TestCTCSSDetectsRealAirToneAtSDRRate` against real-air
  slices of those captures.
- **`sdr list --probe` on Windows now retries a transient bring-up timeout
  instead of giving up on the first pass (#1200).** The probe fast path was made
  a single pass with no device reset for #1135, because on macOS (and usbdevfs)
  a reset re-enumerates the device and disturbs sibling dongles on the same
  controller. A WinUSB reset only re-opens this process's handle, so that hazard
  does not exist on Windows, yet the probe still reported the reporter's
  intermittent first-write `WinUsb_ControlTransfer` timeout (USB_SYSCTL,
  block=1 addr=0x2000) with no retry, while the daemon Open recovers the same
  transient. Transports now declare a local reset (`usb.LocalResetter`, WinUSB
  only), and `--probe` gets a 3-pass reset+retry budget on them, sized to fit the
  5 s per-device probe deadline; macOS/Linux keep the #1135 single pass. Pinned
  failing-first by `TestOpenDeviceAttempts_ProbeRetriesTimeoutOnLocalResetTransport`.
  This does not explain why the dongles time out in the first place, or the
  capture/daemon failures that survive the full reset envelope; that needs
  the reporter's v1.1.9 traces.
- **Conventional-scanner analog FM: the "high-pitched noise / tone" on an
  on-frequency signal is gone — the scanner now tunes its SDR off-channel and
  mixes back (#1184).** The scanner tuned the LO exactly onto the channel, so the
  front end's DC spur, I/Q image and — on an overloaded 8-bit ADC — the per-axis
  clipping products all landed inside the FM channel. Clipping I and Q
  independently squares the constellation, and the discriminator turns that into
  a tone at 4× the residual carrier offset: the reporter's Kenwood captures are
  pinned to the ADC rail and carry a tone 18–25 dB above the voice floor at
  exactly 4× each file's offset (NX-5000 δ≈−420 Hz → 1676 Hz, NX-300 δ≈−850 Hz →
  3381 Hz), and their bench test showed the same thing from the other side (an
  on-channel carrier noisy, the same carrier ±3.25 kHz off clean). The scanner's
  front end now places the LO below the channel and NCO-mixes the stream back for
  both the squelch/tone detectors and the FM voice chain, at an offset searched so
  no DC-spur, image or clipping product (up to 25th order, aliased mod the sample
  rate) lands on the channel — 518 kHz at 2.4 MS/s. `sample_rate/4` (the
  `dc_avoid` default) is deliberately NOT used: its 3rd-order clipping product
  aliases exactly onto the channel. New `scanner.lo_offset_hz` (0 = auto, > 0 =
  pin, < 0 = legacy on-channel). The scanner also WARNs when its IQ is pinned to
  the ADC rail (`conv: front end overloaded`), since offset tuning hides the
  artefact but a clipped front end still loses weak signals — reduce gain.
  Pinned by `TestConvScannerOffsetTuningRemovesClippingWhistle` (simulated
  clipped front end: on-channel SINAD 0.5 dB / fs/4 0.5 dB / auto offset 56 dB).

## [v1.1.9] — 2026-09-23

### Added
- **The daemon now logs which config file backs the run, in the structured log
  (#1184).** A reporter updated to the latest build and lost all analog-scanner
  audio — "a continuous saw-wave tone, squelch stuck open on every frequency" —
  right after v1.1.8 broadened config auto-discovery to the lowercase
  `~/.config/gophertrunk/` path (#836). A daemon silently running built-in
  defaults, or a *different* config file than intended, produces exactly that
  (a wide-open default squelch records demodulated noise) with no other symptom,
  and the only note of the resolved path was an `stderr` line printed before the
  logger exists — so it never reached `debug.log`. Startup now emits
  `config: source path=… origin=flag|env|discovered` through the logger; a
  `config: no config file found — running built-in defaults` WARN when none is
  discovered; and, when config files exist in more than one candidate directory,
  a `config: multiple config files found; … ignoring the others` WARN naming the
  ignored files — the ambiguity a broadened search order can silently resolve the
  wrong way. Pinned by `TestConfigFilesElsewhere_ReportsIgnoredConfigs` and
  `TestConfigFilesElsewhere_SingleConfig`. (Investigation note: all six of the
  reporter's on-air captures decode cleanly through the current analog-FM voice
  chain at every bandwidth setting, so the audio DSP is not the regression — this
  is the diagnostic to pinpoint the config the daemon actually loaded.)
- **Selectable analog-FM channel bandwidth (`recordings.fm_channel_bandwidth_hz`,
  #1184).** On the reporter's three-radio follow-up, a tightly-deviated Kenwood
  NFM signal still recorded with audible noise/artifacts the de-emphasis and
  high-pass fixes did not remove, and they asked for the 5.0–12.5 kHz channel-
  bandwidth control SDR#/SDR++ expose. The analog-FM chain's decimating front end
  runs at the SDR rate (~2.4 MS/s), where an 81-tap FIR has a ~100 kHz transition
  and cannot separate a 12.5 kHz channel from its neighbour, so channel selection
  was effectively 25 kHz-wide. This adds an optional channel-select complex
  low-pass at the 48 kHz intermediate rate (where a short FIR is sharp), sized to
  ±half the configured total width — the SDR# convention, so `12500` selects a
  12.5 kHz NFM channel (±6.25 kHz) and `25000` a 25 kHz wideband channel. It runs
  right before the discriminator, rejecting the adjacent-channel FM energy and
  out-of-channel noise a wide filter passes. `0` (the default) builds no filter,
  leaving the chain byte-for-byte unchanged; the range is 2500..50000. Digital
  voice protocols size their own channel-select filter and are unaffected. Pinned
  by `TestFMChannelFilterSelectivity` (a +12.5 kHz adjacent tone is rejected while
  a +2 kHz in-channel tone passes), `TestResolveFMChannelBandwidth` and
  `TestValidateFMChannelBandwidth`; still awaiting the reporter's on-air listening
  confirmation on the Kenwood radios.

## [v1.1.8] — 2026-09-20

### Fixed
- **Config auto-discovery now finds the documented `~/.config/gophertrunk/`
  (lowercase) path (#836).** The install docs (install-linux.md, install-macos.md,
  downloads.md) tell operators to create `~/.config/gophertrunk/config.yaml`, but
  discovery only scanned the CamelCase `<UserConfigDir>/GopherTrunk` that
  `os.UserConfigDir()` yields. On a case-sensitive filesystem the documented
  lowercase directory was never scanned, so the daemon fell through to the cwd
  fallback — it only picked up the config when run from that directory (the
  reporter's "works best if you cd there first"). `candidateDirs` now also scans
  `<UserConfigDir>/gophertrunk` and, so the macOS docs' `~/.config/gophertrunk`
  is covered where `UserConfigDir` is `~/Library/Application Support`, an explicit
  `$HOME/.config/gophertrunk`; duplicate paths are collapsed. Pinned by
  `TestDiscover_LowercaseXDGDir` / `TestCandidateDirs_NoDuplicates`.
- **Conventional-scanner / analog-FM voice recordings now de-emphasize and
  band-limit their audio (#1184).** The analog-FM voice chain demodulated the
  discriminator straight to PCM with no de-emphasis and no anti-alias low-pass:
  FM transmitters pre-emphasize treble for SNR, so the recovered audio was harsh
  and hissy at full quieting, and decimating 48 kHz → 8 kHz with no low-pass
  folded high-frequency FM noise back into the voice band. The composer already
  had both stages as opt-in features, but the daemon never wired them and there
  was no config knob (the survey analog path did it correctly). They now default
  ON — de-emphasis at 75 µs (North America) plus a 3400 Hz audio low-pass — and
  are tunable via `recordings.fm_deemphasis` (`us`/`eu`/`off`) and
  `recordings.fm_audio_lowpass_hz`. Digital-voice protocols decode through their
  vocoders and are unaffected. Pinned by `TestResolveFMDeEmphasis` /
  `TestResolveFMAudioLPF`; still awaiting the reporter's on-air listening
  confirmation.
- **Analog-FM voice recordings now high-pass the audio to strip the DC bias and
  the sub-audible squelch tone the de-emphasis fix left audible (#1184).** On the
  reporter's follow-up capture (447.100 MHz, 2.4 MS/s cs16), the de-emphasized
  audio carried a low hum: a residual carrier-tuning offset becomes a constant DC
  out of the FM discriminator, and the CTCSS/DCS sub-audible squelch tones
  (67–250 Hz — the capture has a ~241.8 Hz tone at 3.3× a voice bin) ride under
  the voice. De-emphasis is a low-pass, so it *boosts* both — which is why the hum
  became noticeable only after that fix. The chain now runs a post-demod audio
  high-pass (a 4th-order Butterworth cascade at 300 Hz, before de-emphasis) — the
  same stage rtl_tcp / SDR# / openwebrx apply. On the capture it zeroes the DC and
  drops the 241.8 Hz tone from 3.3× to 0.8× a voice bin (below voice). Defaults ON
  at 300 Hz, tunable/disable-able via `recordings.fm_audio_highpass_hz`. Pinned by
  `TestResolveFMAudioHPF`, `filter.TestProcessFloat32*` and the end-to-end
  `TestComposerFMChainHighPassRemovesDC`; still awaiting the reporter's on-air
  listening confirmation.

## [v1.1.7] — 2026-09-17

### Fixed
- **FC0013 tuners on RTL2832U dongles are now detected (#1200).** The chip-ID
  probe did a bare `I2CRead` of the tuner, which returns whatever register the
  bus currently has selected (the reporter's device answered `0x02`), instead of
  selecting the ID register `0x00` first — so a genuine FC0013 (ID `0xA3`) never
  matched and `sdr list --probe` reported "no supported tuner detected".
  `detectFC0013` now reads via `I2CReadReg(0xC6, 0x00)` (write the register
  pointer, then read — osmocom's `fc0013_readreg`). Pinned failing-first by
  `TestDetectFC0013SelectsChipIDRegister`.

## [v1.1.6] — 2026-09-16

### Fixed
- **FleetSync on air is confirmed (#1184), and the two defects the live run
  exposed are fixed.** With a `fleetsync` channel on one RTL-SDR and the
  conventional scanner on another, the reporter's v1.1.5 daemon logged
  `fleetsync: SetCenterFreq failed … broken pipe` once and never ran the
  receiver, while the scanner opened a synthetic call on a silent channel
  that only ended at Ctrl-C (`reason=error`). (1) The single-channel
  decoders (MDC1200, FleetSync) abandoned their receiver for the daemon's
  lifetime on ONE failed tune or stream open; `runSingleChannelDecoder`
  now retries tune, open and a decoder that stops (a dead pump) with
  backoff (500 ms doubling to 30 s) — an RTL-SDR control-pipe stall on
  the first PLL write recovers a moment later. (2) A scanner dwell whose
  IQ stream stopped delivering chunks could never end: hangtime counts
  silent chunks that never arrive and the watchdog was touched from a
  timer. `scanner.StreamStallTimeout` (default 3 s) now ends such a dwell
  with `EndReasonError`, logs `conv: IQ stream stalled during dwell`, and
  the scanner re-tunes and re-opens the stream. Also: FleetSync messages
  now carry the decoding channel (`serial`, `frequency_hz`) through the
  bus, the `fleetsync_log` table (migrated in place), the REST rows and a
  new Channel column on the `/fleetsync` panel, so an operator with
  several channels can tell which produced an ID; and the diagnostics
  banner names each dongle's enumeration index (`rtlsdr[0]` / `[1]`)
  instead of `[0]` twice. Pinned by `TestConvScannerStalledStreamEndsDwell`
  and `TestTuneWithRetryRecoversFromStartupStall` (both fail on the old
  code). What made the two dongles stall at the same instant is not yet
  root-caused; the reporter's full start-up log is the next instrument.
- **RadioReference verify reported `premium: false` on an active Premium
  account, and the state picker called an operation the WSDL does not define
  (#1197).** The live service reports `subExpireDate` as a US-style
  `03-02-2027` (MM-DD-YYYY); `subscriptionActive` only tried ISO layouts, so
  a future expiry read as "no active premium subscription" while the same
  response echoed the date. The dashed US layout (and a DD-MM fallback when
  the first field cannot be a month) now parses. Separately, `GET /api/v1/config/rr/states` called
  `getStateList`, which the RadioReference WSDL has never defined (the
  reporter's `Operation 'getStateList' is not defined in the WSDL` 502); states
  now come from `getCountryInfo`'s `stateList` (United States by default,
  `?country=<coid>` for others). While pinning that against the service's real
  response shape, every list walker (`trsList`, `countyList`, `stateList`,
  `siteList`, `siteFreq`, `tgList`) turned out to read only the FIRST entry of
  a SOAP-encoded array (`<list><item/><item/></list>` — the PHP SoapServer
  shape) because the fixtures modelled one wrapper per entry; `listEntries`
  now walks the `<item>` children, so a county/zip search lists every
  system rather than one. Failing-first: `TestVerifyCredentials_USDateFormat`
  (the reporter's literal response), `TestGetStateList_UsesGetCountryInfo`,
  `TestGetCountyInfo_SOAPEncodedArray`, `TestGetCountyList_SOAPEncodedArray`.
- **DMR Enhanced Privacy (RC4) is capture-verified — and decodes (#1187).**
  The reporter's two known-key discriminator captures (key IDs 11 and 22,
  simplex, colour code 2, TG 582743) now decode to speech through
  `TestDMREnhancedPrivacyReplay` (b0 continuity 0.77 / 0.74; ciphertext
  sits at ~0.15). The keystream construction shipped in #1189 was right;
  two things on our side hid it. (1) **The embedded IV a voice superframe
  carries is the NEXT superframe's Message Indicator** — the P25
  Encryption Sync convention, and the order DSD-FME applies — but
  `EPTracker` applied it to the superframe carrying it, so every superframe
  after the first decoded on the wrong MI. The tracker now decodes each
  superframe on what it already knew (PI header, previous IV, or the LFSR
  prediction) and lets a verified IV steer the next; a late entrant with
  no header decrypts its first superframe by rewinding the LFSR one step
  (`dmrvoice.RewindMI`). (2) The replay harness sliced voice with the
  back-to-back single-slot decoder, which on a simplex handheld (one burst
  per 60 ms) reads bursts B–F out of the inter-burst gaps — the same
  defect #1192 fixed in production — so the frames looked scrambled
  *through* their FEC; the harness now defaults to the cadence-detecting
  decoder (`GT_DMR_EP_SINGLE_SLOT=1` forces the old slicer) and its pitch
  verdict reads the real AMBE+2 `b0` bits (0..3 and 37..39). New
  `GT_DMR_EP_DUMP=<json>` writes every header and raw superframe for
  offline analysis. Pinned by `TestEPCaptureIssue1187` against literal
  on-air frames from the capture (`voice/testdata/ep_issue1187_ptt1.json`)
  — the old semantics fail it. Still to confirm: a live call through the
  daemon with `encryption_keys` configured recording intelligible audio.

## [v1.1.5] — 2026-09-15

### Security
- **Bumped `google.golang.org/grpc` v1.82.1 → v1.83.2** to clear two advisories
  govulncheck reports as call-reachable through the daemon's gRPC server:
  GO-2026-6348 (heap exhaustion via HTTP/2 DATA frame fragmentation, fixed in
  1.83.1) and GO-2026-6443 (server panic on a missing `:authority` / Host
  header, fixed in 1.83.2). `golang.org/x/net`, `x/sys`, `x/text` and the
  genproto rpc module moved with it. Dependency bump only — no code changes.

### Added
- **FleetSync is wired into the daemon** (#1184, #437). The Kenwood FleetSync
  / FleetSync II decoder verified offline on the #1184 captures now runs as
  a first-class receiver: a `fleetsync.channels` config section (serial,
  frequency, optional `baud_hz`, `drop_bad_crc`) pins an SDR to a
  conventional analog voice channel; every framed ANI burst publishes on the
  events bus as `fleetsync.message` (fleet, unit, FleetSync I / II variant,
  raw words, block-check result); `storage.FleetSyncLog` persists it to the
  new `fleetsync_log` SQLite table (swept by `retention.log_days`);
  `GET /api/v1/fleetsync/messages?limit=N` serves the most recent bursts;
  and a `/fleetsync` panel in the operator console (hide with
  `web.tabs.fleetsync: false`) plus a FleetSync section in the Config
  Builder round it out. `gophertrunk doctor` names `fleetsync` among the
  decoders that need `storage.path`. Pinned on the real-air fixture
  (`TestReceiverPublishesRealAirBurstsOnBus`: the on-air FleetSync-II slice
  reaches the bus as Fleet 107 / Unit 1772) plus storage, REST and panel
  tests. Docs: `docs/fleetsync.md`. Not yet confirmed on a live Kenwood
  fleet — that is the remaining gate on #1184.

### Fixed
- **DMR direct mode (#836): every PTT now decodes from its first header,
  verified on the reporter's air.** The carrier gate shipped in v1.1.4 was
  confirmed on @alvin275's three new 446.500 MHz captures — the production
  Tier II path locks, grants talkgroup 99 from radio 3024109 and decodes 34–39
  voice superframes with zero uncorrectable AMBE frames, and the same files
  decode nothing with the gate off — and three more things the captures showed
  are fixed:
  - **Symbol timing is now acquired feed-forward at every transmission onset.**
    A keyup lands on the receiver's sample clock at an arbitrary sub-symbol
    phase, and the gated Mueller-Müller loop pulled a bad start phase in at
    gain·error per symbol: cold-started on the second PTT at ten sub-sample
    offsets the receiver decoded the first burst at seven and took 1.3–2.8 s at
    the other three, and live it lost that PTT's whole ten-copy header train
    (1.5 s) to the phase held from the previous PTT. `sync.EstimateSymbolPhase`
    (an eye-opening / kurtosis search over the sps candidate phases, scale-free
    and independent of the pulse's excess bandwidth) seeds
    `MuellerMuller.SetPhase` from 96 symbols inside the first burst after any
    absence longer than the inter-burst gap (`receiver/timing_acq.go`); on the
    captures the first sync now lands 20–80 ms after the carrier at every phase.
  - **A radio that repeats its Voice LC Header for longer than 0.25 s is one
    keyup.** The reporter's handheld sends ten copies 60 ms apart; measured from
    the first copy the re-key rule released and re-granted every PTT (a phantom
    zero-length call each time). The anchor now follows the last copy
    (`tier2/conventional.go`).
  - **Tier I / direct-mode voice is decoded at the on-air 288-dibit cadence.**
    `trunking.DMRVoiceCadenceDetected` makes the cadence-detecting superframe
    decoder the default for every DMR protocol (the daemon already had it for
    Tier II/III; Tier I, siglab and `replay -record-voice` ran the single-slot
    decoder, which sliced the inter-burst gaps — no embedded LC ever decoded,
    so no late entry either). On the captures the embedded LC now decodes in
    28–30 of ~38 superframes.
  Real-air pins: `cmd/gophertrunk/testdata/dmr-directmode-446500-*.cs16` (two
  48 kHz slices of the gain-200 capture, keyup and second-PTT onset) with
  `TestDMRDirectModeRealAirKeyup` / `TestDMRDirectModeRealAirOnsetAtEveryPhase`;
  synthetic failing-first: `receiver/timing_acq_test.go`,
  `tier2/conventional_headertrain_test.go`. `TestDMRIPSCBurstDump` now reads raw
  cs16/f32 captures like `TestDMRIPSCReplay`, and the replay harness points a
  direct-mode capture at `GT_DMR_INTERLEAVED=1`. Still to confirm live: the
  reporter's daemon run on a build with these changes (the captures are still
  36–40 % ADC-clipped at gain 200/250 — the handheld is in the same room — and
  decode anyway; a lower gain or more distance is still advised).

### Added
- **P25 ADP (RC4) known-key decryption in-process — verified on the #1187
  reporter's capture.** With a `trunking.systems[].encryption_keys` entry
  (`algorithm: adp`, or `rc4`) whose `key_id` matches the LDU2 Encryption
  Sync, the P25 Phase 1 voice chain now descrambles ADP (ALGID 0xAA) voice
  before the recorder, so the call records as clear audio; without a key
  nothing changes. `phase1.ADP*` carries the keystream layout (RC4 keyed with
  key‖MI, 256 bytes dropped, LDU1 voice from byte 267 and LDU2 from 368, a
  2-byte Low Speed Data gap before the ninth frame — OP25's layout) and the
  Message Indicator schedule (`AdvanceMI` / `RewindMI`: the ES in an LDU2
  names the NEXT superframe's MI, successive MIs follow the 64-bit LFSR
  x⁶⁴+x⁶²+x⁴⁶+x³⁸+x²⁷+x¹⁵+1, and rewinding the first ES recovers the first
  superframe's MI, so the chain holds that superframe's frames — 360 ms,
  once per call — until its ES decodes rather than losing them for want of
  the HDU). Both facts are pinned against the reporter's 6.2 s ADP call
  (`phase1/testdata/adp_issue1187_ldus.json`, key 1234567890): the layout +
  next-superframe rule lifts the IMBE pitch track from ciphertext-random
  (0.13) to speech-continuous (0.57) and every alternative stays ≤ 0.13,
  and all fourteen consecutive MI pairs satisfy the LFSR.
  `TestP25ADPReplay` (`GT_P25_ADP_IQ` / `GT_P25_ADP_AUDIO`, `GT_P25_ADP_KEY`,
  `GT_P25_ADP_OUT`) is the reporter-facing harness with the same
  pitch-continuity verdict as the DMR one. `encryption_keys[].algorithm`
  accepts `adp` as an alias of `rc4`.
- **Discriminator-audio sanity line in the encryption replay harnesses.**
  When a `GT_DMR_EP_AUDIO` / `GT_P25_ADP_AUDIO` file decodes nothing, the
  harness now says whether it looks like a discriminator tap at all (energy
  below 3 kHz through a 3 kHz Butterworth — a 4800-baud 4FSK / C4FM tap keeps
  ~90 %; the #1187 DMR files carried 20–34 %, being white-noise bursts gated
  at the TDMA slot cadence with a 15.5 kHz codec cliff, i.e. re-recorded
  decoded audio rather than an air signal) and what to record instead.

## [v1.1.4] — 2026-09-15

### Added
- **FleetSync FFSK front end + capture replay harness** (#1184, #437). The
  clean-room FleetSync / FleetSync II protocol core shipped in v1.1.1 now has
  its DSP front end, `internal/radio/fleetsync/afsk`: IQ (or discriminator
  audio) → FM demod → resample → 1200/1800 Hz FFSK discriminator → Mueller-
  Müller symbol timing → zero-threshold slicer → `fleetsync.Framer`, the same
  building blocks as the MDC1200 / MPT 1327 paths, with a selectable baud
  rate. `fleetsync.SynthBurst` synthesises FS-I / FS-II ANI bursts as test
  vectors, and the front end is pinned end-to-end against FFSK-modulated IQ
  (both formats, several capture rates, inverted tone sense, chunk
  invariance, AWGN, carrier offset, wrong-baud and noise-only no-false-decode).
  `TestFleetSyncReplay` (`GT_FLEETSYNC_IQ`, float32 I/Q by default, cs16 /
  audio / wav / flac accepted; rate probe when the rate is unknown; baud sweep;
  wideband tune offset) replays a real Kenwood capture through the production
  front end and asserts the capture's known Fleet/Unit decodes CRC-valid — the
  on-air gate for #437. **Verified on the reporter's two SDR# captures**
  (2.048 MS/s, 462.5625 MHz): FleetSync-I decodes 5 of 6 ANI bursts CRC-valid
  and FleetSync-II 8 of 8, all Fleet 107 / Unit 1772, with one command per
  file and nothing else given — the harness now reads the SDR# float WAV,
  takes the rate from its header, and finds the off-centre carrier itself
  (+424.5 kHz and +323 kHz in these files) from a whole-capture averaged
  spectrum. Two 1.3 s channelized slices of those bursts are committed as
  real-air regression fixtures (`internal/radio/fleetsync/afsk/testdata`).
  The events/storage/REST/web wiring is the next step.

### Fixed
- **IQ WAV readers decoded every RIFF/WAVE as 16-bit PCM.** An SDR# baseband
  recording is two-channel 32-bit IEEE float (8-bit PCM is its other option);
  the siglab container reader stripped 44 bytes and read the float body as
  int16 pairs — twice the sample count of noise at −2.5 dBFS that no decoder
  could lock to (the #1184 FleetSync captures) — while the replay driver and
  the streaming header parser rejected the file outright. The fmt chunk now
  decides: 16-bit PCM, 8-bit PCM and 32-bit float (plain or
  WAVE_FORMAT_EXTENSIBLE, extra chunks before `data` skipped) decode
  everywhere a WAV is read — `replay -format wav`, `baseband.replay`, the
  Signal Lab / RF Scope readers and the capture-replay harnesses.
- **DMR direct mode (simplex) never decoded — the receiver was blinded by the
  gaps between bursts.** A handheld on a simplex frequency transmits one
  27.5 ms burst per 60 ms frame; every earlier fixture modelled a repeater's
  continuous carrier. In the 32.5 ms gap the FM discriminator of receiver noise
  is several times larger than the signal's own symbol levels, which inflated
  the symbol AGC (every outer symbol then sliced as an inner one, so no sync
  word — all ±3 — ever matched), decayed the post-clock AFC, halved the coarse
  carrier acquirer's estimate and random-walked the timing loop. Reproduced
  failing-first: the production Tier I and Tier II pipelines decoded ZERO
  sync words from a synthetic direct-mode transmission at 27 dB SNR. The DMR
  receiver now runs a carrier-presence gate (the discriminator's running
  variance — an FM noise-quieting squelch as a statistic, no dBFS threshold)
  that holds the AGC / AFC / acquirer / timing trackers and mutes the
  discriminator on absent samples; the acquirer also keeps the timing lock
  when it engages below the ~1.4 kHz relock notch. A continuous carrier is
  unchanged (every sample present). `internal/radio/dmr/receiver` (#836).
- **A clipped capture is now named as such.** `gophertrunk capture` counts
  samples at the ADC rail over the whole recording and warns (with the remedy
  keyed to whether the tuner AGC was in use), `replay` puts the raw clip ratio
  on the result and the no-lock verdict says "front-end overload" instead of
  "no frame sync was found", and the wideband engine's "strong signal but no
  sync — set sdr.ppm" WARN names the overload instead of ppm while the front
  end is clipping. The #836 reporter's 14 Sep capture had 23 % of its samples
  pinned (`gain: auto`, handheld in the same room) and every earlier
  diagnosis chased carrier offset.

### Added
- **DMR "Enhanced Privacy" (RC4) known-key decryption, in-process** (#1187).
  The DMR voice chain now decodes the Privacy Indicator header (algorithm,
  key id, Message Indicator — published as `call.encryption`, so DMR calls
  carry `algorithm_id` / `key_id` like P25), follows the Message Indicator
  across superframes (the per-superframe LFSR advance, confirmed by the
  IV every superframe embeds for late entry), and descrambles with the
  matching `trunking.systems[].encryption_keys` entry before the recorder,
  so an encrypted call records as clear audio. Without a key the frames
  are recorded as ciphertext exactly as before, and
  `recordings.crypto_capture_path` now captures DMR superframes (MI +
  ciphertext) for the cryptolab bridge too. `TestDMREnhancedPrivacyReplay`
  (`cmd/gophertrunk`, `GT_DMR_EP_IQ` / `GT_DMR_EP_AUDIO` + `GT_DMR_EP_KEY`)
  replays a capture — IQ or DSD-FME-style discriminator audio — through the
  production chain and reports the header / MI chain / verdict.
  Construction pinned against SDRTrunk and DSD-FME by literal vectors; the
  cryptolab `dmrcrypto` RC4 keystream now discards the 256 warm-up bytes it
  wrongly claimed DMR skipped. **Not yet on-air-verified**: a known-key
  capture through the harness is the gate (docs/dmr-encryption.md).
- **Web console high-contrast theme** (#1176). Settings → Theme gains a
  fourth option, `high-contrast`: pure black on pure white, black hairlines
  in place of tinted surfaces, and status colours pushed to dark shades that
  hold ~7:1 against white, for reading the console in bright sunlight. The
  choice is shared with the Config Builder, Signal Lab, RF Scope and Crypto
  Lab SPAs like the existing themes, and the PWA `theme-color` now follows
  the selected theme so the browser chrome matches the page.

## [v1.1.3] — 2026-09-13

### Fixed
- **A multi-over call played only its first over.** In per-transmission
  grouping (a TETRA talker change rolls the recording file) the recorder
  announces one `call.complete` PER SEGMENT, each stamped with the over's own
  start time — which matched no call row, so the call log kept the first
  segment's file and orphaned the rest: a 30 s call with a 4 s "recording".
  `call.complete` now also carries the CALL's start (`CallStartedAt`) and a
  `Segment` index, every file lands in a new `call_recordings` table (swept
  with its call row), and `GET /api/v1/calls/{id}/audio` concatenates the
  segments into one WAV with the real inter-over silence restored (capped at
  1.5 s), degrading to the first file when a segment cannot be decoded
  (e.g. an MP3 transcode). Rows written before the table keep playing from
  `recording_path`.
- **Recording paths kept non-ASCII names.** The recorder's path sanitiser
  passed only `[A-Za-z0-9._-]`, so a Cyrillic (Greek, CJK, …) talkgroup or
  radio alias became a directory of underscores
  (`Депо им.Русакова` → `_______.________`). Letters, digits and combining
  marks from every script now survive; separators, whitespace, controls and
  OS/shell metacharacters still map to `_`, and a bare `.`/`..` segment can
  never traverse.
- **Web: every timestamp is now the browser's local time.** History (table +
  detail), Events, the Dashboard digest, Active, Tones, the scanner log and
  Pagers rendered a raw slice of the daemon's UTC string, so an operator in
  UTC+3 saw History three hours behind the live activity feed and read it as
  "history stops updating" — the 00:15 row WAS the 03:15 call. All of them
  share `formatLocalDateTime` / `formatClock`; Radio IDs' first/last seen
  are formatted the same way instead of raw RFC3339.
- **Web: History is live.** It refetches ~1.5 s after every `call.end` in
  the event feed (so `has_recording` is right on first paint) and polls every
  30 s while the tab is visible; it used to fetch once per filter change.
- **Web: the floating audio player covered the table pager.** DataTable now
  renders Prev/Next above the table as well as below, and the main content
  keeps bottom clearance for the player at every width (desktop had 1 rem).
- **TETRA DMO voice: the "bogus colour code on every call" is gone — the
  TCH/S scramble seed is learned exactly, per transmission (#1003).** The
  12 Sep three-PTT capture, solved burst by burst with a new exact GF(2)
  scramble-seed solver (`tetra.SolveTCHScrambleSeed`: the TCH/S coding and the
  scrambler are both linear, so one error-free DNB pins all 30 seed bits with
  128 redundant checks), shows a DIFFERENT 30-bit seed on each PTT — the
  transmitting radio's source address (the DSB SCH/H field right before the
  MNI, which reads MCC 250 / MNC 1 exactly as the operator's codeplug) under a
  fixed 6-bit prefix. No "colour code" a 64-way brute force could reach; the
  colours it reported (36, 31, 39, 3) were partial-keystream artifacts. The
  pipeline and the voice chain now share `tetra.DMSeedTracker`: the DSB
  announces the seed as a hint, the first clean DNB solves it exactly (a
  reliability-ranked sparse-check solve covers errored bursts), and every
  re-key re-learns it. On the capture: 159 CRC-valid TCH/S across all three
  PTTs and 9.5 s of speech, versus 58 bursts of one PTT before. `tetra_mcc` /
  `tetra_mnc` are no longer needed for DMO. On-air verification of the
  daemon path (a recording with intelligible audio) is the remaining gate.
- **Conventional DMR wideband tap: a deaf tap now heals itself.** The 12 Sep
  IPSC log showed the 442.3875 MHz tap going deaf for ~3-minute stretches,
  six times in 30 minutes, at its normal -51 dBFS while the other tap and
  every offline replay of the same IQ (DDC, channelizer, live-sized chunks)
  decoded everything — state inside the live receiver chain, root cause
  still open. The engine now resets a Tier II receiver (and its stream
  state, `tier2.ResyncReset`) after three windows with no sync at the
  channel's own decoding level, logging the receiver internals; the
  activity line carries `dibits` and `deaf_heals`. `dmrrx.Receiver.Reset`
  now also resets the timing loop and demod history.

### Added
- **Play recordings by radio ID.** Each recent call in a radio's detail modal
  that has a recording carries a ▶ button that expands the player inline,
  plus an "All calls from this radio" link into History, which now accepts
  a `source_id` filter (form field + `?source_id=` deep link) backed by a new
  `source_id` query parameter on `GET /api/v1/calls/history`.
- **DMO seed instruments**: `TestTETRADMOSeedScan` (`GT_TETRA_DMO_SEEDS=1`)
  prints every burst's solved seed next to each DSB's SCH/S and raw SCH/H
  bits; `TestTETRADMOReplay` reports the per-transmission seed runs and reads
  wav/flac captures; `TestDMRIPSCBurstDump` (`GT_DMR_DUMP=<file>`) dumps a
  conventional-DMR capture burst by burst (slot types, colour codes, embedded
  LC), and `TestDMRIPSCWidebandReplay` takes `GT_DMR_WB_CHUNK`.

## [v1.1.2] — 2026-09-12

### Added

- **dPMR and D-STAR voice now decode to PCM (experimental, unverified on
  air).** Following the NXDN precedent, both protocols gain end-to-end voice
  chains: dPMR anchors on the FS1/FS2 voice syncs, carves each 80 ms frame's
  4×72-bit TCH AMBE+2 payload, and renders through the `ambe2-dmr`
  (3600x2450) vocoder (`internal/radio/dpmr/{traffic,voice,voice_ambe}.go`,
  `internal/voice/composer/dpmr_voice.go`); D-STAR anchors its 96-bit DV
  cadence on the Slow Data sync — independent of the header decode — and
  renders through the base `ambe2` (AMBE 3600x2400) vocoder, whose codebook
  is exactly the D-STAR codec (`internal/radio/dstar/{voice,voice_ambe}.go`,
  `internal/voice/composer/dstar_voice.go`, the composer's first bit-based
  chain). Each chain's AMBE interleave table is a documented placeholder
  validated by synthetic encoder/decoder round-trips only; a real voice
  capture is the verification gate (`docs/decoder-capture-needs.md`). Also
  fixes the recorder's default vocoder map: `dpmr` now renders through
  `ambe2-dmr` (it was wired to the 3600x2400 base codebook), and `dstar`
  gains a mapping.

- **Hardware-gated real-hardware harnesses for Airspy HF+ and HackRF**
  (`internal/sdr/airspyhf/airspyhf_real_test.go`,
  `internal/sdr/hackrf/hackrf_real_test.go`), mirroring the Airspy R2/Mini
  harness: open/configure/stream smoke tests, bias-tee / RF-amp toggles, and
  raw-USB diag probes, gated on `GOPHERTRUNK_AIRSPYHF_REAL` /
  `GOPHERTRUNK_HACKRF_REAL` (Makefile: `test-airspyhf-real*`,
  `test-hackrf-real*`). The HackRF harness exercises the Pro-only
  narrowband-filter / FPGA-DC-block requests on a Pro and asserts they error
  on other boards.

### Fixed

- **DMR (AMBE+2 3600x2450) silence frames no longer gate the audio and reset the
  gain predictor** (#644). A frame-by-frame diff of the in-tree decoder against
  szechyjs/mbelib and mbelib-neo (the dsd-neo vocoder) on the #644 sample showed
  the 2450 unpack is bit-identical on every voice frame, but AMBE+2 *silence*
  frames (b0 124/125 — 47% of that sample, in runs of up to 1.3 s) were
  short-circuited to digital silence with the cross-frame state reset, whereas
  both references decode them as an ordinary all-unvoiced frame (w0 = 2π/32,
  L = 14) carrying the frame's own gain delta and spectral envelope. The first
  voice frame after every pause therefore decoded with gamma = ΔΓ + 0 instead of
  ΔΓ + 0.5·γ_prev — up to 4 log2 units (≈24 dB) low against both references —
  and the pauses were hard-gated between utterances. Silence frames now decode
  as the references do (the background the radio encoded plays at its
  transmitted level, the predictor carries through); pinned by literal reference
  vectors in `params2450_silence_test.go`.

- **TETRA DMO voice chain adopts the control pipeline's recovered colour instead
  of falling back to colour 0** (#1003, the 20 Aug on-air run). The chain gave up
  at colour 0 when its own recovery did not land, before ever adopting the
  pipeline's colour, and a hint that once failed local re-verification was never
  retried — so a whole PTT decoded as BFI and ended on hangtime. The pipeline's
  colour (confidence-gated on the same carrier) now wins wherever the colour-0
  guess would otherwise be used, and the two DMO receivers share one
  configuration (`tetrarx.DMOOptions`: equalizer on, DC block off — the voice
  chain alone ran the DC blocker, the prime suspect for why it could not verify
  the colour the pipeline recovered). `tetra_mcc` / `tetra_mnc` now appear in
  `config.example.yaml` (a `tetra-dmo` system example). Still on-air-gated.

- **Voice-calibration docs described a DSD-FME invocation that cannot work**:
  `dsd-fme -r <call>.raw -o reference.wav` (`-r` reads DSD-FME's cookie-headed
  `.imb`/`.amb` container written by `recordings.mbe_files`, not the flat
  `.raw`; `-o` selects an audio device) and claimed the output is 8 kHz PCM
  (DSD-FME's `-w` stamps an 8 kHz header on 12 kHz synthesis, which the
  calibrate harness's header-trusting reader silently accepts and then
  measures collapsed correlation). `docs/voice-calibration.md` and
  `docs/dmr-voice-quality.md` now show the working container-based recipe
  with the required 12→8 kHz resample, plus the caveat that sample-level
  xcorr across independent MBE decoders is depressed by construction.

## [v1.1.1] — 2026-09-09

### Added

- **FleetSync / FleetSync II protocol decoder (clean-room core)** (#437). A new
  `internal/radio/fleetsync` package decodes Kenwood FleetSync in-band ANI: the
  16-bit sync hunt, the FleetSync I block check (CRC), the FleetSync II
  single-error-correcting ECC, and the Fleet/Unit field extraction, plus a
  bus-free bit framer. Ported clean-room from the multimon-ng `fsync` framing
  (cross-checked against a working reference contributed on the issue) and
  pinned with reference-literal + single-bit-correction tests. This is the
  protocol core only; wiring it to a live 1200-baud FFSK front end and the
  events/storage/REST/web surface is staged pending an on-air A/B against a real
  Kenwood capture, so no operator-facing decode ships yet.

### Fixed

- **`sdr list --probe` no longer times out or swaps which RTL-SDR probes on
  macOS with two dongles** (#1135). Probing opened each dongle through the
  daemon bring-up envelope, which reset+retries a transient macOS
  control-transfer abort up to four times. On macOS each device reset is an
  IOKit re-enumeration, so a transient abort while probing one dongle blew past
  the 5 s probe deadline *and* perturbed the sibling on the same USB controller
  — making the successful probe alternate between the two run to run. Probing is
  now a single best-effort bring-up pass with no device reset (a dongle that
  doesn't come up just shows empty tuner/gain fields, as before); the daemon
  open path that actually streams keeps the full reset+retry recovery.

## [v1.1.0] — 2026-09-07

### Fixed

- **SmartNet/SmartZone call source RID no longer blanks after the first frame**
  (#1143). Motorola SmartNet sends the calling radio ID only on the two-OSW
  grant that starts a call; the single-OSW voice updates that keep it alive omit
  it, so the source flashed for one frame on the Active Calls view and then
  disappeared. The control channel now remembers each talkgroup's source from
  its initiating grant and backfills it onto the following updates (aged out
  after the call ends so a stale talker can't attach to a later call, and
  replaced when a new talker keys up the same talkgroup). Display/attribution
  only — decode and recording are unaffected.

- **Conventional DMR now decodes through a grossly-mistuned RTL-SDR** (#836).
  DMR was the one C4FM receiver whose only carrier-offset correction was the
  post-clock CoarseAFC, which pulls in just a few hundred Hz — so a dongle off
  by tens of ppm (several kHz at 446 MHz) sat past the decode cliff and never
  synced, and there was no way to hand-set `sdr.ppm` without a GSM-based
  calibration tool. A new pre-clock coarse carrier acquisition estimates the
  offset from the discriminator mean and de-rotates the IQ once, before the
  discriminator, so the timing loop and matched filter see a centred eye;
  synthetic decode is now invariant to a tuner offset out to ~40 ppm. Only
  engages above a 500 Hz deadband (a well-tuned dongle is unchanged), and
  requires two agreeing acquisition windows so it waits through the idle noise
  of a silent conventional/simplex channel and locks on the transmission rather
  than the silence. Synthetic-verified; on-air confirmation still pending a
  usable capture.

## [v1.0.9] — 2026-09-05

### Added

- **Terms of Service, acknowledged once at install/first run**
  (`TERMS_OF_SERVICE.md`). A short, plain-language ToS in line with other
  open SDR software: lawful monitoring is the operator's responsibility, no
  defeating encryption, no misuse of received content, recording-privacy
  duties, not for safety-of-life use, receive-only posture, vocoder patent
  note, export compliance, and the Apache-2.0 no-warranty terms. The Windows
  installer adds a mandatory acknowledgment page (and records acceptance);
  on every other install path the CLI shows the terms once on first
  interactive run. Unattended installs acknowledge with
  `gophertrunk terms accept` or `GOPHERTRUNK_ACCEPT_TERMS=1`; a new
  `gophertrunk terms [show|status|accept]` subcommand reads/checks/records.
  Acceptance is a local marker file under the user config directory —
  nothing ever leaves the machine. `version`, `help`, and `terms` itself
  never require acceptance.

## [v1.0.8] — 2026-09-04

### Fixed

- **Talkgroups auto-discovered on analog trunking systems are no longer
  labeled mode "D" (digital)** (#1143 follow-up). Discovered-talkgroup mode
  now follows the system's protocol: SmartNet/SmartZone, LTR, MPT-1327 and
  non-ProVoice EDACS talkgroups are stamped "A" (analog), digital protocols
  stay "D". Display/CSV metadata only — decode and recording are unaffected.

- **`capture` no longer turns a transient carrier into a confident wrong ppm
  warning, and now doubles as a ppm-measurement instrument** (#1143's bogus
  "≈550.3 ppm" warning; #836). The carrier-offset probe used to FFT only the
  first ~11 ms of the recording — exactly where front-end settling and
  momentarily-keyed neighbours live. It now spreads eight probe windows
  across the whole capture and reports an offset only when windows
  corroborate each other (a real tuner error is constant for the entire
  file). A corroborated offset is always printed as a `measured carrier
  offset` line — even below the warning threshold — so capturing any strong
  known-frequency carrier measures the dongle's ppm error where
  kalibrate-rtl no longer works (regions without GSM towers). `capture` also
  honours a backend's actual (quantized) sample rate in the recording,
  metadata sidecar, and offset math.

## [v1.0.7] — 2026-09-01

### Added

- **`replay -in -` is now a full live pipeline stage for external IQ sources
  (OpenWebRX+ hand-off, #314).** Three pieces complete the stdin→stdout
  integration the offline pipe started: `-out-format jsonl` now **streams each
  decoded event the moment it happens** (grants, locks, calls) instead of
  batch-dumping at EOF — so an unbounded live pipe actually produces output —
  with the trailing summary line still landing at stream end (file-based jsonl
  output is byte-identical to before); a new **`-audio-out <path|->`** streams
  decoded voice as continuous raw s16le mono 8 kHz PCM to a file, FIFO, or
  stdout as calls decode (usable with or without `-record-voice`; wires the
  production engine→composer→recorder voice path, digital voice included via
  the recorder's decoded-PCM tap); and `-format` accepts **`cf32`/`fc32`** as
  aliases for f32 — the SoapySDR/OpenWebRX+ spelling of interleaved float32
  IQ. A channelized narrowband stream below the protocol's channel rate is
  interpolated up by the existing DDC, so OWRX+ can hand off at 24/48 kHz.
  Example:
  `owrx-iq | gophertrunk replay -in - -format cf32 -sample-rate 48000
  -protocol dmr-tier2 -freq 438900000 -audio-out - -out-format jsonl -out
  events.jsonl`.

- **P25 Multi-Block Trunking (AMBT) decode — full system discovery.** A PDU
  (DUID 0xC) on the control channel is now decoded as Multi-Block Trunking
  instead of being dropped as "non-control DUID": the AMBT forms of the
  Network Status Broadcast (0x3B — the WACN, with explicit downlink AND
  uplink channels), RFSS Status Broadcast (0x3A) and Adjacent Site Status
  Broadcast (0x3C — neighbours with explicit uplinks) all feed the same
  topology model as their TSBK twins. Systems (notably Motorola) that
  broadcast their neighbour list only in AMBT form went from one neighbour
  and "No Network Status Broadcast yet" to the full SDRTrunk-equivalent
  picture. Field layouts cross-checked against SDRTrunk's `AMBTC*` classes
  and OP25's `process_PDU` (header CRC-CCITT16 + data CRC-32 both enforced).

- **Systems panel: full site discovery view.** The detail modal now shows
  NAC and LRA, the camped site's decoded primary + secondary control channels
  (with uplinks), and neighbour rows carry channel coordinates, downlink AND
  uplink frequencies, and the CFVA status flags (`[valid,active]`) —
  matching SDRTrunk's Neighbor Sites output. The `/api/v1/systems` DTO gains
  `nac`, `lra`, `primary_control_channel`, `secondary_control_channels`, and
  per-neighbour `lra`/`uplink_hz`/`status`.

- **Per-call diagnostic IQ containers** (`baseband.voice_iq_debug` +
  `baseband.auto_record.on_voice_grant`). Every voice call can now write the
  exact channelised IQ stream its decode chain consumed to a per-call
  `*_voice.cs16` + `.metadata.json` pair (system/talkgroup/source/frequency/
  rate; replayable directly), while `on_voice_grant` fires the existing CC
  auto-recorder for the control-channel context — the metadata + CC-IQ +
  voice-IQ triplet requested for offline DSP debugging of hopped voice
  channels. Concurrent calls get independent files; a slow disk truncates
  the capture (recorded in the sidecar) rather than corrupting it.

- **`p25_quiet_noncontrol_duid`** per-system config knob silences the
  per-frame "non-control DUID" debug line (TDU spam on a busy CC). Default
  off (line keeps firing); log hygiene only.

### Fixed

- **Motorola Type II / SmartNet / SmartZone control channels can now actually
  decode off the air** (#1143). The previous framing (24-bit sync, 32-bit OSW,
  BCH(64,16,11)) was spec-guessed, matched no real signal, and only decoded its
  own synthetic fixtures — every live capture failed with `cchunt: hunt failed —
  no control-channel lock`. The whole layer is rebuilt from the proven OP25 /
  trunk-recorder implementations: real 84-bit sync-bracketed OSW frames
  (interleave + convolutional-parity ECC + CRC-10, inverted data), the real
  27-bit OSW model (16-bit address / group bit / 10-bit command), multi-OSW
  grant + system-ID sequencing, SmartNet band plans (new `motorola_band_plan`
  key: `800_standard` default, `800_rebanded`, `800_splinter`, `900`), a 2-FSK
  receiver at the real ±1.2 kHz deviation with carrier-offset tracking, and an
  18 kHz channel target. Grants now carry real voice frequencies, source radio
  IDs and encrypted/emergency flags, so the analog voice recorder engages.
  `motorola_bch_mode` is obsolete and ignored (the real OSW FEC always runs);
  existing configs keep loading. On-air verification against a reporter capture
  is still pending — synthetic-green is not on-air-proven (#764/#771).

- **TSBK Secondary Control Channel Broadcast (0x39) layout.** Channel B was
  read one byte early (splicing service class A into the channel field),
  producing a phantom secondary CC; both service classes were dropped. Now
  matches SDRTrunk's bit offsets, pinned by a literal-vector test.

- **Adjacent Site Status Broadcast (0x3C)** now captures the CFVA flags and
  system service class into the decoded struct (previously log-only).

- **"channel iq power very low" WARN no longer fires against a decoding
  channel.** A DMR Tier III CC decoding every C_ALOHA at −56 dBFS drew the
  "carrier likely outside the captured passband" WARN every 5 s — an
  absolute-dBFS gate contradicting live decode evidence. Any channel whose
  protocol decode counter advanced recently is healthy whatever its power
  gauge reads; never-decoding channels keep the repeating WARN.

- **Wideband per-channel DEBUG diagnostics are parked in steady state.** The
  per-second "channel decode activity" / "channel iq power" lines (DMR IPSC:
  one of each per channel per second, forever) now log immediately on a
  state change and otherwise summarise every 30 s with deltas covering the
  parked span. Likewise the DMR Tier III per-CSBK debug line: an unchanged
  repeating Aloha beacon summarises every 10 s with a suppressed-repeat
  count instead of ~16 identical lines per second.

## [v1.0.6] — 2026-08-29

### Fixed

- **Startup configuration summary** — the daemon now logs an effective-config
  snapshot at startup (`daemon: config summary` plus one `daemon: system
  config` line per system) so an operator can confirm at a glance which decode
  enhancements are actually engaged, instead of guessing from a `config.yaml`
  full of "use the default" empty strings. Each per-system line lists the
  enhancements relevant to that protocol (e.g. `traffic_lms`, `cma_equalizer`,
  `soft_decision`, `dc_block`, `afc`, `interleaved_voice`, `demod`, `clock`)
  with the on/off/mode resolved through the same parser the decode pipeline
  uses, so the reported state matches how the receiver was actually built. The
  global line covers `sample_rate`, input pre-decimation factor, `autotune`,
  MRC `diversity` per endpoint, and the recording audio-shaping levers.

- **Vocoder: the spec-faithful §6.2 amplitude enhancement was missing mbelib's
  `sqrt(M_l)` weight, so the default-on enhancement only carried half the
  correction.** `mbe_spectralAmpEnhance` (TIA-102.BABA §6.2) uses
  `W_l = sqrt(M_l)·ξ^0.25`; the enhancer restored the `π/ω₀` factor but dropped
  the `sqrt(M_l)` amplitude term. Without it the weight is not scale-invariant
  (it scales as `k^−½` under a uniform amplitude scaling `M_l → k·M_l`), so
  whether a harmonic lands on the `[0.5, 1.2]` clamp depended on the absolute
  `Ml` units and a pure gain change reshaped the enhanced envelope. Restored on
  the spec-faithful path (the legacy `spec_amplitude_enhance: false` form is
  unchanged as the A/B baseline). Audibly clearer high band on DMR and P25
  voice, most on higher-pitched speakers.

## [v1.0.5] — 2026-08-28

### Fixed

- **Cross-protocol feature-parity series** (see
  [`docs/protocol-feature-parity.md`](docs/protocol-feature-parity.md) for the
  full matrix and A/B recipes). Everything decode-affecting is opt-in and off
  by default until an operator capture A/B confirms the gain on air:
  - **`nxdn_soft_decision`** / **`p25_phase1_soft_decision`** — per-bit
    soft-decision FEC on the NXDN CAC and P25 Phase 1 TSBK decodes, the
    TETRA yield lever ported (measured on synthetic channels: NXDN CAC CRC
    26→151/200; P25 TSBK 81→212/300).
  - **`p25_phase2_dc_block`** — the P1/TETRA zero-IF DC-removal stage on the
    Phase 2 traffic receiver.
  - **`nxdn_afc`** — post-clock coarse carrier-offset correction for NXDN
    rigs with a real tuner ppm error (opt-in unlike DMR/P25: NXDN's
    unwhitened CAC runs make an always-on tracker drift on clean signals).
  - **`tetra_traffic_lms`** — production wiring for the midamble-trained
    TETRA traffic-burst equalizer (formerly harness-only, `GT_TETRA_LMS`).
  - Always-on hygiene: a signal-time decode-drought watchdog on the P25
    P1/P2, DMR Tier III and NXDN control-channel pipelines (the TETRA resync
    design generalised); the P25 Phase 2 carrier seed gains the P1 multipath
    coherence gate; Phase 2 CCs now report `control_channel_carrier_offset`
    and the wrong-site/mistune WARN; `tetra-dmo` voice calls get the same
    `.raw` sidecar as TMO.
  - Diagnostics: NXDN and P25 Phase 2 receivers in the web symbol panels
    (an NXDN/P2 rig no longer opens a wrong-protocol receiver); NXDN
    replay harness (`GT_NXDN_IQ` / `GT_NXDN_SOFT` / `GT_NXDN_AFC`); NXDN
    control channels on the wideband multi-tap engine (`wideband` role
    `protocol: nxdn`).

- **Web History: "recording is unavailable (it may have been swept by
  retention)" while the WAV was on disk the whole time.** A daemon started with
  a relative `-config` path (e.g. `gophertrunk -config config.yaml`) resolved
  `recordings.dir` — and every other config-relative path — against the
  *relative* config directory, so the call log stored cwd-relative
  `recording_path` rows and `GET /api/v1/calls/{id}/audio`'s absolute-path
  guard 404'd every playback of a file that was right there. Three fixes:
  `config.Load` now absolutizes the resolve base so stored paths are always
  absolute; the audio endpoint resolves a relative stored path (rows written
  before the fix) against the daemon's working directory — the directory the
  recorder wrote it under — before validating; and the web player now surfaces
  the daemon's own error detail (`no recording for this call` / `recording
  unavailable` / `recording file is gone`) instead of unconditionally guessing
  retention, so the next mismatch is diagnosable from the screenshot.

## [v1.0.4] — 2026-08-26

### Fixed

- **macOS: transient RTL-SDR control-transfer aborts during bring-up are now
  retried instead of failing the open** (issue #1135; also the macOS variant
  reported on #1131). On a Mac with two dongles on one bus, a control
  `DeviceRequest` during device bring-up intermittently returns IOKit
  `kIOReturnAborted`, so `sdr list --probe` failed on one dongle or the other at
  random and the daemon skipped `cc_hunt` when the second SDR would not open.
  This is the macOS analog of the #1131 Windows composite-dongle fix below —
  same "second identical dongle won't open" symptom, a different root cause
  (a transient IOKit abort, not the WinUSB VID/PID child-node collision), and
  `sdr list --probe` reaches it through the same bring-up envelope as the daemon. Two problems, both fixed: the abort was mapped to the wrong sentinel
  and surfaced as the misleading `usb: DeviceRequest OUT: usb: bulk-IN not
  active` (it is now a dedicated `usb: transfer aborted`); and the open-time
  reset-and-retry envelope did not treat it as recoverable, so a transient killed
  the open instead of being retried like the existing cold-boot stall/timeout
  classes. A failure that survives every retry now carries a macOS hint pointing
  at USB power / bus contention (give each dongle its own powered port). No
  effect on Linux or Windows.

## [v1.0.3] — 2026-08-25

### Fixed

- **`unfollowed_reason` on observed calls** (issue #356). Calls the control
  channel announces but no voice tuner follows now say *why* in
  `/api/v1/calls/active`: `no voice SDR configured`, `voice frequency outside
  every voice device's tuning window`, or `all voice tuners busy with
  higher-priority calls`. On a single wideband SDR whose IQ window misses the
  system's voice channels, every call shows as "observed" — which operators
  read as "the talkgroup has no voice"; the field makes the coverage gap (or
  tuner shortage) visible instead. Omitted for followed calls. Diagnostic
  only — grant handling and the decode path are unchanged. *(Re-landed: this
  was described in PR #1121 but the commit never made it onto the merged
  branch.)*

- **`scanner.conventional[].talkgroup_id`** (issue #1105). Optional fixed
  talkgroup ID a conventional channel surfaces under (API, call log, and
  scan-type upload consumers — Rdio Scanner, OpenMHz, Broadcastify Calls)
  instead of the positional synthetic `0x80000000 | list-index` default,
  which silently shifts when channels are reordered/inserted/removed and
  breaks `talkgroup_file` roster rows. Config validation rejects two channels
  resolving to the same effective ID. Unset keeps today's positional
  behaviour. *(Re-landed: described in PR #1121 but the commit never made it
  onto the merged branch.)*

## [v1.0.2] — 2026-08-24

### Fixed

- **Windows: two identical RTL-SDR composite dongles can now open concurrently**
  (issue #1131). The WinUSB composite-device fallback located the Interface 0
  (`&MI_00`) child function node by VID/PID only, so with two identical
  RTL2832U dongles (same `0bda:2838`) every open resolved to the *same* child:
  the daemon opened the first dongle, and opening the second re-resolved to the
  first dongle's child — `WinUsb_Initialize` then failed with
  `ERROR_NOT_ENOUGH_MEMORY` ("Not enough memory resources…", WinUSB's report of
  a second concurrent open) behind a misleading `current driver: usbccgp`
  verdict, and the daemon warned `configured SDR not present on the bus`.
  Sequential opens never collide, which is why both dongles passed
  `sdr doctor` and `sdr list --probe` and each worked alone. Child selection is
  now keyed by serial: each `&MI_00` candidate is linked to its composite
  parent (whose instance ID carries the serial) via `DEVPKEY_Device_Parent`,
  and the child whose parent matches the descriptor's serial is opened —
  falling back to the old first-match only when no serial (or no parent link)
  is available, and refusing to open a provably different dongle otherwise.
  `sdr doctor`'s per-row composite-child driver verdict is serial-keyed the
  same way, and an in-use child now surfaces an explicit "device is already
  open" error instead of blaming the driver binding.

## [v1.0.1] — 2026-08-23

### Fixed

- **RTL-SDR Blog V4 retunes no longer abort on an intermittent control-pipe
  stall** (issue #753). The V4's R828D occasionally STALLs a demod control write
  mid-run — most visibly the `SetI2CRepeater` toggle inside a `SetCenterFreq`
  retune — surfacing as a raw `broken pipe` (`EPIPE`) on Linux/usbdevfs or
  `usb: pipe stalled` on Windows/macOS and aborting the whole tune, even though
  `rtl_test`/SDR++ tune the same dongle cleanly (libusb recovers a stalled
  control pipe). GopherTrunk's native stack recovered such stalls only on the
  open-time bring-up path (full device reset) and the tuner burst path; the
  runtime demod/block/I2C control path had none. It now settles and retries once
  on a control-pipe stall, armed only after bring-up completes (the cold-boot
  reset envelope is unchanged) and bounded to a single retry so a persistent
  stall still surfaces. A full device reset is deliberately not used at runtime —
  it would tear down the live IQ stream mid-tune. Additive recovery path; no
  config/behaviour change.

- **`gophertrunk config` (terminal Config Builder) now defaults its Save path to
  the file the daemon actually loads** (issue #1120). The earlier #1120 fix The earlier #1120 fix
  taught `configbuilder.DefaultConfigPath` to follow the daemon's discovery, but
  the terminal builder's Save-As modal overrode it with the first auto-discovery
  candidate directory — `%APPDATA%\GopherTrunk` on Windows — so a freshly-built
  config was written where the daemon never reads it when the installer seeds the
  config under `<Documents>\GopherTrunk\config`. Save-As now proposes, in order:
  the file currently open, an operator-supplied `-config-dir`, then the
  discovered/`$GOPHERTRUNK_CONFIG` file. No behaviour change when `-config-dir`
  is set or a file is already open.

### Docs

- **Documented the minimum macOS version (12 Monterey).** macOS binaries link
  against system APIs that first shipped in macOS 12 (e.g.
  `SecTrustCopyCertificateChain`), so on macOS 11 and older they abort at launch
  with `dyld: Symbol not found`. The requirement is now stated in the README,
  the [macOS install guide](docs/install-macos.md) (a Requirements callout plus
  a troubleshooting row for the exact `dyld` error), the
  [downloads page](docs/downloads.md), and the GitHub **release notes** shown on
  every release (the download point of contact — the macOS line now states the
  requirement and the `dyld` symptom). Docs only — no behaviour change (issue
  #1096).

## [v1.0.0] — 2026-08-20

### Added

- **Software decimation for IQ captures — record long grabs off a radio whose
  hardware sample-rate floor is too high.** The USRP B210 cannot stream below
  ~1 MS/s, so a single narrowband channel could only be captured as a huge
  full-rate file. Captures can now be anti-alias decimated to `rate / N` on the
  way to disk, reusing the same down-converter the live decode path uses (no new
  DSP): `gophertrunk capture -decimate N` (full band, or `-bandwidth` for a
  narrowband slice), the daemon's `--iq-capture …,decimate=N` (which also writes
  a metadata sidecar with the reduced rate so the smaller file replays), and
  `baseband.auto_record: { tap: wideband, decimate: N }`. A B210 at its 1 MS/s
  floor with `decimate: 5` yields an alias-free 200 kS/s file — one fifth the
  size, still wide enough to debug. `decimate` is a wideband-tap lever; a value
  above 1 with `tap: ddc` (already narrowband) is rejected at config load. No
  change to undecimated captures.

- **Conventional scanner channels upload under their configured name.** A
  `scanner.conventional` channel's `label:` now travels on the call grant to
  Rdio Scanner and the other scan-type consumers (OpenMHz, Broadcastify Calls),
  so it appears as the talkgroup label instead of the opaque positional
  synthetic ID (`0x80000000|idx`). The per-channel label takes precedence over
  the numeric-ID `talkgroup_file` roster lookup, so no CSV entry is needed — and
  a pure conventional-scanner deployment with no trunked system gets readable
  channel names too. No config changes; channels with no `label:` are unchanged
  (issue #1105).

## [v0.9.9] — 2026-08-19

### Added

- **`sdr.sidecar` mounts an external IQ producer as a virtual tuner.** A sidecar
  is any process that owns a radio and streams raw IQ over a FIFO, TCP or UDP —
  a UHD/RFNoC program, a GNU Radio flowgraph, a vendor tool with no SoapySDR
  support — steered by a 5-byte UDP command protocol whose opcodes are
  `rtl_tcp`'s, so a tool that already speaks those works unmodified. It keeps
  hardware and DSP that would need CGO out of GopherTrunk's process while it
  still sees a real tuner. See `docs/reference/sdr-sidecar.md`.

- **Diversity: an offline instrument for deciding what to ship, and an MMSE-IRC
  combiner to feed it.** `TestDiversityCombinerReplay` now measures coherence
  BOTH on the wideband stream and after the per-channel DDC — the number that
  says whether the wideband single-gain combine is the limitation on a given
  pair of antennas — and scores eight arms instead of four, including
  per-channel (post-DDC) combining and blind IRC. `internal/dsp/diversity` gains
  `IRCCalibrator`, which steers a spatial null at a directional interferer that
  MRC amplifies: +23.6 dB on the synthetic co-channel scene **given a training
  sequence**, and measurably nothing without one, because a blind channel
  estimate returns a power-weighted blend of every signal present. That is why
  it is not offered as a driver mode — the driver combines the wideband stream,
  where no training sequence exists. Nothing changes by default.

- **The MRC health line reports a calibration that has gone stale.** A combiner
  that locks once and then fails the coherence gate on every window afterwards
  keeps applying a gain measured minutes ago; the line reported that as healthy
  because `calibrated` was still true. It now WARNs after three quiet intervals
  and names the wideband-combine limitation as the likely cause.

- **The diversity capture sidecar records the device args, antenna ports, centre
  frequency and gain.** All four were declared and never written, so a replay
  could not tell which channel to tune to or what hardware produced the branches.

- **Name radios and talkgroups from the web console, and keep the names.**
  The Radio IDs and Talkgroups detail panels now carry Name / Description
  fields (and Owner for a radio), committed on blur or Enter. A radio or
  talkgroup that appears in no `rid_alias_file` / `talkgroup_file` is created
  rather than rejected — previously `PATCH /api/v1/rids/{id}` returned 404 for
  exactly the radios worth naming, since a radio showing up live is by
  definition not in a file yet, and `PATCH /api/v1/talkgroups/{id}` had no name
  field at all. With `storage.path` set the names persist to a new `labels`
  table and are re-applied over the alias files at startup; without it they
  stay in memory as before. The on-disk files are never rewritten — an
  **Export names → CSV** link on each panel downloads them in the alias file's
  own format so they can be folded back in by hand.

- **`sdr.soapy_remote[].verbose_debug` traces the RPC conversation.** Logs every
  control-channel request and response to that server — decoded call name and
  arguments plus a hex dump of the frame — at DEBUG. The SoapyRemote wire
  carries no schema, so a server-side `~SoapyRPCUnpacker: Unconsumed payload
  bytes N` never says WHICH call was mis-shaped; this is the other half of that
  conversation, and the decoded arguments line up directly against upstream's
  `ClientHandler.cpp`. Per endpoint, off by default, needs `log.level: debug`.

### Fixed

- **Conventional/analog scanner recordings no longer end in a loud multi-second
  noise tail** (issue #1090). The scanner-side hangtime debounce (#1091) fixed
  when a call *ends*, but for the whole hangtime window the composer's FM chain
  kept demodulating carrier-less receiver noise — loud out of an FM
  discriminator regardless of RF level — and the audio AGC amplified it toward
  full scale. The scanner now publishes its live, debounced squelch decision and
  the FM chain follows it: while squelch is closed the audio AGC freezes and the
  recorded/streamed PCM fades to silence within ~10 ms, resuming when real
  activity returns. No config changes; analog-trunk voice channels
  (Motorola/LTR/MPT 1327) are unaffected.

- **A config whose only SDR source is a network one now has a radio.** Pool
  construction was gated on `sdr.devices`, `baseband.replay` and `sdr.rtl_tcp`
  only, and the network drivers are registered inside that block — so a config
  with just `sdr.soapy_remote` or just `sdr.ka9q_radio` registered no driver at
  all and the daemon started quietly with nothing to demodulate.

- **Ctrl-C no longer takes 30 seconds.** `Daemon.Close` stops the HTTP server
  first, and `http.Server.Shutdown` waits for active non-hijacked requests
  without cancelling them — so an attached SSE / live-audio / siglab subscriber
  held the whole 30 s drain window open, while the bus that would have ended
  those handlers is closed at the very end of teardown. The server now signals
  its streaming handlers at the top of shutdown; the 30 s is a cap for a handler
  that misses the signal, and reaching it logs a WARN instead of passing as a
  clean exit. `GRPCServer.Stop` is bounded too (an open `StreamAudio` made
  `GracefulStop` wait forever), and each teardown stage that owns goroutines,
  sockets or hardware now names itself in the log when it runs slow.

- **The SoapyRemote and rtl_tcp stream read loops honour ctx cancel.** Both
  checked `ctx.Done()` only between reads and then parked in `io.ReadFull`
  behind a 30 s deadline, so a cancel arriving while the server was quiet — the
  normal state at shutdown — was not seen until that deadline expired.

- **Call history search by talkgroup returns rows.** The web client read the
  wrong key off the `/api/v1/calls/history` response (`rows` instead of
  `calls`) and fell back to an empty list, so the History panel had rendered
  "No calls in the daemon's call log for this filter" for every query since the
  file was written. The daemon, the filter and the SQL were all correct.

- **Call-history rows carry `algorithm_id`, `key_id` and `source_alpha`.** The
  storage row held them and the SPA already declared them, but the API DTO
  dropped all three, so the History table's Source column and its encryption
  badge could never populate.

- **SoapyRemote MRC diversity now actually uses the second receiver.** On a real
  USRP B210 the first cut streamed only RX0: RX1 stayed dark, and disconnecting
  RX0's antenna dropped the whole stream to the noise floor even with a good
  antenna on RX1 (issue #1062). Three defects, all in the diversity path only:
  **(1)** gain and frequency correction were programmed on channel 0 only, on the
  theory that the phase calibration's complex gain absorbs a branch imbalance —
  it does not absorb an *unconfigured* receiver, which comes up at the driver
  default (0 dB on UHD) and is then discarded by the maximal-ratio |h|² weight.
  Every open RX channel is now gained and corrected. **(2)** The phase
  calibration was hardwired to anchor on branch 0, so a silent RX0 never cleared
  the calibration floor and the combiner sat in passthrough emitting RX0's noise;
  it now anchors on whichever branch is actually receiving, so one live receiver
  is enough. **(3)** The datagram was split into equal per-channel blocks, but
  SoapyRemote sends the first N-1 channels as full-stride blocks and shortens
  only the last one to the header's `elems` count — on any short transfer that
  slid branch 1 into the tail of branch 0, de-aligning the branches and anchoring
  the calibration on garbage. The stride is now derived from the header. Also
  new: a per-branch level line at stream start and every 30 s, which turns into a
  WARN when a branch is dead or the remote delivers fewer channels than
  requested, so a dark receiver is visible in GopherTrunk's own log instead of
  requiring `SoapySDRServer`'s UHD debug output. Single-channel streams are
  unaffected. Still experimental pending an on-air A/B.

## [v0.9.8] — 2026-08-15

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.9.7] — 2026-08-14

### Security

- **Bumped the Go toolchain to 1.25.13 and `golang.org/x/net` to v0.55.0** to
  clear the CVEs govulncheck reports against the pinned toolchain: seven Go
  standard-library advisories fixed in go1.25.13 (`net/url` GO-2026-6218,
  `html/template` GO-2026-6091, `crypto/tls` GO-2026-6090, `net/http`
  GO-2026-6089, `encoding/xml` GO-2026-6088, `encoding/asn1` GO-2026-5972) and
  the `x/net/idna` Punycode advisory GO-2026-5026. Toolchain/dependency bump
  only — no code changes.

### Added

- **SoapyRemote: experimental phase-coherent MRC diversity over two RX channels.**
  A new `diversity: mrc` option on a `soapy_remote` source opens RX channels 0
  and 1 and phase-coherently maximal-ratio-combines them into one maximised-SNR
  stream, for shared-LO front-ends (USRP B210 / AD9361 and clones) whose RX0↔RX1
  phase relationship is a constant per tune. It reuses the existing
  `dsp/diversity.StaticCalibrator`: a one-time phase calibration is taken on the
  first signal-bearing window after each tune (no per-sample tracking), and the
  combined stream feeds the normal decode pipeline unchanged. Default (unset) is
  the ordinary single-channel stream — byte-identical to before. **Experimental
  (issue #1062):** the 2-channel wire de-interleave and the calibration trigger
  are validated in unit tests but not yet confirmed against a live dual-RX
  server; the feature is opt-in and cannot affect single-channel users.

### Fixed

- **TETRA DMO no longer grants and opens a recording on an idle channel, and now
  grants for every real transmission.** On air, `protocol: tetra-dmo` started a
  call and a recording session about 230 ms after the daemon came up — before any
  control-channel lock, with nobody transmitting — and then never granted again,
  so an operator's actual 10 s PTT produced no recording at all. Both symptoms
  were the same root cause: a DNB was detected purely by an 11-dibit
  training-sequence correlation at tolerance 2 under eight matched filters, which
  fires roughly **18 times a second on noise**, and a DMO channel is silent
  between transmissions. Four of those false detections were enough to grant, and
  the steady rain of them meant the "traffic drought" that re-arms the grant edge
  could never elapse. Every DNB is now qualified against the 255-dibit TETRA
  timeslot grid before it counts as traffic: a real transmission comes from one
  radio on one clock, so all of its bursts share one slot residue, while
  correlator false alarms spread uniformly across all 255. The grant additionally
  requires a real DSB lock, and the drought is evaluated on the IQ stream rather
  than only when a burst arrives, so silence actually re-arms it. The decode
  status line now reports `dnb_qualified` alongside the raw `dnb_total`, so the
  false-alarm rate stays visible. Trade-off: a grant now lands ~0.5 s into a
  transmission rather than instantly. (Refs #1003)

- **A TETRA DMO call no longer burns CPU brute-forcing the colour code, starving
  its own audio.** The voice chain re-ran the full 64-colour `RecoverDMColourCode`
  search over its entire, still-growing burst buffer on *every* arriving burst —
  roughly 450 000 Viterbi decodes per call, on exactly the calls (encrypted or too
  weak) that cannot be recovered anyway. That is enough to stall the same-carrier
  IQ tap feeding the chain, which then logged `same-carrier voice tap dropped IQ
  to a lagging voice consumer`. Recovery now runs at most six passes over a
  bounded scoring window, matching the control pipeline's existing budget, while
  still keeping every buffered burst so the start of the transmission is decoded
  retroactively into the recording.

- **The DMO end-of-call log no longer claims a colour code it never recovered.**
  A call that decoded nothing reported `colour=0 colour_known=true`, which reads
  as "recovered colour 0" and sends the investigation after the wrong thing. The
  fallback that picks colour 0 in order to decode *something* is now distinct from
  a recovery that actually cleared the confidence gate (`colour_recovered`).

- **"symbol: poor" no longer latches permanently on TETRA, TETRA DMO and DMR
  systems.** The web panels' "Auto" mode resolved the symbol-stream receiver from
  a field that is only ever populated for P25 Phase 1 systems, so a non-P25 rig
  fell back to a **P25 C4FM** receiver. Demodulating a π/4-DQPSK carrier that way
  produces a meaningless — but non-empty — 4-level soft track, from which the
  panels computed an MER-like SNR around 9 dB and bucketed the symbol quality as
  "poor" for ever, sitting confusingly next to a correct "decode: clean". The
  daemon now reports a protocol-aware `symbol_proto` per device and the panels use
  it, which also stops an extra, wrong receiver being spun up per open panel. The
  symbol-quality tooltip now names which measurement produced its verdict.

- **One talkgroup is one row in Active calls.** The same talkgroup could occupy
  three rows at once — because the roster keyed rows on source, timeslot and
  frequency while the daemon reports followed and control-channel-observed calls
  from two separate maps — and the "Active calls" stat tile could read `0` above a
  visible call row, because the tile counted the raw poll response while the
  roster rendered the linger-augmented list. Rows are now de-duplicated per
  talkgroup (preferring a live, followed call) and the tile counts the rows
  actually shown. The client-side chip for a just-ended call is now labelled
  `ended` rather than `observed`, which collided with the daemon's own meaning of
  "observed" (announced on the control channel but not tuned — shown as `untuned`).

- **A camped conventional / direct-mode system now actually reports itself as
  camped.** The camp-on-idle state added for conventional DMR, DMR Tier I and TETRA
  DMO was overwritten at the top of every hunt round, so it survived only the few
  microseconds between being set and the next dwell starting — against a whole dwell
  spent reporting `hunting`. Three things fell out of that: the Scanner panel's
  `camped` badge (with the frequency it is parked on) never rendered, the log line
  that is deliberately de-spammed to fire once on entry fired on *every* dwell
  instead — roughly 25 INFO lines a second on a quiet channel — and the regression
  test for the feature was left sampling a state that is almost never true, so it
  failed under CI load. Camping is now durable: a re-dwell on an idle channel is the
  camp, not a fresh acquisition attempt. (Refs #1036)

- **Conventional DMR (IPSC) and other camp-on-idle systems no longer spam
  "hunt failed" while simply idle.** A conventional DMR / IPSC repeater has no
  continuous control channel — it sits silent between transmissions — but the
  control-channel supervisor treated a dwell that ended without a lock as a
  failure: it logged `cchunt: hunt failed — no control-channel lock`, published a
  `cchunt.failed` event, and backed off exponentially (up to 60 s), so the
  channel was often retuned away right when someone keyed up. Protocols that
  legitimately camp on a fixed idle channel — conventional DMR (`dmr-tier2`),
  DMR Tier I (`dmr-tier1`), and TETRA DMO (`tetra-dmo`) — now enter a new
  **`camped`** hunt state instead: the supervisor keeps re-dwelling on the
  frequency (no backoff, no failure event) so the decoder catches the next burst
  and locks. Trunked systems (P25, DMR Tier III, TETRA TMO, …) are unchanged — an
  idle hunt is still a real failure for them. (issue #1036)

- **Conventional scanner recordings no longer run long or hang open on brief
  noise.** A `scanner.conventional` channel released a call only after `hangtime_ms`
  of continuous below-squelch silence, but the trailing-edge logic let a *single*
  above-threshold IQ chunk (~2 ms — a carrier tail, impulse noise, intermod, or a
  momentary tone-detector dropout's recovery) zero the whole countdown. On a
  channel where such blips recur faster than the hangtime, the countdown could
  never complete and the recording stayed open indefinitely, ending only on some
  unrelated event. The scanner now de-bounces renewed activity: carrier (and tone,
  when gated) must be present for a sustained window — new `activity_debounce_ms`,
  default 50 ms — before it resets the countdown, and a new `squelch_hysteresis_db`
  margin (default 3 dB) keeps a signal hovering at the threshold from chattering
  the countdown. Both are per-channel with sane defaults, so existing configs need
  no changes. (issue #1090)

## [v0.9.6] — 2026-08-13

### Added

- **TETRA DMO (Direct Mode Operation) now decodes in the daemon.** A new
  `protocol: tetra-dmo` (aliases `dmo` / `tetra_dmo`) camps a direct-mode
  frequency, locks on the Direct Mode Synchronisation Burst (DSB), auto-recovers
  the DM colour code, and decodes the Direct Mode Normal Burst (DNB) TCH/S speech
  train to voice on the same carrier — no separate traffic channel. Previously a
  DMO capture had to run through the TMO control-channel pipeline, whose burst
  geometry does not match DMO, so it appeared to "lock" (the DSB SCH/S is
  colour-0-scrambled like a TMO BSCH) but produced no grants and no audio. The
  new pipeline reuses the offline-validated DMO decoders behind a bounded
  streaming burst extractor. Configure with `protocol: tetra-dmo` +
  `control_channels: [<freq>]` (optional `tetra_colour_code` overrides colour
  recovery). The DM call-control protocol (EN 300 396-3 source/destination SSI,
  group) is not yet decoded, so a DMO call records without a talkgroup identity
  (filed under group `0`); and this path is validated offline/synthetically but
  not yet A/B'd against a real on-air DMO capture (see docs/reference/tetra-dmo.md).

### Fixed

- **Conventional scanner channels now record audio.** A `scanner.conventional`
  (analog FM) channel detected activity, opened a synthetic call, and named a WAV
  path, but no file was ever written. The scanner holds the voice SDR's
  single-consumer IQ stream open for the whole dwell (to watch squelch/tone), so
  when the composer's FM voice chain tried to open a *second* `StreamIQ` on the
  same physical device the driver rejected it with `rtlsdr: stream already
  active`; the chain never started and no PCM reached the recorder. The scanner
  now streams through the device's iqtap broker and the composer's FM chain
  Subscribes to that fan-out instead of opening a colliding second stream, so it
  receives copies of the exact IQ the scanner is already reading during the call.
  (issue #1075)

- **The Plots signal-quality banner no longer reads like a bogus symbol rate.**
  The banner's "N symbols" figure is the count of symbols in the rolling
  signal-quality analysis window (capped at 4000), but sitting directly above the
  constellation's "18000 sym/s" it looked like the symbol rate stuck at 4000. It
  is now labelled "N sym analysed" with a tooltip clarifying it is the analysis
  window, not the rate.

## [v0.9.5] — 2026-08-12

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.9.4] — 2026-08-11

### Added

- **HackRF Pro is now identified as such, and its narrowband filter is
  configurable.** GopherTrunk reads the firmware's board ID at open, so a HackRF
  Pro (board ID 5, *Praline*) now reports `HackRF Pro` — and a HackRF One R9
  (board ID 4) `HackRF One R9` — in `gophertrunk sdr list`, the Devices panel,
  and the startup log, instead of being lumped in with the original HackRF One.
  Two new per-device options expose the Pro's RF-path features: `narrowband_filter:
  true` engages the Pro's switchable narrowband anti-alias filter (tighter
  adjacent-channel rejection for narrowband voice like P25, at the cost of usable
  bandwidth), and `fpga_dc_block: true` strips the zero-IF DC-offset spike in the
  Pro's FPGA before samples leave the device — a hardware alternative to the P25
  voice path's software DC-block that also cleans the control channel (measured
  on hardware: raw-stream DC magnitude drops to zero). Both are ignored, with a
  startup warning, on any board without the hardware. (The Pro's 16-bit
  extended-precision RX mode is not included: it's unimplemented in the released
  Pro firmware — `fpga_init` only programs the standard bitstream and the SGPIO
  capture is hardwired to the 2-byte format — so it can't be driven from the host
  yet.)

- **`dc_avoid` now also protects voice grants, not just the control channel.**
  On a zero-IF dongle (HackRF, RTL-SDR) a granted voice carrier tuned exactly
  on-channel sits directly on the front-end DC spur / LO self-mixing / I/Q
  image. That corruption leaves a healthy *average* EVM but biases the specific
  symbol decisions the frame-sync word rides on, so the sync correlator misses
  and voice grants decode zero LDUs while the short, heavily-FEC'd control
  channel still limps through — a system that locks its CC but never produces
  audio. `dc_avoid: true` on a `role: voice` device now offset-tunes each
  granted call's LO (by `dc_avoid_offset_hz`, default `sample_rate/4`) and mixes
  the carrier back to baseband before the composer sees it, the same technique
  SDRTrunk/OP25 apply by channelising every carrier off-DC — extending the
  existing control-only offset tuning (issue #402) to the per-grant voice path.
  Measured on a HackRF Pro against a marginal simulcast P25 system: an
  on-channel capture demods at ~21 % EVM with 0 frame-sync hits (0 LDUs), while
  the same signal offset-tuned lands ~10 % EVM and locks (66 NIDs); on the air,
  voice went from never decoding to clean IMBE audio. The composer is unchanged
  — the offset is fully encapsulated in a per-device tuner wrapper.

- **The HackRF front-end RF amplifier is now configurable via `rf_amp`.** The
  HackRF has no true AGC, so `gain: auto` uses a fixed LNA/VGA split with the
  front-end amp off. Setting `rf_amp: true` on a device turns the amp on for the
  auto preset, lowering the noise figure by ~14 dB to recover a weak-signal site
  (matching SDRTrunk's amp-on default) — but because it adds gain ahead of
  everything it can overload a front end near a strong transmitter, so it is
  opt-in and off by default. Manual (positive) `gain:` values are unaffected, and
  the option is ignored, with a startup warning, on a device without a switchable
  amp.

### Fixed

- **TETRA radio IDs still leaked into recordings as phantom talkgroups when a
  group grant was missed.** On a same-carrier site a group call's first
  control-channel message is a source-less notification (`SourceID==0`, `dst=` the
  calling radio's own SSI); the engine holds it 500 ms for the authoritative group
  grant (`src=SSI dst=GSSI`) to supersede it. Under marginal RF that grant is
  sometimes never decoded, so the hold flushed into a recording filed under the
  radio ID as if it were a talkgroup (`recordings/<sys>/<radioID>/…`). The prior
  safety only dropped the flush when the SSI was already a *known* radio — which
  missed a radio never heard transmitting, and fired too late for one learned only
  after the call opened (the retraction cleans the Talkgroups/observed lists but
  never a live recording). A source-less TETRA notification is addressed to the
  paged radio's own SSI, so a never-superseded one is now flushed as an
  **individual** call to that SSI: filed under `recordings/<sys>/individual/<SSI>/`
  with `"individual": true`, never masquerading as a talkgroup, and no longer
  dropped (the voiced audio is preserved). No group is guessed; a call whose group
  grant was entirely missed keeps the honest individual-call label rather than a
  fabricated talkgroup, so its `srcList` reflects that (reconstructing the full
  multi-talker list would require attributing the call to a group GT never decoded).

## [v0.9.3] — 2026-08-10

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.9.2] — 2026-08-09

### Fixed

- **DMR 2-slot voice: a wrong same-slot cadence guess could garble a whole
  call and never recover (reopened #644).** When a call opens on a section
  whose embedded Link Control doesn't decode, the interleaved decoder picks
  the same-slot stride (264 vs 288 dibits) by AMBE Golay-FEC quality. That
  guess was frozen for the rest of the call — and because a wrong stride
  slices every later burst across the timeslot boundary, the CRC-valid LC
  that would correct it can never reassemble, so one confident-but-wrong
  guess produced persistent "sounds-encrypted / DJ-scratch" garble. An
  FEC-quality lock is now **provisional**: a later CRC-valid embedded LC (or
  a later clear FEC winner at a different stride) overrides it and re-locks
  the correct cadence, after which the LC lock is authoritative. Single-slot
  (Tier I) decoding is unchanged. Pinned by
  `TestInterleavedDecoderLCOverridesWrongProvisionalCadence`.

## [v0.9.1] — 2026-08-07

### Added

- **DMR now auto-corrects a small residual tuner carrier offset.** The
  narrowband DMR C4FM decoder tolerates only ~±75 Hz of carrier error before
  the 4-level slicer mis-decides and nothing decodes (issue #836) — at 446 MHz
  even a fraction of a ppm exceeds that. The receiver now runs the same coarse
  AFC the P25 Phase 1 decoder already used (issue #275), recentring the symbol
  eye, so a lightly-mistuned dongle (up to roughly ±2 ppm) decodes without
  hand-setting `sdr.ppm`. Grossly-mistuned dongles still want a measured
  `sdr.ppm`; automatic correction of large offsets is a follow-up.

- **Conventional DMR / IPSC repeaters now report "site alive" from their idle
  beacons.** On a `dmr-tier2` channel that parks on a fixed carrier with no
  control channel, the periodic idle beacon a repeater emits between calls (a
  CSBK Preamble / broadcast burst carrying valid sync + colour code but no
  voice) is now recognised: a CRC-valid CSBK marks the site alive, is counted
  in the wideband engine's per-channel diagnostics (`beacons`), and logs a
  rate-limited status line — instead of being ignored or, worse, surfaced as a
  decode error. Between-beacon noise on the parked channel stays silent. Groundwork
  for conventional/IPSC monitoring (issue #1036).

### Fixed

- **macOS: RTL-SDR (R820T) dongles failed to open with "no supported tuner
  detected."** On Apple silicon the tuner's first I²C-bridge burst write could
  STALL the USB control pipe (IOKit `kIOUSBPipeStalled`, `kern_return
  0xe000404f`); unlike the Linux (`EPIPE`) and Windows (`ERROR_GEN_FAILURE`)
  backends, the macOS backend didn't recognise this as the recoverable stall it
  is, so the existing R820T cold-boot burst-write retry never fired and tuner
  init aborted — leaving a plainly-present dongle reported as having no tuner.
  The macOS backend now maps the IOKit stall to the shared retry path, matching
  the other platforms. (#1038)

## [v0.9.0] — 2026-08-06

### Added

- **On-air call priority now reaches the webhook sinks.** The completed-call
  and grant `broadcast.webhook` payloads already carried the emergency flag but
  not the signalled priority level (the low 3 bits of the P25 / DMR Service
  Options octet, or the TETRA CMCE Call priority); both now include a `priority`
  field, matching what the call log and `/api/v1/calls` already surface, so a
  webhook consumer can rank calls the way the local UI does.

- **Unit-to-unit / private calls are now flagged in call history.** The
  `Individual` grant flag (the call's `group_id` is a target radio address,
  not a talkgroup) already reached the live-grant API but was dropped from the
  call record, so a followed private call was indistinguishable from a group
  call in history and its 24-bit target rendered as a phantom talkgroup. Each
  call record now carries an `individual` field (persisted at call start and
  latched on at call end for TETRA, which cannot flag a unit-to-unit
  destination on first sighting), returned by the `/api/v1/calls` endpoint.

- **Call history now shows who was talking, not just the RID number.** Each
  call record carries a `source_alpha` field resolving the source radio's
  alias/name — preferring the operator-curated RID catalogue (`rid_alias_file`)
  and falling back to the most-recently-decoded over-the-air talker alias. The
  alias is persisted to the call log and returned by the `/api/v1/calls`
  history endpoint alongside the existing talkgroup alias, and is re-resolved
  at call end so a compressed grant whose source RID is backfilled mid-call
  still lands with a name.

- **TETRA call priority is now surfaced.** The CMCE parser already decoded
  the mandatory 4-bit Call priority (and derived the emergency flag from it);
  the value now reaches `Grant.Priority` and the call log, extending on-air
  call-priority metadata to TETRA alongside P25 and DMR.

- **rdio-scanner uploads forward the talkgroup tag and group.** The RdioScanner
  broadcast backend now sends `talkgroupTag` / `talkgroupGroup` when known, so the
  console shows GopherTrunk's own tag/group instead of falling back to its static
  per-system config. (The console's system-type label — e.g. "P25" — is not
  settable: the call-upload API has no protocol/type field.)

### Fixed

- **P25 Phase 2 grants could carry a garbage encryption Algorithm ID.** A
  bit-errored MAC Encryption Sync decodes to an Algorithm ID outside the
  TIA-102 registry; the control channel stored any decoded sync and attached
  it to every subsequent encrypted grant, so a single mis-decode leaked a
  plausible-but-wrong `algorithm_id` + `key_id` onto grants (and downstream
  onto the call record / webhook). It now refuses to store an out-of-set sync
  as the reference — the same validity gate the voice path already applied —
  so a protected grant with no valid sync reports encrypted with alg/key 0
  rather than smearing garbage keys. (#924)

- **WebUI live-audio playback: silence, PTT clicks, and dropped calls.** The
  cockpit's live-audio player rebuilt a fresh `AudioContext` every time it
  followed a new call, and on teardown only suspended (never closed) it — so on
  a busy system it hit Chrome's ~6-context-per-page ceiling and went silently
  dead (worst on macOS Chrome). It now reuses a single context and re-points the
  stream in place. A short fade envelope in the ring-buffer worklet removes the
  broadband "DC-spike" click at PTT-in / PTT-out and mid-stream call seams, and a
  follow-hold policy plays the current call to completion before advancing to the
  newest — instead of cutting it off the instant a newer grant appears ("eating
  conversations"). No theme or layout changes.

- **DMR call-startup "scratch" is now squelched.** The AMBE+2/DMR decoder gained
  the same call-startup acquisition squelch the P25 IMBE decoder already had:
  while the receiver is acquiring lock, the FEC resolves the marginal dibit
  stream to random-but-valid AMBE+2 parameters that synthesise as a loud burst at
  the start of a transmission. Output is now muted until a sustained run of
  stable-pitch voiced frames confirms real speech (failsafe-released after ~2 s),
  removing the per-PTT onset scratch. Opt-in and enabled per call by the
  recorder; the raw decode path stays byte-identical. (The residual synthetic
  timbre of software AMBE+2 across a whole call is intrinsic to software decode.)

- **Mid-call emergency / priority was still dropped at the call record.**
  The engine backfills a followed call's Emergency and Priority (decoded on
  the traffic channel, since a DMR Tier III / P25 Phase 2 grant carries no
  Service Options) onto the bound grant, but the call-log end update only
  persisted the backfilled encrypted flag and source RID — so an emergency
  Tier III call was still written non-emergency at priority 0. The end update
  now latches emergency on and takes a non-zero priority, the same
  never-downgrade discipline it already applied to encrypted.

## [v0.8.9] — 2026-08-05

### Added

- **`gophertrunk replay -record-voice -out-dir <dir> -freq <Hz>`** decodes and
  records voice from a capture, not just control-channel locks/grants. It wires
  the production voice path (trunking engine → voice composer → recorder) onto
  the replay decode: grants bind a same-carrier voice source fed by the decode's
  own channelized IQ, and each followed call is written as `.wav`/`.raw`/`.json`.
  Best for conventional systems whose voice rides the decoded carrier (DMR
  Tier II / IPSC, TETRA) — it's the offline way to validate that a capture
  produces audio, and the reproduction vehicle for #1036. Requires `-freq` (a
  grant with frequency 0 is dropped) and does not support `-auto-tune` (use
  `-tune-hz`). Backed by a new siglab `Config.Bus` / `Config.OnChannelIQ` seam.

- **On-air call priority is decoded and surfaced.** The call's signalled
  priority level — the low 3 bits of the P25 / DMR Service Options octet —
  is now carried on the grant (`Grant.Priority`), persisted to the call log,
  and returned by the `/api/v1/calls` history endpoint, so an operator can
  see which calls the radios flagged as high-priority alongside the existing
  emergency / encrypted metadata. Decoded from P25 Phase 1, P25 Phase 2, and
  DMR (group and unit-to-unit voice LCs). This is the calling radio's
  requested priority (distinct from a talkgroup's operator-configured
  priority); engine preemption is unchanged.

- **Followed DMR calls (Tier III / Tier I) end promptly on the Terminator.**
  The voice chain now detects the Terminator-with-LC burst on the followed
  traffic channel — reusing the trusted control-path FEC chain (slot-type
  Hamming, BPTC, RS(12,9) terminator seed) so a garbled data burst can't
  forge an end-of-call — and publishes a `call.release` for the matching
  group, so the engine tears the call down at once instead of waiting out
  the hangtime. Extends the Tier II conventional prompt-release to followed
  calls; strictly additive (the hangtime path still ends a call whose
  terminator never decodes).

- **DMR Tier II conventional calls end promptly on the Terminator.** The
  decoder now publishes a `call.release` when it sees the explicit
  Terminator-with-LC burst, so the engine tears the call down at once
  instead of waiting out the composer's hangtime / no-voice timers — the
  same prompt-teardown TETRA already drives from D-RELEASE. Recorded call
  durations match the air more closely.

- **DMR private (unit-to-unit) calls route and attribute correctly on
  interleaved carriers.** The 2-slot `slotRouter` now binds a private call's
  timeslot from its unit-to-unit embedded LC (by called subscriber), instead
  of only recording it via the phase fallback, and the voice chain learns the
  call's source radio from a unit-to-unit LC too — so talker-alias / GPS
  metadata is attributed to the caller on private calls, not just group calls.
  Completes the unit-to-unit voice-follow work.

- **DMR private (unit-to-unit) calls are now followed.** A Tier II
  conventional channel dropped any non-group Voice LC Header, so DMR private
  calls were invisible — no grant, never followed, never recorded. The
  conventional decoder now publishes a grant for a unit-to-unit voice LC
  (marked `Individual` so the called subscriber isn't listed as a
  talkgroup), and the call is followed on the tuned frequency like a group
  call.

### Fixed

- **Encrypted / emergency DMR Tier III calls were logged clear.** A DMR
  Tier III channel-grant CSBK carries no service-options octet, so a
  followed call's encrypted / emergency / priority state never reached the
  call record even though those bits are decoded on the traffic channel. The
  DMR voice chain now backfills them (plus the source RID) from the embedded
  voice LC via the in-call `CallSourceUpdate` path the P25 Phase 2 chain
  already uses — so an encrypted Tier III call is now recorded as encrypted.

- **Conventional DMR (Tier II / IPSC) voice never recorded (#1036).** A
  conventional DMR repeater carries voice on the *same* carrier it emits Voice
  LC Headers on, but the daemon's same-carrier voice tap was gated to TETRA
  only — on the assumption that "for P25/DMR voice is always on a different
  carrier," which holds for trunked Tier III but not conventional Tier II/I. So
  a single-SDR conventional DMR system had no voice source: the grant fired,
  found no voice device, was dropped, and nothing recorded (the decode itself
  was fine end to end). Same-carrier voice taps are now registered for
  `dmr-tier2`/`dmr-tier1` too (two, for the 2-slot carrier). Trunked Tier III
  and P25 still register none, so their "no voice SDR" diagnostic is preserved.

- **Trailing voice frames dropped at the end of a transmission.** When a call
  ended, the recorder finalized and deleted the recording session on
  `CallEnd` while the composer's voice chain was still draining its buffered
  audio in parallel (two independent event-bus subscribers, no ordering) — so
  the last speech frames the chain wrote during teardown landed on an
  already-deleted session and were silently dropped. This was most visible on
  TETRA same-carrier calls, whose shared-demux owner worker could still be
  draining queued bursts when the chain reported done. The recorder now defers
  finalize until the composer signals the chain has fully drained (with a
  safety timeout so a dropped `CallEnd` can't hang a recording), and the
  same-carrier chain waits for its owner worker to finish draining before
  reporting done. Digital voice (TETRA/DMR/P25/ProVoice) keeps its full tail.

- **DMR Tier III private-voice grants were mislabelled as talkgroups.** The
  shared grant path never set `Individual`, so a Tier III private
  (unit-to-unit) call's destination subscriber was published as if it were a
  talkgroup — polluting talkgroup discovery. Private-voice grants (standard
  and vendor) now carry `Individual=true`.

- **DMR GPS position decode → live map.** A DMR radio's GPS Info embedded
  Link Control (FLCO 0x08) is now decoded — a 25-bit two's-complement
  longitude and 24-bit two's-complement latitude per ETSI TS 102 361-2,
  cross-checked against the ok-dmrlib reference — and published as a
  `location` event bound to the call's source radio. The existing
  `location_log` storage and web map surface it, so a DMR subscriber's
  position appears on the map alongside P25 the same way. Stationary radios
  that rebroadcast an unchanged fix produce one row, not one per superframe.
  The wire layout is a working model pending on-air capture validation.

- **DMR talker alias decode.** A DMR radio's display name — carried in the
  voice superframe's embedded Link Control as a header (FLCO 0x04) plus up to
  three continuation blocks (0x05-0x07) — is now reassembled and published as a
  `talker.alias` event, the same surface P25 already uses, so the affiliation
  tracker, decoded-message log, API, and TUI attribute the name to the calling
  radio on DMR too. All four data formats (7-bit packed, 8-bit ISO 8859-1,
  UTF-8, UTF-16BE) decode; the header text-bit boundary follows ETSI
  TS 102 361-2 §7.2.18 cross-checked against the ok-dmrlib reference and is a
  working model pending on-air capture validation.

## [v0.8.8] — 2026-08-04

### Fixed

- **Event API reference docs (`docs/api-events.md`).** A stable-contract reference
  for the real-time telemetry surface: the SSE (`/api/v1/events`) and WebSocket
  (`/api/v1/events/ws`) transports and shared event envelope, the full JSON payload
  schema for the ten curated event DTOs (grant, call.start/end, encryption,
  affiliation, registration, unit.request, patch, DMR grant/bandplan), the per-call
  and per-grant webhook payloads, config keys, and reliability caveats (no stream
  auth, no server-side filtering, slow-subscriber drop). Refs #268.

- **Baseband auto-record trigger on control-channel sync loss
  (`baseband.auto_record.on_cc_sync_loss`).** Fires an IQ capture when a locked
  control channel suddenly loses sync (`cc.lost`, which only fires after a genuine
  lock — never for a hunt that never locked), recording the re-acquisition that
  follows. That is exactly the raw IQ needed to debug sync-loss and slow
  warm-up-lock episodes, where the carrier is present but GT fails to re-lock.
  Off by default; pair with `tap: ddc` for small, directly-replayable captures.

- **TETRA in the live Signals/DSP scopes.** The Constellation / Symbol / Histogram
  / Tuning / Mixer scopes gain a **TETRA** mode, plotting the π/4-DQPSK
  constellation (the four ±45°/±135° clusters) and dibits from the TETRA receiver's
  existing soft tap. The offline Signal Lab's deep visuals (EVM/eye/rotation) stay
  P25-only for now.

- **TETRA on the wideband multi-system path.** A `role: wideband` SDR can now
  follow multiple TETRA control channels alongside DMR/P25, so several TETRA
  sites/systems share one dongle. The blocker was never the protocol allowlist —
  the DDC/channelizer banks emitted one bank-global 48 kHz per-tap rate, while
  TETRA's 18000-baud π/4-DQPSK needs 144 kHz; `tuner.DDCBank` now supports per-tap
  output rates (`AddTapAtRate`), and the wideband engine gives each tap its
  protocol's rate and forces the per-tap DDC strategy when TETRA is present (the
  polyphase channelizer can't emit 144 kHz). The wideband path multiplexes
  control channels; TETRA voice grants still follow on a `role: voice` SDR.

- **Live signal level (dBFS) in the Scanner cockpit.** The locked carrier's mean
  channel power is surfaced per system as a numeric read-out + bar, so an operator
  can aim an antenna / trim LNA gain against a live number instead of only the
  clean/marginal/poor quality pill.

- **TETRA network identity on the Systems page.** A TETRA system's decoded MCC/MNC
  (MNI), Location Area and colour code are now surfaced in place of the P25
  WACN/RFSS/Site fields, which have no TETRA analogue.

- **Autotune measure/log spam on TETRA.** At debug level a TETRA control channel
  emitted the autotune measurement + "suggested error" lines every second, always
  with `applied_hz=0` — the correction is only consumed by the P25 Phase 1 path, so
  measuring and logging it for TETRA was dead work. The sampler now gates on a
  narrower marker (only P25 Phase 1), leaving the #815 carrier-offset WARN intact.

- **TETRA individual calls reported as "tg == src".** A point-to-point (individual)
  call was surfaced as a phantom talkgroup whose ID equalled the transmitting
  radio's — "calling yourself." TETRA's MAC can't distinguish a group SSI from an
  individual SSI, so a call addressed to a subscriber ISSI was misread as a group.
  Using the invariant that a party can never equal the call's own identity, such
  calls are now flagged Individual with no self-source, and the self-referential
  talker update is suppressed.

- **DC spur leaked into TETRA voice under heavy multislot traffic.** Same-carrier
  TETRA voice rides the control carrier at 0 Hz offset, so the zero-IF front end's
  DC spur (worsened by ADC-clipping/IMD as concurrent-call power rises) sat on the
  wanted signal and biased the π/4-DQPSK differential decode; nothing in the voice
  path removed it. A first-order complex DC-block high-pass is now applied on the
  TETRA voice receivers (safe because π/4-DQPSK has a spectral null at DC), leaving
  the control-channel path untouched.

- **TETRA recordings ended a beat early.** On the solo voice path a control-channel
  D-RELEASE cancelled the chain immediately and dropped IQ still buffered in its
  channel; that in-flight tail is now drained before teardown. (Raising
  `voice_hangtime_ms` does not help — hangtime governs SDR release, not digital
  audio length.)

- **TETRA control-channel grant spam.** TETRA re-announces an active call's grant
  every multiframe; each was published as a separate `KindGrant` event (~3.7 per
  call). Identical grants are now de-duplicated per `(group, carrier, timeslot)`
  within a short window, while an enriched re-grant (backfilled source, emergency)
  still publishes.

## [v0.8.7] — 2026-08-03

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.8.6] — 2026-08-01

### Fixed

- **Push grant webhook (`broadcast.grant_webhook`).** A new outbound sink POSTs
  one JSON object per control-channel grant the moment GopherTrunk decodes it —
  the push counterpart to the pollable `GET /api/v1/grants` and the live
  `KindGrant` SSE stream, all on one schema. The payload carries the grant as
  decoded (system, protocol, talkgroup, source RID, frequency, P25 site
  identity, timeslot, encryption + algorithm/key), stamped with the decode time.
  Grants are coverage-truthful: a grant whose TSBK carried `source_id=0` is sent
  with `source_id=0`, never backfilled — so the feed reports exactly what the
  control channel saw, the way SDRtrunk's grant log does, letting a consumer
  read the source RID off the grant at call-setup time without holding an SSE
  connection or polling. Off by default; opt in per feed with a URL, optional
  `Authorization` header, and an optional system filter. Refs #915, #268.

- **TETRA DMO (Direct Mode Operation) burst-framing foundation.** First increment
  toward decoding TETRA's infrastructure-less peer-to-peer mode (ETSI EN 300 396-2,
  part 2 — radio aspects): a burst detector/slicer for the Direct Mode
  Synchronisation Burst (DSB) and Normal Burst (DNB) that recovers each burst's
  SCH/S / BKN1 / BKN2 type-5 blocks from a demodulated dibit stream. DMO shares
  TMO's π/4-DQPSK air interface, so this reuses the existing demod, training
  sequences (verified against the DMO spec equations) and scrambler; only the
  DMO-specific burst field layout is new. Not yet wired end-to-end — the DMO
  channel decode, the EN 300 396-3 call-control protocol (source/group SSI, call
  type), and a control-channel-less scanner ingestion path are the remaining
  stages, and none is validated against a real DMO capture yet.

- **TETRA recordings split per talker, so every over is attributed to its source.**
  A group call stays on one traffic channel while members key up in turn; GT
  recorded the whole call as one WAV tagged with only the first talker, so a reply
  from a second member had no correctly-attributed file. The per-transmission split
  pipeline P25 already uses (a `CallSegment` boundary rolls the recording to a fresh
  file named from the current source) is now driven for TETRA: on a talker change
  (D-TX-GRANTED → call talker) the engine emits the boundary before backfilling the
  new source, so the closing file keeps the previous talker and the next over opens
  a file named with the new one. Honors the existing `voice_call_grouping` setting
  (default splits per transmission, matching P25; `conversation` keeps one file per
  call). No configuration change.

- **TETRA wakeup / notification grants spawned ghost recordings named after a
  radio ID.** On a group call the SwMI sends a source-less notification (an
  Energy-Economy wakeup page, `SourceID==0`, addressed to the calling party's radio
  SSI) 50–400 ms before the authoritative group grant. The engine spawned it
  immediately, creating a ghost call and a WAV directory named after the radio ID
  (`recordings/<sys>/<radioSSI>/…src0…`) that was then torn down when the group
  grant superseded it — fragmenting audio and leaking radio IDs as talkgroups. The
  engine now holds a source-less TETRA notification for a short window (500 ms) so
  the group grant arrives first and cancels it, spawning the one real call under
  the GSSI. The hold keys on `SourceID==0` (not the `Individual` flag, which the
  first notification for a radio is published without), and a notification that is
  never superseded is dropped if it targets a known radio (else recorded under its
  real talkgroup). A genuine unit-to-unit call carries a source, so it is never
  held.

- **Cross-slot audio leaked between concurrent same-carrier TETRA calls.** The
  shared per-carrier voice demux fell back to a "sole active call" CRC gate for
  bursts it could not route by AACH marker — but a single *registered* owner is not
  the same as a single call on the *air*. When another slot carried a call GT was
  not tracking as an owner (a missed grant, a call in hangtime, a wakeup-page
  ghost), that foreign slot's speech funnelled through the one owner's CRC gate and
  bled into its recording (a valid TCH/S CRC proves a burst is speech, not *whose*).
  The demux now judges on-air concurrency from the SB-anchored physical TDMA slot
  (available on ~100% of bursts, unlike the marker) and suppresses the sole-owner
  fallback whenever two or more slots are active, so foreign speech is dropped
  rather than mis-attributed. Clean single-call captures are unchanged.

- **`ccdecoder: decode can't keep up… dropping IQ` (#402) fired at idle CPU on a
  remote USRP.** The decode queue between the IQ forwarder and the decode goroutine
  was a fixed 128-*chunk* buffer. That is only meaningful in seconds when chunks are
  large; SoapyRemote delivers a remote USRP ~369-sample datagrams, so 128 chunks was
  only ~47 ms at 1 MS/s — while the driver's own channel is sized for 400 ms and
  never overflowed, producing attributable decode overruns the driver never saw. The
  queue is now bounded by a wall-clock **sample budget** (~0.5 s) derived from the
  sample rate, so its depth-in-seconds is invariant to how the driver chunks
  delivery. Airspy/B210 (large native blocks) are unaffected.

- **`ccdecoder: iq power very low` DEBUG spam while locked and decoding.** The
  low-power hint fired whenever windowed RMS sat below −55 dBFS with no gate on lock
  state, so a USRP/SDR run at conservative gain (~−60 dBFS, ~55 dB of unused ADC
  headroom) that decoded TETRA cleanly logged it every few seconds. It is now gated
  on `!locked` — a low absolute level only matters when the decoder cannot lock — and
  throttled to 30 s to match the clip / DC-dominant siblings. The Prometheus IQ-power
  gauge still records every window.

## [v0.8.5] — 2026-07-31

### Fixed

- **TETRA demodulator equalizer recovers garbled voice recordings.** On
  concurrent-load captures a residual garble survived the soft-decision TCH/S
  decode: a linear channel / ISI defect (multipath, band-edge group delay) was
  smearing the π/4-DQPSK constellation — the demod-side gap between GopherTrunk
  and radios that equalize. A blind Constant-Modulus-Algorithm equalizer now sits
  between symbol-timing recovery and the differential decoder on the TETRA voice
  path, inverting that channel. Across the reporter's six captures it roughly
  doubles CRC-valid TCH/S burst yield (soft-decision 410→778, ~1.9×; one call
  went 4→207 bursts, another 42→134) with no loss on already-clean captures. On
  automatically (voice path); no configuration change. Refs #764, #771, #1001.

- **Cross-site duplicate-recording suppression (`recordings.dedup`).** When
  monitoring several networked / simulcast sites where the same talkgroup carries
  the same traffic, a call heard on more than one system is now saved once
  instead of once per site. Enable with `recordings.dedup.enabled: true`
  (`window_seconds` defaults to 60): a call whose `(talkgroup, source)` was
  already recorded from a *different* system within the window is skipped. Keying
  on the calling-radio RID (globally unique in a network) means two genuinely
  different calls that share a talkgroup number across systems still both record
  when their sources are known; a re-key on the same system is never suppressed;
  and live monitoring is unaffected (recording-only). Off by default.

- **TETRA radio IDs still surfaced as talkgroups in the live Active Calls list.**
  The engine's RadioID→TGID retraction cleaned the Talkgroups catalogue but not
  the control-only "observed" call set, which is the other half of what the
  Active Calls UI renders: a notification / D-CONNECT bound to the calling party
  creates a provisional call keyed by the radio ID, and the notification-supersede
  only released the pool-bound call, leaving the observed entry to linger as a
  phantom "TG <radioID>". The engine now skips individual / known-radio grants when
  recording observed calls, and retracts any observed call already tracked under an
  SSI once that SSI is revealed to be a subscriber radio.

- **TETRA metrics weren't counting.** `grants_total` was never defined or
  incremented (the metrics event handler had no `KindGrant` case), so TETRA grants
  went uncounted; TETRA voice calls were miscounted under the DMR-named
  `dmr_voice_calls_total` (its per-timeslot increment was gated only on a non-zero
  timeslot, which TETRA also carries); and the curated dashboards asked for a
  `cc_locked` metric the daemon never emits (it exports `control_channel_locked`).
  Added a protocol-labelled `grants_total`, gated `dmr_voice_calls_total` to the
  DMR protocol, and pointed the TUI/web curated panels at `control_channel_locked`.

- **A single-call same-carrier TETRA burst whose AACH usage marker miscorrected
  was dropped instead of decoded.** The shared per-carrier voice demux routes by
  AACH downlink usage marker; on a marginal signal the RM(30,14) AACH occasionally
  miscorrects to a stray marker with no registered owner, so the burst was counted
  as an `ownerless_drop` and its speech lost. When exactly one call is active the
  demux now routes such a burst to that sole call through the class-2 CRC gate
  (the same single-call fallback already used for an undecoded AACH) — the CRC
  rejects a genuinely foreign burst ~255/256, and with one call there is no peer
  to cross-talk into. With ≥2 concurrent calls the burst is still dropped, so the
  cross-talk guarantees are unchanged.

- **TETRA radio IDs leaked into the Talkgroups list.** A notification / D-CONNECT
  addressed to a call's calling party arrives as a bare grant before that SSI is
  known to be a radio, so it was published `Individual=false` and the engine
  auto-catalogued the radio ID as a phantom talkgroup (e.g. `100xxxx` source IDs
  showing up alongside real `102xxxx` talkgroups). The engine now learns which
  SSIs are subscriber radios — any grant's calling/transmitting party (`SourceID`)
  and any `Individual`-addressed destination — retracts a phantom talkgroup
  already catalogued for one (`TalkgroupDB.DeleteDiscovered`, which only removes
  auto-`Discovered` entries, never an operator-catalogued talkgroup), and refuses
  to re-discover a known radio. GSSIs and ISSIs never overlap on a TETRA network,
  so this is safe.

## [v0.8.4] — 2026-07-29

### Fixed

- **`GET /api/v1/grants` — a pollable log of recent control-channel grants.**
  GopherTrunk decodes a source RID off most `GRP_VCH_GRANT` TSBKs, and already
  streams every grant live over the `grant` SSE event; this adds the pollable
  snapshot form so a telemetry consumer can read the source RID (plus talkgroup,
  frequency, channel, site and encryption) straight off the grant — the way
  SDRtrunk's control-channel grant log exposes it — without holding an SSE
  connection. The response reuses the same stable `GrantDTO` schema the SSE
  stream emits, with a per-row `at` timestamp; `?limit=` and `?system=` narrow
  the result. Backed by a bounded in-memory ring (newest-first, always on), so a
  busy system never grows the log without bound (issue #915, reporter fix #2).

- **TETRA control-channel PDUs that span multiple MAC blocks are reassembled
  (MAC-FRAG / MAC-END).** A TM-SDU too large for one MAC block arrives as a
  start-fragment MAC-RESOURCE followed by MAC-FRAG and a MAC-END (ETSI EN 300
  392-2 §21.4.3.3/.4); those continuation PDUs were previously dropped, losing
  the L3 CMCE PDU carried across them (a large D-SETUP's call-identifier→group
  mapping, calling-party SSI, and emergency flag). The channel allocation is
  complete on the start fragment, so the voice grant still publishes immediately;
  the reassembled MAC-END now recovers the full call-control PDU and enriches the
  call with its source and emergency state.

- **TETRA network-configuration report now shows the control channel's uplink.**
  The cell's uplink carrier, derived from the SYSINFO duplex spacing and the
  frequency offset (§21.4.4.1), was computed but dropped before the report; the
  primary control channel now renders its `UPLINK:` frequency alongside the
  downlink.

- **Soft-decision decode on the TETRA grant (SCH/F + SCH/HD) path.** The
  signalling-channel decode on the grant-bearing blocks now uses the per-symbol
  soft (log-likelihood) information when available, falling back to the
  hard-decision Viterbi path, recovering grants on marginal control channels that
  a hard decision drops.

- **TETRA voice recordings on a same-carrier site came out short and garbled
  (low `audio_pct`).** The TCH/S traffic decoder was hard-decision while the
  control channel already ran soft-decision, so on a marginal same-carrier
  signal ~70% of a call's own speech bursts failed the class-2 CRC and were
  dropped; the recorder concatenates only the surviving bursts, so the audio
  played back choppy/robotic (the `recording shorter than call span` diagnostic
  showed `audio_pct` ≈ 30%). The TCH/S channel decode now uses the receiver's
  per-symbol soft (log-likelihood) information — a soft-input rate-1/3 Viterbi
  mother decoder with soft depuncture and descramble, mirroring the existing
  soft SCH path — recovering the ~2 dB of coding gain the hard path threw away.
  Bursts with no soft info still fall back to the hard decoder, so the change is
  never worse than before.

- **TETRA group calls could land on the wrong talkgroup with starved audio when
  the first grant was a notification.** On a same-carrier site a group call's
  first control-channel grant is often a notification / a D-CONNECT addressed to
  the calling party, which arrives before that party is known as a radio ID — so
  it is labelled with the individual's SSI (a phantom talkgroup), carries no
  source, and follows the notification's own downlink usage marker rather than
  the traffic channel's. The recording bound to that provisional identity, and
  when the authoritative group grant for the same physical channel arrived, the
  physical-channel source backfill folded it on as a mere source update — so the
  recording stayed on the wrong talkgroup and kept following the wrong usage
  marker, starving the voice demux (a few percent of the call decoded). The
  engine now supersedes a still-unfinalised, notification-bound TETRA call when
  the authoritative group grant (real GSSI, calling-party source, traffic usage
  marker) lands on its channel, so the recording follows the correct talkgroup
  and marker from the outset. TETRA-gated; P25 same-channel grants are unchanged.

- **TETRA: a corrupt control-channel block whose CRC happened to pass could
  surface a ghost grant on a foreign frequency band.** A false-positive SCH CRC
  (or a slipped bit cursor) produced a bogus voice grant whose carrier resolved
  tens of MHz from the site — e.g. `carrier 6 → 400 MHz` on a 467 MHz cell —
  spawning a phantom call on a band the site does not operate. Grants whose
  resolved carrier sits more than 10 MHz from the control channel are now
  dropped as bit-alignment / CRC artefacts (a site's downlink carriers span at
  most a few MHz).

- **`auto_record` with `tap: ddc` reported `drops=0` even when the DDC grab had
  gaps.** A triggered narrowband capture that fell behind the voice fan-out
  dropped IQ chunks (time gaps that break downstream decode), but the "captured"
  log line always showed `drops=0` — the drop count was only surfaced in a
  separate fan-out warning. The capture now reports the real subscriber drop
  count, matching the wideband tap, so a gappy grab is visible in its own result.

- **TETRA subscriber/talkgroup identities (ISSI/GSSI) were corrupted on a live
  single-carrier site.** The MAC TM-SDU is an LLC PDU (§21.2); its basic-link
  header was not stripped before the L3 CMCE PDU was parsed, so the 3-bit MLE
  discriminator and every address field were misframed and the decoded radio /
  talkgroup IDs were wrong. GopherTrunk now parses the LLC sublayer (`ParseLLC`)
  before CMCE, recovering the correct ISSI/GSSI.

- **TETRA grant frequencies ignored the SYSINFO frequency offset.** The broadcast
  frequency-offset field (0 / ±6.25 / +12.5 kHz, §21.4.4.1) was dropped, so a
  cell whose carrier actually sits at e.g. 469.88125 MHz resolved to 469.875 MHz.
  The offset (with the frequency band, duplex spacing, and reverse-operation
  flags) is now parsed and applied, so grant carriers resolve to their true
  absolute downlink/uplink frequencies.

- **Ghost TETRA recordings from teardown PDUs.** A MAC-RESOURCE whose CMCE PDU is
  a call teardown (D-RELEASE, and now D-DISCONNECT, EN 300 392-2 Table 14.9)
  carries a channel-allocation element for the resource being *reclaimed*, not a
  new call; publishing a grant for it spawned a zero-byte phantom recording. Such
  grants are now suppressed, and D-DISCONNECT is modelled so it tears the call
  down instead of leaking a ghost.

- **Individual (unit-to-unit) TETRA calls were surfaced as phantom talkgroups.** A
  grant addressed to a subscriber ISSI showed the radio ID as if it were a
  talkgroup. Calls are now classified individual-vs-group (any SSI seen as a CMCE
  calling/transmitting party is an individual radio), and an individual-addressed
  grant is flagged as such (`GrantDTO.individual`) instead of being listed as a
  talkgroup.

- **TETRA active-call tracking thrashed on a busy carrier (marker collisions,
  starved audio).** Grants for the same call on one carrier could be keyed as
  separate calls, colliding on the voice tap and starving audio. Same-carrier
  TETRA grants that share a (system, frequency, timeslot) are now folded into one
  call, backfilling the source onto the existing recording.

## [v0.8.3] — 2026-07-28

### Fixed

- **P25 Phase 2 blind CMA equalizer on the traffic-channel receiver
  (`p25_phase2_equalizer: on`).** A new opt-in adds a blind constant-modulus
  (CMA) adaptive equalizer on the Phase 2 symbol stream, after carrier
  recovery and before the differential decode. It removes residual
  inter-symbol interference a real channel leaves on the symbols — RRC
  pulse-shape mismatch, a fractional Gardner timing error, mild multipath —
  which widens the differential-phase decision and costs the outer RS(24,16,9)
  symbol errors on an otherwise-decodable burst. CMA (not decision-directed) is
  used because the H-DQPSK absolute constellation spins π/8 per symbol and has
  no fixed phase grid, so a phase slicer has nothing to lock to; CMA is
  rotation-invariant and drives the modulus toward unity blindly, leaving the
  phase to the differential decode. Through the production receiver, a
  multipath channel that dropped a Phase 2 MAC-payload recovery to a fraction
  of bursts is restored to near-full recovery; a clean signal decodes
  byte-identically (the centre-spike init is transparent). Off by default — an
  AWGN-limited channel gains nothing from equalization, so it is opt-in; pairs
  with `p25_phase2_soft_decision` and `p25_phase2_rs_mode: correct`. (issue #915)

## [v0.8.2] — 2026-07-27

### Fixed

- **P25 Phase 2 outer RS can now error-*correct* weak MAC PDUs
  (`p25_phase2_rs_mode: correct`).** The `p25_phase2_rs_mode` knob gains a
  `correct` (alias `fix` / `ecc`) setting that runs the RS(24, 16, 9) outer code
  as a bounded-distance error corrector — repairing up to t=4 GF(2⁶) symbol
  errors (Berlekamp-Massey + Chien + Forney) before the MAC PDU is parsed —
  instead of the detection-only `on` mode that drops any PDU with a residual
  symbol error. This is the weak-frame recovery path for the completed-call
  source-RID gap: a traffic-channel `GROUP_VOICE_CHANNEL_USER` PDU that framed
  and descrambled at the right phase but carries a handful of symbol errors from
  marginal-SNR demod now still yields its source RID, where before it was
  rejected and the call landed with no source. `correct` strictly supersets
  `on` (a clean codeword decodes identically); because t=4 correction admits a
  small fraction of random windows, a PDU that actually needed correction is
  additionally gated on a recognised MAC opcode so a wrong descramble phase
  cannot be miscorrected into a bogus source RID. Off by default; pairs with
  `p25_phase2_soft_decision: on`. (issue #915)

- **`baseband.auto_record` can capture the narrowband DDC output (`tap: ddc`).**
  The default `tap: wideband` records the control SDR's full-rate raw IQ
  (~50 MB per 30 s at 2.5 MS/s); `tap: ddc` instead records the control
  decoder's channelised post-DDC stream at the pipeline rate (144 kHz for TETRA,
  ~48 kHz for the C4FM family) — orders of magnitude smaller and directly
  replayable with `replay -format wav` / siglab. For a same-carrier TETRA site
  the DDC tap holds all four voice timeslots of the control carrier, so a
  triggered capture of a hard-to-decode concurrent-call moment stays small
  enough to share. Triggered captures also now create their target directory if
  it does not exist.

- **TETRA colour code locked on the first sync burst, so a single mis-decoded
  BSCH could poison a whole session.** The extended colour code (the scrambler
  seed for every BNCH/SCH/TCH block) was learned from the first BSCH and never
  re-evaluated. If that burst's bit errors slipped through the BSCH FEC as a
  valid-but-wrong codeword, the wrong scrambler locked in and every subsequent
  descramble failed silently — empty or truncated recordings until a restart.
  The colour is now adopted provisionally on the first BSCH (so a cold receiver
  still starts decoding immediately) but only locked once a second BSCH
  corroborates it; a mis-decoded first burst is corrected by the true colour
  that every later BSCH carries. An operator-configured colour is still
  authoritative.

## [v0.8.1] — 2026-07-26

### Fixed

- **`call.end` real-time event now carries `duration_ms`.** The SSE/WebSocket
  event stream's call-completion event (`event: call.end` on `/api/v1/events`
  and the WS stream) now includes the call length in milliseconds alongside
  `started_at`/`ended_at`, matching the completed-call webhook's `duration_ms`,
  so an SSE/WS-only consumer (a Prometheus exporter, a Grafana feed) reads a
  call's duration off the completion event without pairing it back to
  `call.start` and subtracting timestamps itself. Also confirmed and pinned by
  a regression test that the P25 control-channel `nac` — site identity
  alongside `rfss_id`/`site_id` — is present on every P25 grant / affiliation /
  registration event (threaded from the decoded NID; omitted only for non-P25
  protocols where NAC does not apply). (issue #268)

- **Motorola P25 talker-alias ciphertext is logged as cryptanalysis ground
  truth.** When a Motorola FACCH-S talker alias reassembles on a Phase 2
  traffic channel, GopherTrunk now emits a `p25p2 alias ciphertext` log line
  carrying the source RID, talkgroup, and the reassembled encoded-alias bytes
  (`encoded_hex`) — the `rid,talkgroup,encoded_hex,alias` record the alias
  cipher analysis consumes. The proprietary alias cipher is still gated
  (unsolved, so the decoded name stays blank), but this lets an operator
  harvest the chosen-plaintext / known-RID corpus needed to finish it
  (`research/p25-talker-alias-chosen-plaintext.md`) using GopherTrunk alone
  instead of SDRTrunk (#773).

- **P25 Phase 2 soft-decision demod (`p25_phase2_soft_decision`).** A new
  per-system opt-in knob (on/off, default off) that builds the Phase 2
  traffic-channel receiver with soft-decision decoding: the demodulator's
  soft symbol differentials feed a per-bit soft Viterbi on the MAC trellis,
  recovering the ~1.5–2 dB of coding gain the hard slicer discards. On weak
  signals this can surface the clear-MAC source RID the hard path drops; on
  strong signals it is neutral, and with the knob off the decode is
  byte-for-byte unchanged. Applies to the voice composer and signalling
  follower (including Phase 1 control channels that grant Phase 2 traffic).
  Issue #915.

- **`baseband.auto_record.tap: ddc`** — event-triggered auto-captures can now
  record the control decoder's narrowband post-DDC stream (the pipeline rate,
  144 kHz for TETRA) instead of the full-rate wideband SDR IQ. Files are orders of
  magnitude smaller (a few MB vs ~95 MB) and directly replayable; for a
  same-carrier TETRA site the DDC tap holds all four voice timeslots of the
  control carrier. `tap: wideband` (default) is unchanged. Triggered captures also
  create their target directory if missing.

- **Concurrent same-carrier TETRA calls could still leak audio between each
  other** — a long conversation would pick up a second slot's speech mid-stream.
  The per-call demux ran one receiver per call and routed by the AACH usage
  marker, but could not evict a peer: when a call ended and the network reused its
  usage marker for a new call while the old one lingered in hangtime, both matched
  and the old recording absorbed the new call's audio. Concurrent same-carrier
  calls now share ONE per-carrier voice demux (its sync/AACH state stays warm
  across calls) with a single owner per usage marker and most-recent-grant-wins
  eviction, so a reused marker immediately displaces the lingering call. Routing by
  the AACH usage marker (not the physical TDMA slot) is what makes this reliable:
  on real captures a single call's bursts jitter across adjacent decoded slot
  numbers, so slot-keyed routing mis-delivers them — the usage marker is stable
  per call. Grants addressed without a usage marker bind to the first unclaimed
  marker instead of accept-all-mixing.

- **A locked TETRA control channel flapped "CC hunt failed · candidates
  exhausted" every ~30–60 s while it was decoding calls fine.** Two coupled gaps:
  the control-channel hunter's success test needs a fresh `cc.locked` event within
  its dwell (default 3 s), but TETRA emits the lock only once (edge-triggered), so
  when cold acquisition (BSCH sync + colour code) outlasts the dwell the first hunt
  fails and every same-frequency re-hunt then exhausts the dwell against an
  already-locked, silent-on-the-wire pipeline; and there was no TETRA lock-loss
  watchdog (`MarkLost` had no callers), so the scanner could never leave the locked
  state on a genuine outage. Now the supervisor parks a system it already knows is
  locked instead of re-hunting it, and a new control-channel watchdog publishes
  `cc.lost` when a locked carrier decodes nothing for ~5 s (≈5 missed
  multiframes), so a genuinely dead carrier still re-hunts and recovers. (The
  ±6 kHz AFC acquisition range, #940, was already merged and is unrelated — a
  ~1.5 kHz carrier offset sits well inside it.)

- **Concurrent same-carrier TETRA calls decoded as "DJ scratches" — most calls
  produced only brief garbled fragments.** The per-slot demux dropped a burst
  whose decoded TDMA timeslot did not match the call's *granted* timeslot, but on
  real air the grant timeslot does not identify the physical slot (distinct calls
  collide on one value; the synchronisation-burst slot anchor also jitters a
  call's bursts across adjacent slot numbers), so most calls had their own speech
  discarded as "off-slot" and recorded only the handful of frames decoded before
  the slot grid anchored. The voice chain now demultiplexes concurrent calls by
  the **AACH downlink usage marker** — the per-slot call identifier the AACH
  broadcasts in every downlink slot, matched against the usage marker carried in
  the call's grant — which cleanly separates simultaneous calls on one carrier.
  A grant addressed without a usage marker, or a burst whose AACH does not decode,
  falls back to CRC-gated single-call decoding so a call's speech is never dropped
  on a guess. Verified against a real 5-capture same-carrier IQ set: the two
  concurrent calls that the timeslot filter starved now recover their full audio.

## [v0.8.0] — 2026-07-25

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.7.9] — 2026-07-24

### Changed

- **Short digital recordings now report their frame yield.** The recorder's
  `recording shorter than call span` diagnostic gained `frames`, `audio_pct`
  (the fraction of the call span that decoded to audio), and `vocoder`, so a
  sparse-decode recording (few TCH/S bursts passing CRC — the TETRA
  short-recording symptom) is diagnosable from one log line instead of by
  diffing the WAV against the call record.

- **Same-carrier voice-tap IQ drops are no longer silent.** When the control
  decoder's voice tap drops IQ to a lagging voice consumer (still dropping to
  protect the decode hot path), the dropped chunks are now counted and surfaced
  as a single warning at call end with the remedy — so starved voice decode
  (the short/gappy-recording symptom) is visible instead of silent (issue #402).

- **Live captures stream straight to disk instead of buffering the whole grab in
  RAM.** The Signal-Lab capture path (and the `gophertrunk capture` / daemon
  `--iq-capture` subcommands) previously held the entire capture in memory as
  `complex64` and then allocated a second encoded copy, so peak memory scaled
  with `seconds × sample-rate` (~4.8 GB for 30 s at 10 MS/s). They now encode and
  write one chunk at a time through a shared streaming writer — narrowband slices
  too, via a stateful down-converter — so peak memory is a single chunk
  regardless of capture length, and maximum duration is bounded by disk, not RAM.

### Fixed

- **TETRA voice now decodes to audible audio, including up to 4 concurrent
  calls on one carrier.** The TETRA voice path recovers each traffic burst,
  channel-decodes TCH/S, and renders it with the clean-room ACELP vocoder
  (`tetra-acelp`), now bit-exact to the ETSI EN 300 395-2 reference. Each burst
  is tagged with its AACH downlink usage marker (the per-slot call identifier),
  and the daemon registers up to four `cc:same-carrier:N` taps, so up to four
  simultaneous calls on one control carrier — demultiplexed by matching each
  call's grant usage marker — record into their own files instead of only one
  binding and the rest being dropped with "no voice device available for grant".
  The same-carrier voice device serial changes from `cc:same-carrier` to
  `cc:same-carrier:1..4`.

- **Event-driven raw-IQ auto-recording (`baseband.auto_record`).** The daemon
  can now capture a short slice of the control SDR's raw IQ whenever a
  classified event fires — `on_concurrent_calls: N` (N+ calls active at once),
  `on_no_voice_device` (a grant arrived but every voice tuner was busy),
  `on_encrypted`, or `on_emergency` — plus a manual
  `POST /api/v1/siglab/autorecord/trigger`. Each capture lands in the
  configured `dir` with a self-describing name
  (`<system>_<UTC>_<reason>_<freqHz>_<rateHz>hz.<ext>`) and a `.metadata.json`
  sidecar, so it drops straight into `gophertrunk replay` / siglab. A cooldown
  and an in-flight cap keep a burst of grants from spawning a capture storm.
  This is the event-based debugging hook for capturing hard-to-decode moments
  (concurrent grants, unknown packets) as they happen.

- **siglab capture start time in the capture list.** Each capture row now shows
  its recording start time, so otherwise-identical grabs of the same carrier
  (e.g. three `capture-AIRSPY SN:…` captures) can be told apart at a glance.

- **TETRA TCH/S class-2 CRC was computed wrong, so no on-air voice ever
  decoded.** The 8-bit CRC was a `G(X)=1+X³+X⁷` LFSR; the TETRA CRC
  (EN 300 395-2 §5.5.1) is a fixed parity-check matrix, so every received TCH/S
  burst failed the check and was dropped (recordings held only spurious frames).
  Reimplemented from the ETSI reference tap tables — real voice now decodes.

- **TETRA voice calls could hang forever, monopolising the same-carrier tap.**
  Call liveness is now driven by CRC-valid decoded speech rather than every raw
  carrier burst, so a call ends on hangtime when its transmission stops and the
  tap is freed for the next grant.

- **TETRA AFC now acquires carriers several kHz off-centre.** The carrier AFC
  estimated the offset from the 4×Δφ differential mean, which wraps into
  ±f_sym/8 ≈ ±2250 Hz — so a control channel more than 2250 Hz off-frequency
  aliased into that window and left a multi-kHz constellation spin that broke
  Gardner timing, and the receiver never locked even on a clean, strong signal.
  Real SDR front-ends (RTL-SDR, Airspy, HackRF, non-GPSDO USRP) routinely sit
  several kHz off, so this was a real acquisition gap. A coarse mean-frequency
  stage (the angle of the pre-matched-filter block's lag-1 autocorrelation)
  now picks the alias bucket before the existing fine estimator refines it,
  extending acquisition to roughly ±6 kHz. (issue #940)

- **Signal-Lab "Capture from tuner" hung on 30 s grabs and hid the recorded
  file.** A capture of N seconds spends ≥N seconds collecting IQ in real time
  before the handler writes anything, so a 30 s grab ran past the API server's
  30 s write timeout and the response was torn down mid-write — the console sat
  on "Capturing…" forever (10 s worked). The capture handler now disables the
  per-request write deadline (as the SSE and audio-stream handlers already do),
  and the duration ceiling rose from 30 s to 120 s (bounded by a staged-file-size
  budget). The captures list also gained a persistent per-row **Download** link
  (previously the only link was transient state on the capture form, so it
  appeared to show up only after a second capture), and a long capture name no
  longer overflows the card and pushes the compare checkbox out of reach.

## [v0.7.8] — 2026-07-23

### Fixed

- **Config guidance no longer conflates LSM/simulcast with CQPSK.** The
  `p25_phase1_demod_mode` docs, config-builder help, `config.example.yaml`, and the
  per-site override example (issue #942) all implied that a *simulcast* site needs the
  `cqpsk`/`lsm` demod path — using Victoria's MMR / Melbourne CBD as the worked
  "→ cqpsk" example. That is backwards: simulcast is a transmitter-coordination
  technique, not a modulation, and most simulcast systems (MMR included, every site)
  transmit C4FM — forcing CQPSK there kills the decode. Linear Simulcast Modulation
  (LSM/CQPSK) is a *choice* some systems make, not implied by simulcast and not
  readable from emission-designator/licensing data. All guidance now says: leave it at
  C4FM, and switch a channel to `cqpsk` only when a strong, clean signal won't lock in
  C4FM. The per-channel override feature itself is unchanged and still correct for
  genuinely-CQPSK systems. A follow-up completes the same correction on the surfaces the
  first pass missed — the opt-in-features reference, the web config-builder's per-channel
  demod-override help, and the system-identification learn article. (issue #935)

- **P25 Phase 2 MAC descramble moved to the coded-channel-bit domain.** The PN44
  scrambler (TIA-102.BBAC-1 §7.2.5) wraps the burst "between demodulation and
  FEC", i.e. over the coded channel bits — but GopherTrunk XORed the recovered
  144 *information* bits *after* the trellis decode. The trellis code does not
  commute with the XOR, so a genuinely scrambled burst could never satisfy the
  outer RS(24,16,9) check regardless of seed — the `mac_rs_valid=0` blocker that
  suppresses the Phase 2 source RID (and talker alias). The descramble now runs
  on the raw channel dibits before deinterleave/trellis, at each sub-frame's
  channel-bit offset into the continuous 4320-bit superframe sequence, matching
  the reference decoders (SDRtrunk `Timeslot.xor()`, OP25 `handle_packet()`).
  `ScramblerProbe` self-aligns the slot phase against the RS gate. Regression
  tests build a channel-scrambled burst from the reporter's confirmed MMR
  identity (WACN 0xBEE00 / System ID 0x164 / NAC 0x161) and recover the source
  RID through the full FEC chain; live-air confirmation of the per-slot offset is
  pending the reporter's `mac_rs_valid` re-pull. (issue #915, Finding B)

## [v0.7.7] — 2026-07-22

### Fixed

- **Startup warning when paging is configured without storage.** A
  `paging.pocsag` / `paging.flex` / `paging.wideband` subsystem with no
  `storage.path` set decodes fine and consumes live IQ, but decoded pages are
  never persisted and `GET /api/v1/pager/messages` returns `503`, so the
  Pagers panel shows a bare `pager/messages 503` with no hint that storage is
  the missing piece. The daemon now surfaces this at load time as a startup
  warning (alongside the launcher / TUI dashboard warnings) instead of leaving
  the misconfiguration silent. (issue #565)

- **Per-site P25 Phase 1 demod mode on wideband multi-site taps.** A single P25
  system can now mix modulation across its sites: set the system-level
  `p25_phase1_demod_mode` to the majority modulation and add a per-channel
  `p25_phase1_demod_mode:` override on the wideband dongle's `channels:` entries
  for the exceptions (blank inherits the system default). Recognised values
  match the system-level key (`c4fm`/`fm` vs `cqpsk`/`lsm`/`linear`). The
  override is keyed per control-channel frequency — the one place a site's
  identity is known before its CC locks — and drives both the control-channel
  decode and the voice grants that tap issues, so a granted call on an LSM
  simulcast site is decoded on the LSM path instead of timing out with no LDU
  (a C4FM demodulator can't recover a linearly-modulated simulcast signal —
  the symptom was `control_channel_decode_quality: poor` on urban simulcast
  sites regardless of hardware). This also closes a latent gap where the
  wideband path never stamped a demod mode onto its grants at all, so wideband
  P25 voice always ran the C4FM chain regardless of the system setting.
  (issue #935)

- **P25 Phase 2 superframes now lock under any dibit rotation.** Real-air Phase 2
  is differentially decoded H-DQPSK, so a residual carrier offset near an odd
  multiple of ±1500 Hz (a quarter of the 6000-baud symbol rate) rotates every
  recovered dibit by a constant 0..3. The superframe decoder only correlated the
  outbound frame sync under the single canonical rotation, so a rotated stream
  never locked — no superframe, no traffic-channel MAC PDU, and hence no source
  RID or talker alias. It now searches all four rotations (the three non-canonical
  ones at a stricter tolerance so noise cannot false-lock) and de-rotates the
  sliced superframe to canonical before the ISCH + MAC FEC. Verified against a
  real Victorian MMR (WACN 0xBEE00) Phase 2 voice capture: 0 superframes before,
  ~430 after. (issue #915; the traffic-channel MAC descramble mapping that keeps
  `mac_rs_valid=0` even on a locked superframe is a separate, still-open blocker.)

## [v0.7.6] — 2026-07-21

### Fixed

- **LoRa Low Data Rate Optimization (LDRO).** The LoRa PHY now decodes the
  reduced-rate payload mode LoRa uses at high spreading factors, where the long
  symbol lets clock drift smear the dechirp peak across the two least-significant
  chip bins. LDRO carries the payload at SF-2 meaningful bits per symbol (the
  transmitted bin is always a multiple of four), tolerating that drift. It is
  auto-detected from the (SF, BW) pair per Semtech's Ts >= 16 ms rule — on for
  SF11/SF12 at 125 kHz and SF12 at 250 kHz — on both the demodulator and the
  built-in modulator, so no configuration is needed for standard networks;
  without it those (very common, long-range) frames could never be decoded. A
  per-sub-channel `low_data_rate_optimize: auto | on | off` override handles
  networks that deviate from the recommendation. (issue #586; the reduced-rate
  SF-2 *header* region and bit-exact Semtech interop remain gated on captured
  golden vectors.)

- **P25 Phase 2 per-call MAC framing-health signal (`mac_rs_valid`).** The
  end-of-call census line now reports how many of the decoded traffic-channel
  MAC PDUs carried a valid outer RS(24,16,9) parity, and the per-opcode
  `p25p2 mac pdu` debug line carries an `rs_valid` flag. `mac_pdus>0` with
  `mac_rs_valid=0` is the built-in fingerprint of a mis-framed / mis-descrambled
  Phase 2 superframe (random bytes parsing as MAC PDUs rather than real
  signalling) — the objective before/after metric for a superframe-framing fix,
  and the reason a system's clear-MAC source RID never lands (issue #915).

- **TETRA control channels now lock on real air (§8.2.5 scrambler).** The
  scrambling LFSR shifted its register the wrong direction relative to the tap
  convention, so the generated sequence diverged from ETSI EN 300 392-2 §8.2.5
  at the second bit. Because scramble and descramble share the generator, every
  encode→decode round-trip still matched and the coding tests stayed green, but
  no real, externally scrambled burst could be decoded: on air the unscrambled
  sync training sequence correlated while the scrambled BSCH never reached a
  CRC-clean codeword, so the colour code was never learned and the control
  channel never locked — the "18 000-baud symbol timing recovers but no CC
  lock" symptom, including on Single Carrier Base Station / dynamic-MCCH-sharing
  sites. Verified against a real 467.913 MHz SCBS capture, which now locks in
  ~11 ms and decodes MCC 250 / MNC 013 / colour code 0x2C. (issue #925)

- **Eye diagram panel now follows the locked channel like the other Plots
  scopes.** The Eye diagram carried the offset/frequency tuning controls from
  the constellation work (issue #557) but, unlike the Constellation and Symbol
  scope panels, never refreshed the active-call snapshot — so its "follow the
  newest call" offset froze on a stale call the moment the panel was opened
  directly, and re-checking Hold left the view on that stale call frequency
  instead of parking it on the control channel. The panel now polls active
  calls while mounted and parks on the configured control channel on Hold,
  matching the sibling scopes.

- **Completed-call `source_rid` is no longer set from an unverified P25 Phase 2
  traffic-channel MAC PDU.** The in-call source RID is backfilled from the
  `GROUP_VOICE_CHANNEL_USER` MAC PDU decoded off the voice channel, but that
  MAC path runs with the outer RS(24,16,9) check off by default, so any 18
  descrambled bytes parse — and a mis-framed / mis-descrambled superframe
  decoding random bytes occasionally lands on opcode `0x01`/`0x21` and injects
  a plausible-but-wrong RID indistinguishable from a real one (the source-side
  analogue of the `algorithm_id` smear above; the field report on MMR saw a
  near-uniform 234-of-256 MAC opcode distribution, i.e. garbage passing
  ungated). GopherTrunk now trusts a source RID only when its MAC PDU carries a
  valid outer RS parity, so a wrong RID is never carried to the webhook or
  `/api/v1/calls/history` — it stays omitted instead. Recovering the RIDs GT
  never frames on such systems is a separate Phase 2 superframe-framing fix
  (issue #915). On P25 Phase 2 (and Phase 1's residual-error
  tail) a bit-error in a traffic-channel Encryption Sync smears the decoded
  Algorithm ID roughly uniformly across `0x00-0xFF`, with a near-distinct Key
  ID per call. Those values were published straight to the completed-call
  webhook and `/api/v1/calls/history`, where they were indistinguishable from
  a real key (a 7-day MMR sample showed the real AES-256 `0x84` alongside a
  flat ~4-22 calls at *every* other algid). The composer now validates the
  decoded Algorithm ID against the TIA-102 registry (`p25.AlgorithmKnown`)
  before publishing, so an out-of-set value is dropped and the fields stay
  omitted rather than carrying garbage. Clear and every registered algorithm
  pass through unchanged. Refs #813, #924.

## [v0.7.5] — 2026-07-20

### Fixed

- **P25 Phase 2 control-channel MAC opcode census (`--log-level debug`).** A
  new diagnostic inventories every MAC opcode seen on the control channel —
  logging a one-shot `payload_hex` sample the first time each opcode appears
  plus a periodic `opcode:count` summary. Unlike the existing per-grant DEBUG
  line, it has no survivorship bias: it also surfaces opcodes GT does not
  currently parse as a grant, which is where a RID-bearing grant would hide on
  a system whose completed-call `source_rid` under-populates (issue #915). The
  raw opcode inventory + byte sample is what pins the remaining gap on a
  missing/mis-mapped grant opcode (decode-side) vs. a call-association gap.

- **TETRA AACH downlink usage marker parsing (per-slot control/traffic
  identification).** GopherTrunk now decodes the ACCESS-ASSIGN PDU the AACH
  carries in the centre of every TETRA downlink slot into its downlink usage
  marker (`unallocated` / `assigned control` / `common control` / `traffic`,
  per ETSI EN 300 392-2 §21.4.7). This is the per-slot MCCH indicator a
  Single Carrier Base Station running dynamic MCCH sharing relies on, where
  any of the four TDMA slots can be the control channel at a given moment
  rather than a fixed slot 1 — the building block for issue #925.

- **The AACH is no longer mis-routed through the CMCE/MLE Layer-3 PDU
  parser.** The decoded AACH (a MAC-layer ACCESS-ASSIGN PDU) was being handed
  to `ParsePDU`, which is for CMCE/MLE Layer-3 PDUs, so it was mis-parsed
  (and could surface as a spurious grant/release). It is now parsed as the
  ACCESS-ASSIGN PDU it actually is.

- **A TETRA channel recorded as a narrowband slice below the 144 kHz channel
  rate (e.g. the natural 48/50 kHz SDR++/SDRTrunk record rate) now decodes
  instead of emitting a nonsense symbol rate.** The `siglab` replay/analyze
  engine only ever *decimated* to the per-protocol channel rate — a capture
  already at or below the target was fed to the receiver raw. For TETRA (144 kHz
  target) that left a 50 kHz recording at 50000/18000 ≈ 2.78 samples/symbol,
  which the receiver rounded to 3 and handed the Gardner loop as a 3.0 nominal:
  an ~8% clock error it can't pull in, so it produced 50000/3 ≈ 16667 sym/s
  (−7.4%) and never locked. The down-converter now *normalises* to the channel
  rate in both directions — a sub-target capture is interpolated **up** to
  144 kHz (`dsp.Resampler` already supports L>M), restoring the receiver's
  designed 8 samples/symbol. A 50 kHz capture now recovers 18004.9 sym/s (+0.0%)
  and the training sequences correlate; the committed 48 kHz `samples/tetra`
  reference likewise normalises to exactly 144000 Hz. Only sub-target replays
  change; every wideband SDR rate reduces exactly as before.

## [v0.7.4] — 2026-07-19

### Fixed

- **The narrowband down-converter no longer shifts the channel rate on SDR
  sample rates that don't divide cleanly into the channel target.** When a
  capture rate reduced to a ratio past the resampler's L/M caps, `ccdecoder`'s
  DDC fell back to a crude integer decimator that missed the target rate by up
  to a few percent — e.g. a 3.019 MS/s stream landed the 144 kHz TETRA channel
  at 143762 Hz, i.e. 17970 sym/s instead of 18000 (−0.165%), a decode-breaking
  symbol-clock error. It now falls back to the closest L/M under the caps (the
  bounded search already used in the wideband `internal/dsp/tuner` path for
  issue #550), landing the same stream at 143998 Hz (17999.8 sym/s). Standard
  SDR rates (2.4/2.5/10 MS/s) reduce cleanly and are unaffected.

## [v0.7.3] — 2026-07-18

### Fixed

- **Completed-call webhook now carries the source RID on nearly every call,
  not just the ~18% whose voice-side `call.source` decoded.** The per-call
  `broadcast.webhook` sink read the source RID off the grant that *bound* the
  call, but a call frequently binds from a source-less grant (a P25 Phase 2
  compressed grant, or a `GRP_VCH_UPDATE` repeat) while the initiating
  `GRP_VCH_GRANT`'s RID arrives on a later repeat. That RID reached the engine
  but was never associated back to the running call. The engine now folds a
  later same-call grant's RID onto the bound call and republishes it through the
  existing source-update path, so the completed-call webhook (and the live
  SSE/TUI view) report the source. An in-call `call.source` update — which
  reflects the radio actually keyed on the traffic channel — still takes
  precedence, and the republish fires only on the first fill so the repeated
  control-channel grant stream never floods the bus (issue #915).
  Follow-up: on a heavily-compressed Phase 2 system a field test found that
  talkgroup-keyed matching alone reached only ~12% coverage, because the
  RID-bearing grant often arrives under a *different* talkgroup label than the
  source-less grant that bound the call (a mis-aliased compressed grant, or a
  super-group/patch remap). The engine now also recovers the source by physical
  channel: a frequency + timeslot hosts exactly one in-progress transmission, so
  a source-carrying grant landing on an active call's exact channel is folded
  onto that call regardless of its talkgroup label — which additionally
  suppresses the phantom duplicate call the mismatched talkgroup would otherwise
  spawn (issue #915).

## [v0.7.2] — 2026-07-17

No changelog entries were recorded for this tag; see the GitHub release notes.

## [v0.7.1] — 2026-07-16

### Fixed
- **P25 Phase 1 recordings opened with a full-scale "startup scratch".** While
  the receiver is still acquiring symbol lock at the start of a transmission, the
  FEC layer resolves the marginal dibit stream to random-but-valid IMBE frames
  that the vocoder synthesised as a loud burst — where a reference decoder
  (TrunkRecorder) is silent. Measured across field captures, every call blasted
  the soft-limiter rail (~24000–26000) for the first ~0.15–0.55 s. The IMBE
  decoder now applies a **call-startup acquisition squelch**: it mutes output
  until a sustained run of stable-pitch voiced frames confirms real speech
  (acquisition garbage is idle / unvoiced / pitch-jumping), then releases for the
  rest of the segment. Muted frames are zeroed, not dropped, so the recording
  keeps its length. Enabled on the recorder/live path only (the raw decoder is
  unchanged). This is a heuristic — the true acquisition state lives in the
  receiver, not the vocoder frames — so a call that never presents a stable
  voiced run (e.g. unvoiced-only) opens muted up to a failsafe window.

### Security
- **Go toolchain bumped to 1.25.12** to close `GO-2026-5856` — an Encrypted
  Client Hello privacy leak in the standard library's `crypto/tls`, which
  govulncheck flagged as call-reachable through the API TLS/gRPC servers and
  the rtl_tcp / import-client TLS paths. No source changes; the pin moves in
  `go.mod` and every CI/build workflow.

### Added
- **Per-call demod quality (EVM / SNR) on P25 Phase 1 calls.** Each decoded P25
  Phase 1 voice call now carries a measured RMS error-vector magnitude (`evm_pct`)
  and estimated symbol SNR (`snr_db`), surfaced in the call-history API and
  `call_log` alongside `signal_dbfs` — the demod-quality numbers to compare
  against another decoder (SDRTrunk). Measured over the settled decode from the
  receiver's soft/symbol taps and stamped onto `CallEnd`; nil for calls with no
  measurement (short blips, non-composer ends) and for the Phase 2 / DMR chains,
  which don't yet expose the taps (#878 follow-up). The gRPC `RIDCallRow` surface
  is unchanged (a separate proto change, as `signal_dbfs` also awaits).

### Fixed
- **Extended the wideband voice-tap channel-select fix to P25 Phase 2 and DMR.**
  The same defect fixed for P25 Phase 1 — a wideband DDC voice tap feeding the
  receiver a ±24 kHz-wide stream with no channel filter (the front end was a
  pass-through no-op at the tap rate) — was present in the Phase 2 and DMR voice
  chains too. On DMR (4FSK/FM discriminator) a stronger adjacent channel could
  be captured and, because DMR talkgroup gating is disabled, recorded *as* the
  call. On P25 Phase 2 (linear H-DQPSK) adjacent energy instead pumped the AGC
  and degraded carrier recovery, raising EVM. Both chains now channel-select each
  wideband tap to ±6.25 kHz (half the 12.5 kHz channel spacing) before the
  receiver, matching Phase 1; the dedicated-tuner path is unchanged.
- **Wideband P25 Phase 1 voice recordings came out short and garbled next to
  SDRTrunk** — on a busy multi-channel site a wideband DDC voice tap decoded
  clean *foreign* talkgroups mid-call (e.g. a 16 s over recorded as ~9 s of the
  wanted call spliced with dropped windows). The tap delivered a stream
  band-limited only to its ±24 kHz output Nyquist, and the voice chain's
  front end was a pass-through no-op at that rate — so the whole span, including
  the ±12.5 kHz adjacent channels, reached the receiver's FM discriminator. The
  capture effect then locked onto a stronger neighbour during the wanted talker's
  syllable gaps: those LDUs decoded as another talkgroup and were gated out
  (short recording), while the neighbour's energy raised in-band interference on
  the frames that *were* kept (garbled audio). The chain now channel-selects each
  wideband tap to ±6.25 kHz — half the P25 channel spacing — before the
  discriminator, dropping an adjacent channel ~80 dB while passing the wanted
  C4FM flat. The dedicated-tuner path (which already band-limits as it decimates)
  is unchanged. For diagnosing any residual truncation, the `composer: p25p1
  decode quality` log gains a `gated_ldus` count (delivered LDUs the talkgroup
  gate dropped from the WAV), and the recorder now logs when a decoded call's
  audio runs materially shorter than its wall-clock span.
- **Webhook payloads reported every call as `encrypted: false` and gave unit
  calls no `call_type`.** On systems whose encryption only resolves on the
  traffic channel (P25 Phase 2 compressed grants, Phase 1 LDU2 Encryption Sync),
  the recorder built its `CallComplete` from the grant-time session snapshot,
  which never saw the mid-call update — so the webhook said `false` (and never
  emitted `algorithm_id`/`key_id`) even though `/api/v1/calls/history`, fed from
  the engine-backfilled `CallEnd` grant, correctly showed the call encrypted. The
  recorder now mirrors the mid-call encryption / source facts onto its session
  grant, so every broadcast backend agrees with the call log. A new `call_type`
  field (`group` / `unit` / `data`, always emitted) lets a consumer tell a unit
  call — whose `talkgroup` carries a destination RID, not a talkgroup — apart from
  a group call, and unit-call `source` now populates when the RID resolves in-call
  (issue #897).
- **SoapyRemote stream arguments smuggled through `sdr.soapy_remote[].args`
  were silently ignored.** Everything in `args` is passed to the remote
  SoapySDR `make()` call, but GopherTrunk builds the `SETUP_STREAM` frame
  itself, so `remote:mtu` / `remote:window` / `remote:prot` placed in `args`
  never reached the stream setup — a user who set `remote:mtu=8000` in `args`
  stayed on the 1500-byte default with no warning (issue #876). Config load now
  rejects those reserved stream keys in `args` and points at the dedicated
  `stream_mtu` / `stream_window` / `stream_protocol` keys that actually take
  effect. `docs/hardware.md` gains a field-tested networked-USRP-X310 example,
  a B210 `args` snippet, the `SOAPY_SDR_LOG_LEVEL=DEBUG SoapySDRServer` debug
  invocation, and guidance to prefer a manually chosen gain over AGC for survey
  work.
- **Airspy on macOS aborted mid-stream with `usb: ReadPipe: 0xe00002eb`.** After
  a second or two of healthy decoding the bulk-IN pipe was aborted by macOS
  (`kIOReturnAborted`), the daemon retried, hit the same wall, and escalated to a
  fatal. It was **not** bandwidth — it reproduced at 2.5 MS/s (~10 MB/s) exactly
  as at 10 MS/s. The cause was the transport model: the darwin backend issued 32
  *concurrent synchronous* `ReadPipe` calls on one pipe, which is not a supported
  IOUSBLib usage and macOS aborts under sustained streaming. The macOS bulk-IN
  path now defaults to **asynchronous** transfers (`ReadPipeAsync` serviced by one
  CFRunLoop thread, re-arming each transfer on completion) — the model libusb (and
  SDR#/SDRtrunk) use to stream the same hardware cleanly. `GT_USB_SYNC_BULK=1`
  restores the legacy synchronous reapers. Additionally, the Airspy driver now
  runs its real→IQ conversion on a dedicated goroutine instead of inline on the
  USB reaper, keeping the transfer servicing responsive. The daemon's
  retries-exhausted fatal also no longer double-prefixes the subsystem name
  (`widebandt2: widebandt2: …`).
- **A flapping Airspy no longer kills the whole daemon.** After the silent-freeze
  fix, a macOS Airspy that keeps *recovering* — the IQ stream dies, the daemon
  reacquires and streams for a few seconds, then it dies again — still took the
  process down: the self-heal retry counter only reset after a single 60 s
  uninterrupted run, so those repeated ~seconds-long recoveries accumulated and
  the daemon escalated to a fatal shutdown after a handful of deaths (~30 s in).
  The wideband and control-channel retry loops now **decay** the counter after a
  run that streamed real data, so a recovering dongle self-heals indefinitely;
  only a device that re-dies immediately on every reopen (truly gone) escalates.
- **The exact USB stream-death cause is now surfaced.** The error that killed
  the bulk-IN reaper (the stall watchdog's `usb: bulk-IN stream stalled`, a
  `usb: device disconnected`, or a wrapped per-URB error) was discarded, so the
  daemon only ever logged a generic “IQ stream closed unexpectedly.” The airspy
  and RTL-SDR drivers now record it and the `IQ stream died; retrying` log line
  names the concrete cause — the diagnostic needed to tell a stall from a
  disconnect from an overrun without guessing.
- **Airspy on macOS no longer freezes silently.** After locking a control
  channel and decoding for a few seconds, an Airspy on macOS could go
  completely silent — the process stayed alive (heartbeats kept logging) but no
  IQ arrived and nothing decoded, with no error, EOF, or drop warning. The
  cause is a device-side USB endpoint halt that the darwin backend's blocking,
  no-timeout bulk read never noticed, so none of the existing safety nets (the
  overrun drop, the reaper-death `onStreamDead`, the enumerate-based pool
  watchdog) fired. A new **bulk-IN stall watchdog** now aborts a stream that
  delivers no data for `GT_USB_BULK_STALL_MS` (default 2 s) while the device is
  still present, converting the silent hang into a real end-of-stream; the
  wideband decoder is now supervised by a retry loop that reacquires the dongle
  and restarts (mirroring the control-channel decoder), so the daemon
  self-heals instead of quietly stopping.

### Added
- **`dc_avoid` self-suggesting diagnostic on a poorly-decoding zero-IF control
  channel.** When a P25 control channel is locked but running at zero-IF (no
  DC-spike-avoidance LO offset) and its TSBK blocks are failing Viterbi/CRC at a
  high rate, the daemon now emits one advisory WARN pointing the operator at
  `dc_avoid: true` — the exact remedy for the on-DC front-end I/Q image / 1-f
  degradation. Advisory only (it never changes tuning), silent once `dc_avoid` is
  in effect, and fires at most once per lock session (issue #402).
- **GopherTrunk Bundle (`.gtb.tar.gz`) — the capture-to-analysis case format.**
  A single portable archive that packages one SDR case — the raw IQ capture, an
  auto-carved narrowband DDC slice, logs, the SigLab signal analysis, the
  CryptoLab crypto analysis, and the hunt site/network mapping — under one
  human-and-machine-readable `MANIFEST.yaml` with per-file SHA-256, so a whole
  investigation is shared as one file and flows capture → SigLab → CryptoLab →
  back into `config.yaml`. New `gophertrunk bundle` subcommand
  (`pack`/`info`/`verify`/`extract`/`add`/`commit`), and `-bundle` on `capture`,
  `hunt` (mapping and `-survey-capture`), `analyze` (reads the capture and writes
  the result back), and `cryptolab assess` (tagged build). `commit` marks
  talkgroups encrypted from the bundle's crypto frames (algorithm named via P25
  ALGID) before merging into `config.yaml`. An opt-in `-sigmf` sidecar makes the
  capture interoperable with SigMF tooling. The daemon serves
  `/api/v1/bundle/{info,verify,download}` (confined to `recordings.dir`), and the
  SigLab, CryptoLab, and main web consoles gain a **Bundles** view to inspect,
  verify, and download a case. See [`docs/bundle.md`](docs/bundle.md).
- **Per-call received signal level in the call log.** Each recorded voice call
  now carries a `signal_dbfs` figure — the mean received channel power in dBFS,
  measured by the voice composer over the call's baseband IQ. It surfaces in the
  persisted `call_log` table and in `GET /api/v1/calls/history`. It is a
  channel-power / RSSI-style reading (0 = digital full scale; real signals
  negative), **not** calibrated absolute RSSI and **not** SNR/EVM. Calls ended
  without a measurement (watchdog timeout, preemption, shutdown) read `null`.
  Existing databases gain the column automatically on next open.
- **USRP B210 (UHD) local-setup recipe.** `docs/hardware.md` now documents
  running `SoapySDRServer` on the same host and pointing the `soapyremote`
  driver at `127.0.0.1`, with the B210 master-clock / exact-rate,
  gain-in-tenths-of-dB, and antenna-via-`args` specifics.
- **More USB debugging for the Airspy freeze.** With `RTLSDR_DEBUG_USB=1` the
  macOS backend now emits periodic bulk-stream telemetry (URBs, bytes,
  throughput, per-slot completion spread, idle gap) and a one-shot `bulk-IN
  stalled` line when the watchdog trips — enough to pin when and how a freeze
  happens. An opt-in `GT_USB_READPIPE_TIMEOUT_MS` switches the reaper to IOKit
  `ReadPipeTO` with a per-read no-data timeout as a candidate root fix. See
  `docs/reference/airspy.md` → Troubleshooting.
- **Airspy vendor control transfers are now traced under `RTLSDR_DEBUG_USB=1`.**
  The Airspy shares the RTL-SDR USB transport but never wrapped it for debug, so
  its control setup (`SET_SAMPLERATE` / `SET_FREQ` / `RECEIVER_MODE` / gain) was
  invisible even with USB debugging on; it is now wrapped like the RTL-SDR path.

## [v0.6.4] — 2026-07-08

### Fixed
- **DMR (and single-dongle P25) voice now decodes with no extra config.** A
  `role: wideband` dongle produced talkgroups/RIDs but no audio and no
  recordings, because voice grants were dropped for lack of a voice device: the
  voice pool is fed only by physical `role: voice` SDRs or virtual `voice_taps`,
  and `voice_taps` defaulted to 0. When trunking is configured and no physical
  `role: voice` SDR is present, the daemon now auto-enables a couple of virtual
  voice taps on each wideband dongle so voice decodes out of the box; set
  `voice_taps` explicitly to control concurrency. The shipped DMR samples now set
  `voice_taps`, the "no voice source" startup warning names the fix, and the
  config-builder's stale "voice taps (0–8) / capped at 8" hint is corrected.

## [v0.6.3] — 2026-07-07

### Added
- **Neighbour sites on `GET /api/v1/sites`.** Each `SiteDTO` now carries a
  `neighbors` array — the adjacent sites the site advertised over the air (P25
  Adjacent Site Status Broadcast, opcode `0x3C`), each with the neighbour's
  RFSS/Site and its band-plan-resolved control-channel `downlink_hz` (and
  `uplink_hz`). This is the same decoded data already surfaced on
  `GET /api/v1/systems`, now attached to the camped site of each system on the
  per-site endpoint, so a consumer can backfill the wider network's
  control-channel map from a single camped site without directly decoding every
  site. Empty on sites that did not broadcast a neighbour list (issue #864).

### Fixed
- **Live browser audio no longer requires a recordings directory.** The voice
  composer and its decoded-PCM tap were gated on the file recorder, which needed
  `recordings.dir`; a listen-only setup got silence. The recorder now supports a
  decode-only mode (decodes and streams live audio without writing files).
- **Live audio was silent in the browser on Windows.** The Web Audio player
  pinned its `AudioContext` to 8 kHz, which Windows/WASAPI often accepts yet
  renders as silence in every browser. It now runs at the device-native rate and
  upconverts the 8 kHz stream with the existing band-limited resampler.
- **RadioReference *sites* CSVs now fail with an actionable error, and SOAP
  faults surface their fault string.** The importer only recognises RadioReference's
  native *talkgroups* CSV and the multi-section bundle, so a native *sites* table
  export fell through to the bundle parser and failed with the opaque "data at
  line 1 before any # Section marker". A sites-shaped CSV (no `# Section` markers,
  a header with a frequency column plus a site/RFSS/NAC column) is now detected and
  rejected with a message pointing at the formats that work today (system PDF,
  Talkgroups CSV, or a bundle). Separately, when RadioReference answers a browse
  call with an HTTP 500 SOAP fault, the client now surfaces the concise
  `<faultstring>` instead of dumping the raw XML envelope (issue #849).

## [v0.6.2] — 2026-07-04

### Fixed
- **P25 Phase 2 superframes now lock on real off-air traffic.** The outbound sync
  constant was a garbled 48-bit value (`0x575F7DFF77FF`) used where a 40-bit
  (20-dibit) sync word is expected, so the top byte was silently dropped and the
  detector matched a pattern that never appears on air — `superframes=0` on every
  call, so `algorithm_id`/`key_id` never populated. Differentially decoding the
  spec-conformant outbound sync (`0x575D57F7FF`, TIA-102.BBAC) yields the 20-dibit
  stream the detector must match; setting it (plus a width guard) lets superframes
  lock. Verified against a spec-conformant synthetic; issue #813 stays open pending
  the reporter's real capture (issue #813).
- **`control_channel_carrier_offset_hz` now reports the *total* control-channel
  offset, matching the WARN log.** The field on `GET /api/v1/sites` was wired to
  the receiver's residual AFC only, so with `sdr.autotune` on — once a correction
  folds into the DDC and the receiver re-centres — it under-reported the offset the
  "carrier offset" WARN was still flagging: the log and the API disagreed. The
  published value now adds the applied DDC correction to the residual, so the two
  agree by construction. With autotune off (the default) the applied correction is
  0 and the value is unchanged (issue #815).

## [v0.6.1] — 2026-07-03

### Docs
- **Lab Bench tutorial blog series.** Three concurrent hands-on series — **Signal
  Lab**, **RF Scope**, and **Crypto Lab** — launch on the docs blog, built on a
  shared no-CDN, theme-aware, high-DPI canvas charting module (constellation, eye,
  heatmap, line, bars, timeline) that renders inline figures from post JSON, with
  per-series hub pages, trilogy cross-links, and Blog-group navigation.

## [v0.6.0] — 2026-07-02

### Added
- **Every browser console is reachable from the daemon, and they share one design
  system.** The daemon previously mounted only the operator console (`/`), Config
  Builder (`/config/`), and Crypto Lab (`/cryptolab/`); Signal Lab and RF Scope
  were reachable only via their standalone `serve` commands, absent from the nav,
  and Crypto Lab's header linked to a `/siglab/` path the daemon 404'd. Signal Lab
  now mounts at `/siglab/` and RF Scope at `/rfscope/`, both advertised via
  `RuntimeDTO` so the nav only links to what is actually reachable, and every
  sub-app gains a shared nav back to the operator console and its siblings. RF
  Scope also joins the shared `--gt-*` design tokens (dark/mono/light themes +
  reduced-motion), so all consoles look and behave alike.
- **Per-site P25 decode quality on `GET /api/v1/sites`.** Each `SiteDTO` now
  carries `control_channel_tsbk_error_rate` (cumulative % of TSBK blocks failing
  Viterbi/CRC on that site's control channel), `control_channel_tsbk_count` (the
  attempts behind it, a confidence weight), and `control_channel_decode_quality`
  (`clean` / `marginal` / `poor`). This exposes decode health independently of
  carrier lock — a well-locked carrier at range can still error heavily — so
  consumers can categorise sites as clean vs marginal rather than approximating
  from carrier offset alone. Fields are omitted until a TSBK is decoded and on
  non-TSBK Phase 2 paths (issue #858).

### Fixed
- **Airspy overrun no longer silently freezes the whole decode.** Under high load
  the wideband DSP consumer could stall, the driver's IQ channel filled, and the
  blocking send stopped the USB reaper from posting new reads — the endpoint FIFO
  overflowed and the stream halted with no error or log, which also froze the
  control-channel decode (field-reported on an Airspy R2 at 2.5 and 10 MS/s when a
  voice grant spun up a second IQ consumer). The Airspy deliver path is now
  non-blocking and drops on overrun — matching the RTL-SDR and SoapyRemote paths —
  counting the drop via `iq_underruns_total` and emitting a rate-limited "host
  can't keep up — lower `sdr.sample_rate`" WARN, so the reaper always cycles back
  and the device never underflows.
- **Strong in-channel signal with no sync now warns and points at `sdr.ppm`.** A
  narrowband C4FM carrier that is present but off-frequency (an uncorrected RTL-SDR
  tuner offset beyond the demod's ~±75 Hz tolerance) decoded nothing with no
  indication why. The wideband engine now emits a per-channel "strong signal but no
  sync" WARN when a channel holds strong power with zero sync/FEC across several
  diagnostics windows, naming `sdr.ppm` as the likely fix; the dmr-simplex sample
  config's ppm note is strengthened accordingly (issue #836).
- **RadioReference CSVs exported through Excel on Windows now import.** Such files
  carry a UTF-8 BOM (`EF BB BF`); the raw bytes reached the format sniffer, mangling
  the first header cell so the native-CSV detector failed and import errored with
  "native RR CSV header missing decimal/dec column" or "data at line 1 before any
  # Section marker". A leading BOM is now stripped at the file-read site (covering
  both the CLI import and the web-UI upload) and, defensively, in the reader-based
  entry points (issue #849).

## [v0.5.9] — 2026-07-01

### Added
- **Full-spectrum survey — scan the whole device, name everything, capture any
  signal.** `gophertrunk hunt -survey` gains an end-to-end "what's on the air"
  workflow for undocumented, protocol-dense areas:
  - **`-whole-device`** sweeps the SDR's *entire* tuning range (derived from the
    device itself — 24 MHz–1.766 GHz for an R820T, etc.) instead of a hand-typed
    `-band`, printing the resolved span, step count, and ETA. A new optional
    `sdr.FreqRanger` reports each backend's range; every tuner single-sources its
    PLL bounds so the advertised and enforced ranges can't drift.
  - **Wideband detect + name + stitch.** `-detect-wideband` (auto-on with
    `-whole-device`) finds signals far wider than a channel — cellular LTE/5G,
    WiFi, other OFDM — by detecting occupancy plateaus and *stitching them across
    tunes* to recover the true occupied bandwidth of a signal wider than the
    SDR's instantaneous bandwidth. These are surfaced as **named-but-not-decoded**
    rows: GopherTrunk identifies and can capture them, it does not demodulate them.
  - **Unified inventory row.** Every detected signal now carries a **name**,
    **frequency**, **service/purpose** (from a curated frequency-allocation table
    — FRS/GMRS, amateur, public-safety, ADS-B, ISM, the cellular bands, …), signal
    **quality**, **encrypted?** and **encryption type**, and a **wideband** flag.
    Encryption surfaces from the decode (ALGID → AES-256, ADP/RC4, …); a new
    `-detect-encryption` entropy triage flags *unknown* digital bursts that look
    encrypted. The survey CSV gains the matching columns.
  - **List-driven capture → SigLab / CryptoLab.** From a survey's JSON,
    `gophertrunk hunt -survey-capture <freq|#index> -from survey.json -to
    siglab|cryptolab` records raw IQ of the chosen signal (frequency + occupied
    bandwidth drive the capture) and hands it on — SigLab identify, or an rfscope
    pass that emits a CryptoLab `ks` frames file. The same action is a per-row
    button in the web **Hunt** tab, an `↑/↓` + `c`/`C` keybinding in the TUI Hunt
    panel, and `POST /api/v1/hunt/capture` on the daemon.

### Fixed
- **Airspy R2/Mini reported half its true IQ rate, so wideband decoded
  nothing.** The driver treated the firmware's `GET_SAMPLERATES` table as 2×
  "device" rates and reported half the rate the hardware actually delivers, so
  `ActualSampleRate()` returned e.g. 5 MS/s for an R2 streaming 10 MS/s. The
  daemon then built its wideband down-converter at half rate (logging the
  spurious "SDR streams a different sample rate than requested" warning, issue
  #402), the symbol clock ran 2× off, and no packets decoded. The table is in
  IQ output rates (R2 `{10, 2.5}` MSPS, Mini `{6, 3}` MSPS); the driver now
  matches the requested IQ rate against it directly. The IQ converter is
  unchanged — the firmware still streams the real ADC at 2× and the host
  decimates back down. The same bug also broke the **control channel on an R2
  at 2.5 MS/s** (`sample_rate: 2500000` → `actual_hz=1250000`, continuous
  `no FSW hits`); the daemon now builds the control down-converter at the true
  2.5 MS/s so the symbol clock stays aligned (#851, same root cause as #764).

## [v0.5.8] — 2026-06-30

### Added
- **RF Scope — protocol-agnostic RF network analysis ("Wireshark for the RF
  physical layer").** A new `gophertrunk rfscope` surface analyzes any band — a
  recorded IQ capture or a live SDR — with no prior knowledge of the technology,
  modulation, framing, or encryption, and produces a structured *scene*: an RF
  protocol hierarchy, per-channel I/O-graph activity, burst timing/periodicity,
  an emitter/conversation graph (frequency hoppers collapse into one emitter; it
  defers to `hunt`'s authoritative map when a control channel is present), an
  entropy/encryption triage built on the cryptolab randomness battery, and an
  expert-info anomaly list. It ships as a CLI (`rfscope analyze`/`live`/`list`
  with summary/JSON/JSONL/YAML/CSV export), a Bubbletea cockpit (`rfscope
  cockpit`, `rfscope live -tui`), and a standalone web console (`rfscope serve`,
  built with `make rfscope-web-build`). Unidentified digital payloads can be
  emitted as a cryptolab `ks` frames file (`-frames-out`) that feeds `cryptolab
  classify auto` / `ks reuse` directly.
- **cryptolab external known-key decrypt (no brute required).** When an operator
  has already recovered an unbundled cipher's key (e.g. ran their own TEA1
  brute), `assess crypto` now verifies it through the external cipher and
  decrypts + grades the capture by passing the key via `-keys` with `-extern-cmd`
  / `-extern-algid` and a known-plaintext oracle — the weak-key method reports
  the verified break, so `-brute-bits` is only needed when the key is still
  unknown.
- **cryptolab recipe split-band & rolling descramblers.** The `recipe` pipeline
  gains `descramble-splitband` (`split` fraction of Nyquist) and
  `descramble-rolling` (`frame` samples, `schedule` of split fractions or
  `auto`) ops, bringing the inline analog-voice descrambler steps to parity with
  the standalone `descramble` tool's three modes. The web Recipe Builder renders
  the new float `split` parameter.
- **Crypto Lab is discoverable from the other web consoles.** In a
  `-tags cryptolab` daemon build the main GopherTrunk console shows a *Crypto
  Lab* nav entry and the Signal Lab header shows a 🔐 Crypto Lab link; the
  Crypto Lab console links back to both. All gated on a new
  `runtime.cryptolab_console` flag (`GET /api/v1/runtime`), so the links appear
  only when the console is actually mounted — default builds and standalone
  siglab never show a dead link.
- **cryptolab external-cipher bridge (TEA1 et al.).** `assess crypto` and the
  `recipe` pipeline can now drive an operator-supplied cipher program as a
  subprocess (`engine/extcipher`), so unbundled ciphers — most importantly the
  TETRA TEA1 32-bit backdoor brute — are fully runnable by pointing the harness
  at a vetted tool, without GopherTrunk shipping a cipher it can't verify or
  whose only reference is licence-incompatible. `assess` gains `-extern-cmd` /
  `-extern-algid` (brute the backdoor natively in the plugin, then verify +
  decrypt + grade); the recipe pipeline gains an `extern-decrypt` op. Both are
  CLI-only — the web recipe endpoint refuses host-execution ops (HTTP 403).
- **cryptolab web Recipe Builder.** The cryptolab console gains a *Recipe
  Builder* tab that drives the `recipe` pipeline interactively (config-builder
  style): pick an input, assemble an ordered operation list from a palette with
  per-step parameters and move/duplicate/remove, run it server-side, and read
  the per-step report plus the final bytes (with download). Backed by new
  `GET /api/v1/cryptolab/recipe/ops` and `POST /api/v1/cryptolab/recipe`
  endpoints.
- **cryptolab DMR decryption + generic RC4.** `assess crypto -protocol dmr`
  now actively attempts DMR privacy with the real cipher cores (RC4 "Enhanced
  Privacy", DES/3DES/AES-OFB) keyed with operator-supplied material, and the
  recipe pipeline gains a generic `rc4-decrypt` op. DMR's vendor key/IV
  derivation is the analyst's to supply; the cipher cores are bundled.
- **cryptolab security-test suite** (`-tags cryptolab`). New analysis and
  active-attack tools, ported from the industry crypto-tool landscape and
  optimized for RF:
  - `assess crypto` — a security-test harness that attempts to decrypt captured
    encrypted frames by every applicable method (cipher-strength, a
    cross-protocol P25/TETRA/DMR known-weakness advisory, IV reuse,
    known-plaintext, default/weak keys against the real ADP/DES/3DES/AES
    ciphers, reduced-keyspace brute force, keystream-LFSR prediction) and
    grades each, with an overall `RESISTANT` / `PARTIAL` / `BROKEN` verdict. A
    verified complete decryption means the deployment failed the test. The
    advisory surfaces published breaks even for unbundled ciphers (e.g. the
    TETRA TEA1 32-bit backdoor, CVE-2022-24402).
  - `randomness battery`/`quick` — NIST SP 800-22 statistical randomness tests
    on a keystream/payload bitstream (strong vs. structured).
  - `classify auto` — triage an unknown payload's obfuscation class and
    recommend the next tool.
  - `ks reuse`/`mtp`/`extract` — keystream-reuse / many-time-pad recovery
    (P25 OFB/ADP keystream reuse via a repeated Message Indicator).
  - `stats period` — autocorrelation period detection and repeated-n-gram
    histogram.
  - `recipe run` — a CyberChef-style operation pipeline: chain byte transforms
    (XOR, the real ADP/DES/3DES/AES cipher decrypts, bit reversal, spectral
    inversion, hex/base64) and analyses (entropy, randomness) from a JSON/YAML
    recipe, piping the bytes between steps.
- **Live decoder → cryptolab crypto-frame bridge.** Setting
  `recordings.crypto_capture_path` makes the P25 Phase 1 voice composer append
  each encrypted superframe's Message Indicator + encrypted voice frames as
  JSONL for `cryptolab assess`/`ks`. Off by default (no effect on the voice
  path when unset).

## [v0.5.7] — 2026-06-29

Headlined by a **P25 Phase 2 voice-decode fix**: the H-DQPSK receiver now
recovers the carrier frequency, so the Phase 2 voice follower locks
superframes on ordinary non-TCXO tuners (e.g. RTL-SDR) instead of only on a
TCXO-clocked Airspy. Rounded out by live-audio quality fixes — decoded voice
fades cleanly at call end, the WebUI plays one call at a time instead of
mixing overlapping talkgroups, and recording filenames render in the
configured display timezone — plus a spectrum-panel follow-state fix.

### Added
- **P25 Phase 2 per-call MAC census** (#813). An end-of-call census logs once
  per voice chain — superframes locked, a per-`SlotType` subframe histogram,
  MAC subframes seen, and MAC PDUs decoded — so a silent decode pins exactly
  which pipeline stage (superframe sync / ISCH classification / MAC FEC)
  produced nothing on real air. Telemetry only; no protocol/FEC/geometry
  logic changes.
- **"Solution Postmortem" blog category** on the docs site (#808).

### Changed
- **Recording filenames render in the display timezone**, not always UTC. The
  per-call WAV basename now honours `display.timezone` — a configured non-UTC
  zone gets a filename-safe numeric offset like `+1000`, while UTC still
  formats as a literal `Z`, so existing filenames are unchanged.

### Fixed
- **P25 Phase 2 H-DQPSK carrier-frequency recovery** (#813). The Phase 2
  voice follower never locked a superframe on real traffic (a reporter saw
  `superframes=0` on 67/67 calls) even though the same RTL-SDR decodes Phase 1
  fine: the H-DQPSK receiver had no carrier-frequency recovery, so a real
  tuner's residual offset rotated every symbol out of its quadrant and the
  outbound sync never correlated. The receiver now does a one-shot coarse
  carrier seed → NCO de-rotation → AGC → Gardner → Costas fine loop (on the
  `ClockGardner` path only; clean zero-offset streams stay a no-op), and the
  Costas lock phase is now rotation-aware for the π/8 H-DQPSK constellation.
  Fixes both the voice follower and the control-channel path.
- **Decoded digital voice fades to zero at call end** (P25/DMR). Short
  transmissions ended on a hard waveform discontinuity — an audible
  scratch/click — because digital voice, unlike the analog FM chain, had no
  end-of-call ramp. A call now appends a short (~10 ms) linear fade to both
  the recorded WAV and the live decoded fan-out; silent/dead-key calls are a
  no-op.
- **WebUI live audio plays one call at a time.** The browser player opened the
  audio stream unfiltered, so every concurrent voice call's PCM arrived
  interleaved into one body and talkgroups overlapped. The player now follows
  the primary (most recently started) active call and filters the stream to
  its device, re-pointing as the primary changes so audio switches cleanly
  between calls — standard scanner behaviour.
- **Spectrum panels keep their follow state live** (#810). The
  Mixer/Tuning/Histogram/Constellation/SymbolScope panels read active calls
  from the shared store but nothing refreshed it off the Active/Dashboard
  routes, so opening a panel directly froze it on a stale "following call".
  Each panel now polls active calls itself, and re-checking Hold parks the
  view on the control channel instead of a possibly-stale call frequency.

### Internal
- End-to-end regression test for the adjacent-carrier offset WARN through the
  real `ccdecoder.Decoder` (#815), guarding the live behaviour the reporter
  confirmed — a control lock ~12.5 kHz off-frequency tripping the WARN —
  which the existing stubbed tests and the `replay` path did not exercise.

## [v0.5.6] — 2026-06-28

Headlined by the **`cryptolab` cryptographic-research toolkit** — a new,
opt-in subcommand and browser console for byte-oriented cipher research — and
by broader P25 visibility in the live views: the decoded **IDEN_UP
frequency-band table** and **every active talkgroup** (not just the calls a
tuner is following) now surface in the Systems and active-call panels, Phase 2
encrypted calls populate **ALGID/KID** off the on-air MAC_PTT slot, and the
control decoder now **warns when it has locked onto an adjacent site
off-frequency** instead of silently decoding the wrong site.

### Added
- **`cryptolab` — optional RF cryptographic-research toolkit**. A new,
  opt-in `gophertrunk cryptolab` subcommand collects byte-oriented research
  tools — statistical triage (entropy / index-of-coincidence / chi-square /
  XOR key-length), classical-cipher brute force (single/repeating XOR, Caesar,
  and Vigenère with English and crib scoring), LFSR/keystream analysis (Berlekamp–Massey, keystream
  extraction), CRC parameter recovery, and analog voice spectral
  descrambling — plus a pluggable subject framework for studying byte-oriented
  obfuscators, with an initial length-seeded-obfuscator recovery suite (gauge
  sweep, structure/wiring enumeration, a monotone+resumable cell solver, and
  from-seed simulation). It is **excluded from the default build** and linked
  in only with `make build TAGS=cryptolab` (the same opt-in pattern as the
  DVSI vocoder). A browser console (`gophertrunk cryptolab serve`) mirrors the
  `siglab`/`configbuilder` consoles — a schema-driven form exposes every tool,
  mode, and setting, streams the live run log, and renders the structured
  result with downloadable artifacts. See `docs/cryptolab.md`.
- **`cryptolab` toolkit expansion**. The `brute` tool gains a **monoalphabetic
  substitution** solver (frequency-seeded hill-climbing with random restarts,
  scored by an embedded English trigram model). The `descramble` tool gains
  **split-band** inversion (independent low/high sub-band inversion about a
  configurable split) and **rolling-code** inversion (per-frame split schedule,
  with `auto` detection of each frame's inversion). The web console is now also
  **mounted inside the main daemon at `/cryptolab/`** when `gophertrunk` is
  built with `-tags cryptolab`, so it is reachable from the running daemon
  without a separate `cryptolab serve`; the default daemon build is unaffected.
- **P25 IDEN_UP frequency-band table in the live views.** The full P25
  IDEN_UP / identifier-update band table GopherTrunk already decoded (and
  rendered in the network report) now overlays onto `GET /api/v1/systems` and
  the web Systems detail modal as a "Frequency bands (N)" section beside the
  neighbour-site list. Operators can read the band plan SDRtrunk-style and map a
  neighbour's channel id/number back to an absolute frequency without doing it by
  hand. Values come from the same live topology snapshot as the report, so they
  match exactly (TDMA flag and transmit offset included).
- **All active talkgroups surfaced, not just tuner-bound calls.** The active
  panels previously showed only calls bound to a voice tuner, so a single-voice-
  tuner setup could only ever display one active talkgroup even when several
  calls were up. A control-channel activity tracker now records every voice grant
  the control channel announces; the active-calls API merges tuner-decoded and
  control-channel-observed calls with a `following` flag, and the TUI and web
  active panels render observed-only calls distinctly. Audio is still limited by
  tuner count — the display of who's *up* no longer is.
- **P25 Phase 2 ALGID/KID from the on-air MAC_PTT slot** (#813). Real Phase 2
  systems carry the encryption sync (ALGID/KID/MI) in the MAC_PTT message that
  begins each transmission, keyed by slot type rather than a MAC opcode, so the
  previous opcode-keyed accessor never matched on air and encrypted calls left
  `algorithm_id`/`key_id` blank. PTT-slot PDUs are now decoded and routed through
  the existing call-encryption backfill, and the per-channel MAC census logs the
  payload hex for field confirmation. Flagged a working model pending on-air
  validation; degrades gracefully if the layout is wrong.
- **Cryptography & cryptanalysis field-guide category and a dedicated SigLab
  user guide** (docs). New cryptanalysis-method reference pages plus a standalone
  Signal Lab user guide, with a broken link fixed.

### Fixed
- **Adjacent-site off-frequency control lock now warns** (#815). A strong
  adjacent-site P25 control carrier ~12.5 kHz away can bleed through the
  narrowband receiver, lock, and decode the *neighbouring* site's identity while
  still reporting the tuned frequency — with no indication anything is wrong.
  While locked, GopherTrunk now emits a throttled WARN when the total carrier
  offset from the configured frequency exceeds a threshold (default 4 kHz,
  `sdr.carrier_offset_warn_hz`), naming both plausible causes (adjacent-site lock
  or a mistuned oscillator). Advisory only — it never retunes — and the live
  offset is surfaced on `GET /api/v1/sites` so the mismatch is visible without
  dropping to capture/spectrum.

## [v0.5.5] — 2026-06-27

A reception-and-robustness release for wideband and DMR captures, plus the
talker-alias cryptanalysis writeup. **Tier II conventional DMR now decodes
2-slot interleaved voice by default** (#644), the **wideband voice-tap DDC is
span-aware** so grants out at the band edges actually tune, and **SoapyRemote
overruns are surfaced and shed** instead of silently shredding every channel.

### Added
- **2-slot interleaved voice by default for Tier II conventional DMR** (#644).
  A DMR repeater carrier is 2-slot TDMA, so the single-slot voice decoder
  sliced alternating timeslots into each superframe — the "DJ scratch", garbled-
  audio signature from the field report (every quality line showed
  `lc_superframes=0` with real, FEC-clean AMBE). `proto=dmr-tier2` conventional
  systems now default to the 2-slot interleaved cadence so the slot router binds
  and audio reconstructs cleanly.

### Changed
- **Span-aware voice-tap DDC so outer wideband grants tune.** A wide DMR plan on
  a 10 MS/s capture has voice grants out past ±1.9 MHz; the virtual tuner
  advertised the full IQ window and the engine bound those grants, but the per-
  call DDC was built without span and rejected any offset beyond ±1.1 MHz, so the
  outer carriers produced no audio. The per-call bank is now sized from the tap
  offset (the span-aware path #764 added for the control channel), so any grant
  inside the advertised band actually tunes.
- **SoapyRemote overruns are surfaced and drained without stalling the radio.**
  At high sample rates a blocked reader stopped draining the socket and stopped
  sending flow-control ACKs, so the device overflowed and dropped samples,
  shredding every channel's framing at once — with only an invisible per-datagram
  DEBUG line as a signal. Overruns are now reported at a rate-limited WARN with
  running counts and an actionable hint, and the read loop never blocks (it sheds
  the oldest queued chunk and counts it), keeping the socket drained and ACKs
  flowing. The channelizer per-tap loop is also parallelized across CPU cores, and
  an oversampled capture rate now draws a lower-the-rate advisory at startup.

### Docs
- **Talker-alias cipher cryptanalysis** (#773): a chosen-plaintext capture
  procedure and the documented cryptanalysis findings (product-form decode
  decomposition), linked to the issue thread.

## [v0.5.4] — 2026-06-26

A wideband-robustness and capture-guidance release. Multi-tap wideband front
ends get **`gain: "auto"` guidance** and can now **host dense plans (70-DMR)
instead of crashing at init**, `gophertrunk capture` warns on **over-high
sample rates**, talkgroups **auto-populate from live control-channel grants**,
and the unverified Motorola talker-alias cipher is **gated with corrected
provenance** (#773).

### Added
- **Capture sample-rate guidance** (#771). `gophertrunk capture` now prints a
  one-line hint when a high native rate (>4 MS/s) is chosen for a narrowband
  trunking capture, explaining that the down-converter normalises to 48 kHz and
  that the top native clock on wideband front-ends (e.g. Airspy R2 at 10 MS/s)
  can degrade in-channel SNR via phase noise / reciprocal mixing — the verified
  root cause of the #771 no-lock report. A new "Choosing a sample rate" section
  in `docs/hardware.md` documents the finding and recommends ~2.4–2.5 MS/s for
  control-channel roles.
- **Auto-discover talkgroups from control-channel grants.** The Talkgroups
  database previously loaded only from a hand-maintained CSV, so an operator
  starting empty saw bare numbers. Each talkgroup is now catalogued the first
  time it is granted on the control channel (skipping unit-to-unit / interconnect
  grants), tagged "Discovered" and surfaced in Database → Talkgroups. In-memory
  only and never silently widens a curated scan list — the operator opts a learned
  talkgroup in from the UI.

### Changed
- **`gain: "auto"` guidance for multi-tap wideband devices** (#749). A single
  fixed gain on a shared front end can't serve sites of differing strength —
  picking a gain so the strongest site doesn't clip leaves weaker co-tenants at
  the ADC noise floor. GopherTrunk now WARNs at startup when a `role: wideband`
  dongle with >1 channel is pinned to a manual gain (and the per-tap low-power
  WARN suggests `gain: "auto"` too), with the AGC recommendation documented in
  `config.example.yaml` and `docs/hardware.md`.
- **Dense wideband plans are hosted on the channelizer instead of crashing at
  init.** Very dense wideband plans (e.g. 70-DMR) now stay on the channelizer
  (a per-tap DDC is too heavy at that scale) so they initialise and run, and the
  web plots follow the voice channel on wideband SDRs.

### Fixed
- **Gated the unverified Motorola talker-alias cipher; corrected false
  provenance** (#773). RIDs resolve on live Phase 2 traffic but no talker-alias
  *text* ever decodes: the per-byte substitution cipher was AI-authored in #376
  yet its comments claimed it was a reverse-engineered fact "identical across
  every open-source decoder." A clean-room attempt showed the cipher is
  mathematically underdetermined from the one partial capture available, and
  SDRtrunk's GPLv3 table is off-limits to Apache-2.0 GopherTrunk. The misleading
  provenance is corrected to the truth (structure inferred from the public #773
  protocol work) and the unverified decode is gated rather than shipping fake
  confidence.

## [v0.5.3] — 2026-06-25

Headlined by **neighbor (adjacent) sites in the live views** — the P25 Adjacent
Site Status Broadcasts (opcode 0x3C) GopherTrunk already decoded now surface in
the always-on monitoring surfaces (decoded-message log, the TUI and web Systems
panels, and the `/api/v1/systems` responses), not just the drill-in report. It
also lands a **configurable display timezone** (`display.timezone`) that renders
every human- and machine-facing timestamp in the host's local time by default
(overridable to UTC or any IANA zone), and an **opt-in voice enhancement chain**
(`recordings.enhance`) that trades a little faithfulness for the cleaner, louder
"sound-good" audio the rival decoders produce — band-limiting + uniform loudness,
shaping both recordings and live audio from a single point. Rounded out by a
power-complementary unvoiced-synthesis window that removes a buzzy ~7 dB tremolo
from the IMBE/AMBE+2 vocoders (#644).

### Added
- **Neighbor (adjacent) sites in the live views.** GopherTrunk already decoded
  P25 Adjacent Site Status Broadcasts (opcode 0x3C) but only surfaced them in the
  system drill-in report and `gophertrunk replay`. They are now visible in the
  always-on monitoring surfaces: the decoded-message log prints an SDRtrunk-style
  "Neighbor Sites" block (deduplicated — re-emitted only when the adjacent-site
  set changes), and the TUI and web Systems panels gain a neighbour count column
  plus a neighbour list in the system detail. `GET /api/v1/systems` and
  `/api/v1/systems/{name}` now carry a `neighbors` array (RFSS/Site with
  band-plan-resolved downlink/uplink frequencies).
- **Configurable display timezone** (`display.timezone`). "Local" (default),
  "UTC", or any IANA name (e.g. "America/New_York") for the human-facing
  timestamps.
- **Opt-in voice enhancement chain** (`recordings.enhance`). A "sound-good"
  post-vocoder chain for decoded digital voice — rumble high-pass (~250 Hz),
  warmth high-shelf, telephone-band low-pass (~3.4 kHz, like OP25), a louder AGC
  target (22000 vs the faithful 18000), and an optional soft-knee compressor.
  It deliberately trades a little faithfulness for the cleaner/louder sound the
  rival decoders produce: OP25 band-limits its output, Trunk Recorder ships
  loudness normalization on by default, and DSD/DSDPlus run an aggressive output
  AGC — uniform loudness + band-limiting, not exotic EQ, is what makes them sound
  "better" (SDRtrunk, by contrast, plays raw vocoder output and has open
  requests for exactly this). Because the recorder decodes each call once and
  fans the PCM out to disk and live monitoring, the chain shapes **both**
  recordings and live audio from a single point. Off by default — the faithful
  path stays byte-identical — and surfaced near the top of the Config Builder.
  Toggling `recordings.enhance.enabled` also live-applies via
  `PATCH /api/v1/settings` (takes effect on the next call). Subsumes
  `warm_dmr_audio` (now superseded) by extending the warmth shelf to all
  protocols.
- **Opt-in "warm" DMR voice decoder** (`recordings.warm_dmr_audio`, #644). A
  gentle output high-shelf (≈2 dB cut above 1.5 kHz) that softens the
  bright/thin "digital" timbre of software AMBE+2 decode, selectable via the new
  `ambe2-dmr-warm` vocoder. It is a listener tone preference, not a
  codec-quality fix — the residual synthetic character of low-bitrate AMBE+2 is
  intrinsic to software decoders (mbelib, SDRtrunk's JMBE, and GopherTrunk all
  share it); only a DVSI hardware vocoder removes it. Off by default; DMR only.

### Changed
- **Timestamps now render in local time by default**, not UTC, across every
  human- and machine-facing surface. The decoded-message log, power log and TUI
  panels (events / dashboard / tone alerts) previously forced GMT+0 ("…Z"); the
  JSON/gRPC API (RID activity & history, active calls, location reports, the
  `/health` daemon time), webhook payloads and rdioscanner uploads did the same.
  All now render in the host's local timezone, overridable via `display.timezone`
  (including back to "UTC"). The API/webhook/rdioscanner timestamps stay RFC3339
  but now carry an explicit numeric offset (e.g. `+02:00`, or `Z` when UTC), so
  they remain an unambiguous, parseable instant.

### Fixed
- **Unvoiced-synthesis tremolo in the MBE vocoders** (#644). The §6.4 unvoiced
  overlap-add used a Hann window that is not power-complementary at the
  160-sample hop, modulating the synthesized noise floor ~7 dB at the 50 Hz
  frame rate (a buzzy artifact, most audible on noisy/fricative speech).
  Replaced it with a power-complementary tapered-cosine window so the noise
  floor is flat. Shared by the IMBE (P25) and AMBE+2 (DMR/NXDN/dPMR) paths.

## [v0.5.2] — 2026-06-24

A maintenance release headlined by a **generic JSON webhook call sink** —
POST one stable-schema JSON object per completed call to any HTTP endpoint, so
GopherTrunk feeds custom dashboards and automations alongside the existing
OpenMHz / Broadcastify Calls / RdioScanner / Icecast backends. The rest is
voice-path robustness: DMR 2-slot cadence is now picked by AMBE FEC instead of
the unvalidated embedded Link Control (fixing garbled "sounds-encrypted" audio
on 288-cadence carriers, #644), calls that never deliver a single voice frame
end at a bounded 7 s window instead of hanging on the 30 s watchdog (#788), and
siglab now names *why* a control channel did not lock with an opt-in soft-sync
fallback for marginal captures (#771).

### Added
- **Generic JSON webhook call sink** (`broadcast.webhook`, #404, #268). A new
  outbound call-streaming backend that POSTs one `application/json` object per
  completed call with a documented, stable schema: system, protocol, talkgroup
  (+label), source RID, frequency, P25 site identity (channel/RFSS/site/NAC),
  timeslot, encryption + emergency flags, patched groups, and RFC3339
  start/stop timestamps. An optional `Authorization` header is sent verbatim and
  `include_audio` opt-in embeds the base64 MP3 (default off keeps it a
  lightweight metadata feed). Reuses the existing Manager fan-out (system
  filter, min-duration gate, bounded exponential-backoff retry); configure under
  `broadcast.webhook[]` and in the web Config Builder. See `config.example.yaml`.

### Changed
- **siglab names the no-lock reason + opt-in soft-sync fallback** (#771). The
  scan verdict now classifies *why* a control channel did not lock —
  SNR/EVM-limited, frame-sync-not-aligned, not-the-control-channel, or
  no-signal — from the demod and frame-decode metrics already gathered, rendered
  after the "did NOT lock" line and serialized into the CSV/JSON/YAML summaries.
  A `replay -soft-sync` flag (off by default; the daemon is unchanged) widens the
  P25 FSW correlator so sync words carrying 5–8 symbol errors decode, but admits
  those looser hits only through the existing TSBK-CRC-corroborated marginal NID
  tier, so a looser sync extends reach into marginal-SNR captures without
  manufacturing a false lock.

### Fixed
- **DMR 2-slot cadence detected by AMBE FEC, not the embedded LC** (#644). The
  interleaved DMR voice decoder picked its same-slot TDMA cadence solely by which
  candidate stride reassembled a CRC-valid embedded Link Control — a decode that
  frequently never validates on a real outbound carrier, so it fell back to the
  264-dibit cadence. On a 288-cadence carrier that sliced every burst 24 dibits
  off, splicing the other timeslot's / the CACH's bits into each AMBE frame and
  rendering audio as structured noise that "sounds encrypted" (the reopened
  symptom of #644). Cadence is now scored by AMBE Golay(23,12) corrected-bit
  count when no candidate yields an authoritative LC: a correct slice decodes
  with ~0 corrected bits, a wrong slice scores far higher, and a ceiling-and-
  margin gate keeps genuinely garbled data from locking a cadence. The LC
  remains authoritative when it does decode.
- **Silent-from-start calls end at a bounded window, not the 30 s watchdog**
  (#788). A voice grant whose channel never delivered a single matching voice
  frame (carrier already dropped, a stale CC grant re-announcement, or a
  mis-tuned / under-gained tap) was held by the boundary tracker for the engine's
  full call-timeout watchdog — 30 s by default — showing as an "active" call with
  a climbing ELAPSED and no audio. A tracker that has never seen a matching voice
  frame now ends the call (reason `timeout`) once it has run for 2× hangtime
  (7 s by default); if voice resumes, the CC re-announces the grant and a fresh
  call starts.

## [v0.5.1] — 2026-06-23

A maintenance release headlined by a new **ka9q-radio network SDR source** —
mount a channel from a remote `radiod` instance over IP multicast as a virtual
tuner, so one well-sited front end can feed many GopherTrunk decoders across a
LAN — and a fix that restores **wideband decode at sample rates above
2.5 MS/s** (#764), where a `role: wideband` dongle run at 10 MS/s went deaf
across every tap. The rest is P25 control-channel work: System ID recovered
from adjacent-site broadcasts, RFSS/Site from the Location Registration
Response, hex ID rendering, a corrected Phase 2 Motorola talker-alias
reassembly, and new raw-broadcast / event-log field diagnostics.

### Added
- **ka9q-radio network SDR source** (`sdr.ka9q_radio`, #765). Consume a channel
  from a remote ka9q-radio `radiod` instance over IP multicast, in pure Go.
  radiod runs fast-convolution downconverters on a front end and multicasts each
  channel as RTP; a channel in raw "linear" IQ mode (output_channels = 2) is
  mounted as a virtual tuner, so one well-sited radiod can feed many GopherTrunk
  decoders across a LAN. The driver discovers the channel's IQ multicast group,
  sample rate and encoding by polling radiod's status group, resolves `.local`
  instance names via mDNS, retunes via RADIO_FREQUENCY commands, and decodes
  s16/f32 (either byte order) IQ payloads. Configure under `sdr.ka9q_radio`
  with the status group `addr` and channel `ssrc`; see `config.example.yaml`.
- **P25 raw status-broadcast dump + live event log** (#779). Two additive field
  diagnostics, no decode-behaviour change. A per-opcode sampled raw-payload +
  decoded-field dump for the handled adjacent (0x3C), network (0x3B) and RFSS
  (0x3A) status broadcasts captures the bytes behind a reported neighbour /
  identity mismatch when there is no IQ to replay. An optional live event
  JSONL/NDJSON sink (`log.event_log`) records every bus event as one JSON line
  in the same envelope the SSE/WS streams emit, with size-capped rotation;
  surfaced in the web Config Builder.

### Changed
- **P25 identity recovered from more control-channel opcodes** (#766, #774).
  Systems that never transmit Network/RFSS Status Broadcasts (0x3B/0x3A) used
  to leave the web "Network identity" panel stuck on "Awaiting status
  broadcasts". The System ID is now voted in from Adjacent Site Status
  Broadcasts (0x3C), and RFSS/Site from the Location Registration Response
  (LOC_REG_RSP, 0x2B) — the practical identity source on such systems. WACN
  publishes the instant the Network Status Broadcast lands, and a new
  per-opcode seen-counter lets the hunt/siglab layers distinguish a genuinely
  unavailable WACN (NSB never transmitted) from a decode gap.
- **P25 IDs render in hex** (#774). Site-update events and the systems/sites
  REST DTOs gain `*_hex` fields (decimal values unchanged); the web "Network
  identity" card and the TUI render WACN/System ID/RFSS/Site in the configured
  base (`web.id_base`, hex default).

### Fixed
- **Wideband DDC/channelizer decode at sample rates above 2.5 MS/s** (#764). A
  `role: wideband` dongle run above 2.5 MS/s went deaf across every tap. The
  DDC path now runs a single shared decimate-by-D stage over the wideband
  stream to bring it into [2.5, 5) MS/s before the per-tap mixers, pinning
  per-tap cost to the proven ~2.5 MS/s regime so the pump goroutine keeps real
  time (below 5 MS/s the 2.4 MS/s path is unchanged). The channelizer bin count
  now scales with the sample rate to hold ~150 kHz bins (64 bins at 10 MS/s)
  instead of colliding adjacent carriers into one bin.
- **P25 Phase 2 Motorola talker-alias reassembly** (#773). The Motorola FACCH-S
  alias data fragments begin on the low nibble of their sequence octet and must
  be concatenated as a nibble stream; the previous code dropped that leading
  nibble and concatenated whole bytes, shifting the cipher region by 4 bits so
  the alias decoded to garbage and failed safe to empty. Reassembly is now
  nibble-aligned (the end-to-end decoded string remains air-unverified).
- **P25 Motorola talker-alias cipher gated as unverified** (#773). A clean-room
  attempt to derive the per-byte cipher from the one partial capture available
  (RID 200062) showed it is mathematically underdetermined — dozens of distinct
  constant-sets reproduce the known bytes while disagreeing on the unknown ones,
  and one alias character is unrecoverable from that sample — so the substitution
  table and constants cannot be pinned without ground truth (and SDRTrunk's GPLv3
  implementation cannot be ported into Apache-2.0 GT). The decode now carries a
  `CipherVerified` flag (false) and `DecodeMessage` never reports an alias as
  reliable while it is false, so a possibly-wrong table can never surface a
  fabricated name as a confirmed alias. Misleading "reverse-engineered fact"
  comments on the table were corrected to state the true unverified provenance.
- **P25 autotune no longer over-corrects** (#774). Implausible single AFC
  measurements are rejected, a warm-up of several samples is required before any
  correction is applied, and only cleanly-decoded voice calls feed the estimate,
  so convergence stays in the low-Hz range instead of drifting into the kHz.
- **Web CC Activity table freezes synchronously on pause** (#772). The pause
  snapshot is now captured during render the first time pause is seen rather
  than in a post-paint effect, closing the window where an SSE batch could leak
  live rows through after the click. The web vitest suite is also wired into CI.

## [v0.5.0] — 2026-06-22

A feature release headlined by a **standalone P25 Phase 2 talker-alias
signalling follower**: on Phase 2 systems the alias rides the traffic
channel's FACCH-S MAC signalling during hangtime, so on a busy multi-site
system — where most grants never get a voice tap and encrypted calls tear
down before hangtime — it was almost never decoded. A new signalling-only
follower allocates lightweight DDC taps on a `role: wideband` dongle and
harvests the alias off the traffic channel independent of the voice pool, the
way SDRTrunk does with two SDRs. Alongside it, a new **decode-activity-gated
power log** gives the wideband engine an opt-in, per-channel IQ-power
diagnostic that only records windows where a protocol is actually decoding —
the "decoding but the signal is marginal" view — instead of spamming every
idle or off-band channel.

### Added
- **P25 Phase 2 talker-alias signalling follower** (`signalling_taps`, #376).
  On Phase 2 systems the talker alias rides the traffic channel's FACCH-S MAC
  signalling during hangtime, not the control channel — so decoding it used to
  require a voice tuner following the call. On busy multi-site systems most
  grants never get a voice tap (and encrypted calls are torn down before
  hangtime), so the alias was almost never decoded. A new signalling-only
  follower (`internal/sigfollow`) allocates lightweight DDC taps on a `role:
  wideband` dongle's IQ stream and harvests the alias off the traffic channel
  independent of the voice pool — the way SDRTrunk does with two SDRs. Enable
  it per wideband device with `signalling_taps: N` (0 disables; 2-4 suits a
  busy Phase 2 system). The FACCH-S MAC dispatch is now shared between the
  voice composer and the follower so the two paths never diverge. Decoded
  aliases bind onto the RID automatically via the affiliation tracker, with no
  extra wiring.
- **Decode-activity-gated power log** (`log.power_log`). A new opt-in,
  rotating per-channel IQ-power log for the wideband engine. Each line is
  gated on decode activity across all four wideband protocols (DMR Tier II /
  Tier III, P25 Phase 1 / Phase 2), so idle and off-band channels never
  appear. By default it records only low-power (weak-signal) windows on
  channels that are actively decoding — the "decoding but the signal is
  marginal" diagnostic — with `log.power_log.all_windows: true` opting into a
  full power time-series of every decode-active window. To support the gate,
  DMR Tier III and P25 Phase 2 control channels now expose a `DecodedFrames()`
  counter alongside the existing Tier II / Phase 1 counters.

## [v0.4.9] — 2026-06-21

A field-driven bug-fix release built around six issues reported on a live P25
Phase 1 system, plus follow-up audio plumbing and import hardening. The
headline fix closes a **cross-call audio-bleed window in the live PCM fan-out**:
the earlier on-disk CallID fence didn't cover the streaming tap, so a reused
wideband voice-tap serial could relabel a draining call's audio with the next
call's talkgroup. The web **Scanner tab no longer crashes** on a null
systems/channels payload, **trunked hunts now converge** on identity and
topology instead of timing out in a 3 s dwell, and discovery stops inventing
bogus talkgroups from unit-to-unit / telephone / SNDCP-data grants. On the side:
RID and talkgroup **alias imports are hardened against mojibake** (UTF-16/BOM
SDRTrunk exports are transcoded and non-printable runes stripped), `sdr list`
**prints full HackRF serials** with a bounded `--probe`, and the gRPC API can
finally **stream raw IMBE/AMBE+2 vocoder frames** to `include_raw` subscribers.

### Added
- **Raw vocoder frame streaming over gRPC** (#746). The
  `AudioSubFilter.IncludeRaw` flag was a near no-op — `WriteRawFrame` was never
  wired into the publisher, so raw IMBE / AMBE+2 frames stayed recorder-only. A
  new raw tap mirrors the decoded-PCM path and fans the verbatim frame (plus
  vocoder name and CallID) to the audio publisher before decode, so it fires
  even for protocols with no in-process decoder (ProVoice, encrypted) where the
  raw bytes are the only audio. Raw is purely additive — PCM-only clients
  (including the WebUI) are unaffected, and the cross-call fence applies at both
  the publisher and recorder layers.
- **Monitor-minutes field on the blind-sweep hunt form** (#746). Only the
  parse-control-channel form sent `monitor_seconds`; the blind-sweep payload
  omitted it, so a sweep could never engage the converge-and-stop monitor
  (backend default 0 = off). The sweep form now carries a "Monitor (minutes,
  0 = off)" field, so a sweep that locks a control channel can monitor it until
  identity, neighbors, and band plan settle.

### Changed
- **`sdr list` shows full HackRF serials and bounds `--probe`** (#745). The
  fixed-width SERIAL column front-truncated to 16 chars, which for a HackRF cut
  off the meaningful tail of its 32-hex part_id+serial and left only the
  all-zero prefix (reported as `0000000000000000`); TUNER and PRODUCT were
  clipped too. Columns now size to the widest value present, and each
  `--probe` open+info+close is wrapped in a bounded helper so a wedged device
  can't hang the command. Adds a Linux (udev) setup section to the HackRF doc.
- **RID / talkgroup alias imports hardened against mojibake** (#744, issue
  #711). A shared sanitization layer is wired into both the RID and talkgroup
  CSV/JSON loaders: a UTF-16 (LE/BE) or UTF-8 BOM is honoured and transcoded to
  plain UTF-8 (neutralising Windows/SDRTrunk exports), and text fields are
  reduced to printable ASCII, dropping control chars, NULs, and non-ASCII
  mojibake. BOM-less ASCII/UTF-8 passes through untouched. Promotes
  `golang.org/x/text` to a direct require.
- **Trunked hunts default to the converge-and-stop monitor** (#743). The web
  hunt previously ran a 3 s buffered dwell; P25 status broadcasts cycle too
  slowly to land in 3 s, so only NAC surfaced. A trunked hunt now defaults to
  the streaming monitor that ends early once identity + topology settle.

### Fixed
- **Cross-call audio bleed when a voice-tap serial is reused** (#743). The
  on-disk CallID fence guarded only the WAV; the live PCM fan-out (recorder
  decodedTap → AudioPublisher) was keyed purely by device serial, so a reused
  wideband voice-tap serial leaked the previous call's still-draining audio to
  subscribers filtered on the new call's talkgroup. The session's CallID is now
  threaded through to `WritePCMForCall`, which drops a frame whose CallID no
  longer matches the serial's bound call.
- **Web Scanner tab crash on a null payload** (#743, #746). A nil Go slice
  marshals to JSON `null`; the Scanner tab dereferenced `systems.length` /
  `channels.length` and crashed with "Cannot read properties of null". The
  `/api/v1/scanner` payload now emits `[]` and the frontend null-guards the
  reads, with frontend tests covering both the null-shaped and populated
  snapshots.
- **Hunt identity/neighbors stuck on "awaiting status broadcasts"** (#743).
  Beyond defaulting to the streaming monitor, topology folding no longer drops
  a legitimate `RFSS=0` / `Site=0`.
- **Bogus talkgroup from non-group grants** (#743). Unit-to-unit / telephone /
  SNDCP-data grants publish a 24-bit target unit as the grant "group", and
  discovery was recording every grant group as a talkgroup. These grants are
  now flagged Individual and skipped when building the hunt talkgroup list (the
  frequency is still recorded on the site).
- **Spurious talkgroup↔frequency association** (#743). The per-talkgroup
  frequency list is dropped — on a trunked system the traffic channel is
  assigned dynamically per call, so a talkgroup has no fixed frequency. The
  site's distinct voice-channel pool is unchanged.

## [v0.4.8] — 2026-06-20

This release is dominated by a **six-phase operator-console overhaul** that
rebuilds the web UI's navigation, feedback, primitives, tables, dense panels,
and accessibility from the ground up. The flat tab bar is replaced by a
registry-driven app shell — a collapsible desktop sidebar, a mobile bottom nav
+ drawer, and a ⌘K/Ctrl-K command palette — that reaches all 31 routes,
including six DSP panels that were previously unreachable except by URL. On top
of that: a toast notification system with a shared polling hook that kills
re-render flicker and shows reconnect state, a reusable primitive layer with a
new light theme and a comfortable/compact density axis, a DataTable with
built-in search / pagination / inline actions / column visibility, regrouped
Hunt / Scanner / Settings panels, and a pass over focus traps, a skip link,
reduced-motion, and chart labelling (mirrored into the Signal Lab and Config
Builder SPAs). On the decode side, **P25 TSBK coverage** gains named standard
OSPs and a field-decoded Secondary Control Channel Broadcast — Explicit (0x29),
empty/all-muted recordings are suppressed to stop tiny-file spam, and a
per-call ID closes a cross-call audio-bleed window. The docs grow a new
**Digital & Trunked Radio** learning path and a **Software Development** domain
in the Reference encyclopedia.

### Added
- **Web console navigation overhaul — app shell + grouped nav + command
  palette** (#736). A single nav registry feeds four surfaces — a collapsible
  desktop sidebar, a mobile bottom nav (4 primaries + More), a full mobile
  drawer, and a ⌘K/Ctrl-K command palette — organizing all 31 routes into six
  groups (Live Ops, Discovery, Signals & DSP, Decoders & Logs, Database,
  System). This rescues 21 panels that were stranded behind a hidden mobile
  overflow row and six DSP panels (constellation, symbols, eye, mixer, tuning,
  histogram) that were in no tab list at all. The daemon's `hidden_tabs` filter
  and the Config Builder external link are preserved.
- **Notification + feedback system** (#739). A toast queue with kind-based
  auto-dismiss replaces the single manually-dismissed error strip; every
  existing `setError(...)` now surfaces a visible toast. A shared `useDataPoll`
  hook centralizes the poll/cancel pattern, only re-renders when a snapshot
  actually changed (killing poll-induced flicker), and shows a
  "reconnecting · Ns ago" chip when the daemon goes quiet. Mutations gain
  visible "saving…" / success states.
- **Reusable UI primitive layer + light theme + density axis** (#739). A
  `components/ui/` set (Card, Badge, Input, Select, Checkbox, Field, PageHeader,
  EmptyState, Skeleton, Section, Button, Spinner, ToastViewport) lets panels
  stop hand-rolling controls. Design tokens gain a `[data-theme="light"]` theme
  (Settings now offers a dark/mono/light toggle) and a `[data-density]` axis
  (comfortable/compact), both applied pre-render and persisted.
- **DataTable overhaul** (#739). The shared table gains opt-in, backward-
  compatible built-in search, pagination, loading skeletons, an inline
  row-actions cell, a toolbar slot, and a persisted column-visibility menu.
  Talkgroups, Radio IDs, Systems, Active, and History adopt these; Talkgroups
  also gets inline scan/lockout quick-toggles.
- **"Digital & Trunked Radio" learning path** (#737). A new structured path
  under `/learn/` — 6 modules, 31 lessons + glossary — covering digital radio
  and trunking end to end: a brief history, the digital signal chain (vocoders,
  modulation, framing, control channels), each trunking system GopherTrunk
  decodes (P25 Phase 1/2 and DMR in depth; TETRA, NXDN, Motorola, EDACS, LTR,
  MPT-1327, dPMR, D-STAR, YSF more briefly), and hands-on decoding. Registered
  in `_data/learn.yml`, so the chooser, hub, lesson nav, and `llms.txt` pick it
  up automatically.
- **"Software Development" domain in the Reference encyclopedia** (#738). The
  encyclopedia is restructured from a flat category list into a two-level
  Domain → Category → Entry model (the 11 existing RF categories move under an
  "RF & SDR" domain unchanged), and a full Software Development domain is built
  out: 61 new entries across 6 categories — 19 programming languages plus 42
  concepts spanning language internals, concurrency, paradigms & design
  patterns, principles & quality, and testing/tooling/delivery — each
  cross-linked and wired into the learning paths.
- **P25 Secondary Control Channel Broadcast — Explicit (0x29) decode** (#740).
  The explicit SCCB is now field-decoded and its downlink channel folded into
  the network topology (dispatched regardless of MFID like the other standard
  broadcasts), and the standard OSPs that were logging as `OSP(0xNN)`/unhandled
  — including 0x16 `SNDCP_DAT_CH_ANN_EXP` and 0x29 `SCCB_EXP` — are now named.

### Changed
- **Dense panels regrouped onto the primitives** (#739). Hunt is rebuilt on the
  UI primitives (clearing long-standing styling debt where it referenced
  undefined CSS classes), split into a "Parse a control channel" quick-start, a
  collapsed "Blind sweep" advanced section, and result Cards. Scanner's three
  sub-panels move to Cards with state pills; Settings becomes a collapsible
  Section with a plain-language tooltip on each config field.
- **Accessibility & cross-SPA polish** (#739). DetailModal and ConfirmModal now
  trap focus and restore it to the trigger on close; a visually-hidden "Skip to
  content" link jumps past the nav chrome; a `prefers-reduced-motion` rule
  neutralizes transitions (mirrored into the Config Builder and Signal Lab
  SPAs); and the Metrics trend chart gains `role="img"` + an aria-label.

### Fixed
- **P25 opcode 0x39 was mislabelled** (#740). 0x39 is the non-explicit SCCB;
  the explicit variant is 0x29 (per TIA / SDRTrunk / OP25). The two are now
  named correctly.
- **Empty/all-muted recordings no longer spam tiny files** (#740). A vocoder
  call that decodes no real speech (voiced + unvoiced == 0 — all idle-muted)
  now has its WAV/raw removed and publishes no `CallComplete`, instead of
  leaving a silent file that, in per-transmission mode, was the dominant source
  of tiny files. A per-call b₀ range + escalated WARN line lets a genuine
  dead-key be told apart from empty frames reaching the vocoder.
- **Cross-call audio bleed when a voice-tap serial is reused** (#740). Each
  bound call now gets a process-unique `Grant.CallID` (preserved across Retune
  handoffs) threaded to the recorder, which drops frames whose CallID doesn't
  match the open session — closing the window where a reused tap could bleed one
  call's audio into another.

## [v0.4.7] — 2026-06-19

This release sharpens **P25 discovery accuracy** and **identity corroboration**.
Status-broadcast identity (WACN / System ID / RFSS / Site) is now resolved by
majority vote instead of last-write-wins, so a single corrupt-but-CRC-passing
TSBK can no longer poison the system map; the always-standard band-plan /
network / site opcodes are decoded even when a Motorola trunk sends them under
the vendor MFID (#728); registration and affiliation events carry `rfss_id` /
`site_id` / `nac` for a genuine RID→site fix (#698); and a new opt-in
streaming long-dwell control-channel monitor watches a site for minutes
without recording gigabytes of IQ (#722). Encrypted-call handling moves to a
per-system policy and `metadata` mode now releases the voice tuner the moment
the talker alias completes (#711). New **autotune** tracks each dongle's
carrier error and digitally corrects it (#729), the web console gains a
group-duplicate-events toggle, a freeze-while-inspecting stream, and a fixed CC
Activity pause, and a RadioReference fix recognises feed-provider / admin
accounts as premium (#723). On the docs side: a new "Intro to Software Dev"
learning path (#725).

### Added
- **Group duplicate events in the Events & CC Activity panels.** A "Group
  duplicates" toggle (on by default) collapses repeated events with identical
  content — the same grant / registration / affiliation re-sent every few
  seconds — into one row with an ×N count and the latest timestamp, so the
  panels stop spamming. Toggle off for the raw per-event stream.
- **Motorola opcodes 0x05 / 0x09 (MFID 0x90) named and captured.** Cross-checked
  against SDRtrunk / OP25: 0x05 is `MOTOROLA_OSP_TRAFFIC_CHANNEL_ID`, 0x09 is
  `MOTOROLA_OSP_SYSTEM_LOADING` — neither carries neighbour / secondary-CC data,
  and neither reference decoder field-decodes them. So they are named and their
  raw payload is logged at INFO (up to 64 samples each, grep `motorola opcode`)
  while decoding/publishing nothing into the system map. See
  [`docs/specs/p25-motorola-opcodes.md`](docs/specs/p25-motorola-opcodes.md).
- **Autotune — per-dongle carrier-error correction** (opt-in, `sdr.autotune`).
  Ported in concept from trunk-recorder's autotune. Each SDR's crystal error
  shifts the received carrier off-centre; with autotune on, the daemon watches
  the locked P25 Phase 1 receiver's residual carrier offset (control channel
  and voice calls), keeps a running average of the last 20 measurements per
  device serial, and shifts the channel's digital down-converter by that
  average so the demod's AFC starts near lock at the next acquisition. It never
  rewrites the dongle's hardware ppm — it logs a suggested value (with a
  >3.5 PPM "verify your ppm" warning) you can bake into the device block by
  hand. Off by default and zero-cost when disabled; safe to leave on for
  TCXO-equipped units (the correction stays near zero).
- **Site identity on registration & affiliation events** (#698). The
  `unit_registration` and `affiliation` events now carry `rfss_id` / `site_id`
  (alongside `grant`), plus a `nac` field on all three. Registration and
  affiliation are handled by the radio's actual serving site, so they give a
  genuine RID→site location fix that grant-site — announced on every site of a
  wide-area call — cannot. Phase 2 (TDMA) control channels now also discover
  their sites into `GET /api/v1/sites`.
- **Streaming long-dwell control-channel monitor for Hunt** (opt-in). A new
  `monitor_seconds` (web Hunt "Monitor" field / `-monitor-seconds` CLI flag)
  decodes a locked control channel from the live SDR in real time instead of
  buffering the whole dwell, so a P25 site can be watched for minutes without
  recording gigabytes of IQ. It stops early once identity, neighbors, and the
  band plan stop changing (converge-and-stop), capped at the requested time.
- **P25 Unit-to-Unit Answer Request decoding** (opcode 0x05). The private-call
  answer-request handshake is now decoded — in both the standard and Motorola
  (MFID 0x90) forms — and published as a new `unit.request` bus event carrying
  the calling/called radio IDs, surfaced on the web CC-activity panel and the
  message log instead of being logged as an unhandled vendor TSBK.
- **"Intro to Software Dev" learning path** (#725). A third structured path
  under `/learn/` — 7 modules / 40 lessons plus a glossary — covering software
  development from a brief history through languages, principles, design
  patterns, development systems, choosing a language, and building a solo
  developer stack, with examples carrying a subtle RF/SDR slant. Joins the
  existing RF & SDR and Git & GitHub paths in the shared data-driven Jekyll
  system, so the chooser, hub, lesson nav, and `llms.txt` pick it up
  automatically.

### Changed
- **P25 TSBK opcodes now log with their TIA-102.AABC-D designations**
  (`UU_ANS_REQ`, `NET_STS_BCST`, `GRP_V_CH_GRANT`, …) instead of the
  OP25-derived names. The Go identifiers stay descriptive; `Opcode.String()`
  and a new [`docs/specs/p25-tsbk-opcodes.md`](docs/specs/p25-tsbk-opcodes.md)
  carry the canonical mnemonics (mirrors the NXDN package convention).
- **Encrypted-call handling is now per-system** (#711). The `encrypted_calls`
  policy (`mode` + `metadata_follow_ms`) moved from the global
  `trunking.encrypted_calls` key to per-system `trunking.systems[].encrypted_calls`,
  so an operator can run `metadata` on one system and `follow`/`ignore` on
  another. **Breaking:** a global `trunking.encrypted_calls` block from v0.4.6
  no longer takes effect — move it under the relevant `trunking.systems[]`
  entry. Because it is now per-system config, the setting is applied at startup
  (restart-required); the runtime API / TUI / settings-PATCH fields for it have
  been removed.
- **`metadata` mode releases the voice tuner as soon as the talker alias
  completes** (#711, building on #376), instead of always holding for the full
  `metadata_follow_ms`. On P25 Phase 2 the alias arrives during call hangtime as
  a FACCH-S block sequence; once it fully reassembles the metadata goal is met,
  so the tuner is freed immediately — `metadata_follow_ms` becomes an upper
  bound rather than a fixed wall-clock hold.

### Fixed
- **UU_ANS_REQ (opcode 0x05) is no longer mis-decoded under a vendor MFID.**
  A Motorola (MFID 0x90) 0x05 decoded with the standard Target/Source layout
  produced garbage radio IDs (`src=0`, `target=0x3C0000`); it is now left
  unhandled (vendor namespace), while the standard-MFID UU_ANS_REQ still
  publishes a `unit.request` event.
- **CC Activity "pause" now actually freezes the table.** Previously it
  re-sliced the live rows, so the list kept churning and an event was
  impossible to read or click; it now snapshots the rows on pause.
- **Events stream freezes while inspecting an event.** Opening an event for
  inspection no longer lets the live stream churn underneath the selection, so
  the row you clicked stays put until you dismiss it.
- **Systems detail no longer mislabels missing network identity as "Scanner
  offline".** WACN/System ID/RFSS/Site are decoded live from status broadcasts
  whenever the control channel is received, so an empty cell now reads
  "Awaiting status broadcasts" (or "Hunting control channel" during a hunt).
- **Systems detail modal no longer crashes on a null systems list** (#721).
  Clicking a system crashed with "Cannot read properties of null (reading
  'find')" whenever the scanner reported no active control-channel hunt
  statuses (the daemon marshals an empty hunt list as JSON `null`); the optional
  chain now guards the systems list too (`scanner?.systems?.find`).
- **Hunt progress frequency precision.** The identifying-phase progress line
  rounded the tuned frequency to 3 decimals (showing a 6.25 kHz-raster channel
  like 160.5875 MHz as "160.588"); it now prints 4 decimals, matching the rest
  of the UI. Display-only — the SDR was always tuned to the exact frequency.
- **P25 identity accuracy under noise.** Status-broadcast accumulation was
  last-write-wins, so a single corrupt-but-CRC-passing TSBK could set a wrong
  WACN / System ID. Identity (WACN/SysID/RFSS/Site) is now resolved by majority
  vote across observations, so a repeated correct value out-votes a one-shot
  wrong one. Neighbors and band-plan slots surface on the first sighting
  (de-duplicated) to match OP25's latency.
- **P25 Motorola identity/neighbors not decoding.** On some Motorola trunks the
  band-plan and network/site/secondary broadcast opcodes (IDEN, RFSS, Network
  Status, Adjacent Site) arrive under the vendor MFID (0x90); they were routed
  to vendor dispatch and dropped, so WACN / System ID / neighbors stayed empty
  even though the control channel locked. These always-standard opcodes are now
  decoded regardless of MFID (an INFO line flags when one is seen under a vendor
  MFID), matching OP25/boatbod.
- **DMR Tier III Announce Channel-Frequency** (C_BCAST anncd_type 5) is now
  recognised and its raw payload surfaced once at INFO, so its (site-specific)
  layout can be validated off-air; neighbor/voice frequencies continue to
  resolve through the configured band-plan resolver / LCN learner.
- **RadioReference feed-provider / admin accounts now recognised as premium**
  (#723). `getUserData` returns the sentinel strings `"Never - Feed Provider"` /
  `"Never - Admin"` as the subscription expiry for accounts that hold premium
  for as long as their feed is active; the parser only handled dates / UNIX
  timestamps, so these fell through to "no active premium subscription". A
  `"Never…"` expiry is now treated as active.

## [v0.4.6] — 2026-06-18

This release focuses on **P25 site and identity decoding**. Encrypted calls
are now configurable — a new `trunking.encrypted_calls.mode` stops a few long
encrypted calls from exhausting the voice-tuner pool and starving clear
traffic (#711). Every `grant` event carries the decoded RFSS/site, exposed
alongside a new `GET /api/v1/sites` endpoint (#698), the web Systems panel's
WACN / System ID / RFSS / Site fields finally populate from the live site
tracker instead of sitting on "Awaiting status broadcasts" (#673), and a
Phase 1 status-broadcast parsing bug that had every WACN / System ID / RFSS /
Site / neighbor reading one byte early is fixed (#716). Motorola **talker
aliases** now decode off the Phase 1 TDULC terminator and Phase 2 FACCH-S, not
just LDU1 (#376), and the Hunt discovery view surfaces the voice/traffic
frequencies behind each grant. On the docs side: two new deep-dive blog series
("Build in the Open" and "RF Front End") and a full Git & GitHub learning path.

### Added
- **Configurable handling of encrypted calls** (#711). A new
  `trunking.encrypted_calls.mode` selects how the engine spends scarce
  voice SDRs on encrypted calls: `follow` (default, unchanged — hold the
  tuner for the whole call), `metadata` (follow briefly to capture
  traffic-channel metadata — talker alias, source RID, encryption sync —
  then release the tuner after `metadata_follow_ms`, default 1500 ms), or
  `ignore` (never tie up a voice SDR on an encrypted call). Encryption is
  acted on both at grant time and when discovered mid-call. A call whose
  KeyID matches a configured `trunking.systems[].encryption_keys` entry is
  exempt and always followed. The mode is runtime-mutable via
  `PATCH /api/v1/settings` (`trunking_encrypted_mode` /
  `trunking_encrypted_metadata_follow_ms`), the TUI Settings panel, and
  SIGHUP reload — no daemon restart required. This stops a few long
  encrypted calls from exhausting the tuner pool and dropping clear
  traffic with `no voice device available for grant`.
- **Voice-channel frequencies in the Hunt discovery view.** The discovery
  model now records the band-plan-resolved voice/traffic frequency of every
  grant, surfaced both per-talkgroup (a Frequencies column) and per-site (a
  Voice channels column) in the Hunt panel, and in the `system` JSON as
  `talkgroups[].frequencies` and `sites[].voice_channels`.
- **P25 site identity in grant events and a `/api/v1/sites` endpoint**
  (#698). Every `grant` event now carries `rfss_id` / `site_id`,
  decoded from the camped site's RFSS Status Broadcast, so downstream
  tooling (Prometheus exporters, dashboards) can label calls by site
  instead of an opaque `channel_id`. A new `GET /api/v1/sites`
  endpoint lists the sites GT has discovered from the control channel
  — each with the control-channel frequency it was heard on — merged
  with optional human-readable names configured per system under
  `trunking.systems[].sites` (`rfss` / `site` / `name`).
- **P25 Motorola talker aliases on TDULC and FACCH-S** (#376). Real
  Motorola talker aliases ride two carriers the decoder previously skipped
  past — the Phase 1 TDULC terminator and the Phase 2 FACCH-S — not just
  LDU1 link control, so aliases never surfaced on many systems. All three
  carriers now share one decode primitive (a new `internal/radio/p25/motorola`
  package handling the cipher + WACN|System|RID|alias|CRC-16 framing), and
  completed aliases publish the existing `KindTalkerAlias` event, bound onto
  the RID and surfaced at `/api/v1/rids`.
- **P25 System Information panel populates from the live site tracker**
  (#673). The web Systems detail panel showed WACN / System ID / RFSS / Site
  stuck on "Awaiting status broadcasts" because `GET /api/v1/systems` built
  its DTOs solely from static config. The endpoints now overlay the always-on
  site tracker's decoded over-the-air identity (WACN/System ID system-wide,
  RFSS/Site from the most recently heard site), falling back to config values
  when nothing has been decoded yet.
- **"Build in the Open" blog series.** A 14-part tutorial series taking a
  project from idea to public release with GitHub and Claude Code, using
  GopherTrunk as the worked example, drip-released one post per weekday.
- **"RF Front End" blog series.** A 14-part deep dive into GopherTrunk's
  pure-Go RF source layer (RTL-SDR, Airspy, HackRF): the Device contract, the
  driver registry, the no-libusb USB transport across Linux/macOS/Windows,
  per-radio register bring-up, and IQ conversion.
- **Git & GitHub learning path.** The single "Learn RF & SDR" curriculum
  becomes a multi-path "Learn" section, adding a complete 29-lesson Git &
  GitHub path alongside the existing RF & SDR one. Old RF lesson URLs keep
  working via redirects.

### Fixed
- **P25 discovery now decodes WACN / System ID / RFSS / Site / neighbors
  correctly** (#716). The Phase 1 Network-, RFSS-, and Adjacent-Site Status
  Broadcast TSBK parsers were dropping the leading LRA byte, so every
  field read one byte early — WACN and System ID came out wrong, RFSS/Site
  read as 0, and advertised neighbors showed garbled IDs with no resolvable
  frequency. The parsers now follow the TIA-102.AABF layout (matching the
  repo's independent Phase 2 decoders), which also corrects the `rfss_id` /
  `site_id` labels on `grant` events and `KindSiteUpdate`.

## [v0.4.5] — 2026-06-17

This release pairs two operator-facing fixes with a large docs-site
expansion. The Hunt panel's control-channel parser, previously locked to
P25, now covers **every trunked protocol with a standalone control
channel** — P25, DMR Tier III, NXDN, dPMR, EDACS, Motorola, MPT 1327,
TETRA, and YSF — via a protocol selector, and its listen window becomes a
free-form seconds field instead of a fixed dropdown (#707). On the decode
side, a fast scanner retune could race the USB stream teardown and fail the
next capture with `stream already active` / `conv: StreamIQ failed`; the
re-open now waits on the in-flight teardown across all drivers (#686). And
call history finally keeps the **mid-call backfilled radio ID and
encryption** on P25 Phase 2 grants, which start with a placeholder RID and
only surface identity on the traffic channel (#696). Alongside the code,
the docs site gains the **GopherTrunk Reference** encyclopedia (≈180
cross-linked entries with hand-authored SVG diagrams) and a 14-part **SDR
Internals** deep-dive blog series.

### Added

- **GopherTrunk Reference encyclopedia (#700, #701).** A new data-driven
  `/reference/` encyclopedia (≈180 entries) spanning RF fundamentals,
  modulation, voice coding, SDR & DSP, algorithms, antennas & propagation,
  hardware, trunked radio, protocols, people, and organizations. Entries
  follow a uniform profile, most carry a hand-authored theme-aware inline
  SVG structure/concept diagram, and the set is wired into the glossary and
  `llms.txt` so it is discoverable to both readers and AI search.
- **"SDR Internals" blog series (#705).** A 14-part deep-dive series — from
  "what is software-defined radio" through the driver registry, the
  streaming pool & concurrency, DSP foundations, tuning/channelization,
  demodulation, symbol timing, equalization/FFT, framing/FEC, and the
  protocol-decoder state machines — with a series landing page and nav
  entry.
- **Download / support / community CTAs across the docs site (#697,
  #702).** Non-home pages and the reference layouts now carry consistent
  call-to-action links, with tightened per-page meta descriptions.

### Changed

- **Hunt control-channel parser now covers all trunked protocols (#707).**
  The "Parse a control channel" Hunt panel was hardcoded to `p25` over an
  already protocol-agnostic API; it now exposes a protocol selector for
  every trunked protocol with a dedicated standalone control channel (P25,
  DMR Tier III, NXDN, dPMR, EDACS, Motorola, MPT 1327, TETRA, YSF) and
  forwards the choice to the hunt start. The fixed 5/10/15/20 s "Listen
  for" dropdown becomes a free-form numeric seconds input (min 1, default
  15) with a hint about the ~19 MB/s IQ cost. No backend change.

### Fixed

- **Scanner retune no longer races the IQ stream teardown (#686).** In
  scanner mode a fast retune cancels the IQ stream's context and
  immediately re-opens it, but the USB drivers tear a stream down in a
  detached goroutine that clears `streaming` only after `StopBulkIn` and
  the receiver-off control transfer complete — so the next `StreamIQ` often
  saw `streaming == true` and failed with "stream already active" (logged
  repeatedly as "conv: StreamIQ failed"). The fail-fast guard is replaced
  with a context-bounded wait on a per-stream `streamDone` channel, applied
  identically to rtlsdr, airspy, hackrf, and airspyhf, with a per-driver
  regression test that cancels and re-opens without draining the first
  stream.
- **Call history keeps the mid-call RID + encryption on call end (#696).**
  `recordEnd` previously wrote only `ended_at` / `duration` / `reason`,
  discarding the call's final identity. On P25 Phase 2 compressed grants the
  source RID starts at 0 and is backfilled mid-call on the traffic channel,
  and `ALGID`/`KID` likewise surface mid-call (Phase 1 LDU2, Phase 2
  EncryptionSync) — so `call_log` rows kept the grant-time placeholders
  (`source_id=0`, `algorithm_id=0`) and RIDs never appeared in history on
  exactly those Phase 2 systems. The end UPDATE now also persists
  `source_id` / `encrypted` / `algorithm_id` / `key_id` from the end grant
  with never-downgrade semantics (`COALESCE(NULLIF(?, 0), col)`, and an
  encryption flag that only upgrades). (`recordings.skip_encrypted` is
  unrelated — it only gates WAV/raw file writing.)

## [v0.4.4] — 2026-06-16

This release is the **RF & SDR learning hub** — a structured, vendor-neutral
learning path at [`/learn/`](https://gophertrunk.org/learn/) that walks a reader
from complete SDR newbie to confident GopherTrunk operator across six modules
(30 lessons plus a glossary). Every lesson carries a TL;DR, answer-first
question-style sections, reference tables, a hand-authored theme-aware inline SVG
where a diagram helps, a self-check quiz, an FAQ, prerequisite chips, and "use
this in GopherTrunk" links — paired with a dependency-free **site-wide search**
over every page, lesson, and post (#693). On the operator side, the Hunt web
panel gains a **"Parse a P25 control channel"** section that decodes a single CC
frequency and renders the discovered system in radio-programming format — WACN /
System ID / NAC, the voice-channel band plan, and talkgroups (dec/hex, encrypted
flag, activity count) (#694). P25 Phase 1 now **decodes Motorola patch-group
(super-group) voice channel grant / grant-update** TSBKs that previously logged
as unhandled, so those super-group calls surface their radio ID and encryption
and route through the normal band-plan / Phase 2 TDMA path (#376). And a live
TETRA-zone survey that **tore down the WebSocket stream on a non-finite float**
(a `+Inf` SNR / confidence reaching the JSON encoder, which cannot represent it)
is fixed end-to-end: clamped at the hunt classify chokepoint, scrubbed at the
JSON wire boundary for every event kind, and bounded to a finite SNR ceiling at
the P25 estimator source (#648).

### Added

- **RF & SDR learning hub at [`/learn/`](https://gophertrunk.org/learn/)
  (#693).** A data-driven curriculum (`_data/learn.yml`) powers a hub landing
  page, a glossary, and 30 lessons across six modules — RF fundamentals (bands,
  antennas, propagation), signal anatomy & modulation, the SDR receiver chain
  (IQ data, sample rate & Nyquist, gain & AGC, hardware), DSP (FFT/waterfall,
  filtering & decimation, demodulation, clock recovery), digital voice (analog
  vs digital, vocoders, the protocol landscape, encryption, other signals), and
  operating (finding systems, tuning with scopes, calibration & troubleshooting,
  legal & ethical). Each lesson has a TL;DR key-takeaways block, answer-first
  sections, reference tables, a hand-authored theme-aware inline SVG diagram, a
  knowledge-check quiz, an FAQ (mirrored as `FAQPage` schema), prerequisite
  chips, and "use this in GopherTrunk" links; progressive-enhancement JS adds a
  `localStorage` progress tracker, frequency↔wavelength and dB/dBm calculators,
  and the quizzes (pages stay fully usable with JS off). Per-lesson JSON-LD
  (`TechArticle` / `BreadcrumbList` / `FAQPage`) and a `Course` / `ItemList` on
  the hub make it SEO- and AI-search-friendly.
- **Site-wide client-side search (#693).** A dependency-free `/search/` over the
  whole docs site (top-level pages, the 30 learn lessons, and blog posts),
  suitable for static GitHub Pages with no external service or API keys: a
  Jekyll-built `search.json` index, a compact nav search box (full-width in the
  mobile overlay), live as-you-type ranked results with match highlighting, and
  `?q=` deep-links. Progressive — the form submits `?q=` to `/search/` with JS
  off.
- **P25 control-channel parser in the Hunt web panel (#694).** A "Parse a P25
  control channel" section in the Hunt tab: enter a single CC frequency (MHz),
  pick a bounded listen duration (5–20 s), and the existing hunt decode path
  decodes it. The discovered system — already served on `GET /api/v1/hunt` — now
  renders in a human-readable radio-programming format: system identity
  (protocol, WACN, System ID, NAC in uppercase hex), the per-channel band plan
  (base / spacing / bandwidth / TX offset) needed to program Motorola P25
  radios, and talkgroups (dec/hex, encrypted flag, activity count). No backend
  changes.
- **P25 Phase 1 decodes Motorola patch-group channel grant / update (#376).**
  Field captures from a Motorola system (MMR, sites CBD/Mt Anakie) emit
  manufacturer-specific (MFID `0x90`) TSBKs at opcodes `0x02` and `0x03` that
  GopherTrunk logged as unhandled — the raw-payload diagnostic confirmed they
  are patch-group (super-group) **voice channel grant** and **grant-update**
  messages, not talker aliases. They now decode through the same band-plan /
  Phase 2 TDMA routing as the standard grant/update opcodes. The `0x02` form
  carries the source RID and the service-options encryption bit, so the
  patch-group calls that previously arrived `src=0` / `enc=false` now surface
  their radio ID and encryption, and GopherTrunk follows the super-group voice
  calls it was dropping. (The unidentified `0x90` opcode `0x16` is left in the
  unhandled-TSBK census pending ground truth.)

### Changed

- **P25 Phase 1 unhandled-TSBK diagnostic now dumps the raw payload (#376).**
  The first round of CBD/Mt Anakie field diagnostics confirmed the alias is
  *not* arriving as our control-channel working-model fragment (vendor opcode
  `0x15`, plain ASCII): zero `cc talker alias`/`fragment` lines fired on either
  system, even the cleanly-decoding one. The census instead named candidate
  opcodes (Motorola `0x90` opcode `0x16`; standard `0x15`/`0x16`/`0x30`) but we
  couldn't tell which carries the alias from the opcode number alone. The
  `p25: unhandled tsbk` census line now also prints the **numeric** opcode
  (`Opcode.String()` mislabels vendor opcodes with standard names), and a new
  `p25: unhandled tsbk payload` line logs the raw 8-byte payload hex, capped at
  8 samples per distinct `(MFID, opcode)` so a multi-block alias sequence can be
  captured and reversed against known RIDs / alias strings without flooding a
  busy control channel. The prior diagnostic round shipped only on an unmerged
  branch, so a field replay built against `main` saw no payload lines; this
  lands it on `main`.

### Fixed

- **Live survey / WebSocket stream survives non-finite floats (#648).** A live
  TETRA-zone survey could not finish: a marginal carrier produced a non-finite
  float (a `+Inf` SNR / siglab confidence, or `-Inf` analog power from a
  divide-by-zero / log-of-zero), `json.Marshal` rejected it
  (`unsupported value: +Inf`), and the WebSocket handler tore the connection
  down on the write error so the scan never completed. Fixed at three layers:
  `internal/hunt` clamps every non-finite float on `DetectedSignal` (top-level
  plus nested Features / Trunking / Analog measurements) to `0` at the
  `classifyAndRoute` chokepoint every real signal flows through (reaching the
  stored survey, the event bus, and the NDJSON sink); a centralized,
  reflection-based `scrubNonFinite` returns a JSON-safe copy at the two
  serialization chokepoints (`eventToDTO`, covering both WS and SSE for every
  event kind, and the siglab identify + wideband REST responses), copying as it
  descends so the canonical store and NDJSON sink keep their original values;
  and the WS handler now marshals-first and skips-on-error (mirroring SSE)
  instead of killing the client's stream on one bad frame. Backstopping the
  source, the four P25 SNR estimators now return a finite `99.0 dB` ceiling
  instead of `+Inf` for a noise-free input, with a digital-vs-analog SNR
  ground-truth harness added as the regression guard.

## [v0.4.3] — 2026-06-15

This release is **Signal Lab wide-band tooling**, paired with a TETRA
real-air fix and two decode-validation milestones. Offline auto-tune used to
chase only the single loudest carrier, so a control channel that was both
**off-centre and not dominant** in a wide capture was missed; siglab and Hunt
now rank every carrier in the band and prefer the one that actually *locks*,
fixing the live P25 captures that previously mis-latched (#678). Building on
that, a new **wide-band multi-carrier survey** takes one IQ grab, finds every
carrier, decodes each, and recognises a DMR Tier III trunked system in a
single shot — exposed as a siglab library call, an offline `hunt -wideband`
path, a `POST /api/v1/siglab/wideband` endpoint, and a matplotlib-style
*Wideband* panel in the web console (#677, #679). A new **`gophertrunk
spectrum`** subcommand prints the band RMS power, Welch-averaged spectrum, and
detected carriers as text / JSON / CSV — the Python-free analog of
`numpy.fft` + `matplotlib` (#680). Signal Lab's Results-view PSD and
spectrogram now compute **server-side in Go**, letting the heavy
**TensorFlow.js** browser dependency be dropped entirely (#680). On the decode
side, TETRA control channels now **recover the BSCH colour code under any
π/4-DQPSK rotation** so real-air downlinks (which sit at a non-zero rotation)
actually learn their colour code (#681, #648), with a new differential-phase
*rotation tracker* viz to make the rotation visible (#682). Finally, live
captures **confirm DMR BPTC/RS Full-LC and P25 Phase 1 C4FM control-channel
decode on air**, closing two long-standing real-air validation gaps (#675,
#676, #527).

### Added

- **`gophertrunk spectrum` subcommand.** A Python-free, no-server analog of
  `numpy.fft` + `matplotlib`: given a recorded capture it prints the band RMS
  power, the Welch-averaged spectrum, and the detected carriers as text, JSON,
  or CSV — absolute frequencies with `-freq`, otherwise offsets from DC. On the
  delivered P25 captures it lists the 449.875 MHz control channel at SNR
  ≈47 dB. (#680)
- **Signal Lab wide-band multi-carrier survey.** `siglab.SurveyWideband` /
  `SurveyWidebandIQ` take a wide-band IQ buffer, find every carrier (Welch
  spectrum → peak detection → power-weighted centring of wide C4FM humps →
  grid-snap), down-convert and identify each, then cluster the results into
  control-vs-voice system rollups — recognising a DMR Tier III trunked system
  in one shot rather than auto-tuning to a single dominant carrier. Reused by a
  new offline `hunt -wideband -in <capture>` path that folds every DMR carrier
  into one discovered system. (#677)
- **Wide-band survey over REST + web.** `POST /api/v1/siglab/wideband` surveys
  a staged capture and returns the averaged band spectrum, per-carrier results,
  and system rollups (spectrum collection gated so the offline path stays
  lean). A new *Wideband* panel in `web/siglab` renders the averaged spectrum
  with each detected carrier marked by control/voice role alongside the
  trunked-system rollup table. (#679)
- **Hunt / siglab auto-identify of off-centre, non-dominant control channels.**
  Offline auto-tune now detects and ranks multiple carrier candidates
  (`dsp.EstimateCarrierCandidatesHz`) and, under `-auto-tune`, tries each —
  preferring a carrier whose decoder actually *locks* over a louder one that
  merely looks plausible — so a control channel under a louder neighbour is
  found automatically (13/13 live P25 segments now lock, was 11/13). Hunt gains
  a `-detect-carriers` flag that FFT-averages a recorded buffer and sweeps every
  detected carrier through the classify/decode body, inventorying a whole band
  from one capture with no SDR. (#678)
- **π/4-DQPSK rotation tracker viz.** Signal Lab's Results view gains a
  `RotationTracker` plot of per-symbol differential phase against the ideal
  ±π/4 / ±3π/4 rails (populated on the CQPSK path), making constellation
  rotation directly visible. Backed by new native-Go DSP helper packages
  (`internal/dsp/stats`, `internal/dsp/phase`) consolidated from previously
  inlined numpy/scipy-style operations. (#682)

### Changed

- **Signal Lab computes the Results-view PSD and spectrogram server-side; drops
  TensorFlow.js.** New `GET /api/v1/siglab/jobs/{id}/psd` and `/spectrogram`
  endpoints compute the spectra in Go from the job's captured IQ
  (`spectrum.AverageDB` / `Spectrogram`); the PSD, Spectrogram, and Compare
  overlay views now fetch the server-computed spectrum by job id instead of
  computing it in-browser. The `@tensorflow/tfjs` dependency — used only for
  that in-browser compute — is removed from `web/siglab`, shrinking the bundle.
  Plotly, Chart.js, and D3 are unaffected. (#680)
- **Wide-band survey DSP primitives promoted into shared, tested functions.**
  The Welch-averaged spectrum (`spectrum.AverageDB`), boxcar smoothing, robust
  percentile noise floor, power-weighted carrier centroid, RMS / dB helpers,
  and an STFT spectrogram now live in `internal/dsp/spectrum` and
  `internal/carriers` instead of being inlined and duplicated across siglab and
  hunt. Behaviour-preserving refactor guarded by the existing survey tests.
  (#679, #680, #682)

### Fixed

- **TETRA BSCH colour-code recovery was rotation-blind** (#648). π/4-DQPSK
  carries data in the differential phase, so a residual carrier offset
  cyclically rotates the whole demodulated stream by an unknown 0–3; the
  synchronisation-training-sequence correlator that gates BSCH colour-code
  recovery matched only the rotation-0 orientation, so real-air downlinks
  (which sat at rotation 1) never learned a colour code and the reference
  carrier never locked — while the synthesised fixtures, all at rotation 0,
  hid the bug. `RecoverColourCode` and the live STS detector now correlate the
  sync training sequence under all four rotations. (#681)

### Validated

- **DMR BPTC/RS Full-LC decode confirmed on real air** (#527 follow-up). Live
  441 MHz / 2 MS/s DMR Tier III captures replayed through the production
  receiver decode the `BPTC(196,96) → RS(12,9) → Full LC` chain cleanly
  (Terminator-with-LC recovers a stable RS-validated FLC; control-channel CSBKs
  pass BPTC + CRC and the Tier III control channel locks), refuting the
  "real-air BPTC/RS is broken" hypothesis. Captured as no-build-tag regression
  tests with committed channelised fixtures. (#675)
- **P25 Phase 1 C4FM control-channel demod validated on a live UHF capture**
  (#676). Thirteen live 450.500 MHz / 2 MSPS captures of a real UHF P25 system
  all decode to NAC `0x2C1`, with C4FM consistently out-decoding CQPSK; the
  cleanest segment reads EVM 12.7 %, SNR ≈14.5 dB, NID trusted 31 / failed 0,
  TSBK 36 with zero CRC/trellis failures. Recorded as a demod-quality gate
  (`samples/p25/p25-450875-cc.metadata.json`) with floors below the measured
  values. (#676)

## [v0.4.2] — 2026-06-14

This release is mostly **hunt / survey maturation**, with TETRA blind identify
and MPT 1327 lock hardening alongside. The live discovery flow grows up: a real
**RadioReference cross-reference** now pairs discovered control / voice
frequencies against an existing RR system to flag PPM / tuning offsets and
not-in-RR frequencies, and lists talkgroups heard on air but absent from RR —
available both from the CLI and the web *Hunt* panel (#660, #661). Surveys gain
**crash-safe NDJSON persistence and resume** in the daemon (mirroring the CLI
flags), an optional **post-run auto-gain BER sweep** that recommends the
front-end gain minimising decode errors on each locked control channel, and
**neighbour-frequency resolution for DMR Tier III / EDACS / Motorola** rather
than P25 only (#660, #661). The sweep now **snaps candidates to the channel
raster** (6.25 / 12.5 / 25 kHz) and normalises the reported occupied bandwidth,
so a real carrier a few hundred Hz off a bin centre is tuned dead-on and reads
its true channel width instead of a skewed "11.6 kHz" (#669, #648). TETRA
control channels now clear the blind-identify gate by **recovering the cell
colour code from the BSCH** so their SCH/HD FEC actually scores (#662, #648),
with an opt-in **Viterbi correction-depth histogram** behind
`metrics.detailed_fec` (#667). MPT 1327 stops false-locking on stray
cross-protocol parses — a lock now needs a minimum number of confirmation
codewords sharing a **consistent system prefix** (#669, #670, #648). On the
voice side, digital chains are now clocked from the **DDC's actual resampled
rate** instead of the nominal 48 kHz, killing the periodic symbol-clock slips
and audible clicks on wideband P25 / DMR voice (#668, #550). SoapyRemote
endpoints gain per-endpoint **`stream_mtu` and `stream_window`** knobs (#664,
#665), and P25 Phase 1 control-channel talker-alias decode is now observable in
the daemon log (#376).

### Added

- **Hunt: RadioReference cross-reference (offsets + new talkgroups).** The RR
  step is upgraded from duplicate-detection to a real cross-reference: when a
  discovered system matches an existing RR system with high confidence,
  GopherTrunk fetches its full detail and diffs it — control / secondary
  frequencies are paired greedily by nearest RR frequency (within 5 kHz is
  flagged as a tuning / PPM offset, farther or unmatched is "not in RR"), and
  talkgroups observed on air but absent from RR are listed. The diff is rendered
  in the submission package and, via a new
  `GET /api/v1/hunt[/{id}]/radioreference` endpoint, in a *RadioReference*
  section of the web *Hunt* panel (county / SID inputs + a cross-reference
  button). (#660, #661)
- **Hunt: optional post-run auto-gain BER sweep.** A new `-auto-gain` flag (and
  an *Auto-gain* toggle + recommendations table in the *Hunt* panel) sweeps a
  set of front-end gains on each locked control channel after a run, decodes a
  short dwell at each, and recommends the gain that minimises the decode error
  rate (preferring one that locks, then lower gain to reduce front-end strain).
  Recommendations are reported and written to `gain-recommendation.json`;
  nothing is applied automatically. The web path is guarded by SDR exclusivity —
  gain control is wired only when the hunt holds a dedicated SDR, not the shared
  control SDR. (#660, #661)
- **Hunt: daemon survey persistence (NDJSON) + resume.** A survey run streams its
  classified carriers to a crash-safe NDJSON file when `persist_survey` is set,
  and on `resume` preloads the already-recorded frequencies so an interrupted
  web survey continues where it left off — matching toggles in the *Hunt* panel.
  Mirrors the CLI's `-survey-ndjson` / `-resume`, which remain for standalone
  runs. (#661)
- **Hunt: neighbour-frequency resolution for DMR Tier III / EDACS / Motorola.**
  Neighbour resolution was P25-only; DMR Tier III, EDACS and Motorola advertise
  adjacent sites by LCN and each already has a band-plan resolver, but their
  topology snapshots never applied it. They now resolve a neighbour's frequency
  via the configured band plan (an unresolved neighbour stays informational, no
  decode error), and a missing frequency is backfilled once a later observation
  resolves it. (#660)
- **SoapyRemote `stream_mtu` and `stream_window` config.** Both are SoapyRemote
  stream arguments (`remote:mtu` / `remote:window`) read client-side and
  forwarded to the server's `setupStream`, so neither could be set via the
  existing `soapy_remote.args` device kwargs. New per-endpoint knobs send them in
  `SETUP_STREAM` and size the client's in-flight flow-control credit from the
  same value so both ends agree — wired through the config (with range and
  `stream_window >= stream_mtu` validation), the daemon, the config builder, the
  web form, and the example config. (#664, #665)
- **TETRA Viterbi correction-depth histogram** (opt-in via
  `metrics.detailed_fec`). The control channel scores each recovered BSCH /
  SCH-HD burst's FEC correction depth decoder-independently (Hamming weight
  between received and re-encoded bits), surfaced through an optional observer
  hook the daemon wires to metrics only when the gate is set — so the default
  deployment does no per-burst work and carries no extra metric family. (#667,
  #648)

### Changed

- **P25 Phase 1 unhandled-TSBK diagnostic now dumps the raw payload (#376).**
  The first round of CBD/Mt Anakie field diagnostics confirmed the alias is
  *not* arriving as our control-channel working-model fragment (vendor opcode
  `0x15`, plain ASCII): zero `cc talker alias`/`fragment` lines fired on either
  system, even the cleanly-decoding one. The census instead named candidate
  opcodes (Motorola `0x90` opcode `0x16`; standard `0x15`/`0x16`/`0x30`) but we
  couldn't tell which carries the alias from the opcode number alone. The
  `p25: unhandled tsbk` census line now also prints the **numeric** opcode
  (`Opcode.String()` mislabels vendor opcodes with standard names), and a new
  `p25: unhandled tsbk payload` line logs the raw 8-byte payload hex, capped at
  8 samples per distinct `(MFID, opcode)` so a multi-block alias sequence can be
  captured and reversed against known RIDs / alias strings without flooding a
  busy control channel.
- **P25 Phase 1 control-channel talker-alias decode is now observable in the
  daemon log (#376).** A new field-tested system (CBD) locks and populates RIDs
  but shows blank talker aliases, with heavy TSBK CRC loss on the control
  channel. The CC alias path was fully wired but logged only at `Debug`, so a
  field tester running at the normal level saw nothing from it and couldn't tell
  whether aliases were arriving, completing, or riding an opcode we don't decode.
  Three diagnostics now surface at `Info`, mirroring the per-`(opcode,MFID)`
  census the Phase 2 voice composer already emits:
  - `p25: cc talker alias` once a radio's display name fully reassembles
    (promoted from `Debug`).
  - `p25: cc talker alias fragment` on the first vendor-TSBK alias fragment seen
    per source — so "fragments arrive but never complete" (CRC loss truncating
    the set before the 10 s reassembly window) is distinguishable from "no
    fragments at all".
  - `p25: unhandled tsbk` once per distinct `(MFID,opcode)` we don't dispatch
    (both vendor and standard namespaces) — a census that names any
    alias-bearing transport a given site uses that we don't yet decode. The bulk
    per-frame detail stays at `Debug`.
- **P25 Phase 1 voice-channel talker-alias events now carry the system name
  (#376).** The Phase 1 voice composer published `KindTalkerAlias` without the
  `System` field (unlike the Phase 2 composer and both CC paths), leaving the
  `/rids` System column and the `TALKER-ALIAS` message-log line systemless. The
  alias itself was unaffected.
- **Hunt: snap swept candidates to the channel grid and normalise occupied
  bandwidth** (#648). The sweep reports carriers at FFT-bin centres (~586 Hz
  bins at 2.4 MS/s), so a real carrier such as a P25 trunk at 440.125 MHz was
  reported a few hundred Hz off and 4800-baud decoders failed to lock off-centre.
  The candidate list now auto-detects the channel step (6.25 / 12.5 / 25 kHz)
  from the discovered frequencies and snaps each candidate to the raster within
  one FFT bin (without moving genuinely off-grid carriers; jittered detections of
  one channel merge, strongest SNR winning), and the reported occupied bandwidth
  is normalised to the nearest standard channel width so a 12.5 kHz channel reads
  as 12.5 kHz rather than a skewed "11.6 kHz". (#669)

### Fixed

- **P25 / DMR wideband voice glitches from an off-nominal DDC rate** (#550). Voice
  grants tapped off a wideband SDR run through a per-call DDC that rationally
  resamples toward 48 kHz, but at certain input rates the reduced L/M ratio trips
  the resampler's caps and lands a fraction of a percent off (e.g. ~48828 Hz from
  a 6.25 MS/s-derived bin). The control-channel path already clocked its symbol
  loops from `DDCBank.OutputRateHz`, but the voice path hardcoded the nominal
  48 kHz, so the symbol clock drifted off the true phase, periodically slipped,
  and the vocoder concealed each slip with an audible click. The virtual tuner now
  surfaces the DDC's actual fractional rate through the composer to every digital
  voice chain (P25 Phase 1 / Phase 2 / DMR), as a `float64` so the fractional part
  reaches the receiver's symbol clock intact. Physical SDRs (exact integer rate)
  are unchanged. (#668)
- **MPT 1327 false locks** (#648). The lock gate counted recognised Address
  codewords but ignored their identity, so a burst of inconsistent cross-protocol
  false parses — a different system prefix each time — could still reach the
  confirmation threshold and declare a false control-channel lock (and, being
  permissive lock-on-first 1200-baud FFSK, win the identify over P25 / DMR that
  failed off-centre). A lock now requires a minimum number of confirmation
  codewords (the production decoder sets two) that share a **consistent 7-bit
  prefix**: a matching prefix corroborates the run in progress, a new or changed
  prefix restarts the count. A genuine control channel repeats its prefix on every
  Aloha / AhoyChan and still confirms within a couple of codewords, while random
  parses never accumulate. (#669, #670)
- **TETRA control channels skipped during blind identify** (#648). A recognised
  TETRA control channel never cleared the 0.40 identify confidence gate ("best:
  tetra @ 0.16") because its 30 % FEC score depends on descrambling SCH/HD with
  the cell colour code, which is 0 under blind identify — wrong for any real cell,
  so every SCH/HD CRC failed and TETRA forfeited the whole FEC weight. The BSCH is
  always scrambled with colour code 0 and carries the cell's colour code, so blind
  identify now recovers it from the BSCH and descrambles SCH/HD with the recovered
  code, letting a real TETRA control channel earn its FEC score and clear the
  gate. The stale "descrambler will not lock" colour-code warning (the decoder
  auto-acquires it from the BSCH) is demoted to `Debug`. (#662)

## [v0.4.1] — 2026-06-13

This release is mostly **DMR voice quality, wideband / USRP capture, and the
live signal survey**, with the latest Tier III work finally surfaced in the web
console. On the voice side, the AMBE+2 decoder (DMR, P25 Phase 2, NXDN, dPMR,
TETRA) adopts the same post-synthesis voiced-phase dispersion / DC-block /
adaptive-smoothing chain IMBE already had, killing the metallic "tin can" buzz
(#644), and the Tier III 2-slot router degrades gracefully so a real call no
longer records an empty file when its embedded Link Control never decodes
(#644). USRP / SoapySDR sources now track the rate the device *actually*
delivers and expose a `master_clock_rate` knob (#550), and the polyphase
channelizer decodes cleanly at USRP-friendly rates like 6.25 / 5.0 MS/s where a
crude resampler fallback used to leave the control channel deaf (#550). The live
survey stops mislabeling tightly-packed DMR / TETRA carriers as analog AM /
wide-FM by isolating each candidate before classification and adding an opt-in
`-survey-deep` arbiter (#648). Live streaming closes the remaining quality gap
to recorded audio — band-limited resampling, deeper buffering, and an optional
real-time loudness AGC (#653) — the Plots panels rest on the control channel
instead of the DC-spike-buried SDR centre (#557), an out-of-the-box RTL-SDR now
defaults to tuner AGC so no-gain configs aren't ~17 dB deaf (#264), and the
config builder accepts decimal frequency / tone entry. Finally, the DMR Tier III
autoconfig learner and the live-hunt details are now visible in the web console
(#638).

### Added

- **Hunt features surfaced in the web console.** Recent hunt-family work that
  previously only reached the logs / raw event stream is now visible in the web
  UI. The *CC Activity* tab renders the DMR Tier III autoconfig learner's live
  `dmr.grant.observed` (LCN, timeslot, talkgroup, source) and
  `dmr.bandplan.learned` (base frequency, channel spacing, confidence) events —
  given clean typed DTOs instead of raw passthrough — plus the control-channel
  hunt lifecycle (`cchunt.progress` / `cchunt.failed`). The *Systems* tab shows
  the active DMR LCN→frequency band plan per system (`GET /api/v1/systems` →
  `dmr_band_plan`), whether operator-configured or learned over the air, with a
  "learned live" indicator. The *Hunt* tab now lists each candidate's capture
  report (control frequency, protocol, lock / skip reason) and the discovered
  sites with their control channels. (#638)
- **USRP/SoapySDR actual sample-rate tracking.** The `soapy_remote` driver now
  implements the `ActualSampleRate()` extension (via the `getSampleRate` RPC), so
  when a USRP coerces a requested rate to the nearest integer decimation of its
  master clock, GopherTrunk builds every per-channel down-converter and symbol
  clock from the *delivered* rate instead of the requested one — the same #402
  correction RTL-SDR already had. A new `sdr.soapy_remote[].master_clock_rate`
  option sets the USRP master clock in Hz so a target `sample_rate` lands on an
  exact divisor (e.g. `61_440_000` for a B210 to stream `6_144_000` cleanly).
  (#550)
- **Live-stream loudness AGC** (#653). An optional real-time envelope-follower AGC
  (`audio.live_loudness`, default off) on the digital decoded-PCM live tap, so the
  live stream tracks the loudness-normalized recordings instead of playing raw PCM.
  It wraps only the digital stream path — the on-disk WAV keeps its own EBU R128
  normalization and is never double-processed, and analog FM live audio (already
  shaped by the composer's AGC) is untouched.

### Changed

- **Plots view defaults to the control channel, not the SDR centre.** The
  Constellation, Symbol scope, Eye diagram, Mixer, Tuning and Histogram panels
  now rest their view on the system's control-channel frequency (resolved from
  config and reported per-SDR as `control_channel_hz` on
  `GET /api/v1/spectrum/devices`) whenever Hold is off and no call is active —
  so a freshly opened panel lands on a decodable channel clear of the centre DC
  spike instead of the useless SDR centre. An active call still takes
  precedence, and the view glides back to the control channel when the call
  ends; the Hold label shows *following call* or *on control channel*
  accordingly. SDRs with no control channel in their passband keep the previous
  centre default. (#557)
- **RTL-SDR defaults to tuner AGC when no `gain:` is configured** (#264). An
  out-of-the-box pure-Go RTL-SDR front end was left in an undefined gain state:
  bring-up ran the tuner init array (which leaves the R82xx VGA at +0 dB) but
  never called `SetGainMode`/`SetGain`, and the daemon only applied a gain when
  `gain:` was non-empty — so the VGA pin that AGC mode writes (+16.3 dB) never
  landed and the dongle ran ~17 dB low, failing to decode on every protocol while
  the same device worked in SDR# / PDW / TTT. Bring-up now establishes AGC (and
  the VGA pin) at open for every device, the daemon resolves an empty/omitted
  `gain:` to auto (-1) for both local and `rtl_tcp` devices, and the no-gain pool
  log is now an informational note rather than a deafness warning. A configured
  gain still overrides AGC.
- **Live survey: `-survey-deep` arbiter and a corrected AM / FM split** (#648).
  In a DMR / TETRA-dense band the blind classifier labeled almost every carrier
  `am` (including a 61 dB-SNR one) because the AM gate fired on envelope variance
  alone and never consulted the discriminator's `IFStd`. The gate now also
  requires low `IFStd` (little angle modulation), so a constant-envelope DMR
  carrier or an FM repeater with CTCSS falls to the FM split (`nbfm`) instead of a
  contradictory `am`; the cyclostationary baud search band was widened to ~20 kHz
  so TETRA's 18 kbaud line is searchable. A new opt-in `-survey-deep` flag also
  hands narrowband (≤25 kHz) analog-classed carriers to the authoritative siglab
  identify (lock-only), so a trunked control channel the blind classifier missed
  can still be found; the default survey stays fast.
- **Config builder accepts decimal frequency / tone entry.** A controlled
  `<input type="number">` reported an intermediate value like `131.` as empty,
  which reset the field to `0` and wiped the keystroke, so fractional frequencies
  and tones could not be typed. Fields with a fractional step now route to a
  buffered text input (modeled on `HzField`) that preserves mid-edit text and
  emits the parsed number; integer fields keep the native spinner. The float-backed
  audio tone Frequency, Tolerance, Magnitude threshold, and Squelch (dBFS) fields
  opt into the decimal path.

### Fixed

- **Wideband polyphase decode at 6.25 / 5.0 MS/s (USRP-friendly rates).** With
  `tuner_strategy: polyphase`, the channelizer's per-tap fine-tune resampler could
  silently emit the wrong sample rate at input rates whose bin rate is short on
  factors of two (e.g. 6.25 MS/s ÷16 = 390625 Hz): the exact 48 kHz ratio needed
  L=384, tripped `rationalRatio`'s L≤64 cap, and fell back to a crude integer
  decimator that produced 48828 Hz — a 1.7 % symbol-clock error that left the
  control channel deaf (P25 NID BCH uncorrectable). The fallback now picks the
  closest ratio under the caps (≤0.06 % error), and the wideband engine builds
  each receiver from the rate the bank *actually* emits (`Bank.OutputRateHz`)
  rather than a hardcoded 48 kHz. The DDC path was already exact and is unchanged.
  (#550)
- **Metallic "tin can" DMR voice: AMBE+2 synthesis parity with IMBE** (#644).
  Once the timeslot fix made Tier III speech intelligible it sounded
  metallic/buzzy — the AMBE+2 decoder (DMR, and also P25 Phase 2 / NXDN / dPMR /
  TETRA) synthesized voiced harmonics fully phase-coherently, radiating the
  classic buzzy MBE impulse train that IMBE had already fixed but AMBE+2 never
  adopted. AMBE+2 now runs the same three post-synthesis stages as IMBE:
  TIA-102.BABA §6.3 voiced-phase regeneration (per-harmonic dispersion scaled by
  the unvoiced fraction, so fully-voiced frames stay bit-identical), DC-block
  high-pass ahead of the AGC, and error-rate adaptive smoothing. The DMR voice
  chain now forwards its per-frame Golay corrected-bit count through the
  error-aware sink so smoothing engages on real bursts.
- **Empty DMR Tier III recordings: graceful slotRouter phase fallback** (#644).
  A real Tier III call could record a 0-byte `.raw` and a header-only 44-byte WAV:
  the 2-slot interleaved decoder's slotRouter dropped every voice superframe until
  a CRC-valid embedded Link Control named the call's talkgroup and bound its
  phase, but real outbound embedded signalling is still capture-pending, so on a
  carrier whose embedded LC never decodes the router bound nothing and the whole
  call was dropped. The router now degrades gracefully — a matching LC still binds
  (and can re-bind/correct) the slot, a foreign-talkgroup LC positively marks the
  other phase, and otherwise, after a short grace window with no LC, it falls back
  to the active slot's phase so audio records. Adds `lc_superframes` telemetry and
  a one-shot log when a call records via the fallback.
- **Live-vs-recorded audio quality gap closed** (#653). Live and recorded audio
  start from identical decoded 8 kHz / 16-bit / mono PCM, so the gap was entirely
  in the live transport + browser playback chain. Three fixes: a Blackman-windowed
  polyphase `SincResampler` (with continuous cross-chunk state) replaces linear
  interpolation in the WorkletSink, so a browser that rejects the 8 kHz
  AudioContext and falls back to 44.1/48 kHz no longer leaks aliasing images above
  the 4 kHz input Nyquist (first alias image now >40 dB down); the ring-buffer
  prime cushion grows 0.15 s → 0.25 s and the per-subscriber publisher channel
  64 → 256 frames so transient HTTP-write stalls no longer drop audio; and the
  optional live loudness AGC (below) tracks the normalized recordings.
- **Live survey: isolate dense carriers so DMR isn't mislabeled AM / wide-FM**
  (#648). On a tight carrier grid (DMR at 12.5 kHz) the survey mis-read nearly
  every signal as `am`/`wfm` with absurd occupied bandwidths (1000–2200 kHz) and
  then ran the analog-FM analyser on them, emitting bogus "active / CTCSS"
  results. Two coupled causes, both from never isolating a candidate from its
  neighbours: the occupied-bandwidth walk on the full-rate capture bridged
  adjacent carriers into one giant span, and modulation features extracted on the
  ±24 kHz channel let neighbours leak into the FM discriminator and destroy the
  baud line. The occupied-bandwidth estimate now takes a per-candidate neighbour
  spacing cap, and when a neighbour sits inside the wide channel the classifier
  isolates the carrier by decimating to ±12 kHz with the gentle resampler — so a
  digital carrier is correctly handed to the siglab identify → DMR.

## [v0.4.0] — 2026-06-12

This release is mostly about **DMR**. The receiver now decodes real
over-the-air control channels end-to-end (a symbol-AGC normalises the
matched-filter level so live BPTC/RS FEC actually passes), and Tier III
gained the pieces needed to follow a trunked system you didn't hand-configure:
**LCN band-plan autoconfiguration** learns the channel layout from the
wideband stream and hot-swaps it into the running control channel (#638), the
**CSBK opcode table** was rebuilt to the ETSI values so the control log stops
mislabelling broadcasts and grants (#640), and **data grants, MBC assembly,
inbound/ack CSBKs, and the embedded Reverse Channel** are now parsed (#643,
#646). On the voice side, Tier III recordings default to the 2-slot
interleaved decoder so two timeslots no longer splice into "encrypted"-sounding
noise (#644), and the voice-grant LCN is read from the correct bits so the
band-plan learner converges (#639). Audio playback gets **per-call loudness
normalization** (pure-Go EBU R128 / BS.1770, no ffmpeg) so calls from
different talkgroups play back at a consistent level (#627), plus an onset-clip
fix that caps per-frame AGC gain at the limiter knee (#635). The Plots hub adds
the **Mixer** plot — completing parity with OP25's six Plots tabs — and the
Spectrum panel gains a live **spectrum-analyzer trace** above the waterfall
(#634). Finally, a wideband **symbol-clock drift** fix lands the #402 effective
sample-rate correction on the Tier-II/III and virtual-voice DDCs so marginal
wideband captures decode (#633), and a live **Hunt** no longer dead-ends when
no control SDR is configured (#641).

### Added

- **Mixer plot — the last of OP25's Plots tabs.** A new **Mixer** plot
  (web `/plots/mixer`) renders the channel-baseband power spectrum two
  ways, completing parity with OP25's six Plots tabs (Spectrum,
  Constellation, Symbol, Datascope/Eye, Raw Mixer, Tuned Mixer).
  **Raw mixer** shows the channelized baseband as the receiver first sees
  it, with an amber marker on the carrier-offset estimate; **Tuned mixer**
  re-mixes that same window by the estimate so a locked loop pulls the
  carrier onto the centre line. Comparing the two shows the
  carrier-recovery correction at a glance. It runs the same parallel P25
  receiver the other scopes use (`WS /api/v1/diag/mixer`), reuses the
  wideband Spectrum FFT helper, and needs no new receiver tap — the tuned
  view is reconstructed from the loop's own `carrier_offset_hz`, so it
  works for both C4FM and CQPSK. See [docs/mixer.md](docs/mixer.md).
- **Spectrum-analyzer trace above the waterfall** (#634). The Spectrum panel
  now draws a live power-vs-frequency curve (the "spectrum analyzer" line, like
  SDR#'s top panel) above the existing waterfall. It reuses the same
  `SpectrumFrame` WebSocket stream, the same `[-100, 0]` dBFS range, and the
  same FFT-shifted bin→x mapping, so a peak in the analyzer lines up vertically
  with its streak in the waterfall below. It has its own 20 dB grid and a fill
  under the curve; hover and click-to-tune now work on either view.
- **Per-call loudness normalization (EBU R128 / BS.1770), pure Go** (#627). An
  optional integrated-loudness stage normalises finished recordings to a target
  LUFS — the same thing rdio-scanner gets from ffmpeg's `loudnorm`, but with no
  CGO and no ffmpeg, so the single-static-binary guarantee holds. A new
  `internal/dsp/loudness` package implements K-weighting biquads (designed by
  bilinear transform for any rate, so it works at 8 kHz voice), gated
  integrated-LUFS measurement, and 4× oversampled true-peak. It mirrors
  ffmpeg's two-pass linear `loudnorm`: measure the whole call, apply a single
  gain toward the target (clamped to ±`max_boost_db`), then back off so the true
  peak stays under the dBTP ceiling — pure gain, no compression, so within-call
  dynamics are preserved. Opt-in via `recordings.normalize.{enabled,target_lufs,
  true_peak_dbtp,max_boost_db}`, with an `apply_to` switch
  (`recording` / `distributed` / `both`) choosing whether the on-disk WAV, the
  outbound broadcast/stream MP3, or both get normalised. `gophertrunk decode
  -normalize` runs the same pass on a captured `.raw` for offline A/B. Off by
  default; see [docs/opt-in-features.md](docs/opt-in-features.md).
- **DMR Tier III trunk autoconfiguration (LCN band-plan learning)** (#638). A
  Tier III control channel transmits only a Logical Channel Number in voice
  grants, never an absolute frequency, so following voice previously required a
  hand-configured `dmr_band_plan` — without it every grant was dropped with
  `decode.error stage=no-bandplan`. GopherTrunk can now learn that band plan
  from its wideband acquisition: it observes the granted LCNs, detects which RF
  carriers key up in response across the dongle's IQ band, decode-confirms each
  is a live DMR burst, and fits the base frequency + channel spacing (snapped to
  the 6.25/12.5/25 kHz grids) for the whole LCN enumeration. The learned plan is
  hot-swapped into the running control channel — previously-dropped grants start
  following voice immediately — and written back to the config file
  (comment-preserving) so it survives a restart. Auto-enables for any planless
  wideband DMR Tier III system; a configured plan stays authoritative and
  disables learning.

### Changed

- **DMR Tier III CSBK opcode table rebuilt to the ETSI values** (#640). The
  Tier III CSBKO constants were wrong in several places, so the control-channel
  log mislabelled traffic and looked sparse next to dsd-neo: `0x28` was shown as
  "Preamble" but is really `C_BCAST` (broadcast announcements — every
  "opcode=Preamble" line was actually a broadcast), the voice-grant opcodes were
  swapped, and `SystemInfo`/`AdjStatus` were invented standalone opcodes that
  never matched real traffic. The table is rebuilt to ETSI TS 102 361-4 (names
  mirror dsd-neo: `C_ALOHA`, `C_AHOY`, `C_ACKD`, `C_BCAST`, the PV/TV/BTV/PD/TD
  grants, `C_MOVE`, real `Preamble` at `0x3D`); `C_BCAST` announcements
  (`Gen_Site_Params`, `Adjacent_Site`) now fold into the topology model, and
  every standard CSBK is logged at debug so the dominant Aloha beacon is visible
  instead of being silently consumed after lock. Pinned with real off-air
  vectors.
- **DMR Tier III data grants, MBC assembly, and inbound CSBKs** (#643, issue
  #626). Several CSBK opcodes and the multi-block-control data types were
  recognised but never acted on. Data-channel grants are now handled:
  `BTV_GRANT` (a broadcast *voice* call) is followed like a TV grant, while
  `PD_GRANT`/`TD_GRANT` (*data* grants) feed the LCN learner but are
  deliberately not published as voice grants, so the engine never retunes a
  voice device onto a packet channel. MBC header + continuation bursts are now
  buffered by a per-colour-code assembler that closes on the `LB=1` terminator
  and dispatches channel-grant opcodes (per-block BPTC FEC gates each block).
  Inbound/ack CSBKs — `C_RAND`, `C_AHOY`, and the `C_ACKVIT`/`C_ACKD`/`C_ACKU`/
  `NACK` family — are now parsed and surfaced at debug, with address offsets
  pinned to real off-air vectors. (USB packet-data payloads remain out of scope
  — this is a trunking scanner, not a data decoder.)
- **DMR embedded Reverse Channel decode** (#646). The earlier
  `C_RAND`/`C_AHOY`/`ACK` additions are uplink/ack CSBKs and were over-broadly
  labelled "reverse-channel"; that terminology is corrected to "inbound
  (uplink)". The actual Reverse Channel — which is not a CSBK but rides a burst's
  embedded-signalling field — is now decoded from the single-fragment
  (`LCSS=Single`) embedded field a downlink receiver actually observes, surfaced
  on the voice superframe and debug-logged. (The (32,11) FEC parity is preserved
  but not yet applied — capture-pending, like the EMB QR(16,7) and MBC CRC.)

### Fixed

- **Empty DMR Tier III recordings when the embedded LC doesn't decode
  (#644 follow-up).** The 2-slot interleaved decoder's slot router dropped
  *every* voice superframe until a CRC-valid embedded Link Control named the
  call's talkgroup. Real outbound embedded signalling is still capture-pending
  (the EMB FEC / 5-bit CRC constants are unvalidated against live air), so on a
  carrier whose LC never decodes the router bound nothing and the call recorded
  empty files — a 0-byte `.raw` sidecar and a header-only WAV. The router now
  degrades gracefully: a matching embedded LC still binds (and corrects) the
  slot, but after a short grace window with no LC it falls back to the active
  slot's phase so audio records. Foreign-talkgroup LCs still positively exclude
  their slot, so a call genuinely absent from the carrier still records nothing.
  The DMR decode-quality log now reports `lc_superframes` and logs once when a
  call records via the phase fallback, so LC-vs-fallback routing is visible.
- **Metallic "tin can" DMR voice — AMBE+2 brought to IMBE synthesis parity
  (#644 follow-up).** With the timeslot fix above the speech became
  intelligible but sounded metallic/buzzy ("like someone speaking into a tin
  can"). The AMBE+2 decoder (DMR, and also P25 Phase 2 / NXDN / dPMR / TETRA)
  was synthesizing voiced harmonics fully phase-coherently, which radiates a
  buzzy impulse train — the classic from-scratch-MBE artifact. It now adopts
  the three post-synthesis stages the IMBE decoder already had: §6.3
  voiced-phase regeneration (per-harmonic phase dispersion scaled by the
  unvoiced fraction — the de-buzz), a DC-removal high-pass ahead of the AGC,
  and error-rate adaptive smoothing. The DMR voice chain now also forwards the
  per-frame Golay corrected-bit count to drive that smoothing. Clean,
  fully-voiced audio is bit-identical to before (dispersion and smoothing are
  inert on a clean, voiced frame), so only the metallic timbre changes.
- **Garbled audio on recorded DMR Tier III voice (#644).** A DMR carrier is
  2-slot TDMA, so the demodulated dibit stream interleaves both timeslots'
  bursts. The per-call voice chain decoded it with the single-slot decoder,
  which locks burst A correctly but then grabs the *other* timeslot's bursts
  for B–F — splicing two unrelated calls' AMBE frames into each superframe, so
  the vocoder rendered structured noise that "sounds encrypted" on a clear
  channel. DMR Tier III now defaults to the 2-slot interleaved decoder, which
  pulls each call's own timeslot out and routes it to its talkgroup by the
  embedded Link Control. The decoder auto-detects the on-air same-slot cadence
  — 264 dibits (no inter-burst CACH) vs 288 (a CACH precedes each burst on
  outbound air) — by locking onto the cadence whose bursts B–E reassemble a
  CRC-valid embedded LC. `dmr_interleaved_voice` is now a tri-state override
  (unset = protocol default — on for Tier III; set true/false to force).
- **DMR Tier III voice-grant LCN read from the wrong bits (#639).** The
  TalkGroup/Private voice-grant CSBK parser used the wrong field layout: it
  read the "LCN" from the last payload octet — which is actually the low byte
  of the 24-bit source (subscriber) address — so the decoded Logical Channel
  Number changed with every transmitting radio, even on a system with only a
  couple of fixed channels. The grant content actually leads with a 12-bit
  Logical Physical Channel Number (LPCN), followed by the target then source
  addresses (per ETSI TS 102 361-4, cross-checked against the dsd-neo decoder).
  The parser now extracts the LPCN from the leading payload bits and the
  addresses from their correct octets, and the LCN is widened from 7 to 12 bits
  end-to-end (parser, band-plan resolver, autoconfig learner, config, events).
  This unbreaks both operator-supplied `dmr_band_plan` tables and the LCN
  autoconfiguration learner, which previously never converged because it saw a
  fresh LCN on every call. (Encrypted/Emergency are no longer reported from a
  DMR grant — those are signaled in the voice Link Control, not the channel
  grant CSBK.)

- **DMR now decodes real over-the-air control channels.** The DMR receiver
  previously decoded only the zero-offset, level-matched synthesized fixtures;
  on a real SDR capture every BPTC(196,96) payload came back uncorrectable, so
  Tier III never locked ("dmr/tier3: BPTC uncorrectable") and Tier II reported a
  bogus instant lock then nothing. Root cause: the unit-energy RRC matched
  filter has a DC gain of ~3.1, so the 4-level symbol centres landed far above
  the slicer's fixed thresholds and the inner symbols collapsed onto the outer
  rails. A symbol-AGC now normalises the matched-filter level to the slicer's
  scale (the same calibration the P25 Phase 1 receiver runs, #275), so a real
  Tier III TSCC decodes cleanly and locks end-to-end through the wideband
  channelizer.
- **DMR CSBK CRC was rejecting every real burst.** The CSBK CRC-16 used the
  wrong convention (init 0xFFFF, stored as the bitwise complement), which only
  validated the synthesized round-trip fixtures. Real ETSI Tier III CSBKs use
  CRC-CCITT (init 0x0000) XORed with the mask `0x5A5A` (TS 102 361-1 §B.3.11);
  cleanly-decoded off-air Aloha and Preamble bursts now pass and are pinned by a
  regression fixture.
- **DMR Tier III C_ALOHA opcode corrected** from `0x04` to `0x19` (the value
  real TSCC beacons carry), so the control channel locks on the Aloha CSBK.
- **DMR Tier II "instalock".** Tier II declared `cc.locked` on any slot-type
  Hamming decode, so a false sync match on noise forged an instant lock (often
  `cc=15`) that then produced nothing. The lock is now gated on a FEC-validated
  Voice LC Header (BPTC + RS both pass), mirroring Tier III's lock-after-CRC
  discipline.
- **Symbol-clock drift on wideband DMR/voice down-converters (#402)** (#633).
  The control-channel decoder already built its DDC from the SDR's *actual*
  delivered sample rate (the RTL2832U quantizes a requested rate to its
  resampler divisor, so a non-exact-divisor rate like 2.048 MS/s streams
  slightly off), but the wideband Tier-II/III engine and the wideband virtual
  voice taps still built their per-channel DDCs from the raw configured
  `sample_rate`. On a non-exact rate the tap output wasn't truly 48 kHz, so the
  DMR receiver's Mueller-Müller clock carried a standing error and the payload
  failed BPTC/RS FEC even though sync still correlated — the field symptom of
  "signals look weak / won't decode" on a wideband RTL-SDR that decodes fine in
  SDR#/SDRTrunk. The effective-rate correction now applies to both wideband
  paths; exact-divisor configs (2.4 / 0.96 MS/s) are unchanged.
- **Onset clipping from runaway AGC gain on quiet call starts** (#635). The
  IMBE/AMBE AGC computed `gain = TargetPeak/envelope`, bounded only by a large
  `MaxGain`. When a call opened with a near-silent frame the envelope seeded low
  and the next louder frame — or a frozen bad-frame replay reusing the held gain
  — was multiplied by a huge gain, slamming every sample into the soft limiter
  (field captures showed ~65 % of samples clipped on short onsets). `AGC.Apply`
  now adds a one-sided, content-aware ceiling that never amplifies a frame's own
  peak past the limiter knee, so ordinary frames and the attack/release dynamics
  are unchanged — it can only reduce clipping, and it applies to frozen replays
  too.
- **Live Hunt failed when no control SDR was assigned** (#641). A live hunt
  always bailed with "no SDR with an IQ broker available for a live hunt"
  whenever no trunked system was configured — the auto-select path only
  considered a spare voice SDR or the control SDR, but the control serial is
  only set when a trunked system exists. The natural discovery workflow (point
  one SDR at the air to find an unknown system, nothing configured) left that
  serial empty and dead-ended even with a usable SDR sitting idle, as did
  wideband-only rigs and dongles with a blank USB serial. A last-resort fallback
  now picks any pooled SDR that has a broker.
- **`iq-capture` now warns on dropped chunks.** A non-zero `drops` count means
  the capture writer fell behind the IQ stream (subscriber buffer full) — not an
  SDR overflow — leaving time gaps that corrupt downstream decode. The finish
  log now emits a `WARN` explaining the cause and the remedy (faster storage,
  lower sample rate, fewer concurrent sinks) instead of only printing the count.

## [v0.3.9] — 2026-06-11

This release is about **live audio you can actually hear** and a friendlier
config path. Digital voice (P25 Phase 1/2, DMR, NXDN) now reaches the web
console's live stream — previously only analog FM and disk recordings carried
sound, because digital frames are decoded to PCM only inside the recorder and
were never fanned to the live consumers (#598). The browser player is rebuilt
around an **AudioWorklet ring buffer** with a single continuous resampler, so
chunk boundaries no longer click and network jitter degrades to brief silence
instead of audible re-syncs (#629); the live `AudioContext` is pinned to 8 kHz
to match the recorded WAV quality (#598), and a host-speaker echo from
double-playing digital audio is gone (#598). The **Config Builder and web UI**
get a shared RadioReference login (the SOAP app key is built into the binary),
an in-place config-file browser and hot-swap/reload, and a smoother connect
screen (#621). On the DSP side: the P25 IMBE vocoder is aligned with the
OP25/JMBE references (pitch-dependent prediction, DC block, adaptive smoothing),
over-driven P25/DMR voice clipping is fixed with a soft limiter and per-call
voice telemetry, `voice_taps` is uncapped, Airspy real-ADC IQ conversion and
rate/probe-gain bugs are fixed (#454), and a DC-spike-avoidance LO offset lands
on the live control path (#402). Three new **Basics / Intermediate / Advanced**
guides extend Getting Started (#620).

### Added

- **Three-level learning path: Basics / Intermediate / Advanced guides** (#620).
  The Getting Started funnel now continues past your first recorded call with
  three pages that build level by level and cross-link out to the existing
  detailed docs rather than duplicating them: `guide-basics` (everyday web-
  console operation, playback, talkgroup tidy-up, bookmarks/radio IDs, scanning,
  feed sharing), `guide-intermediate` (`config.yaml`, multi-dongle pools, alias
  files, paging/tone alerts, Hunt, network access/hardening), and
  `guide-advanced` (TUI cockpit, signal scopes, SigLab, the other receivers,
  remote SDRs, and the REST/gRPC/Prometheus/rigctld APIs). Wired into the
  Getting Started nav group.
- **Config Builder & web UI: RadioReference login, config browsing/hot-swap,
  connect UX** (#621). The Config Builder gains a shared RadioReference login
  block (username + password only — the SOAP app key is built into the binary),
  surfaced inline in the "Add from RadioReference" modal so browsing prompts for
  credentials in place, plus a prominent "Browse…" picker that lists available
  and previously-created configs with folder, modified time, size, and validity.
  The web console pre-fills the server URL with the device's own origin (with a
  "Use this device's address" button), offers to open the Config Builder when
  the daemon has no config file, and adds a Settings config-file picker that
  hot-swaps the active config via live Reload or full Restart. Backed by a new
  gated `POST /api/v1/config/activate`.
- **DC-spike-avoidance LO offset on the live control channel** (#402). A new
  opt-in `dc_avoid` flag (with optional `dc_avoid_offset_hz`) on a control
  SDR's `sdr.devices` entry tunes the hardware LO a fixed offset *below* the
  control-channel frequency and mixes the channel back to baseband in the
  down-converter — so the live decode runs off the front-end DC spur, 1/f
  noise and its own I/Q-imbalance image, the same offset tuning SDRTrunk/OP25
  use. This closes the live-vs-replay gap on marginal urban sites where the
  channel decodes cleanly off-channel (in replay) but accumulates TSBK-CRC /
  NID-BCH failures live with the channel sitting at zero-IF. Off by default
  (`dc_avoid: false`); `dc_avoid_offset_hz: 0` auto-selects `sample_rate/4`.
- **Per-call voice audio-quality telemetry** for diagnosing decode/synthesis
  problems. The IMBE decoder accumulates a `VoiceStats` summary (pitch/f0,
  harmonic count, voiced fraction, AGC gain, output peak/RMS/crest, and
  limited-sample percentage); the recorder logs it per call at `DEBUG` as
  `recorder: voice audio quality`, escalating to `WARN` when the output is
  clipping. `gophertrunk decode` prints the same summary for a captured `.raw`
  sidecar (`-stats`, default on), so audio quality can be triaged offline.

### Changed

- **`voice_taps` is no longer capped at 8.** A wideband dongle can now host any
  number of concurrent virtual voice DDC taps. Each tap runs its own DDC so CPU
  scales roughly linearly per tap; the daemon logs a warning above 16 so an
  accidental large value doesn't quietly peg a core.

- **P25 IMBE voice quality: align the vocoder with the OP25 / JMBE reference
  decoders.** Three changes ported after comparing GopherTrunk's mbelib-lineage
  decoder against OP25's `imbe_vocoder` and DSheirer's JMBE:
  - **Pitch-dependent spectral-amplitude prediction.** The cross-frame
    log-amplitude prediction coefficient is now a function of the harmonic
    count L (`ρ = 0.4` for L≤15, `0.03·L−0.05` for 16–24, `0.7` for L≥25),
    matching both reference decoders, instead of a fixed 0.65. The old constant
    over-predicted high-pitch / low-L frames and smeared the previous frame's
    spectral envelope onto them — the main remaining cause of poor female-voice
    intelligibility. Measured on the field capture, the female call's crest
    factor rose from ~7.8 to ~9.8 (closer to the raw synthesizer's ~11).
  - **DC-removal high-pass** on the synthesized PCM (first-order, pole 0.99),
    matching OP25's `dc_rmv.cc`, so a DC offset no longer wastes AGC headroom.
  - **Adaptive smoothing** driven by the channel FEC error rate (ported in
    spirit from JMBE `IMBEModelParameters`): a running ε_R estimate caps
    error-induced amplitude spikes, reclaims obviously-voiced harmonics, and
    mutes hopeless frames (ε_R > 0.0875). Thresholds are expressed relative to a
    running local-energy estimate (vs the reference's fixed-point absolute
    constants) and are inert on a clean channel, so well-decoded audio is
    byte-identical. The P25 Phase 1 chain now threads the per-frame corrected-bit
    count to the decoder (`voice.ErrorAware`); other protocols are unaffected.

### Fixed

- **Airspy R2 / Mini received nothing — web spectrum showed only the DC spike.**
  The Airspy is a real-sampling receiver whose host-side converter decimates by
  two, so the delivered IQ rate is half the programmed device rate. The driver
  was sending the requested rate straight to firmware, so `sample_rate:
  3_000_000` ran the device at 3 MSPS (1.5 MHz of IQ) while the rest of the
  pipeline assumed 3 MHz — a 2× mismatch that mis-tuned every decoder. The
  driver now programs the device at twice the requested IQ rate, so a 3 MHz IQ
  rate correctly selects the Airspy's 6 MSPS mode.
- **`gophertrunk sdr list --probe` reported empty gains `[]` for Airspy and
  HackRF.** The per-device open path rebuilt `sdr.Info` without copying the gain
  ladder that `Enumerate` populates, so the probe (which reads the opened
  device) saw nothing. Both drivers now carry the ladder onto the opened device,
  matching RTL-SDR. Gain values are in tenths of dB (Airspy 0–500, HackRF
  0–560); see `config.example.yaml`.
- **Live audio failed silently.** When `audio.enabled: true` but the sink
  couldn't open, the player logged a single WARN and ran headless, leaving no
  signal as to why nothing played. Backend init failure now logs at ERROR with
  the reason, and the cause is surfaced via `GET /api/v1/audio`
  (`backend_error`) and `Stats`. The direct-ioctl path (`device:
  "ioctl:hw:C,D"`) now explains that it pins S16_LE mono at the configured rate
  — which onboard codecs typically reject — and points at the default libasound
  device, which resamples.
- **P25/DMR voice was over-driven into clipping (robotic, "female voices
  especially awful")**. The MBE-family AGC carried a `MinGain` floor of 10,
  forcing at least a 10× gain onto a synthesizer that already emits near-int16
  scale (raw crest factor ≈11). Every loud frame was amplified ~10× straight
  into the hard clip, flattening speech to a crest factor of ~3 and distorting
  it — independent of the demod, which decoded cleanly. The floor is now 0.05
  (the AGC may attenuate), the hard clip at ±32767 is replaced with a tanh soft
  limiter, and the target/attack were retuned against the field C4FM + CQPSK
  captures. Decoded female speech now lands at crest ≈7.8 with ~0.02% limited
  samples — in line with a reference decoder (Trunk Recorder) on the same
  speaker — instead of crest ≈3.3 railed at full scale.
- **Daemon panic on shutdown** finalizing a dormant post-segment recording
  session: `WavWriter.Close` dereferenced a nil writer. The session close now
  guards a nil WAV (and `WavWriter.Close` is nil-safe), so Ctrl-C no longer
  panics and the final recording is finalized cleanly.
- Airspy R2 / Mini now decode correctly (#454). The driver treated the
  receiver's real ADC stream as interleaved I/Q, producing a huge quadrature
  imbalance (~78°) and no image rejection (~3 dB) so nothing locked. The Airspy
  is a real-sampling front end: its samples are now converted to complex
  baseband on the host (Fs/4 translation + half-band Hilbert, decimate-by-two),
  matching libairspy's IQ modes and restoring image rejection (~70 dB).
- **Live digital voice was silent in the web console** (#598). P25 Phase 1/2,
  DMR, and NXDN reach the composer as raw vocoder frames (`WriteRawFrame`),
  which only the recorder consumes and decodes to PCM; the tone-out detector,
  live player, and audio publisher implement `WritePCM` only, so they never saw
  digital audio and the live stream stayed silent even while disk recordings
  were audible (analog FM worked because its chain calls `WritePCM` directly).
  The recorder now exposes a decoded-PCM tap that the daemon fans to the live
  consumers, so every decoded sample is streamed exactly once.
- **Live stream dropped PCM when the publisher had no cached grant** (#598).
  `AudioPublisher.WritePCM` discarded all PCM unless it held a cached grant for
  the device serial, but that cache is fed by an events-bus subscription that
  drops events into a momentarily-full channel — so on a busy control channel
  (especially with multiple voice taps) a missed `CallStart` silenced the live
  stream for the call. Neither stream consumer reads the frame's grant, so the
  requirement was pure fragility; PCM now fans to unfiltered and serial-only
  subscribers regardless of grant state (talkgroup-filtered subscribers still
  need a grant to evaluate their predicate).
- **Host-speaker echo from double-playing digital audio** (#598). Digital voice
  was being played on the host speaker twice, producing an echo; the duplicate
  playback path is removed.
- **Web audio player rebuilt on an AudioWorklet ring buffer** (#629). The
  per-chunk `AudioBufferSource` scheduler is replaced with an AudioWorklet that
  reads from a ring buffer through a single `LinearResampler` spanning the whole
  stream — so non-default analog rates (and browsers that reject the 8 kHz
  context) no longer reintroduce per-chunk boundary artifacts, and underruns
  emit brief silence instead of an audible cursor re-align under network jitter.
  Falls back to the previous scheduler where AudioWorklet is unavailable.
- **Live `AudioContext` pinned to 8 kHz** (#598) to match the recorded-WAV
  quality, so the live stream and recordings sound the same.

## [v0.3.8] — 2026-06-10

This release adds a pure-Go **LoRa / LoRaWAN receiver** (#586) and hardens the
daemon and several hardware paths. One SDR is channelized into parallel LoRa
sub-channels and decoded through the full PHY (dechirp/FFT, Gray/de-interleave/
Hamming FEC, de-whitening, CRC) with SF7–SF12 auto-detection; LoRaWAN 1.0.x
frames are MAC-decoded and, with operator session keys, MIC-verified and
decrypted, persisted to `lora_log`, served at `GET /api/v1/lora/frames`, and
rendered on a new `/lora` panel. Recording gains an opt-in
`recordings.skip_encrypted` flag (#607). The daemon **never stops silently**
anymore — component panics are recovered and logged, and a soft memory limit
plus a runtime heartbeat bound and surface the process footprint (#606, #492).
On the fix side: P25 IMBE female-voice intelligibility and a high-pitched
recording onset (#605), Airspy USB initialisation (#454), HackRF
interface-claim on macOS (#511), live-audio playback in Chrome via Web Audio
(#598), and the symbol-domain scopes now default to the control SDR (#402).

### Added

- **Skip recording encrypted calls** (#607). A new opt-in
  `recordings.skip_encrypted` flag suppresses WAV/raw files for calls the
  operator can't decode (default `false` keeps recording everything; the call
  log still notes encryption). The recorder gates at call start when a
  control-channel grant already flags encryption (P25 Phase 1, DMR, NXDN,
  EDACS, TETRA), and mid-call when encryption only surfaces on the traffic
  channel (P25 Phase 1 LDU2 Encryption Sync, or a P25 Phase 2 compressed
  grant) — the in-progress files are closed and deleted and no `CallComplete`
  is published, so the partial never reaches the upload feeds. Wired through
  the YAML config, the settings PATCH API + YAML writer, the TUI settings
  panel, and the web Config Builder.
- **LoRa decoding** (#586). A new pure-Go, zero-CGO LoRa receiver decodes the
  LoRa physical layer (chirp dechirp/FFT demodulation, preamble/sync/SFD
  acquisition with carrier-offset and timing recovery, Gray/de-interleave/
  Hamming FEC, de-whitening and CRC) with spreading-factor auto-detection
  across SF7–SF12 and bandwidths 125/250/500 kHz. One SDR is split into
  several parallel LoRa sub-channels via the tuner channelizer/DDC bank.
  LoRaWAN 1.0.x frames are MAC-decoded and, when operator session keys are
  supplied, the MIC is verified and the payload decrypted (no key recovery).
  Configure under `lora.channels`; decoded frames persist to the `lora_log`
  table, are served at `GET /api/v1/lora/frames`, and render live on the new
  `/lora` web panel.

### Changed

- **Daemon never stops silently + bounded memory footprint** (#606, #492). A
  live run could halt mid-decode with no shutdown/fatal/panic line — the
  hallmark of an external SIGKILL (OS memory-pressure killer) or an unrecovered
  goroutine panic. The daemon now installs a deferred `log.Recover()` panic
  guard on the component spawn path, the daemon-run and IQ-capture goroutines,
  the rtltcp reader, the iqtap fanout, and all four composer voice chains, so a
  panic becomes a logged ERROR + clean shutdown instead of a process kill. A
  soft memory limit is set at startup (`GOMEMLIMIT` → `diagnostics.memory_limit_mb`
  → ~70 % of physical RAM), a periodic runtime heartbeat
  (`diagnostics.heartbeat_seconds`, default 60 s) logs uptime/goroutines/heap so
  a leak or pre-kill footprint is visible in the timeline, and `net/http/pprof`
  is available behind `GOPHERTRUNK_PPROF`.

### Fixed

- **P25 IMBE female-voice intelligibility + high-pitched recording onset.**
  Follow-up to the §6.3 voiced-phase regeneration (#600). Two corrections to
  match the reference imbe_vocoder/mbelib so female (high-pitch, mostly-voiced)
  speech is no longer rendered as noise:
  - The dispersion is now a **bounded per-frame offset on a coherent phase
    memory** (`PHIl = PSIl + offset`) instead of a full `[−π,π)` step
    *accumulated* into the phase memory every frame. The old random walk
    decorrelated the upper harmonics into noise within a few frames; a
    confound-free A/B on a sustained 220 Hz vowel shows the reference model is
    ~12 % more periodic/harmonic.
  - The offset magnitude is **scaled by the unvoiced-harmonic fraction**
    (`numUv/L`), so a mostly-voiced frame gets near-zero dispersion (stays
    intelligible) while noise-dominated frames still de-buzz. Fully-voiced
    frames are now synthesized coherently, as in the reference.
  - The **idle-carrier mute now engages on the first frame at a transmission
    onset** instead of leaking one ~352 Hz buzz frame. ~60 % of field calls
    opened with that leaked frame — the "highly pitched beginning" a user
    reported (worse on CQPSK, whose warm-up is longer). The run-threshold guard
    that protects a lone idle frame *inside* speech is unchanged.
- **Airspy device initialisation** (#454). The pure-Go Airspy driver's USB
  vendor request opcodes were systematically wrong; they now match libairspy's
  `airspy_commands` enum (`SET_SAMPLERATE`=12, `GET_SAMPLERATES`=25, gain/freq
  opcodes, …). `SetSampleRate` is now a vendor-IN transfer with the rate carried
  in `wIndex` (the firmware NAK'd the previous vendor-OUT, surfacing as "set
  sample rate failed: protocol error"), the bogus host-side `SET_SAMPLE_TYPE`
  command is gone, and the bias-tee uses a GPIO write. `Open` resets the
  receiver and retries on transient device-gone errors, and the device pool now
  normalises `AIRSPY SN:` / `airspy_sn:` serial aliases when matching config
  hints. Includes opt-in real-hardware tests (`make test-airspy-real`) and a
  Windows WinUSB interface-recipient/associated-interface control-transfer
  fallback.
- **HackRF now claims its USB interface on macOS** (#511). The pure-Go USB
  backend enumerated a HackRF but failed to claim interface 0, returning
  `kIOReturnUnsupported` — `ClaimInterface` passed the device user-client type
  ID, but an interface service requires `kIOUSBInterfaceUserClientTypeID`. The
  interface path now uses the interface UUID (the device-open path keeps the
  device UUID).
- **Live audio plays in Chrome via Web Audio** (#598). The "Tap to enable
  audio" button did nothing in Chrome on macOS: the hidden `<audio>` element
  couldn't reliably play the daemon's open-ended chunked "infinite WAV", and
  the failure was swallowed. The web player now reads the stream with `fetch()`
  and a Web Audio pipeline (a `PcmFramer` reassembles the WAV header and int16
  samples across chunk boundaries, scheduling gapless buffers through a jitter
  buffer with underrun resync), surfaces failures as a visible "Audio failed —
  tap to retry" chip, reads the sample rate from the WAV header, and sends the
  bearer token so auth-gated daemons work. No backend change.
- **Symbol-domain scopes default to the control SDR** (#402). The Eye Diagram,
  Symbol Scope, Tuning, and Histogram panels each defaulted to the first
  enumerated device, which on a multi-SDR rig is often an idle voice/aux
  dongle, so a panel opened during active control-channel decode showed
  nothing. A new `defaultSymbolDevice()` prefers the control-role device
  (falling back to the first entry) for the initial selection in all four
  panels. Also adds an MMR City clean-decode regression fixture
  (`TestReplayMMRCityDecodesCleanP25`) that guards the C4FM path against
  future regressions.

## [v0.3.7] — 2026-06-09

This release sharpens **P25 Phase 1 voice** and consolidates the **install
layout**. The decoder now error-corrects the outer Reed-Solomon layer on the
LDU1 Link Control and LDU2 Encryption Sync (#589), so a real-air capture's
talkgroup gating stops fragmenting calls into ~1 s files; on top of that the
IMBE vocoder gets TIA-102.BABA §6.3 voiced-phase regeneration to kill the
"robotic" buzz (#600), idle-carrier dead keys are muted (#599), and the LDU1
Link Control octet layout is corrected (#596). The Windows installer now
prompts for **one data folder** that holds config, recordings, IQ, exports,
the database, logs, and all three browser consoles, with config path fields
resolved relative to the config directory so a single portable config works on
any OS (#602). The **Plots** scopes gain a selectable C4FM constellation (IQ
ring vs. soft levels), an auto-detected demod mode, and a channel-step nudge
(#557, #583); the **signal survey** becomes a saved, offline-decodable artifact
(#590, #592); RadioReference picks up a built-in app key and a "verify
subscription" check (#603); browser audio now seeks on Safari (#598); and the
same talkgroup is no longer shown as two duplicate "Active calls" (#593).

### Changed

- **Single data root for installed builds** (#602). The Windows installer now
  asks for one data folder (default `Documents\GopherTrunk`) instead of two,
  and lays out `config/ recordings/ iq/ exports/ data/ logs/ web/` beneath it;
  the executable still installs to Program Files. `config.example.yaml` ships
  config-relative paths (`../recordings`, `../data`, …) and `config.Load` now
  anchors every relative path field to the directory holding `config.yaml`
  (absolute and empty paths are unchanged), so one portable config lands under
  the operator's chosen root on any OS. `gophertrunk run -web` resolves the
  bundled consoles under `<DataRoot>/web` via `GOPHERTRUNK_HOME` /
  `GOPHERTRUNK_CONFIG`.

### Added

- **RadioReference built-in app key + subscription verify** (#603). A developer
  app key can be injected at build time (`-ldflags`, kept out of source) and is
  resolved explicit > env > built-in, so browse/import works without each user
  supplying a key; the subscriber's username/password (which gate premium) are
  sent per request from the edited config in both the web and TUI Config
  Builders. A new **Verify subscription** action (web button / TUI `[V]`,
  `POST /api/v1/config/rr/verify`) reports premium status and expiry inline.
- **Constellation: selectable C4FM display (IQ ring vs. soft levels)** (#557).
  C4FM is constant-envelope FM with no complex symbol constellation, so the
  Symbols view previously plotted its soft decisions as a thin horizontal line
  on the real axis. A new **Display** control (shown for C4FM) chooses between
  the **IQ ring** — the raw constant-envelope circle most operators expect,
  now the default — and the legacy **Soft levels** line. CQPSK is unchanged.

### Fixed

- **P25 Phase 1 calls no longer fragment from un-error-corrected control
  words** (#589). LDU1 Link Control (talkgroup/source) and LDU2 Encryption Sync
  (ALGID/KID) were decoded with only the inner Hamming(10,6,3) layer; the outer
  Reed-Solomon codes were never corrected, so residual bit errors corrupted the
  talkgroup the recorder's gating relies on — dropping ~71% of voice frames,
  splitting calls into ~1 s files, and producing garbage ALGIDs. The framing
  layer now does bounded-distance RS decoding over GF(2⁶) (Berlekamp-Massey +
  Chien + Forney) for RS(24,12,13), RS(24,16,9) and RS(36,20,17), run as the
  outer layer in `ParseLinkControl` / `ParseEncryptionSync`; when a word is
  RS-uncorrectable the composer leaves `tg=0` so the boundary tracker inherits
  the last match instead of ending the call on a mis-decode.
- **P25 voice no longer sounds robotic / "wrongly pitched."** The pure-Go IMBE
  synthesizer generated every voiced harmonic with a fully phase-coherent
  model (each harmonic locked to an exact multiple of the fundamental, frame
  after frame). Perfectly coherent harmonics re-align once per pitch period and
  radiate a buzzy impulse train — the classic "robotic" vocoder artifact that
  made decoded voice sound markedly worse than the reference imbe_vocoder (e.g.
  OP25), affecting both the C4FM and CQPSK demod paths since they share the
  vocoder. The decoder now applies TIA-102.BABA §6.3 voiced-phase regeneration:
  the voiced upper harmonics (l > L/4) accumulate a per-frame random phase step
  (drawn from a separate seeded source so the unvoiced-noise stream — and any
  output that depends on it — is byte-identical, and the decode stays
  deterministic), matching the reference's
  `if (i > num_harms_max/4) ph_mem[i] += rand()`. Low harmonics stay coherent
  so pitch and formant structure are preserved.
  Measured on the reported real capture, the mean voiced-frame crest factor
  dropped from ~3.2-3.4 to ~2.4 — the impulse-train peakiness behind the buzz.
  AMBE+2 (Phase 2) is unchanged.

- **P25 Phase 1 voice no longer plays a buzzy tone at the start/end of
  recordings (and on dead keys).** An unmodulated/idle voice-channel carrier —
  the brief moment before a talker actually speaks, the tail after they release,
  and whole carrier-only "kerchunk" grants — produces a near-constant C4FM dibit
  stream that the IMBE FEC resolves to a degenerate low-`b_0` frame (fundamental
  ~350 Hz, the highest-pitch / fewest-harmonic corner of the codebook). The
  vocoder was synthesizing that as an audible ~350 Hz buzz, so recordings opened
  with a tone "before the voice started" and dead-key grants were pure buzz.
  Field captures confirmed real speech never sustains that `b_0` corner across
  frames, so the IMBE decoder now mutes a *run* of these idle-tone frames to
  silence (reusing the existing silence-frame fade), while leaving an isolated
  low-`b_0` voiced frame untouched. The fix is in the decoder, so both recorded
  WAVs and live audio benefit. Regression tests decode real captured `.raw`
  sidecars (an all-tone dead key, and a call whose voice is bracketed by tone
  runs) to pin the behavior.
- **P25 Phase 1 voice recordings no longer fragment into tiny per-LDU files.**
  A single continuous transmission was being chopped into many ~1-second
  recordings (each `.raw` an exact multiple of one LDU), because the embedded
  LDU1 Link Control was reading the talkgroup from the wrong content octets.
  For the Group Voice Channel User LCO (0x00) the talkgroup lives at octets 4-5
  and the source at 6-8 (TIA-102.AABF); the decoder was reading the talkgroup
  from octets 2-3, so it always came back as the constant service-options byte
  (0x0400 = 1024) while the real talkgroup landed inside the misread source
  field. With the in-band talkgroup never matching the granted talkgroup, the
  voice composer's foreign-talkgroup gate ended every call after ~2 LDU1s and
  the control channel immediately re-granted, spawning a fresh file each time.
  The Link Control octet layout is corrected (the FEC was always fine) and a
  regression test now pins the absolute octet positions. As defense-in-depth,
  the foreign-talkgroup gate now requires the *same* foreign talkgroup across
  its debounce window so a lone RS-aliased mis-decode can't end a call.

### Added

- **Signal survey — save it, decode it, run it offline.** Follow-up to the live
  signal survey: the classified inventory is now a real artifact, written to
  `survey.json`/`survey.csv` by the CLI, served by `GET /api/v1/hunt/survey`
  (`?format=json|csv`, `+ /{id}/survey`), and downloadable from the web Hunt
  panel. Pages a survey decodes are published to the events bus and the pager
  log like a live receiver's, and each classified carrier emits a
  `hunt.candidate` event. New depth: an **offline survey** (`hunt -survey -in
  <capture>`) classifies recorded IQ with no SDR; **`-survey-audio <dir>`**
  writes a WAV clip per active analog-FM carrier; **`-classify-only`** skips
  decoding for a fast inventory; **`-max-dwell-seconds`** listens until carrier
  activity for bursty paging. The classifier's thresholds are now configurable
  (CLI `-class-*` flags / REST fields), occupied bandwidth is measured on the
  full-rate capture so wideband FM isn't mis-sized, and the digital-vs-AM order
  was fixed so pulse-shaped PSK isn't mislabeled AM. The web panel gains a
  classify-only toggle and a sortable signals table.

- **Live signal survey — `gophertrunk hunt -survey`.** The hunt sweep now does
  more than chase trunking control channels: in survey mode it classifies
  *every* detected carrier by modulation family (analog NBFM/WFM, AM, digital
  FSK/C4FM/PSK, paging, trunking) plus an occupied-bandwidth estimate, then
  decodes the conventional ones — POCSAG/FLEX paging and analog-FM activity
  (carrier + CTCSS/DCS) — while still folding any trunking control channel into
  the discovered-system map. The classifier is blind and cheap (FFT
  occupied-bandwidth, envelope coefficient-of-variation, FM-discriminator
  features, and a cyclostationary baud-line detector), reusing the existing dsp
  primitives and the POCSAG/FLEX/conventional decoders rather than duplicating
  them. The result is a `SignalSurvey` inventory surfaced across the CLI
  (printed table), the daemon REST API (`hunt.survey` request flag, `mode` +
  `signals` in `GET /api/v1/hunt`), the web Hunt panel (a Survey-mode checkbox
  and a signals table), and the TUI Hunt panel (a `v` survey-start key and a
  signal list).
- **Constellation / Symbol scope auto-detect the demod mode** (#557). The
  panels' **Mode** selector gains an **Auto** option (now the default) that
  follows the modulation the selected SDR's system is configured to decode —
  C4FM or CQPSK/LSM — instead of asking the operator to pick it. The daemon
  reports this per device on `GET /api/v1/spectrum/devices` as `p25_modulation`,
  resolved by matching the device's tuning against the configured P25 Phase 1
  systems (with a single-system fallback). An explicit C4FM/CQPSK choice still
  overrides Auto and persists.
- **Channel-step nudge in the shared tuning controls** (#557). The
  Constellation and Symbol scope offset field gains a **Step** selector
  (6.25 / 12.5 / 25 kHz) with −/+ buttons and ArrowUp/ArrowDown stepping that
  snap to the channel grid, so walking between adjacent channels no longer
  needs manual kHz entry. The chosen step is shared across panels.

### Fixed

- **Constellation / signal scopes stuck on "waiting for symbols"** (#557,
  #583). The `WS /api/v1/diag/symbols` frame encoded its `dibits` field as a
  Go `[]uint8`, which `encoding/json` serialises as a base64 string rather than
  a JSON number array. The web console drops any frame whose `dibits` isn't an
  array, so every frame was silently discarded and the Constellation, Symbol
  scope, Eye, Tuning, and Histogram panels never rendered. `dibits` now goes
  out as a number array, with a regression test asserting the wire shape.
- **Same talkgroup no longer shows as two duplicate "Active calls"** (#593).
  The duplicate-grant guard keyed an in-progress call on frequency, but a call's
  frequency can change mid-call (a P25 band-plan IdentifierUpdate re-maps the
  channel, or the system hands the call to a new channel), so the guard missed
  and a second `ActiveCall` was bound for the same talkgroup. A logical call is
  now identified by (System, GroupID, Timeslot); on a same-call grant with a
  changed frequency the engine retunes the bound device in place (preserving
  `StartedAt`, no spurious CallStart), or releases it and binds a capable one —
  still exactly one call.
- **Browser audio now plays/seeks on Safari (macOS/iOS)** (#598). Safari's media
  element refuses to play unless the server honors Range requests, but
  `/api/v1/audio/stream` only ever returned a plain open-ended 200 WAV body, so
  "Tap to enable audio" silently failed on macOS while Chrome/Firefox tolerated
  it. The endpoint now answers Safari's bounded probe and open-ended
  `bytes=N-` request with `206` + `Accept-Ranges` + `Content-Range`; requests
  with no Range header keep the existing 200 path. The web player also logs
  `play()` failures instead of swallowing them.
- **Config Builder no longer opens a blank tab** (#595). Two independent defects
  blanked `/config/`: release/installer CI only built the main console before
  `go build`, so the binary embedded an empty `web/configbuilder/dist` and the
  route was never mounted; and the main console's PWA service worker intercepted
  `/config/` navigations via `navigateFallback`. CI now builds the Config
  Builder (and siglab) in every release/installer job, and `/config/` is added
  to the service worker's `navigateFallbackDenylist`.

## [v0.3.6] — 2026-06-08

This release is about **seeing the signal**. A new **Plots hub** (`/plots`)
gathers the per-channel scopes — Constellation, Symbol scope, Eye diagram,
Tuning, Histogram — into one tabbed home that mirrors OP25's Plots tabs (#557,
#583), now with a true symbol constellation, an open four-level eye, live
receiver-state meters, and a symbol-distribution histogram. Underneath, **P25
Phase 1 voice finally decodes** after the IMBE channel-convention and LDU
voice-frame-offset fixes (#574, #578); **TETRA** gains real ETSI training
sequences, a corrected control-channel sync layer with auto-learned colour
code, and soft-decision SB-burst FEC (#569, #571, #573); and a shared
**voice-recording boundary** controller tightly bounds every call by hangtime
and talkgroup (#579). On the operator side, the web **Config Builder** reaches
dual-editor parity with the TUI (#570–#582), the **spectrum** panel gains a
hover readout and dual-pager DDC (#577), and a two-page **Getting Started**
guide lands for non-technical users (#581).

### Added

- **Universal voice recording boundaries — hangtime + per-transmission
  splitting + talkgroup gating** (applies to every voice protocol: FM, DMR,
  P25 Phase 1/2). A new shared boundary controller in the composer ends a call
  promptly once voice stops (configurable `trunking.voice_hangtime_ms`, default
  3.5 s) instead of waiting out the 30 s engine watchdog, so recordings are
  tightly bounded to the actual transmission. `trunking.voice_call_grouping`
  selects `"transmission"` (default — one WAV per over, rolled at each
  end-of-transmission boundary) or `"conversation"` (consecutive same-talkgroup
  overs in one file). On shared voice frequencies, audio from a *different*
  talkgroup is no longer appended to the wrong recording: the P25 Phase 1 chain
  gates each LDU on its decoded Link Control talkgroup and ends the call when
  another talkgroup takes the channel. Recording filenames now carry the RF
  voice-channel frequency (`<stamp>_freq<Hz>_src<src>…`).
- **Plots hub** (`/plots`) — one tabbed home for the per-channel signal
  scopes (Constellation, Symbol scope, Eye diagram, Tuning, Histogram),
  mirroring OP25's Plots tabs (#557 follow-up). The chosen sub-tab is
  reflected in the URL (`/plots/<tab>`); the individual routes still work
  for deep links, and the wideband Spectrum waterfall stays its own tab.
  This replaces the five separate scope entries in the nav with one.
- **Symbol histogram panel** (`/histogram`) — the recovered-symbol
  distribution plus a derived signal-quality readout (#557 follow-up). A
  scrambled P25 channel spreads evenly, so each of the four bins should
  sit near 25%; a **Balance** meter flags a skewed (collapsed-eye)
  distribution, and for C4FM an **SNR (MER)** estimate is derived from the
  soft-level separation vs within-level spread. Computed client-side off
  the existing symbol stream.
- **Tuning panel** (`/tuning`) — live receiver-state meters, GopherTrunk's
  take on OP25's Mixer / Tuner (FLL) tabs (#557 follow-up). Trends the
  demod's residual carrier-frequency-offset estimate (should converge to
  0 Hz on lock) and surfaces AGC level/target, symbol-clock μ/sps and (on
  CQPSK) the equalizer's CMA-error convergence proxy — all read live from
  the production receiver and carried on the existing symbol stream.
- **Eye diagram panel** (`/eye`) — GopherTrunk's take on OP25's datascope
  (#557 follow-up). The daemon's C4FM receiver gains an oversampled,
  AGC-scaled eye tap; the panel folds it over the symbol period and
  overlays the windows so the four-level eye is visible. A healthy channel
  shows four open bands with clear gaps at the decision instant; a closed
  eye flags symbol-timing or SNR trouble. C4FM only (CQPSK's quality view
  is the constellation).
- **True symbol constellation** on the Constellation panel (#557 follow-up).
  The panel gains a **View** toggle: **Symbols** (new default) plots the
  receiver's actual symbol-decision points — for **P25 CQPSK/LSM** a real
  complex constellation that forms four tight clusters on the ±45°/±135°
  diagonals on a clean signal and smears to an X as the eye closes; for
  **P25 C4FM** the four recovered soft levels on the real axis (its open
  4-level eye remains the Symbol scope's job). Amber rings mark the ideal
  cluster centres. The previous wideband-IQ scatter is still available as
  **Vector scope (raw IQ)** for identifying unknown signals. The symbols
  stream reuses the live receiver (`WS /api/v1/diag/symbols`), so it shows
  exactly what the production demod sees.
- **Web Config Builder — dual-editor parity with the TUI** (#570, #572, #576,
  #580, #582). The browser-based Config Builder gains the editor primitives it
  was missing (ListEditor, AdvancedJSON, Fieldset, HzField), a shared
  HTTP-free config core with whole-file marshal/write and per-section
  validation, and backend gap-fill (multi-error reporting, comment-preserving
  merge, file management, RadioReference name lookup). A dual-editor
  schema-drift test now fails CI if any config field is editable in one editor
  but not the other, so the web and TUI builders stay in lockstep.
- **Two-page Getting Started guide** (#581) — a non-technical walkthrough
  (`/getting-started-setup.html`) that takes a new user from download to a
  running scan, featuring the Config Builder, plus refreshed interfaces and
  source-section help sourced from the shared field registry.
- **Spectrum hover readout + dual-pager DDC** (#577). The wideband Spectrum
  waterfall now shows a live frequency/power readout under the cursor, the
  paging DDC can run two channels at once, and decoded pages carry a
  human-readable pager-type label.

### Fixed

- **TETRA control channel would not lock on real signals** (#569, #571, #573).
  The SB-burst lock chain used placeholder sync constants instead of the real
  ETSI training sequences, the control-channel sync layer mis-framed bursts,
  and the FEC was hard-decision only. The decoder now uses the ETSI normal/
  synchronisation training sequences, a corrected sync layer that auto-learns
  the colour code, and soft-decision FEC for the SB-burst, so a production
  144 kHz / 8 sps TETRA control channel locks.

- **P25 Phase 1 voice still garbled after the IMBE channel-decode fix —
  wrong LDU voice-frame positions** (#489 follow-up). With the channel
  decoder corrected, real-air voice was still noise: the LDU1/LDU2 field
  layout in `ldu.go` placed a Link Control block between voice frames u_0 and
  u_1 (`u0, LC1, u1, LC2, …`), but real P25 (per szechyjs/dsd `p25p1_ldu1.c`,
  which reads IMBE frames 1 and 2 back-to-back) is `u0, u1, LC1, u2, LC2, …,
  u7, LSD, u8`. This shifted voice subframes u_1..u_7 by one 40-bit block, so
  only u_0 and u_8 landed on the right bits and the other seven decoded to
  random pitch. `lduVoiceOffsets`, `lduLCESBlockOffsets`, and
  `lduLSDBlockOffsets` are corrected to the real layout (also repairing
  voice-channel Link Control / Encryption Sync / talker-alias metadata, which
  read the same tables). The pre-existing layout test had the DSD order
  inverted and is fixed; a new independent fixture
  (`ldu_realair_test.go`), built from the mbelib/DSD reference with voice
  frames at hard-coded canonical positions, now guards the layout end-to-end.
- **P25 Phase 1 voice decoded to garbled noise** (#489). The IMBE 4400
  channel decoder was self-consistent (its own encode/decode round-tripped)
  but did not match the on-air convention real P25 transmitters use, so every
  recovered voice frame was effectively random — audible as warbling noise.
  Three coupled faults, all invisible to the synthetic round-trip tests and
  surfacing only on real signals: (1) each Golay/Hamming vector's channel bits
  were read in reversed column order; (2) the §7.4 PRBS descrambler took its
  seed from the wrong end of u_0 and applied the keystream in reversed order;
  and (3) the per-vector FEC used `internal/radio/framing`'s Golay(24,12),
  which is a *different* code from the P25 IMBE Golay(23,12,7) and corrupted
  clean codewords. The IMBE path now uses a P25-faithful Golay(23,12,7) +
  Hamming(15,11,3) (transcribed from the mbelib/DSD reference) with the
  correct column order, descrambler seed (taken from the Golay-corrected u_0,
  matching mbelib's `eccC0`-before-`demodulate` order), and keystream
  direction. A real-air-faithful reference-vector test
  (`internal/voice/imbe/p25fec_refvec_test.go`) now pins the decode against
  mbelib/DSD-derived on-air frames, closing the long-standing "no real P25
  voice fixture" gap.

### Changed

- **Constellation & Symbol scope tuning refinements** (#557 follow-up). The
  Symbol scope now shows the tuned frequency as soon as an SDR is selected,
  instead of staying blank until symbols decode. Both panels gain precise
  channel entry: the **kHz** offset field takes 1 Hz resolution (so 6.25 /
  12.5 kHz channel grids land exactly) plus an absolute **MHz** frequency
  field that stays in sync. The Constellation plot is now a responsive square
  that fills the panel column (up to 880 px, drawn at device-pixel ratio for
  crispness) instead of a fixed thumbnail, so it renders as large as OP25's,
  and gains an adjustable **Zoom** control (up to 8×; dots scale with both
  zoom and plot size); its auto-scale now targets the ~95th-percentile radius
  so a stray outlier no longer shrinks the cloud.
- **Warn when message decoders are configured without storage** (#568). A
  decoder that produces messages (paging, MDC, DSC, …) but has no storage
  backend configured silently dropped everything; the daemon now logs a
  startup warning so the misconfiguration is visible.

## [v0.3.5] — 2026-06-07

Site/system **hunting** grows up — `gophertrunk hunt` turns from a one-shot
capture mapper into a live, daemon-integrated discovery engine driven from the
CLI, the TUI, and a web panel with a REST cockpit (#549–#558) — alongside a
live **Symbol scope** oscilloscope (#563) and a much-improved
**Constellation** panel with a server-side frequency-offset view (#559). On
the SDR side, `soapyremote` finally streams reliably (flow-control ACKs,
#545), wideband sources can run up to 20 MHz (#560), and a per-device
`iq_invert` lets spectrum-inverted front-ends lock TETRA (#562).

### Added

- **Site/system hunting — live, daemon-integrated discovery of undocumented
  trunked systems** (#549–#558). `gophertrunk hunt` now does far more than map
  a pre-recorded capture: a live spectrum-sweep discovery engine scans for
  control channels off a live SDR, with a CLI live mode driving it (#552); a
  daemon-integrated hunt manager acquires a spare SDR — else borrows one from
  the pool — to run the sweep inside the running daemon (#554); and the run is
  surfaced through TUI + web-console panels (#556) backed by a REST cockpit
  (#555). Each run honours a requested SDR serial (#558), exports by run id
  with a bounded run history (#558), and can be started straight from the TUI
  panel (#558). Discovery auto-identifies the protocol, accumulates a
  `DiscoveredSystem` map, and resolves per-protocol **site topology** —
  system id + adjacent sites — for P25 (#551), DMR Tier III, EDACS, Motorola
  Type II, NXDN, and TETRA single-site identity (#558), exporting standardized
  files plus a ready-to-paste RadioReference submission. See
  [`docs/hunt.md`](docs/hunt.md).
- **Symbol scope — live demodulated-symbol oscilloscope (OP25-style "Symbol"
  plot)** (#563). A new web panel (`/symbols`) renders the demodulated symbol
  stream off a live SDR: for **P25 C4FM** it shows the pre-slicer soft
  waveform (~4 noisy bands for a healthy channel, with rails at each decided
  level), and for **P25 CQPSK** the sliced dibit decisions. It reuses the
  **production** DSP — the same down-converter and P25 Phase 1 receiver the
  live decoder uses, run as a *parallel* decode on the iqtap broker so
  production control-channel decode is never touched — exposed through the
  receiver's existing soft/dibit taps. The panel shares the Constellation
  panel's offset / Hold / follow-active-call controls, so you can dial the
  scope onto a locked control/voice channel and lift it clear of the SDR
  centre DC spike. Backed by a new
  `WS /api/v1/diag/symbols?device=&proto=&offset=` endpoint and the
  `internal/scanner/symbolscope` engine. The offline **SigLab** analyzer gains
  the matching view: a capture run with `collect IQ diag` + `capture IQ` now
  carries an aligned symbol series on its `IQTaps`, rendered by a new SigLab
  Symbol-scope viz alongside the eye diagram. TETRA and the rest of the C4FM
  family (DMR/NXDN/YSF/D-STAR) — and a soft waveform for them — follow as
  per-receiver soft taps ship. See [`docs/symbol-scope.md`](docs/symbol-scope.md).
- **Constellation panel — frequency-offset view + cleaner render (issue
  #557)** (#559). A centre-tuned constellation is dominated by the SDR's DC
  spike (the DDC's residual carrier leakage at 0 Hz), which sits on top of any
  signal in the middle of the band and reduces the plot to one fat blob. The
  panel now offers an **Offset** control that mixes an off-centre control or
  voice channel down to baseband *server-side, before decimation* (a new
  `offset` parameter on `WS /api/v1/diag/iq`), pulling its symbols out from
  under the spike — the same approach OP25 takes. With **Hold** off the
  offset automatically follows the newest active call on the selected SDR
  (the "last locked channel"); Hold pins it. Decimation now box-averages
  each stride window as a crude anti-alias low-pass, and the render gains an
  additive scatter in GopherTrunk's sky-blue accent (distinct from OP25's
  phosphor green) with labelled ±1 axes, a **DC-block**
  (subtract the rolling mean), and an **Auto-scale** that fills the unit
  circle.
- **`soapyremote`: free-form device-args config block (issue #542)** (#546). A
  `sdr.soapy_remote.device_args` map passes arbitrary key/value pairs straight
  to SoapyRemote's device factory, so a remote front-end that needs
  driver-specific arguments (antenna path, reference clock, channel) can be
  configured without a code change.
- **`ccdecoder`: per-device spectrum-inversion (`iq_invert`) option** (#562).
  A new per-device `iq_invert` flips I/Q at the source so a spectrum-inverted
  front-end (R828D / RTL-SDR Blog V4) locks TETRA and the other control
  channels; shipped with a production-rate (144 kHz / 8 sps) TETRA
  control-channel lock test (#561, #553).

### Changed

- **`sdr.sample_rate` config ceiling raised to 20 MHz** (#560) for wideband
  sources (HackRF, Airspy, or a SoapyRemote-fronted USRP / LimeSDR) that can
  feed a wider span than the previous cap allowed.

### Fixed

- **`soapyremote`: send stream flow-control ACKs so RX actually streams (issue
  #542)** (#545). SoapyRemote's data stream is flow-controlled; without the
  periodic ACKs the server throttled itself to a stop after the initial burst,
  so the tuner appeared to connect but delivered no samples.
- **Drive the IQ pump for single-channel decoders on dedicated dongles (issue
  #547)** (#548). A single-channel decoder bound to its own dongle was not
  pumping IQ through the channelizer, so a dedicated-dongle conventional /
  single-system setup never produced samples; the pump now runs on that path.

## [v0.3.4] — 2026-06-06

High-bit-depth **SoapyRemote** network SDRs and a first-class raw-IQ
**capture** toolchain land (#540, #541), plus a fast algebraic BCH(63,16) NID
decoder that clears the P25 decode-lag (#492) and a batch of RTL-SDR R82xx /
R828D gain and PLL fixes.

### Added

- **SoapySDRServer remote SDRs — high-bit-depth network streaming + control
  from professional hardware (issue #536)** (#541). A new pure-Go (zero-CGO)
  `soapyremote` SDR backend connects to a remote `SoapySDRServer` (from
  pothosware/SoapyRemote) and mounts it as a virtual tuner alongside local
  USB dongles and `rtl_tcp` endpoints. Unlike `rtl_tcp`'s hardcoded 8-bit
  stream, it carries the full dynamic range of high-end radios — USRP,
  LimeSDR, bladeRF, HackRF, Airspy, RTL-SDR, SDRplay — as 16-bit (`CS16`) or
  32-bit float (`CF32`) IQ, with native frequency / sample-rate / gain
  control over SoapyRemote's RPC protocol. Configure under `sdr.soapy_remote`
  (addr/driver/serial/role/format/gain/…); the IQ stream uses the in-order
  TCP transport. Chosen over the originally-proposed VITA 49.2 (VRT) because
  SoapyRemote reaches the same professional hardware with a real,
  interoperable control plane and a single maintained server binary.
- **`gophertrunk capture` — record raw IQ off a live SDR to a `.cfile`**
  (#540). A first-class subcommand that opens a dongle directly (no daemon),
  records the requested number of seconds of raw IQ to a GNU Radio cfile
  (interleaved little-endian float32) or rtl_sdr-native `u8`, and writes a
  siglab `.metadata.json` sidecar so the capture is a drop-in fixture for
  `replay` / `analyze` / `test` and the `samples/` acceptance harness:
  `gophertrunk capture -freq 460000000 -sample-rate 2400000 -seconds 30
  -protocol p25 -out cc.cfile` (`gophertrunk capture -list` enumerates
  SDRs). Complements the daemon's existing `--iq-capture` diagnostic,
  which taps a control SDR already in the running pool.
- **Capture-and-export from the SigLab web console** (#540). A new "Capture
  from tuner" control on the Captures panel records a fixed-length raw-IQ
  capture off a live tuner through the daemon, stages it for immediate
  analysis, and offers the raw `.cfile` as a browser download. Backed by
  new HTTP routes `GET /api/v1/siglab/capture/devices`,
  `POST /api/v1/siglab/capture`, and
  `GET /api/v1/siglab/captures/{id}/download`. The routes return 503 when
  the console is offline (`siglab serve`) or the daemon has no SDR, so a
  build without a tuner doesn't pretend it can record.
- **DMR Tier II Voice LC Header FEC verified against MMDVM + off-air
  diagnostics** (#539). The Tier II Voice LC Header decode path is now
  cross-checked against MMDVM's reference FEC and gains off-air diagnostics so
  a failing real-capture header reports where in the BPTC / RS chain it broke.

### Fixed

- **framing: fast algebraic BCH(63,16) NID decoder clears the P25 decode lag
  (issue #492)** (#534, #537). The NID decode is replaced with an algebraic
  Berlekamp–Massey / Chien BCH(63,16) decoder, removing the per-frame latency
  that was starving the P25 control-channel decoder.
- **rtlsdr: fix inverted mixer-AGC bit and missing VGA in R82xx
  `SetGainMode`** (#535). The R82xx gain-mode path inverted the mixer-AGC
  control bit and never set the VGA, leaving manual-gain dongles deaf; both
  are corrected.
- **rtlsdr: use a VCO power reference of 1 for R828D (Blog V4) PLL fine-tune**
  (#538). The R828D / RTL-SDR Blog V4 PLL fine-tune used the wrong VCO power
  reference, hurting fine-tune accuracy on that tuner.
- **`soapyremote`: stream setup now follows SoapyRemote's real TCP handshake,
  fixing a crash against live `SoapySDRServer` hardware (issue #542)** (#543).
  The TCP stream setup was a single-reply, single-socket guess; real
  SoapyRemote is a two-phase, two-socket exchange (the server replies with the
  data port, accepts both a stream **and** a status socket, then replies with
  the integer stream id). The old code misread the first reply (`setup stream
  port: short rpc response`), which kicked the daemon into a reconnect storm
  that could segfault the remote UHD/USRP server. Setup now opens both sockets,
  reads the stream id as an int, and allows a longer deadline for cold high-end
  devices that spend seconds compiling their RFNoC graph. Verified against the
  upstream source; smoke-test against live hardware before relying on it.
- **`soapyremote`: a manual `gain` now applies on front-ends without AGC
  (issue #542)** (#543). Setting a numeric gain first disabled automatic gain
  control; on radios with no AGC at all (e.g. a USRP TwinRX) that call fails
  with `set_rx_agc() is not supported on this radio` and used to abort the
  whole gain set, leaving the device at its default. Disabling AGC is now
  best-effort, so the manual gain value is still applied.

## [v0.3.3] — 2026-06-05

The P25 CQPSK **linear path** now decodes C4FM — a T/2 fractionally-spaced
equalizer (#532, #492) plus a multipath-gated carrier seed (#529) — and
**SigLab** grows a standalone web SPA over an offline HTTP API (#530). Plus
RTL-SDR Blog V4 detection diagnostics (#528) and a DMR Tier II BPTC/RS
bit-layout fix (#527).

### Added

- **SigLab: standalone web SPA + offline HTTP API** (#530). `siglab serve`
  exposes the offline signal-analysis engine over HTTP and ships a standalone
  Signal Lab single-page app with multi-capture visualization, backed by a new
  in-memory decode path and decimated-IQ taps so a capture can be analysed
  without writing intermediate files.
- **RTL-SDR Blog V4 detection diagnostics + manual override (issue #264)**
  (#528). The tuner-detection path now reports why it did (or didn't) classify
  a dongle as a Blog V4, with a manual override for the ambiguous R828D case.
- **Docs: decoder live-capture requirements summary** (#526). A new summary of
  what each decoder needs from a live capture (sample rate, span, SNR) to lock.
  See [`docs/decoder-capture-needs.md`](docs/decoder-capture-needs.md).

### Fixed

- **DMR: BPTC/RS bit layout corrected so real Tier II Voice LC Headers decode**
  (#527). The BPTC(196,96) + RS(12,9,4) bit ordering didn't match on-air Tier
  II Voice LC Headers, so real captures failed FEC; the layout now matches
  MMDVM and decodes live headers.
- **p25/cqpsk: T/2 fractionally-spaced equalizer so the linear path decodes
  C4FM (issue #492)** (#532). A symbol-spaced equalizer can't correct the
  timing error a C4FM signal carries on the linear (CQPSK) path; the new T/2
  fractionally-spaced equalizer does, so the linear demodulator recovers C4FM.
- **p25/cqpsk: gate the carrier seed on multipath; un-skip the #492 repro**
  (#529). The coarse carrier seed only helps under multipath, so it is now
  gated on a multipath estimate (it was biasing clean-signal locks), and the
  #492 reproduction test is un-skipped.

## [v0.3.2] — 2026-06-04

DMR grows up — multi-slot, Tier III band-plan voice, and license-free
direct mode — and a new offline signal toolkit (`siglab`) lands. The DMR
Tier III control channel now resolves voice grants through a configurable
LCN→frequency band plan (#510) and follows both TDMA timeslots of a
carrier as concurrent, separately-recorded calls (#512, #513), backed by
a stride-aware 2-slot voice decoder (#514), embedded Link Control
timeslot→talkgroup labelling (#515), opt-in composer wiring (#516), and
per-slot metrics / active-call views (#517). DMR Tier I (PMR446 simplex
direct mode) decodes too (#523), and `replay` now runs DMR Tier III / II
captures offline with a `-conjugate` flag for spectrum-inverted
front-ends (#518). The headline addition is **siglab** (#519–#523): a
protocol-agnostic offline replay / test / analysis toolkit that drives
all 14 protocols through the production decode pipelines —
`gen` / `test` / `analyze` / `replay` / `identify` subcommands, a
standalone TUI, structured exporters, synthesis fixtures for every
protocol, per-protocol FEC-outcome tallies, and an auto-detecting signal
identifier. On the P25 side, #524 pins the CQPSK equaliser's centre-tap
phase so the constant-modulus taps stop random-walking into a false
carrier offset.

### Added

- **Offline DMR decode in `gophertrunk replay`.** The `replay` subcommand
  now decodes DMR Tier III / Tier II captures, not just P25 Phase 1: pass
  `-protocol dmr-tier3` (or `dmr-tier2`) to run a raw IQ file through the
  same production `dmr/receiver` + `tier3`/`tier2` control-channel chain
  the daemon uses, printing the locked color code / system ID. A new
  `-conjugate` flag negates Q **before** channelization to decode a
  spectrum-inverted / I-Q-swapped front-end (the RTL-SDR Blog V4 / R828D
  "are I and Q reversed?" case, issue #264) — applied at the source so an
  off-DC channel is no longer pulled from the mirror offset, which the
  post-channelization dual-polarity burst decode cannot recover on its
  own. Combined with `-tune-hz` / `-auto-tune` this makes a captured
  `.cfile` a reproducible DMR test fixture and the primary tool for
  confirming whether a dongle is actually receiving the intended signal.
- **Per-timeslot observability for DMR calls.** A DMR carrier's two
  concurrent calls are now distinguishable in the live views and
  metrics: the TUI active-call Flags column shows `TS1` / `TS2`
  (alongside `E` / `!`), the web active-call detail surfaces a
  Timeslot field, and a new
  `gophertrunk_dmr_voice_calls_total{system,timeslot}` Prometheus
  counter splits DMR voice starts by slot so an operator can spot a
  slot that never carries traffic (a routing/decode gap). Non-slotted
  protocols are unaffected (no slot shown, counter not touched).
- **DMR 2-slot interleaved voice wired into the composer (opt-in).** The
  interleaved decoder + embedded-LC labelling from the previous changes
  are now reachable end-to-end on the production voice path behind a new
  per-system `dmr_interleaved_voice: true`. When set, the DMR Tier III
  control channel tags its voice grants (`Grant.DMRInterleavedVoice`),
  and the composer runs `voice.NewInterleavedDecoder` and routes each
  call to its timeslot with a `slotRouter` — it keeps only the
  superframes whose embedded Link Control names the grant's talkgroup,
  binding that slot's phase so subsequent LC-less superframes still
  route correctly. Defaults off (untouched configs keep the single-slot
  decoder). Verified end-to-end against synthetic modulated 2-slot IQ
  (one talkgroup per slot → only the granted talkgroup's audio reaches
  the recorder). A skip-gated `-tags integration` harness
  (`GOPHERTRUNK_DMR_2SLOT_CFILE`) is the place to validate the on-air
  constants against a real capture before promoting it to the default —
  see [docs/status.md](docs/status.md) and `config.example.yaml`.
- **DMR embedded Link Control decode → per-timeslot talkgroup labelling.**
  On a BS-sourced carrier both timeslots use the identical burst-A voice
  sync, so the sync alone cannot say which slot (and which talkgroup) a
  superframe belongs to. The voice decoder now reassembles the embedded
  Link Control carried by the sync field of bursts B–E — EMB split →
  the new variable `framing` BPTC(128,72) (Hamming(16,11,4) rows + a
  5-bit CRC) → the existing `dmr.FLC` parser — and, on a clean CRC,
  surfaces the call's talkgroup + source on `VoiceSuperframe.LC`.
  Combined with the interleaved decoder's `Phase`, that lets a consumer
  bind each timeslot to a concrete talkgroup. New FEC primitives
  (`framing.HammingEncode/Decode16_11`, `framing.Encode/DecodeEmbeddedLC`,
  `dmr.SplitEmbeddedField` / `dmr.ReassembleEmbeddedLC`) are round-trip
  + single-error-correction tested. The exact ETSI embedded-signalling
  de-interleave order, EMB QR(16,7) FEC, and 5-bit CRC polynomial are
  internally consistent but still pending a real-capture cross-check, so
  the path stays opt-in at the library level — see
  [docs/status.md](docs/status.md).
- **DMR 2-slot interleaved voice decoder.** The DMR voice superframe
  decoder previously assumed a single-slot stream — bursts A–F at a
  contiguous 132-dibit cadence — which only holds for synthetic
  single-slot vectors. A real DMR carrier is 2-slot TDMA: the two
  timeslots' bursts interleave, so a call's own bursts are 264 dibits
  apart. New `voice.NewInterleavedDecoder` (stride 2) handles that — it
  locks each slot's burst A on its own voice sync, gathers that slot's
  B–F by striding over the interleaved other-slot burst, and emits one
  superframe per slot, told apart by the new `VoiceSuperframe.Phase`
  field. `NewDecoder` (stride 1) is unchanged for single-slot streams.
  The exact same-slot cadence on live BS-sourced air (CACH/guard
  handling) still needs a real IQ capture before the interleaved path
  replaces the single-slot decoder on the production composer, so it
  stays opt-in at the library level for now — see
  [docs/status.md](docs/status.md).
- **DMR timeslot is now a first-class call attribute (TS1/TS2).** A DMR
  Tier III carrier interleaves two independent calls — one per TDMA
  timeslot — but the slot was parsed from the grant CSBK and then
  thrown away, so the two calls could not be told apart downstream. The
  grant now carries a 1-based `Timeslot` (0 = not applicable, 1 = TS1,
  2 = TS2), mapped from the CSBK's slot bit on both the standard and
  vendor (Capacity Plus / Connect Plus) grant paths, and surfaced
  through the JSON/SSE API, the gRPC `Grant` message, and the web DTO.
  This is the foundation for separating concurrent same-carrier calls;
  engine/recorder routing and per-slot voice decode land in follow-ups.
- **DMR timeslot routing: TS1 + TS2 are now followed as concurrent
  calls.** Building on the grant attribute above, the trunking engine
  treats `(frequency, timeslot)` as the call identity: a TS2 grant on a
  carrier already running a TS1 call is no longer folded into it by the
  duplicate-grant guard (which previously matched on talkgroup +
  frequency only), so both slots bind their own voice tap / `role: voice`
  SDR and run simultaneously. Each slot is recorded as a distinct WAV
  (`…_ts1.wav` / `…_ts2.wav`, so same-talkgroup slots no longer collide
  on disk), persisted to the call log's new `timeslot` column (added by
  an idempotent migration on existing databases), and surfaced through
  the REST/SSE/gRPC call-history APIs and the web DTO. Following both
  slots of one carrier at once requires at least two voice taps/devices
  that cover the frequency — see
  [docs/hardware.md](docs/hardware.md).

- **DMR Tier III band plan → T3 voice on the wideband dongle.** A
  Tier III voice-grant CSBK references its traffic channel by a 7-bit
  Logical Channel Number (LCN), not an absolute frequency, so the
  decoder needs an LCN→frequency map to follow a call. That resolver
  was never wired from config — both the wideband (`widebandt2`) and
  dedicated-dongle (`ccdecoder`) decode paths built the Tier III
  `ControlChannel` with a nil resolver, so every T3 voice grant was
  dropped with `decode.error stage=no-bandplan` before it reached the
  voice pool. New per-system `dmr_band_plan` config (`linear`
  base/spacing/offset grid **or** an explicit `table` of `{lcn,
  freq_hz}`) is converted to a `tier3.Resolver` and threaded into both
  paths via `tier3.ResolverFromPlan`. Resolved grants are served by the
  existing virtual voice pool (`voice_taps` DDC taps on the wideband
  dongle) or a physical `role: voice` SDR. A `protocol: dmr` system with
  no band plan warns at start-up and keeps decoding the control channel.
  See [`docs/hardware.md`](docs/hardware.md) and `config.example.yaml`.

- **`siglab` — an offline signal replay / test / analysis toolkit**
  (#519–#523). A new protocol-agnostic engine (`internal/siglab`) drives
  any of the 14 protocols GopherTrunk decodes through the same production
  `ccdecoder` pipelines the daemon uses, collecting a structured `Result`
  with exporters and a metadata-driven acceptance harness. It is surfaced
  through five `gophertrunk` subcommands and a standalone (daemon-free)
  Bubbletea TUI:
  - `replay` now routes every protocol — not just the three native
    deep-diagnostic paths (`p25p1`, `dmr-tier3`, `dmr-tier2`) — through
    the shared engine, so `replay -protocol <any>` covers all protocols
    while preserving the P25/DMR receiver-state + soft-eye
    instrumentation.
  - `analyze` decodes a capture and exports a structured signal-quality
    report (`text` / `json` / `jsonl` / `yaml` / `csv` / `csv-events`).
  - `gen` synthesises a test capture + metadata sidecar for a protocol
    with impairment knobs (SNR, carrier offset, DC, I/Q imbalance);
    `test` decodes a capture and grades it against the sidecar's
    acceptance criteria, exiting 0/1 for CI gating. Synthesis fixtures
    now cover every protocol (P25 Phase 1/2, DMR Tier I/II/III, NXDN,
    dPMR, YSF, TETRA, EDACS, Motorola Type II, LTR, MPT 1327, D-STAR).
  - `identify` auto-detects the protocol in a capture — it scans a
    bounded prefix of each registered protocol and scores lock + frame
    sync-cadence + FEC evidence, then runs and renders the full analysis
    of the winner (low-confidence results are flagged inconclusive rather
    than asserted).
  - Per-protocol **deep analysis**: a symbol histogram, a sync-correlation
    landscape against each protocol's own sync word(s), and FEC-outcome
    tallies (clean / corrected / uncorrectable, or CRC pass/fail) — DMR
    slot-type Hamming, EDACS BCH(40,28,2), Motorola BCH(64,16,11),
    D-STAR header CRC-16, NXDN LICH + CAC Viterbi, P25 Phase 2 ISCH
    Golay + MAC trellis, and TETRA SCH/HD RCPC Viterbi.

  The hard-won P25/DMR replay diagnostics that previously lived as
  text-only code in `cmd/` are now consolidated in the engine, so they
  are structured and exportable (`analyze -out-format json|yaml|csv`),
  not just stderr text. See [`samples/README.md`](samples/README.md) for
  the toolkit walkthrough and the unified metadata schema.
- **DMR Tier I (license-free direct mode).** GopherTrunk now decodes DMR
  Tier I — the PMR446 / simplex direct-mode tier. Tier I is wire-identical
  to conventional Tier II (132-dibit burst, BPTC(196,96) + RS(12,9,4)
  Voice LC Header, slot-type Hamming); only the direct-mode sync words and
  the protocol tag differ, so the Tier II conventional channel is
  parameterised by sync word + protocol tag rather than duplicated. The
  new `dmr-tier1` protocol restricts to the four ETSI direct-mode syncs
  (DM-Voice/Data TS1/TS2) so it won't false-lock on base-station traffic,
  and is wired through trunking config, the `ccdecoder` factory, wideband
  validation, and the voice recorder/composer (#523).

### Fixed

- **P25 CQPSK equaliser centre-tap phase pinned** (#524, #492) — the
  constant-modulus equaliser's cost is invariant to a global rotation of
  its tap vector, so the taps random-walked in phase along that null. The
  drift looked like a frequency offset to the downstream Costas loop,
  which integrated it. The centre tap is now anchored to the positive real
  axis after each update, removing the ambiguity without changing `|y|` and
  stabilising the equaliser output phase. A new skip-gated
  `TestCQPSKDemodRecoversFSWWithMultipathAndOffset` reproduces the
  near-spectral-null simulcast case that biases the raw-IQ lag-1 coarse
  seed into a spurious offset; it becomes the regression guard once the
  robust seed fix is validated against a real capture.

## [v0.3.1] — 2026-06-03

RTL-SDR Blog V4 reception finally works and the issue #402 live-decode
push lands its structural fix. #506 cures V4 deafness (the V4 runs a
28.8 MHz crystal and a switched HF/VHF/UHF input bank the stock driver
never handled), #501 opens the WinUSB child interface of composite
(usbccgp) dongles on Windows, and #499 decodes spectrum-inverted DMR
bursts on the R828D. On the #402 front, #507 decouples live IQ ingest
from decode (a forwarder goroutine + a deeper bounded decode queue) and
#508 pools the queued buffers to fix the aliasing that introduced, while
#496 surfaces ADC clipping and #505 stops the driver shedding live IQ.
#497/#503 add CQPSK carrier recovery so a real tuner offset no longer
kills control-channel lock, #498 corrects the P25 Phase 1 LDU
voice-frame interleaving, and #502 adds a diagnostic banner plus verbose
error reporting across every surface. #504 bumps the Go toolchain to
1.25.11 to clear two stdlib advisories.

### Added

- **Diagnostic banner + verbose error reporting across all surfaces**
  (#502) — a new `internal/diag` package prepends a banner (build
  version, OS / kernel, host specs, detected dongles) to every error
  surface and offers a full verbose trace (unwrapped `%w` chain + a
  goroutine stack dump). CLI / launcher error exits route through a
  shared reporter (banner + concise error, then the trace on a verbose
  build or on demand on a TTY); the daemon emits a one-time banner to the
  log at start-up. New top-level `diagnostics.verbose_errors`
  (overridable by `-verbose-errors` / `GOPHERTRUNK_VERBOSE_ERRORS`); the
  HTTP API attaches the banner to the JSON error envelope when enabled
  and exposes `GET /api/v1/diag/banner`; gRPC interceptors decorate
  failing RPCs (config flag or `gophertrunk-verbose` metadata); the web
  `ErrorBoundary` surfaces the diag block in a collapsible panel.
- **ADC-clipping detection** (#496, #402) — a hot, strong-signal site can
  pin the 8-bit RTL ADC rail and shred TSBK CRC while the RMS
  `iq_power_dbfs` gauge averages the peak clipping away. The `ccdecoder`
  now counts rail-pinned IQ samples in the existing power window (no
  extra pass) and exposes an `iq_clip_ratio` gauge plus a throttled WARN
  advising to *reduce* gain / add attenuation; the startup low-gain hint
  is caveated so it no longer points operators the wrong way on an
  overloaded front end.
- **`cchunt.failed` now explains *why*** (#500) — the control-channel
  hunter only ever reported the symptom (retuned everywhere, no lock).
  It now carries the control SDR's live IQ health (dBFS power, DC-bin
  ratio, clip ratio — the #402 signals) with a one-line diagnosis on the
  `cchunt.failed` event payload and a new WARN line; when the decoder saw
  no IQ at all, that absence becomes the diagnosis (check `sdr list
  --probe` / `sdr doctor` / antenna).

### Changed

- **Go toolchain bumped 1.25.10 → 1.25.11** (#504) — clears two stdlib
  advisories `govulncheck` flags (`GO-2026-5037` crypto/x509,
  `GO-2026-5039` net/textproto); both are toolchain-version issues fixed
  only by building against the patched standard library. `go.mod` and the
  `setup-go` version across CI / release / installer workflows updated.
- **Live IQ ingest is decoupled from decode** (#507, #402) — the
  control-channel decoder previously decoded inline on the same goroutine
  that drained the SDR's delivery channel, so any stall (pipeline
  rebuild, GC pause, host contention) made the driver silently drop
  real-time IQ and splice the C4FM stream — the live-fails / replay-green
  signature. A lightweight forwarder now drains the SDR channel into a
  larger bounded decode queue, so a transient stall backs up instead of
  dropping RF. New `ccdecoder_decode_overruns_total` (distinct from
  `sdr_iq_underruns_total`) makes a CPU/host overload provable.
- **Queued IQ buffers are pooled; power/clip/DC observed on the
  forwarder** (#508, #402) — the deep decode queue from #507 could hold
  more driver buffers than the #489 reuse ring allows in flight, so a
  recycled ring slot could corrupt IQ already queued for decode. The
  forwarder now copies each chunk into a pooled, decoder-owned buffer
  before queueing and releases the driver slot immediately, restoring the
  ring invariant; IQ power / clip / DC observation moves onto the
  forwarder so the gauges reflect every chunk the SDR delivered,
  including those dropped at the queue under overload.

### Fixed

- **RTL-SDR Blog V4 deafness** (#506, #264) — the V4 received only noise
  (a raw capture was pure complex white noise across the band), so the
  earlier "color code changes constantly" was the decoder false-locking
  on noise. Two V4-specific gaps versus the rtlsdr-blog librtlsdr fork:
  the V4 runs a **28.8 MHz** reference crystal (PR #266 had keyed every
  R828D to 16 MHz by chip type, mis-tuning every V4 LO by ~1.8×), and the
  V4's switched HF/VHF/UHF input bank was never routed (stock R828D init
  leaves both Cable-1 and Air-In off, so no RF reaches the tuner). The
  fix detects the V4 from its USB strings and, gated entirely on that,
  restores the crystal and ports the fork's per-band input switching,
  notch windows, GPIO5 upconverter relay, and HF tracking-filter bypass —
  R820T2 / non-V4 R828D paths are byte-for-byte unchanged.
- **WinUSB composite (usbccgp) dongles on Windows** (#501) — a composite
  RTL-SDR (e.g. the V4) presents its parent bound to `usbccgp` and the
  real SDR driver on the Interface 0 (`&MI_00`) child node that Zadig
  binds to WinUSB. GopherTrunk only walked the parent-registered device
  interface, so `Open` initialised the wrong node and `sdr doctor` read
  the parent's `usbccgp` service and reported a false BAD. New
  Windows-only discovery walks the USB device-node tree, matches VID/PID +
  `&MI_00`, and opens / inspects the WinUSB child; the parsing logic is
  factored into platform-independent helpers with table tests.
- **DMR spectrum-inverted (I/Q-reversed) bursts on R828D / V4** (#264) —
  a conjugated IQ stream negates the FM discriminator, flipping the
  slicer by `(dibit + 2) mod 4`; P25 Phase 1 already tolerated this but
  DMR did not, and DMR's sync words are closed under the flip so sync
  alone can't resolve polarity. The Tier II / III adapters now decode
  each matched burst at both polarities and let the slot-type Hamming +
  BPTC + CSBK CRC drop the wrong one — identity is tried first, so clean
  R820T2 streams take exactly the same path as before.
- **CQPSK carrier recovery** (#497, #492) — the CQPSK / LSM path had no
  carrier-frequency recovery, so a residual tuner offset spun the whole
  differential constellation and the Frame Sync Word never correlated
  (the synthetic fixtures injected zero offset, hiding it). A two-stage
  recovery now runs: a one-shot lag-1 (Kay) coarse estimate on the raw IQ
  feeding an NCO, then a decision-free second-order `QPSKCostas` loop that
  tracks slow drift. Replay's `carrier_hz_est` diag now shows the loop
  converging to the tuner offset.
- **CQPSK carrier seed under streaming chunk sizes** (#503, #492) — the
  #497 coarse seed only fired when a single `process()` call carried
  ≥ 2048 samples, but production hands the decoder only ~160–200 complex
  samples per call, so the seed never tripped and the full offset reached
  Gardner. The lag-1 autocorrelation is now accumulated across calls
  until the threshold is met, then seeded once (resetting Costas + CMA,
  which had wound up against the uncorrected signal).
- **P25 Phase 1 LDU voice-frame interleaving offsets** (#498, #489) —
  even after the §7.5 IMBE deinterleaver landed, voice decode stayed
  ~100% uncorrectable because the LDU voice-frame slice offsets were
  wrong: the on-air LDU interleaves an LC/ES block between every voice
  subframe with both LSD blocks between u_6 and u_7, so only u_0 sliced
  correctly. The offset tables are corrected to the real interleaving
  (also fixing LC/ES and LSD extraction), pinned by a new field-sequence
  test.
- **Control-channel SDR shedding live IQ** (#505, #489) — a control SDR
  was dropping 25–48% of live IQ chunks/sec (`consumer can't keep up`),
  corrupting the dibit stream into uncorrectable LDUs / TSBK CRC
  failures: the pure-Go deliver path allocated a fresh ~64 KiB buffer per
  chunk and the consumer channel was only 8 deep. A per-stream reuse ring
  (allocation-free hot path), a `u8→complex64` lookup table (bit-identical
  output), and a deeper (8 → 32) stream channel give the resample loop
  jitter headroom; drop-on-overrun stays real.

## [v0.3.0] — 2026-06-02

The issue #402 live-decode investigation drives this release. #486 fixes
a broker close-race panic and surfaces previously-silent live IQ drops
(the live-fails / replay-green tell), #491 hardens the live
control-channel acquisition path and pins the reverted AFC /
adaptive-slicer experiments so they can't silently return, and #493
fixes live CQPSK control-channel lock (an over-gained Gardner timing loop
that only locked on sample-aligned fixtures). #490 corrects P25 Phase 1
voice decode with the IMBE §7.5 deinterleave, #487 applies PPM correction
to the tuner LO rather than only the resampler (#264), #480 extends log
retention to every decoder table and adds a currently-visible aircraft
endpoint, and #488 surfaces silent recorder / composer misconfigs.

### Added

- **Retention sweep across all decoder log tables** (#480) — the sweeper
  only ever deleted `call_log` rows (+ recording files), so `pager_log`,
  `aprs_log`, `vessel_log`, `dsc_log`, `aircraft_log`, `mdc1200_log`,
  `m17_log`, and `location_log` grew unbounded. A new `LogRowMaxAge` knob
  (driven by `retention.log_days`; zero = disabled) deletes rows older
  than the cutoff from each table via a fixed allow-list of table names
  (no user input in the SQL). `config.example.yaml` + `docs/hardening.md`
  updated.
- **Currently-visible aircraft endpoint** (#480) — `aircraft_log` stores
  one Mode-S message type per row, so the raw log can't answer "what's
  flying right now". `GET /api/v1/adsb/aircraft/current` (`?max_age_s=`,
  default 300, max 3600) coalesces the latest non-empty value of each
  field group (callsign / position / altitude / velocity) per ICAO over a
  horizon, newest-last-seen first.
- **Live IQ-drop telemetry** (#486, #402) — IQ chunks dropped on overrun
  by an SDR backend (the consumer falling behind) were silent, making
  live IQ loss indistinguishable from RF problems. Drops now bump the
  existing `iq_underruns_total` Prometheus counter (labelled by driver +
  serial) and emit a warning throttled to one line per second per device,
  via a process-wide `sdr.SetIQDropObserver` hook the daemon installs at
  start-up. A rising counter during decode confirms a live-path overrun
  (offline replay never drops) and explains downstream TSBK CRC failures.

### Changed

- **iqtap broker primary handoff is now lightly buffered** (#486, #402) —
  the broker's primary IQ channel gained a small (2-chunk) buffer so the
  fan-out goroutine isn't stalled by a momentarily-busy primary consumer
  (the per-chunk copy plus a brief decode hiccup), which previously could
  back up the SDR reaper and force whole-chunk drops. The inner driver's
  buffer still bounds latency, so sustained back-pressure still drops as
  before.
- **RTL-SDR PPM correction now re-tunes the tuner LO** (#487, #264) —
  `Device.SetPPM` only wrote the RTL2832U resampler-ratio registers, so a
  configured `ppm` corrected the sample clock but left the tuner carrier
  offset in the signal (a V4's `ppm: -4` had no visible effect and broke
  digital decode). The R82xx tuner now biases its reference crystal by
  `xtal·(1 + ppm·1e-6)` (librtlsdr's `APPLY_PPM_CORR`) and re-tunes;
  `ppm == 0` reproduces the existing register math byte-for-byte, and only
  R82xx-family tuners participate.
- **Live control-channel acquisition path hardened** (#491, #402) — the
  remaining #402 failure was live-only (replay decoded the reporter's
  captures cleanly), isolating it to the acquisition chain replay never
  exercises. A same-`(system, frequency)` `HuntProgress` retune is now
  idempotent (a single-candidate system re-hunting every dwell never
  converged before); the down-converter is built from the SDR's
  *actual* delivered sample rate so a non-exact-divisor rate doesn't
  drift the symbol clock; a too-low-gain warning covers the 51–149 tenths
  band the dB-mistake check missed; and the reverted DDA / adaptive-C4FM
  experiments are pinned off so they can't return.
- **Surface silent recorder / composer misconfigs** (#488) — three
  defensive diagnostics for issues that previously produced only
  INFO-level output: a WARN at P25 Phase 2 chain start when trellis
  decoding is off (live MAC PDUs are trellis-encoded), a Windows WARN when
  `recordings.dir` / `storage.path` / `storage.cc_cache_file` are rooted
  but carry no drive letter (the Unix-style defaults normalise to a
  surprising drive root), and collapse of an exact trailing duplicate word
  in imported system names.

### Fixed

- **iqtap broker `send on closed channel` panic** (#486, #402) — closing
  an IQ subscriber (live spectrum, `--iq-capture`, diagnostics)
  concurrently with an in-flight fan-out could crash the daemon: `fanout`
  checked the closed flag and then sent after dropping `subsMu`, while
  `Subscriber.Close` closed the channel under the lock, leaving a window
  where the send raced the close. Per-subscriber send and close now share
  a `sendMu` so a fan-out send can never land on a closed channel.
  Covered by a new `-race` regression test in `internal/sdr/iqtap`.
- **P25 Phase 1 voice: apply IMBE §7.5 deinterleave** (#490, #489) — voice
  decode reported ~100% uncorrectable LDUs on real signals because
  `DecodeChannelToFrame` ran descramble + per-vector Golay/Hamming FEC on
  the raw on-air bits without first undoing the TIA-102.BABA §7.5 144-bit
  interleaver, so every codeword exceeded its correction radius. The
  symmetric non-interleaved encode/fixture path kept round-trip tests
  green while live air failed. The deinterleave now runs before
  descramble + FEC, with a bijection guard and on-air fixture tests.
- **Live CQPSK control-channel lock: over-gained Gardner loop** (#493,
  #492) — live CQPSK control-channel decode was ~0% while the same
  capture decoded when replayed un-decimated. The Gardner loop's
  effective per-symbol gain is `gain/sps`, and the CQPSK path inherited
  the generic 0.03 default — ~5× too hot at the 48 kHz channel rate — so
  it overshot the timing null and only locked when the input was already
  symbol-aligned (the one phase every synthetic fixture starts on). The
  default drops to 0.005, matching the sibling π/4-DQPSK Phase 2 / TETRA
  pipelines; a starting-phase sweep guards it.
- **replay: decimate CQPSK like production** (#493, #492) — `replay` gated
  its production-matching decimation on `demod == c4fm`, so a wideband
  capture replayed with `-demod cqpsk` ran the whole receiver at the raw
  SDR rate (~417 samples/symbol instead of ~10), invalidating the
  replay-vs-live comparison. The DDC target is now chosen by sample rate
  alone, so both demod modes decimate when the input exceeds the
  production target.

## [v0.2.9] — 2026-06-01

Phase 3 paging completes and M17 joins the digital lineup, while the
Windows RTL-SDR control path finally works on real hardware. #478 lands a
FLEX paging decoder (1600 bps / 2-level) that decodes off the air
alongside POCSAG, both sharing the `pager_log` table and `/pager` panel;
#479 decodes M17 link-setup metadata (who's calling whom, in what mode)
off the LICH without touching audio. #476 flips the P25 Phase 2 MAC-PDU
scrambler default to on so live systems actually decode (issue #451), and
#458 documents that RTL2838U dongles are already supported. The headline
is a four-PR chain (#481–#484) that makes RTL-SDR control transfers work
under WinUSB: #483 is the root cause — the `WINUSB_SETUP_PACKET` was
passed by pointer instead of by value, so every vendor control transfer
sent garbage — backed by #481 (warmup write non-fatal), #482 (clear-halt
+ retry + a USB diagnostics dump), and #484 (NESDR v5 R82xx burst
recovery now fires on Windows pipe stalls too).

### Added

- **FLEX paging decoder (1600/2 mode)** (#478) — completes Phase 3: FLEX
  now decodes off the air alongside POCSAG, both sharing the `pager_log`
  table and `/pager` web panel, tagged by protocol. New
  `internal/radio/pager/flex` carries the logical layer (sync marker +
  mode code → frame-info word → block de-interleave → BCH(31,21) → BIW /
  address / vector / message-word walk) and a streaming decoder for the
  1600 bps / 2-level mode (alphanumeric / numeric / tone vectors). The
  FLEX BCH(31,21)+parity primitive (`internal/radio/framing/bch_flex.go`)
  reuses the tested POCSAG codeword via bit-reversal (info-low layout),
  with round-trip + 2-bit-correction coverage. The receiver mirrors the
  POCSAG DSP frontend (FM demod → resample → slicer → decoder) and
  publishes `KindPagerMessage` with `Protocol="flex"`; `pager_log` gains
  a `protocol` column (default `pocsag`).
- **M17 link-layer metadata decoder** (#479) — Milestone 4 of the
  roadmap: recover M17 link-setup metadata (caller, callee, mode) without
  decoding audio (Codec2 voice is a later milestone). New
  `internal/radio/m17` parses the LSF (base-40 callsigns, TYPE mode/CAN,
  CRC-16 poly 0x5935), reassembles the LICH (Golay(24,12), six chunks →
  240-bit LSF), and runs a streaming decoder that hunts the 0xFF5D stream
  sync → LICH → LSF, so an in-progress transmission is picked up within
  ~240 ms with no convolutional machinery. The receiver adds a C4FM DSP
  frontend (FM demod → resample → matched filter → Mueller-Müller timing
  → 4FSK slice → dibit) and publishes `events.KindM17LinkSetup`; new
  `m17_log` table, `GET /api/v1/m17/linksetups`, and an `m17.channels`
  config block. Spec constants are validated against a synthetic encoder;
  real-capture calibration and the Codec2 payload are documented
  follow-ups. See [docs/m17.md](docs/m17.md).

### Changed

- **RTL2838U dongles documented as supported** (#458) — the RTL2838U is
  the Realtek demodulator / USB-bridge chip (a variant of the RTL2832U),
  not a tuner; dongles labelled "RTL2838U" enumerate as `0x0bda:0x2838`
  and are already fully supported (the real R820T2 / R828D tuner inside
  is handled by the tuners package). The device-whitelist friendly name
  and `docs/hardware.md` now say so, so users searching for "RTL2838U"
  find confirmation their hardware works out of the box.

### Fixed

- **P25 Phase 2: default the MAC-PDU scrambler to on** (#476, issue
  #451). A live Phase 2 system logged `composer: p25p2 macCfg suggests
  live MAC PDU decode will fail` with a valid identity-derived seed but
  `scrambler=0`. Every on-air P25 Phase 2 MAC PDU is PN44-scrambled per
  TIA-102.BBAC-1 §7.2.5, so with descrambling off, MAC decode (source ID,
  talker alias, encryption sync) can never succeed. `ParseScramblerMode("")`
  now defaults to `ScramblerOn` (was `ScramblerOff`, which only suited the
  synthesized unscrambled test fixtures), mirroring `ParseTrellisMode`.
  `ScramblerOn` (not `Probe`) is correct because both production MAC paths
  already feed the spec per-slot PN44 offset from superframe sync, so no RS
  verification is needed to pick the offset.
- **Windows RTL-SDR: pass `WINUSB_SETUP_PACKET` by value** (#483) — the
  actual reason RTL-SDR control transfers never worked on real Windows
  hardware. `WinUsb_ControlTransfer` takes the setup packet *by value* and
  the x64/arm64 calling convention passes the 8-byte struct in a single
  integer register; GopherTrunk passed a *pointer*, so WinUSB read the
  pointer's low bytes as `bmRequestType/bRequest/wValue/wIndex/wLength` — a
  garbage vendor request the device timed out on (`ERROR_SEM_TIMEOUT`) or
  rejected (`ERROR_GEN_FAILURE`). Descriptor reads went through a different
  prototype and succeeded, which is why the dongle reported
  `winusb-bound=true` while every vendor transfer failed. The setup packet
  is now folded into the `uintptr` argument (little-endian, matching its
  in-memory image) at all three call sites, with a golden test pinning the
  packing.
- **Windows RTL-SDR: clear-halt + retry stalled control writes, append USB
  diagnostics** (#482). `winTransport.ControlOut` now clears the
  control-pipe halt (`WinUsb_ResetPipe` pipe 0) and retries the write once
  when it stalls with `ERROR_GEN_FAILURE`, since some clone RTL2832U
  firmwares need the explicit `CLEAR_FEATURE` the USB spec says a SETUP
  should auto-clear. When bring-up still fails, `openDevice` now appends a
  full USB diagnostics dump (bound driver — WinUSB / libusbK / DVB / none —
  device + config descriptors, and a control-IN read probe), so a single
  `gophertrunk sdr list --probe` captures everything needed to triage a
  dongle that rejects control transfers.
- **Windows RTL-SDR: make the USB warmup write non-fatal** (#481). The
  warmup write is librtlsdr's sacrificial "dummy write" that absorbs the
  first control-transfer NAK some clone dongles emit right after the
  interface is claimed; librtlsdr never checks its result. GopherTrunk had
  treated it as a must-succeed gate, and each retry re-opened the device
  and re-armed the same NAK, so the dongle never reached `InitBaseband` and
  `Open` failed with `ERROR_GEN_FAILURE`. `runBringup` now swallows any
  warmup error (logging it under `RTLSDR_DEBUG_USB`) and proceeds to
  `InitBaseband` step 0, whose byte-identical transfer is the one that
  actually needs to land; genuine stalls are still caught by the outer
  reset+retry envelope. Stale troubleshooting URLs in the bring-up hints
  now point at `gophertrunk.org` / `install-windows.html`.
- **Windows RTL-SDR: fire NESDR v5 R82xx burst recovery on Windows pipe
  stalls** (#484, issue #248). The R82xx tuner-init burst-write recovery
  (per-chunk retry + 16→8→4 chunk-size halving — the librtlsdr-parity fix
  for the NESDR v5 cold-boot I²C stall) keyed its retry guards solely on
  `syscall.EPIPE`. On Windows the identical I²C-bridge stall surfaces as
  `usb.ErrPipeStalled` (`ERROR_GEN_FAILURE`), so every layer of recovery
  was skipped and the first chunk failure propagated straight out. The
  guards are now a shared `isI2CBurstStall` predicate matching both
  classes, so per-chunk retry and the halving fallback fire on Windows
  exactly as on Linux.

## [v0.2.8] — 2026-05-31

The issue #402 control-channel decode-quality push lands its first real
win: #470 makes the P25 decoder read every TSBK in a data unit (not just
the first) and adds `replay` channel tuning for off-centre captures,
roughly tripling the TSBKs recovered on the MMR Site 9 capture. #455 lets
operators declutter the UI by switching off navigation tabs they don't
use, and #459 corrects a complex-LMS equalizer weight update while
evaluating an IQ-domain equalizer for the #402 multipath.

### Added

- **`replay` channel tuning for off-centre captures** (#402) — the
  `gophertrunk replay` subcommand can now frequency-shift a recorded
  wideband IQ file so an off-centre control channel lands at 0 Hz before
  the demodulator, the way the SDR tuner does on a live device. `-tune-hz`
  applies a fixed offset; `-auto-tune` estimates the dominant carrier from
  the start of the file. This lets a captured file whose channel was not at
  the recording centre (e.g. MMR Site 9, ~+37 kHz off) be replayed the same
  way it decodes live. Backed by a reusable `dsp.NCO` frequency shifter, a
  `dsp.EstimateCarrierOffsetHz` carrier estimator, and a tuning-offset mode
  on the `ccdecoder` down-converter. A channelised slice of the real Site 9
  control channel ships as a decode regression fixture.
- **UI navigation tabs are now configurable** (#455) — operators running
  GopherTrunk for a single task can declutter the nav by switching off tabs
  they don't use. Every tab shows by default; setting a key to `false` under
  `web.tabs` hides it from the nav strip in both the web SPA and the
  terminal TUI (routes stay mounted — nav-only hiding). New `WebConfig.Tabs`
  map with a `KnownUITabs` canonical set (`Validate()` rejects unknown
  keys); the read-only `/api/v1/runtime` snapshot carries the hidden list so
  both clients filter from one source of truth.

### Fixed

- **P25 control channel: decode every TSBK in a data unit, not just the
  first** (#402). A P25 trunking data unit packs up to three 98-dibit TSBK
  blocks after one FSW + NID, the last flagged LB=1; the control-channel
  decoder only ever decoded the first, silently dropping the ~2/3 of a busy
  site's signalling (grants, affiliations, status broadcasts) carried in the
  second and third blocks. It now decodes every block in the unit, stopping
  at the last-block flag, and resumes blocks that span receive batches — so
  the yield is the same whether the dibit stream arrives a frame at a time
  or in tiny USB transfers. On the MMR Site 9 capture this roughly triples
  the TSBKs recovered (14 → 41 in ~1 s, all CRC-clean). A non-contiguous
  dibit stream (a resync or capture gap) now also flushes the partial-frame
  buffer instead of trying to stitch a frame across the break.
- **Equalizer: correct complex-LMS weight-update conjugation** (#402). The
  complex LMS update computed `w_k += μ·x·conj(e)` instead of the correct
  `w_k += μ·e·conj(x)`; for the non-Hermitian FIR the two differ only in the
  sign of the imaginary cross-term (identical on a real channel, which is
  why the existing real-coefficient test missed it). A genie-trained
  equalizer using the corrected update fully recovers a two-ray echo (dibit
  SER 0.086 → 0.000 through the real receiver) and is a no-op on clean
  signal. No production code calls LMS yet, so no behaviour change ships
  beyond the equalizer package; a new complex-channel regression guards it.

## [v0.2.7] — 2026-05-30

Phase 5 finishes its DSP frontends and the analog side fills in. ADS-B
reaches end-to-end both ways — #440 consumes BEAST output from an existing
dump1090 / readsb with a per-ICAO CPR pair-tracker, and #449 adds a native
1090 MHz PPM Mode-S receiver so aircraft decode straight off the air; #448
gives DSC its FFSK frontend (the last "no DSP" hole in Phase 5); and #441
lands MDC1200 Motorola signaling. #445 adds a gain-units guardrail for the
common tenths-vs-dB mistake, #444 forces decoded calls to the
vocoder-native 8 kHz WAV rate (fixing garbled playback), and the #402
slicer work settles on the fixed C4FM slicer as the default (#450) with the
adaptive slicer behind a flag and its outer-rail tracking corrected (#447).

### Added

- **ADS-B end-to-end via BEAST upstreams + per-ICAO CPR pair-tracker.**
  Most 1090 MHz receive chains already run dump1090 / readsb / BeastSplitter
  against a dedicated RTL-SDR; GopherTrunk now consumes their BEAST binary
  output over TCP and feeds the frames into the same
  `events.KindAircraftReport` bus / `aircraft_log` SQLite /
  `/api/v1/adsb/aircraft` REST / `/adsb` web panel stack that shipped in
  #434. Operators add an `adsb.beast_upstreams` entry (typically
  `127.0.0.1:30005` — the standard dump1090 / readsb BEAST port) and
  aircraft start landing on the live map immediately. Reconnect-with-backoff
  on upstream drops; the embedded CPR tracker resets between reconnects so
  stale even/odd halves don't pair across the gap. New
  `internal/radio/adsb.Tracker` is the per-ICAO state machine that buffers
  the most-recent CPR half and calls `CPRDecodeGlobal` when both halves
  arrive within the spec's 10 s window (DO-260B §2.2.3.2.3.7); `Prune(now)`
  evicts ICAOs idle > 10 s. New `internal/radio/adsb/beast` package — frame
  parser (`ReadFrame` handles the 0x1A byte-stuffing, hunts for sync after a
  torn TCP segment) + reconnecting TCP client (`Client.Run`) that pipes each
  Mode-S frame through `adsb.Decode` → `Tracker.Update` → `bus.Publish`.
- **ADS-B native 1090 MHz PPM Mode-S receiver** (#449) — ADS-B now decodes
  straight off the air as an alternative to running a separate dump1090 /
  readsb. New `internal/radio/adsb/ppm` takes IQ → resample to 2 Msps →
  magnitude envelope → dump1090-style 8 µs preamble correlation → PPM bit
  slice → DF frame-length (56/112) → frame bytes, with a magnitude carry
  buffer so a preamble split across two IQ chunks still decodes. The decode
  → CRC gate → CPR track → `AircraftReport` mapping is factored into a
  shared `adsb.ProcessFrame` so the PPM and BEAST paths produce identical
  reports. `ADSBConfig` gains a `channels` list (default 1090 MHz) and the
  daemon pins the SDR off its iqtap broker, mirroring the AIS receivers.
- **DSC FFSK DSP frontend + bit-stream receiver** (#448) — closes the last
  "no DSP" hole in Phase 5: DSC had a parser, BCH(10,7), storage, REST, and
  panel scaffolding but no way to turn IQ into sequences. New
  `internal/radio/dsc/ffsk` takes IQ → FM demod → resample to 9600 sps →
  FFSK discriminator (1300/2100 Hz) → Mueller-Müller timing → direct-FSK
  slicer; the receiver slides a 10-bit window, BCH-syncs on the repeating
  phasing DX character (dual-polarity), samples the DX grid to recover 7-bit
  symbols, detects EOS, and publishes `KindDSCMessage`. New `DSCConfig` /
  channel config and daemon spawn loops, mirroring the AIS receivers.
- **MDC1200 Motorola signaling decode** (#438) — end-to-end pipeline for the
  analog FFSK data burst Motorola radios key at the head / tail of a
  transmission on conventional VHF / UHF voice channels. 1200-baud CCIR FFSK
  DSP frontend (FM demod → FFSK discriminator at 1200 / 1800 Hz →
  Mueller-Müller timing → NRZ slicer, reusing the existing `demod.FFSK`), a
  40-bit sync framer with inverted-polarity tolerance, 16×7 de-interleave,
  op / arg / unit-ID decode with a CRC-16-CCITT check, and an op/arg label
  table (PTT ANI, emergency, status, radio check, call alert, selective
  call, radio inhibit / enable, remote monitor). Plus
  `events.KindMDC1200Message`, SQLite `mdc1200_log`, `GET
  /api/v1/mdc1200/messages`, the `/mdc1200` web panel, and an
  `mdc1200.channels` config block. Clean-room implementation under
  Apache-2.0. See [docs/mdc1200.md](docs/mdc1200.md).

### Changed

- **Gain-units guardrail.** `sdr.devices[].gain` (and the rtl_tcp
  equivalent) is in *tenths* of a dB — `"320"` = 32 dB — but operators
  coming from SDRTrunk / OP25 / gqrx routinely paste a whole-dB value like
  `"32"`, which parses to 3.2 dB and snaps to the bottom of the tuner
  ladder, leaving the radio effectively deaf (no control-channel lock, no
  decodes) with no feedback. The daemon now WARNs at startup when a
  bare-integer gain parses to ≤ 5.0 dB (`gain looks like dB, not
  tenths-of-dB …`, suggesting the ×10 value), and the SDR pool now logs the
  applied gain in dB on every device (`sdr: gain set … gain_db=…`) so a
  units mistake is visible without enabling debug. No behaviour change for
  valid configs; decimal forms like `"32.0"` are still taken as whole dB.
  Docs (`config.example.yaml`, `docs/hardware.md`) updated.
- **P25 Phase 1: fixed C4FM slicer is the default; adaptive slicer behind a
  flag** (#402). On the MMR Site 9 capture the fixed-threshold slicer is the
  best performer; every adaptive variant that moved the +1/+3 threshold
  above the fixed nominal decoded worse, because the +3 eye is spread low by
  an RF-domain asymmetry the slicer can't fix. Mirroring the #430 DDA
  precedent, the adaptive C4FM slicer is now opt-in
  (`Options.EnableAdaptiveC4FMSlicer`, default off; `replay
  -adaptive-slicer` for A/B); production pipelines (`ccdecoder`,
  `widebandt2`) revert to the fixed slicer. The adaptive slicer's threshold
  model was also improved (inward-only cap + variance-aware boundaries) so
  it is no worse than fixed on a stretched eye.
- **Voice: force vocoder-native WAV rate + decode-quality telemetry**
  (#356). The IMBE/AMBE vocoders always emit 8 kHz PCM and the recorder
  appended those samples without resampling, but the WAV header used the
  configured `recordings.sample_rate` — so a non-default rate played decoded
  P25/DMR calls back at the wrong speed (garbled). `handleStart` now
  instantiates the vocoder before opening the WAV and forces the header to
  8 kHz for decoded calls (analog/NBFM fed via `WritePCM` still honour the
  configured rate), and `CallComplete` publishes the session's actual rate,
  matching the offline decoder.

### Fixed

- **Adaptive C4FM slicer outer-rail under-tracking** (#402). The
  soft-responsibility level update scaled the data-directed pull by the
  per-symbol responsibility but leaked toward nominal at full weight every
  sample, halving the intended 0.8 mix toward the observed centroid — so a
  stretched +3 rail under-tracked and held the +1/+3 threshold below
  optimal. Scaling the leak by responsibility too restores a true
  responsibility-weighted EMA, landing the threshold at the ~0.22 optimal
  midpoint. (Behind the now-opt-in adaptive slicer flag.)

## [v0.2.6] — 2026-05-29

Phase 5 expands across marine + aviation and the panels gain a shared
map. AIS reaches end-to-end live: #427 lands the protocol layer + bus /
storage / REST / `/ais` panel scaffolding, #428 wires the 9600 Bd GMSK
DSP frontend + receiver glue (FM demod → 76,800 sps resample → GFSK
matched filter at BT 0.4 → Mueller-Müller timing → NRZI → HDLC → CRC →
`ais.Decode`), so pinning one SDR to 161.975 / 162.025 MHz lights up
vessel positions. #433 adds the DSC marine scaffolding (ITU-R M.493-15
distress / urgency / safety / routine call decode, BCH(10,7) syndrome
check, MMSI + position codecs) and #434 the ADS-B aviation scaffolding
(ICAO Annex 10 Mode-S CRC-24, DF 17 / 18 extended-squitter
identification / position / velocity decode, globally-unambiguous CPR).
#435 ties them together with a shared Leaflet `PositionMap` across the
APRS / AIS / DSC / ADS-B panels — per-protocol marker colours, XSS-safe
tooltips, camera auto-fit. Plus #419 ports the full APRS Mic-E decoder.
Trunking robustness: #426 distinguishes a carrier-drop natural call end
from a silent-timeout reap and #431 fans raw IMBE / AMBE frames out to
`rawFrameSinks` (both issue #356); #417 makes `sdr.devices` a strict-mode
allowlist (issue #264); #418 settles the warmup→step-0 race on Windows
clone dongles (issue #395); #423 builds the wideband voice taps before
the voice pool (fix #422) and #424 makes voice-grant preemption
frequency-aware; #425 corrects the Motorola alias cipher stop
recurrence. Issue #402 (RTL-SDR DC-spike on P25 control) continues:
#429 fixes the DDA-AFC handoff regression that froze a wrong carrier
offset, #430 defaults to CoarseAFC-alone and fixes the 10x AFC
diagnostic, and #432 swaps in an adaptive 4-level C4FM slicer that
tracks an asymmetric eye.

### Added

- **Live map across APRS / AIS / DSC / ADS-B.** Position-bearing
  decoded rows now plot on a shared Leaflet map at the top of
  each protocol panel. APRS station fixes (Mic-E + uncompressed
  positions) render as blue markers; AIS Class A/B vessel
  positions as cyan; DSC distress alerts that included a
  position as red (oversized for high visibility); ADS-B
  aircraft (once per-ICAO CPR pairing lands) as purple. Marker
  tooltips render the per-protocol short label (callsign /
  MMSI / ICAO+altitude / nature-of-distress); the camera
  auto-fits to the active point set on every poll-refresh.
  New `web/src/components/PositionMap.tsx` is a single
  `<PositionMap points={...}>` component the four panels share —
  one Leaflet `L.map` per panel, points → `L.circleMarker`
  diff-update keyed by stable row IDs so a row-set update
  patches markers in place instead of tearing them down. Adds
  `leaflet@^1.9.4` + `@types/leaflet` as web deps; tiles served
  from the standard OSM tile servers (compliant with the OSM
  Tile Usage Policy for the single-user self-hosted operator
  console; larger fleets configuring their own tile cache is
  the obvious follow-up). XSS-safe tooltip rendering (HTML
  escapes on all user-derived label / detail fields).
  Tests: 5 new (`PositionMap.test.tsx` — container renders,
  per-kind marker colours, distress radius / colour, HTML
  escape on tooltips, camera auto-fit). All 115 web tests
  passing (20 test files).


- **ADS-B aviation — protocol layer + bus / storage / REST / panel
  scaffolding.** First slice of Phase 5 ADS-B: every commercial
  passenger flight, most general-aviation, and all military
  aircraft over US / EU airspace continuously broadcasts on
  1090 MHz — the same data that powers FlightRadar24 /
  FlightAware / adsb.lol / OpenSky. GopherTrunk now has the
  protocol layer to decode it on the operator's own SDR.
  New `internal/radio/adsb` package decodes ICAO Annex 10 Vol IV
  Mode-S frames: CRC-24 verification with polynomial 0xFFF409
  (verified directly on DF 11 / 17 / 18; the ICAO-overlay scheme
  for DF 0 / 4 / 5 / 20 / 21 recovers the address by XORing the
  computed CRC). Extended-squitter (DF 17 / 18) type-code
  dispatch for the operator-visible majority: identification
  (TC 1-4 with the 6-bit ICAO alphabet decoding 8-char
  callsigns), airborne position (TC 9-18 / 20-22 with CPR-encoded
  lat/lon and 12-bit Q-bit altitude at 25-ft resolution), surface
  position (TC 5-8), airborne velocity (TC 19 with ground speed
  + track for subtypes 1/2, air speed + heading for 3/4, common
  vertical-rate field). Globally-unambiguous CPR position
  decoder (DO-260B §2.2.3.2.3.7) from an even+odd pair, with NL
  table matching the dump1090 reference. Validated against the
  canonical mode-s.org reference samples (identification
  "KLM1023" / ICAO 4840D6; CPR pair decodes to lat 52.2572 N /
  lon 3.91937 E / alt 38000 ft; velocity GS 159 kn / track ≈ 183°
  / VR -832 fpm).
  New `events.KindAircraftReport` event + `storage.AircraftReport`
  payload + `aircraft_log` SQLite table (one row per decoded
  frame, indexes on `(received_at)` and `(icao, received_at)`).
  `storage.AircraftLog` subscriber drains the bus and writes one
  row per message; the daemon spawns it alongside `dscLog` /
  `vesselLog` / `aprsLog` / `pagerLog`. New REST endpoint
  `GET /api/v1/adsb/aircraft?limit=N` (default 200, max 5000)
  and web panel `/adsb` with columns Received / ICAO / Kind /
  Callsign / Lat-Lon / Alt / GS-Track / VR. CRC-failed frames
  highlight yellow.
  Tests: 13 protocol-layer (identification decode, CPR pair
  global decode against the dump1090 reference vectors, velocity
  decode, all-call DF 11, short-frame safety, CRC self-
  consistency + corruption detection, NL table boundary values,
  altitude Q=1 round-trip), 4 storage (insert position / ident /
  filter / order), 3 REST (503 / list / limit), 5 web (empty /
  position / ident / velocity / error). All passing.
- DSP frontend (1 Msps PPM + Mode-S preamble correlation +
  frame extraction) follows as the next slice. See
  [docs/adsb.md](docs/adsb.md).

- **DSC marine — protocol layer + bus / storage / REST / panel
  scaffolding.** First slice of Phase 5 DSC: GMDSS Digital
  Selective Calling messages — distress alerts, urgency / safety
  broadcasts, individual / group / all-ships routine calls — are
  the SOLAS-mandated digital signalling on marine VHF channel 70
  (156.525 MHz) and the HF DSC channels. A coast-guard MMSI
  lighting up the channel-70 stream is near-instant visibility
  into SAR activity.
  New `internal/radio/dsc` package decodes ITU-R M.493-15
  formats: Distress (self-MMSI + nature + position + UTC time),
  All-Ships safety / urgency / routine, Individual call
  (target + source MMSI), Group, Geographic-area, and
  Auto-Individual. BCH(10,7) syndrome check (CRC-3 with
  `g(x) = x³+x+1`) — the spec calls it "BCH" but min Hamming
  distance is 2, so single-bit errors are reliably **detected**
  but not corrected at this layer; DSC achieves the actual
  correction via DX / RX redundancy at the bit-stream layer
  above (each character is sent twice and the receiver compares
  the two streams).
  MMSI codec unpacks 5 symbols × 2 digits → 9-digit MMSI.
  Position codec decodes the 10-digit `Q.DD.MM.DDD.MM` format
  with quadrant-bit hemisphere flip (0 = NE, 1 = NW, 2 = SE,
  3 = SW). The all-9s "position unknown" sentinel collapses
  `HasPosition` to false.
  New `events.KindDSCMessage` event + `storage.DSCMessage`
  payload + `dsc_log` SQLite table (one row per decoded
  sequence, indexes on `(received_at)` and
  `(self_mmsi, received_at)`). `storage.DSCLog` subscriber
  drains the bus and writes one row per message; the daemon
  spawns it alongside `vesselLog` / `aprsLog` / `pagerLog`.
  New REST endpoint `GET /api/v1/dsc/messages?limit=N` (default
  200, max 5000) and web panel `/dsc` with columns Received /
  Format / Category / Self MMSI / Target-or-Nature / Body /
  Lat-Lon. Rows tint by category — distress = red, urgency =
  orange, safety = blue, routine = default.
  Tests: 15 protocol-layer (BCH round-trip + syndrome check +
  single-bit error detection, MMSI codec, position quadrant
  signs, position unknown-sentinel, end-to-end distress decode
  with position + nature + UTC time, individual-call decode,
  all-ships safety decode, short-payload safety), 4 storage
  (insert distress / individual / filter / order), 3 REST
  (503 / list / limit), 4 web (empty / distress / individual /
  error). All passing.
- DSP frontend (1200 Bd FSK at 1300 / 2100 Hz tones + 10-bit
  symbol assembly + DX/RX redundancy merge) follows as the
  next slice. See [docs/dsc.md](docs/dsc.md).
- **AIS DSP frontend + receiver glue — pipeline is now end-to-end.**
  Second slice of Phase 5 AIS: `internal/radio/ais/receiver` is the
  bit-stream orchestrator (HDLC framer → CRC-CCITT validation →
  MSB-first bit unpack → `ais.Decode` → bus event); on top of it
  `internal/radio/ais/gmsk` is the IQ-to-bits frontend (FM demod
  → real resampler to 76,800 sps → GFSK matched filter at
  BT = 0.4, span 4 symbols → Mueller-Müller symbol-timing
  recovery → zero-threshold slicer → NRZI decode → `receiver.Push`).
  New top-level `ais.channels` config schema mirroring
  `aprs.channels` (serial, frequency_hz, drop_bad_fcs,
  drop_non_position). The daemon constructs one `gmsk.Receiver`
  per entry, subscribes each to its SDR's iqtap broker via the
  standard spawn closure, and the AIS pipeline goes live the
  moment an operator pins one SDR to 161.975 (channel 87B) or
  162.025 (88B). Same `Inner()` accessor for frame-counter
  metrics that `aprs/afsk` exposes. The bit-stream layer
  validates the same HDLC FCS algorithm AX.25 uses (reflected
  polynomial 0x8408, init 0xFFFF, final XOR 0xFFFF) — AIS
  inherits the link-layer conventions verbatim per
  ITU-R M.1371-5 §4.2. End-to-end synthetic test drives a real
  AIVDM type-1 payload (gpsd canonical sample, lat 37.802 N,
  lon -122.342 W, MMSI 366053209) through `buildAISFrame` →
  `wrapHDLC` → `Receiver.Push` and asserts the bus event
  carries the correct MMSI + decoded position. 9 new bit-stream
  tests + 8 new DSP tests, all passing.

- **AIS marine — protocol layer + bus / storage / REST / panel
  scaffolding.** First slice of Phase 5 AIS: every SOLAS-covered
  vessel (passenger ships, tankers, cargo > 300 GT) broadcasts an
  AIS position every 2-10 s on marine VHF channels 87B / 88B
  (161.975 / 162.025 MHz) — free wide-area positional data
  GopherTrunk now has the protocol layer to decode. New
  `internal/radio/ais` package decodes the operator-visible
  majority of ITU-R M.1371-5 message types: Class A position
  reports (types 1/2/3, layout in §3.3.1), Class B position
  reports (type 18), Class B extended (type 19), base-station
  reports (type 4), static + voyage data (type 5: vessel name,
  IMO, call-sign, destination, ETA, ship type, dimensions), and
  Class B static data (type 24 Parts A + B). MSB-first
  bit-field readers (`readBitsUint`, `readBitsInt` with proper
  two's-complement sign-extension) decode the spec's signed
  lat/lon (28-bit longitude, 27-bit latitude, 1/600000 minute
  resolution). The 6-bit ASCII text table (M.1371-5 Table 47)
  unpacks vessel-name / call-sign / destination fields with
  trailing-padding stripped. Spec "not available" sentinels
  (lat 91°, lon 181°) collapse the `HasPosition` flag.
  New `events.KindAISMessage` event + `storage.AISMessage`
  payload + `vessel_log` SQLite table (one row per decoded
  message, indexed on `(received_at)` and
  `(mmsi, received_at)`). `storage.VesselLog` subscriber drains
  the bus and writes one row per message; the daemon spawns it
  alongside `aprsLog` / `pagerLog`. New REST endpoint
  `GET /api/v1/ais/vessels?limit=N` (default 200, max 5000) and
  web panel `/ais` with columns Received / MMSI / Type / Body /
  Lat-Lon / SOG-COG. Static-data rows show vessel name + call-
  sign + destination; position-data rows show lat/lon + SOG /
  COG. CRC-failed messages highlight yellow. Decoder validated
  against the gpsd AIVDM canonical samples (Class A position
  matches lat 37.802118 N, lon -122.341618 W; static-voyage
  decodes a non-empty vessel name + call-sign).
  Tests: 14 protocol-layer (bit-readers, sign-extension, 6-bit
  ASCII table, type dispatch, AIVDM round-trip for types 1, 18,
  5, "not available" sentinel handling, hex round-trip), 4
  storage (insert / static / filter / order), 3 REST (503 / list
  / limit), 4 web (empty / position / static / error). All
  passing.
- DSP frontend (9600 Bd GMSK + HDLC framer) follows as the next
  slice. See [docs/ais.md](docs/ais.md).

## [v0.2.5] — 2026-05-28

Issue #376 follow-up (Motorola MMR P25 talker alias) closes end-to-end +
Phase-5 (APRS) goes live + issue #402 (RTL-SDR DC-spike on P25 control)
three-phase investigation. The Motorola MMR talker-alias path now lands:
#397 ports Motorola's vendor LCO 0x15 / 0x17 form for Phase 1 voice
channels (the standard TIA-102.AABF form #389 implemented doesn't match
what real MMR systems emit), #403 dispatches MAC PDUs on the Phase 2
voice chain so MMR Phase 2 talker-alias decodes too, and #409 backfills
source RID + ALGID / KID encryption from the voice channel by parsing
`GROUP_VOICE_CHANNEL_USER_ABBREVIATED` (opcode 0x01, previously
mis-named `OpMACPTT` and silently discarded). APRS reaches end-to-end
live: #401 adds the HDLC framer + receiver glue, #411 wires the
Bell-202 AFSK DSP frontend (IQ → FM → real resample → tone
discriminator → Mueller-Müller timing → NRZI → HDLC → AX.25 + APRS
info-field → events bus), so configuring `aprs.channels` with a serial
+ frequency lights up the bus, SQLite log, REST endpoint, and `/aprs`
web panel from #384 / #390. Issue #402 (RTL-SDR DC-spike pulls the
P25 control-channel offset estimator into the spike) lands in three
slices: #406 adds CCStats + per-sample recording-power diagnostics,
#408 mirrors the replay path through the production DDC and adds
state-evolution diagnostics, and #412 swaps in a decision-directed AFC
that defeats data-DC integration. Plus: #399 makes the P25 Phase 1
voice composer honour `trunking.systems[].p25_phase1_demod_mode` so
simulcast / LSM grants don't silently fail on FM-discriminator
hardcode; #398 widens the Windows RTL-SDR cold-boot recovery envelope
to 5 attempts with 200 / 400 / 800 / 1200 ms backoff and 150 ms
WinUSB settle (issue #395); #400 surfaces two silent-degradation
paths at startup (no `gain:` configured per SDR, conventional tone
gating with zero `sdr.sample_rate`); #413 routes Phase 1 TDMA-channel
grants to the Phase 2 voice chain; #407 promotes Motorola patch
member talkgroups over the super-group in CC Activity (issue #405);
and #396 adds a Markdown blog with per-category archives, RSS, and
SEO meta to the Pages site.

### Added

- **APRS Mic-E decoder.** Mobile-tracker packets (Kenwood TH-D74,
  Yaesu FT-3D, vehicle trackers) compressed-encode position +
  speed + course + altitude + a 3-bit message code across the
  7-byte AX.25 destination address and a 9-byte info field — a
  third the size of an uncompressed beacon, which is why every
  mobile tracker emits it. `aprs.DecodeWithDst(info, dst)` walks
  the Table 10.5 destination-char encoding (six latitude digits +
  message bits + N/S + lon-offset + W/E), then the §10.4
  speed/course interleaved encoding with the standard 800/400
  wrap corrections, then the optional base-91 `XXX}` altitude
  marker. Resulting `MicE` carries Latitude / Longitude / Speed
  (knots) / Course (deg) / SymbolTable / SymbolCode / MessageCode
  (`"M3 Returning"`, `"Emergency"`, custom-code variants) /
  Standard (std vs custom range) / Altitude (m) / HasAltitude /
  Comment. Latitude + Longitude also surface through the standard
  `Position` field so the storage row, the `/api/v1/aprs/packets`
  payload, and the `/aprs` panel pick the coordinates up without
  special-casing Mic-E. The bit-stream orchestrator
  (`aprs/receiver`) calls `DecodeWithDst` with the AX.25
  destination call so the path is wired end-to-end. Spec: APRS
  Protocol Reference 1.0.1 §10. Refreshes the `/aprs` panel
  empty-state copy now that the DSP frontend has shipped.
- **APRS DSP frontend — pipeline is now end-to-end.** Fifth and
  load-bearing slice of Phase 5 (#365 plan): the
  `internal/radio/aprs/afsk` package wires an `afsk.Receiver`
  per configured APRS channel between the iqtap broker and the
  bit-stream orchestrator that shipped in #401. Pipeline: IQ →
  `demod.FM` → real resampler down to 9600 sps → `demod.FFSK`
  tone discriminator (mark 1200 Hz, space 2200 Hz) → Mueller-
  Müller symbol-timing recovery → DC-tracking slicer → NRZI
  decode → HDLC framer → AX.25 + APRS info-field parse →
  `events.KindAPRSPacket`. New top-level `aprs.channels` config
  schema (`internal/config.APRSChannelConfig`, mirroring
  `paging.pocsag`); daemon constructs one receiver per entry,
  subscribes each to its SDR's iqtap broker via the standard
  spawn closure. `Stats()` surfaces IQ-samples-seen + bits-
  emitted; the bit-stream layer's frame counters remain reachable
  via `Inner().Stats()`. Operators add an entry like
  `serial: antenna-pi, frequency_hz: 144_390_000` and packets
  start landing on the bus, the `aprs_log` SQLite table,
  `/api/v1/aprs/packets`, and the `/aprs` web panel.
  Tests cover NRZI round-trip (transition / no-transition
  polarity, clamping, reset), receiver option validation,
  Process ctx-cancel + nil-input + clean-close, and stats
  counter accumulation. The synthetic IQ end-to-end test is
  currently `t.Skip`-ped pending a captured `samples/aprs/`
  fixture (same posture as POCSAG #378 — the receiver code is
  exercised by the unit-level coverage above and the orchestrator
  tests from #401).
- **P25 Phase 2 traffic-channel metadata backfill (issue #376
  follow-up).** Resolves the symptoms surfaced by @er-imagery's
  2026-05-28 MMR field test: Phase 2 grants on encrypted
  talkgroups arrived with `src=0` + `enc=false`, ALGID/KID never
  populated, and `composer: p25p2 talker alias` log lines never
  fired — even after #403 wired alias dispatch into the voice
  chain. Root cause: the MAC opcode constant `OpMACPTT = 0x01`
  was a fictional name; the real TIA-102 / SDRTrunk opcode at
  0x01 is `GROUP_VOICE_CHANNEL_USER_ABBREVIATED`, the in-call
  broadcast that carries SOURCE_ID + SVC_OPTIONS on the traffic
  channel during an active call. Real MMR PDUs at 0x01 were
  being parsed as "MAC PTT" and discarded.
  - `phase2.OpMACPTT` is removed and replaced by
    `phase2.OpGroupVoiceChannelUserAbbreviated = 0x01`. New
    `OpGroupVoiceChannelUserExtended = 0x21` covers the SUID-
    extended variant.
  - New `phase2.GroupVoiceChannelUser` struct +
    `MACPDU.AsGroupVoiceChannelUser()` accessor parses the
    SDRTrunk-confirmed layout: SVC_OPTIONS at payload[0],
    GROUP_ADDRESS at payload[1..2], SOURCE_ADDRESS at
    payload[3..5].
  - New `events.KindCallSourceUpdate` event +
    `trunking.CallSourceUpdate` payload + `VoicePool.UpdateSource`
    method + `Engine.handleCallSourceUpdate` handler form the
    backfill path: composer publishes, engine patches
    `ActiveCall.Grant.SourceID/.Encrypted`, republishes with the
    call's identity. `AffiliationTracker` subscribes so RID
    chips populate from the backfilled source.
  - The voice composer's Phase 2 chain now also dispatches
    in-call `OpEncryptionSync` (existing parser, just hooked up)
    via the existing `KindCallEncryption` event, mirroring the
    Phase 1 LDU2 path. ALGID/KID flow onto the active call as
    the EncryptionSync PDU arrives.
  - Diagnostic safety net: one Info log line per (opcode, MFID)
    per call —
    `composer: p25p2 mac pdu system=… serial=… opcode=… mfid=…
    payload_len=…` — so if MMR emits a vendor opcode we still
    don't dispatch (e.g. a different talker-alias opcode), the
    next field test pinpoints exactly what we saw.
  - Pre-existing `phase2.OpGroupVoiceChannelUserExt = 0x46` is
    renamed to `OpUnitToUnitGrantUpdateAbbreviated` to match
    its actual TIA-102 / SDRTrunk identity. No parser was
    wired to it; the rename is name-only.
- **P25 Phase 2 voice-channel talker-alias decode.** Resolves the
  follow-up half of #376: on Motorola MMR (and any Phase 2 system
  whose CC never emits talker-alias PDUs), display names ride MAC
  sub-frames that interleave with voice sub-frames on the traffic
  channel. The voice composer's Phase 2 chain now runs the same
  MAC-PDU dispatch the CC does — refactored into the new exported
  `phase2.DecodeSuperframeMACPDUs` — and publishes
  `events.KindTalkerAlias` when a fragment sequence completes. The
  CC's per-channel FEC config (trellis / RS / interleave /
  scrambler mode + 44-bit PN44 seed) rides on the published Grant
  via a new `trunking.P25Phase2Decode` field so the composer can
  decode MAC PDUs without owning a CC reference. Field-reporter
  re-test on MMR is the real verifier; #397's Phase 1
  Motorola-form path is unchanged.
- **APRS HDLC framer + receiver.** Fourth slice of Phase 5 (#365).
  `internal/radio/aprs/hdlc` is the bit-stream → frame-bytes
  layer: sliding-flag detector with bit-stuffing reversal,
  shared-flag packing tolerance, and 7+-ones abort sequence
  handling. `internal/radio/aprs/receiver` is the orchestrator
  that threads bits through the framer, parses each emitted
  frame with `ax25.Parse`, decodes the info field with
  `aprs.Decode`, and publishes one `events.KindAPRSPacket` per
  successfully-decoded UI frame. The bus payload is a
  `storage.APRSPacket` carrying the AX.25 envelope + APRS
  sub-type label + summary + (for position-bearing types)
  lat/lon, so the SQLite log + REST endpoint + `/aprs` web
  panel from #384 light up the moment a DSP layer pushes wire
  bits at `receiver.Push`. `DropBadFCS` / `DropNonUI` opt-ins;
  in/parsed/CRC-failed/emitted counters for future `/metrics`.
  See [docs/aprs.md](docs/aprs.md).

### Fixed

- **P25 Phase 1 voice chain now honours `p25_phase1_demod_mode`
  (issue #356 follow-up, reporter @v2maldo).** The per-call P25
  Phase 1 voice receiver was hardcoded to the C4FM
  FM-discriminator path regardless of the system-level
  `trunking.systems[].p25_phase1_demod_mode` setting. On a
  simulcast / LSM site the control channel decoded fine (the
  ccdecoder connector already honoured the setting) but every
  voice grant landed in an FM-discriminator that couldn't sync on
  LSM-modulated dibits — the LDU sink never fired, the
  frame-activity counter from #356's earlier fix never advanced,
  and the watchdog reaped the call at `call_timeout_ms` with an
  empty WAV. The mode string is now plumbed through
  `trunking.Grant` and the voice composer passes it into
  `p25p1rx.Options.DemodMode`. Empty / unrecognised values warn-log
  and fall back to C4FM so a typo doesn't silently kill a
  previously-working system.
- **RTL-SDR cold-boot stall on Windows: wider recovery envelope for the
  most stubborn clone dongles (issue #395).** A Windows 10 reporter on
  v0.2.4 still hit `rtlsdr: init baseband: init baseband step 0 ...
  ERROR_GEN_FAILURE` after the prior #382 + #393 fixes — warmup succeeded
  but the byte-identical step 0 of `InitBaseband` failed, and all three
  attempts of the previous 3-attempt / 100 ms+200 ms backoff envelope
  also failed. The open-time bring-up envelope now runs 5 attempts (4
  resets) with exponential backoff (200 / 400 / 800 / 1200 ms), and the
  WinUSB `Reset()` settle grows from 50 ms to 150 ms — both targeted at
  Windows USB-stack timing for the wedged-firmware recovery path.
  Healthy dongles still open on attempt 0 with zero delay; only dongles
  that actually need recovery pay the new costs. The surfaced hint for
  `ErrPipeStalled` now also recommends unplugging the dongle for 10 s
  before re-plugging (which physically clears the firmware state) and
  references the issue for users hitting this after a Windows
  sleep/resume.

### Changed

- **Operator-visible warnings for two silent-degradation paths
  surfaced by issue #356 triage.** Both fix observability gaps
  rather than behaviour, so a working config keeps working but a
  misconfigured one now logs a single line at startup pointing
  the operator at the fix.
  - `sdr: no gain configured for device ... use \`gain: auto\` for
    AGC or a specific tenth-dB value` — fires once per device that
    has a `sdr.devices[]` entry but no `gain:` key. The librtlsdr
    default isn't safe across every tuner / antenna / LNA chain;
    on some clones it leaves the SDR deaf and the symptom looks
    like a broken voice chain. See [docs/hardware.md](docs/hardware.md).
  - `conv: tone gating configured but scanner sample rate is zero;
    tone gate disabled` — fires when a conventional-scanner channel
    has `tone.mode: ctcss` or `dcs` but `sdr.sample_rate` is
    unset. The channel previously appeared in scan rotation with
    the gate silently bypassed (every signal passing), with no log
    explaining why CTCSS / DCS wasn't engaging.
- **Motorola voice-channel talker-alias decoder (issue #376
  follow-up).** Field-testing on a real MMR system surfaced that
  the standard TIA-102.AABF HEADER + BLOCK1 + BLOCK2 form #389
  implemented does NOT match what Motorola actually emits — real
  Motorola P25 systems use a vendor-specific variant: LCO 0x15
  header (talkgroup + variable block_count + sequence number) +
  N × LCO 0x17 data blocks (44-bit fragment each), with the
  reassembled message running the encoded alias through a
  proprietary lookup-table + accumulator cipher to recover the
  UTF-16 character stream. Replaced `StandardTalkerAliasBuf`
  with a clean-room Go port of the Motorola form
  (`phase1.MotorolaTalkerAliasBuf` +
  `phase1.decodeAliasBytes`). The voice composer dispatch on
  `IsTalkerAliasLCO` is unchanged at the call site; the Info
  log line now reads "composer: p25p1 motorola talker alias
  src=... alias=..." so operators can see decode events in the
  daemon log. The cipher LUT and arithmetic are treated as
  facts about Motorola's wire protocol (the algorithm is
  reverse-engineered prior art across multiple open-source
  decoders).

## [v0.2.4] — 2026-05-27

Phase-5 (APRS) + Phase-3 (POCSAG) + Phase-1 (Radio IDs) feature-density
follow-up to v0.2.3. The APRS scaffold landed (events bus / SQLite log /
REST / web panel — #384) and immediately got its protocol layer
(pure-Go AX.25 frame parser + APRS info-field decoder — #390), with
the Bell-202 AFSK DSP receiver as the remaining follow-up. POCSAG
closed end-to-end with the DSP receiver + daemon wiring (#378), so a
tuned SDR's IQ now flows demod → bit-slicer → syncer → page event →
SQLite log / REST / web panel without further plumbing. Radio IDs
landed in three slices: the `RIDDB` alias catalogue + REST + gRPC +
`/rids` web panel mirroring `TalkgroupDB` (#387), the standard
TIA-102.AABF P25 voice-channel talker-alias LC decoder (LDU1 LCOs
0x15 / 0x16 / 0x17 — #389) closing the second half of issue #376, and
a docs pass under [docs/radio-ids.md](docs/radio-ids.md). One-dongle
deployments got more powerful: the `role: wideband` channelizer now
hosts P25 Phase 1 and Phase 2 control channels alongside DMR T2/T3
(#385), and a new "virtual voice pool" (#386) follows trunked voice
grants whose frequency lands inside the wideband IQ window — so a
single SDR can cover P25 CC + voice end-to-end. The wideband engine
also routes through the iqtap broker so the spectrum view works on
wideband-only deployments (#377). Two more Windows RTL-SDR cold-boot
stall paths now self-recover: #382 classifies the
`ERROR_GEN_FAILURE` NAK as `ErrPipeStalled` and clears the control
halt, and #393 makes WinUSB `Reset` re-open the device handle
(matching `libusb_reset_device`) and allows up to two settles during
open. Plus polish: r82xx PLL nint encoding limit widened to 268 so
V4-class dongles tune above ~140 MHz on the 16 MHz xtal (#391,
closes #264), CC Activity super-group patches finally render member
counts (#392, closes #374), and the misleading "voice pool full"
message is replaced with an actionable startup WARN pointing at
`docs/hardware.md` when no `role: voice` SDR is attached (#383,
closes #379).

### Added

- **AX.25 frame parser + APRS info-field decoder.** Third slice
  of Phase 5 (#365), the protocol layer that plugs into the
  bus/log/REST/UI scaffolding from #384. Pure-Go AX.25 frame
  parser (`internal/radio/aprs/ax25`): 7-byte address packing,
  up to 8 digipeater path entries, HDLC CRC-16-CCITT validation,
  conventional `W1AW-9` / `WIDE2-1*` display helpers. Plus an
  APRS info-field decoder (`internal/radio/aprs`) for positions
  (`!`, `=`, `/`, `@`), messages (`:`) with ack/rej + bulletins,
  status (`>`); Mic-E / weather / telemetry / object types are
  type-tagged with payloads stashed for follow-up decoders. The
  DSP receiver (Bell-202 AFSK demod → HDLC de-stuff → frame
  delivery → bus event) is the next focused PR. See
  [docs/aprs.md](docs/aprs.md).
- **Radio IDs as first-class entities (#387, #376).** New
  `trunking.RIDDB` operator-configured alias catalogue mirroring
  `TalkgroupDB`: per-system `rid_alias_file` (CSV or JSON, dispatched
  by extension) carrying `Decimal/DEC/ID` plus optional `Alias`,
  `Description`, `Tag`, `Group`, `Owner`, `Priority`, `Lockout`,
  `Watch`, `Icon` columns. `AffiliationTracker` gained `TalkerAlias`,
  `TalkerAliasAt`, `CallCount`, `FirstSeen` on `UnitActivity` and
  now subscribes to `KindTalkerAlias`. New HTTP routes `GET
  /api/v1/rids`, `GET /api/v1/rids/{id}`, `GET
  /api/v1/rids/{id}/history` (backed by `HistoryFilter.SourceID`),
  and `PATCH /api/v1/rids/{id}`. New gRPC `RIDService`
  (`ListRIDs` / `GetRID` / `ListRIDHistory`). New `/rids` web panel
  with the configured ∪ live merge, last-50-calls detail modal, and
  write-mode mutation controls. CC Activity RID chips are now
  clickable links into the detail view. See [docs/radio-ids.md](docs/radio-ids.md).
- **Standard P25 talker-alias voice-channel decoder.** Follow-up to
  #387 closing the second half of issue #376. Phase 1 LDU1 Link
  Control opcodes 0x15 (HEADER) / 0x16 (BLOCK1) / 0x17 (BLOCK2) are
  now reassembled by `phase1.StandardTalkerAliasBuf` (one buffer
  per active voice chain) and published as `KindTalkerAlias` events
  with the call's SourceID; the affiliation tracker stamps the
  decoded alias onto the RID row so it surfaces in
  `/api/v1/rids` and the Radio IDs panel. The existing Motorola
  vendor TSBK form (control channel) is unchanged. Phase 2 voice-MAC
  alias dispatch remains a follow-up.
- **APRS bus event + SQLite log + REST + web panel.** Second
  slice of Phase 5 (#365), building on the protocol layer from
  #381. New `events.KindAPRSPacket` bus event, `aprs_log`
  SQLite table, `storage.APRSLog` bus subscriber (mirrors
  `PagerLog`), `GET /api/v1/aprs/packets?limit=N` REST endpoint,
  and `/aprs` web panel rendering the live packet list (received
  time, src → dst + path, type, body, lat/lon, CRC-OK flag with
  yellow highlight on CRC failure). DSP wiring (Bell-202 AFSK
  demod → HDLC de-stuff → AX.25 framer → packet decoder → bus)
  is the remaining piece and lands in a focused follow-up PR.
- **POCSAG DSP receiver + daemon wiring.** Third slice of Phase 3
  (#365). New `internal/radio/pager/pocsag/receiver` package wires
  the FM demod → rational resampler → integrator-and-slicer → bit
  syncer pipeline together so a tuned SDR's IQ stream now flows
  end-to-end into the pager bus event. New `paging.pocsag` YAML
  section pins SDRs to paging frequencies (`serial` +
  `frequency_hz` + optional `baud_hz`). The daemon retunes the
  SDR on startup, subscribes to the iqtap broker, and runs one
  receiver per configured entry as a non-essential spawn (so a
  misconfigured paging frequency doesn't bring down the trunking
  pipeline). Synthetic-IQ end-to-end test is skipped pending
  real captured fixtures; receiver API surface (Options
  validation, ctx cancel, nil input) is unit-tested. See
  [docs/pocsag.md](docs/pocsag.md) for the configuration knob and
  what's pending (timing-recovery tuning against real fixtures,
  multi-channel-from-one-SDR DDC, FLEX).
- **Wideband channelizer hosts P25 Phase 1 + Phase 2 control
  channels (#385).** A single SDR pinned to a centre frequency can
  now host a P25 trunked control channel inside the wideband
  channelizer, alongside the existing DMR Tier II and Tier III state
  machines. The per-channel wiring uses a small `narrowbandReceiver`
  interface (`Process([]complex64)`) so the engine itself stays
  protocol-agnostic; P25 Phase 1 honours the system's
  `p25_phase1_demod_mode` (C4FM vs CQPSK / LSM) and any
  operator-supplied `P25BandPlan` entries, and P25 Phase 2 reuses the
  existing trellis / RS / interleave / scrambler / clock-mode knobs
  and the PN44 seed derivation so a wideband CC tap decodes
  identically to a dedicated CC dongle. Config validator accepts
  protocol `p25` / `p25-phase2` for wideband channels with the same
  control-channel-membership rule that already applies to DMR Tier
  III. Docs and `config.example.yaml` updated with worked P25
  examples. Voice grants on these protocols still route to the
  daemon's existing physical voice pool — the virtual voice pool
  (next bullet) covers in-window grants.
- **Virtual voice pool on the wideband dongle (#386).** A wideband
  dongle can now also follow trunked voice grants whose frequency
  lands inside its IQ window — DMR Tier III, P25 Phase 1, P25
  Phase 2 — without a separate `role: voice` SDR. New
  `internal/sdr/wbvoice` package: `VirtualTuner` implements both
  `trunking.Tuner` (`SetCenterFreq`, `CanTune`) and
  `composer.IQSource` (`StreamIQ`, `SampleRateHz`). Each tap
  subscribes to the wideband dongle's iqtap broker on demand, runs a
  single-tap DDC at the (target − wideband) offset, and emits 48
  kHz IQ to the composer's existing P25 / DMR voice chains — no
  changes to the receivers themselves. `voicepool.FindFreeForFrequency`
  consults an optional `FrequencyChecker.CanTune` on each free
  device, so a voice grant outside the wideband window passes over
  a virtual tuner and lands on the physical `role: voice` SDR when
  one is configured. One SDR end-to-end for any system whose
  carriers fit in a single 2.4 MHz band.
- **Wideband engine routes IQ + tuning through the iqtap broker
  (#377).** Wideband-only DMR Tier 2 deployments (single SDR,
  `role: wideband`, multiple T2 systems) couldn't render the
  spectrum waterfall because the engine consumed `StreamIQ` from
  the raw device and never fed the broker's fan-out. The wideband
  engine now takes the broker (mirroring the CC decoder wiring) so
  the spectrum panel works on wideband-only deployments. Also seeds
  each broker's sample-rate cache in `wrapIQBrokers` from
  `cfg.SDR.SampleRate` — the pool programs the rate on the raw
  device before the broker wraps it, so `Broker.SetSampleRate`'s
  cache path never ran and frames stamped `sample_rate_hz=0` for
  every device.

### Fixed

- **RTL-SDR cold-boot stall on Windows: deeper recovery for wedged
  clone dongles (issue #333).** The previous fix (#382) mapped
  `ERROR_GEN_FAILURE (0x1F)` to `ErrPipeStalled` and ran one
  clear-halt + re-claim retry, which recovers a stale endpoint halt
  but not a wedged firmware state from a prior crashed process.
  WinUSB `Transport.Reset()` now matches what `libusb_reset_device`
  does on Windows: clear-halt the control endpoint, drop the WinUSB
  handles, then re-open the device via `CreateFile` +
  `WinUsb_Initialize` (a true device-object re-bind, not just a pipe
  reset). The open-time bring-up envelope now allows up to two such
  resets per `Open` with 100 ms / 200 ms backoff, giving clones that
  need two settles to come back a chance to recover before surfacing
  the Zadig / port-choice / `gophertrunk sdr doctor` hint. Healthy
  dongles still open with zero resets and zero delay.
- **RTL-SDR cold-boot stall on Windows now self-recovers (#382).**
  Clone dongles (and some power-marginal hubs) latch the first
  USB_SYSCTL=0x09 vendor-OUT write, then NAK the byte-identical
  second write in `init baseband` step 0 with `ERROR_GEN_FAILURE
  (0x1F)`. The Linux equivalent (`EPIPE`) was already covered by the
  bring-up reset+retry envelope; the Windows path wasn't because (a)
  `ERROR_GEN_FAILURE` wasn't classified as resetable, and (b) the
  WinUSB `Transport.Reset()` was a no-op. WinUSB now clears the
  control-pipe halt via `WinUsb_ResetPipe(0)` (USB
  `CLEAR_FEATURE(ENDPOINT_HALT)`), the new `usb.ErrPipeStalled`
  sentinel keys the existing retry envelope, and a clone-dongle hint
  pointing at Zadig / port choice / `gophertrunk sdr doctor` is
  appended when the second attempt still fails.
- **r82xx setPLL nint encoding limit widened to 268 (closes #264).**
  The overflow guard used `0x3F + 13 = 76`, which only accounts for
  ni's 6-bit width and ignores that si's 2 extra bits also encode
  part of nint (register 0x14 = `ni | si<<6`; nint = `13 + 4*ni + si`).
  The real encoding cap is `13 + 4*0x3F + 0x3 = 268`. With R820T /
  R820T2's 28.8 MHz xtal the VCO range capped nint near 67 so the
  bug was latent; PR #266's correct R828D xtal (16 MHz) halves
  `pllRef` and pushes nint up to ~121 — the guard then rejected
  tunes above ~140 MHz on the V4 dongle, e.g. 153.5875 MHz →
  nint=78 overflows. Regression test pins the nint=78 math for the
  reporter's frequency.
- **CC Activity panel renders super-group patches with member counts
  (closes #374).** `eventToDTO` had no case for `trunking.Patch`,
  so the payload fell through to default and was JSON-marshalled
  with Go's PascalCase names (`SuperGroup`, `Members`, `Add`). The
  CC Activity panel reads snake_case fields (`super_group`,
  `members`, `add`) and was getting `undefined` for all of them —
  hence "super-group 0 · add" on every patch. New `PatchDTO`
  mirrors the established DTO pattern (snake_case JSON tags),
  `eventToDTO` dispatches to it, and the frontend cancel-detect
  honours the wire field (`add: false`) alongside the existing
  legacy fallbacks. SSE wire shape pinned by test using the values
  from the issue report.
- **Actionable "voice pool empty" diagnostic when no `role: voice`
  SDR is attached (closes #379).** When an operator booted with a
  trunked system but no voice SDR, every grant logged "voice pool
  full but no actives" — which read as "pool full" while the pool
  was in fact empty, and gave no clue that a second SDR or a
  wideband channelizer is required. `HandleGrant` now distinguishes
  the two cases: empty pool logs a one-shot actionable WARN
  pointing at [docs/hardware.md](docs/hardware.md) and drops
  subsequent grants at DEBUG; the genuine impossible state
  (devices > 0 but no actives) becomes Error so the bug stays
  visible. A new one-shot startup WARN from `Daemon.Run` surfaces
  the problem before the first grant arrives. Non-trunked
  deployments (POCSAG, conventional FM scanner, wideband T2
  capture-only, baseband recording) still run cleanly because the
  warning is gated on `len(systems) > 0`.

## [v0.2.3] — 2026-05-26

The "multi-consumer SDR + new operator panels" release. The new
iqtap broker (#365) made multi-consumer SDR fan-out possible without
forking IQ streams in each subscriber, which immediately unlocked a
batch of new operator-console capabilities: a Constellation viewer
that renders live IQ scatter alongside decode (#370), a CC Activity
panel that filters the events stream down to control-channel chatter
(#369), a UI-managed Bookmarks frequency manager backed by a new
SQLite table (#368), spectrum-panel click-to-tune + bookmark markers
(#371), a Hamlib `rigctld` TCP server for external amateur tooling
(Cloudlog, GridTracker, PSTRotator, `rigctl(1)` — #367), and a
remote `rtl_tcp` driver mounting any number of remote SDR servers as
virtual tuners alongside locally-attached USB dongles (#366). POCSAG
paging landed as the first two slices of Phase 3 of the
trunking-adjacent feature plan (#365): the BCH(31,21) FEC + codeword
wrapper + numeric / alphanumeric message decoders shipped as a
pure-protocol slice (#372), and the syncer + page assembler + bus /
log / REST / web panel scaffold plugged it into the operator surface
(#373); the DSP receiver wiring landed the following day in v0.2.4.
The wideband channelizer gained DMR Tier III control-channel support
(#363) and per-channel `ClockGain` matching the dedicated-dongle
path (#364) so wideband-hosted DMR repeaters lock as cleanly.
Windows 11 RTL-SDR driver-binding woes got a diagnostic answer
(`gophertrunk sdr doctor` — #359) since Windows has no equivalent
of `USBDEVFS_DISCONNECT`. Airspy R2 open ordering on Windows fixed
(#358) so it stops failing with `device disconnected` when
`sdr list` did detect the dongle. And the stuck voice-chain footgun
(#356) closed: the four voice composers now gate `Engine.Touch` on
actual decoder progress so the 30 s inactivity watchdog can fire
and release the bound voice SDR when transmission stops.

### Added

- **POCSAG syncer + page assembler + bus event + SQLite log +
  web panel.** Second slice of Phase 3 (#365), building on the
  protocol layer landed in #372. The new `pocsag.Syncer`
  consumes a packed bit stream, locks on the POCSAG sync
  codeword (with polarity-inverse fallback so a flipped FM
  demod still works), carves batches, decodes through
  BCH(31,21), and reassembles pages by correlating address +
  message codewords. Pages publish on a new
  `events.KindPagerMessage` bus event; a new SQLite `pager_log`
  table persists them; `GET /api/v1/pager/messages?limit=N`
  returns the most recent rows; `/pagers` web panel renders the
  live list (received time, RIC, function code, encoding, body,
  bit-error count). DSP wiring (FM demod → bit slicer →
  `Syncer.Push`) is the remaining piece and lands in a focused
  follow-up PR. See [docs/pocsag.md](docs/pocsag.md).
- **POCSAG paging protocol layer.** First slice of Phase 3 of the
  trunking-adjacent feature plan (#365). Adds BCH(31,21)
  encode/decode (corrects up to 2 bit errors per codeword) plus
  the POCSAG-specific codeword wrapper (sync `0x7CD215D8` + idle
  `0x7A89C197` recognition, trailing overall-parity check,
  address/message/function decoding), batch carve-up (sync + 16
  codewords × 8 frame slots, full-RIC reconstruction from the
  18-bit address-codeword field + slot index), and the
  numeric (CCIR 584 extended BCD: 0-9, *, U, space, -, ), ( ) +
  alphanumeric (7-bit LSB-first ASCII) message decoders. Pure
  protocol — the DSP wiring (FM demod → bit slicer → sync
  detector → batch decoder → bus event → SQLite log → web/TUI
  panel) lands in a focused follow-up PR. See
  [docs/pocsag.md](docs/pocsag.md).
- **Spectrum panel: click-to-tune + bookmark markers.** Closes the
  click-to-tune TODO from the bookmarks PR (#368). Clicking
  anywhere on the waterfall canvas now posts the bin's centre
  frequency to a new `POST
  /api/v1/spectrum/devices/{serial}/tune` endpoint and the SDR
  retunes immediately. The bookmarks list is polled every 30 s
  and rendered as small cyan ticks across the top of the
  waterfall wherever a bookmark frequency falls inside the visible
  band. Tune goes through the iqtap broker so the frequency stays
  coherent across the spectrum, constellation, rigctld, and CC
  decoder views, and survives `pool.Reacquire`.
- **Constellation viewer.** New web panel at `/constellation` that
  renders a live 2D scatter of decimated IQ samples (2 ksps
  default). Brighter dots = newer samples; reference rings at
  |z|=0.5 and |z|=1.0; per-frame dBFS energy banner. Identifies
  signal shape visually — PSK clusters, FSK arcs, AM rotation,
  noise circles, DC bias, frequency-offset spirals — without
  launching a separate SDR receiver alongside GopherTrunk. Builds
  on the iqtap broker (PR #365) so multiple subscribers share the
  same SDR's IQ stream without disturbing decode.
  `internal/dsp/diag` adds a pure-Go stride decimator + per-frame
  energy estimator; `WS /api/v1/diag/iq?device=...&rate=2000`
  exposes it. See [docs/constellation.md](docs/constellation.md).
- **CC Activity panel.** New web panel at `/cc` that filters the
  events stream down to control-channel chatter: voice grants,
  affiliations, registrations, patches / dynamic regroups, talker
  aliases, CC lock / loss, and call start/end. Per-row rendering
  pulls the right detail out of each payload (talkgroup + source
  + frequency + tags for grants, member count for patches,
  response codes for affiliations, the alias string for talker
  aliases). Kind + system substring filters narrow the view; a
  pause button freezes the display without disconnecting the
  bus. Pure filter view over events already on the bus — no new
  bus kinds or storage.
- **Bookmarks / frequency manager.** UI-managed conventional
  channel list (marine VHF, NOAA weather, FRS/GMRS, repeater
  outputs, public-safety conventional fall-backs) backed by a new
  `bookmarks` table in the daemon's SQLite database. Each row
  carries name, frequency, mode, optional CTCSS / DCS, freeform
  notes, and an operator-defined group tag. REST endpoints under
  `/api/v1/bookmarks` (read open; create / update / delete gated
  the same as every other write route); web panel at
  `/bookmarks`. Mutations publish `bookmark.{created,updated,
  deleted}` events on the bus so SSE / WS subscribers refresh
  without polling.
- **Hamlib `rigctld` TCP server.** Opt-in (`api.rigctld:
  "127.0.0.1:4532"`) endpoint speaking the standard rigctld wire
  protocol so external amateur-radio tooling (Cloudlog,
  GridTracker, PSTRotator, satellite trackers, `rigctl(1)`) can
  read and set the control SDR's frequency without learning the
  GopherTrunk REST API. Implements the ~10 commands real clients
  send (`F` / `f`, `M` / `m`, `V` / `v`, `T` / `t`, `chk_vfo`,
  `dump_state`, `q`); unknown commands return `RPRT -1` per
  Hamlib's "unsupported" convention. RX-only backend — `set_ptt 1`
  is rejected. Tuning routes through the iqtap broker so external
  retunes stay coherent with the spectrum panel's frequency axis
  and survive USB-disconnect cycles. See
  [docs/rigctld.md](docs/rigctld.md).
- **Remote `rtl_tcp` SDRs.** A new `rtltcp` driver mounts any number
  of remote `rtl_tcp` servers as virtual tuners alongside locally-
  attached USB dongles. The driver speaks the well-known librtlsdr
  wire protocol (12-byte `RTL0` header, u8 IQ stream, 5-byte command
  packets) used by SDR++, Gqrx, and OpenWebRX, so any host running
  `rtl_tcp` can publish its dongle to the daemon. Configure under
  `sdr.rtl_tcp` in `config.yaml`; each entry carries `addr`,
  optional `serial`, `role`, `ppm`, `gain`, `bias_tee`, and
  `connect_timeout_ms`. Pool roles, broker fan-out, baseband
  recording, and the live spectrum panel all work against remote
  sources just like local ones. Plaintext on the wire — restrict
  to trusted networks or wrap with SSH/WireGuard/Tailscale. See
  [docs/hardware.md](docs/hardware.md).
- **`role: wideband` SDR devices — one dongle, many DMR Tier II
  repeaters and DMR Tier III control channels.** A single SDR pinned
  to a centre frequency now decodes every conventional DMR repeater
  AND a DMR Tier III control channel inside its IQ bandwidth (e.g.
  several 12.5 kHz carriers within a 2.4 MHz IQ window around
  453 MHz), no extra hardware needed. Add a `role: wideband` entry to
  `sdr.devices` with a `center_freq_hz` and a `channels: [...]` list
  binding each frequency to a `trunking.systems` entry; per channel,
  systems with `protocol: dmr-tier2` get a Tier II `ConventionalChannel`
  state machine, systems with `protocol: dmr` get a Tier III
  `ControlChannel` (channel frequency must match one of the system's
  `control_channels`). T2 and T3 can mix on the same dongle. The
  daemon's `internal/scanner/widebandt2` engine fans the dongle's IQ
  out via the `internal/dsp/tuner` package (DDC-per-channel or shared
  polyphase channelizer, picked by channel count). See
  [`docs/hardware.md` § Sharing one dongle across multiple repeaters](docs/hardware.md)
  and `samples/dmr-tier2-multichannel/`. Tier III voice grants still
  route through the existing physical voice pool (a `role: voice`
  SDR follows the call); decoding T3 voice directly on the wideband
  dongle via a virtual voice pool is the next planned step (landed
  in v0.2.4 as #386).
- **`gophertrunk sdr doctor` — per-dongle driver-binding report.**
  Many Windows 11 users reported their RTL-SDR dongles weren't being
  recognized despite appearing in Device Manager, mirroring the
  Linux kernel-driver collision fixed in v0.2.2. Windows has no
  equivalent of `USBDEVFS_DISCONNECT` (you can't programmatically
  rebind a USB function driver), so the fix is diagnostic rather
  than mechanical: a new `sdr doctor` subcommand walks the OS USB
  tree, reads the bound function driver via SetupAPI
  (`SPDRP_SERVICE` / `SPDRP_DEVICEDESC`) on Windows or the
  interface-0 sysfs symlink on Linux, and prints a row per dongle
  with an actionable next step (run Zadig; pick Interface 0 not
  the composite parent; re-target WinUSB instead of libusbK;
  blacklist `dvb_usb_rtl28xxu`; etc.). Read-only — safe to run as
  a regular user alongside a live daemon.
- **Smarter `WinUsb_Initialize` error on Windows.** The error now
  embeds the currently-bound driver name and points the operator at
  `sdr doctor`, replacing the generic "driver not bound? run Zadig"
  message that gave the user no insight into what to actually fix.
- **Windows 11 driver-binding troubleshooting section** in
  `docs/user-guide-windows.md` § 4.2, covering Core Isolation /
  Memory Integrity, Smart App Control, Driver Signature Enforcement,
  Windows Update DVB-driver re-binding, multi-dongle gotchas,
  composite-device interface selection, libusbK / libusb-win32
  mistakes, USB Selective Suspend, xHCI controller quirks,
  antivirus blocking, Windows S mode, and Group Policy device-install
  restrictions.

### Fixed

- **Wideband DMR receiver loop-gain now matches the single-channel
  ccdecoder path.** The Stage 2 / Stage 3 wideband engine was
  instantiating `dmr/receiver.Receiver` with the default
  `ClockGain: 0.05`, which the existing ccdecoder pipelines
  explicitly lowered (0.015 for Tier II, 0.025 for Tier III) because
  the default doesn't reliably lock the Mueller-Müller clock loop on
  T2/T3 symbol distributions. The wideband engine now picks the
  right value per channel based on the system's tier, so wideband-
  hosted DMR repeaters lock as cleanly as the dedicated-dongle path.
  Verified by a new in-package end-to-end test in
  `internal/scanner/widebandt2/engine_e2e_test.go` that feeds
  synthesized Voice LC Header IQ through the engine and asserts a
  grant event lands on the bus.
- **trunking/composer**: Voice chains no longer keep a call alive
  forever via an unconditional 1 s heartbeat. The four chains
  (P25 Phase 1, P25 Phase 2, DMR, NBFM) now gate `Engine.Touch` on
  actual decoder progress — an LDU / superframe / voice subframe /
  PCM batch — so the 30 s inactivity watchdog can fire and release
  the bound voice SDR when transmission stops. Before this fix a
  stalled decoder (simulcast garbage, vocoder hang) refreshed
  `LastHeardAt` every tick regardless of whether any voice frames
  were decoded, leaving the active call permanently locked on a
  single talkgroup and every subsequent grant logging "no voice
  device available for grant" (issue #356, reporter @KN4MSH).
- **config**: New `trunking.call_timeout_ms` knob lets operators
  tune the watchdog timeout (still 30 s by default). Useful on
  systems with consistently clean signaling (lower for snappier
  teardown) or chatty channels with long transmission pauses
  (higher). Issue #356.
- **airspy**: Defer `SET_SAMPLE_TYPE` from `Open()` to `StreamIQ()`,
  matching libairspy's open ordering (`GET_SAMPLERATES` IN first,
  no vendor OUT during open). Fixes Airspy R2 failing to open on
  Windows with `winusb: WinUsb_ControlTransfer OUT: usb: device
  disconnected` even though `sdr list` detected the device
  (issue #270, reporter @VA7DBI).
- **windows usb backend**: Stop folding `ERROR_GEN_FAILURE` into
  `ErrDeviceGone`. That conflation printed "usb: device
  disconnected" for what is actually a firmware NAK / stalled
  pipe / wrong-driver-bound condition, and actively misled the
  issue #270 reporter. The error now names the Win32 code and
  suggests re-binding via Zadig.

## [v0.2.2] — 2026-05-25

Operational-recovery + Mt Anakie follow-up release. The reporter in
issue #345 — a NESDR SMArt v5 dropping off the USB bus multiple
times per day — was the proving ground for a full USB-disconnect
recovery suite: the bulk-IN reaper-death channel now surfaces silent
stalls through the ccdecoder retry loop, control SDRs reacquire by
serial without a daemon restart, voice SDRs reacquire on grant-time
tune failure, and a new SDR-pool watchdog re-enumerates registered
drivers periodically so a missing serial is re-bound the moment it
reappears. The same Mt Anakie site exposed two more P25 control-
channel gaps that v0.2.1's BCH + TSBK fixes uncovered: the site
broadcasts the TDMA `IdentifierUpdate` opcode (0x33 — v0.2.1 only
wired the VUHF variant 0x34), and grants arrive on channel IDs
before the matching IDEN_UP TSBK lands, so a pending-grant ring
(plus a config-driven band-plan seed for sites that never broadcast
some IDs at all) now drains every grant against the freshly-applied
slot. P25 calls also surface ALGID / KID end-to-end — log lines,
TUI, and both web panels render the algorithm name (`0x84
(AES-256)` / `0x81 (DES-OFB)` / `0xAA (ADP/RC4)`) the instant the
LDU2 Encryption Sync lands rather than just an opaque `enc=true`
flag. Web operator-console polish: empty WACN / SystemID / RFSS /
Site fields in the system detail modal now explain *why* they're
empty (control-channel hunt state). Repo polish: README trimmed
from 2,826 → ~210 lines with the long-form Status and Roadmap
chapters extracted into their own pages, the docs nav surfaces
previously-orphan pages (launcher, live-edits, DMR encryption,
release process), and the Dockerfile bumps to `golang:1.25` so
builds stop silently downloading the newer toolchain at every run.

### Added

- **TDMA `IdentifierUpdate` (TSBK opcode 0x33) wired through the
  Phase 1 dispatcher (issue #345).** v0.2.1 added the FDMA-
  flavoured VUHF variant (0x34, channel IDs 2 / 3 / 4 / 6 / 7 /
  8 / 14 / 15); the Mt Anakie site survey confirmed it broadcasts
  IDEN_UP for id=10 only as the TDMA variant (0x33, covering ids
  0 / 1 / 5 / 9 / 11 / 12 / 13), which the dispatcher silently
  ignored. Every Phase 2 grant on a TDMA id was black-holing with
  `decode.error stage=no-bandplan`. `ParseIdentifierUpdateTDMA`
  mirrors the VUHF bit packing (the on-air frequency-field layout
  per TIA-102.AABF Table 14 is identical; only byte 0's lower
  nibble differs — channel-type code vs bandwidth code), and
  channel-type → bandwidth mapping covers the documented Phase 2
  codes (0x1 → 6.25 kHz, 0x2 → 12.5 kHz, 0x3 → 6.25 kHz). Mt
  Anakie id=10 + num=176 now resolves to 468.6125 MHz.

- **Per-channel-ID deferred grant queue (issue #345).** Grants
  that reference a `BandPlan` channel ID before the matching
  `IdentifierUpdate` TSBK lands are now held in a bounded ring
  (cap 4 per ID, 5 s TTL) instead of dropping with
  `decode.error stage=no-bandplan`. When the IDEN_UP arrives the
  ring drains and re-publishes every queued grant through
  `publishVoiceGrant` against the freshly-applied slot. Covers
  the race where IDEN_UP cadence is slower than the first grant
  after CC lock.

- **Config-driven P25 band-plan seed.** New `p25_band_plan` list
  on `SystemConfig` with `channel_id` / `base_hz` / `spacing_hz`
  / `tx_offset_hz` / `bandwidth_hz` fields, validated for range
  and duplicates. The Phase 1 pipeline factory calls
  `BandPlan.Apply` for each entry at startup so sites that never
  broadcast IDEN_UP for a given channel ID can still resolve
  grants. Over-the-air IDEN_UPs override seeded entries through
  the same `Apply` path — entries are a floor, not a ceiling.

- **P25 ALGID / KID encryption metadata surfaced end-to-end
  (closes #353).** Phase 2 was already populating `Grant.ALGID`
  / `KID` but nothing downstream consumed them; Phase 1 carried
  them as zero until the LDU2 Encryption Sync arrived after
  voice acquisition. A new `KindCallEncryption` event lets the
  voice composer publish ALGID/KID the instant the LDU2 lands;
  the engine updates the bound `ActiveCall.Grant` via a new
  `VoicePool.UpdateEncryption` helper and republishes through
  the events bus. Wire-format additions cover REST/SSE
  (`GrantDTO`, `CallEncryptionDTO`), gRPC (pb `Grant` message),
  the TUI client mirror, and the web SPA (`GrantDTO`,
  `CallRow`, new `CallEncryptionEvent`). A new P25 algorithm-
  name registry renders `0x84 (AES-256)` / `0x81 (DES-OFB)` /
  `0xAA (ADP/RC4)` uniformly across the log line, the TUI
  active-call flag column, and both web panels' pills + detail
  views. Storage schema already had the columns.

- **SDR-pool periodic watchdog + voice-pool reacquire hook
  (issue #345).** Following the control-SDR re-acquire path
  shipped in PR #349, the same recovery now extends to voice
  dongles and to idle devices. When `VoicePool.Bind`'s
  `SetCenterFreq` fails — typically because a voice dongle
  disconnected between calls — the pool's new reacquire hook
  (wired by the daemon to `sdr.Pool.Reacquire`) re-opens the
  device by serial, swaps the fresh `Tuner` into the
  `VoiceDevice`, and retries the tune once before the call
  drops. Independently, the SDR pool runs a periodic watchdog
  (`sdr.watchdog_interval_ms`, default 30 s, opt-out via `-1`)
  that re-enumerates registered drivers, surfaces missing
  serials via `KindSDRDetached`, and calls `Pool.Reacquire` the
  moment a previously-missing serial reappears — so the next
  consumer touches a live handle instead of paying the
  reacquire round-trip mid-use. The watchdog only acts on the
  missing → reappeared transition: continuously-present devices
  are never touched.

- **Empty WACN / SystemID / RFSS / Site fields on the web
  systems detail modal now explain *why* they're empty (#342).**
  Those four identity fields populate from decoded P25 status
  broadcasts (TSBK 0x3A / 0x3B), not config, so they're empty
  until the control channel is locked and the broadcasts
  arrive. The detail modal used to show a bare em-dash, leaving
  operators unable to tell config mistakes from "not yet
  decoded". The scanner snapshot (`hunting` / `locked` / other)
  now drives per-field hint copy through a new `DetailField`
  `emptyHint` prop, pulled from the Systems-panel poll so the
  hint stays correct without visiting the Scanner page first.

### Fixed

- **Control SDR USB disconnect / re-enumerate now recovers
  in-process without a daemon restart (issue #345).** PR #348
  surfaced the silent-stall failure through the ccdecoder retry
  loop and escalated to a fatal exit so systemd / docker could
  restart the process; on a dongle that disconnects repeatedly
  (the reporter in issue #345 saw multiple drops per day on a
  NESDR SMArt v5) that meant the daemon kept exiting. The retry
  loop now first asks the `sdr.Pool` to re-acquire the control
  device by serial: best-effort close of the dead handle,
  driver re-enumerate, fresh `Open()` by the new USB index,
  sample rate + per-device Hint (PPM, gain, bias-tee) re-
  applied to the new handle, `Device` swapped in place in the
  `PoolEntry`, and `KindSDRDetached` + `KindSDRAttached` events
  republished so the API / TUI / web snapshot reflect the
  swap. `cchunt.Supervisor.SwapTuner` feeds the fresh handle to
  in-flight hunters by closing any armed retune channels so the
  next hunt round picks up the new tuner. The existing
  1 s / 2 s / 5 s / 10 s retry budget still applies — if the
  device stays gone after re-enumerate or `Open` fails, retries
  exhaust and the daemon still escalates to a clean fatal for
  the supervisor restart path.

- **`ccdecoder.StreamIQ` open-time errors now classify as
  `ErrIQStreamClosed` so the retry loop recovers (issue #345).**
  After the v0.2.1 retry path shipped, the reporter still saw
  the daemon's ccdecoder silently exit on a real RTL-SDR USB
  disconnect: the reaper would die mid-stream returning
  `ErrIQStreamClosed`, the retry loop would rebuild the decoder
  against the same dead `Tuner`, the rebuilt `StreamIQ` would
  fail with `usb: device disconnected` at the control-transfer
  `ResetBuffer` step, and the retry loop's `errors.Is` against
  `ErrIQStreamClosed` would miss. Non-context `StreamIQ` open
  errors are now wrapped as `%w: %w` against
  `ErrIQStreamClosed` so both shapes (mid-stream EOF and
  open-time `device disconnected`) classify the same way; the
  underlying error stays inspectable via `errors.Is` for the
  root cause.

- **USB bulk-IN reaper death now surfaces to the decoder
  instead of stalling silently (issue #345).** The shared
  bulk-IN reaper goroutine on every platform (linux / windows
  / darwin) used to exit silently when every URB became
  unrecoverable, leaving the driver's IQ consumer channel
  neither sending nor closed. ccdecoder's `select` blocked on
  the dead stream forever, `decoder.pump` stopped running, and
  every downstream `events.Publish` froze — the daemon went
  idle at 0% CPU with `gophertrunk_events_total` counters
  stuck, alive but inert. A new
  `usb.Transport.StartBulkIn.onStreamDead` callback fires
  exactly once when the reaper exits without `StopBulkIn`;
  each hardware driver (purego / airspy / airspyhf / hackrf)
  wires it into its existing cleanup goroutine via a
  `streamDead` channel + `sync.Once` so the consumer channel
  always closes — exactly once — on either ctx-cancel or
  reaper death. `ccdecoder.Run` then returns
  `ErrIQStreamClosed` on unexpected EOF, hitting the backoff-
  driven restart loop above (1 s / 2 s / 5 s / 10 s, with the
  attempt counter reset after a 60 s healthy run).

### Changed

- **README trimmed from 2,826 → ~210 lines.** The long-form
  "Status & known gaps" extracted into a new `docs/status.md`,
  the "Roadmap" into a new `docs/roadmap.md`, and the inline
  "Recently shipped" log removed because it duplicated
  `CHANGELOG.md`. Chapters that already live under `docs/` (TUI,
  Web console, API auth, FEC opt-outs, Repository layout,
  encyclopedic Quick Start) are now linked rather than
  duplicated. Nav (`docs/_data/nav.yml`) surfaces previously-
  orphan pages: launcher, live-edits, DMR encryption, release,
  and the new status / roadmap pages. Added Jekyll front matter
  to `launcher.md` and `dmr-encryption.md` so they render under
  the right group.

- **Dockerfile bumped `golang:1.24` → `golang:1.25`** to match
  `go.mod`'s Go 1.25.0 / toolchain 1.25.10. Builds were
  silently downloading the newer toolchain at every run.
  `CONTRIBUTING.md` bumps "Go 1.24+" → "Go 1.25+" to match.
  `.gitignore` now excludes `.env` / `.env.*` since
  contributors occasionally drop streaming credentials there
  while iterating. A new minimal
  `.github/pull_request_template.md` covers scope, test plan,
  breaking changes, and the docs/CHANGELOG checklist.

## [v0.2.1] — 2026-05-24

P25-on-live-air follow-up release, fixing every NID/TSBK-decode
bug that surfaced once real captures from the Mt Anakie site
went through the pipeline that landed in v0.2.0. The BCH(63,16,11)
generator polynomial is now spec-correct (was wrong by 10 exponents
against TIA-102.BAAA Annex A — synthetic round-trip tests had passed
because encoder + decoder shared the same wrong polynomial), the
TSBK CRC verifier switches to the augmented variant per TIA-102.AABF
(the previous CRC-CCITT/FALSE rejected clean Viterbi output), and
the VHF / UHF `IdentifierUpdateVUHF` band-plan opcode (0x34) is
wired into the dispatcher so UHF P25 sites resolve grants without
stalling on `no-bandplan`. A new C4FM symbol-AGC keeps the matched-
filter outer-symbol centres scaled correctly on real RTL-SDR
captures, and the offline `gophertrunk replay` / `iq-diag` tool
grows a TSBK dump + per-instance NID-search span so stubborn
captures are debuggable without a radio on the bench. Operator-
visible polish: the daemon's blank 404 at `/` (when a binary was
built without first running `make web-build`) now serves an HTML
page explaining the fix; `make dist` is the one-shot build target
that always embeds the SPA; duplicate SDR serials in `sdr.devices`
are caught at config-validation time with both indices named;
WinUSB `ERROR_ACCESS_DENIED` on Windows gets a remediation hint
pointing at other SDR apps; `internal/version` now auto-stamps
from Go's VCS info on a bare `go build`, so the version string is
no longer a useless `dev` when an operator skipped `make build`.

### Added

- **P25 Phase 1 `IdentifierUpdateVUHF` (TSBK opcode 0x34) wired
  through the dispatcher — UHF P25 sites resolve voice grants
  without stalling on `no-bandplan`.** The 0x34 opcode constant
  was already defined in `internal/radio/p25/phase1/opcodes.go`,
  but it had no parser and no `switch` case, so `IDEN_UP_VUHF`
  TSBKs arriving from a VHF / UHF site were silently dropped —
  the `BandPlan` stayed empty and every subsequent
  `GroupVoiceChannelGrant` emitted `decode.error
  stage=no-bandplan`. The CC lock itself worked fine; the failure
  was downstream of the lock and invisible without inspecting the
  events bus. `ParseIdentifierUpdateVUHF` /
  `AssembleIdentifierUpdateVUHF` decode the VHF/UHF bit packing
  per TIA-102.AABF Table 14a (4-bit `BW` lookup → 6.25 / 12.5 kHz
  per Table 16, 1-bit sign + 13-bit magnitude `TxOffset` whose
  unit is the channel step rather than a fixed 250 kHz, plus the
  same 10-bit `STEP × 125 Hz` and 32-bit `FREQ × 5 Hz` as the
  0x3D variant) and populate the existing `IdentifierUpdate`
  struct, so `BandPlan.Apply` / `BandPlan.Frequency` need no
  change. Cross-checked bit-by-bit against OP25
  (`op25/gr-op25_repeater/apps/trunking.py` `iden_up vhf uhf`)
  and SDRTrunk (`FrequencyBandUpdateVUHF.java`). Round-trip tests
  cover both negative offset (the typical UHF -5 MHz case) and
  positive offset (sign-bit coverage); a new end-to-end test
  feeds a VUHF `IdentifierUpdate` plus a subsequent grant through
  the real `ControlChannel.Process` chain and asserts the grant
  resolves to the expected frequency rather than falling to
  `decode.error`.

- **C4FM symbol-AGC on the P25 Phase 1 receive path (issue
  #275).** The P25 receive filter (`P25C4FMRxTaps`) is normalised
  to a DC gain of `sps`, so on real RTL-SDR captures the matched-
  filter outer-symbol centres land at `sps × 2π·deviation /
  sampleRate` radians — orders of magnitude larger than the
  ±3/±1 dibit decision boundaries the slicer expects. A per-
  symbol AGC now scales the matched-filter output back into the
  slicer's expected range, which is what made the BCH-decode
  fixes below visible on live air rather than just on synthetic
  modulator round-trip tests.

- **Offline `gophertrunk replay` / `iq-diag` tool grows TSBK dump
  + per-instance NID-search span (issue #275).** `replay -in
  capture.iq -diag` now appends the first 24 TSBK dibits at each
  perfect-distance FSW, which distinguishes a periodic fixed
  beacon (identical NID + identical TSBK) from a real CC
  (identical NID + varying TSBK) without running the trellis
  decoder. A new `-nid-search-span N` flag widens the
  NID-alignment search beyond the production default (±6 dibits)
  as a bisect knob for stubborn captures; the production
  `ccdecoder` is unchanged (zero in `Options` falls back to the
  default span). The tool is now documented in the README and
  `docs/hardware.md` so operators can use it without re-reading
  source.

- **`make dist` one-shot release-build target.** `make dist`
  runs `web-build` then `build` so the daemon binary always
  embeds the SPA; `make cross-build`, `make release-dry-run`,
  and `make run` now depend on `web-build` for the same reason.
  Closes the v0.1.x footgun where `go build ./cmd/gophertrunk`
  without first running `make web-build` produced a binary that
  silently 404'd at `/` (see Fixed below).

### Fixed

- **P25 Phase 1 BCH(63,16,11) generator polynomial was wrong by
  10 exponents against TIA-102.BAAA Annex A (issue #275).**
  `bch6316Generator` was `0xF391E2F34B99`; the spec polynomial —
  the product of the minimal polynomials of α, α³, α⁵, …, α²¹
  over GF(2⁶) with primitive `p(x) = x⁶ + x + 1` — is
  `0xCD930BDD3B2B`. Synthetic-modulator round-trip tests passed
  because the encoder and decoder both used the wrong polynomial,
  so the bug was invisible until the Mt Anakie capture went
  through the live pipeline (197/197 NID failures with the wrong
  polynomial, 195/197 clean decodes with the spec one). Per-DUID
  parity tables are now derived from the spec polynomial as well.
  A test shim with the old wrong polynomial hardcoded inline has
  been removed from `motorola/process_test.go` so the test
  exercises the same code path the daemon does.

- **P25 Phase 1 TSBK CRC verifier now uses the spec-correct
  augmented variant per TIA-102.AABF (issue #275).** The original
  trailer code used the "CRC-CCITT/FALSE" variant (init=0xFFFF,
  no final XOR, trailer stored inverted). The P25 spec — cross-
  checked against OP25 (`crc16_ccitt_xor`) and SDRTrunk
  (`CRCP25.checkCRCCCITT`) — uses the **augmented** variant
  (init=0xFFFF, the trailer participates in the LFSR shift, no
  final XOR or inversion). With PR #337's BCH polynomial fix
  alone, the Mt Anakie capture's TSBKs all came out of the
  trellis decoder with metric=0 (clean Viterbi path) but still
  failed CRC; with this fix the CRC verifier agrees with the
  trellis decoder and the TSBKs actually decode.

- **Motorola Type II patch members no longer emitted as
  triplicated talkgroup IDs (`[32501 32501 32501]`) — issue
  #275.** Audit ruled out a parser bug: `AsMotorolaPatchGroup`
  correctly reads three independent 16-bit fields, and the
  on-air payload bytes really are `0x7EF5` triplicated (Motorola
  pads short patch lists with the first member). The parser now
  deduplicates members on parse so a one-member patch is reported
  as one member instead of three.

- **Daemon now serves a helpful HTML page (not a blank stdlib
  404) at `/` when the SPA isn't embedded (issue #290).**
  `//go:embed all:dist` snapshots `web/dist/` at Go compile time,
  so a binary built without first running `make web-build`
  embeds only the `.gitkeep` sentinel and silently 404s at `/`.
  The 404 body now explains the cause and points at `make dist`;
  status code stays 404 so proxies/healthchecks are unaffected.
  Combined with the new `make dist` target above, the case
  shouldn't arise for release binaries.

- **`sdr.devices` config now rejects duplicate device serials at
  validation time (issue #333).** A Windows user listed the same
  RTL-SDR serial twice (control + voice) and the pool silently
  collapsed the hint, leaving WinUSB to fail the second
  `CreateFile` with `ERROR_ACCESS_DENIED` ("Toegang
  geweigerd") — a cryptic OS-level error that obscured a config
  mistake. `config.Validate()` now rejects duplicate serials in
  `sdr.devices` with a message naming both offending indices and
  explaining the one-SDR-per-role rule, and the RTL-SDR USB open
  path emits a remediation hint on Windows
  `ERROR_ACCESS_DENIED` pointing at other SDR apps that might
  be holding the dongle.

- **`internal/version` auto-stamps from Go's VCS info on a bare
  `go build` (issue #275).** Without the Makefile's `-ldflags`
  injection the version package stayed at its zero defaults
  (`Version="dev"`, `Commit=""`, `BuildTime=""`) and the
  `ccdecoder: p25/phase1 pipeline configured` log line printed
  `build=dev` even when source HEAD was a real commit. The
  package now falls back to `debug.ReadBuildInfo()` for both
  commit and build time when ldflags were not set, so issue-#275
  retest cycles where operators paste log excerpts always carry
  identifying build provenance. The Makefile-injected values
  still take precedence in production / release builds.

- **`TestDaemonCCDecodesDPMR` integration deadline is no longer
  flaky under `-race`.** dPMR runs at half the symbol rate the
  sibling P25 / DMR / NXDN tests use (2400 vs 4800 sym/s), so
  the same mock-SDR IQ chunk carries half the dibits per second
  and the cold-start path occasionally exceeded the 5 s lock
  deadline on slower hardware (~3% under `-race`). The deadline
  is now 30 s; steady-state lock time is still ~0.4 s, so the
  bump only affects worst-case slow paths.

## [v0.2.0] — 2026-05-23

SDR-fleet + DMR-voice + P25-lock release. The pure-Go SDR
backend grows from RTL-SDR-only into a full fleet — HackRF One
/ Jawbreaker / Rad1o, Airspy R2 / Mini, and the entire Airspy
HF+ family all gain native drivers with no `libhackrf` /
`libairspy` / `libairspyhf` at build or runtime, so the
single-static-binary guarantee holds across every supported
front-end. DMR gains its missing voice path: an AMBE+2 3600 ×
2450 vocoder decodes Tier II / Tier III voice superframes to
WAV. P25 Phase 1 control-channel lock on live air gets the
final attention pass it needed — NID-alignment search after
FSW, TSBK-CRC corroboration for marginal NIDs, restricted C4FM
rotation set, and a per-dibit error-pattern diagnostic that
makes lock failures debuggable from the log. A new
`gophertrunk replay` subcommand decodes captured wideband IQ
offline so issue triage doesn't need a radio on the bench.
RTL-SDR's classic "device busy" failure mode is gone — the USB
layer now auto-detaches the bound `dvb_usb_rtl28xxu` kernel
driver the way `libusb` does for `librtlsdr`, so the daemon
opens dongles out of the box without first blacklisting the
DVB module.

### Added

- **Airspy HF+ Discovery / Dual Port / legacy HF+ pure-Go driver.**
  New `internal/sdr/airspyhf` package implements the `sdr.Driver` /
  `sdr.Device` interfaces on top of the same pure-Go USB transport
  (USBDEVFS / WinUSB / IOKit) the RTL-SDR / HackRF / Airspy drivers
  use — no `libairspyhf` at build or runtime, the zero-CGO
  single-binary guarantee still holds. The driver speaks the
  documented libairspyhf USB vendor protocol (RECEIVER_MODE,
  SET_FREQ, GET_SAMPLERATES, SET_HF_AGC, SET_HF_ATT, SET_HF_LNA,
  SET_BIAS_TEE, GET_VERSION_STRING) and decodes the HF+'s
  interleaved int16 IQ payload into complex64. All three known
  variants (Discovery, Dual Port, legacy) enumerate on VID:PID
  `0x03eb:0x800c`; the USB descriptor's Product string drives the
  `TunerName` distinction. Coverage: 9 kHz – 31 MHz HF + 60 –
  260 MHz VHF; HF AGC plus a 0–48 dB attenuator (6 dB steps) and
  +6 dB LNA preamp. Registered on init so a blank import from
  `cmd/gophertrunk` is the only wiring needed. The wire protocol
  is unit-tested against `usb.MockTransport`; on-air validation
  against attached HF+ hardware is the documented follow-up.

- **HackRF firmware-aware identification.** The HackRF driver now
  reads `BOARD_ID_READ` and `VERSION_STRING_READ` at Open time and
  uses the firmware's self-reported identity (rather than the USB
  descriptor's Product string) to populate `sdr.Info.Product` as
  `HackRF One` / `HackRF Jawbreaker` / `Rad1o`. The running
  firmware version is appended to `TunerName` (`MAX2839+MAX5864
  (fw git-2024.02.1)`), and PortaPack / Mayhem builds are
  auto-detected and tagged with `+ PortaPack` so the operator can
  see at a glance which board is on which USB port. `Enumerate`
  also normalises Product based on the PID, so listings are
  consistent even before Open.

- **Airspy R2 vs Mini distinction in `TunerName`.** The Airspy
  driver now detects the `MINI` substring in the USB Product
  string at enumeration time and emits `R820T (Airspy R2)` or
  `R820T (Airspy Mini)` accordingly. Both variants share the same
  VID:PID, same R820T tuner, and same wire protocol — the split
  surfaces purely through the operator-visible label so multi-
  dongle pools can pick the right unit by name.

- **HackRF One and Airspy R2 / Mini pure-Go drivers.** New
  `internal/sdr/hackrf` and `internal/sdr/airspy` packages implement
  the `sdr.Driver` / `sdr.Device` interfaces on top of the same
  pure-Go USB transport (USBDEVFS / WinUSB / IOKit) the RTL-SDR
  driver uses — no `libhackrf` or `libairspy` at build or runtime,
  so the zero-CGO single-binary guarantee holds. The drivers speak
  the documented libhackrf and libairspy USB vendor protocols
  (transceiver / receiver mode, frequency, sample rate, LNA / VGA /
  mixer / amp / bias-tee gains, bulk-IN sample reaper with real-time
  decode of HackRF int8 IQ and Airspy INT16_IQ into complex64). Both
  register themselves with the SDR driver registry on init, so a
  blank import from `cmd/gophertrunk` is the only wiring needed. The
  wire protocols are unit-tested against `usb.MockTransport`; on-air
  validation against attached HackRF / Airspy hardware is the
  documented follow-up.

- **DMR voice decodes to playable WAV (issue #276).** The DMR
  voice path is now end-to-end: a Tier II / Tier III voice
  superframe decoder slices the AMBE+2 burst layout into the
  three 49-bit voice frames per burst, and a clean-room pure-Go
  AMBE+2 3600 × 2450 vocoder takes the on-air FEC-protected
  frames through soft-decision deinterleave → Golay(23,12,7) +
  Hamming(15,11,3) FEC → b₀…b₈ parameter extraction → MBE
  synthesis → 8 kHz PCM. The composer wires the chain into the
  recorder so a DMR voice grant now produces a WAV instead of an
  empty `.raw` sidecar. Encrypted DMR voice calls are detected
  (PI header keyword + signalling-flag check), tagged on the
  call record, and logged so an operator can tell at a glance
  why a recording is silent.

- **`gophertrunk replay` subcommand for offline IQ decoding.**
  A new top-level subcommand mounts a wideband IQ recording (the
  two-channel 16-bit WAV layout the daemon writes, or
  SDRtrunk's) into the SDR pool as a virtual tuner and runs the
  full decode pipeline against it with no radio attached. Issue
  triage (especially for #275) can now reproduce a control-
  channel-lock failure off a customer-supplied capture instead
  of needing the original site on the bench.

- **P25 Phase 1 control-channel lock on live air (issue #275).**
  Four targeted fixes to the NID acquisition path: (1) the
  alignment search now sweeps across symbols after the FSW
  rather than assuming bit-exact synchrony, fixing a class of
  marginal sites that previously never locked; (2) NID
  candidates with one or two residual bit errors are
  corroborated against the next TSBK's CRC before being accepted
  or rejected, so a single noisy NID dibit no longer drops the
  whole superframe; (3) the C4FM rotation set is restricted to
  the four physically realisable dibit phases, eliminating false
  locks on rotated noise; (4) on NID failure the decoder logs
  the per-dibit error pattern so a capture-driven debugger can
  see which specific symbols disagreed with the expected NID.
  At startup the `ccdecoder` now logs its NID-search parameters
  so the parameters used on a given run are visible in the log
  without having to read source.

- **DMR encryption guide.** A new
  [`docs/dmr-encryption.md`](docs/dmr-encryption.md) page
  documents the DMR encryption landscape (basic + enhanced
  privacy, ARC4 vs AES, key-management), what GopherTrunk does
  detect (the PI header, the signalling-flag bit, vendor key
  IDs) and what it deliberately does not do (decrypt without an
  operator-supplied key), with worked log examples.

### Fixed

- **RTL-SDR dongles now open even with the DVB kernel driver still
  bound.** On Linux the kernel binds `dvb_usb_rtl28xxu` (the DVB-T
  TV-tuner driver) to RTL-SDR dongles at plug time. An operator who
  hadn't blacklisted that module saw the daemon fail every device
  with `open device failed … claim interface 0: device or resource
  busy` followed by `SDR pool open failed … no SDR devices opened` —
  even though `sdr list` (which only reads USB descriptors) happily
  showed the dongles. The USB layer now detaches the bound kernel
  driver and retries the claim — the same auto-detach-kernel-driver
  behaviour `librtlsdr` gets from libusb — so GopherTrunk opens the
  dongle out of the box. Blacklisting the module is still recommended
  (it stops the kernel grabbing the device first) but no longer
  required. A claim error that survives the auto-detach now carries a
  hint that another user-space process is holding the dongle.
- **Empty talkgroup CSV no longer reported as a load failure.** A
  talkgroup CSV that existed but was empty (a freshly-touched
  placeholder, or a system whose talkgroups aren't catalogued yet)
  made the daemon log a scary `WARN talkgroup load failed … err="read
  csv header: EOF"`. An empty file is a legitimate "no talkgroups"
  state: `LoadCSV` now loads it cleanly as zero records, and preflight
  surfaces an actionable `talkgroup_file … is empty` warning instead.

## [v0.1.8] — 2026-05-21

P25 reception + voice-path release. The bulk of the work makes
trunked control-channel decode actually lock on live RTL-SDR
hardware (issue #275): IQ-stream channelization, cross-chunk
frame assembly, symbol-clock chunk-boundary fixes, a CQPSK / LSM
demodulator path with a blind equalizer and AGC for simulcast
sites, and coarse AFC for tuner carrier offset. On top of that,
P25 Phase 1 and Phase 2 are built out to functional SDRtrunk
parity with working voice decoding, and DMR gains a voice
decoding path (issue #276) where it previously decoded control
channels only. The web console's connect-time render loop and
WebSocket reconnect storm (issue #290) are both fixed.

### Added

- **Protocol-agnostic affiliation tracker.** A new
  `trunking.AffiliationTracker` maintains a live "which radio unit
  is on which talkgroup" table, fed by `KindGrant` (the grant's
  source/group is ground truth), explicit `KindAffiliation` events,
  and `KindUnitRegistration`. Because every protocol's grant carries
  a source and group, the table works uniformly across P25, DMR
  (all tiers and vendors) and NXDN with no per-protocol decoding.
  Idle units expire after a TTL. Served at `GET /api/v1/affiliations`.
- **Per-talkgroup mute and icon assignment.** A talkgroup can carry
  a `mute` flag (suppresses its calls from the live audio player
  while still following, recording and streaming them) and an
  `icon` name (the data model behind SDRtrunk's Icon Manager) — set
  via CSV column, JSON field, or `PATCH /api/v1/talkgroups/{id}`,
  and surfaced in the talkgroup API DTO.
- **Analog-trunking voice decoding.** Motorola Type II / SmartZone,
  EDACS, LTR and MPT 1327 calls now decode to audio through the
  composer's FM voice chain — they carry plain narrowband FM, so the
  existing FM chain is the correct decoder. EDACS ProVoice (digital,
  patent-encumbered) stays on the `.raw` sidecar path.
- **Outbound call streaming to aggregators and live audio
  servers.** Completed calls are now encoded to MP3 and streamed
  to external services, closing the largest functional gap
  against SDRtrunk. A new `internal/broadcast` subsystem
  subscribes to a `KindCallComplete` event the recorder
  publishes once a call's WAV is flushed, encodes the audio via
  a pure-Go MP3 encoder (`internal/voice/mp3`, no CGO), and
  fans the call out to every configured backend with bounded
  exponential-backoff retry. Four backends ship: Broadcastify
  Calls (two-step metadata + audio upload), RdioScanner
  (native call-upload API), OpenMHz, and live Icecast/ShoutCast
  (a continuous paced source connection topped up with silence
  between calls). Feeds are configured under a new `broadcast:`
  config section; each feed takes an optional `systems:` filter
  and a talkgroup can opt out of all feeds with `stream: false`
  in its CSV/JSON. Feed counters are exposed at
  `GET /api/v1/broadcast`.
- **Per-talkgroup recording assignment.** A talkgroup can now be
  flagged `record: false` (CSV column, JSON field, or
  `PATCH /api/v1/talkgroups/{id}`) to follow and play its calls live
  while writing no WAV/raw files for it — the recording analogue of
  the `stream` opt-out. Both `stream` and `record` are now surfaced
  in the talkgroup API DTO and accepted by the PATCH endpoint.
- **Decoded-message log.** A new optional `MessageLog`
  (`internal/log`) writes a human-readable, timestamped text log of
  every trunking event the bus carries — grants, control-channel
  lock/loss, affiliations, registrations, patches, talker aliases,
  locations, tone alerts, decode errors — the GopherTrunk analogue
  of SDRtrunk's per-channel decoded message log. The file rotates to
  `<path>.1` past a configurable size cap. Enabled via a new
  `log.message_log` config block.
- **GPS / location subsystem.** Geographic fixes a subscriber unit
  reports over the air now flow through a new `KindLocation` event
  (`trunking.Location` payload) to a `location_log` SQLite table and
  out via `GET /api/v1/locations` for map display. A new
  `internal/radio/location` package implements a strict NMEA-0183
  GGA/RMC parser — the format Tait CCDI and many MOTOTRBO GPS
  profiles transport verbatim — with checksum verification. The
  per-protocol binary GPS PDU extractors (P25 Motorola Unit GPS,
  L3Harris Talker GPS, DMR LRRP) and the web map page build on this
  backbone; their bit-exact wiring is pending capture validation.
- **DMR vendor-trunking recognition (FID-aware CSBK dispatch).**
  The Tier III control-channel decoder now dispatches each CSBK on
  its feature-set ID (FID) before opcode, so a Motorola or Hytera
  vendor CSBK is no longer misdecoded against the standard ETSI
  opcode table — previously a vendor CSBK whose 6-bit opcode
  collided with `0x30` would emit a bogus voice grant. Motorola
  Capacity Plus / Capacity Max voice grants (FID 0x10), which carry
  the ETSI-shaped 8-octet payload, now decode to real grants, and
  the Capacity Plus rest channel is tracked from its system-info
  CSBK. Connect Plus and Hytera XPT CSBKs are recognised and routed
  to a vendor handler; bit-exact decoding of those proprietary
  payloads is pending on-air capture validation.
- **Wideband baseband (IQ) recording and offline replay.** A new
  `internal/sdr/baseband` package adds two capabilities SDRtrunk
  has and GopherTrunk lacked. A `RecordingDevice` decorator tees a
  live tuner's IQ stream to a two-channel 16-bit WAV (in-phase in
  channel 1, quadrature in channel 2 — the same layout as
  SDRtrunk's baseband recordings). A `FileDriver` mounts those
  recordings (and SDRtrunk's) back into the SDR pool as virtual
  tuners, so a capture can be decoded offline with no radio
  attached; replay loops on EOF to behave like a continuous
  source. Both are configured under a new `baseband:` config
  section (`record:` and `replay:` lists).
- **P25 Phase 1 voice decoding and broader control-channel
  coverage** (PR #310). A `p25` voice grant now decodes
  end-to-end — modulated C4FM IQ → Phase 1 receiver → LDU
  assembly → IMBE voice frames → WAV; the composer previously
  bypassed the P25 Phase 1 voice path and produced no audio.
  The control-channel decoder gains wider TSBK grant coverage
  (unit-to-unit voice grant, explicit/implicit group update,
  telephone-interconnect grant, SNDCP data-channel grant),
  manufacturer-specific TSBK dispatch by MFID (Motorola /
  Harris group-regroup, multi-fragment vendor talker alias),
  LDU1 Link Control and LDU2 Encryption Sync decode (algorithm
  and key ID surfaced — identify, not decrypt), a `NetworkModel`
  that accumulates system topology (WACN, RFSS / site IDs,
  secondary control channels, neighbour sites), and a
  packet-data decode layer (PDU reassembly → SNDCP → IPv4
  header). Patch / regroup and talker-alias announcements
  publish through the new `KindPatch` / `KindTalkerAlias` event
  kinds.
- **P25 Phase 2 TDMA decode path** (PR #308, #309). P25 Phase 2
  grew from a control-channel-only stub into a full TDMA
  decoder. A `SuperframeDecoder` locks the 360 ms superframe and
  slices its 12 sub-frames; SlotType decode separates voice from
  MAC sub-frames; `ExtractVoiceFrames` pulls AMBE+2 frames from
  4V / 2V voice slots; and a composer voice chain decodes a
  `p25-phase2` grant end-to-end (modulated IQ → receiver →
  superframe decode → AMBE+2 → WAV). The live control-channel
  pipeline now runs through the structured `SuperframeDecoder`.
  Parity additions: encryption identification (`Encrypted` /
  `Emergency` / `AlgorithmID` / `KeyID` on the grant), Motorola /
  Harris patch / regroup feeding an engine `PatchRegistry`,
  multi-fragment talker-alias reassembly, band-plan
  channel-to-frequency resolution, MFID-keyed vendor MAC
  dispatch, and the opt-in TIA-102.BBAC per-burst block
  deinterleaver (`p25_phase2_interleave_mode`). Phase 2 now
  emits `KindAffiliation` / `KindUnitRegistration` / `KindPatch`
  / `KindTalkerAlias` like Phase 1.
- **DMR voice decoding path and Enhanced Privacy key
  configuration** (issue #276, PR #298, #301, #304, #305). DMR
  previously decoded control channels only. The voice path now
  ships: a DMR voice superframe decoder plus AMBE+2
  forward-error-correction (`internal/radio/dmr/voice/` — 72-bit
  on-air frame → C0/C1 Golay(23,12) + C1 descramble → 49-bit
  vocoder payload, ported from mbelib / DSD), and a composer DMR
  voice chain that runs IQ → DMR receiver → superframe decoder →
  AMBE FEC and writes the FEC-decoded frames to the call's
  `.raw` sidecar. A dependency-free RC4 keystream generator
  (`internal/crypto/rc4/`) and per-system `encryption_keys`
  config (`key_id` + `algorithm: rc4` + hex `key`, validated at
  load) lay the foundation for known-key Enhanced Privacy voice
  decryption.
- **P25 Phase 1 CQPSK / LSM demodulator path** for simulcast P25
  sites (issue #275). New per-system YAML key
  `p25_phase1_demod_mode: cqpsk` routes the control-channel IQ
  through a complex RRC matched filter + Gardner timing recovery +
  differential QPSK quadrant decode with LSM dibit remap, replacing
  the FM-discriminator + 4-level slicer path that produces near-
  random dibits on Linear Simulcast Modulation. The C4FM path stays
  the default for conventional non-simulcast deployments. Pipeline
  construction now logs `ccdecoder: p25/phase1 pipeline configured
  demod=…` so operators can confirm which path is active.
- **P25 Phase 1 CQPSK blind equalizer for simulcast multipath**
  (issue #275, PR #306). A P25 simulcast site sums several
  synchronised transmitters into a multipath channel that closes
  the CQPSK constellation, so the Frame Sync Word never
  correlates and the control channel never locks. Because LSM is
  a linear modulation the distortion is linear in the complex
  symbols: the `equalizer.CMA` blind (Constant Modulus
  Algorithm) equalizer is now wired onto the CQPSK symbol stream
  between Gardner timing recovery and the differential decode.
  It needs no training sequence and is a near-noop on a clean
  constant-modulus signal. The #275 IQ-impairment harness gains
  a multipath channel model.
- **Coarse AFC on the P25 Phase 1 C4FM control channel** (issue
  #275, PR #303). A residual RTL-SDR carrier offset leaves the
  FM discriminator with a constant DC bias that shifts the C4FM
  4-level slicer's eye off its decision regions; at ≥500 Hz the
  Frame Sync Word stops correlating entirely. A new coarse-AFC
  stage (`demod.CoarseAFC`) between the matched filter and the
  symbol clock tracks the bias with a slow single-pole average
  and subtracts it, recentring the eye. On a clean signal the
  estimate converges to ~0 and the stage is a near-noop.
- **Multi-rotation FSW search** on the P25 Phase 1 sync detector.
  `SyncDetector.ProcessWithRotation` tries all four cyclic shifts
  of the dibit alphabet against the canonical FrameSyncWord and
  returns the rotation that matched, absorbing residual symbol-
  polarity / I-Q-swap ambiguity. The downstream control-channel
  parser inverts the rotation before NID BCH + TSBK trellis decode.
  Rotation=0 wins on ties so existing clean-fixture tests stay
  green.

### Fixed

- **Web console WebSocket reconnect storm and intermittent
  crash** (issue #290, PR #302). The event-stream client reset
  its reconnect backoff the instant a socket opened, so a
  connection that opened then dropped immediately
  reconnect-stormed at the floor delay forever; the backoff now
  resets only after a connection holds open for a stability
  window, and reconnect delays carry equal jitter. Socket
  teardown nulls every handler and gates status writes behind a
  `closed` flag, so a late event from an in-flight socket can no
  longer write to the store after teardown and trip a React
  render crash. The health-check and event-stream effects are
  keyed on the primitive server URL / token values instead of a
  derived object so they re-run only on a real server change.
- **Web console SPA render loop blanked the UI on connect**
  (issue #290, PR #295). `selectClientConfig` returned a fresh
  object on every call, so the WebSocket effect — which listed
  the derived config in its deps and synchronously wrote
  connection status to the store — re-fired without bound (React
  error #185), blanking the UI and churning the socket open /
  close. The selector is now memoised to a stable reference
  until the server URL / token actually change; the event
  WebSocket URL is rebuilt with the URL API (handles uppercase
  schemes, never emits a host-less URL); and a top-level
  `ErrorBoundary` shows a fallback instead of a blank page on a
  render crash.
- **P25 Phase 1 CQPSK control channel locked only in a narrow
  RTL-SDR gain window** (issue #275, PR #307). The CMA blind
  equalizer added for simulcast P25 made the CQPSK path
  gain-sensitive: the Gardner timing-error detector and the CMA
  weight update both use un-normalised, amplitude-dependent
  error terms, so the chain converged only when the signal sat
  in a narrow amplitude band. An AGC on the matched-filter
  output now normalises every capture to the level the Gardner
  and CMA loops are tuned for, restoring scale invariance
  regardless of front-end gain. `dsp.AGC` was reworked from a
  per-sample feedback loop — which spiked into gain runaway on a
  near-zero symbol of a linear-modulation stream — into a robust
  power-EMA feed-forward normaliser.
- **P25 Phase 1 symbol-clock loops miscounted symbols across
  IQ-chunk boundaries** (issue #275, PR #300, #311). Both
  symbol-timing-recovery loops rebuild their working buffer each
  call but mishandled the chunk seam, so the recovered dibit
  count depended on IQ chunk size — a live RTL-SDR delivers
  ~19-symbol USB transfers, and the drift scattered dibit errors
  so the Frame Sync Word never aligned and the control channel
  never locked. The Gardner loop (CQPSK / LSM path) re-emitted
  ~1 surplus symbol per call; the Mueller-Müller loop (C4FM
  path) dropped `src[0]` of every continuation chunk. Both now
  treat the carried-over samples as pure look-back context, so
  the recovered dibit stream is byte-identical regardless of
  chunk size.
- **P25 Phase 1 dibit-rotation inversion broke simulcast
  control-channel lock** (PR #296). The FSW sync detector
  reports rotation `k` such that `(received + k) mod 4` is
  canonical, so dibits are recovered by adding `k` — but
  `rotateDibits` added `(4-k) & 3`, correct only for even
  rotations. The odd quadrant slips (1, 3) that the CQPSK / LSM
  demod leaves on simulcast P25 recovered every dibit off by
  two, so the NID BCH decode failed and the control channel
  never locked.
- **Trunked control-channel decode on live RTL-SDR hardware**
  (issue #275). The ccdecoder fed every per-protocol receiver the
  full, un-channelized SDR IQ stream (commonly 2.048 MHz), so the
  matched filter + symbol-clock loop ran at ≈427 samples per symbol
  against a ±1 MHz swath and the Frame Sync Word never correlated —
  no protocol could lock on-air, regardless of gain, PPM, or demod
  mode. A digital down-converter now decimates each raw IQ chunk
  (rational polyphase resample) to the narrowband channel rate the
  per-protocol receivers are matched-filter-tuned for — ~48 kHz for
  the 4800-baud C4FM family, 144 kHz for TETRA — before the pipeline
  sees it. The IQ-power gauge still reports the raw SDR input level.
- **P25 Phase 1 control channel never locked on live SDR chunking**
  (issue #275). The control-channel state machine discarded every
  Frame Sync Word hit unless the whole 154-dibit frame (FSW + NID +
  TSBK) fell inside a single `Process` call. A live RTL-SDR delivers
  16 KiB USB transfers — only ~19 P25 symbols per call — so the NID
  never fit and the channel never locked, even with the IQ stream
  correctly channelized. `ControlChannel.Process` now accumulates
  dibits across calls and assembles frames that straddle IQ-chunk
  boundaries.
- **macOS device enumeration panicked before listing any
  RTL-SDR** (issue #257, PR #293). The macOS USB enumerator
  registered CoreFoundation function pointers whose signatures
  named a `[16]byte` array type; purego's `RegisterLibFunc`
  panics with "unsupported kind array" on any array in a
  registered signature, so IOKit failed to load for every macOS
  user before a single call ran and `sdr list` found no devices.
  The 16-byte `CFUUIDBytes` is now passed as two `uint64`
  register halves. Per-driver enumerate errors also surface from
  `EnumerateAll`, so `sdr list` prints the failure instead of a
  silent empty list.
- **Config rejected valid trunking protocols** (issue #291, PR
  #294). Config validation hardcoded a `p25|dmr|nxdn` whitelist
  that was never updated as the other protocols landed, so a
  valid `protocol: tetra` (or edacs / ltr / mpt1327 / …) system
  failed at load despite being fully implemented. Validation now
  routes through `trunking.ParseProtocol` — the same parser the
  daemon uses — so the canonical protocol list is the single
  source of truth.

## [v0.1.7] — 2026-05-19

Observability + import-pipeline release. Twelve merged PRs land the
first batch of per-system Prometheus metrics (issue #269), unblock
RadioReference imports for the post-layout-change PDF format plus
non-US (Australian MMR) systems and native RR CSV downloads (issue
\#271, #278, #279), and close two RTL-SDR silent-failure modes that
prevented P25 control-channel lock on plug-in: a missing
`SetSampleRate` on pool open (issue #275, PR #281) and a Windows
cold-boot warmup timeout that wasn't on the bring-up retry envelope
(PR #274). P25 phase-1 affiliation and unit-registration events now
flow through the SSE/WS telemetry stream (slice of issue #268, PR
\#285). New `gophertrunk_sdr_iq_power_dbfs` gauge + throttled
low-power log catch the gain-at-zero / antenna-disconnected case
operators previously had to guess at (issue #275 follow-ups, PR
\#282).

### Added

- **Prometheus metrics for per-system call rate, encryption breakdown,
  control-channel health, and SDR device tuning state** (issue #269,
  PR #272). New series:
  `gophertrunk_calls_started_total{system,protocol,encrypted}`,
  `gophertrunk_control_channel_frequency_hz{system}`,
  `gophertrunk_control_channel_transitions_total{system,event}`,
  `gophertrunk_sdr_gain_db{driver,serial,role}`,
  `gophertrunk_sdr_gain_auto{driver,serial,role}`,
  `gophertrunk_sdr_ppm{driver,serial,role}`,
  `gophertrunk_sdr_bias_tee{driver,serial,role}`. SDR tuning gauges
  come from a scrape-time snapshot collector so they always reflect
  live pool state.
- **`gophertrunk_sdr_iq_power_dbfs{system}` gauge** updated roughly
  once per second from the cc decoder with mean |IQ|² converted to
  dBFS (issue #275 follow-ups, PR #282). Idle is ~-45 dBFS, healthy
  signal ~-25 dBFS, > -3 means the ADC is clipping. The series is
  dropped on decoder teardown so stale dBFS doesn't outlive the
  active system. Paired with a throttled low-power debug log on the
  same path: < -55 dBFS prints `ccdecoder: iq power very low — check
  antenna, gain, USB` at most once per 5 s — catches the
  gain-at-zero / antenna-disconnected / USB-stuck cases without
  flooding the log.
- **P25 phase-1 affiliation and unit-registration telemetry events**
  (slice of issue #268, PR #285). The cc decoder previously
  recognised TSBK opcodes 0x28 (Group Affiliation Response) and 0x2C
  (Unit Registration Response) but silently dropped them at the
  `dispatchTSBK` default branch. Both opcodes now decode through new
  parsers in `internal/trunking`, publish via two new event kinds
  (`KindAffiliation`, `KindUnitRegistration`), and reach the
  `/api/v1/events` SSE/WS stream as JSON-tagged DTOs. Byte layouts
  follow OP25's `trunk_p25.py` reference. Two regression tests pin
  the JSON shape so downstream dashboards can rely on stable field
  names.
- **Native RadioReference CSV import** for `gophertrunk import-pdf`
  (issue #271, PR #273). RadioReference's `/db/sid/<sid>/download`
  CSV is a flat talkgroup list with no metadata — the importer
  auto-detects the format and the new `-name` / `-sysid` flags
  supply the missing fields (filename stem is used when `-name` is
  omitted). Native CSV carries no sites; combine with a `-pdf` (or
  bundle CSV) when you need control-channel frequencies.
- **`-extract-only` flag for `gophertrunk import-pdf`** (PR #273).
  Paired with a single `-pdf`, dumps the positioned-text rows
  extracted from the PDF as JSON to stdout and exits, so parser bug
  reports can ship a ready-to-replay fixture without sharing the
  original PDF.
- **Per-(VID, PID) bias-tee GPIO table** for the pure-Go RTL-SDR
  driver (issue #275 follow-ups, PR #282). The hardcoded `GPIO 0`
  constant in `device.go` moved to a `knownDevice.BiasTeeGPIO`
  field. Every current entry inherits `GPIO 0` (the dominant
  RTL-SDR.com v3+ / NESDR Smart v5 pinout), but the mechanism now
  exists for boards with a different pinout to be added without
  forking the driver.
- **Throttled "no sync hits" debug log on P25 phase-1 and phase-2
  process paths** (PR #281). A 2 s-throttled line fires when the
  sync detector finds zero hits in a chunk — surfaces the
  previously-silent "IQ isn't reaching the decoder" case operators
  couldn't tell apart from a wrong-frequency cc.
- **"The Story of GopherTrunk" page** on the Pages site
  (PR #280) — project origin and design philosophy, linked from
  the README intro and support page.
- **Discord and Reddit community callouts** on the Pages site
  (PR #286).

### Changed

- `gophertrunk_calls_total` now carries `{system,protocol,encrypted,reason}`
  labels (was `{reason}`); `gophertrunk_calls_active` is now a
  GaugeVec keyed by `{system,protocol}` (was a bare gauge).
  Dashboards that previously scraped the unlabeled shape can recover
  with
  `sum without(system,protocol,encrypted) (gophertrunk_calls_total)`.
- **SDR pool now programs the IQ sample rate at device open** (issue
  \#275, PR #281). `Pool.Open` takes the rate as its first argument
  and calls `SetSampleRate` on every device immediately after the
  USB open; `SetSampleRate` failure closes that device and drops it
  from the pool rather than letting a wrong-rate radio poison the
  decoder. The pure-Go RTL-SDR driver also programs 2.048 MS/s in
  `runBringup` as a belt-and-suspenders default for any future
  consumer of the driver.
- `docs/import.md` and `docs/user-guide-windows.md`: RadioReference
  moved the PDF export from the page footer to the top **Download**
  menu (PDF / CSV / DSD options at `/db/sid/<sid>/download`).
  Instructions updated.

### Fixed

- **RTL-SDR P25 control channel never locked on a freshly opened
  device** (issue #275, PR #281). The pool opened devices and
  applied PPM / gain / bias-tee but never called `SetSampleRate`,
  so the chip's resampler stayed at whatever divisor it powered up
  with while every decoder pipeline downstream did its
  matched-filter and symbol-clock math against `cfg.SDR.SampleRate`.
  Symptom on real hardware was a silent failure: symbol timing
  wrong, FSW / 20-dibit outbound sync detector never matched, and
  the only log line that fired was the cc-hunt retune. The pool now
  programs the rate at open time (see Changed above).
- **`gophertrunk sdr list --probe` fatal-erroring on Windows cold
  boot** (PR #274). The WinUSB warmup sysctl-write returned
  `ErrTimeout` (the Windows equivalent of the Linux EPIPE stall),
  but `isBringupResetable` only matched EPIPE / `ErrDeviceGone`, so
  the existing bring-up `USBDEVFS_RESET` + re-claim retry envelope
  skipped this path. `ErrTimeout` is now treated as resetable; the
  retry stays one-shot, so worst-case cost on a genuine
  (non-cold-boot) timeout is one wasted ~200 ms reset before the
  original error resurfaces. `tunerBringupHint` also grew a
  Windows-aware remediation pointing at the Zadig step for the case
  where the retry also times out.
- `gophertrunk import-pdf` no-System-Name error now prints the
  first ~30 extracted rows inline so the failure is self-diagnosing
  (issue #271, PR #273).
- `parseMetaLine` accepts case-insensitive and whitespace-variant
  labels (`SYSTEM NAME:`, `System Name :`, double-spaces). Falls
  back to the page-title banner ("`<System> Menu`") when no
  explicit `System Name:` line is present, so a minor RadioReference
  layout tweak no longer breaks extraction (issue #271, PR #273).
- `extractPDFRows` now auto-detects RadioReference's two PDF font
  encodings (issue #271, PR #277). Older RR PDFs ship raw glyph
  bytes that need a `+27` ASCII shift; newer ones (e.g. MMR.pdf,
  sid 7197) embed a proper font CMap and arrive already-decoded.
  The extractor sniffs the first 50 rows for anchor strings
  (`System Name`, `Sites and Frequencies`, `Talkgroups`, `WACN`,
  `Last Updated`) and applies the shift only when those anchors are
  absent. `decodeShift` also leaves literal `0x20` spaces alone —
  the new library release emits the occasional in-text literal
  space alongside the encoded `0x05` separator-space, and shifting
  it was corrupting output as `;`.
- The PDF parser now handles RadioReference's non-US layout (e.g.
  Australian MMR system) (issue #278, PR #283). New `siteRowDashRE`
  pattern matches dash-joined `RFSS-Site (X-Y) Name freqs` rows;
  `System Frequencies` and `System Talkgroups` are accepted as
  section markers; `Display` is recognised as an alias for the
  `Alpha Tag` column; `a`-suffix secondary-control-channel
  frequencies are now captured; talkgroup hex columns with leading
  zeros (e.g. `065` for dec=101) are validated numerically rather
  than by string match.
- The `gophertrunk import-pdf` TUI is now usable on systems with
  dozens of sites or hundreds of talkgroups (issue #279, PR #284).
  The Sites tab previously rendered every row unconditionally and
  spilled off-screen; both tabs now paginate to fit the terminal
  height (with a 20-row fallback when `tea.WindowSizeMsg` hasn't
  arrived yet), show a `Site N of M  (showing X-Y)` position
  indicator, and accept `pgup`/`pgdn` for page jumps plus
  `home`/`end` / `g`/`G` to jump to the first/last entry. The
  footer hints are updated.

## [v0.1.6] — 2026-05-18

RTL-SDR driver stabilization release. Eleven merged PRs land
librtlsdr-parity fixes for tuner init bursts, I²C bridge timing,
crystal-frequency selection, macOS IOKit enumeration, and a new
wire-level USB debug-trace switch — layered defenses against the
long-running issue #248 burst-EPIPE reproduction (PRs #255, #256,
#258, #259, #260, #261, #262, #263, #265, #266) plus the macOS
enumeration miss (issue #257, PR #261). Issues #248 and #257
remain open pending field validation on the reporter hardware.
No daemon-level behavior changes outside the RTL-SDR driver.

### Added

- **`RTLSDR_DEBUG_USB=1` environment variable for wire-level debug
  traces.** When set, every USB control transfer the RTL-SDR driver
  issues — `ControlIn`, `ControlOut`, `Reset` — is logged to stderr
  with the bmRequestType, wValue/wIndex/wLength, the payload hex
  (capped at 64 bytes per call), and the outcome (ok / err + duration).
  Output is diffable against `LIBUSB_DEBUG=4` traces from osmocom
  librtlsdr's `rtl_test`, so users can pinpoint exactly which
  transfer stalls on hardware that still misbehaves after the
  librtlsdr-parity fixes. Also emits a per-service trace from the
  macOS IOKit enumerator (matched IOKit class, locationID, VID/PID,
  dropped-property reason) when set — intended for diagnosing
  dongles that don't appear in `sdr list` output. Off by default;
  zero allocation when unset. Documented in the install-linux and
  install-macos troubleshooting tables.

### Changed

- **RTL-SDR tuner I²C bridge now toggles per public method instead of
  per register write.** Every tuner driver (R82xx, E4000, FC0012,
  FC0013, FC2580) previously turned the RTL2832U I²C repeater on
  before each `writeReg`/`readReg` and back off after it — three USB
  control transfers per single-byte chip register access. The
  repeater is now opened once at the top of each public method
  (`Init`, `Standby`, `SetFreq`, `SetBandwidth`, `SetGain`,
  `SetGainMode`) and closed at the end, matching librtlsdr's
  `rtlsdr_set_tuner_*` wrap pattern. For an R820T2 `SetFreq` call
  (~10–15 register writes) this drops 40–60 USB control transfers per
  retune to the steady-state two — measurably faster on USB 2.0 hubs
  and meaningfully less timing-fragile on marginal cabling. Compatible
  with the issue #248 fix: `R82xx.Init`'s leading
  `SetI2CRepeater(true)` is the fresh wire write the chip needs to
  arm the bridge before its multi-byte burst, and the cache state
  ends up `false` post-Detect (off-toggle defer) so the on-toggle
  is real rather than a cache no-op.
- **RTL-SDR tuner detection now follows librtlsdr's exact rtlsdr_open
  probe order and GPIO bring-up dance.** The Go port previously
  probed R820T → R828D → E4000 → FC0013 → FC0012 → FC2580 with no
  GPIO pulses, which silently broke detection of non-R820T tuners
  (FC2580/FC0013/E4000/FC0012) on dongles whose chip-enable lines
  hold the IC in reset until pulsed. The orchestrator now mirrors
  `librtlsdr.c` exactly: R820T → R828D → GPIO5 high→low reset →
  FC2580 → GPIO4 output enable → FC0013 → E4000 → FC0012 (followed by
  a GPIO6 reset pulse if FC0012 was found). FC0012's `Init` also no
  longer emits the two spurious `0x0C` register writes ("soft-reset")
  the pre-fix code shipped — librtlsdr never wrote those; the chip
  reset is the GPIO5 pulse.

### Fixed

- **RTL-SDR R828D-family tuners (RTL-SDR Blog V4 and similar) now
  use the correct 16 MHz reference crystal.** `NewR82xx`
  previously initialized every R820T/R820T2/R828D instance with
  `r.xtalHz = 28_800_000`, the R820T value. R828D variants run
  from a 16 MHz crystal per librtlsdr's `R828D_XTAL_FREQ`. The
  divergence didn't surface during init (the burst uses fixed
  register values), but every `SetFreq` call on an R828D would
  compute PLL parameters against the wrong reference — every
  tuned frequency landed at ~28.8/16 = 1.8× the requested LO,
  rendering V4 dongles unusable for tuning once they did open.
  `NewR82xx` now picks the per-chip default; `SetXtal` keeps
  working as the explicit override for boards with non-standard
  crystals. Closes [issue #264](https://github.com/MattCheramie/GopherTrunk/issues/264)'s
  tuning-after-init half; the init-burst EPIPE half is covered
  by the existing layered defense from issues #248 / PRs
  #258 / #260 / #262 / #263 / #265, which apply to R828D writes
  identically.

- **RTL-SDR R820T burst-init now adds a chip-settle window and
  chunk-size fallback for the EPIPE-on-first-burst case.** Sixth
  iteration on issue #248 after PR #263's per-chunk EPIPE retry +
  open-path USBDEVFS_RESET envelope still failed to close it on two
  NESDR SMArt v5 units. The post-#263 trace confirms the USB reset
  doesn't change the chip's response to the 17-byte burst,
  `Demod.InitBaseband` matches librtlsdr's `rtlsdr_init_baseband`
  byte-for-byte across all 20 register writes + the 20-byte FIR
  upload, the load-bearing `SetI2CRepeater(true)` toggle from PR #262
  is on the wire immediately before each burst attempt, and EP0
  stays healthy post-EPIPE (subsequent control transfers succeed
  without `USBDEVFS_CLEAR_HALT`). Two new defenses ship in this
  round, layered before the existing inner+outer retry from PR #263:
  - `R82xx.Init` now sleeps 5 ms between opening the I²C repeater
    and emitting the burst, covering a chip-settle window librtlsdr
    gets incidentally via function-call latency that our tight
    PrepareDemod → Init back-to-back path doesn't.
  - `writeBurstRaw` now halves the chunk size on
    EPIPE-after-inner-retry-exhausted (16 → 8 → 4 floor) and re-runs
    the whole burst at the smaller size before giving up. Probes the
    chip's effective I²C-bridge FIFO depth empirically — librtlsdr's
    `NMAX_WRITES = 16` may exceed what specific firmware revisions
    accept. The final-failure error wraps as
    `tried chunk sizes 16,8,4; all EPIPE'd: ...` so reporters see
    attribution. Idempotent-write contract called out at the
    function comment — register writes through this path must stay
    safe to replay across the halving walk.
  If this still reproduces, kernel-level usbmon packet traces become
  the prerequisite — `LIBUSB_DEBUG=4` doesn't dump payloads and the
  diagnostic data inferrable from existing traces is exhausted.
  Continues [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248).

- **RTL-SDR R820T burst-init EPIPE now recovers via a single in-place
  retry + one-shot open-path reset hammer.** Two NESDR SMArt v5 units
  reproduced an EPIPE on the very first `r82xx_init_array` I²C-bridge
  OUT even after PR #262's load-bearing `SetI2CRepeater(true)` wire
  toggle was confirmed firing on the wire (per the post-#262 paired
  `RTLSDR_DEBUG_USB=1` / `LIBUSB_DEBUG=4` capture). The wire bytes
  are byte-identical to librtlsdr's `r82xx_write` first chunk, EP0 is
  not halted (subsequent control transfers succeed without
  `USBDEVFS_CLEAR_HALT`), and `rtl_test` never calls
  `libusb_reset_device` — the EPIPE is a request-specific NACK inside
  the chip, not a USB endpoint state issue.
  `R82xx.writeBurstChunk` now retries a failing chunk once after an
  8 ms settle (no extra repeater toggles — PR #262's contract intact;
  retry attribution is wrapped into the error as
  `after 1 retry on EPIPE: ...` so traces show whether it fired).
  `openDevice` now wraps the entire bring-up sequence (USB warmup →
  baseband init → tuner detect → demod prep → tuner.Init → IF freq)
  in a 1-shot reset+retry envelope on EPIPE / `ErrDeviceGone` —
  subsumes the previous warmup-only retry from PR #255 and extends
  it past the warmup phase. Non-EPIPE errors return immediately
  (reset is the wrong hammer for them). At most one USBDEVFS_RESET
  per `Open` call. `docs/install-linux.md` gains a usbmon
  packet-capture recipe for the next round of diagnostics if this
  doesn't close it — `LIBUSB_DEBUG=4` doesn't dump control-transfer
  payloads, usbmon does. Continues
  [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248).
- **RTL-SDR `tuners.Detect` again toggles the I²C repeater off on
  return.** An earlier change in this cycle had Detect leave the
  repeater ON across the tuner bring-up window under the theory
  that the wire toggle was a wasteful divergence from librtlsdr.
  Empirically on NESDR v5 silicon the toggle is load-bearing —
  even though the demod register already holds the on-value, the
  chip needs the fresh write to arm the I²C bridge for the next
  multi-byte burst. `R82xx.writeBurstRaw`'s leading
  `SetI2CRepeater(true)` is now a real wire write again (cache=false
  on entry post-Detect), matching librtlsdr's `rtlsdr_open` flow.
  The `PrepareDemod` sequence shipped earlier this cycle is
  unchanged — it remains independently correct librtlsdr-parity
  work that runs after Detect's off-toggle and before the tuner
  burst. Re-closes
  [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248)
  after the user retest showed the EPIPE persisting.

- **RTL-SDR enumeration on macOS now matches both legacy
  `IOUSBDevice` and modern `IOUSBHostDevice` IOKit classes.** The
  macOS USB enumerator previously matched only `IOUSBDevice`, which
  yields zero services on some Apple Silicon + macOS combinations
  where Apple's IOUSBFamily compatibility bridge is a no-op.
  `gophertrunk sdr list` returned an empty slice with no error and
  no diagnostic — dongles that worked fine in SDRTrunk, GQRX, and
  Homebrew `lsusb` were invisible to GopherTrunk. Both IOKit
  classes are now matched and their results unioned (deduplicated
  by IOKit `locationID`) in both `List` and `Open`. Closes
  [issue #257](https://github.com/MattCheramie/GopherTrunk/issues/257).

- **RTL-SDR open path now matches librtlsdr's R820T/R828D demod-prep
  sequence between `detect_tuner` and `tuner->init`.** The previous
  flow ran `tuners.Detect` (which toggled the I²C repeater off on
  return), then `tuner.Init`, then a generic `SetIFFreq` — skipping
  four demod-register writes librtlsdr emits before tuner init:
  disable Zero-IF mode (page 1, addr 0xB1, val 0x1A), enable
  In-phase ADC input only (page 0, addr 0x08, val 0x4D),
  `set_if_freq(3.57 MHz)`, and enable spectrum inversion (page 1,
  addr 0x15, val 0x01). Without those four writes the R820T-family
  chip is brought up against a Zero-IF / IQ datapath / inversion
  configuration that diverges from what librtlsdr ships, which has
  been the residual divergence after the chunking fix shipped in
  this cycle. New `R82xx.PrepareDemod` runs the sequence; `openDevice`
  invokes it on the R820T-family branch.
- **RTL-SDR `tuners.Detect` now leaves the I²C repeater on across the
  tuner bring-up window.** Previously Detect deferred
  `SetI2CRepeater(false)` and tuner.Init then re-enabled the repeater
  per burst, producing an off→on toggle between Detect and the very
  first I²C OUT — the wire byte right before the multi-byte burst
  that some NESDR v5 dongles stall on. Detect now leaves the
  repeater on on success (or toggles it off on the no-tuner
  error path); the new `openDevice` step list owns the post-Init
  off toggle.
- **RTL-SDR R820T/R820T2 manual gain now uses librtlsdr's balanced
  LNA+Mixer split.** `R82xx.SetGain` previously walked the LNA gain
  ladder to maximum-not-exceeding-target, then walked the mixer
  ladder — landing on the same numeric gain as librtlsdr but with all
  the gain concentrated on the LNA. The result was a worse noise
  figure and worse front-end linearity at every ladder entry. The
  walk now alternates LNA and mixer with pre-increment, matching
  `r82xx_set_gain` in osmocom librtlsdr. Affects every R820T/R820T2
  dongle (the common case) the moment the user picks a manual gain.
- **RTL-SDR E4000 (Elonics) tuner frequency setting now writes the
  correct synthesizer registers.** `E4000.SetFreq` was writing the
  fractional `X` value to `SYNTH5`/`SYNTH6` (off-by-one register) and
  never writing the band-select / R-divider byte to `SYNTH7` at all,
  so the chip would mistune at every frequency. The PLL math itself
  was correct; only the wire-level register addresses were wrong.
  Now matches librtlsdr's `e4k_tune_params` exactly. Affects E4000
  dongles (legacy hardware — NOXON DAB sticks and similar).
- **RTL-SDR R820T/R820T2 init burst now chunks at 16 bytes to match
  librtlsdr.** The 27-byte register flood at the top of `R82xx.Init`
  previously went on the wire as a single 28-byte I²C-bridge OUT
  (1 register pointer + 27 data bytes). Some NESDR v5 dongles stall
  the very first multi-byte OUT when its data payload exceeds 16
  bytes — librtlsdr's `r82xx_write` has chunked at `NMAX_WRITES = 16`
  for exactly this reason. `writeBurstRaw` now splits the data into
  ≤16-byte segments under one repeater on/off pair, advancing the
  register pointer per chunk (the chip auto-increments). The wire
  bytes are otherwise unchanged.
  Follow-up to the warmup probe shipped earlier in this cycle;
  addresses the residual reproduction in
  [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248).
- **RTL-SDR tuner init no longer fails on dongles left in a
  half-initialised USB state.** Open now performs librtlsdr's
  dummy-write probe (`USB_SYSCTL = 0x09`) immediately after claiming
  the interface and, on `EPIPE` / `ErrDeviceGone`, runs a one-shot
  `USBDEVFS_RESET` + re-claim before retrying. Dongles whose endpoint
  was left stalled by a crashed prior session or a freshly-unbound
  DVB kernel driver now open transparently instead of surfacing the
  EPIPE as "r82xx init: burst write: I2CWrite addr=0x34: broken pipe".
  When both attempts fail the existing tuner-bringup hint is still
  appended.
  Addresses [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248).

## [v0.1.5] — 2026-05-16

### Added

- **Remediation hint on tuner-init I²C failures.** The RTL-SDR
  driver now appends a one-line hint pointing at the three known
  root causes (DVB kernel driver still bound, marginal USB power,
  flaky cable / USB 3.0 hub) when the tuner doesn't ack on the I²C
  bus during bring-up — both the EPIPE-on-first-burst case and the
  mid-init `ErrDeviceGone` case. `docs/install-linux.md`'s
  troubleshooting table grows a matching row keyed on the literal
  error string so operators searching for "broken pipe" land
  somewhere actionable.
  Shipped in [PR #251](https://github.com/MattCheramie/GopherTrunk/pull/251),
  addressing [issue #248](https://github.com/MattCheramie/GopherTrunk/issues/248).
- **Bundled Zadig WinUSB driver installer in the Windows installer.**
  The Windows `setup.exe` now ships `zadig.exe` alongside
  `gophertrunk.exe`, so first-run operators no longer have to chase a
  separate download to bind the RTL-SDR's WinUSB driver. Setup adds a
  Start Menu shortcut **"Install RTL-SDR driver (Zadig)"** and offers
  an unchecked **"Run Zadig now"** option on the final wizard page;
  Zadig's own manifest handles the UAC elevation. The uninstaller
  also now strips the `{app}` entry from the system PATH (previously
  leaked across uninstalls) and asks whether to wipe the editable
  `config.yaml` + the Setup-created `gophertrunk-web` subfolder —
  default **No**, so user data is preserved unless explicitly opted
  in. Bundled binary is `zadig-2.9.exe` from libwdi `v1.5.1`
  (GPL-3.0); see [`THIRD_PARTY_LICENSES.md`](THIRD_PARTY_LICENSES.md)
  for attribution.
  Shipped in [PR #249](https://github.com/MattCheramie/GopherTrunk/pull/249).
- **NXDN deviation surfaces on the TUI Settings → FEC tab.**
  The `nxdn_deviation_hz` knob shipped in [PR #243](https://github.com/MattCheramie/GopherTrunk/pull/243)
  but wasn't visible from the operator console. The
  per-system FEC summary now appends `deviation: 1800 Hz`
  (or whatever override is configured) alongside the existing
  `viterbi:` mode, matching the pattern P25 Phase 2 / MPT 1327
  use for their per-protocol opt-outs. The hash gate that
  controls FEC table refresh covers the new field so a
  config-reloaded override surfaces inside one SSE round-trip.
- **NXDN real-air integration harness skeleton.**
  [`cmd/gophertrunk/integration_cc_nxdn_realair_test.go`](cmd/gophertrunk/integration_cc_nxdn_realair_test.go)
  is the skip-gated companion to the existing synthesized
  `TestDaemonCCDecodesNXDN`. When a contributor drops a single
  `*.cfile` + sibling `*.metadata.json` pair into
  [`samples/nxdn/`](samples/nxdn/), the harness:
   - registers the in-tree `sdr.MockFloat32Driver` against the
     capture,
   - tunes the daemon to `metadata.center_freq_hz` at
     `metadata.sample_rate_hz` (both required at the top level
     since GNU Radio cfiles don't embed them),
   - boots the daemon with `nxdn_viterbi_mode: spec`,
   - waits up to 3 s wall time for `events.KindCCLocked`,
   - asserts `LockState.SystemID` / `SiteID` / `FrequencyHz`
     match the documented `metadata.expected` values
     byte-for-byte.
  
  CI stays green via a documented `t.Skipf` fall-through until
  a capture lands. Multiple `*.cfile` candidates surface as an
  explicit test error so the contributor knows to disambiguate.
  Metadata schema documented in
  [`samples/nxdn/README.md`](samples/nxdn/README.md).

- **Per-system NXDN deviation tunability** (`nxdn_deviation_hz`).
  The NXDN receiver's 4-FSK slicer was hardcoded to the Common Air
  Interface spec value of 1800 Hz peak deviation, which produces a
  bimodal dibit distribution on captures from transmitters that
  deviate from spec (e.g. `samples/nxdn/NXDN96 IQ.wav` reports
  3 / 50 / 3 / 44 % through the production pipeline). Operators can
  now set `nxdn_deviation_hz: 2400` (or any positive value) on a
  per-system basis to recalibrate the slicer against the captured
  signal's actual deviation. Zero / unset keeps the spec default.
  See [`samples/nxdn/README.md`](samples/nxdn/README.md#tuning-deviation-for-non-spec-captures)
  for the sweep recipe.
- **AMBE+2 knox preset bundles** (`ambe2.RegisterPreset` /
  `ambe2.ListPresets`). The existing `SetKnoxTone` hook (b₁ ∈
  [144, 163]) registers one vendor-specific dual-tone pair at a
  time; the new preset API takes a named bundle of entries and
  records the preset name for operator diagnostics. Lets per-vendor
  sub-packages ship curated tables via a single `RegisterPreset`
  call instead of repeated `SetKnoxTone`s. The in-tree code ships
  no vendor presets because the public AMBE+2 spec does not
  document the [144, 163] frequency range — see
  [`docs/vocoders.md`](docs/vocoders.md#sourcing-vendor-frequencies)
  for the sourcing checklist.

### Internal

- **Polish pass: config example completeness, YSF acceptance criteria,
  tuner math coverage.**
  - `config.example.yaml` now shows commented examples for every
    per-system FEC opt-out documented in the README's
    [§FEC opt-outs](https://github.com/MattCheramie/GopherTrunk#fec-opt-outs)
    table. NXDN (`nxdn_viterbi_mode`, `nxdn_deviation_hz`), P25
    Phase 2 (`p25_phase2_{trellis,rs,scrambler,clock}_mode`),
    TETRA (`tetra_colour_code`, `tetra_channel`,
    `tetra_channel_coding`, `tetra_clock_mode`), EDACS
    (`edacs_bch_mode`), MPT 1327 (`mpt1327_bch_mode`,
    `mpt1327_cwsc_tolerance`), and D-STAR (`dstar_fec_mode`)
    previously had docs but no example block to copy from.
  - `samples/ysf/README.md` grows the explicit
    `## Acceptance criteria` section the other four sample
    READMEs (`nxdn`, `dmr-tier2`, `mpt1327`, `tetra`) already
    have. Three numbered criteria — CRC pass-through against the
    metadata's `fich_sequence`, MMDVMHost-vs-DSDcc schedule
    locked, and trellis correction-depth bounded ≤ 4 errors per
    100-bit on-air block at SNR ≥ 12 dB.
  - `internal/sdr/rtlsdr/tuners` coverage rises from 30.3% to
    43.5% via ten new tests covering: E4000 PLL Σ-Δ synth math
    (hand-computed Z / X for 50 MHz / 100 MHz / 433 MHz / 868 MHz
    / 1.5 GHz against the band-table walk in `e4k.go:84-97`),
    `ErrUnsupportedFreq` exact-boundary inclusivity for E4000 /
    FC0012 / FC0013 / FC2580 (the production `< minHz || > maxHz`
    guard accepts the endpoints), `nearestGainIndex` rounding
    behaviour on E4000's 17-step LNA ladder + the shared helper's
    clamp / tie-break invariants, and `fc0012NearestGainIndex`
    rounding parity. No production-code changes — pure post-hoc
    coverage of math paths that don't need RTL-SDR hardware.

- **DVSI mock-transport error-path coverage.** The
  `internal/voice/dvsi` test suite previously exercised the happy
  paths (scripted exchange, loopback silence, ErrNoDevice fall-
  through) but left the error-wrapping branches uncovered.
  Fifteen new tests now lock in: `Open(DefaultOptions())` returns
  `ErrNoDevice` carrying VID/PID/serial diagnostics, zero-valued
  VID/PID falls back to the documented FT2232H defaults, explicit
  `Transport` beats `LoopbackOnly` in `Open`'s switch, `Decode`
  wraps `transport.Write` / `transport.Read` errors with their
  origin labels, the loopback `Transport` rejects `Read` before
  `Write` + `Write`/`Read` after `Close` + malformed packets,
  and `PktControl` / unknown-type packets get cleanly Ack-mirrored
  so a future fuzz target won't stall on them. Hardware
  integration unchanged — `openUSBTransport` still returns
  `ErrNoDevice` until a chip is available for round-trip
  testing.

- **Calibrate harness math is testable without external fixtures.**
  Extracted `calibrate.CompareSamples([]int16, []int16) Result` so
  the RMS-ratio + cross-correlation math can be exercised on
  synthetic streams. The two existing skip-gated tests
  (`TestCompareIMBE*`, `TestCompareAMBE2*`) keep waiting for
  captured DSD-FME / OP25 reference WAVs; the new
  `TestCompareSamplesSyntheticGainOffset` validates the math
  unconditionally (a +3 dB louder reference must produce
  `RMSRatioDb = −3.0 ± 0.5` and `PeakXcorr ≥ 0.99`). Regressions
  in the loudness / similarity math now fail CI without needing
  any external reference data to land first.

- **Cleanup & coverage round.**
  - `web/scripts/seal-node-modules.mjs` is registered as the npm
    `postinstall` hook. It drops a sentinel `web/node_modules/go.mod`
    so Go's recursive package discovery (`go list ./...`,
    `go test ./...`) skips the stray Go packages npm dependencies
    occasionally ship inside their tarballs (e.g.
    `flatted/golang/pkg/flatted`). No more spurious entries in Go
    package listings on developer machines that have run
    `npm install`.
  - `cmd/gophertrunk/launcher.go` grows three injectable seams
    (`hasWebAssetsFn`, `canOpenBrowserFn`, `openBrowserFn`) so
    `openWebUI` can be exercised end-to-end without spawning a real
    browser. New tests verify the embedded-SPA branch wins when
    `gtweb.HasAssets()` returns true, the headless-fallback prints
    instead of launching, the no-embed sibling-discovery path runs
    cleanly, and the missing-HTTP-addr error fires.
  - `watchReloadSignal` now installs `signal.Notify` synchronously
    before spawning its goroutine — fixes a latent race where
    SIGHUP delivered immediately after the call could kill the
    process (default SIGHUP action) before the goroutine got
    around to registering its handler. Visible only in tightly-
    timed tests; harmless in production where SIGHUP arrives long
    after startup.
  - New `TestSIGHUP_TriggersReload` and
    `TestSIGHUP_BadConfigDoesNotCrash` send real SIGHUP signals to
    the test process and assert the watcher's reload path runs and
    that malformed-YAML reloads leave the in-memory config intact.

- **Test infrastructure: web SPA + in-process TUI.**
  - SPA gains Vitest + React Testing Library. `Import.test.tsx`
    covers the no-config / no-mutations banners + the
    Stage→Preview→Result happy path + commit / discard / error
    flows; `Settings.test.tsx` covers the inline-edit state
    machine, client-side validation, server PATCH errors, and
    restart-required badges. Run with `npm test`.
  - The in-process TUI launcher path (`runInProcessTUI`) is split
    into a testable `prepareInProcessTUI` (URL resolve, log
    redirect, model construction) and a thin `prog.Run()` wrapper.
    New tests cover missing-HTTP-addr error, log-redirect
    correctness, cleanup restoring the original writer, the
    constructed client actually reaching the daemon, plus a
    teatest-driven smoke test of the bubbletea Update loop against
    a stub HTTP daemon.
  - `internal/api.Server` now exposes `BoundAddr()`, and
    `Daemon.HTTPListenAddr()` prefers the actually-bound address
    when the listener has resolved an ephemeral `:0` port. Fixes
    a long-standing bug in the `HTTPListenAddr` docstring claim
    "helpful for tests using an ephemeral `:0` port" — it really
    is now.

### Added

- **Interactive daemon launcher.** `gophertrunk` (no args) now prompts
  the operator on a TTY for what to drive: `[1]` in-process TUI, `[2]`
  bundled web SPA in the system browser, or `[3]` stay headless.
  Non-TTY stdin (systemd, Windows service, Docker) auto-selects
  headless so service managers see no behaviour change. New flags
  preselect: `-tui`, `-web`, `-headless`; the three are mutually
  exclusive. See [`docs/launcher.md`](docs/launcher.md).
- **Live settings editing.** New `PATCH /api/v1/settings` endpoint
  accepts a sparse patch (every field optional), writes the result to
  `config.yaml` preserving comments + formatting, and hot-reloads the
  fields the daemon knows how to change in-process (audio volume /
  mute / recording, scanner scan mode, log level). Other fields
  ("restart required") are written to disk and flagged in the
  response so the SPA / TUI can render badges. An mtime guard refuses
  to clobber a config.yaml that was edited externally while the
  daemon was running.
- **Live import.** New `POST /api/v1/import` (multipart),
  `POST /api/v1/import/{id}/commit`, `DELETE /api/v1/import/{id}`
  endpoints let operators upload RadioReference PDFs / multi-section
  CSVs to a running daemon, preview the parsed systems, and commit
  into `config.yaml` without restarting. The TUI grows an Import
  panel (Stage → Preview → Result); the web SPA grows a matching
  `/import` route with a native file picker.
- **Startup hardening.** A new pre-flight step auto-creates the
  recordings / storage / cc-cache parent dirs and verifies TLS
  cert/key parse cleanly before the daemon binds. SDR-pool open
  failures and missing talkgroup CSVs collect into `startup_warnings`
  (surfaced on the runtime DTO + the launcher menu) instead of
  vanishing into the log. HTTP and gRPC bind failures now abort the
  daemon cleanly instead of being demoted to warnings — the launcher
  never lands against a half-dead daemon.
- **Embedded web SPA.** The daemon binary now embeds the built SPA
  (when `make web-build` was run before `go build`) and serves it
  at `/` on the HTTP API. `gophertrunk -web` opens the daemon URL
  directly; client-side routes (`/scanner`, `/settings`, `/import`,
  …) fall back to `index.html` so React-Router takes over. Fresh
  checkouts without a `web/dist/` build keep the existing sibling-
  directory discovery path. See [`docs/web.md`](docs/web.md).
- **Inline-editable Settings.** Every editable runtime knob the
  daemon hot-reloads (audio volume / mute, log level, scanner scan
  mode, …) plus the restart-required ones are now editable from
  both the TUI Settings panel (cursor + Enter to edit, Enter to
  save, Esc to cancel) and the web SPA's `/settings` route. Rows
  show a `[restart]` badge when the daemon can't hot-apply.
- **SIGHUP config reload.** Sending `SIGHUP` to a running daemon
  reloads `config.yaml`, diff-applies hot-reloadable fields, and
  logs a list of restart-required changes. The signal handler is a
  no-op on Windows.
- **Single-instance lock.** The daemon now flocks
  `<configdir>/.gophertrunk.lock` at startup so two instances aimed
  at the same `config.yaml` can't both try to claim the same
  RTL-SDR devices. The contender exits with a clear "another
  gophertrunk is running (pid=…, started=…)" message instead of an
  opaque libusb error.
- **Friendlier YAML errors.** `config: <path>: parse error …` now
  carries the resolved config path and a hint to run the wizard or
  recheck indentation.
- **Patent-posture notice plumbed through `startup_warnings`.**
  The AMBE+2 advisory no longer scrolls past on the daemon log
  immediately before the launcher prompt; it lands in the warnings
  channel and surfaces on the launcher menu / TUI dashboard / runtime
  DTO. `GOPHERTRUNK_QUIET_BANNER=1` still suppresses it for CI.

### Changed

- **Security defaults flipped for closed-LAN deployments.** Empty
  `api.auth.mode` now defaults to `disabled` (was `auto`) and empty
  `api.cors.allowed_origins` now permits any origin (was strict). The
  daemon still warns loudly at startup when these defaults take
  effect on a non-loopback bind, but the common single-host setup no
  longer needs explicit auth + CORS config to talk to the web SPA
  from `file://`. Operators on hostile networks opt back in via
  explicit `api.auth.mode: required` + `api.cors.allowed_origins:
  ["http://laptop.local:5173"]`. The default `api.http_addr` is now
  `127.0.0.1:8080` (was empty) so the bundled launcher's TUI / web
  paths work out of the box.

- **Config auto-discovery.** `gophertrunk run` (no `-config` flag)
  now walks `$GOPHERTRUNK_CONFIG` → `<UserConfigDir>/GopherTrunk/config.yaml`
  → `<Home>/Documents/GopherTrunk/config.yaml` → `./config.yaml`
  and loads the first match, printing `config: loaded <path>` on
  startup. When the chosen directory holds 2+ `*.yaml`/`*.yml`
  files, an interactive numbered picker prompts the operator on
  stdin (non-TTY launches like Windows services / systemd / CI
  auto-select the first match with a stderr warning instead of
  hanging). `internal/config.Discover()` + `DiscoverWith(opts)` for
  programmatic callers.
- **Windows installer "editable-files folder" page.** The Inno
  Setup wizard now asks where the operator's `config.yaml` should
  live (default `Documents\GopherTrunk`), seeds a starter file
  there (preserved across re-install + uninstall), pins
  `HKCU\Environment\GOPHERTRUNK_CONFIG` so the daemon finds it
  without `-config`, and adds a Start Menu shortcut "Edit my
  config.yaml (Notepad)". See [`install-windows.md`](docs/install-windows.md).
- **`gophertrunk sdr list --probe`** opens each enumerated device
  long enough to run the demod + tuner bring-up, populating the
  TUNER + gains columns. Without the flag those columns stay
  blank (Enumerate only reads USB descriptors, so the command is
  fast and never collides with a running daemon).
- **Config-builder wizard quality-of-life.** `←` / `→` toggles
  boolean fields (the footer hint already promised this). The
  path field expands `%VAR%` (Windows), `$VAR` / `${VAR}` (POSIX),
  and leading `~` at write time; the review screen shows
  "resolves to: \<abs\>" when expansion changes the path. The
  default write target now consults `$GOPHERTRUNK_CONFIG` and
  falls back to `<UserConfigDir>/GopherTrunk/config.yaml` when
  the current directory isn't writable (fixes "Access is denied"
  when the binary is launched from `C:\Program Files\GopherTrunk\`).
  `MkdirAll` errors on commit are surfaced instead of swallowed.
- `gophertrunk import-pdf` subcommand parses trunking-system data
  from RadioReference.com PDF exports **and** from structured
  multi-section CSV bundles, merging both into the operator's
  `config.yaml` plus per-system Trunk-Recorder-style talkgroup CSVs.
  Launches a Bubbletea TUI by default for reviewing/pruning sites and
  toggling per-talkgroup Scan/Lockout/Priority before write;
  `-no-tui`/`-dry-run`/`-force` flags cover scripting and CI bring-up.
  PDF and CSV sources are mixable in a single invocation (`-pdf` and
  `-csv` are both repeatable). Atomic writes (in-memory schema
  validation + temp file + rename) so a malformed source never
  corrupts the existing config. Supports P25 Phase 1 + Phase 2 PDFs;
  CSV bundles cover P25/DMR/NXDN. See
  [`docs/import.md`](docs/import.md) for the full operator reference
  and CSV format spec.
- Capture-spec **acceptance criteria** for every real-air-blocked
  follow-up at [`samples/<proto>/README.md`](samples/): TETRA
  wants 5 s lock latency + ≥ 90% frame recovery + a new
  `gophertrunk_tetra_viterbi_corrections` Prometheus histogram
  (gated by `metrics.detailed_fec: true`, not yet wired); NXDN
  wants ≥ 80% CRC-verified CAC bursts + SystemID match + 3 s
  lock; DMR Tier II wants byte-for-byte FLC match + clean
  Terminator-with-LC handling; MPT 1327 wants ≥ 95% true-positive
  lock rate + monotone tolerance sweep. [`samples/README.md`](samples/README.md)'s
  top-level table now shows status (✅ closed vs ⏳ capture
  pending) plus per-protocol "what captures buy" — DMR Tier II
  and MPT 1327 captures are optional secondary validation rather
  than the blocker (closed algorithmically in PR-A / PR-C).
- `internal/version` now exposes `Version`, `Commit`, and
  `BuildTime` (all `-ldflags`-injectable) plus a `String()`
  formatter (`"vX.Y.Z (sha=…, built=…)"`). Makefile and the
  release workflow both populate all three. `gophertrunk version`
  CLI subcommand prints the formatted string; the daemon logs it
  on startup.
- AMBE+2 patent-posture banner: daemon logs a one-line notice at
  startup pointing operators at
  [`docs/vocoders.md`](docs/vocoders.md). Suppressible via
  `GOPHERTRUNK_QUIET_BANNER=1` for CI / test harnesses.
- `make release-dry-run VERSION=v0.99.0` rehearses the release
  build locally — produces a `dist/dry-run/gophertrunk` with the
  supplied version metadata injected and a `SHA256SUMS` file.
  See [`CONTRIBUTING.md` §"Cutting a release"](CONTRIBUTING.md#cutting-a-release).
- Toolchain pinned to Go 1.25.10 (closes 23 stdlib CVEs in the
  default 1.25.0 toolchain auto-downloaded by `go 1.25.0` in
  go.mod).
- CI hardening: `vulncheck` job runs `govulncheck` against the
  direct + transitive dependency graph; `licenses` job regenerates
  the transitive-deps inventory via `google/go-licenses` and
  diffs against the committed `THIRD_PARTY_LICENSES.csv`;
  `integration` job runs `make test-integration` across the whole
  module to backstop the existing `cmd/gophertrunk/`-only target.
- `Makefile` targets: `make vulncheck`, `make licenses`,
  `make test-integration`.
- [`THIRD_PARTY_LICENSES.md`](THIRD_PARTY_LICENSES.md) — hand-
  curated direct-deps license table sourced from `go.mod` plus the
  ISC attribution for the mbelib-derived AMBE+2 / IMBE codebook
  tables.
- `SECURITY.md`, `CONTRIBUTING.md`, and a systemd unit template
  ([`docs/gophertrunk.service`](docs/gophertrunk.service)) for
  operators standing the daemon up on Linux servers.
- Optional TLS on both the HTTP API and the gRPC server via
  `api.tls_cert` / `api.tls_key` in `config.yaml`. Plain TCP
  stays the default for loopback / trusted-LAN deployments. See
  [`docs/hardening.md` §"Transport encryption (TLS)"](docs/hardening.md#transport-encryption-tls).
- Extended `GET /api/v1/health` diagnostics:
  `pool_attached_count`, `active_calls`, `db_connected`,
  `metrics_enabled`, `auth_mode`, `version` alongside the legacy
  `status` + `now`. Supports k8s / Nomad readiness probes that
  distinguish "process up" from "actually working".
- HTTP server now sets `ReadTimeout` (30 s), `WriteTimeout`
  (30 s), and `IdleTimeout` (120 s) on top of the existing
  `ReadHeaderTimeout`. Streaming endpoints (SSE, audio stream)
  opt out per-request via
  `http.ResponseController.SetWriteDeadline(time.Time{})`.
- gRPC server now configures `keepalive.ServerParameters`
  (30 s idle ping, 10 s ack timeout) +
  `KeepaliveEnforcementPolicy` (5 s min-time floor,
  `PermitWithoutStream: true`) so long-lived `StreamAudio`
  subscribers detect dead peers cleanly.
- Graceful shutdown drain window for the HTTP server bumped from
  5 s to 30 s so in-flight SSE / WebSocket / audio subscribers
  drain instead of being torn down mid-frame.
- AMBE+2 knox / call-alert dual-tone vendor-override hook:
  [`ambe2.SetKnoxTone`](internal/voice/ambe2/knox.go). Operators
  with a per-vendor reference register
  `(freqA, freqB)` pairs for `b1 ∈ [144, 163]` and the matching
  tone frames synthesise through the same DTMF dual-tone path
  (phase-continuous + AGC-scaled).
- Voice calibration plumbing:
  [`cmd/voice-calibrate`](cmd/voice-calibrate/) CLI wrapping
  `calibrate.Compare`, per-vocoder testdata READMEs, and an
  end-to-end recipe at
  [`docs/voice-calibration.md`](docs/voice-calibration.md).
- DVSI USB-3000 / AMBE-3003 hardware backend scaffolding behind
  `-tags dvsi`. AMBE-3003 wire protocol + `Vocoder` + `Transport`
  interface + `voice.Vocoder` conformance + `init()`
  registration all ship; the USB / FTDI plumbing remains a stub
  returning `ErrNoDevice` (hardware integration follows when a
  chip is available for round-trip testing). Loopback `Transport`
  exercises the wire protocol + Vocoder state machine in CI.
- YSF FICH on-air codec: `EncodeFICHOnAir` / `DecodeFICHOnAir`
  in [`internal/radio/ysf/fich_trellis.go`](internal/radio/ysf/fich_trellis.go)
  per the MMDVMHost / DSDcc / Pi-Star reference (puncture
  positions `{0, 1, 102, 103}` + column-major 10×10 interleave).
  Exhaustive single-bit-flip recovery test confirms every one of
  the 100 on-air positions is Viterbi-corrected.
- DMR Tier II / Tier III symbol-density diagnostic test pair in
  [`cmd/gophertrunk/dmr_tier2_diagnostic_test.go`](cmd/gophertrunk/dmr_tier2_diagnostic_test.go)
  that localises the divergent statistic between the two
  synthesized fixtures.
- MPT 1327 CWSC Hamming-distance tolerance via the new
  `mpt1327_cwsc_tolerance` per-system config key. Default value
  is `2` (matches commercial MPT 1327 receivers on noisy on-air
  captures); operators replaying pre-stripped synthesized
  fixtures opt back into exact-match with `0`.

### Changed

- DMR Tier II pipeline `ClockGain` lowered from 0.025 to 0.015
  in [`internal/scanner/ccdecoder/pipelines.go`](internal/scanner/ccdecoder/pipelines.go)'s
  `newDMRTier2Pipeline`. The diagnostic test above surfaced that
  Tier II's BPTC(196, 96)-encoded payload's class-3 dibit
  overrepresentation (21.4% vs Tier III's 5.1%) and matching
  mean-transition magnitude (1.27 vs 0.90) slipped the
  Mueller-Müller clock loop at 0.025. The more conservative gain
  stays locked under the harder symbol distribution; live
  captures benefit equally. Lifts the
  `TestDaemonCCDecodesDMRTier2` `t.Skip` that's been in place
  since PR #184.

### Fixed

- `TestDaemonCCDecodesDMRTier2` no longer skips — see the
  Tier II ClockGain change above.

### Documentation

- New: [`SECURITY.md`](SECURITY.md), [`CONTRIBUTING.md`](CONTRIBUTING.md),
  [`docs/voice-calibration.md`](docs/voice-calibration.md),
  [`docs/gophertrunk.service`](docs/gophertrunk.service).
- Extended: [`docs/hardening.md`](docs/hardening.md) gains
  "Transport encryption (TLS)", "Health endpoint diagnostics",
  "Connection-drain window", and "Timeouts and keep-alive"
  sections.
- Extended: [`docs/vocoders.md`](docs/vocoders.md) gains
  "Voice calibration plumbing", "Knox / call-alert extension
  hook", and "DVSI backend layout" sections.
- Updated: README's `Status & known gaps` and `Roadmap`
  sections — MPT 1327 CWSC, DMR Tier II fixture, YSF on-air
  codec, and vocoder calibration plumbing all moved from
  "remaining follow-up" to "now shipping" or "real-air capture
  pending".

---

## Historical entries

The project's pre-changelog history is captured in git — every
merged PR has a descriptive title and commit body. Reconstruct a
historical changelog from a tagged release with:

```sh
git log --oneline --no-merges <prev-tag>..<this-tag>
```

The first tagged release will fold this `Unreleased` section into
a versioned heading and start a fresh `Unreleased` for ongoing
work.
