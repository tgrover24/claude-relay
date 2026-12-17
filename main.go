// claude-relay runs on a laptop and gives Claude Code (T3 Code, the CLI, IDE extensions) one
// local address that always answers. Point ~/.claude/settings.json at it with only
// ANTHROPIC_BASE_URL (no ANTHROPIC_AUTH_TOKEN), so Claude Code keeps its claude.ai login.
//
// For each request:
//   - Message requests (/v1/messages...) go to your CLIProxyAPI proxy while it is healthy,
//     with the proxy key in place of the login token.
//   - When the proxy cannot be reached (or answers 502/503/504, as Tailscale Serve does when
//     the proxy behind it is down), the same request goes straight to api.anthropic.com,
//     unchanged, so it runs on this laptop's own claude.ai login.
//   - Everything else (account and other endpoints) always goes to api.anthropic.com.
//
// Settings are read from ~/.cliproxy (CLIPROXY_URL, CLIPROXY_KEY, optional RELAY_LISTEN and
// RELAY_NOTIFY=off) and re-read on every health check, so edits apply without a restart.
//
// http://127.0.0.1:8318/ shows which Claude account is answering (see accounts.go).
package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultListen   = "127.0.0.1:8318"
	anthropicAPI    = "https://api.anthropic.com"
	checkInterval   = 20 * time.Second
	checkTimeout    = 4 * time.Second
	dialTimeout     = 4 * time.Second
	maxRequestBytes = 64 << 20
)

// version is set at build time.
var version = "dev"

type settings struct {
	proxyURL  string
	proxyKey  string
	listen    string
	notifyOff bool
}

func readSettings(path string) settings {
	s := settings{listen: defaultListen}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(name) {
		case "CLIPROXY_URL":
			s.proxyURL = strings.TrimRight(value, "/")
		case "CLIPROXY_KEY":
			s.proxyKey = value
		case "RELAY_LISTEN":
			if value != "" {
				s.listen = value
			}
		case "RELAY_NOTIFY":
			s.notifyOff = strings.EqualFold(value, "off") || value == "0" || strings.EqualFold(value, "false")
		}
	}
	return s
}

type relay struct {
	settingsPath string
	directBase   string
	direct       *http.Transport
	tailnet      *http.Transport
	checkNow     chan struct{}
	// notifier shows a desktop notification; nil shows none.
	notifier func(title, body string)

	mu              sync.Mutex
	cfg             settings
	up              bool
	reason          string
	checkedAt       time.Time
	toProxy         int
	toDirect        int
	fallbacks       int
	accounts        *proxyStatus
	accountsProblem string
	servedID        string
}

func newTransport(useEnvProxy bool) *http.Transport {
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		IdleConnTimeout:     90 * time.Second,
	}
	if useEnvProxy {
		// A corporate HTTPS_PROXY applies to api.anthropic.com, never to the tailnet.
		t.Proxy = http.ProxyFromEnvironment
	}
	return t
}

func (r *relay) snapshot() (settings, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg, r.up
}

func (r *relay) setState(up bool, reason string) {
	r.mu.Lock()
	first := r.checkedAt.IsZero()
	changed := up != r.up || first
	r.up = up
	r.reason = reason
	r.checkedAt = time.Now()
	url := r.cfg.proxyURL
	if !up {
		r.accounts, r.accountsProblem = nil, ""
	}
	r.mu.Unlock()
	if !changed {
		return
	}
	if up {
		log.Printf("proxy %s is up: sending messages through it", url)
	} else {
		log.Printf("proxy %s is down (%s): sending messages straight to Anthropic", url, reason)
	}
	if first {
		return
	}
	if up {
		r.notify("Claude: back on the proxy", "Requests go through the shared accounts again.")
	} else {
		r.notify("Claude: using this laptop's login", "The proxy is not reachable ("+reason+"), so requests use your claude.ai login.")
	}
}

// check asks the proxy for its model list. Healthy means it answers 200 and lists at least one
// Claude model, which it only does while a Claude account is signed in.
func (r *relay) check() {
	cfg := readSettings(r.settingsPath)
	r.mu.Lock()
	r.cfg.proxyURL, r.cfg.proxyKey, r.cfg.notifyOff = cfg.proxyURL, cfg.proxyKey, cfg.notifyOff
	r.mu.Unlock()
	if cfg.proxyURL == "" || cfg.proxyKey == "" {
		r.setState(false, "CLIPROXY_URL or CLIPROXY_KEY missing in "+r.settingsPath)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.proxyURL+"/v1/models", nil)
	if err != nil {
		r.setState(false, err.Error())
		return
	}
	req.Header.Set("x-api-key", cfg.proxyKey)
	resp, err := r.tailnet.RoundTrip(req)
	if err != nil {
		r.setState(false, "unreachable")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case resp.StatusCode != http.StatusOK:
		r.setState(false, fmt.Sprintf("answered %d", resp.StatusCode))
	case !bytes.Contains(body, []byte(`"claude-`)):
		r.setState(false, "no Claude account signed in")
	default:
		r.setState(true, "")
		r.setAccounts(r.fetchAccounts(cfg))
	}
}

func (r *relay) watch() {
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		r.check()
		select {
		case <-ticker.C:
		case <-r.checkNow:
		}
	}
}

var hopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		dst[name] = append([]string(nil), values...)
	}
	for _, name := range hopHeaders {
		dst.Del(name)
	}
}

func (r *relay) send(in *http.Request, body []byte, base string, viaProxy bool, key string) (*http.Response, error) {
	out, err := http.NewRequestWithContext(in.Context(), in.Method, base+in.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	copyHeaders(out.Header, in.Header)
	out.ContentLength = int64(len(body))
	if viaProxy {
		out.Header.Del("X-Api-Key")
		out.Header.Set("Authorization", "Bearer "+key)
		return r.tailnet.RoundTrip(out)
	}
	return r.direct.RoundTrip(out)
}

func (r *relay) ServeHTTP(w http.ResponseWriter, in *http.Request) {
	switch {
	case in.URL.Path == "/relay/status":
		r.status(w)
		return
	case in.URL.Path == "/relay/status.json":
		r.statusJSON(w)
		return
	case in.Method == http.MethodGet && (in.URL.Path == "/" || in.URL.Path == "/relay"):
		r.statusPage(w)
		return
	}
	body, err := io.ReadAll(io.LimitReader(in.Body, maxRequestBytes+1))
	if err != nil {
		http.Error(w, "claude-relay: reading request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) > maxRequestBytes {
		http.Error(w, "claude-relay: request too large", http.StatusRequestEntityTooLarge)
		return
	}

	cfg, up := r.snapshot()
	if up && strings.HasPrefix(in.URL.Path, "/v1/messages") {
		resp, errProxy := r.send(in, body, cfg.proxyURL, true, cfg.proxyKey)
		if errProxy == nil && resp.StatusCode != http.StatusBadGateway &&
			resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
			r.count(true, false)
			stream(w, resp)
			return
		}
		if errors.Is(errProxy, context.Canceled) {
			return
		}
		reason := "unreachable"
		if resp != nil {
			reason = fmt.Sprintf("answered %d", resp.StatusCode)
			_ = resp.Body.Close()
		}
		r.setState(false, reason)
		select {
		case r.checkNow <- struct{}{}:
		default:
		}
		r.count(false, true)
	} else {
		r.count(false, false)
	}

	resp, err := r.send(in, body, r.directBase, false, "")
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			http.Error(w, "claude-relay: api.anthropic.com unreachable: "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	stream(w, resp)
}

func (r *relay) count(proxy, fallback bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if proxy {
		r.toProxy++
		return
	}
	r.toDirect++
	if fallback {
		r.fallbacks++
	}
}

// stream copies the upstream response, flushing as data arrives so streamed replies (SSE)
// reach Claude Code without delay.
func stream(w http.ResponseWriter, resp *http.Response) {
	defer func() { _ = resp.Body.Close() }()
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, errWrite := w.Write(buf[:n]); errWrite != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *relay) status(w http.ResponseWriter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	mode := "proxy"
	if !r.up {
		mode = "direct (claude.ai login)"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "claude-relay %s\nmessages go to: %s\nproxy: %s\nanswering now: %s\n", version, mode, r.cfg.proxyURL, r.inUseLocked())
	if r.accounts != nil && r.accounts.Next != "" {
		fmt.Fprintf(w, "next request: %s (%s)\n", r.accounts.label(r.accounts.Next), r.accounts.NextReason)
	}
	if r.accountsProblem != "" {
		fmt.Fprintf(w, "accounts: %s\n", r.accountsProblem)
	}
	if r.reason != "" {
		fmt.Fprintf(w, "proxy problem: %s\n", r.reason)
	}
	fmt.Fprintf(w, "last check: %s\nrequests: %d via proxy, %d direct (%d of them fallbacks)\n",
		r.checkedAt.Format(time.DateTime), r.toProxy, r.toDirect, r.fallbacks)
}

func openLog() {
	dir, err := os.UserCacheDir()
	if err != nil {
		return
	}
	dir = filepath.Join(dir, "claude-relay")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	path := filepath.Join(dir, "relay.log")
	if info, errStat := os.Stat(path); errStat == nil && info.Size() > 1<<20 {
		_ = os.Rename(path, path+".old")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		log.SetOutput(f)
	}
}

func main() {
	home, _ := os.UserHomeDir()
	settingsPath := flag.String("config", filepath.Join(home, ".cliproxy"), "settings file")
	toStderr := flag.Bool("stderr", false, "log to stderr instead of the log file")
	flag.Parse()
	if !*toStderr {
		openLog()
	}

	r := &relay{
		settingsPath: *settingsPath,
		directBase:   anthropicAPI,
		direct:       newTransport(true),
		tailnet:      newTransport(false),
		checkNow:     make(chan struct{}, 1),
		notifier:     desktopNotify,
	}
	r.cfg = readSettings(*settingsPath)
	listen := r.cfg.listen
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Printf("cannot listen on %s (already running?): %v", listen, err)
		os.Exit(1)
	}
	log.Printf("claude-relay %s listening on http://%s, settings %s", version, listen, *settingsPath)
	r.check()
	go r.watch()
	server := &http.Server{Handler: r, ReadHeaderTimeout: 30 * time.Second}
	if errServe := server.Serve(ln); errServe != nil {
		log.Printf("stopped: %v", errServe)
		os.Exit(1)
	}
}
