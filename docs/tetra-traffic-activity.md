---
layout: page
title: TETRA traffic activity
description: How GopherTrunk reports that a TETRA timeslot is carrying a call when the grant for it could not be read, as on a cell that encrypts its signalling. Events, REST endpoint, alert rules and limits.
nav_group: Reference
---

# TETRA traffic activity

On a TETRA cell that uses air-interface encryption, the message that sets up
a call is encrypted, channel allocation included. GopherTrunk skips it (it
counts as `encrypted_tmsdus` in the decode-status line), no grant is
published, and the cell looks idle while it is busy.

One part of every downlink slot is never encrypted: the access-assignment
channel (AACH). In it the base station says what the slot is carrying, and
for a traffic slot it gives the **usage marker** of the channel allocation
the slot belongs to. The marker stays the same for as long as that
allocation lasts. So a run of slots on one timeslot with one marker is one
call, whether or not its grant could be read.

GopherTrunk follows those runs on every TETRA control channel it decodes
and reports each one that **no decoded grant accounts for**. This is not
decryption. A report says that a call is in progress, on which timeslot,
when it started and how long it lasted. It cannot say who is talking or on
which talkgroup, and nothing is followed or recorded.

It is on by default and has no setting. It reads AACHs the control-channel
decoder already decodes, so it costs no extra CPU.

## What you get

- Two events on the event stream, `traffic.start` and `traffic.end`.
- `GET /api/v1/traffic`: the runs in progress and the recent ones.
- Rows in the web console's **CC Activity** panel ("Traffic, no grant",
  "Traffic ended").
- Two INFO lines in the log per run.
- [Alert rules](alerts.md) can watch both events.

A call GopherTrunk decoded a grant for is an ordinary call. It appears under
`/api/v1/calls/active` and in the call history as before, and produces no
traffic event.

## Events

`traffic.start` is published once a marker has been seen in three slots and
has stood for 1.1 seconds. `traffic.end` is published when the run is over.
Nothing is published in between.

| Field | Meaning |
|---|---|
| `system` | The trunking system's name |
| `protocol` | `tetra` |
| `frequency_hz` | The carrier being decoded |
| `timeslot` | 1 to 4 |
| `usage_marker` | The marker the slots carried (4 to 63) |
| `state` | `start` or `end` |
| `started_at` | When the marker was first seen (about a second before the start event) |
| `duration_ms` | Signal time from the first to the last slot seen with the marker |
| `slots` | How many slots were seen with the marker |
| `encrypted` | The cell sent encrypted signalling around this run (see below) |
| `end_reason` | On `traffic.end` only (see below) |
| `at` | When the event was produced |

`end_reason` is one of:

| Value | Meaning |
|---|---|
| `released` | The timeslot's AACH stopped naming the marker: the slot went back to control, to unallocated, or to another call |
| `timeout` | The marker was not seen for 2 seconds and nothing else was read on the timeslot (a fade) |
| `grant_decoded` | A grant for the run was decoded after the start event (its first copy had been missed). The run is an ordinary call from there on |
| `cc_lost` | The control channel lock was lost |

### What `encrypted` means

`encrypted: true` says the cell sent at least two air-interface-encrypted
signalling messages in the 30 seconds before the run began, or during it.
That is the usual reason the grant could not be read. It is a statement
about the cell, not about the call: GopherTrunk cannot tell whether the
voice in the slot is encrypted.

`encrypted: false` means no encrypted signalling was seen. The run is then
a call whose grant was simply not decoded: one already in progress when
GopherTrunk locked, or one whose set-up message was lost to a fade.

## REST endpoint

`GET /api/v1/traffic` answers:

```json
{
  "active": [
    {
      "system": "Net",
      "protocol": "tetra",
      "frequency_hz": 467912500,
      "timeslot": 3,
      "usage_marker": 10,
      "state": "start",
      "started_at": "2026-12-30T10:00:00Z",
      "duration_ms": 8400,
      "slots": 19,
      "encrypted": true,
      "at": "2026-12-30T10:00:01.1Z"
    }
  ],
  "recent": []
}
```

`active` holds the runs in progress, one per busy timeslot, oldest first.
Their `duration_ms` is brought up to the time of the request; `slots` is
the count at the start event. `recent` holds the runs that ended, newest
first (the last 1024 are kept, in memory only).

| Query | Effect |
|---|---|
| `system=<name>` | Only that system's runs |
| `limit=<n>` | At most n ended runs (default 100, maximum 1024) |

The number of busy timeslots on a system is the length of `active` for it.

## Alert rules

```yaml
alerts:
  rules:
    - name: encrypted cell busy
      on: [traffic.start]
      systems: [Net]
      encrypted: only
      channels: [phone]
    - name: long calls on the encrypted cell
      on: [traffic.end]
      min_duration_ms: 60000
      channels: [phone]
```

`encrypted: only` keeps a rule to runs on a cell that encrypts its
signalling. `min_duration_ms` applies to `traffic.end`. The built-in message
reads like `Net · traffic on timeslot 3 with no decoded grant (encrypted
cell) · 467.9125 MHz · ended after 12.3 s`.

## Limits

- **Only the carrier being decoded.** A call the cell places on another
  carrier is not seen. On a multi-carrier cell, decode each carrier as its
  own wideband channel (`role: wideband`, see [Hardware](hardware.md)) to
  cover them.
- **No identities.** There is no talkgroup and no radio ID in a report.
- **About a second late.** The start event waits 1.1 seconds, so that one
  misread slot is not announced as a call and a grant repeated a moment
  later can still explain the run. `started_at` gives the real start.
- **Frame 18 is not counted.** In the last frame of each multiframe the
  AACH carries access information where the other frames carry the usage
  marker, so those slots are left out. `duration_ms` is not affected;
  `slots` counts 17 of every 18 frames.
- **It needs the sync bursts.** The timeslot and frame numbers come from the
  cell's sync bursts. Nothing is reported until two of them agree, and
  nothing while none has decoded for about three seconds.
- **A weak cell reports less.** Only an AACH that decodes with at most two
  bit errors is used. A run on a marginal carrier can start late or end as
  a `timeout` and start again.

## Log lines

```
level=INFO msg="tetra: traffic with no decoded grant (the access-assignment channel names a traffic usage marker on this timeslot; nothing is followed or recorded)" system=Net freq_hz=467912500 timeslot=3 usage_marker=10 encrypted_cell=true
level=INFO msg="tetra: traffic with no decoded grant ended" system=Net freq_hz=467912500 timeslot=3 usage_marker=10 duration_ms=12300 slots=205 encrypted_cell=true reason=released
```

With `log.level: debug` the periodic `tetra: decode status` line carries
`traffic_runs`, the number of runs announced since the previous line, beside
`encrypted_tmsdus`.

## How it was checked

The slot numbering and the run detection are pinned on a recording of a
real TETRA cell whose timeslot 3 carries a traffic channel (usage marker 10)
with no grant in the recording: it is reported as one run on timeslot 3. A
second real recording, of a carrier with control channels only, reports
nothing. The rules for grants, fades, resyncs and frame 18 are tested on a
simulated cell.

It has not been run against a live cell that encrypts its signalling.
