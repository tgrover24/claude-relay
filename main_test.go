package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// upstream records the last request it received and answers with status and body.
type upstream struct {
	*httptest.Server
	last   *http.Request
	status int
	body   string
	// accounts answers /v1/reset-aware/status when set; otherwise that path is 404.
	accounts string
	// models answers /v1/models; by default it lists one Claude model and no OpenAI model.
	models string
}

func newUpstream(t *testing.T, name string, status int) *upstream {
	t.Helper()
	u := &upstream{status: status, models: `{"data":[{"id":"claude-haiku-5-5","owned_by":"anthropic"}]}`}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, u.models)
			return
		}
		if r.URL.Path == "/v1/reset-aware/status" {
			if u.accounts == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, u.accounts)
			return
		}
		u.last = r.Clone(r.Context())
		b, _ := io.ReadAll(r.Body)
		u.body = string(b)
		w.WriteHeader(u.status)
		_, _ = io.WriteString(w, name)
	}))
	t.Cleanup(u.Close)
	return u
}

func newTestRelay(t *testing.T, proxyURL string) *relay {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cliproxy")
	content := "CLIPROXY_URL=" + proxyURL + "/\nCLIPROXY_KEY=sk-cpa-test\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRelay(path)
	r.direct = newTransport(false)
	return r
}

func do(t *testing.T, r *relay, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"claude-haiku-5-5"}`))
	req.Header.Set("Authorization", "Bearer claude-ai-login-token")
	req.Header.Set("Anthropic-Beta", "oauth-2025-04-20,other-beta")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestHealthyProxyGetsMessagesWithProxyKey(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()

	code, body := do(t, r, "/v1/messages?beta=true")
	if code != http.StatusOK || body != "proxy" {
		t.Fatalf("got %d %q, want 200 from the proxy", code, body)
	}
	if got := proxy.last.Header.Get("Authorization"); got != "Bearer sk-cpa-test" {
		t.Fatalf("proxy Authorization = %q, want the proxy key", got)
	}
	if got := proxy.last.Header.Get("Anthropic-Beta"); got != "oauth-2025-04-20,other-beta" {
		t.Fatalf("proxy Anthropic-Beta = %q, want it forwarded verbatim", got)
	}
	if proxy.last.URL.RawQuery != "beta=true" || proxy.body != `{"model":"claude-haiku-5-5"}` {
		t.Fatalf("proxy got query %q body %q", proxy.last.URL.RawQuery, proxy.body)
	}
}

func TestUnreachableProxyFallsBackToLogin(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()
	proxy.Close() // the proxy disappears after it was seen healthy

	code, body := do(t, r, "/v1/messages")
	if code != http.StatusOK || body != "direct" {
		t.Fatalf("got %d %q, want 200 straight from Anthropic", code, body)
	}
	if got := direct.last.Header.Get("Authorization"); got != "Bearer claude-ai-login-token" {
		t.Fatalf("direct Authorization = %q, want the claude.ai login token unchanged", got)
	}
	if direct.body != `{"model":"claude-haiku-5-5"}` {
		t.Fatalf("direct body = %q, want the request replayed unchanged", direct.body)
	}
	if _, up := r.snapshot(&r.claude); up {
		t.Fatalf("proxy still marked up after it failed")
	}
}

func TestBadGatewayFromProxyFallsBack(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusBadGateway) // Tailscale Serve with the proxy down
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()

	if code, body := do(t, r, "/v1/messages"); code != http.StatusOK || body != "direct" {
		t.Fatalf("got %d %q, want fallback to Anthropic", code, body)
	}
}

func TestProxyRateLimitIsNotAFallback(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusTooManyRequests)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()

	if code, body := do(t, r, "/v1/messages"); code != http.StatusTooManyRequests || body != "proxy" {
		t.Fatalf("got %d %q, want the proxy's 429 passed through", code, body)
	}
}

func TestOtherEndpointsAlwaysGoDirect(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()

	if code, body := do(t, r, "/api/oauth/profile"); code != http.StatusOK || body != "direct" {
		t.Fatalf("got %d %q, want account endpoints sent to Anthropic", code, body)
	}
	if proxy.last != nil {
		t.Fatalf("proxy received %s", proxy.last.URL.Path)
	}
}

func TestMissingSettingsMeansDirect(t *testing.T) {
	direct := newUpstream(t, "direct", http.StatusOK)
	r := &relay{
		settingsPath: filepath.Join(t.TempDir(), "missing"),
		directBase:   direct.URL,
		direct:       newTransport(false),
		tailnet:      newTransport(false),
		checkNow:     make(chan struct{}, 1),
	}
	r.check()
	if code, body := do(t, r, "/v1/messages"); code != http.StatusOK || body != "direct" {
		t.Fatalf("got %d %q, want direct", code, body)
	}
}

func TestProxyRecoveryIsPickedUp(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusBadGateway)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.check()
	_, _ = do(t, r, "/v1/messages") // 502 marks the proxy down

	proxy.status = http.StatusOK // the proxy comes back
	r.check()                    // the next health check sees it
	if code, body := do(t, r, "/v1/messages"); code != http.StatusOK || body != "proxy" {
		t.Fatalf("got %d %q, want the proxy again after it recovered", code, body)
	}
}
