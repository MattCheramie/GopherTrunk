---
slug: p25-phase-2-superframe
title: P25 Phase 2 superframe
entry_type: term
category: trunked-radio
description: The P25 Phase 2 superframe is the 360 ms frame that organises the two-slot TDMA traffic channel — 12 timeslots of 30 ms (2160 dibits / 4320 bits) shared between the two logical channels, each a 20-dibit ISCH followed by a 160-dibit voice or MAC burst.
keywords: P25 Phase 2 superframe, 360 ms superframe, 12 sub-frames, 4320 bits, DUID, two-slot TDMA, ultraframe, TIA-102.BBAB 7
aka: ["Phase 2 superframe", "P25P2 superframe"]
autolink: true
infobox:
  - { label: Duration, value: 360 ms }
  - { label: Structure, value: 12 sub-frames × 30 ms }
  - { label: Size, value: 2160 dibits (4320 bits) }
  - { label: Spec, value: TIA-102.BBAB §7 }
see_also: [tdma, p25-phase-2, p25-isch, p25-phase-2-sync-word, pn44-scrambler, p25-mac-pdu, p25-sacch-facch, p25-phase-2-hdqpsk]
related_reading:
  - { title: "SDR Internals, Part 9: Framing & forward error correction", url: /blog/deep-dives/sdr-internals-09-framing-fec/ }
cite_urls:
  - https://en.wikipedia.org/wiki/Project_25
  - https://en.wikipedia.org/wiki/Time-division_multiple_access
---

The **P25 Phase 2 superframe** is the 360 ms frame that organises the two-slot
[TDMA](/reference/tdma/) traffic channel.[^wiki] Running the
[H-DQPSK](/reference/p25-phase-2-hdqpsk/) waveform at 6000 symbols/second, the superframe carries **12
sub-frames of 30 ms each**, shared between the two logical channels. Each sub-frame (timeslot) is a
20-dibit [ISCH](/reference/p25-isch/) followed by a 160-dibit burst whose own DUID says whether it
carries voice or MAC signalling.[^tdma] Its span — 2160 dibits, or **4320 bits** — is exactly the period of the
[PN44 scrambler](/reference/pn44-scrambler/), which restarts at the top of every superframe, so the
superframe is the natural unit both the framing and the descrambler are keyed to.

<figure class="figure" markdown="0">
<svg viewBox="0 0 470 150" role="img" aria-label="A 360 millisecond superframe divided into 12 sub-frames of 30 milliseconds, alternating between timeslot 1 and timeslot 2; each sub-frame is 180 dibits, a 20-dibit ISCH and a 160-dibit voice or MAC burst, and the PN44 scrambler restarts at the start of the superframe." xmlns="http://www.w3.org/2000/svg">
  <g font-size="7" fill="currentColor" text-anchor="middle">
    <rect x="20" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.24" stroke="currentColor" stroke-width="1"/><text x="38" y="49">TS1</text>
    <rect x="56" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.10" stroke="currentColor" stroke-width="1"/><text x="74" y="49">TS2</text>
    <rect x="92" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.24" stroke="currentColor" stroke-width="1"/><text x="110" y="49">TS1</text>
    <rect x="128" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.10" stroke="currentColor" stroke-width="1"/><text x="146" y="49">TS2</text>
    <rect x="164" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.24" stroke="currentColor" stroke-width="1"/><text x="182" y="49">TS1</text>
    <rect x="200" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.10" stroke="currentColor" stroke-width="1"/><text x="218" y="49">TS2</text>
    <rect x="236" y="34" width="18" height="24" fill="none" stroke="currentColor" stroke-width="1" stroke-dasharray="2 2"/><text x="245" y="49">…</text>
    <rect x="254" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.10" stroke="currentColor" stroke-width="1"/><text x="272" y="49">TS2</text>
    <rect x="290" y="34" width="36" height="24" fill="currentColor" fill-opacity="0.24" stroke="currentColor" stroke-width="1"/><text x="308" y="49">TS1</text>
  </g>
  <text x="20" y="78" font-size="8" fill="currentColor">12 sub-frames × 30 ms = 360 ms · 180 dibits each · 2160 dibits = 4320 bits</text>
  <path d="M20 92 L20 100 L326 100 L326 92" fill="none" stroke="currentColor" stroke-width="1"/>
  <text x="173" y="114" text-anchor="middle" font-size="8" fill="currentColor">PN44 scrambler restarts here, once per superframe</text>
  <text x="20" y="138" font-size="7.5" fill="currentColor" font-style="italic">the 12-superframe "ultraframe" (≈4.32 s) is spec-defined but not modeled in GopherTrunk</text>
