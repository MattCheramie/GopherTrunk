// Paths the main console's service worker must NOT answer with its own
// index.html navigateFallback. Every daemon-mounted sibling console
// (Config Builder, Signal Lab, RF Scope, Crypto Lab) lives at a subpath under
// the service worker's scope. Without an entry here the SW shadows the
// new-tab navigation to that subpath with our own cached index.html; the main
// SPA then boots at a path React Router has no route for and the tab opens
// blank. The same goes for a download link into the API (a navigation to
// /api/v1/…/export must reach the daemon, not index.html). Keep this in sync
// with the external console links in src/nav/registry.ts (enforced by
// swDenylist.test.ts).
//
// The patterns are NOT anchored to the start of the path. Workbox tests them
// against the whole pathname, and the console may be served under a
// reverse-proxy prefix (#1472): the Config Builder is then at
// /sdr-scanner/1/config/, which `^/config/` never matched, so the siblings of
// a console behind such a proxy opened blank. (A service worker runs only on
// https or localhost, so a console behind a TLS proxy is where one is sure
// to be running.) The console's own navigations are to the mount directory
// plus a #/route, so no path of its own contains one of these segments. A
// mount whose prefix itself contains one (https://host/config/gt/) loses the
// navigation fallback; its mount directory is still a precached URL.
//
// configbuilder/ is the Config Builder's folder in the static release bundle
// (gophertrunk-web/), where the daemon's name for it is config/.
//
// A console's directory is matched with or without its trailing slash. The
// daemon answers /config with a redirect to config/, and a navigation the
// service worker takes for itself never reaches the daemon to be redirected:
// with the worker installed, /config showed the main console.
export const SW_NAVIGATE_FALLBACK_DENYLIST: RegExp[] = [
  /\/api\//,
  /\/metrics(?:[/?]|$)/,
  /\/config(?:[/?]|$)/,
  /\/configbuilder(?:[/?]|$)/,
  /\/siglab(?:[/?]|$)/,
  /\/rfscope(?:[/?]|$)/,
  /\/cryptolab(?:[/?]|$)/,
];
