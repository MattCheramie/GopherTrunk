---
layout: page
title: Per-call voice diagnostics
description: One structured record per voice call (grant, IQ tap, decode counters, how the call ended), in the log and from the REST API, for working out why a granted call recorded nothing
nav_group: Reference
---

# Per-call voice diagnostics

When a call is granted and the recording comes out empty, short or garbled,
the cause can be in any of four places: the grant (wrong frequency, wrong
timeslot), the IQ the voice chain received (nothing, a stall, dropped
chunks, a weak signal), the decode (no frame sync, every burst on the other
slot, no descramble seed), or the call's end (hangtime, the no-voice startup
window, the engine). Until now the evidence was spread across several log
lines, some only at `debug`, with no shared key.

`log.voice_diagnostics` puts it in **one record per voice call**, written
when the call ends (issue
[#1438](https://github.com/MattCheramie/GopherTrunk/issues/1438)).

```yaml
log:
  voice_diagnostics: true
```

It is off by default. When it is off, no record is built and no extra line
is logged. It is applied on a config reload and takes effect from the next
call, so it can be turned on while a symptom is live and off again
afterwards, without a restart.

## Where the record appears

**The log.** One INFO line per call at its end,
`composer: voice call diagnostics`. In the text format the record's five
parts are prefixed `grant.`, `tap.`, `sdr.`, `decode.` and `outcome.`; in the JSON
format (`log.format: json`) they are nested objects. Like the other
`composer:` lines, it goes to stderr and `log.file`, not to `message_log`
or `event_log`.

**The REST API.** The daemon keeps the last 256 records in memory. They
are not saved, so a restart clears them.

- `GET /api/v1/diag/voice` returns `{"enabled": …, "records": [ … ]}`,
  newest first. Optional filters: `serial=`, `system=`, `protocol=`, `tg=`,
  and `limit=` (default 50, `0` = all kept).
- `GET /api/v1/diag/voice/{call_id}` returns one record. It answers 404
  when that call is not kept (diagnostics were off when it started, or it
  is older than the last 256 calls).

`call_id` is the number the voice pool gives a call when it binds a voice
source to it. It is not the call-history row id, and it starts again from 1
after a restart. A call the engine starts without the voice pool (a
conventional scan-list call) has `call_id` 0, so those are found through the
list (`serial=`, `tg=`), and `GET /api/v1/diag/voice/0` answers 400. To find
a history row's record, match on `serial` (the voice source) and
`started_at`.

## The fields

### Identity

`call_id`, `system`, `protocol`, `tg`, `src` (the grant's source radio,
when it named one), `serial` (the voice source the call was bound to),
`started_at`, `ended_at`.

### `grant`: what the control channel asked for

| Field | Meaning |
|---|---|
| `freq_hz` | the voice frequency the grant resolved to |
| `channel_id`, `channel_num` | the raw identifiers it was resolved from (P25 band-plan id and channel number, DMR LCN): a wrong frequency can be traced back to the parse |
| `timeslot` | the grant's 1-based TDMA timeslot; 0 when the protocol has none or the grant named none |
| `nac` | P25 NAC, when the grant carried one |
| `encrypted`, `data_call` | the grant's service options |
| `p25_demod_mode` | P25 Phase 1 voice demodulator |
| `p25p2_seed` | the P25 Phase 2 descramble seed the grant carried; absent means the chain had to wait for the site's identity |
| `dmr_interleaved_voice`, `tetra_usage_marker`, `individual`, `conventional` | protocol-specific, present when set |

### `tap`: what the voice chain received

| Field | Meaning |
|---|---|
| `serial`, `rate_hz` | the source and the sample rate the chain was built for |
| `shared` | a same-carrier TETRA call: its IQ is the control carrier's stream, shared with the other calls on it, and the counts are that stream's during this call |
| `ddc` (`physical_serial`, `physical_center_hz`, `target_hz`, `offset_hz`, `in_rate_hz`, `out_rate_hz`) | for a wideband voice tap: the SDR it is carved from, that SDR's centre, the channel, the nominal down-converter offset between them, and the rates either side |
| `ddc.converter` | `overlap-save` when the tap is a shared tap on the wideband engine's overlap-save bank (`tuner_strategy: ols`) instead of a down-converter of its own; absent otherwise. Such a tap delivers its IQ in 20 ms blocks behind a 2.5 ms filter delay, so `first_chunk_ms` and `max_gap_ms` follow that cadence |
| `ddc.clock_correction_hz`, `ddc.clock_ppm` | present when the tap was moved to [follow the SDR's clock error](#voice-taps-that-follow-the-clock-error): how many Hz were added to `offset_hz` for this call, and the error that came from |
| `chunks`, `samples`, `seconds` | the IQ that reached the chain |
| `dropped_chunks` | chunks lost on the way (a lagging subscriber, or the SDR driver); `unknown` / null when the source cannot say |
| `rms_dbfs`, `peak_dbfs` | mean power and strongest sample over the whole call |
| `first_chunk_ms`, `last_chunk_ms` | when the first and last chunk arrived, from the call's start |
| `max_gap_ms` | the longest wait between two chunks: a stalled stream shows here even when the totals look plausible |

### `sdr`: the SDR and how far off frequency the carrier was

An SDR whose clock is a few ppm off moves every channel it receives by the
same few ppm. The receivers' carrier loops remove it before anything is
logged, so it does not show anywhere else, and past a limit a voice chain
stops decoding while the control channel still locks (issue
[#1438](https://github.com/MattCheramie/GopherTrunk/issues/1438)).

| Field | Meaning |
|---|---|
| `serial` | the physical SDR the call's IQ came from: the parent SDR of a wideband voice tap, otherwise the voice source |
| `ppm_configured` | the `sdr.ppm` that SDR was opened with; `unknown` / null when the daemon does not hold it (a same-carrier TETRA tap) |
| `carrier_offset_hz` | the received carrier's offset from the grant frequency as this SDR receives it, positive above it; null when the voice chain's receiver measured none. It is the receiver's measurement plus `carrier_tap_hz` where there is one |
| `carrier_offset_ppm` | the same in ppm of the grant frequency |
| `carrier_tap_hz` | present when the call's wideband tap was moved to [follow the SDR's clock error](#voice-taps-that-follow-the-clock-error): the part of the offset the tap took out before the receiver saw the stream |
| `carrier_coarse_hz`, `carrier_afc_hz` | the two stages the receiver removed the rest in, where it has two: what its one-shot acquisition took out, and where its tracking loop sat on top of that. Their sum, with `carrier_tap_hz`, is `carrier_offset_hz` |
| `symbol_timing_ppm` | the received symbol rate against the nominal one, in ppm, positive when symbols arrive faster than this SDR's sample clock says they should |
| `symbol_timing_err_ppm` | the reading's own error estimate: `symbol_timing_ppm` is not known better than this. See [how far to trust it](#how-far-to-trust-a-symbol-timing-reading) |
| `symbol_timing_span_s` | the seconds of decoded signal that reading was fitted over |

Which voice chain reports what:

| Voice chain | Offset | Coarse / AFC split | Symbol timing |
|---|---|---|---|
| P25 Phase 1 | yes | autotune correction / C4FM AFC or CQPSK carrier loop | C4FM only |
| P25 Phase 2 | yes | carrier seed / Costas loop | yes |
| DMR | yes | coarse acquirer / AFC (a running mean, since that loop follows the data) | no |
| TETRA | yes, while speech frames decode | no | no |
| NXDN, dPMR | yes | no | no |
| YSF, D-STAR, TETRA DMO, analog | no | no | no |

**The split says how the call was decoded.** A call whose coarse stage
found nothing (`carrier_coarse_hz` 0) and whose loop sits near the edge of
its range was decoded on luck: the P25 Phase 2 Costas loop pulls in about
±750 Hz by itself. A large `carrier_coarse_hz` with a small
`carrier_afc_hz` is the healthy shape on an SDR that is off frequency.

**The symbol timing says whose fault an offset is.** An SDR has one
reference clock, and both its tuning and its sample rate come from it. So
an SDR that is off shows the same ppm, with the same sign, in
`carrier_offset_ppm` and in `symbol_timing_ppm`. A wrong frequency (a band
plan with the wrong base or spacing, a channel typed off its raster, a
transmitter that is itself off) moves the carrier and leaves the symbol
rate alone:

| `carrier_offset_ppm` | `symbol_timing_ppm` | `symbol_timing_err_ppm` | Reading |
|---|---|---|---|
| +4.4 | +4.2 | 0.4 | the SDR's clock is 4.4 ppm off |
| +4.4 | -0.1 | 0.4 | the SDR's clock is fine; the frequency is wrong by 4.4 ppm |
| +4.4 | +1.9 | 4.1 | the symbol timing settles nothing: it is not known to better than 4 ppm |
| +0.3 | +0.2 | 0.3 | nothing to see |

The symbol timing is read from the receiver's timing loop: every symbol the
loop emits moves its sampling instant by the received symbol period, so a
line fitted through those instants has that period as its slope. The first
1.5 s after lock are left out (the loop is still settling, and a fit taken
there read 30 ppm as 21), and so is the last 0.75 s before the signal went.
A reading needs 3 s of unbroken decoded signal after that, so a short call
has none (the fields are absent). Of a call's unbroken stretches, the one
with the smallest error estimate is reported. It reads about 2 % short of a
large error.

It is not measured on the P25 Phase 1 CQPSK demodulator (`p25_demod_mode:
cqpsk`), whose equalizer takes up timing drift before the loop sees it, or
on the DMR, TETRA, NXDN and dPMR chains.

#### How far to trust a symbol timing reading

A line through the sampling instants always gives a number, and two things
make that number wrong without making it look wrong. `symbol_timing_err_ppm`
is there for both.

**A timing loop that wanders.** On a weak signal the loop's phase drifts
slowly, and a line fits a slow drift as well as it fits a clock error. How
much depends on the receiver. Measured on synthetic signals at a true 0 ppm:

| Receiver | Signal (C/N in 12.5 kHz) | Error of a 5 s reading (rms) | Error of a 30 s reading (rms) |
|---|---|---|---|
| P25 Phase 2 | every level tried | 0.03 to 0.2 ppm (worst 0.5) | smaller still |
| P25 Phase 1 C4FM | 37 dB | 0.3 ppm (worst 0.9) | under 0.2 ppm |
| P25 Phase 1 C4FM | 29 dB | 0.6 ppm | under 0.2 ppm |
| P25 Phase 1 C4FM | 23 dB | 1.4 ppm | under 0.2 ppm |
| P25 Phase 1 C4FM | 17 dB | 3.6 ppm (worst 6.1) | 0.2 ppm |
| P25 Phase 1 C4FM | 15 dB | 8 to 10 ppm | 0.6 ppm |
| P25 Phase 1 C4FM | 13 dB | 8 to 10 ppm | about 5 ppm |

So a P25 Phase 2 call of a few seconds measures the clock well, and a P25
Phase 1 call does only when it is strong, long, or the error is large. A
Phase 1 control channel's 30 s windows are tight down to about 17 dB.

**Lost IQ.** Samples dropped on the way to the receiver shorten the stream
by no whole number of symbols, so the loop comes back with its sampling
instants a fraction of a symbol away, and a line fitted across that step is
bent. One dropped chunk in the middle of a 9.5 s stretch read a true 0 ppm
as -10. Everything the daemon knows about a break ends the stretch being
fitted, so that the reading comes from one side of it: the IQ loss counted
for the call's stream or the SDR's driver, a P25 Phase 1 LDU that arrived
short, a P25 Phase 2 timeslot grid that had to be laid down again, a timing
re-seed, and any pause of more than 0.4 s in decoded frames. A stream that
loses chunks every few seconds therefore gives no reading at all.

The estimate itself comes from the stretch cut into four and into eight
consecutive pieces: how far the pieces' mean drift scatters about a
straight line says how well a line describes the stretch, and a wander or
an uncounted step shows there. `symbol_timing_err_ppm` is five standard
errors of the slope, and never less than 0.2. In the tests every wandering
or broken reading sat inside its estimate (the closest came to 0.85 of it).

The [clock warning](#the-sdr-clock-warning) uses a symbol timing reading
only when its error estimate is within the tolerance it is compared at
(1.5 ppm, or 35 % of the carrier's ppm where that is more). A looser
reading is still in the record, for a person to weigh.

Where a driver's ppm setting corrects the tuning only, a configured
`sdr.ppm` removes the error from the carrier and leaves it in the symbol
timing. The RTL-SDR driver corrects both.

### `decode`: the voice chain's own counters

This is the chain's existing end-of-call line, copied into the record (the
`serial` and `system` keys are left out because the record already has
them). Which counters appear depends on the protocol:

- **P25 Phase 2**: the `composer: p25p2 call census` line. `air_bursts`,
  `voice_bursts` (on the recorded channel), `other_slot_voice_bursts`,
  `voice_bursts_by_lch` (voice bursts on logical channels 0 and 1, for
  example `0/115`), `grant_timeslot`, `logical_channel`,
  `descramble_seed_known`, `mac_bursts`, `mac_pdus`, `iq_seconds`,
  `channel_rate_hz`, `dibits`, `first_burst_ms`, `last_burst_ms`, the
  carrier measurement and the per-DUID counts. `channel_rate_hz` is the
  rate the voice chain's front end hands the receiver: 48000 on a wideband
  tap and on a voice SDR whose rate 48 kHz divides, otherwise near it (a
  3 MS/s voice SDR gives 48387.1). The receiver then resamples to a whole
  number of samples per symbol, and `demod_rate_hz` (48000) appears beside
  it. The carrier measurement is `carrier_seed`:
  `measured` (with `carrier_seed_hz`, the coarse estimate, `carrier_seed_ms`,
  when in the call it was made, and `carrier_offset_hz`, where the receiver
  ended up), `none` (no window in the call held a carrier, so the receiver
  had only its fine loop, which pulls in ±750 Hz; it measures every window
  for the first 3 s and one every 0.25 s after that), or `measuring` (the
  call ended within those 3 s). When the frame sync steers the carrier
  (issue #1466), `carrier_steps` and `carrier_reseeds` count the quarter-turn
  steps and the re-seeds the framer drove, and `carrier_offset_hz` is printed
  after a step even when no window measured a seed.
- **P25 Phase 1**: `ldus`, `uncorrectable_ldus`, `gated_ldus`,
  `corrected_bit_errs`, `short_ldus`, `missing_symbols` and the RS
  failure counts. On a `cqpsk` system also `equalizer_reseeds` and the
  carrier measurement, `carrier_seed`, as for Phase 2 above, except that
  the CQPSK fine loop pulls in about ±600 Hz (see
  [voice calibration](voice-calibration.md)).
- **DMR**: the quality counters, plus `unrouted_superframes` (superframes
  the slot router gave to the other timeslot) and the slot the chain bound.
- **TETRA, NXDN, dPMR, YSF, D-STAR, TETRA DMO, analog FM / AM**: the
  chain's own end-of-call line.

### `outcome`: how the call ended

| Field | Meaning |
|---|---|
| `reason` | the engine's end reason (`normal`, `timeout`, `preempted`, …) |
| `ended_by` | which part of the daemon ended it: `voice_hangtime` (voice stopped for `voice_hangtime_ms`), `no_voice_window` (no voice decoded within the startup window), `foreign_talkgroup` (the channel carried another talkgroup), or `engine` (anything else; `reason` says what) |
| `duration_ms` | start to end |
| `voice_seen`, `first_voice_ms`, `last_voice_ms` | whether the chain decoded any voice, and when |
| `voice_frames` | the voice frames the chain accepted (on analog FM, the audio blocks written while the channel carried voice) |
| `no_voice_window_ms` | the no-voice startup window the call ran under (2 × `voice_hangtime_ms`) |

A call ended by the no-voice window also logs, whether diagnostics are on
or not, `composer: no voice decoded within the no-voice startup window;
ending the call` with the window, the elapsed time, and the `sdr` fields
above: `sdr`, `ppm_configured`, and `carrier_offset_hz` with
`carrier_offset_ppm`, or `carrier_offset="not measured"`.

A no-voice line also carries `carrier_coarse_hz` / `carrier_afc_hz` and
`symbol_timing_ppm` with `symbol_timing_err_ppm` when the chain measured
them.

The P25 `control channel locked` line also prints `carrier_offset_hz` and
`carrier_offset_ppm`, the offset the control channel locked with, on both
the single-channel and the wideband decoders.

## The control channel carrier line

The control channel is the one signal an SDR receives all day, so it is
the earliest and steadiest reading of that SDR's clock: it is there before
the first call, and on an SDR that never carries voice. With
`log.voice_diagnostics` on or off, the daemon logs it:

```
level=INFO msg="control channel carrier: how far the locked control channel sits from its configured frequency as this SDR receives it (an SDR whose clock is off shows the same ppm in symbol_timing_ppm; a wrong frequency shows it in the carrier alone)"
  sdr=0123456789ABCDEF system=metro freq_hz=771206250 carrier_offset_hz=3391
  carrier_offset_ppm=4.4 symbol_timing_ppm=4.31 symbol_timing_err_ppm=0.4 symbol_timing_span_s=30 ppm_configured=0
```

The line is written 5 to 10 seconds into a lock, with the carrier alone.
It is written once more, with the symbol timing, when that has 10 s of
unbroken lock behind it (`symbol_timing_span_s` says how long the stretch
is and `symbol_timing_err_ppm`
[how far to trust it](#how-far-to-trust-a-symbol-timing-reading)), and
again when the offset has moved by 250 Hz (or 0.5 ppm of the channel, where
that is more) and two readings 5 s apart agree on where it moved to, at
most once a minute. A lock that ends is forgotten, so the next lock is
reported afresh.

| Control channel | Offset | Symbol timing |
|---|---|---|
| P25 Phase 1 (single-channel and wideband) | yes | C4FM only |
| P25 Phase 2 (single-channel and wideband) | yes | yes |
| TETRA, TETRA DMO (single-channel) | yes | no |
| DMR, NXDN and the others | no line | no |

A TETRA line is the receiver's own carrier estimate, which is ambiguous by
a quarter of the symbol rate: a TETRA offset that reads 4.5 kHz from the
one before is that ambiguity, not the carrier.

A control channel's symbol timing is fitted over the latest 30 s of lock,
not since the lock began, so it follows a clock that drifts as the SDR
warms up. It counts only while frames decode, and a stretch ends at any IQ
the SDR's driver or the decoder's queue dropped, so after a drop the line
shows a shorter `symbol_timing_span_s` until the next 30 s are in. The same
numbers feed the [clock warning](#the-sdr-clock-warning) below.

`GET /api/v1/scanner` now fills `carrier_offset_hz` on a wideband P25
system's row too; only the single-channel decoder's row carried it before.

## The SDR clock warning

An SDR whose reference clock is off receives every carrier off frequency by
the same parts per million. The daemon says so on its own, with
`log.voice_diagnostics` on or off, once the evidence is in:

```
level=WARN msg="composer: this SDR's clock looks off: its recent calls' carriers all sat about the same ppm off frequency, past what the receivers' fine carrier loops pull in, so decoding depends on each call's coarse acquisition"
  sdr=0123456789ABCDEF calls=3 carrier_offset_ppm=4.4 carrier_offset_hz=3397
  freqs_mhz=771.20625,771.50625,771.95625 ppm_configured=0 driver=airspy
  remedy="sdr.ppm has no effect on this driver: write the correction into the unit with airspy_calibrate (about 4400 ppb, sign opposite to the offset), power-cycle it, and check that the offset reads near 0"
```

From voice calls, it is written when all of these hold for one physical
SDR (the parent of a wideband tap, as in the `sdr` part above):

- at least three of its last five voice calls measured a carrier offset;
- they agree: each is within 1 ppm of their median (or within 300 Hz of it,
  where that is more, as on VHF);
- the median is 1 kHz or more. Below that every receiver's fine carrier loop
  pulls the carrier in by itself;
- the calls were granted by a control channel, or they span two frequencies.
  A site's repeaters are held far tighter than any SDR, so trunked calls that
  agree are the SDR's clock. Calls of one scan-list channel may all be one
  handheld that is itself off frequency, so those count only across two
  channels.

`remedy` follows the driver. `sdr.ppm` is applied by the RTL-SDR, rtl_tcp and
SoapyRemote drivers; for those the line gives the size of the value to set
(the sign that brings the offset to 0 is the right one). Airspy, HydraSDR,
Airspy HF+, HackRF, ka9q-radio and the sidecar driver ignore `sdr.ppm`, and
the line says what works instead.

### The second witness: symbol timing

One other fault puts every carrier the same distance off: frequencies that
are wrong. Grants that resolve through a band plan with the wrong base or
spacing do it, and so does a control channel typed off its raster. The
carrier alone cannot tell that from a clock error. The
[symbol timing](#sdr-the-sdr-and-how-far-off-frequency-the-carrier-was)
can, and when at least two of the counted calls measured it
[tightly enough](#how-far-to-trust-a-symbol-timing-reading) (an error
estimate within the tolerance below), the warning uses their median:

- **Symbol rate off by the carrier's ppm** (within 1.5 ppm, or 35 % of the
  carrier's ppm where that is more): the warning above, with
  `symbol_timing_ppm` added and the message ending "the received symbol
  rate is off by the same ppm, which a wrong frequency would not do".
- **Symbol rate on the nominal one**: a different warning, with no ppm
  remedy, because following one would detune a good SDR:

  ```
  level=WARN msg="composer: carriers on this SDR sit off frequency, but its clock does not look like the cause: its recent calls' carriers all sat about the same ppm off frequency, while the received symbol rate is on the nominal one, and an SDR whose reference is off shows the same ppm in both"
    sdr=0123456789ABCDEF calls=3 carrier_offset_ppm=4.4 carrier_offset_hz=3397
    freqs_mhz=771.20625,771.50625,771.95625 symbol_timing_ppm=-0.1 ppm_configured=0 driver=airspy
    remedy="check the frequencies this SDR was given before touching its ppm: the system's band plan or channel table, a control channel frequency typed off its channel, or a transmitter that is itself off frequency"
  ```
- **No symbol timing, or it settles nothing** (readings too loose to
  count, a carrier error under about 3 ppm, or a symbol rate that is
  neither): the first warning, unchanged.
  Without a symbol timing reading, compare the control channel's
  `carrier_offset_hz` with the calls': near 0 on the control channel while
  the calls sit kilohertz off points at the band plan.

### From the control channel alone

A locked control channel feeds the same warning (`source="control
channel"` in place of `calls=`). One frequency's carrier is not evidence by
itself, so this needs all of: a carrier 1 kHz or more off, a symbol timing
reading over at least 10 s of lock whose error estimate is within the
tolerance, and the two agreeing on a cause as above. It covers two cases the calls cannot: an SDR that hosts only a
control channel, and an SDR so far off that no voice chain ever finds a
carrier to measure. It needs a control channel whose symbol timing is
measured (P25 Phase 1 C4FM, P25 Phase 2).

The warning is given once per SDR, whichever source it came from. It is
repeated after six hours if nothing changed, sooner if the error moved by
more than the agreement tolerance, and again if the SDR came back on
frequency and then went off. One more case: a first warning that could not
name a cause (calls too short or too weak for a symbol timing reading) is
followed by a second when the symbol timing settles it, because the first
one's remedy is the wrong one when the cause turns out to be the
frequencies. Once a cause has been named, a later reading that disagrees
does not warn again; the records and the control channel line still show
it. It is fed by the voice chains that measure a
carrier (P25 Phase 1 and Phase 2, DMR, TETRA, NXDN, dPMR) and by P25
control channels. An SDR that only ever carries YSF, D-STAR or analog voice
gets none.

## Voice taps that follow the clock error

An SDR whose clock is off still locks its control channel: the wideband
P25 Phase 1 control tap decodes the same with its carrier anywhere from
8 kHz below to 8 kHz above the configured frequency (measured on a real
capture), and it reads the offset to within a few Hz while it does. Voice
is less forgiving. A voice chain starts at the grant and has to find the
carrier afresh at every key-up, and the P25 Phase 2 chain finds one only to
about 3.4 kHz, which is 4.4 ppm at 770 MHz. Past that, calls record nothing
while the control channel on the same SDR looks healthy.

So on a `role: wideband` SDR the voice taps use what the control channel
has measured. Once a control channel on the SDR shows its carrier and its
symbol rate off by the same ppm (the
[second witness](#the-second-witness-symbol-timing) above, over at least
10 s of lock), every call bound to one of that SDR's `voice_taps` or
`signalling_taps` from then on has its tap moved by the channel's own
frequency times that error. The voice chain is handed a centred carrier, as
it would be from a calibrated SDR. Nothing is written to the hardware.

```
level=INFO msg="sdr: this SDR's clock is off, and its voice taps now follow the error its control channel measures: ..."
  sdr=0123456789ABCDEF control_mhz=770.10625 carrier_offset_hz=3391 carrier_offset_ppm=4.4
  symbol_timing_ppm=4.3 symbol_timing_err_ppm=0.3 clock_ppm=4.4
```

What to know about it:

- **It needs both witnesses to start.** A control channel typed off its
  frequency reads the same carrier offset, and moving every voice tap by a
  typing error would mistune channels that were right. Only a carrier and a
  symbol rate that agree start a correction, so it needs a control channel
  whose symbol timing is measured (P25 Phase 1 C4FM, P25 Phase 2) and an
  error of about 3 ppm or more. Below that the two readings cannot be told
  apart, and every voice chain pulls that much in by itself.
- **Once started it follows the control channel**, down to zero if the SDR
  drifts back as it warms up. The estimate is the median of the control
  channel's last three readings (one every 5 s), so one odd reading moves
  nothing. A change of 0.5 ppm or more is logged (`clock error has moved`).
  While the control channel is not decoding the estimate is held.
- **It stops** when two readings in a row have the symbol rate disagree
  with the carrier (`voice taps on this SDR are back on their nominal
  frequencies`).
- **A call takes the estimate when it is bound.** A call already running
  keeps the offset it started with.
- **The records still show the SDR's whole error.** `carrier_offset_hz` is
  the offset from the grant frequency as the SDR receives it, so the record
  and the [clock warning](#the-sdr-clock-warning) read the same with the
  correction on or off; `carrier_tap_hz` and `tap.ddc.clock_correction_hz`
  say how much of it the tap removed. The warning still appears, with a
  sentence saying the taps follow: the SDR itself should still be corrected,
  because nothing else it feeds is.
- **`sdr.clock_correction: false`** leaves every tap on its nominal
  frequency. The key is applied on a config reload, so it can be switched
  while a symptom is live.

Not covered: a `role: voice` SDR (it has its own reference, and no control
channel of its own to measure it by), an SDR whose control channel is not
P25, and the first seconds after a control channel locks (the symbol timing
needs 10 s before it is trusted).

`sdr.autotune` is a different mechanism: it averages the carrier residual
of the single-tuner control decoder and of P25 Phase 1 voice calls and
pre-rotates the next call by it, takes nothing larger than 1.5 kHz, and is
off by default. With both on, autotune works on what the clock correction
leaves.

## Reading a record

Some patterns:

- **`tap.chunks` 0, or `first_chunk_ms` long after the start.** The chain
  was never fed, or was fed late. Look at the source (`tap.serial`,
  `tap.ddc`), not the decoder.
- **`tap.max_gap_ms` large, or `dropped_chunks` above 0.** The IQ stalled
  or lost chunks. Look for driver overrun or `decode can't keep up` WARNs
  around the same time.
- **IQ arrived, `rms_dbfs` far below the control channel's level.** The
  tap is on the wrong frequency (compare `grant.freq_hz` with
  `tap.ddc.target_hz`), or the signal really is weak there.
- **P25 Phase 2, `voice_bursts_by_lch` `0/115` with `grant_timeslot` 1.**
  Every voice burst was on the other logical channel: the grant named one
  slot and the voice was on the other.
- **P25 Phase 2, `air_bursts` 0 with IQ present.** The TDMA framer never
  locked. Check `grant.freq_hz` and the signal level, and then the voice
  SDR's sample rate (next item).
- **P25 Phase 2 or TETRA on a build up to v1.4.9, with a channel rate
  that is not a whole number of samples per symbol.** Both receivers were
  built for a whole number, and only some sources hand them one. The voice
  chain of a dedicated voice SDR divides the SDR's rate by a whole number:
  a Phase 2 call got exactly 48 kHz only at rates 48 kHz divides (2.4, 6
  MS/s) and recorded little or nothing at 2.048, 2.5, 3 and 10 MS/s, and a
  TETRA call got 144 kHz only at rates 144 kHz divides (1.152, 1.44,
  2.88 MS/s; 2.4 and 3 MS/s both give 150 kHz) and never from a wideband
  voice tap (48 kHz), and otherwise recorded nothing. Both are fixed after
  v1.4.9: the
  receiver resamples such a stream itself. In a record or a log the fixed
  build shows the two rates side by side: `channel_rate_hz` /
  `demod_rate_hz` in the Phase 2 census, `rate_hz` / `demod_rate_hz` in
  the `composer: tetra voice follow started` line. Phase 1 was never
  affected, and neither were control channels and same-carrier TETRA
  calls at the usual SDR rates: their own down-converter resamples to the
  exact rate.
- **`descramble_seed_known` false.** The chain had no descramble seed, so
  it could not decode the voice or the scrambled MAC.
- **`ended_by` `no_voice_window` with voice-like decode counters.** Voice
  arrived, but none of it was accepted in time. Compare
  `first_voice_ms` (if any) with `no_voice_window_ms`.
- **`sdr.carrier_offset_ppm` of several ppm, on every call through one
  SDR.** That SDR's clock is off, and from 1 kHz up the
  [clock warning](#the-sdr-clock-warning) says so by itself. One
  transmitter can be off frequency itself, so look for the same ppm across
  calls, in `sdr.symbol_timing_ppm`, and on the
  [control channel carrier line](#the-control-channel-carrier-line) before
  correcting anything the warning has not named. The correction is
  roughly `ppm_configured` minus `carrier_offset_ppm`, set as `sdr.ppm`.
  `sdr.ppm` is applied by the RTL-SDR, rtl_tcp and SoapyRemote drivers
  only: Airspy, Airspy HF+, HackRF, ka9q-radio and the sidecar driver ignore
  it, and on a PlutoSDR (iio) it logs a warning and does nothing. An Airspy
  keeps its correction in its own flash, written with `airspy_calibrate`
  from the Airspy host tools. In issue #1438 a Mini whose calibration had
  never been written was +4.4 ppm off, and after `airspy_calibrate -w -4300`
  and a power cycle it decoded the Phase 2 calls it had been missing.
- **`sdr.carrier_offset_ppm` of several ppm with `sdr.symbol_timing_ppm`
  near 0.** The SDR's clock is not the cause. Check `grant.freq_hz` against
  the frequency the call was really on, and the band plan it was resolved
  from (`grant.channel_id`, `grant.channel_num`).
- **`sdr.carrier_coarse_hz` 0 with `sdr.carrier_afc_hz` in the hundreds of
  hertz.** The receiver's acquisition found no carrier and its loop pulled
  the call in alone. The next call on that SDR may not be as lucky.
- **P25 Phase 2, `carrier_seed` `none`.** No window in the call held a
  carrier. Either the transmitter never keyed up on this
  frequency, or the signal was too weak to measure, and the receiver could
  only pull in ±750 Hz.

## Replaying a voice-channel capture

A narrow IQ recording of a P25 Phase 2 voice channel can be run through the
voice chain's receiver offline, which answers "would this call have decoded"
without waiting for live traffic. It needs a source checkout and Go:

```sh
GT_P25P2_IQ=before-voice.cs16 GT_P25P2_RATE=25000 GT_P25P2_FREQ_HZ=771956250 \
GT_P25P2_WACN=BEE00 GT_P25P2_SYSID=164 GT_P25P2_NAC=164 \
  go test ./internal/radio/p25/phase2/receiver -run TestP25Phase2SliceReplay -v
```

`GT_P25P2_IQ` takes one file or a comma list of headerless IQ files, 16-bit
interleaved I/Q (cs16) or 32-bit float. The format is read from the file's
contents, not its name, because `gophertrunk capture -format cs16` with the
default output name writes cs16 to a `.cfile`; the first line printed for
each file says which format was read and why, and `GT_P25P2_FORMAT=cs16` or
`f32` overrides it. `GT_P25P2_RATE` is the
file's sample rate (default 25000), and the file should be centred on the
channel. The three identity values are hexadecimal, as the `p25 site
configuration` log line prints them; without them the scrambled MAC bursts cannot be
checked, and the rest still runs.

`GT_P25P2_CHAIN_RATE` is the sample rate the receiver is handed (default
48000, what a wideband voice tap gives). A dedicated voice SDR's chain divides
the SDR rate by a whole number, so its receiver gets 48387.1 Hz at 3 MS/s,
48761.9 Hz at 2.048 MS/s, 48076.9 Hz at 2.5, 5 or 10 MS/s and 50000 Hz at
1 MS/s. Set it to one of those to replay the file as that SDR's voice chain
hears it; the counts should match the 48000 run's.

For each file it prints the level and the share of samples at the ADC rail,
the carrier the receiver measured (in Hz, and in ppm when
`GT_P25P2_FREQ_HZ` is given) and when in the file it found it, the symbol
timing in ppm with its error estimate (`no reading` when the file holds no
3 s stretch of unbroken framed signal after 1.5 s of settling), the S-ISCH
sync words, the bursts framed (voice and signalling), and the MAC PDUs that
passed their CRC. A `VERDICT` line then says which case it is: voice bursts
were framed; the carrier was found but it held no voice (an idle channel);
no carrier was found in the first 3 s; or a carrier was measured and no
sync word followed. The recording should start before the key-up, as a
voice chain does, and not more than 3 s before it.

The carrier's ppm and the symbol timing's ppm are the two readings of
[the `sdr` part](#sdr-the-sdr-and-how-far-off-frequency-the-carrier-was), taken offline: when
they agree the SDR's clock is off by that much, and when the carrier is off
and the symbol timing is near zero the frequency is wrong.

## Not built

- Records are kept in memory only (the last 256), not in the call-history
  database.
- The DDC geometry is reported for wideband voice taps
  (`wbvoice` virtual tuners). Other sources report rate and counts only.
- A call whose IQ stream failed to open gets no record. The existing
  `StreamIQ failed` WARN covers it.
- The control channel's grant handling (grants dropped as data, encrypted,
  or for a talkgroup that is not scanned) is not part of the record, which
  starts when a call is bound to a voice source.
- The YSF, D-STAR and TETRA DMO voice chains report no carrier offset
  (their receivers do not expose one), and the DMR, NXDN and other
  control channels get no carrier line.
- Symbol timing is measured on P25 Phase 1 C4FM and P25 Phase 2 only. A
  control channel of any other protocol cannot settle a clock error alone,
  so an SDR that hosts only a TETRA or DMR control channel is not judged,
  and its voice taps are not moved for a clock error.
- The clock correction of wideband voice taps has been run on synthetic
  signals only. No SDR with a known clock error has been through it.
- A P25 Phase 1 voice call seldom settles a small clock error by its symbol
  timing: over a few seconds of a weak or middling signal the reading's
  error estimate is wider than the 1.5 ppm the warning needs. Phase 2
  calls, and the control channel's 30 s windows, do.
- Lost IQ that nothing counted and no framer noticed is caught only by the
  error estimate, which then keeps the reading out of the warning. A P25
  Phase 1 control channel has no framer check of its own: it relies on the
  drop counters, on a pause in decoded TSBKs, and on the estimate.
- A TETRA call's offset is published only while its speech frames decode,
  because the TETRA carrier estimate can sit 4.5 kHz (a quarter of the
  symbol rate) off when nothing confirms it. That gate is unit-tested; no
  TETRA voice recording has been run through it end to end.
- In testing a P25 Phase 2 voice chain decoded with the carrier 3.4 kHz off
  and not at 4 kHz. An SDR that far off decodes no voice and its voice
  chains measure nothing; the control channel's reading is what catches it,
  where the control channel still locks. The symbol timing is not what
  gives out first: with the carrier on frequency the chain held a symbol
  clock 35 ppm off, and an SDR's one clock moves both, so the carrier is
  3.4 kHz off at 4.4 ppm on 770 MHz, 7.5 ppm on 450 MHz and 22 ppm on
  155 MHz, each well inside what the timing follows there. All of it on
  synthetic calls.
- A frequency error per slot or per burst is not reported. Both slots of a
  TDMA carrier come from one transmitter, so the carrier reading is the
  same for either.
- None of the readings added for the control channel and the symbol timing
  has been seen on a real SDR yet. They are pinned on synthetic signals
  resampled to a known clock error, and on one real P25 Phase 2 capture
  that is too short (1.1 s) to give a reading. The figures for a wandering
  loop are from white noise added to synthetic signals; real fading and
  simulcast distortion may be worse, which the error estimate is there to
  show.
