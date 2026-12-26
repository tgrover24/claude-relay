package main

// Which Claude account is in use. The relay asks the proxy's /v1/reset-aware/status on every
// health check, shows the answer at http://127.0.0.1:8318/, and raises a desktop notification
// when the account answering requests changes or the relay falls back to the claude.ai login.
//
// The relay is a separate, dependency-free module, so it uses the standard encoding/json.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// proxyStatus mirrors the proxy's /v1/reset-aware/status answer. Codex is present when the
// proxy has Codex accounts (proxy builds from 2026-12-19 on).
type proxyStatus struct {
	LastServed *proxyServed    `json:"last_served"`
	Next       string          `json:"next"`
	NextReason string          `json:"next_reason"`
	Accounts   []proxyAccount  `json:"accounts"`
	Codex      *proxyCodexInfo `json:"codex,omitempty"`
}

type proxyServed struct {
	ID    string    `json:"id"`
	Model string    `json:"model"`
	At    time.Time `json:"at"`
}

// proxyCodexInfo lists the proxy's Codex accounts. They take turns, so there is no next pick.
type proxyCodexInfo struct {
	LastServed *proxyServed   `json:"last_served"`
	Accounts   []proxyAccount `json:"accounts"`
}

type proxyAccount struct {
	ID         string      `json:"id"`
	Email      string      `json:"email"`
	State      string      `json:"state"`
	Until      *time.Time  `json:"until"`
	ObservedAt *time.Time  `json:"observed_at"`
	FiveHour   proxyWindow `json:"five_hour"`
	Weekly     proxyWindow `json:"weekly"`
}

type proxyWindow struct {
	ResetsAt    *time.Time `json:"resets_at"`
	UsedPercent *float64   `json:"used_percent"`
}

// label names an account by its email, or its credential ID when the proxy does not know it.
func (s *proxyStatus) label(id string) string {
	if s == nil || id == "" {
		return ""
	}
	for _, a := range s.Accounts {
		if a.ID == id && a.Email != "" {
			return a.Email
		}
	}
	return strings.TrimSuffix(id, ".json")
}

// fetchAccounts reads the proxy's account status. A proxy without the endpoint (an older
// build, or another routing strategy) leaves the status empty with a short reason.
func (r *relay) fetchAccounts(cfg settings) (*proxyStatus, string) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.proxyURL+"/v1/reset-aware/status", nil)
	if err != nil {
		return nil, err.Error()
	}
	req.Header.Set("x-api-key", cfg.proxyKey)
	resp, err := r.tailnet.RoundTrip(req)
	if err != nil {
		return nil, "unreachable"
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, "the proxy does not report accounts (needs the reset-aware build and routing strategy)"
	default:
		return nil, fmt.Sprintf("account status answered %d", resp.StatusCode)
	}
	var status proxyStatus
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, "unreadable account status"
	}
	return &status, ""
}

// inUse describes what is answering Claude Code right now, in plain words.
func (r *relay) inUseLocked() string {
	switch {
	case r.cfg.proxyOff:
		return "this laptop's claude.ai login"
	case !r.claude.up:
		return "this laptop's claude.ai login (proxy not reachable)"
	case r.accounts == nil:
		return "the proxy (account unknown)"
	case r.accounts.LastServed != nil:
		return r.accounts.label(r.accounts.LastServed.ID)
	case r.accounts.Next != "":
		return r.accounts.label(r.accounts.Next) + " (next request)"
	default:
		return "the proxy (no Claude account ready)"
	}
}

