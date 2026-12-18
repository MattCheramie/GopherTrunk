---
slug: uniden-bcd160dn
title: Uniden BCD160DN
entry_type: hardware
category: consumer-scanners
description: "The Uniden BCD160DN is a $250 handheld that decodes conventional DMR and NXDN out of the box and P25 after a free firmware update. It does not follow trunked systems, which is the detail that decides whether it suits you."
keywords: Uniden BCD160DN, BCD160DN review, BCD160DN P25, BCD160DN trunking, cheap digital scanner, DMR handheld scanner, NXDN scanner, conventional digital scanner, Uniden BCD260DN, BCD160DN firmware update
aka: [BCD160DN, BCD-160DN, Bearcat BCD160DN]
autolink: true
affiliate: true
product:
  name: "Uniden BCD160DN"
  brand: Uniden
  category: Police scanner (digital handheld, conventional)
  lowPrice: "240"
  highPrice: "250"
  url: https://www.amazon.com/dp/B0CV9SK2VC?tag=gophertrunk-20
infobox:
  - { label: Type, value: Digital handheld scanner (conventional only) }
  - { label: Modes, value: "Analog, DMR, NXDN; P25 Phase I/II after firmware 2.00.03" }
  - { label: Trunking, value: "Not supported" }
  - { label: Channels, value: "1,000, alpha-tagged" }
  - { label: Coverage, value: "25–512, 758–824, 849–869, 894–960 MHz" }
  - { label: Power, value: "2 AA Ni-MH (included), USB charging" }
  - { label: Price, value: around $250 }
  - { label: Buy, value: "<a class=\"btn btn--buy\" href=\"https://www.amazon.com/dp/B0CV9SK2VC?tag=gophertrunk-20\" rel=\"nofollow sponsored noopener\">View on Amazon &rarr;</a>" }
see_also: [uniden-bc125at, uniden-bcd325p2, uniden-bcd436hp, uniden-sds100, trunking-scanner, conventional-radio, dmr, nxdn]
related_lessons:
  - { title: "What is trunked radio?", url: /learn/digital-trunking/ }
related_reading:
  - { title: "Digital vs analog scanner", url: /digital-vs-analog-scanner/ }
  - { title: "DMR scanner guide", url: /dmr-scanner/ }
  - { title: "NXDN scanner guide", url: /nxdn-scanner/ }
  - { title: "Police scanner vs GopherTrunk", url: /police-scanner-vs-sdr/ }
cite_urls:
  - https://uniden.com/products/bcd160dn
  - https://info.uniden.com/twiki/bin/view/UnidenMan4/BCD160DNFirmwareUpdate
faq:
  - q: "Does the Uniden BCD160DN follow trunked radio systems?"
    a: "No. Uniden's product page says trunking is not supported, and its firmware notes say the P25 feature 'only decodes digital audio and does not follow trunk-tracking'. The BCD160DN decodes digital voice on conventional channels, where one frequency carries one conversation. Uniden points trunked-system users to the SDS and BCD-series TrunkTracker models."
  - q: "Does the BCD160DN decode P25?"
    a: "After a free firmware update, yes, on conventional channels. Uniden's firmware page lists version 2.00.03 as adding APCO P25 Phase I and Phase II decoding. A scanner that has been in a box since before that release needs the update, applied with Uniden's BC_VUP3 tool."
  - q: "Will the BCD160DN hear my local police?"
    a: "Only if they use conventional channels. Many city and county public-safety agencies use trunked P25 systems, which this scanner cannot follow. Look up your county on RadioReference: if the system is listed as trunked, you need a TrunkTracker scanner or an SDR with trunking software. If the entries are plain frequencies marked DMR, NXDN, P25 or analog, the BCD160DN fits."
  - q: "What is the difference between the BCD160DN and the BCD260DN?"
    a: "The same receiver family in two shapes. The BCD160DN is the handheld; the BCD260DN is the base/mobile version and costs about $100 more. Uniden's firmware notes name one programming software package for both models."
  - q: "Can the BCD160DN decode encrypted channels?"
    a: "No. Uniden says encrypted signals cannot be decoded. That is true of every scanner and every SDR."
  - q: "How does the BCD160DN compare to an RTL-SDR with GopherTrunk?"
    a: "The scanner is a handheld with batteries and no computer. An RTL-SDR dongle running free GopherTrunk costs about $30 to $40 plus a computer, and it does follow trunked P25, DMR and NXDN systems, which the BCD160DN cannot. Choose the scanner for portability on conventional channels and the SDR for trunking, recording and logging."
---
**The Uniden BCD160DN** is the least expensive current Uniden handheld that
decodes digital voice: [DMR](/reference/dmr/) and [NXDN](/reference/nxdn/) out
of the box, and [P25](/reference/project-25/) Phase I and II after a free
firmware update, for around **$250**.[^uniden][^fw] The catch is in one sentence
on Uniden's own page: **trunking is not supported**. It decodes digital voice on
[conventional](/reference/conventional-radio/) channels only, so whether it
suits you depends entirely on how your local systems are built.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0CV9SK2VC?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Digital, but conventional only.** DMR and NXDN decode as shipped; P25 arrives
with firmware 2.00.03. **No trunk tracking at all**, so most city and county
P25 systems are out of reach. **1,000 alpha-tagged channels**, Band Scope,
CTCSS/DCS decode, 25–512 MHz plus 700/800/900 MHz ranges. **Two AA Ni-MH cells,
charged over USB.** **Around $250**, roughly $150 less than a
[BCD325P2](/reference/uniden-bcd325p2/), which does follow trunking. **Check
[RadioReference](/reference/radioreference/) first.**
</div>

