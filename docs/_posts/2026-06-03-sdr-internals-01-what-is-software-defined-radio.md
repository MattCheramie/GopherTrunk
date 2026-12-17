---
title: "SDR in Pure Go, Part 1: What Is Software-Defined Radio?"
description: A pure-Go tour of software-defined radio — what SDR is, the GopherTrunk signal pipeline from RF to audio, and the layered architecture behind a single static binary.
category: deep-dives
tags: [sdr, go, dsp, architecture, software-design]
author: Matt Cheramie
image: /assets/gophertrunk-logo.png
series: "SDR Internals"
series_part: 1
---

*This is the opening post of **SDR Internals**, a 14-part series that walks the
entire software-defined-radio pipeline behind GopherTrunk — one component per
post — and explains the software-design principle behind each piece and how
that principle shaped the Go code.*

## In this post

- **What software-defined radio is** and why it moves radio from soldered
  hardware into software you can change.
- **The GopherTrunk pipeline**: RF → IQ samples → DSP → symbols → protocol
  decode → events → audio.
- **The design principle for the whole engine**: a *layered architecture* with
  a strict one-way dependency direction, built as a single pure-Go
  (`CGO_ENABLED=0`) static binary.
- **A map of the series** so you can jump to the component you care about.

## What is software-defined radio?

A traditional radio is a chain of fixed analog parts — a mixer here, a filter
there, a demodulator soldered to a board. Each part does exactly one job at one
frequency. **Software-defined radio (SDR)** replaces that fixed chain with one
generic move: digitize the radio spectrum as early as possible, then do every
remaining step — tuning, filtering, demodulation, decoding — in software.

An SDR dongle hands your computer a torrent of **IQ samples**: complex numbers
that capture both the amplitude and the phase of the radio signal in a slice of
spectrum. Once the signal is just numbers, "build a radio" becomes "write a
program." That is the whole premise of GopherTrunk: a P25, DMR, TETRA, NXDN and
multi-protocol trunking scanner where every block — from the USB driver to the
voice codec — is Go code.

<figure class="lab-figure">
<svg viewBox="0 0 660 150" width="660" height="150" role="img" aria-label="A software-defined radio block diagram split into a hardware half and a software half. The hardware dongle chain is antenna, then RF front-end, then ADC; a dashed boundary separates it from the software half, where the ADC output becomes IQ samples fed into software DSP and finally audio.">
  <text x="144" y="26" text-anchor="middle" fill="var(--fg-muted)" font-size="10">hardware (the dongle)</text>
  <text x="467" y="26" text-anchor="middle" fill="var(--fg-muted)" font-size="10">software (a program)</text>
  <rect x="10" y="58" width="64" height="40" rx="6" fill="none" stroke="currentColor"/>
  <text x="42" y="82" text-anchor="middle" fill="currentColor" font-size="10">antenna</text>
  <line x1="74" y1="78" x2="88" y2="78" stroke="currentColor"/><polygon points="88,74 96,78 88,82" fill="currentColor"/>
  <rect x="96" y="58" width="96" height="40" rx="6" fill="none" stroke="currentColor"/>
  <text x="144" y="82" text-anchor="middle" fill="currentColor" font-size="10">RF front-end</text>
  <line x1="192" y1="78" x2="206" y2="78" stroke="currentColor"/><polygon points="206,74 214,78 206,82" fill="currentColor"/>
  <rect x="214" y="58" width="64" height="40" rx="6" fill="none" stroke="currentColor"/>
  <text x="246" y="82" text-anchor="middle" fill="currentColor" font-size="10">ADC</text>
  <line x1="289" y1="18" x2="289" y2="132" stroke="var(--fg-muted)" stroke-dasharray="4 3"/>
  <line x1="278" y1="78" x2="292" y2="78" stroke="currentColor"/><polygon points="292,74 300,78 292,82" fill="currentColor"/>
  <rect x="300" y="58" width="104" height="40" rx="6" fill="none" stroke="var(--accent)"/>
  <text x="352" y="76" text-anchor="middle" fill="var(--accent)" font-size="10">IQ samples</text>
  <text x="352" y="90" text-anchor="middle" fill="var(--fg-muted)" font-size="8">[]complex64</text>
  <line x1="404" y1="78" x2="418" y2="78" stroke="currentColor"/><polygon points="418,74 426,78 418,82" fill="currentColor"/>
  <rect x="426" y="58" width="110" height="40" rx="6" fill="none" stroke="var(--accent)"/>
  <text x="481" y="82" text-anchor="middle" fill="var(--accent)" font-size="10">software DSP</text>
  <line x1="536" y1="78" x2="550" y2="78" stroke="currentColor"/><polygon points="550,74 558,78 550,82" fill="currentColor"/>
  <rect x="558" y="58" width="76" height="40" rx="6" fill="none" stroke="var(--fg-muted)"/>
  <text x="596" y="82" text-anchor="middle" fill="var(--fg-muted)" font-size="10">audio</text>