</svg>
<figcaption>The 360 ms superframe holds 12 sub-frames (4320 bits total) that alternate between the two logical channels, except that the last pair is swapped; the PN44 sequence resets at its start, and each burst's DUID steers it to voice or MAC decode.</figcaption>
</figure>

## Timing and structure

The superframe's dimensions all follow from the 6000 sym/s symbol rate:

| Quantity | Value |
| --- | --- |
| Superframe duration | 360 ms |
| Sub-frame duration | 30 ms |
| Sub-frames per superframe | 12 |
| Timeslots | 2 (alternating) |
| Symbol rate | 6000 sym/s |
| Dibits per sub-frame | 180 |
| Dibits per superframe | 2160 |
| Bits per superframe | 4320 |

Timeslots 0, 2, 4, 6, 8 and 11 carry logical channel 0 and 1, 3, 5, 7, 9 and 10 channel 1: the channels
alternate except that the last pair is swapped (OP25 `which_slot[]`, SDRTrunk's final-fragment swap). A
burst's 8-bit DUID, spread over body dibits 0, 37, 122 and 159, names what it carries: VOICE-4 (four
72-bit AMBE+2 frames), VOICE-2 (two frames plus encryption-sync parity), or a signalling burst (SACCH,
FACCH, or the control channel's LCCH, scrambled or clear) holding one [MAC PDU](/reference/p25-mac-pdu/).
Voice and signalling therefore interleave *within* a channel's stream across the superframe rather than
living on separate channels — an active call's voice bursts are punctuated by the signalling bursts that
carry its grant updates, hang-time, and end-of-transmission.

GopherTrunk's `AirFramer` anchors the timeslot grid on the S-ISCH (the
[sync word](/reference/p25-phase-2-sync-word/) before timeslots 2, 3, 6, 7, 10 and 11) and names each
timeslot from the I-ISCH before the others. After one missed ISCH it looks for an S-ISCH off the grid (an
IQ hole moves the grid by a fraction of a timeslot), and it drops the lock after two superframes with no
recognised ISCH. GopherTrunk once modelled the superframe as a single sync word in sub-frame 0 with a
Golay-coded slot type in each sub-frame; that model never matched real air and has been removed.

## The ultraframe (not modeled)

Above the superframe, TIA-102.BBAB defines an **ultraframe** of 12 superframes — roughly 4.32 seconds —
used chiefly to schedule slower housekeeping such as encryption-sync repetition across the traffic
channel. **GopherTrunk does not model the ultraframe.** Nothing in the Phase 2 decode path depends on
ultraframe alignment: the encryption sync a follower needs arrives in the `MAC_PTT` message that opens a
transmission (see the [MAC PDU](/reference/p25-mac-pdu/)), and the PN44 descrambler is keyed to the
360 ms superframe, not the ultraframe. The absence is a deliberate scope choice, noted here so a reader
does not mistake it for an oversight.

## Relevance to SDR

`internal/radio/p25/phase2/airframe.go` holds the air-format constants and `AirFramer`, which cuts the
raw dibit stream into named timeslot bursts so the voice chain can follow its own logical channel and the
MAC decode can read the signalling of both. The 4320-bit period tying the superframe to the PN44 sequence is
what keeps framing and descrambling in lock-step. The spec is TIA-102.BBAB §7.

## Sources

[^wiki]: [Project 25](https://en.wikipedia.org/wiki/Project_25) — Wikipedia, on P25 Phase 2 and its TDMA traffic channel.
[^tdma]: [Time-division multiple access](https://en.wikipedia.org/wiki/Time-division_multiple_access) — Wikipedia, on dividing a carrier into recurring timeslots.
