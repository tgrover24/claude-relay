package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const accountsWork = `{"last_served":{"id":"claude-work.json","model":"claude-opus-5-5","at":"2026-12-17T19:00:00Z"},
"next":"claude-work.json","next_reason":"its 5-hour window is running and ends Thu 03:10",
"accounts":[{"id":"claude-personal.json","email":"me@example.com","state":"ready","five_hour":{},"weekly":{}},
{"id":"claude-work.json","email":"me@work.example","state":"ready","five_hour":{"resets_at":"2026-12-18T08:10:00Z","used_percent":40},"weekly":{}}]}`

const accountsPersonal = `{"last_served":{"id":"claude-personal.json","at":"2026-12-17T19:05:00Z"},
"next":"claude-personal.json","next_reason":"starting a new 5-hour window",
"accounts":[{"id":"claude-personal.json","email":"me@example.com","state":"ready","five_hour":{},"weekly":{}},
{"id":"claude-work.json","email":"me@work.example","state":"cooling down","five_hour":{},"weekly":{}}]}`

// appendSetting adds one line to the relay's settings file.
func appendSetting(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func TestRelayAnnouncesAccountChanges(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	proxy.accounts = accountsWork
	r := newTestRelay(t, proxy.URL)
	got := make(chan string, 4)
	r.notifier = func(title, body string) { got <- title + " | " + body }

	r.check()
	if s := r.statusSnapshot(); s.InUse != "me@work.example" || s.NextLabel != "me@work.example" {
		t.Fatalf("in use = %q, next = %q, want the work account", s.InUse, s.NextLabel)
	}
	select {
	case note := <-got:
		t.Fatalf("first status after start should not notify, got %q", note)
	default:
	}

	proxy.accounts = accountsPersonal
	r.check()
	if note := <-got; !strings.Contains(note, "me@example.com") || !strings.Contains(note, "new 5-hour window") {
		t.Fatalf("notification = %q, want the personal account and its reason", note)
	}

	// The proxy going away notifies too, and the page then names the claude.ai login.
	proxy.Close()
	r.check()
	if note := <-got; !strings.Contains(note, "this laptop") {
		t.Fatalf("notification = %q, want the fallback to the claude.ai login", note)
	}
	if s := r.statusSnapshot(); s.Mode != "direct" || !strings.Contains(s.InUse, "claude.ai login") || s.Accounts != nil {
		t.Fatalf("status after the proxy went away = %+v", s)
	}
}

func TestRelayNotifyOffIsQuiet(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	proxy.accounts = accountsWork
	r := newTestRelay(t, proxy.URL)
	if err := appendSetting(r.settingsPath, "RELAY_NOTIFY=off"); err != nil {
		t.Fatal(err)
	}
	called := make(chan struct{}, 4)
	r.notifier = func(string, string) { called <- struct{}{} }
	r.check()
	proxy.accounts = accountsPersonal
	r.check()
	proxy.Close()
	r.check()
	select {
	case <-called:
		t.Fatalf("notified with RELAY_NOTIFY=off")
	default:
	}
}

func TestRelayWithoutAccountEndpointStillRelays(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	r := newTestRelay(t, proxy.URL)
	r.check()
	s := r.statusSnapshot()
	if s.Mode != "proxy" || s.Accounts != nil || !strings.Contains(s.AccountsProblem, "does not report accounts") {
		t.Fatalf("status = %+v, want proxy mode with an explanation", s)
	}
	if code, body := do(t, r, "/v1/messages"); code != http.StatusOK || body != "proxy" {
		t.Fatalf("message went to %q (%d), want the proxy", body, code)
	}
}

func TestRelayServesStatusPage(t *testing.T) {
	proxy := newUpstream(t, "proxy", http.StatusOK)
	proxy.accounts = accountsWork
	r := newTestRelay(t, proxy.URL)
	r.check()
	for path, want := range map[string]string{
		"/":                  "<title>Claude account</title>",
		"/relay/status.json": `"in_use":"me@work.example"`,
		"/relay/status":      "answering now: me@work.example",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("GET %s = %d %q, want %q", path, rec.Code, rec.Body.String(), want)
		}
	}
	if proxy.last != nil {
		t.Fatalf("status page requests reached the proxy as %s", proxy.last.URL.Path)
	}
}