// setAccounts stores a fresh account status and announces a change of the account that
// served the last request.
func (r *relay) setAccounts(status *proxyStatus, problem string) {
	r.mu.Lock()
	previous := r.servedID
	r.accounts, r.accountsProblem = status, problem
	served := ""
	if status != nil && status.LastServed != nil {
		served = status.LastServed.ID
	}
	if served != "" {
		r.servedID = served
	}
	label := status.label(served)
	reason := ""
	if status != nil && status.Next == served {
		reason = status.NextReason
	}
	r.mu.Unlock()

	if served == "" || served == previous {
		return
	}
	log.Printf("Claude requests now answered by %s", label)
	if previous == "" {
		// The first status after the relay starts is not a change.
		return
	}
	body := "Claude is now using this account."
	if reason != "" {
		body = "Chosen because " + reason + "."
	}
	r.notify("Claude: "+label, body)
}

func (r *relay) notify(title, body string) {
	r.mu.Lock()
	off := r.cfg.notifyOff
	r.mu.Unlock()
	if r.notifier != nil && !off {
		go r.notifier(title, body)
	}
}

// statusJSON is what the status page reads.
type statusJSON struct {
	Version         string       `json:"version"`
	Mode            string       `json:"mode"`
	ProxyOff        bool         `json:"proxy_off"` // by the switch on the page
	InUse           string       `json:"in_use"`
	Proxy           string       `json:"proxy"`
	ProxyProblem    string       `json:"proxy_problem,omitempty"`
	CheckedAt       time.Time    `json:"checked_at"`
	ViaProxy        int          `json:"via_proxy"`
	Direct          int          `json:"direct"`
	Fallbacks       int          `json:"fallbacks"`
	AccountsProblem string       `json:"accounts_problem,omitempty"`
	Accounts        *proxyStatus `json:"accounts,omitempty"`
	NextLabel       string       `json:"next_label,omitempty"`
	ServedLabel     string       `json:"served_label,omitempty"`
	Codex           codexJSON    `json:"codex"`
}

// codexJSON is where Codex turns go.
type codexJSON struct {
	Mode      string `json:"mode"`
	Problem   string `json:"problem,omitempty"`
	ViaProxy  int    `json:"via_proxy"`
	Direct    int    `json:"direct"`
	Fallbacks int    `json:"fallbacks"`
	// DirectOpen counts the sessions now connected straight to ChatGPT.
	DirectOpen int `json:"direct_open"`
	// ProxyOpen counts the sessions now connected through the proxy.
	ProxyOpen int `json:"proxy_open"`
}

func (r *relay) statusSnapshot() statusJSON {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := statusJSON{
		Version: version, Mode: "proxy", ProxyOff: r.cfg.proxyOff, InUse: r.inUseLocked(), Proxy: r.cfg.proxyURL,
		ProxyProblem: r.claude.reason, CheckedAt: r.checkedAt,
		ViaProxy: r.claude.toProxy, Direct: r.claude.toDirect, Fallbacks: r.claude.fallbacks,
		AccountsProblem: r.accountsProblem, Accounts: r.accounts,
		Codex: codexJSON{Mode: "proxy", Problem: r.codex.reason,
			ViaProxy: r.codex.toProxy, Direct: r.codex.toDirect, Fallbacks: r.codex.fallbacks, DirectOpen: r.codexDirectOpen, ProxyOpen: r.codexProxyOpen},
	}
	if !r.claude.up {
		out.Mode = "direct"
	}
	if !r.codex.up {
		out.Codex.Mode = "direct"
	}
	if r.accounts != nil {
		out.NextLabel = r.accounts.label(r.accounts.Next)
		if r.accounts.LastServed != nil {
			out.ServedLabel = r.accounts.label(r.accounts.LastServed.ID)
		}
	}
	return out
}

func (r *relay) statusJSON(w http.ResponseWriter, in *http.Request) {
	// An open status page asks every few seconds; keep what it shows fresh.
	r.mu.Lock()
	stale := time.Since(r.checkedAt) > 5*time.Second && in.URL.Query().Get("quiet") == ""
	r.mu.Unlock()
	if stale {
		select {
		case r.checkNow <- struct{}{}:
		default:
		}
	}
	r.writeStatus(w)
}

func (r *relay) writeStatus(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(r.statusSnapshot())
}

func (r *relay) statusPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, statusPageHTML)
}
