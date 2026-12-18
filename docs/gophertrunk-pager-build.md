---
layout: page
title: "GopherTrunk Pager Build — Parts List for Decoding POCSAG and FLEX"
description: "A priced parts list for decoding POCSAG and FLEX paging with GopherTrunk — one RTL-SDR with a TCXO, a dipole set for your paging band, two channels on one dongle, the legal limits, and what the decoder has been checked against."
keywords: GopherTrunk pager build, POCSAG decoder parts list, FLEX pager SDR, RTL-SDR pager decoder, 929 MHz paging receiver, fire paging SDR, DAPNET receiver build, pager decoding hardware
permalink: /gophertrunk-pager-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to decode pagers with GopherTrunk?"
    a: "One RTL-SDR with a temperature-compensated oscillator, an antenna set for your local paging band, and a computer. The RTL-SDR Blog V3 kit has both the dongle and an adjustable dipole for about $48."
  - q: "Which paging band do I need an antenna for?"
    a: "It depends on the system near you. Paging runs in VHF around 152 to 159 MHz, in UHF around 454 to 462 MHz, and at 929 to 932 MHz. Find your local channel first, then set the dipole for it: about 47 cm per element for VHF and about 8 cm for 929 MHz."
  - q: "Can one dongle decode two paging channels?"
    a: "Yes, when they are close together. A wideband paging group puts several POCSAG and FLEX channels on one dongle as long as they fit inside its sample-rate window, roughly 2 MHz at 2.4 MS/s. Channels in different bands need a dongle each."
  - q: "Is it legal to decode pager messages?"
    a: "It depends on the country and on whose messages they are. In the United States, federal law does not treat commercial paging messages, other than tone-only pages, as open for the public to intercept. Decode traffic you are allowed to receive, such as your own pager or the amateur DAPNET network, and check the law where you live."
  - q: "Has the pager decoder been checked on real signals?"
    a: "Partly. The pager page says the FLEX 1600 bps path is pinned on real off-air frames, that the 3200 and 6400 bps FLEX paths have not been confirmed on a live network, and that POCSAG is still waiting for end-to-end validation against a real capture."
  - q: "Why does the dongle need a TCXO for 929 MHz?"
    a: "Frequency error grows with frequency. A dongle that is 50 parts per million off is about 46 kHz off at 929 MHz, which is outside a paging channel. The V3 and the NESDR SMArt v5 have oscillators good to about 1 ppm or better, which keeps the error under 1 kHz."
---

# GopherTrunk Pager Build

**One [RTL-SDR](/reference/rtl-sdr/) and a dipole set for your local paging band
decode [POCSAG](/reference/pocsag/) and [FLEX](/reference/flex/) pages into a
searchable log.** The receiver is about **$48**, and two nearby paging channels can
share the one dongle. [GopherTrunk is free](/downloads.html).

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Receiver:** an [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) (~$48); its
[TCXO](/reference/tcxo/) matters at 929 MHz. **Antenna:** the kit's
[dipole](/reference/dipole-antenna/), set for your band. **Two channels, one dongle:**
when they sit within about 2 MHz of each other. **Legal:** decode only what you are
allowed to receive. **Status:** FLEX at 1600 bps is checked on real frames; POCSAG and
the faster FLEX rates are not yet.
</div>

> **What is confirmed.** The [pager page](/pocsag.html) says the FLEX 1600 bps path is
> "pinned on real off-air frames," and that the 3200 and 6400 bps paths "have not yet
> been confirmed on a live multi-rate network." For POCSAG it lists end-to-end
> validation against a real capture as pending. If your local system is POCSAG or
> fast FLEX, you may be among the first to try it.

> **Check the law first.** In the United States, the Electronic Communications
> Privacy Act (18 U.S.C. § 2510) excludes common-carrier paging, other than tone-only
> paging, from the radio traffic it treats as readily accessible to the public. Use
> this build for traffic you are allowed to receive: your own pager, the amateur
> DAPNET network, or a system whose operator has agreed. Other countries have their
> own rules. This is not legal advice; the
> [scanner law guide](/police-scanner-legal/) has more background.

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or a [Raspberry Pi](/gophertrunk-sbc-build/) | $0 |
| 2 | **SDR dongle with dipole** | Receives the paging channel | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) | ~$48 |
| + | **Second dongle** (optional) | A channel in another band | [RTL-SDR Blog V3](/reference/rtl-sdr/) | ~$38 |
| + | **FM broadcast filter** (optional) | For VHF paging near strong FM stations | [RTL-SDR Blog FM block filter](/reference/fm-broadcast-filter/) | ~$18 |
| + | **Outdoor antenna** (optional) | One antenna for all three paging bands | [Tram discone](/reference/discone-antenna/) | ~$70 |

