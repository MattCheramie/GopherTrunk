// Where this console is mounted (issue #1472).
//
// The same bundle is served by the daemon at "/", or by a reverse proxy
// under a path prefix ("/sdr-scanner/1/"), and the daemon's API then lives
// under that same prefix. Nothing in the console may assume the origin root.
//
// The mount is the directory the browser resolved the page's own relative
// asset URLs against: index.html loads "./assets/…", and a page whose assets
// did not resolve is not running this code. So the mount is plain URL
// resolution of "./" against the document:
//
//   https://host/                           -> /
//   https://host/sdr-scanner/1/             -> /sdr-scanner/1/
//   https://host/sdr-scanner/1/index.html   -> /sdr-scanner/1/
//   https://host/scanner                    -> /
//
// The last line is why a final segment without a trailing slash is NOT taken
// as a directory: the daemon answers an unknown path with index.html, whose
// assets then load from /assets/…, so that page is mounted at "/". A bundle
// really served from /sdr-scanner/1/ cannot load from "/sdr-scanner/1" (its
// assets would be looked up in /sdr-scanner/assets/…); the web server or the
// proxy redirects to the slash form first.

// pageHref is the URL relative references in the page resolve against. It
// follows a <base href> if a proxy injected one.
function pageHref(): string | null {
  if (typeof document !== "undefined" && document.baseURI) return document.baseURI;
  if (typeof window !== "undefined") return window.location.href;
  return null;
}

function mountURL(href?: string): URL | null {
  const h = href ?? pageHref();
  if (!h) return null;
  try {
    const u = new URL("./", h);
    // A file:// bundle (or anything else that is not a web server) has no
    // mount: it talks to whichever daemon the Connect screen names.
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    return u;
  } catch {
    return null;
  }
}

/** The directory the console is served from, always ending in "/".
 *  "/" at the origin root and for a page that is not served over http(s). */
export function mountPath(href?: string): string {
  return mountURL(href)?.pathname || "/";
}

/** mountPath without its trailing slash: "" at the origin root,
 *  "/sdr-scanner/1" under a prefix. Prepend it to a path that starts with
 *  "/" to get a same-origin path under the mount. */
export function mountRoot(href?: string): string {
  return mountPath(href).replace(/\/+$/, "");
}

/** The address of "this device's" daemon as the Connect screen offers it:
 *  origin plus mount, no trailing slash ("https://host/sdr-scanner/1").
 *  "" when the page is not served over http(s). */
export function detectedBaseURL(href?: string): string {
  const u = mountURL(href);
  if (!u) return "";
  return u.origin + u.pathname.replace(/\/+$/, "");
}

/** A same-origin path under the mount, for links to things served beside
 *  this console (the sibling consoles at /config/, /siglab/, …). */
export function underMount(path: string, href?: string): string {
  return mountRoot(href) + (path.startsWith("/") ? path : `/${path}`);
}
