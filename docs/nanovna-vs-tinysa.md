---
layout: page
title: "NanoVNA vs tinySA: Which One Do You Need?"
description: "NanoVNA vs tinySA compared for SDR and scanner hobbyists — one measures your antenna and filters, the other shows what signals are on the air. What each does, what it cannot, and which to buy first."
keywords: NanoVNA vs tinySA, tinySA vs NanoVNA, NanoVNA or tinySA, antenna analyzer vs spectrum analyzer, NanoVNA-H4, tinySA Ultra, cheap spectrum analyzer, cheap antenna analyzer, SWR meter for SDR, RF test equipment for beginners
permalink: /nanovna-vs-tinysa/
nav_group: Hardware
affiliate: true
faq:
  - q: "What is the difference between a NanoVNA and a tinySA?"
    a: "A NanoVNA is a vector network analyzer: it sends a test signal into whatever is connected and measures what comes back or passes through. It tells you about a thing you own, such as an antenna, a cable or a filter. A tinySA is a spectrum analyzer: it listens and shows signal strength against frequency. It tells you about signals that already exist."
  - q: "Which should I buy first for SDR or scanner use?"
    a: "For most receive-only hobbyists, the NanoVNA. An SDR dongle already shows a rough spectrum on its waterfall, so a tinySA partly duplicates something you have. Nothing in an SDR setup can measure whether an antenna is resonant or a filter is passing the right band, and that is what the NanoVNA does."
  - q: "Can a NanoVNA be used as a spectrum analyzer?"
    a: "No. It only measures the response to its own test signal. It cannot display off-air signals, interference or a transmitter's output."
  - q: "Can a tinySA measure SWR or tune an antenna?"
    a: "Not properly. It has a signal generator and can sweep a filter's response as a scalar measurement, but it does not measure reflected signal or impedance, which is what antenna tuning needs. Use a NanoVNA for that."
  - q: "Are the cheap ones on Amazon genuine?"
    a: "Both designs are open and widely cloned. Each project keeps a list of sellers it stands behind, and both lists name the AURSINC store on Amazon. The links on this page go to AURSINC listings for that reason."
  - q: "Can I connect either one to a transmitter?"
    a: "Not directly. Both are low-power instruments. Transmitting into a NanoVNA can destroy it, and a tinySA needs enough attenuation between it and any transmitter to stay under its maximum input level. Check the manual for the limit and use an attenuator."
  - q: "Do I need the bigger models?"
    a: "The larger screens are easier to read, which matters when you are standing at an antenna. The frequency range of the basic units, up to 1.5 GHz for the NanoVNA-H and 960 MHz for the tinySA, already covers the VHF, UHF and 700/800 MHz bands used for scanning. Buy the higher-range models only if you work above those limits."
---

# NanoVNA vs tinySA: Which One Do You Need?

**They look alike and cost about the same, and they do opposite jobs.** The
[NanoVNA](/reference/nanovna/) measures things you connect to it: antennas,
cables, filters. The [tinySA](/reference/tinysa/) shows signals that are
already on the air. Neither replaces the other, and if you can only buy one,
which one depends on the question you keep running into.

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**"Is my antenna or filter right?"** NanoVNA. **"What signals are here, and
how strong?"** tinySA. **Buying one for a receive-only SDR or scanner
station:** the NanoVNA first, because the SDR's own waterfall already gives a
rough spectrum view. **Prices:** NanoVNA-H about $50, NanoVNA-H4 about $97,
tinySA about $65, tinySA Ultra+ about $169. **Buy from the sellers each
project lists;** clones are common. **Never transmit into either one without
an [attenuator](/reference/attenuator/).**
</div>

## Comparison at a glance

| | NanoVNA | tinySA |
|---|---|---|
| Instrument type | [Vector network analyzer](/reference/vector-network-analyzer/) | [Spectrum analyzer](/reference/spectrum-analyzer/) |
| What it measures | The response of a device to its own test signal | Signals arriving at its input |
| Typical questions | Is this antenna resonant? What is the SWR? Does this filter pass my band? Is this cable good? | What is transmitting here? How strong is it? Is something overloading my receiver? |
| Key readings | SWR, return loss, impedance, insertion loss, Smith chart | Power against frequency, harmonics, occupied bandwidth |
| Ports | Two: reflection (S11) and transmission (S21) | Input, plus a signal-generator output |
| Basic range | About 50 kHz to 1.5 GHz | About 100 kHz to 960 MHz |
| Extended models | To roughly 3–6 GHz on newer designs | Ultra models to about 5.4–6 GHz |
| Calibration | Before each serious measurement, and whenever the span or cables change | A self-test and level calibration at setup, not per measurement |
| Entry price | About $50 | About $65 |

## What the NanoVNA does

A NanoVNA generates a test tone, sweeps it across a range of frequencies, and
measures the amplitude and phase of what comes back from port one or arrives
at port two. From that it works out the
[S-parameters](/reference/s-parameters/) of whatever is connected.

In practice that answers questions such as:

- **Is this antenna tuned to the band I want?** Connect the antenna, sweep,
  and read the frequency where
  [SWR](/reference/standing-wave-ratio/) dips. Trim or adjust and sweep again.
- **Is this coax intact?** A damaged or waterlogged cable shows up as loss or
  as a reflection partway along it.
- **Does this filter do what it claims?** Put the filter between the two ports
  and see which frequencies pass and which are rejected. This is how you
  confirm an [FM broadcast filter](/reference/fm-broadcast-filter/) is
  notching 88–108 MHz and leaving your band alone.

