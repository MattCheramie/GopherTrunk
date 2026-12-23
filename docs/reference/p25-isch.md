---
slug: p25-isch
title: P25 ISCH
entry_type: term
category: trunked-radio
description: The Inter-Slot Signalling Channel (ISCH) is the 40-bit field that opens every 30 ms P25 Phase 2 timeslot — the outbound sync word (S-ISCH) before half of them and a (40,9,16) codeword naming the timeslot (I-ISCH) before the rest — so a receiver can place each burst on the superframe grid.
keywords: P25 ISCH, inter-slot signalling channel, S-ISCH, I-ISCH, (40,9,16) code, Phase 2 timeslot, superframe counter, TDMA slot coordination, TIA-102.BBAC
aka: [ISCH, "inter-slot signalling channel", "inter-slot signaling channel"]
autolink: true
infobox:
  - { label: Size, value: 40 bits = 20 dibits }
  - { label: S-ISCH, value: sync word 0x575D57F7FF }
  - { label: I-ISCH, value: (40,9,16) codeword, 9 info bits }
  - { label: Spec, value: TIA-102.BBAC }
see_also: [tdma, p25-phase-2, p25-phase-2-sync-word, p25-phase-2-superframe, p25-mac-pdu, p25-phase-2-hdqpsk]
related_reading:
  - { title: "SDR Internals, Part 9: Framing & forward error correction", url: /blog/deep-dives/sdr-internals-09-framing-fec/ }
cite_urls:
  - https://en.wikipedia.org/wiki/Project_25
---

The **P25 ISCH** (**Inter-Slot Signalling Channel**) is the 40-bit field (20 dibits) that opens every
30 ms timeslot of a [Phase 2](/reference/p25-phase-2/) channel.[^wiki] It comes in two kinds. Before
timeslots 2, 3, 6, 7, 10 and 11 of the 12-timeslot [superframe](/reference/p25-phase-2-superframe/) it is
the **S-ISCH**: the 40-bit outbound [sync word](/reference/p25-phase-2-sync-word/) `0x575D57F7FF`. Before
timeslots 0, 1, 4, 5, 8 and 9 it is the **I-ISCH**: a codeword of a (40,9,16) code whose nine information
bits name where the timeslot sits. Together they let a receiver lock the timeslot grid and name each
burst's timeslot, and so its [TDMA](/reference/tdma/) logical channel, before reading the burst body.

## Field layout

The I-ISCH's nine information bits are the logical channel of the timeslot it opens (0 or 1), its
**location** (0..2, the timeslot index being location × 4 + channel), one flag bit, and a 2-bit
superframe sequence **count**. The code's minimum distance of 16 lets a decoder correct up to seven bit
errors; a codeword farther than that from every valid one, or one naming location 3, is rejected. What the
burst carries is not in the ISCH at all: it is the burst's own 8-bit **DUID**, spread over body dibits 0,
37, 122 and 159 (voice, SACCH, FACCH, LCCH, scrambled or clear).

These constants come from OP25 (`p25p2_isch.cc`, `p25p2_duid.cc`) and SDRTrunk (`ISCHDecoder`,
`DataUnitID`), which agree on every one: SDRTrunk's generator plus its fixed offset reproduces OP25's
128-entry I-ISCH table exactly, and GopherTrunk's tests pin the codewords to those literal values.

## Keeping the slots coordinated

Phase 2 interleaves two logical channels on one carrier: timeslots 0, 2, 4, 6, 8 and 11 carry channel 0,
and 1, 3, 5, 7, 9 and 10 channel 1 (the last pair is swapped). A framer that has found an S-ISCH knows
where every 180-dibit timeslot starts; the next I-ISCH tells it which timeslot it is in, and from then on
each burst can be routed to its channel even when its own body fails to decode. After a carrier step
turns the decoded stream by a quarter turn, the framer still reads the ISCH under the turned rotation, so
the grid survives.

## Relevance to SDR

`internal/radio/p25/phase2/airframe.go` implements the ISCH: `AirFramer` hunts the S-ISCH and decodes the
I-ISCH (`DecodeIISCH`, with `EncodeIISCH` for fixtures) to cut the dibit stream into named timeslot
bursts for the voice chain and the MAC decode. GopherTrunk once modelled the ISCH as a Golay(24,12)
codeword carrying a 4-bit slot type and a counter; no reference shares that layout, a real capture failed
it on about half of all sub-frames, and it has been removed. The spec is TIA-102.BBAC.

## Sources

[^wiki]: [Project 25](https://en.wikipedia.org/wiki/Project_25) — Wikipedia, on P25 Phase 2 and its TDMA timeslot structure.
