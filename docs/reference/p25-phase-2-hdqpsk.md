---
slug: p25-phase-2-hdqpsk
title: P25 Phase 2 H-DQPSK
entry_type: term
category: modulation
description: H-DQPSK is the two-slot TDMA waveform of P25 Phase 2 — a π/4 differential QPSK running at 6000 symbols/second (12000 bit/s) per carrier, replacing the C4FM/FDMA physical layer of Phase 1.
keywords: P25 Phase 2 H-DQPSK, harmonized DQPSK, HCPM, 6000 sym/s, 12000 bps, two-slot TDMA, pi/4 DQPSK, TIA-102.BBAB, P25 Phase 2 modulation
aka: [H-DQPSK, "Harmonized DQPSK", "P25 Phase 2 waveform", HCPM]
autolink: true
infobox:
  - { label: Symbol rate, value: 6000 sym/s (12000 bit/s) }
  - { label: Constellation, value: "π/4 DQPSK (steps ±π/4, ±3π/4)" }
  - { label: Transmit filter, value: "raised cosine α = 1, 6 dB down at 3.6 kHz" }
  - { label: Access, value: 2-slot TDMA }
  - { label: Spec, value: "TIA-102.BBAB (physical layer), TIA-102.BBAC (MAC)" }
see_also: [p25-phase-2, pi-4-dqpsk, tdma, fdma, p25-phase-1, differential-decoding, p25-phase-2-sync-word, p25-isch]
related_reading:
  - { title: "SDR Internals, Part 9: Framing & forward error correction", url: /blog/deep-dives/sdr-internals-09-framing-fec/ }
cite_urls:
  - https://en.wikipedia.org/wiki/Project_25
  - https://en.wikipedia.org/wiki/Phase-shift_keying
---

**H-DQPSK** (**Harmonized Differential QPSK**) is the physical-layer waveform of
[P25 Phase 2](/reference/p25-phase-2/).[^wiki] Where [Phase 1](/reference/p25-phase-1/) puts one
9600 bit/s C4FM channel on a 12.5 kHz carrier ([FDMA](/reference/fdma/)), Phase 2 packs *two*
independent voice paths onto the same 12.5 kHz carrier by running a faster **6000 symbol/second**
(**12000 bit/s**) [π/4 DQPSK](/reference/pi-4-dqpsk/) waveform and time-dividing it into two
slots — [TDMA](/reference/tdma/).[^psk] Each symbol carries a dibit (2 bits), and the information
rides in the *phase change* from one symbol to the next, so the receiver is a
[differential decoder](/reference/differential-decoding/) rather than a coherent one.

<figure class="figure" markdown="0">
<svg viewBox="0 0 460 180" role="img" aria-label="A single 12.5 kHz carrier is time-divided into two TDMA slots that alternate every 30 milliseconds; each H-DQPSK symbol is a phase step of plus or minus pi over four or plus or minus three pi over four, decoded by differential phase between successive symbols." xmlns="http://www.w3.org/2000/svg">
  <rect x="20" y="24" width="180" height="26" rx="3" fill="currentColor" fill-opacity="0.22" stroke="currentColor" stroke-width="1.1"/>
  <text x="110" y="41" text-anchor="middle" font-size="9" fill="currentColor">slot 1 · 30 ms</text>
  <rect x="200" y="24" width="180" height="26" rx="3" fill="currentColor" fill-opacity="0.10" stroke="currentColor" stroke-width="1.1"/>
  <text x="290" y="41" text-anchor="middle" font-size="9" fill="currentColor">slot 2 · 30 ms</text>
  <text x="20" y="66" font-size="8" fill="currentColor">one 12.5 kHz carrier · 6000 sym/s · 12000 bit/s shared between the two slots</text>
  <circle cx="360" cy="128" r="34" fill="none" stroke="currentColor" stroke-width="1" stroke-dasharray="2 2"/>
  <g fill="currentColor"><circle cx="384" cy="104" r="2.4"/><circle cx="384" cy="152" r="2.4"/><circle cx="336" cy="104" r="2.4"/><circle cx="336" cy="152" r="2.4"/></g>
  <line x1="360" y1="128" x2="384" y2="104" stroke="currentColor" stroke-width="1"/>
  <text x="360" y="176" text-anchor="middle" font-size="8" fill="currentColor">phase step ±π/4, ±3π/4 = one dibit</text>
  <text x="130" y="128" text-anchor="middle" font-size="8" fill="currentColor">two voice paths</text>
  <text x="130" y="140" text-anchor="middle" font-size="8" fill="currentColor">per carrier</text>