Its limits are those of any VNA at this price: it must be **calibrated** with
the supplied short, open and load standards before each serious measurement,
its dynamic range is modest, and accuracy falls off toward the top of its
range. It also cannot see anything it did not generate. It is blind to off-air
signals.

## What the tinySA does

A tinySA is a receiver that sweeps across a span and plots the power it finds
at each frequency. It answers a different set of questions:

- **What is on the air here?** Survey a band to see which frequencies are
  active before pointing an SDR at them.
- **Is a strong signal causing trouble?** A broadcast or paging transmitter
  that overloads a receiver is obvious on a spectrum display.
- **Is a transmitter clean?** With suitable attenuation, check that a radio is
  on frequency and look at its [harmonics](/reference/harmonics/).
- **A rough filter check.** Its built-in
  [signal generator](/reference/signal-generator/) lets it sweep a filter as a
  scalar measurement: amplitude only, no phase or impedance.

Its honest role is survey and troubleshooting. It does not match a bench
analyzer for amplitude accuracy or dynamic range, and its input can be
overloaded by strong nearby transmitters.

## Where they overlap, and where an SDR already covers it

The overlap is small. Both can show a filter's passband. Only the NanoVNA can
show the filter's match, and only the tinySA can show the signals the filter
is there to keep out.

The more useful comparison for readers of this site is with the SDR you may
already own. An [RTL-SDR](/reference/rtl-sdr/) with any waterfall display,
GopherTrunk's included, is a spectrum display of sorts. It is narrower per
view than a tinySA and its level readings are not calibrated, but for "is
there a signal on this frequency" it is often enough. Our
[power sweep tool](/power-sweep.html) will also log signal levels across a band
with a dongle.

Nothing in an SDR station does the NanoVNA's job. A receiver cannot tell you
that your antenna is resonant 12 MHz away from where you wanted it.

That is the reasoning behind the usual recommendation: **for a receive-only
station, buy the NanoVNA first.**

## When the tinySA is the better first purchase

- You are chasing **interference** and need a portable, self-contained display
  you can walk around with.
- You suspect **front-end overload** and want to see the strongest signals
  across hundreds of megahertz in one sweep.
- You **transmit** (as a licensed amateur, for instance) and want to check
  your output and harmonics.
- You need a basic **signal source** for testing receivers.

## Which model

Both designs are open, and boards of very different quality carry the same
names. Each project publishes a list of sellers it trusts, and both name the
AURSINC store on Amazon; those are the listings below.

| Model | Range | Screen | Price | |
|---|---|---|---|---|
| NanoVNA-H | to 1.5 GHz | 2.8 in | ~$50 | [Amazon](https://www.amazon.com/dp/B07Z5VY7B6?tag=gophertrunk-20){:rel="nofollow sponsored noopener"} |
| NanoVNA-H4 | to 1.5 GHz | 4 in | ~$97 | [Amazon](https://www.amazon.com/dp/B083PQ4RXZ?tag=gophertrunk-20){:rel="nofollow sponsored noopener"} |
| tinySA | 100 kHz – 960 MHz | 2.8 in | ~$65 | [Amazon](https://www.amazon.com/dp/B08H1S2SYR?tag=gophertrunk-20){:rel="nofollow sponsored noopener"} |
| tinySA Ultra+ ZS406 | 100 kHz – 5.4 GHz | 4 in | ~$169 | [Amazon](https://www.amazon.com/dp/B0BMPSSFTK?tag=gophertrunk-20){:rel="nofollow sponsored noopener"} |

Prices are from the Amazon listings, checked 18 December 2026.

- **NanoVNA-H or H4:** the measurements are the same. The H4's larger screen
  makes traces and the Smith chart easier to read at the antenna; the H is
  half the price. The H4 listing includes the calibration standards, a through
  adapter and two SMA test cables.
- **tinySA or Ultra+:** the basic unit covers VHF, UHF and the 700/800 MHz
  bands. The Ultra+ is for work above 960 MHz, such as
  [ADS-B](/adsb.html) at 1090 MHz, and for the larger screen.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B083PQ4RXZ?tag=gophertrunk-20" rel="nofollow sponsored noopener">NanoVNA-H4 on Amazon &rarr;</a>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B08H1S2SYR?tag=gophertrunk-20" rel="nofollow sponsored noopener">tinySA on Amazon &rarr;</a>

## Two cautions

**Protect the input.** Both instruments are built for milliwatt-level signals.
Do not key a transmitter into either. When measuring a transmitter with a
tinySA, put enough [attenuation](/reference/attenuator/) in line to bring the
signal under the limit in the manual. When using a NanoVNA on an antenna,
be aware that a nearby high-power transmitter can induce enough voltage on
that antenna to do damage.

**Calibrate the NanoVNA.** An uncalibrated reading, or one taken after
changing the cable or the frequency span, can be badly wrong and will look
entirely plausible. Calibrate at the end of the cable you will measure
through.

## Which should you buy?

- **You build, cut or adjust antennas:** NanoVNA.
- **You are fitting filters or an LNA and want to verify them:** NanoVNA.
- **You only receive and already have an SDR:** NanoVNA.
- **You are hunting interference or overload:** tinySA.
- **You transmit and want to see your signal:** tinySA, with attenuators.
- **You do both kinds of work regularly:** both. The two basic models
  together cost about $115.

## Bottom line

Pick the instrument that answers the question you actually have. A NanoVNA
tells you about your own hardware; a tinySA tells you about the signals around
you. For a scanner or SDR station where the open question is usually the
antenna, the [NanoVNA](/reference/nanovna/) is the first one to buy, and the
[tinySA](/reference/tinysa/) is a worthwhile second. For the antennas you will
be measuring, see the [SDR antenna guide](/best-sdr-antenna/).
