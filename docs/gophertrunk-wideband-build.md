---
layout: page
title: "GopherTrunk One-SDR Wideband Build — Control and Voice From a Single Receiver"
description: "A priced parts list for following a trunked system with one SDR in GopherTrunk's wideband mode — how to check that your site fits the receiver's window, when one RTL-SDR is enough, and when an Airspy Mini or R2 is the right step up."
keywords: GopherTrunk wideband build, one SDR trunking, single dongle P25 scanner, voice_taps wideband, role wideband SDR, Airspy Mini trunking, RTL-SDR 2.4 MHz window, single SDR control and voice
permalink: /gophertrunk-wideband-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "Can one SDR follow a trunked system on its own?"
    a: "Yes, when every frequency the site uses fits inside the SDR's sample-rate window. In GopherTrunk's wideband mode one SDR stays on a centre frequency, decodes the control channel and follows voice calls from the same stream. Calls on a frequency outside the window are not followed unless a second SDR covers them."
  - q: "How wide a system fits on one RTL-SDR?"
    a: "About 2.1 MHz from the lowest frequency to the highest. At 2.4 MS/s the usable window is the centre frequency plus or minus 1.08 MHz. Many single sites are wider than that, so check your site's frequency list before you buy."
  - q: "When do I need an Airspy instead?"
    a: "When the site is wider than about 2.1 MHz. An Airspy Mini at 6 MS/s gives a window of about 5.4 MHz, and an Airspy R2 at 10 MS/s about 9 MHz. Airspy receivers are sold through Airspy's own distributors."
  - q: "How many calls can one wideband SDR follow at once?"
    a: "As many as you set with voice_taps, up to 8. Each tap follows one call. CPU use grows roughly in line with the number of taps in use."
  - q: "What happens to a call outside the window?"
    a: "With only the wideband SDR, it is dropped and the log says the grant frequency is outside every voice device's tuning window. Add a second dongle with the voice role and those calls go to it."
  - q: "Is one wideband SDR better than two ordinary dongles?"
    a: "It is simpler: one receiver, one antenna, no hub. Two dongles, one for control and one for voice, have no window limit, because the voice dongle retunes to each call, but they follow one call at a time. Choose wideband when your site fits the window."
---

# GopherTrunk One-SDR Wideband Build

**In wideband mode one SDR decodes a trunked system's control channel and follows its
voice calls from the same stream, with no second receiver.** It works when every
frequency the site uses fits inside the SDR's window. For a site that fits one
[RTL-SDR](/reference/rtl-sdr/), the whole receiver is about **$48**.
[GopherTrunk is free](/downloads.html).

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Check the fit first:** subtract your site's lowest frequency from its highest.
**Up to about 2.1 MHz:** one [RTL-SDR](/reference/rtl-sdr/) at 2.4 MS/s (~$48 with an
antenna). **Up to about 5.4 MHz:** an [Airspy Mini](/reference/airspy-mini/).
**Up to about 9 MHz:** an [Airspy R2](/reference/airspy-r2/), with a caution below.
**Calls at once:** up to 8 [voice taps](/reference/wideband-voice-taps/). **Outside the
window:** dropped, unless a second dongle covers them.
</div>

> **What is confirmed.** The [hardware page](/hardware.html) rates the RTL-SDR driver
> as on-air validated and says the Airspy driver has been exercised on real hardware
> in the field. It also records a measurement that matters here: on an Airspy R2 at
> its full 10 MS/s, a control channel had about 16 dB worse signal-to-noise than the
> same channel captured at 2.5 MS/s, and did not lock. Its advice for a wide capture
> is to verify lock. The picks below rest on that page's tested list and on the
> listings' own specifications.

## Will your system fit?

List every frequency your site uses, control and voice. A
[frequency database](/scanner-frequencies/) has them. Subtract the lowest from the
highest: that is the span the SDR has to cover.

The usable window is the centre frequency plus or minus 45 % of the sample rate
(half the rate, less a 5 % guard at each edge).

| SDR | Sample rate | Usable window | Site span that fits |
|---|---|---|---|
| [RTL-SDR](/reference/rtl-sdr/) | 2.4 MS/s | ±1.08 MHz | about 2.1 MHz |
| [Airspy Mini](/reference/airspy-mini/) | 6 MS/s | ±2.7 MHz | about 5.4 MHz |
| [Airspy R2](/reference/airspy-r2/) | 10 MS/s | ±4.5 MHz | about 9 MHz |

If the site does not fit, either step up a row or use two ordinary dongles: the
[multi-dongle build](/gophertrunk-multi-dongle-build/) has no window limit.

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or the [PC build](/gophertrunk-pc-build/) | $0 |
| 2 | **Wideband SDR** | Control and voice from one stream | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) for a site up to 2.1 MHz wide | ~$48 |
| 3 | **Antenna** | For your system's band | The kit's [dipole](/reference/dipole-antenna/), or see the [antenna guide](/best-sdr-antenna/) | included |
| + | **Spillover dongle** (optional) | Follows calls outside the window | [RTL-SDR Blog V3](/reference/rtl-sdr/) | ~$38 |

