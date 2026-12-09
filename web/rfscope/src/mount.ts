// Where the server behind this console is rooted (issue #1472).
//
// This file is the same in web/configbuilder, web/siglab, web/rfscope and
// web/cryptolab; web/consoles_sync_test.go fails when the copies differ.
//
// A sibling console is served in two ways, and either may sit behind a
// reverse proxy under a path prefix:
//
//   - by the daemon, one directory below its root: /config/, /siglab/,
//     /rfscope/, /cryptolab/ (https://host/sdr-scanner/1/config/ behind a
//     proxy);
//   - alone, by `gophertrunk config serve` / `gophertrunk siglab serve`, at
//     the root of that server;
//   - as static files from the release bundle (gophertrunk-web/), one folder
//     below the main console, with /api/ proxied to the daemon beside it. The
//     folder has the daemon's name for the console except the config
//     builder's, which is configbuilder/ (BUNDLE_DIR).
//
// The API (/api/v1/…) and the other consoles hang off the server's root, so
// every path the console uses is taken under daemonRoot, never the origin
// root.
//
// The console's own directory is the one the browser resolved the page's
// relative asset URLs against ("./assets/…" in index.html): plain URL
// resolution of "./" against the document. If that directory is named after
// this console, the server's root is its parent; otherwise the console is
// being served alone and its directory is the root.
//
// What this cannot tell apart: a console served ALONE under a prefix that
// ends in its own name (a standalone `config serve` proxied at
// https://host/config/ or https://host/configbuilder/) looks exactly like the
// daemon's /config/ at the origin root, and is read as that. Proxy a
// standalone console under any other prefix, or proxy /api/ beside it.

// The console's folder in the static release bundle, where it is not the
// directory the daemon serves it under.
const BUNDLE_DIR: Record<string, string | undefined> = { config: "configbuilder" };

function pageHref(): string | null {
  if (typeof document !== "undefined" && document.baseURI) return document.baseURI;
  if (typeof window !== "undefined") return window.location.href;
  return null;
}

/** The directory this console is served from, always ending in "/".
 *  "/" for a page that is not served over http(s). */
export function pageDir(href?: string): string {
  const h = href ?? pageHref();
  if (!h) return "/";
  try {
    const u = new URL("./", h);
    if (u.protocol !== "http:" && u.protocol !== "https:") return "/";
    return u.pathname || "/";
  } catch {
    return "/";
  }
}

/** The path of the server's root, without a trailing slash: "" at the origin
 *  root, "/sdr-scanner/1" behind a prefix. `self` is the directory the daemon
 *  serves this console under ("config", "siglab", "rfscope", "cryptolab"). */
export function daemonRoot(self: string, href?: string): string {
  const dir = pageDir(href);
  for (const name of [self, BUNDLE_DIR[self]]) {
    const own = `/${name}/`;
    if (name && dir.endsWith(own)) {
      return dir.slice(0, dir.length - own.length).replace(/\/+$/, "");
    }
  }
  return dir.replace(/\/+$/, "");
}

/** A path on the server (starting with "/") as a same-origin path under its
 *  root: daemonPath("config", "/api/v1/runtime") is "/api/v1/runtime" at the
 *  origin root and "/sdr-scanner/1/api/v1/runtime" behind that prefix. */
export function daemonPath(self: string, path: string, href?: string): string {
  return daemonRoot(self, href) + (path.startsWith("/") ? path : `/${path}`);
}
