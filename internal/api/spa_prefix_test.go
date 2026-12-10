package api

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Issue #1472: the daemon behind a reverse proxy that serves it under a path
// prefix. The proxy strips the prefix, so the daemon sees the same paths as
// ever; what must not happen is the daemon sending the browser back to a path
// at the host root.

// prefixConsoles is a daemon with every sibling console this build can mount
// without a build tag (Crypto Lab needs -tags cryptolab).
func prefixConsoles(t *testing.T) (base string, names []string) {
	t.Helper()
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	base, teardown := mkServer(t, ServerOptions{
		Bus:       bus,
		WebAssets: fakeSPAFS(),
		Runtime:   fakeRuntime{},
		Siglab:    SiglabOptions{Enabled: true, Assets: auxSPAFS("siglab-root")},
		RFScope:   RFScopeOptions{Enabled: true, Assets: auxSPAFS("rfscope-root")},
		ConfigBuilder: ConfigBuilderOptions{
			Enabled:   true,
			ConfigDir: t.TempDir(),
			Assets: fstest.MapFS{
				"index.html": &fstest.MapFile{Data: []byte("<html>config-root</html>")},
			},
		},
	})
	t.Cleanup(teardown)
	return base, []string{"config", "siglab", "rfscope"}
}

// noFollow is a client that returns a redirect to the caller.
func noFollow() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// A console path without its trailing slash redirects with a RELATIVE
// Location. Resolved by the browser against the URL it asked for, that stays
// under a proxy prefix; an absolute "/config/" would leave it.
func TestConsoleDirRedirectIsRelative(t *testing.T) {
	base, names := prefixConsoles(t)
	for _, name := range names {
		resp, err := noFollow().Get(base + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently {
			t.Fatalf("GET /%s: status %d, want 301", name, resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		if loc != name+"/" {
			t.Errorf("GET /%s: Location %q, want the relative %q", name, loc, name+"/")
		}
		ref, err := url.Parse(loc)
		if err != nil {
			t.Fatalf("Location %q: %v", loc, err)
		}
		for asked, want := range map[string]string{
			"http://host:8080/" + name:           "http://host:8080/" + name + "/",
			"https://host/sdr-scanner/1/" + name: "https://host/sdr-scanner/1/" + name + "/",
		} {
			u, _ := url.Parse(asked)
			if got := u.ResolveReference(ref).String(); got != want {
				t.Errorf("asked %s, Location %q resolves to %s, want %s", asked, loc, got, want)
			}
		}
	}
}

// The whole daemon behind a prefix-stripping reverse proxy, as nginx's
// `location /sdr-scanner/1/ { proxy_pass http://daemon/; }` sets it up: every
// console, its assets and the API answer under the prefix, and following the
// no-slash redirect never leaves it. The proxy here does NOT rewrite Location
// headers, so this fails if the daemon redirects to an absolute path.
func TestDaemonBehindPrefixStrippingProxy(t *testing.T) {
	base, names := prefixConsoles(t)
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "/sdr-scanner/1"
	rp := httputil.NewSingleHostReverseProxy(upstream)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			// Anything outside the prefix belongs to some other site on
			// the same host.
			http.Error(w, "outside the proxied prefix: "+r.URL.Path, http.StatusTeapot)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		r2.URL.RawPath = ""
		rp.ServeHTTP(w, r2)
	}))
	defer proxy.Close()

	get := func(path string) (int, string, string) {
		t.Helper()
		resp, err := http.Get(proxy.URL + path) // follows redirects
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		return resp.StatusCode, resp.Request.URL.Path, string(buf[:n])
	}

	if status, _, body := get(prefix + "/"); status != 200 || !strings.Contains(body, "spa-root") {
		t.Errorf("main console under the prefix: status %d body %q", status, body)
	}
	if status, _, _ := get(prefix + "/api/v1/runtime"); status != 200 {
		t.Errorf("API under the prefix: status %d, want 200", status)
	}
	for _, name := range names {
		marker := name + "-root"
		if status, _, body := get(prefix + "/" + name + "/"); status != 200 || !strings.Contains(body, marker) {
			t.Errorf("/%s/ under the prefix: status %d body %q", name, status, body)
		}
		// Without the trailing slash: the daemon's redirect must land on
		// the console under the prefix, not at the host root.
		status, final, body := get(prefix + "/" + name)
		if status != 200 || final != prefix+"/"+name+"/" || !strings.Contains(body, marker) {
			t.Errorf("/%s under the prefix: status %d, ended at %s, body %q; want 200 at %s",
				name, status, final, body, prefix+"/"+name+"/")
		}
	}
}