**Running total: about $48.** Paging transmitters are powerful and mounted high so
that a pager's tiny antenna can hear them, and an indoor dipole is usually enough.

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>A 1 ppm TCXO keeps the dongle on a 929 MHz paging channel, and the kit's dipole has long elements for VHF paging and short ones (5 to 13 cm) for 929 MHz.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/reference/dipole-antenna/">dipole details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Second band</span>
<h3>RTL-SDR Blog V3, dongle only</h3>
<p class="pick-card__price">around $38</p>
<p>A second receiver for a paging channel too far from the first to share a dongle, such as a VHF fire-paging channel beside a 929 MHz FLEX channel.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/multi-dongle-sdr-setup/">multi-dongle setup</a> · <a href="/best-rtl-sdr/">dongle guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Outdoor upgrade</span>
<h3>Tram 1410 discone</h3>
<p class="pick-card__price">around $70</p>
<p>Receives 25 MHz to 1.3 GHz, so one outdoor antenna covers VHF, UHF and 929 MHz paging. Worth it only if the indoor dipole cannot hear your transmitter.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B07BCCVBLZ?tag=gophertrunk-20" rel="nofollow sponsored noopener">Discone on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/discone-antenna/">discone details</a> · <a href="/antenna-mast-and-mounting-guide/">mounting guide</a></p>
</div>
</div>

## Find your channel, then set the antenna

Paging is local. Before you buy an outdoor antenna, find the frequency and protocol
of the system near you, from your pager's label, your agency, or a
[frequency database](/scanner-frequencies/). Then set the dipole to a quarter wave:

| Paging band | Element length | Which elements |
|---|---|---|
| VHF, 152 to 159 MHz | about 47 cm | Long pair |
| UHF, 454 to 462 MHz | about 16 cm | Short pair fully extended (13 cm) is close enough |
| 929 to 932 MHz | about 8 cm | Short pair |

Mount the dipole vertically. FLEX needs no rate setting: the decoder reads the rate
from each frame. For POCSAG, set `baud_hz` to 512, 1200 or 2400 to match the system.

## Two channels on one dongle

A `paging.wideband` group puts several paging channels, POCSAG or FLEX in any mix, on
one dongle. Each channel has to fit inside the dongle's window: the centre frequency
plus or minus half the sample rate, less a 5 % guard. At 2.4 MS/s that is about
1.08 MHz either side of the centre, so two channels up to about 2 MHz apart can share
a dongle. Channels in different bands need a dongle each.

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the dongle and antenna.
2. Run `gophertrunk sdr list` to read the dongle's serial.
3. Add the device, the paging channel and a storage path to the config:

   ```yaml
   storage:
     path: ./gophertrunk.db        # pages are kept in the SQLite log

   sdr:
     devices:
       - serial: "00000001"        # from `gophertrunk sdr list`
         gain: "auto"

   paging:
     flex:
       - serial: "00000001"
         frequency_hz: 929_612_500 # your local FLEX channel
     # a POCSAG channel instead:
     # pocsag:
     #   - serial: "00000001"
     #     frequency_hz: 152_007_500
     #     baud_hz: 1200
     # or two nearby channels on the one dongle:
     # wideband:
     #   - serial: "00000001"
     #     channels:
     #       - { protocol: flex, frequency_hz: 929_612_500 }
     #       - { protocol: flex, frequency_hz: 929_662_500 }
   ```

4. Start GopherTrunk and open the Pagers panel of the [web console](/web.html). Each
   page shows its protocol, address, encoding and text.

Without the `storage` section the decoder runs but the panel stays empty. The
[pager page](/pocsag.html) documents the log table, the REST endpoint and how to
replay a recording through the decoder.

## Where to buy

Start with the [**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48). Add a [**second V3**](https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$38) for a second band, and the
[**Tram discone**](https://www.amazon.com/dp/B07BCCVBLZ?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$70) only if the indoor dipole is not enough.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **V3 kit with its dipole set for your paging band** is the whole receiver, for about
**$48**. Find your local channel before buying anything else, decode only traffic you
are allowed to receive, and expect to be testing if your system is POCSAG or fast
FLEX. To run paging beside a trunked system, see the
[multi-dongle build](/gophertrunk-multi-dongle-build/), and compare every setup on the
[build-lists hub](/gophertrunk-build-lists/).
