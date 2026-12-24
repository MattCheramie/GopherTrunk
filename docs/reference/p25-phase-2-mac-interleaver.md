---
slug: p25-phase-2-mac-interleaver
title: P25 Phase 2 MAC interleaver
entry_type: algorithm
category: error-correction
description: The P25 Phase 2 MAC interleaver was a 2-row block interleaver in GopherTrunk's old working model of the Phase 2 MAC burst; the real air format has no such stage (its MAC hexbits sit in fixed spans of the burst body under an RS(63,35) code), and the model has been removed.
keywords: P25 Phase 2 MAC interleaver, block interleaver, 2-row interleaver, MAC burst layout, RS(63,35), hexbits, TIA-102.BBAC
aka: ["MAC burst interleaver", "Phase 2 block interleaver"]
autolink: true
infobox:
  - { label: Status, value: removed (not part of the air format) }
  - { label: Real layout, value: fixed body spans of RS(63,35) hexbits }
  - { label: Spec, value: TIA-102.BBAC }
see_also: [interleaving, p25-mac-pdu, p25-sacch-facch, p25-phase-2, pn44-scrambler, p25-reed-solomon]
related_reading:
  - { title: "SDR Internals, Part 9: Framing & forward error correction", url: /blog/deep-dives/sdr-internals-09-framing-fec/ }
cite_urls:
  - https://en.wikipedia.org/wiki/Burst_error-correcting_code
---

The **P25 Phase 2 MAC interleaver** was a stage of GopherTrunk's old working model of the
[Phase 2](/reference/p25-phase-2/) MAC burst: a 2-row block [interleaver](/reference/interleaving/)
(write row-major, read column-major) between the descrambler and a trellis decoder. No reference decoder
has such a stage, and it has been removed along with the rest of that model.[^burst]

## What the air format does instead

On real air a signalling burst (SACCH, FACCH or LCCH) carries the hexbits (6-bit symbols) of a shortened,
punctured [Reed-Solomon](/reference/p25-reed-solomon/) RS(63,35) codeword, laid in fixed spans of the
160-dibit burst body around the four DUID dibits: body dibits 1-36, 38-68, 90-121 and 123-158 for a FACCH,
1-36, 38-121 and 123-158 for a SACCH or LCCH. Scrambled bursts are XOR'd with their timeslot's part of the
[PN44 sequence](/reference/pn44-scrambler/) first. The burst-error protection an interleaver would add
comes from the code itself: each RS symbol is six bits, so a run of channel errors spoils a few symbols
rather than many, and the decoder corrects errors and erasures up to the code's limit before the CRC
checks the result. See [SACCH & FACCH](/reference/p25-sacch-facch/) for the per-channel sizes.

## Why the model existed

GopherTrunk first decoded Phase 2 MAC on a model built without the standard: one sync word per
superframe, a Golay-coded slot type, a trellis code, an RS(24,16,9) outer code and this interleaver. Its
encoder and decoder shared every invented constant, so synthetic round trips passed while real captures
did not decode. The decode now follows OP25 and SDRTrunk (`internal/radio/p25/phase2/macframe.go`), which
agree on every constant, and the old code is gone.

## Sources

[^burst]: [Burst error-correcting code](https://en.wikipedia.org/wiki/Burst_error-correcting_code) — Wikipedia, on why contiguous channel errors are the hard case and how codes and interleaving deal with them.