</svg>
<figcaption>Software-defined radio digitizes the spectrum as early as possible: the dongle only carries the signal to the ADC, and everything after the IQ samples — tuning, filtering, demodulation — is just a program.</figcaption>
</figure>

> New to the fundamentals? See the reference entries on
> [software-defined radio]({{ '/reference/software-defined-radio/' | relative_url }})
> and [IQ data]({{ '/reference/iq-data/' | relative_url }}), or the learn-path
> lesson [What is software-defined radio?]({{ '/learn/rf-sdr/what-is-sdr/' | relative_url }}).

## The GopherTrunk pipeline

Every signal takes the same journey. Each stage is its own Go package, and each
becomes its own post in this series:

```
RF  →  IQ samples  →  DSP            →  symbols  →  protocol  →  events  →  audio
       (internal/sdr)  (internal/dsp)            (internal/radio) (trunking) (voice)
```

1. **`internal/sdr`** — pure-Go USB drivers for RTL-SDR, HackRF, and Airspy
   produce a stream of `[]complex64` IQ chunks.
2. **`internal/dsp`** — filters, oscillators, channelizers, demodulators, and
   timing-recovery loops turn wideband IQ into clean symbol streams.
3. **`internal/radio`** — per-protocol decoders (P25, DMR, NXDN, TETRA, …) turn
   symbols into framed, error-corrected control messages.
4. **`internal/trunking`** + **`internal/events`** — an engine consumes those
   messages and publishes domain events (a call started, a channel was granted).
5. **`internal/voice`** — vocoders and a recorder turn voice frames into WAV
   audio; **`internal/api`** serves it to clients.

## The design principle: a strict, layered architecture

The single most important architectural decision in GopherTrunk is that
**dependencies only ever point one way**: the SDR layer knows nothing about DSP,
DSP knows nothing about protocols, protocols know nothing about the trunking
engine, and the engine knows nothing about the API, storage, or UI that consume
its output.

<figure class="lab-figure">
<svg viewBox="0 0 470 240" width="470" height="240" role="img" aria-label="The GopherTrunk layered architecture as a five-level stack. From bottom to top: internal/sdr producing IQ samples, internal/dsp producing symbols, internal/radio doing protocol decode, internal/trunking plus internal/events publishing domain events, and internal/api plus internal/voice emitting audio. Data flows upward through typed channels, while all package dependencies point one way, downward.">
  <rect x="40" y="14" width="300" height="34" rx="6" fill="none" stroke="currentColor"/>
  <text x="190" y="30" text-anchor="middle" fill="currentColor" font-size="10">internal/api · internal/voice</text>
  <text x="190" y="42" text-anchor="middle" fill="var(--fg-muted)" font-size="8">audio out</text>
  <rect x="40" y="58" width="300" height="34" rx="6" fill="none" stroke="currentColor"/>
  <text x="190" y="74" text-anchor="middle" fill="currentColor" font-size="10">internal/trunking · internal/events</text>
  <text x="190" y="86" text-anchor="middle" fill="var(--fg-muted)" font-size="8">domain events</text>
  <rect x="40" y="102" width="300" height="34" rx="6" fill="none" stroke="currentColor"/>
  <text x="190" y="118" text-anchor="middle" fill="currentColor" font-size="10">internal/radio</text>
  <text x="190" y="130" text-anchor="middle" fill="var(--fg-muted)" font-size="8">protocol decode</text>
  <rect x="40" y="146" width="300" height="34" rx="6" fill="none" stroke="currentColor"/>
  <text x="190" y="162" text-anchor="middle" fill="currentColor" font-size="10">internal/dsp</text>
  <text x="190" y="174" text-anchor="middle" fill="var(--fg-muted)" font-size="8">symbols</text>
  <rect x="40" y="190" width="300" height="34" rx="6" fill="none" stroke="var(--accent)"/>
  <text x="190" y="206" text-anchor="middle" fill="var(--accent)" font-size="10">internal/sdr</text>
  <text x="190" y="218" text-anchor="middle" fill="var(--fg-muted)" font-size="8">IQ samples</text>
  <line x1="20" y1="224" x2="20" y2="18" stroke="currentColor"/><polygon points="16,26 20,14 24,26" fill="currentColor"/>
  <text x="12" y="120" text-anchor="middle" fill="var(--fg-muted)" font-size="9" transform="rotate(-90 12 120)">data flows up (channels)</text>
  <line x1="360" y1="18" x2="360" y2="224" stroke="var(--fg-muted)"/><polygon points="356,216 360,228 364,216" fill="var(--fg-muted)"/>
  <text x="378" y="120" text-anchor="middle" fill="var(--fg-muted)" font-size="9" transform="rotate(90 378 120)">dependencies point down</text>
</svg>
<figcaption>Every layer depends only downward — the SDR layer knows nothing about DSP, DSP nothing about protocols — while IQ data flows up through typed channels from <code>internal/sdr</code> to <code>internal/api</code>.</figcaption>
</figure>

### How that principle shaped the Go code

That one-way rule shows up concretely in three Go idioms you'll see throughout
the series:

