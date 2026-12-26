// claude-relay runs on a laptop and gives Claude Code (T3 Code, the CLI, IDE extensions) and the
// Codex CLI one local address that always answers. Point ~/.claude/settings.json at it with only
// ANTHROPIC_BASE_URL (no ANTHROPIC_AUTH_TOKEN), so Claude Code keeps its claude.ai login, and set
// openai_base_url = "http://127.0.0.1:8318/backend-api/codex" in ~/.codex/config.toml, so Codex
// keeps its ChatGPT login.
//
// For each request:
//   - Claude message requests (/v1/messages...) and Codex turns (POST
//     /backend-api/codex/responses and .../responses/compact) go to your CLIProxyAPI proxy while
//     it is healthy for them, with the proxy key in place of the login token.
//   - When the proxy cannot be reached (or answers 502/503/504, as Tailscale Serve does when
//     the proxy behind it is down), the same request goes straight to api.anthropic.com or
//     chatgpt.com, unchanged, so it runs on this laptop's own claude.ai or ChatGPT login.
//   - Everything else (account, model list and other endpoints) always goes straight there.
//
// Settings are read from ~/.cliproxy (CLIPROXY_URL, CLIPROXY_KEY, optional RELAY_LISTEN,
// RELAY_NOTIFY=off and RELAY_PROXY=off) and re-read on every health check, so edits apply
// without a restart. The switch on the status page sets RELAY_PROXY (see switch.go).
//
// With -tray it shows an icon by the clock instead, which starts, stops and watches the relay
// (see tray.go).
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
	chatgptAPI      = "https://chatgpt.com"
	codexPrefix     = "/backend-api/codex/"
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
	proxyOff  bool // everything goes direct, even when the proxy is up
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
			s.notifyOff = isOff(value)
		case "RELAY_PROXY":
			s.proxyOff = isOff(value)
		}
	}
	return s
}

func isOff(value string) bool {
	return strings.EqualFold(value, "off") || value == "0" || strings.EqualFold(value, "false")
}

// lane is one kind of client traffic (Claude or Codex): whether the proxy can take it now, and
// where its requests went.
type lane struct {
	name      string // "Claude" or "Codex"
	login     string // the laptop's own login it falls back to
	upstream  string // where direct requests go, in words
	checked   bool
	up        bool
	reason    string
	toProxy   int
	toDirect  int
	fallbacks int
}

type relay struct {
	settingsPath string
	directBase   string // Anthropic API, for Claude
	codexBase    string // ChatGPT, for Codex
	direct       *http.Transport
	tailnet      *http.Transport
	checkNow     chan struct{}
	// notifier shows a desktop notification; nil shows none.
	notifier func(title, body string)
	// quit ends the relay, after the current reply to POST /relay/stop.
	quit func()

	checkMu sync.Mutex // held for a whole check, and while the settings file is written; taken before mu

	mu              sync.Mutex
	cfg             settings
	claude          lane
	codex           lane
	checkedAt       time.Time
	accounts        *proxyStatus
	accountsProblem string
	servedID        string
	codexDirectOpen int // Codex WebSockets now open straight to ChatGPT
	codexProxyOpen  int // and through the proxy
}

