package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const bothModels = `{"data":[{"id":"claude-haiku-5-5","owned_by":"anthropic"},{"id":"gpt-6-sol","owned_by":"openai"}]}`

// codexRelay is a relay whose proxy lists models, with fake Anthropic and ChatGPT behind it.
func codexRelay(t *testing.T, proxyStatus int, models string) (r *relay, proxy, anthropic, chatgpt *upstream) {
	t.Helper()
	proxy = newUpstream(t, "proxy", proxyStatus)
	proxy.models = models
	anthropic = newUpstream(t, "anthropic", http.StatusOK)
	chatgpt = newUpstream(t, "chatgpt", http.StatusOK)
	r = newTestRelay(t, proxy.URL)
	r.directBase, r.codexBase = anthropic.URL, chatgpt.URL
	r.check()
	return r, proxy, anthropic, chatgpt
}

func doCodex(t *testing.T, r *relay, method, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"gpt-6-sol"}`))
	req.Header.Set("Authorization", "Bearer chatgpt-login-token")
	req.Header.Set("ChatGPT-Account-Id", "acct-laptop")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestCodexTurnGoesToProxyWithProxyKey(t *testing.T) {
	r, proxy, _, _ := codexRelay(t, http.StatusOK, bothModels)
	code, body := doCodex(t, r, http.MethodPost, "/backend-api/codex/responses")
	if code != http.StatusOK || body != "proxy" {
		t.Fatalf("got %d %q, want 200 from the proxy", code, body)
	}
	if proxy.last.URL.Path != "/backend-api/codex/responses" {
		t.Fatalf("proxy path = %q, want the Codex path kept", proxy.last.URL.Path)
	}
	if got := proxy.last.Header.Get("Authorization"); got != "Bearer sk-cpa-test" {
		t.Fatalf("proxy Authorization = %q, want the proxy key", got)
	}
	if got := proxy.last.Header.Get("ChatGPT-Account-Id"); got != "" {
		t.Fatalf("proxy got the laptop's ChatGPT account id %q", got)
	}
	if code, body := doCodex(t, r, http.MethodPost, "/backend-api/codex/responses/compact"); code != http.StatusOK || body != "proxy" {
		t.Fatalf("compact: got %d %q, want the proxy", code, body)
	}
}

func TestCodexOtherEndpointsGoToChatGPT(t *testing.T) {
	r, proxy, _, chatgpt := codexRelay(t, http.StatusOK, bothModels)
	code, body := doCodex(t, r, http.MethodGet, "/backend-api/codex/models?client_version=1")
	if code != http.StatusOK || body != "chatgpt" {
		t.Fatalf("got %d %q, want the model list from ChatGPT", code, body)
	}
	if got := chatgpt.last.Header.Get("Authorization"); got != "Bearer chatgpt-login-token" {
		t.Fatalf("ChatGPT Authorization = %q, want the login token unchanged", got)
	}
	if proxy.last != nil {
		t.Fatalf("proxy received %s", proxy.last.URL.Path)
	}
}

func TestCodexWithoutCodexAccountOnProxyGoesToChatGPT(t *testing.T) {
	r, _, _, chatgpt := codexRelay(t, http.StatusOK, `{"data":[{"id":"claude-haiku-5-5","owned_by":"anthropic"}]}`)
	if code, body := doCodex(t, r, http.MethodPost, "/backend-api/codex/responses"); code != http.StatusOK || body != "chatgpt" {
		t.Fatalf("got %d %q, want ChatGPT when the proxy has no Codex account", code, body)
	}
	if got := chatgpt.last.Header.Get("ChatGPT-Account-Id"); got != "acct-laptop" {
		t.Fatalf("ChatGPT-Account-Id = %q, want it forwarded unchanged", got)
	}
	if code, body := do(t, r, "/v1/messages"); code != http.StatusOK || body != "proxy" {
		t.Fatalf("Claude: got %d %q, want the proxy still", code, body)
	}
}

func TestCodexBadGatewayFallsBackWithoutMovingClaude(t *testing.T) {
	r, proxy, _, chatgpt := codexRelay(t, http.StatusOK, bothModels)
	proxy.status = http.StatusBadGateway
	code, body := doCodex(t, r, http.MethodPost, "/backend-api/codex/responses")
	if code != http.StatusOK || body != "chatgpt" {
		t.Fatalf("got %d %q, want fallback to ChatGPT", code, body)
	}
	if chatgpt.body != `{"model":"gpt-6-sol"}` {
		t.Fatalf("ChatGPT body = %q, want the request replayed unchanged", chatgpt.body)
	}
	if _, up := r.snapshot(&r.codex); up {
		t.Fatal("Codex still marked up after the proxy failed it")
	}
	if _, up := r.snapshot(&r.claude); !up {
		t.Fatal("Claude marked down by a Codex failure")
	}
}

// wsUpstream accepts a WebSocket upgrade, sends its name, then echoes what it receives.
func wsUpstream(t *testing.T, name string) (*httptest.Server, *http.Header) {
	t.Helper()
	got := &http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, bothModels)
			return
		}
		if !isWebSocket(r.Header) {
			http.NotFound(w, r)
			return
		}
		*got = r.Header.Clone()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n" + name + "\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		_, _ = rw.WriteString("echo " + line)
		_ = rw.Flush()
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

// dialWS opens a WebSocket through the relay and returns the upstream's name and its echo.
func dialWS(t *testing.T, r *relay) (name, echo string) {
	t.Helper()
	front := httptest.NewServer(r)
	t.Cleanup(front.Close)
	conn, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "GET /backend-api/codex/responses HTTP/1.1\r\nHost: relay\r\n"+
		"Connection: Upgrade\r\nUpgrade: websocket\r\nAuthorization: Bearer chatgpt-login-token\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d, want 101", resp.StatusCode)
	}
	name, _ = br.ReadString('\n')
	_, _ = io.WriteString(conn, "ping\n")
	echo, _ = br.ReadString('\n')
	return strings.TrimSpace(name), strings.TrimSpace(echo)
}

func TestCodexWebSocketGoesToProxy(t *testing.T) {
	proxy, proxyGot := wsUpstream(t, "proxy")
	chatgpt, _ := wsUpstream(t, "chatgpt")
	r := newTestRelay(t, proxy.URL)
	r.codexBase = chatgpt.URL
	r.check()
	name, echo := dialWS(t, r)
	if name != "proxy" || echo != "echo ping" {
		t.Fatalf("got %q / %q, want the proxy and its echo", name, echo)
	}
	if got := proxyGot.Get("Authorization"); got != "Bearer sk-cpa-test" {
		t.Fatalf("proxy Authorization = %q, want the proxy key", got)
	}
}

func TestCodexWebSocketFallsBackToChatGPT(t *testing.T) {
	proxy, _ := wsUpstream(t, "proxy")
	chatgpt, chatgptGot := wsUpstream(t, "chatgpt")
	r := newTestRelay(t, proxy.URL)
	r.codexBase = chatgpt.URL
	r.check()
	proxy.Close() // the proxy disappears after it was seen healthy
	name, echo := dialWS(t, r)
	if name != "chatgpt" || echo != "echo ping" {
		t.Fatalf("got %q / %q, want ChatGPT and its echo", name, echo)
	}
	if got := chatgptGot.Get("Authorization"); got != "Bearer chatgpt-login-token" {
		t.Fatalf("ChatGPT Authorization = %q, want the login token unchanged", got)
	}
}