- **Typed channels as the seams between layers.** A device exposes
  `<-chan []complex64`; a DSP stage consumes one channel and produces another.
  Layers are wired together by channels, not by calling into each other.
- **Interfaces owned by the consumer.** Where one layer *does* need a
  capability from another, it declares a small interface describing only what it
  needs — so the dependency is on a contract, not a concrete type. This is
  classic Go "accept interfaces, return structs."
- **An event bus instead of back-references.** The engine never calls the API,
  storage, or broadcaster. It publishes events to `internal/events`, and those
  subsystems subscribe. The core stays testable in isolation (more in
  [Part 11]({{ '/blog/deep-dives/sdr-internals-11-trunking-engine-event-bus/' | relative_url }})).

And the principle that ties it all together: **pure Go, no CGO.** Every block —
USB transport, DSP, FEC math, even the voice codecs — is implemented in Go with
`CGO_ENABLED=0`. There is no `librtlsdr`, no `libusb`, no `libmp3lame`. The
payoff is one statically linked binary that cross-compiles to Linux, macOS, and
Windows with `go build`, and a codebase where you can read the radio from
antenna to audio without leaving the language.

## The series map

| Part | Component | Design principle |
|---|---|---|
| 1 | What is SDR? (this post) | Layered architecture |
| [2]({{ '/blog/deep-dives/sdr-internals-02-sdr-device-driver-registry/' | relative_url }}) | SDR devices & the driver registry | Registry / dependency inversion |
| [3]({{ '/blog/deep-dives/sdr-internals-03-sdr-pool-streaming-concurrency/' | relative_url }}) | The SDR pool & streaming concurrency | Pipes-and-filters + CSP |
| [4]({{ '/blog/deep-dives/sdr-internals-04-dsp-foundations-filters-nco-agc/' | relative_url }}) | DSP foundations: filters, NCO, AGC | Stateful streaming + zero-alloc reuse |
| [5]({{ '/blog/deep-dives/sdr-internals-05-tuning-channelization/' | relative_url }}) | Tuning & channelization | Strategy pattern |
| [6]({{ '/blog/deep-dives/sdr-internals-06-demodulation/' | relative_url }}) | Demodulation (FM, C4FM, GFSK, …) | Single responsibility |
| [7]({{ '/blog/deep-dives/sdr-internals-07-symbol-timing-sync-recovery/' | relative_url }}) | Symbol timing & sync recovery | Feedback state machines |
| [8]({{ '/blog/deep-dives/sdr-internals-08-equalization-diversity-fft/' | relative_url }}) | Equalization, diversity & FFT | Decorator + interface segregation |
| [9]({{ '/blog/deep-dives/sdr-internals-09-framing-fec/' | relative_url }}) | Framing & forward error correction | Pure functions & table-driven code |
| [10]({{ '/blog/deep-dives/sdr-internals-10-protocol-decoders-state-machines/' | relative_url }}) | Protocol decoders as state machines | Adapter + uniform contract |
| [11]({{ '/blog/deep-dives/sdr-internals-11-trunking-engine-event-bus/' | relative_url }}) | Trunking engine & event bus | Observer / event-driven |
| [12]({{ '/blog/deep-dives/sdr-internals-12-voice-coding-vocoders/' | relative_url }}) | Voice coding: IMBE, AMBE+2, MBE | Plugin registry + shared core |
| [13]({{ '/blog/deep-dives/sdr-internals-13-recording-composition-streaming/' | relative_url }}) | Recording, composition & streaming | Config-driven lazy init |
| [14]({{ '/blog/deep-dives/sdr-internals-14-apis-testing-pure-go/' | relative_url }}) | APIs, testing & the pure-Go story | Ports & adapters + testability |

Each post is an overview — enough to understand the component, the Go that
implements it, and the principle behind it. Where a topic deserves more, it will
get its own dedicated deep-dive series later. You can always find every part on
the [SDR Internals series index]({{ '/blog/series/sdr-internals/' | relative_url }}).

## FAQ

**Is software-defined radio just a USB dongle?**
The dongle is only the digitizer. SDR is the idea that everything *after*
sampling — tuning, filtering, demodulating, decoding — happens in software. The
dongle produces IQ samples; the radio is the program that processes them.
(Which dongle to buy, and what else a first rig needs, is in the
[hardware checklist]({{ '/what-do-i-need-for-gophertrunk/' | relative_url }}).)

**Why build an SDR stack in Go instead of C or C++?**
Go gives you memory safety, first-class concurrency (goroutines and channels map
beautifully onto a streaming DSP pipeline), and trivial cross-compilation. With
`CGO_ENABLED=0` the whole thing ships as one static binary, with no shared
libraries to install on the target machine.

**Do I have to read the series in order?**
No. Part 1 is the map; each later part stands alone. But the pipeline flows in
order, so reading top-to-bottom mirrors the path a signal actually takes.

## Series navigation

**Part 1 of 14** · Next →
[Part 2: SDR devices & the driver registry]({{ '/blog/deep-dives/sdr-internals-02-sdr-device-driver-registry/' | relative_url }})