func newRelay(settingsPath string) *relay {
	return &relay{
		settingsPath: settingsPath,
		directBase:   anthropicAPI,
		codexBase:    chatgptAPI,
		direct:       newTransport(true),
		tailnet:      newTransport(false),
		checkNow:     make(chan struct{}, 1),
		quit:         func() { time.AfterFunc(200*time.Millisecond, func() { os.Exit(0) }) },
		claude:       lane{name: "Claude", login: "claude.ai", upstream: "Anthropic"},
		codex:        lane{name: "Codex", login: "ChatGPT", upstream: "ChatGPT"},
	}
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

func (r *relay) snapshot(l *lane) (settings, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg, l.up
}

// setLane records whether the proxy can take a lane's requests and logs a change. It reports a
// change after the lane's first check, which is when a notification is due.
func (r *relay) setLane(l *lane, up bool, reason string) bool {
	r.mu.Lock()
	first := !l.checked
	changed := first || up != l.up
	l.checked, l.up, l.reason = true, up, reason
	r.checkedAt = time.Now()
	url := r.cfg.proxyURL
	if l == &r.claude && !up {
		r.accounts, r.accountsProblem = nil, ""
	}
	r.mu.Unlock()
	if changed {
		if up {
			log.Printf("proxy %s is up for %s: sending its requests through it", url, l.name)
		} else if reason == switchedOff {
			log.Printf("the proxy is switched off for %s: sending its requests straight to %s", l.name, l.upstream)
		} else {
			log.Printf("proxy %s is down for %s (%s): sending its requests straight to %s", url, l.name, reason, l.upstream)
		}
	}
	return changed && !first
}

// announce shows one notification for the lanes that changed: a single one when both moved
// the same way, as they do when Tailscale goes off or comes back.
func (r *relay) announce(claudeChanged, codexChanged bool) {
	r.mu.Lock()
	claude, codex := r.claude, r.codex
	r.mu.Unlock()
	if claudeChanged && codexChanged && claude.up == codex.up {
		if claude.up {
			r.notify("Claude and Codex: back on the proxy", "Requests go through the shared accounts again.")
		} else {
			r.notify("Claude and Codex: using this laptop's logins",
				"The proxy is not reachable ("+claude.reason+"), so requests use your claude.ai and ChatGPT logins.")
		}
		return
	}
	for _, l := range []struct {
		changed bool
		lane    lane
	}{{claudeChanged, claude}, {codexChanged, codex}} {
		if !l.changed {
			continue
		}
		if l.lane.up {
			r.notify(l.lane.name+": back on the proxy", "Requests go through the shared accounts again.")
		} else {
			r.notify(l.lane.name+": using this laptop's login",
				"The proxy cannot take them ("+l.lane.reason+"), so requests use your "+l.lane.login+" login.")
		}
	}
}

// probe asks the proxy for its model list. It can take Claude requests when it answers 200 and
// lists a Claude model, and Codex requests when it lists an OpenAI model; it lists those only
// while an account of that kind is signed in. An empty reason means the proxy can take them.
func (r *relay) probe(cfg settings) (claudeReason, codexReason string) {
	if cfg.proxyOff {
		return switchedOff, switchedOff
	}
	if cfg.proxyURL == "" || cfg.proxyKey == "" {
		why := "CLIPROXY_URL or CLIPROXY_KEY missing in " + r.settingsPath
		return why, why
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.proxyURL+"/v1/models", nil)
	if err != nil {
		return err.Error(), err.Error()
	}
	req.Header.Set("x-api-key", cfg.proxyKey)
	resp, err := r.tailnet.RoundTrip(req)
	if err != nil {
		return "unreachable", "unreachable"
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		why := fmt.Sprintf("answered %d", resp.StatusCode)
		return why, why
	}
	if !bytes.Contains(body, []byte(`"claude-`)) {
		claudeReason = "no Claude account signed in"
	}
	if !bytes.Contains(body, []byte(`"owned_by":"openai"`)) {
		codexReason = "no Codex account signed in"
	}
	return claudeReason, codexReason
}

func (r *relay) check() {
	r.checkMu.Lock()
	defer r.checkMu.Unlock()
	cfg := readSettings(r.settingsPath)
	r.mu.Lock()
	switched := r.cfg.proxyOff != cfg.proxyOff
	r.cfg.proxyURL, r.cfg.proxyKey, r.cfg.notifyOff, r.cfg.proxyOff = cfg.proxyURL, cfg.proxyKey, cfg.notifyOff, cfg.proxyOff
	r.mu.Unlock()
	claudeReason, codexReason := r.probe(cfg)
	claudeChanged := r.setLane(&r.claude, claudeReason == "", claudeReason)
	codexChanged := r.setLane(&r.codex, codexReason == "", codexReason)
	if !switched { // whoever used the switch knows
		r.announce(claudeChanged, codexChanged)
	}
	if claudeReason == "" || codexReason == "" {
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
		out.Header.Del("Chatgpt-Account-Id")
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
		r.statusJSON(w, in)
		return
	case in.URL.Path == "/relay/proxy":
		r.proxySwitch(w, in)
		return
	case in.URL.Path == "/relay/stop":
		r.stopRelay(w, in)
		return
	case in.Method == http.MethodGet && (in.URL.Path == "/" || in.URL.Path == "/relay"):
		r.statusPage(w)
		return
	case strings.HasPrefix(in.URL.Path, codexPrefix) && isWebSocket(in.Header):
		r.serveWebSocket(w, in)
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

	l, base, work := &r.claude, r.directBase, strings.HasPrefix(in.URL.Path, "/v1/messages")
	if strings.HasPrefix(in.URL.Path, codexPrefix) {
		l, base = &r.codex, r.codexBase
		work = in.Method == http.MethodPost &&
			(in.URL.Path == codexPrefix+"responses" || in.URL.Path == codexPrefix+"responses/compact")
	}
	cfg, up := r.snapshot(l)
	if up && work {
		resp, errProxy := r.send(in, body, cfg.proxyURL, true, cfg.proxyKey)
		if errProxy == nil && resp.StatusCode != http.StatusBadGateway &&
			resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
			r.count(l, true, false)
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
		if r.setLane(l, false, reason) {
			r.announce(l == &r.claude, l == &r.codex)
		}
		select {
		case r.checkNow <- struct{}{}:
		default:
		}
		r.count(l, false, true)
	} else {
		r.count(l, false, false)
	}

	resp, err := r.send(in, body, base, false, "")
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			http.Error(w, "claude-relay: "+base+" unreachable: "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	stream(w, resp)
}

func isWebSocket(h http.Header) bool {
	return strings.EqualFold(h.Get("Upgrade"), "websocket")
}

// serveWebSocket carries a Codex WebSocket (Codex's preferred way to run turns) to the proxy
// while it can take Codex requests, otherwise to chatgpt.com, with the same fallback rules as
// other requests. Once the upstream accepts, bytes are copied both ways until either side closes.
func (r *relay) serveWebSocket(w http.ResponseWriter, in *http.Request) {
	l := &r.codex
	cfg, up := r.snapshot(l)
	if up && in.URL.Path == codexPrefix+"responses" {
		resp, errProxy := r.dialWebSocket(in, cfg.proxyURL, true, cfg.proxyKey)
		if errProxy == nil && resp.StatusCode != http.StatusBadGateway &&
			resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
			r.count(l, true, false)
			r.carryCodex(w, resp, true)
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
		if r.setLane(l, false, reason) {
			r.announce(false, true)
		}
		select {
		case r.checkNow <- struct{}{}:
		default:
		}
		r.count(l, false, true)
	} else {
		r.count(l, false, false)
	}
	resp, err := r.dialWebSocket(in, r.codexBase, false, "")
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			http.Error(w, "claude-relay: "+r.codexBase+" unreachable: "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	if in.URL.Path == codexPrefix+"responses" {
		r.carryCodex(w, resp, false)
		return
	}
	relayWebSocket(w, resp)
}

func (r *relay) dialWebSocket(in *http.Request, base string, viaProxy bool, key string) (*http.Response, error) {
	out, err := http.NewRequestWithContext(in.Context(), http.MethodGet, base+in.URL.RequestURI(), nil)
	if err != nil {
		return nil, err
	}
	copyHeaders(out.Header, in.Header)
	out.Header.Set("Connection", "Upgrade")
	out.Header.Set("Upgrade", in.Header.Get("Upgrade"))
	// Without compression the relay can see where a reply ends (see codex_return.go).
	out.Header.Del("Sec-WebSocket-Extensions")
	if viaProxy {
		out.Header.Del("X-Api-Key")
		out.Header.Del("Chatgpt-Account-Id")
		out.Header.Set("Authorization", "Bearer "+key)
		return r.tailnet.RoundTrip(out)
	}
	return r.direct.RoundTrip(out)
}

// relayWebSocket answers the client with the upstream's reply. On 101 Switching Protocols it
// takes over the client connection and copies bytes both ways; anything else is passed on as a
// normal reply, so Codex sees the real error (and can fall back to HTTPS by itself).
func relayWebSocket(w http.ResponseWriter, resp *http.Response) {
	conn, client, upstream, ok := switchProtocols(w, resp)
	if !ok {
		return
	}
	defer func() { _ = upstream.Close() }()
	defer func() { _ = conn.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, client); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
}

// switchProtocols passes the upstream's reply on and, when it is a 101, takes over the client
// connection. The caller closes conn and upstream when ok; otherwise the reply is complete.
func switchProtocols(w http.ResponseWriter, resp *http.Response) (conn net.Conn, client io.Reader, upstream io.ReadWriteCloser, ok bool) {
	if resp.StatusCode != http.StatusSwitchingProtocols {
		stream(w, resp)
		return nil, nil, nil, false
	}
	upstream, okBody := resp.Body.(io.ReadWriteCloser)
	hijacker, okHijack := w.(http.Hijacker)
	if !okBody || !okHijack {
		_ = resp.Body.Close()
		http.Error(w, "claude-relay: cannot carry a WebSocket here", http.StatusBadGateway)
		return nil, nil, nil, false
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		return nil, nil, nil, false
	}
	_ = conn.SetDeadline(time.Time{})
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	_ = resp.Header.Write(rw)
	_, _ = rw.WriteString("\r\n")
	if rw.Flush() != nil {
		_ = conn.Close()
		_ = upstream.Close()
		return nil, nil, nil, false
	}
	return conn, rw.Reader, upstream, true
}

func (r *relay) count(l *lane, proxy, fallback bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if proxy {
		l.toProxy++
		return
	}
	l.toDirect++
	if fallback {
		l.fallbacks++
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
	if !r.claude.up {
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
	if r.claude.reason != "" {
		fmt.Fprintf(w, "proxy problem: %s\n", r.claude.reason)
	}
	fmt.Fprintf(w, "last check: %s\nrequests: %d via proxy, %d direct (%d of them fallbacks)\n",
		r.checkedAt.Format(time.DateTime), r.claude.toProxy, r.claude.toDirect, r.claude.fallbacks)
	codexMode := "proxy"
	if !r.codex.up {
		codexMode = "direct (ChatGPT login): " + r.codex.reason
	}
	fmt.Fprintf(w, "codex turns go to: %s\ncodex requests: %d via proxy, %d direct (%d of them fallbacks)\n",
		codexMode, r.codex.toProxy, r.codex.toDirect, r.codex.fallbacks)
	if r.codexDirectOpen > 0 {
		fmt.Fprintf(w, "codex sessions connected straight to ChatGPT: %d\n", r.codexDirectOpen)
	}
	if r.cfg.proxyOff && r.codexProxyOpen > 0 {
		fmt.Fprintf(w, "codex sessions still connected through the proxy: %d\n", r.codexProxyOpen)
	}
}

func openLog(name string) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return
	}
	dir = filepath.Join(dir, "claude-relay")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	path := filepath.Join(dir, name)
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
	tray := flag.Bool("tray", false, "show an icon by the clock that starts, stops and watches the relay (Windows)")
	iconFile := flag.String("write-icon", "", "save the program's icon as an .ico file, and exit")
	flag.Parse()
	if *iconFile != "" {
		if err := writeIconFile(*iconFile); err != nil {
			log.Fatal(err)
		}
		return
	}
	if !*toStderr {
		if *tray {
			openLog("tray.log")
		} else {
			openLog("relay.log")
		}
	}
	if *tray {
		os.Exit(runTray(*settingsPath))
	}

	r := newRelay(*settingsPath)
	r.notifier = desktopNotify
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
