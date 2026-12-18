---
layout: page
title: "GopherTrunk ADS-B Build — Parts List for Tracking Aircraft on 1090 MHz"
description: "A priced parts list for receiving ADS-B aircraft positions with GopherTrunk — an RTL-SDR that samples 2 MS/s, a 1090 MHz antenna, and the filter and amplifier the decoder docs recommend, with what is and is not confirmed."
keywords: GopherTrunk ADS-B build, 1090 MHz receiver parts list, RTL-SDR ADS-B setup, ADS-B antenna and LNA, aircraft tracking SDR build, dump1090 BEAST GopherTrunk, Mode S receiver build, flight tracking parts list
permalink: /gophertrunk-adsb-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to receive ADS-B with GopherTrunk?"
    a: "One SDR that tunes 1090 MHz and samples at 2 MS/s or more (an RTL-SDR does both), an antenna cut for 1090 MHz, and a computer. That starter chain is about $60. The decoder docs also recommend a 1090 MHz filter and amplifier ahead of the dongle, which brings the build to about $155."
  - q: "Can I use the scanner antenna I already have?"
    a: "Not well. An antenna cut for VHF or UHF scanning is several times too long for 1090 MHz, where a quarter wave is about 6.5 cm. A small antenna made for 1090 MHz costs about $22 and is the right first purchase."
  - q: "Do I need the filter and amplifier?"
    a: "For the native receiver, the GopherTrunk docs strongly recommend them, because aircraft signals are weak and arrive in short bursts. You can start without them to see nearby aircraft and add them when you want range."
  - q: "I already run dump1090 or readsb. Do I need another dongle?"
    a: "No. GopherTrunk can read their output over the BEAST protocol on TCP, so your existing receiver keeps its dongle and GopherTrunk adds its log, REST endpoint, panel and map. That route needs no new hardware."
  - q: "Can the same dongle also follow a trunked system?"
    a: "No. A dongle named in the ADS-B section is reserved for that decoder and stays on 1090 MHz. To scan a trunked system as well, add a second dongle for it."
  - q: "How far away will I see aircraft?"
    a: "ADS-B is line of sight. An antenna in a window sees the part of the sky that window faces; the same antenna on a roof with a clear horizon sees much farther. Height and a clear view matter more than any other part on this list."
---

# GopherTrunk ADS-B Build

**One [RTL-SDR](/reference/rtl-sdr/) and a small 1090 MHz antenna are enough to put
aircraft on GopherTrunk's [ADS-B](/reference/ads-b/) panel and map.** This is the parts
list for that receiver, from a window-sill starter at about **$60** to the filtered,
amplified chain the [decoder docs](/adsb.html) recommend at about **$155**.
[GopherTrunk is free](/downloads.html); the list covers only the hardware.

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Receiver:** an RTL-SDR that samples 2 MS/s or more, such as the
[RTL-SDR Blog V3](/reference/rtl-sdr/) (~$38). **Antenna:** one cut for 1090 MHz (~$22);
a scanner antenna is the wrong length. **Recommended:** a 1090 MHz
[filter and amplifier](/reference/low-noise-amplifier/) (~$95) ahead of the dongle.
**The dongle is dedicated:** it stays on 1090 MHz and cannot also follow a trunked system.
**Already run dump1090?** Feed GopherTrunk over BEAST and buy nothing.
</div>

> **What is confirmed.** The [ADS-B page](/adsb.html) checks the message parser against
> published reference frames. It describes the native 1090 MHz receiver as a baseline:
> it has no bit-error correction yet, which dump1090 has and which helps weak frames,
> and it "locks cleanly on the strong signals a filtered + amplified chain delivers."
> Expect nearby and mid-range aircraft from this build, and less range than a tuned
> dump1090 station on the same antenna.

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or a [Raspberry Pi](/gophertrunk-sbc-build/) | $0 |
| 2 | **SDR dongle (2 MS/s or more)** | Receives 1090 MHz | [RTL-SDR Blog V3](/reference/rtl-sdr/) | ~$38 |
| 3 | **1090 MHz antenna** | Cut for the band | [NooElec ADS-B Discovery antennas](/reference/adsb-antenna/) | ~$22 |
| 4 | **1090 MHz filter + amplifier** (recommended) | Lifts weak aircraft, rejects other bands | [NooElec SAWbird+ ADS-B](/reference/low-noise-amplifier/) | ~$95 |
| + | **Outdoor antenna** (optional) | Clear view of the horizon | [1090/978 MHz fiberglass antenna with cable](/reference/adsb-antenna/) | ~$59 |

**Running total: about $60 for items 2 and 3, about $155 with the filter and
amplifier.** The outdoor antenna replaces item 3 when you are ready to mount one.

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3</h3>
<p class="pick-card__price">around $38</p>
<p>Tunes to 1.7 GHz, runs 2.4 MS/s, and has a 1 ppm TCXO and a switchable bias tee that can power an amplifier up the coax. GopherTrunk's hardware page lists the RTL-SDR Blog V3 among its tested dongles.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/best-rtl-sdr/">dongle guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">First antenna</span>
<h3>NooElec ADS-B Discovery antennas</h3>
<p class="pick-card__price">around $22</p>
<p>A pair of small 5 dBi antennas, one centred on 1090 MHz and one on 978 MHz, each 19 cm long with a folding hinge. They screw straight onto an SMA dongle. Use the 1090 MHz one in a window that faces open sky.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B01J9DH9U2?tag=gophertrunk-20" rel="nofollow sponsored noopener">Antennas on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/adsb-antenna/">ADS-B antenna details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Range upgrade</span>
<h3>NooElec SAWbird+ ADS-B</h3>
<p class="pick-card__price">around $95</p>
<p>A 1090 MHz filter and two-stage amplifier in one enclosure: at least 34 dB of gain and a noise figure of 0.9 dB or less, by its listing. It takes 3 to 5 V from a bias tee or from its micro-USB port.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0CBD1KK3G?tag=gophertrunk-20" rel="nofollow sponsored noopener">SAWbird+ on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/low-noise-amplifier/">LNA details</a> · <a href="/reference/saw-filter/">SAW filters</a></p>
</div>
</div>