</svg>
<figcaption>Phase 2 doubles a carrier's capacity by TDMA — two 30 ms slots share one 6000 sym/s H-DQPSK waveform — instead of Phase 1's single continuous C4FM channel.</figcaption>
</figure>

## Modulation and rate

The Phase 2 downlink (base → subscriber) is **π/4 DQPSK** (TIA-102.BBAB 4.2). Each dibit is a
quaternary symbol, and each symbol advances the carrier phase by π/4 times its value:

| dibit | symbol | phase step |
|---|---|---|
| 00 | +1 | +π/4 |
| 01 | +3 | +3π/4 |
| 10 | −1 | −π/4 |
| 11 | −3 | −3π/4 |

No step is 0 or π, so the trajectory never passes through the origin and the envelope stays
bounded — the same reasoning behind [π/4-DQPSK](/reference/pi-4-dqpsk/) in TETRA and IS-136, and
the same step set. The standard distinguishes H-DQPSK from ordinary π/4 DQPSK by its filter: the
complex baseband is shaped by a raised cosine (α = 1) whose amplitude response is 6 dB down at
3.6 kHz and zero at 7.2 kHz, `H(f) = (1 + cos(πf/7200))/2`. That pulse has almost no intersymbol interference at 6000 symbols/s
(under 3 % at the neighbouring symbols), so a receiver needs no matched Nyquist partner, only a
filter that limits noise. The base station needs a linear amplifier. (The standard's informative
annex also describes H-D8PSK, a π/8 eight-phase variant at 4000 symbols/s for simulcast. That is a
different waveform, and GopherTrunk does not decode it.)

The uplink is defined as a compatible **H-CPM** (Harmonized
Continuous Phase Modulation) constant-envelope waveform so a battery subscriber can run its PA in
saturation; "harmonized" refers to reconciling the two vendor proposals that merged into the
standard. A GopherTrunk receiver treats the demodulated downlink as a differential dibit stream and
does not model the CPM uplink except as a diagnostic sync target.

At 6000 sym/s with 2 bits per symbol, one carrier delivers 12000 bit/s of coded channel, which the
TDMA structure splits into two ~6000 bit/s logical slots — enough for one
[AMBE+2](/reference/ambe-plus-2/) vocoder stream plus signalling each. Contrast Phase 1: 4800 sym/s
C4FM ([4-FSK](/reference/four-fsk/) family) at 9600 bit/s, one voice path per carrier. The net effect
is a doubling of channel capacity on the same spectrum, which is the whole point of Phase 2.

## Demodulating it

GopherTrunk demodulates H-DQPSK with a single reusable primitive. `NewPiOver4DQPSK` builds a
root-raised-cosine receive filter (its roll-off is `receiver.RolloffAlpha`) feeding a differential
slicer; the constructor takes a `rotation` argument, and Phase 2 passes `math.Pi/4`, the same value
as TETRA and IS-136 (the protocols differ in symbol rate and filter, not in the phase steps). At each symbol the decoder
computes `arg(s · conj(last)) − rotation`, wraps to [−π, π], and picks the nearest of the four
quadrants to emit a dibit. A soft-decision path (`DecodeBoth`) additionally exports the raw complex
differential `s · conj(last)`, whose real and imaginary parts are the two on-air bits' reliabilities
— the log-likelihood input the MAC trellis's soft Viterbi uses to recover ~1.5–2 dB the hard slicer
throws away.

Because the modulation is *differential*, the receiver never has to resolve an absolute carrier
phase, which is what makes the four-fold QPSK phase ambiguity harmless: a whole-constellation rotation
cancels in the `s · conj(last)` product. It does, however, mean the dibit *labels* the slicer assigns
can differ from the standard's by a quadrant transpose, which is why the Phase 2 front end applies a
fixed dibit remap before anything downstream reads the bits (see the
[Phase 2 sync word](/reference/p25-phase-2-sync-word/)).

## Relevance to SDR

H-DQPSK is the entry point of GopherTrunk's Phase 2 decoder: `internal/dsp/demod/dqpsk.go` and
`piover4_dqpsk.go` turn IQ into the 6000 sym/s dibit stream that the sync detector, ISCH decode,
and MAC FEC all consume. Getting the phase steps and the receive filter right is what lets
a real two-slot signal lock at all; everything from the superframe grid to the vocoder sits on top of
this waveform. The physical layer is TIA-102.BBAB; the MAC on top of it is TIA-102.BBAC.

## Sources

[^wiki]: [Project 25](https://en.wikipedia.org/wiki/Project_25) — Wikipedia, on P25 Phase 2 and its two-slot TDMA physical layer.
[^psk]: [Phase-shift keying](https://en.wikipedia.org/wiki/Phase-shift_keying) — Wikipedia, on differential and π/4-shifted QPSK constellations.
