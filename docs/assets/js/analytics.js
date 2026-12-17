/*
 * GopherTrunk shared metrics. Loaded (deferred) site-wide from default.html
 * BEFORE site.js and promos.js so both can use the same tracking surface.
 *
 * This is the single place that talks to Google Analytics (gtag) and the
 * localStorage CTA memory. The CTA click tracking used to live privately inside
 * site.js; it now lives here so promos (pop-ups / pop-ins / fly-outs) record
 * impressions, clicks, and dismissals through the exact same path — no parallel
 * analytics.
 *
 * Exposes window.GTMetrics:
 *   GTMetrics.event(name, params)   fire a gtag event (no-op if gtag absent);
 *                                   page_path is attached automatically.
 *   GTMetrics.cta(id)               remember the CTA family in localStorage and
 *                                   fire a 'cta_click' event. Called by site.js
 *                                   for every [data-cta-event] click.
 *   GTMetrics.buyLink(a)            fire 'affiliate_click' for a hardware link
 *                                   that carries rel="sponsored" (Amazon today)
 *                                   or 'outbound_buy_click' for a buy button
 *                                   that earns nothing (eBay searches). Called
 *                                   by site.js for clicks on those links.
 */
(function () {
  'use strict';

  var CTA_KEY = 'gt-cta';

  // Fire a gtag event, defensively. gtag may be missing (blocked/offline) — in
  // that case this is a silent no-op so callers never need to guard.
  function event(name, params) {
    if (!name) return;
    var payload = { page_path: location.pathname };
    if (params) {
      for (var k in params) {
        if (Object.prototype.hasOwnProperty.call(params, k)) payload[k] = params[k];
      }
    }
    try {
      if (typeof window.gtag === 'function') window.gtag('event', name, payload);
    } catch (e) {}
  }

  // CTA interaction memory (localStorage). We record which call-to-action
  // "families" a visitor has already acted on so we can adapt later pages:
  // someone who has downloaded sees the Support ask promoted, and vice-versa.
  function readCtaState() {
    try { return JSON.parse(localStorage.getItem(CTA_KEY)) || {}; }
    catch (e) { return {}; }
  }
  function rememberCta(family) {
    if (!family) return;
    try {
      var s = readCtaState();
      s[family] = true;
      localStorage.setItem(CTA_KEY, JSON.stringify(s));
    } catch (e) {}
  }
  function ctaFamily(id) {
    if (!id) return null;
    if (id === 'cta_try_download') return 'try';
    if (id.indexOf('cta_support_') === 0) return 'support';
    if (id.indexOf('cta_join_') === 0) return 'join';
    if (id.indexOf('cta_star_') === 0) return 'star';
    return null;
  }

  // Record a CTA click: remember its family (for adaptive ordering) and fire a
  // gtag event so we can measure whether these CTAs convert.
  function cta(id) {
    if (!id) return;
    rememberCta(ctaFamily(id));
    event('cta_click', { cta_id: id });
  }

  // Hardware buy links. Two events, so earnings questions have numbers behind
  // them: 'affiliate_click' for links marked rel="sponsored" (the Amazon
  // Associates links), and 'outbound_buy_click' for buy buttons that carry no
  // affiliate tag (eBay searches for out-of-production gear). Both send the
  // same parameters: which merchant, which product (the Amazon ASIN, or
  // 'search' for a search-results link), where on the page the link sat, and
  // its text. Nothing about the visitor is sent, and the link's own URL is
  // never changed.
  function isSponsored(a) {
    return (' ' + (a.getAttribute('rel') || '').toLowerCase() + ' ').indexOf(' sponsored ') !== -1;
  }
  function isBuyLink(a) {
    if (!a || !a.getAttribute || !a.getAttribute('href')) return false;
    if (isSponsored(a)) return true;
    return !!(a.classList && a.classList.contains('btn--buy'));
  }
  function merchantOf(host) {
    host = (host || '').toLowerCase();
    if (/(^|\.)amazon\.[a-z.]+$/.test(host)) return 'amazon';
    if (/(^|\.)ebay\.[a-z.]+$/.test(host)) return 'ebay';
    return host.replace(/^www\./, '') || 'unknown';
  }
  function placementOf(a) {
    if (!a.closest) return 'inline';
    if (a.closest('.scanner-kit')) return 'starter_kit';
    if (a.closest('.pick-card')) return 'pick_card';
    if (a.closest('.ref-infobox')) return 'infobox';
    if (a.closest('table')) return 'table';
    if (a.classList && a.classList.contains('btn--buy')) return 'button';
    return 'inline';
  }
  function buyLink(a) {
    if (!isBuyLink(a)) return;
    var url;
    try { url = new URL(a.href, location.href); } catch (e) { return; }
    var asin = /\/(?:dp|gp\/product)\/([A-Z0-9]{10})(?:[/?]|$)/.exec(url.pathname);
    event(isSponsored(a) ? 'affiliate_click' : 'outbound_buy_click', {
      merchant: merchantOf(url.hostname),
      product_id: asin ? asin[1] : 'search',
      placement: placementOf(a),
      link_text: (a.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80)
    });
  }

  window.GTMetrics = {
    event: event,
    cta: cta,
    buyLink: buyLink,
    isBuyLink: isBuyLink,
    readCtaState: readCtaState
  };
})();
