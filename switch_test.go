package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func postSwitch(r *relay, host, origin, body string) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/relay/proxy", strings.NewReader(body))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func TestSwitchSendsClaudeDirectAndBack(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	direct := newUpstream(t, "direct", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.directBase = direct.URL
	r.notifier = func(title, _ string) { t.Errorf("notified %q about the switch", title) }
	r.check()

	code, body := postSwitch(r, "127.0.0.1:8318", "http://127.0.0.1:8318", `{"on":false}`)
	if code != http.StatusOK || !strings.Contains(body, `"proxy_off":true`) {
		t.Fatalf("switch off: %d %s", code, body)
	}
	if strings.Contains(body, "not reachable") {
		t.Fatalf("a switched-off proxy is called unreachable: %s", body)
	}
	if _, got := do(t, r, "/v1/messages"); got != "direct" {
		t.Fatalf("request went to %q while switched off", got)
	}
	if got := direct.last.Header.Get("Authorization"); got != "Bearer claude-ai-login-token" {
		t.Fatalf("Authorization = %q, want the laptop's own login", got)
	}
	r.check()
	if _, got := do(t, r, "/v1/messages"); got != "direct" {
		t.Fatalf("a later check moved requests to %q", got)
	}
	// A relay that starts now reads the same file.
	if !readSettings(r.settingsPath).proxyOff {
		t.Fatal("the switch was not saved")
	}

	code, body = postSwitch(r, "localhost:8318", "http://localhost:8318", `{"on":true}`)
	if code != http.StatusOK || !strings.Contains(body, `"proxy_off":false`) {
		t.Fatalf("switch on: %d %s", code, body)
	}
	if _, got := do(t, r, "/v1/messages"); got != "proxy" {
		t.Fatalf("request went to %q after switching on", got)
	}
	time.Sleep(50 * time.Millisecond) // a notification would come from its own goroutine
}

func TestSwitchRefusesOtherWebsitesAndBadRequests(t *testing.T) {
	r := newTestRelay(t, "http://127.0.0.1:1")
	for _, c := range []struct {
		host, origin, body string
		want               int
	}{
		{"127.0.0.1:8318", "https://evil.example", `{"on":false}`, http.StatusForbidden},
		{"127.0.0.1:8318", "null", `{"on":false}`, http.StatusForbidden},
		{"127.0.0.1:8318", "http://127.0.0.1:9999", `{"on":false}`, http.StatusForbidden},
		{"evil.example:8318", "http://evil.example:8318", `{"on":false}`, http.StatusForbidden},
		{"127.0.0.1:8318", "http://127.0.0.1:8318", `{}`, http.StatusBadRequest},
		{"127.0.0.1:8318", "http://127.0.0.1:8318", `off`, http.StatusBadRequest},
	} {
		if code, _ := postSwitch(r, c.host, c.origin, c.body); code != c.want {
			t.Errorf("%+v: got %d", c, code)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/relay/proxy", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: got %d", rec.Code)
	}
	if readSettings(r.settingsPath).proxyOff {
		t.Error("a refused request switched the proxy off")
	}
}

func TestSaveProxySwitchKeepsOtherLines(t *testing.T) {
	path := t.TempDir() + "/cliproxy"
	const original = "# note = kept\r\nCLIPROXY_URL=https://p.example\r\nCLIPROXY_KEY=k=1"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, false, true} {
		if err := saveProxySwitch(path, on); err != nil {
			t.Fatal(err)
		}
		want := original + "\r\n"
		if !on {
			want += "RELAY_PROXY=off\r\n"
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Fatalf("on=%v: file is %q, want %q", on, got, want)
		}
	}
}

func TestSwitchMovesOpenCodexSessionOffProxyBetweenReplies(t *testing.T) {
	conns := make(chan net.Conn, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !isWebSocket(req.Header) {
			_, _ = io.WriteString(w, bothModels)
			return
		}
		if got := req.Header.Get("Sec-WebSocket-Extensions"); got != "" {
			t.Errorf("the proxy was offered %q, want no compression", got)
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		conns <- conn
	}))
	defer proxy.Close()
	r := newTestRelay(t, proxy.URL)
	r.check()
	front := httptest.NewServer(r)
	defer front.Close()
	codex, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = codex.Close() }()
	_, _ = io.WriteString(codex, "GET /backend-api/codex/responses HTTP/1.1\r\nHost: relay\r\nConnection: Upgrade\r\n"+
		"Upgrade: websocket\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	reader := bufio.NewReader(codex)
	if resp, errRead := http.ReadResponse(reader, nil); errRead != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, errRead)
	}
	upstream := <-conns
	defer func() { _ = upstream.Close() }()

	request := wsFrame(1, true, true, `{"type":"response.create"}`)
	_, _ = codex.Write(request)
	if _, err := io.ReadFull(upstream, make([]byte, len(request))); err != nil {
		t.Fatal(err)
	}
	// An outage seen by the health check is not a reason to end a working connection.
	r.setLane(&r.codex, false, "unreachable")
	if code, body := postSwitch(r, "127.0.0.1:8318", "", `{"on":false}`); code != http.StatusOK || !strings.Contains(body, `"proxy_open":1`) {
		t.Fatalf("switch off: %d %s", code, body)
	}
	_ = codex.SetReadDeadline(time.Now().Add(returnCheckInterval + 500*time.Millisecond))
	if b, err := reader.ReadByte(); err == nil {
		t.Fatalf("Codex got byte %#x in the middle of a reply", b)
	}
	completed := wsFrame(1, true, false, `{"type":"response.completed"}`)
	_, _ = upstream.Write(completed)
	expect(t, codex, reader, append(completed, goingAway...))
}