**Running total: about $48 for a site that fits one RTL-SDR.** A wider site swaps
item 2 for an Airspy Mini (around $99 to $130) or an Airspy R2 (around $150 to $185).

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">Sites up to 2.1 MHz wide</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>Runs 2.4 MS/s, has a 1 ppm TCXO, and comes with a dipole whose short elements suit 700 and 800 MHz systems and whose long elements suit VHF. GopherTrunk's hardware page lists the V3 among its tested dongles.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/best-rtl-sdr/">dongle guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Alternative dongle</span>
<h3>NooElec NESDR SMArt v5</h3>
<p class="pick-card__price">around $50</p>
<p>The first dongle in GopherTrunk's tested list: a 0.5 ppm TCXO in an aluminium case. It comes without the dipole kit, so add an antenna for your band.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B01HA642SW?tag=gophertrunk-20" rel="nofollow sponsored noopener">NESDR on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/nesdr/">NESDR details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">For calls outside the window</span>
<h3>RTL-SDR Blog V3, dongle only</h3>
<p class="pick-card__price">around $38</p>
<p>A second dongle with the voice role. GopherTrunk sends it the calls whose frequency falls outside the wideband window, so a site that almost fits still gets followed.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/multi-dongle-sdr-setup/">multi-dongle setup</a></p>
</div>
</div>

## When the site is wider than 2 MHz

The [Airspy Mini](/reference/airspy-mini/) (6 MS/s) and
[Airspy R2](/reference/airspy-r2/) (10 MS/s) widen the window, and their 12-bit
converters handle strong signals better than an RTL-SDR's 8 bits. Airspy sells through
its own distributors, and Amazon stock is unreliable, so this page has no Amazon
button for them. Start from Airspy's product pages for the
[Mini](https://airspy.com/airspy-mini/) and the [R2](https://airspy.com/airspy-r2/).

Two cautions from the [hardware page](/hardware.html):

- **Prefer the lowest rate that covers your site.** The R2 measurement above is the
  reason. If a Mini at 6 MS/s covers the span, it is the safer choice over an R2 at
  10 MS/s. Whatever you choose, confirm that the control channel locks.
- **Set Airspy gain near the top.** The page says to start between `1200` and `1350`
  and step down, because a low value leaves two of the three gain stages at zero.

## How it works

A `role: wideband` SDR is tuned once, to `center_freq_hz`. GopherTrunk cuts the
control channel out of that stream with a
[digital down-converter](/reference/digital-down-converter/), and for each voice call
it opens another one on the granted frequency. `voice_taps` sets how many calls can
run at once, up to 8.

Because nothing retunes, the SDR never leaves the control channel to chase a call, and
several calls can be recorded together. The cost is the window: a frequency outside it
cannot be reached.

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the SDR and antenna.
2. Run `gophertrunk sdr list` to read the SDR's serial.
3. Pick a centre frequency in the middle of your site's frequencies and add the
   wideband device and the system to the config:

   ```yaml
   sdr:
     sample_rate: 2_400_000
     devices:
       - serial: "00000001"            # from `gophertrunk sdr list`
         role: wideband
         center_freq_hz: 851_500_000   # the middle of your site's frequencies
         voice_taps: 4                 # up to 4 calls at once (maximum 8)
         channels:
           - frequency_hz: 851_037_500 # the control channel
             system: "my-system"

   trunking:
     systems:
       - name: "my-system"
         protocol: p25
         control_channels: [851_037_500]
   ```

4. Start GopherTrunk. The config check rejects a channel outside the window and names
   it, so a wrong centre frequency shows up at start-up.

Wideband mode supports P25 Phase 1 and Phase 2, DMR Tier II and Tier III, NXDN and
TETRA. A DMR Tier III system also needs its band plan before voice can be followed.
The [hardware page](/hardware.html) has the full wideband reference.

## Where to buy

For a site that fits, start with the
[**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48), or the
[**NESDR SMArt v5**](https://www.amazon.com/dp/B01HA642SW?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$50) with the
[**RTL-SDR Blog dipole kit**](https://www.amazon.com/dp/B075445JDF?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$20). For a wider site, buy an Airspy from one of Airspy's distributors.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

**Measure your site's span before you buy.** If it is under about 2.1 MHz, one
RTL-SDR in wideband mode follows the control channel and several calls at once for
about **$48**. If it is wider, an Airspy Mini or R2 widens the window, or two ordinary
dongles remove the limit. For help choosing between receivers, see the
[P25 trunking SDR guide](/best-sdr-for-p25-trunking/), and compare every setup on the
[build-lists hub](/gophertrunk-build-lists/).