## Why 1090 MHz needs its own antenna

Aircraft transponders send [Mode S](/reference/mode-s/) replies on 1090 MHz, far above
the VHF and UHF bands a scanner antenna is cut for. A quarter wave there is about
6.5 cm, so a 50 cm scanner whip is far too long for the band and receives poorly. Buy
an antenna made for the band.

Placement matters more than the antenna model. The signal travels in a straight line
from the aircraft, so the antenna sees only the sky it has a clear view of. A window
that faces open sky works for a start. A roof or mast with a clear horizon works much
better. Keep the antenna vertical: transponder antennas are vertically polarized.

## The filter and amplifier

The decoder docs say a 1090 MHz filter and amplifier ahead of the SDR are "strongly
recommended" for the native receiver, because Mode S is a weak, bursty signal. The
SAWbird+ ADS-B does both jobs in one box.

- **Power it from the dongle.** The V3 has a bias tee. Set `bias_tee: true` on that
  device in the config and the dongle sends power up the coax. If your dongle has no
  bias tee, power the SAWbird+ from its micro-USB port instead.
- **Lower the SDR gain.** With 34 dB added ahead of it, a dongle at full gain
  overloads. NooElec's listing says the same. Start with `gain: "auto"` and step down
  to a fixed value if the log warns that the front end is overloaded.
- **Put it near the antenna** when the coax run is long, so it amplifies the signal
  before the cable loses it.

A cheaper route is an RTL-SDR with the filter and amplifier built in, such as the
[ADS-B Exchange "Blue" dongle](https://www.amazon.com/dp/B0HPNDFKY7?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(about $55). It uses the same RTL2832U and R820T2 chips as the dongles GopherTrunk's
driver supports, but the [hardware page](/hardware.html) does not list it as tested,
so treat it as likely to work and not confirmed.

## The outdoor antenna

When a window is not enough, a
[1090/978 MHz fiberglass antenna](https://www.amazon.com/dp/B0BK4N55FY?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(about $59) goes on a mast or railing. This listing is a 6 dBi omnidirectional antenna
with an N connector and comes with 32 ft of RG58 coax that ends in the SMA plug a
dongle needs. That much RG58 loses several dB at 1090 MHz, so use only the length you
need, or fit the amplifier at the antenna end. Ground an outdoor antenna properly; the
[mast and mounting guide](/antenna-mast-and-mounting-guide/) covers the
[lightning arrestor](/reference/lightning-arrestor/) and grounding.

## If you already run dump1090 or readsb

GopherTrunk also reads Mode S frames from any [BEAST](/reference/mode-s-beast/)
upstream. Point it at your existing decoder and the same frames reach GopherTrunk's
log, panel and map, with no second dongle:

```yaml
adsb:
  beast_upstreams:
    - addr: "127.0.0.1:30005"   # dump1090 default BEAST port
      name: "local-dump1090"
```

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the dongle and antenna.
2. Run `gophertrunk sdr list` to read the dongle's serial.
3. Add the device, the ADS-B channel and a storage path to the config:

   ```yaml
   storage:
     path: ./gophertrunk.db        # decoded reports are kept in the SQLite log

   sdr:
     devices:
       - serial: "00000001"        # from `gophertrunk sdr list`
         gain: "auto"
         sample_rate: 2000000      # this dongle's own rate; ADS-B needs 2 MS/s or more
         bias_tee: true            # only when the dongle powers the amplifier

   adsb:
     channels:
       - serial: "00000001"
         frequency_hz: 1_090_000_000
   ```

4. Start GopherTrunk and open the ADS-B panel of the [web console](/web.html). Decoded
   aircraft appear in the list, and on the map once both halves of a position pair
   have arrived.

The [ADS-B page](/adsb.html) documents the log table, the REST endpoints and what is
still pending.

## Where to buy

Start with the [**RTL-SDR Blog V3**](https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$38) and the [**NooElec ADS-B Discovery antennas**](https://www.amazon.com/dp/B01J9DH9U2?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$22). Add the [**SAWbird+ ADS-B**](https://www.amazon.com/dp/B0CBD1KK3G?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$95) when you want range.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **dongle that samples 2 MS/s and an antenna cut for 1090 MHz** show nearby aircraft
for about **$60**. The **filter and amplifier** are what the docs recommend for the
native receiver, and a **clear view of the sky** does more than either. If dump1090
already runs on your network, feed GopherTrunk from it and spend nothing. To listen to
the pilots as well, see the [airband and ACARS build](/gophertrunk-airband-build/), and
compare every setup on the [build-lists hub](/gophertrunk-build-lists/).