## Overview

Uniden's other digital handhelds are TrunkTracker models priced from about
$400. The BCD160DN takes the opposite approach: the digital decoders are
included, and the trunking engine is left out. What remains is a straightforward 1,000-channel handheld that you program
with frequencies, the same way you would program an analog
[BC125AT](/reference/uniden-bc125at/).

Uniden lists Band Scope, rapid system and channel number tagging, and fast
CTCSS/DCS decoding among its features. Coverage is 25–512 MHz, 758–824 MHz,
849–869 MHz and 894–960 MHz.[^uniden] The box holds the scanner, a rubber
antenna, a hand strap, a USB cable and rechargeable Ni-MH batteries; the Amazon
listing specifies two AA cells that charge over the USB cable with the scanner
switched off, and says ordinary alkaline AAs also work.

## What it hears — and what it can't

- **Hears:** analog FM and AM, and conventional digital voice in
  [DMR](/reference/dmr/) and [NXDN](/reference/nxdn/). That covers a lot of
  business, industrial, school, hospital, utility and rural public-safety
  traffic, which is where conventional DMR and NXDN are common.
- **Hears after updating:** conventional [P25](/reference/project-25/).
  Firmware 2.00.03 adds Phase I and Phase II decoding.[^fw] Phase II voice is
  normally found on trunked systems, which this scanner cannot follow, so in
  practice it is conventional Phase I channels where the update helps most.
- **Cannot follow trunking.** A [trunked system](/reference/trunked-radio/)
  moves each conversation to whichever frequency is free and announces the move
  on a [control channel](/reference/control-channel/). The BCD160DN does not
  read that channel. Parked on one voice frequency of a trunked system, it
  plays whichever unrelated conversations happen to land there.
- **Cannot decode encryption.** Uniden says so directly, and it applies to
  every scanner.

> **Check before you buy.** Find your county on
> [RadioReference](/reference/radioreference/). A list of individual
> frequencies with a mode of DMR, NXDN, P25 or FM is conventional, and the
> BCD160DN can work. A named system with sites and talkgroups is trunked, and it
> cannot.

## Firmware and programming

Uniden's firmware page lists the releases and what each one changed. Version
2.00.03 is the one that adds P25, and Uniden notes that its PC programming
software must be version 2.00.00 or later to configure it.[^fw] Updates are
loaded over USB with Uniden's BC_VUP3 utility. It is worth checking the
installed version on a new unit, since stock can sit on a shelf across a
release.

Programming is by keypad or with Uniden's free software. There is no ZIP-code
database as on the HomePatrol and SDS models; you supply the frequencies.

## GopherTrunk alternative

The BCD160DN and GopherTrunk overlap on conventional DMR, NXDN and P25. They
differ on everything around that.

An [RTL-SDR](/reference/rtl-sdr/) dongle for about $30 to $40 plus free
GopherTrunk on a computer **does follow trunked systems**:
[P25](/reference/project-25/) Phase I and II, DMR Tier III, NXDN and others,
with each call recorded and logged. It is not a handheld, it needs setup, and
it needs a computer running. The BCD160DN is the reverse: pocketable, runs on
AA cells, and stops at conventional channels.

If your area is trunked and you want a self-contained radio, look at the
TrunkTracker models in the [best police scanners](/best-police-scanners/)
guide. If you want trunking at the lowest cost and do not mind a computer, see
[police scanner vs GopherTrunk](/police-scanner-vs-sdr/).

## Who it's for

- **Buy the BCD160DN** if the digital traffic you want is conventional: business
  and industrial DMR, NXDN users, or a rural agency on a conventional P25
  channel.
  <a class="btn btn--buy" href="https://www.amazon.com/dp/B0CV9SK2VC?tag=gophertrunk-20" rel="nofollow sponsored noopener">View on Amazon &rarr;</a>
- **Buy the base version** if it will live on a desk or in a vehicle; the
  BCD260DN is the same receiver family in a base/mobile case.
  <a class="btn btn--buy" href="https://www.amazon.com/dp/B0CV9Q9GPL?tag=gophertrunk-20" rel="nofollow sponsored noopener">BCD260DN on Amazon &rarr;</a>
- **Step up to the [BCD325P2](/reference/uniden-bcd325p2/)** or an
  [SDS100](/reference/uniden-sds100/) if your county is trunked.
- **Step down to the [BC125AT](/reference/uniden-bc125at/)** if everything you
  listen to is still analog.

## Bottom line

The BCD160DN makes digital decoding affordable by leaving trunking out. For
conventional DMR, NXDN and P25 it is a capable, simple handheld at about $250.
For a trunked county system it is the wrong radio at any price, and Uniden says
as much on the product page. Ten minutes on RadioReference tells you which case
you are in.

## Sources

[^uniden]: [Uniden BCD160DN product page](https://uniden.com/products/bcd160dn) — Uniden America, on DMR and NXDN decoding, the P25 firmware update, the statement that trunking is not supported and encrypted signals cannot be decoded, the 1,000 alpha-tagged channels, frequency coverage and box contents. Battery and charging details are from Uniden's Amazon listing, checked 2026-12-18.
[^fw]: [BCD160DN firmware updates](https://info.uniden.com/twiki/bin/view/UnidenMan4/BCD160DNFirmwareUpdate) — Uniden, listing version 2.00.03 as adding APCO P25 Phase I and Phase II decoding, with the note that it "only decodes digital audio and does not follow trunk-tracking".
