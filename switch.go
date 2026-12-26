package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
)

// The status page has a switch that turns the proxy off, so that everything uses the laptop's
// own logins until it is turned on again. It is kept as RELAY_PROXY=off in the settings file, so
// it lasts through restarts and updates.

const switchedOff = "switched off"

// saveProxySwitch sets RELAY_PROXY in the settings file and leaves every other line as it is.
// It writes in place, so the file keeps its permissions.
func saveProxySwitch(path string, on bool) error {
	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	newline := "\n"
	if strings.Contains(string(content), "\r\n") {
		newline = "\r\n"
	}
	var out strings.Builder
	for _, line := range strings.SplitAfter(string(content), "\n") {
		name, _, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(name) == "RELAY_PROXY" {
			continue
		}
		out.WriteString(line)
	}
	if !on {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteString(newline)
		}
		out.WriteString("RELAY_PROXY=off" + newline)
	}
	return os.WriteFile(path, []byte(out.String()), 0o600)
}

// ownPage reports whether a request comes from the relay's own page, or from a program on this
// laptop. Any website can send requests to 127.0.0.1, so its Origin must be the relay, and the
// address must be a local one (a website can point its own name at 127.0.0.1).
func ownPage(in *http.Request, listen string) bool {
	host := in.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if in.Host != listen && host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	origin := in.Header.Get("Origin")
	return origin == "" || origin == "http://"+in.Host
}

// allowPost lets through only a POST from the relay's own page or a program on this laptop.
func (r *relay) allowPost(w http.ResponseWriter, in *http.Request) bool {
	if in.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "claude-relay: use POST", http.StatusMethodNotAllowed)
		return false
	}
	r.mu.Lock()
	listen := r.cfg.listen
	r.mu.Unlock()
	if !ownPage(in, listen) {
		http.Error(w, "claude-relay: only the relay's own page can do this", http.StatusForbidden)
		return false
	}
	return true
}

// proxySwitch answers POST /relay/proxy with {"on":true} or {"on":false}. The new state is in
// effect, and in the status it returns, by the time it answers.
func (r *relay) proxySwitch(w http.ResponseWriter, in *http.Request) {
	if !r.allowPost(w, in) {
		return
	}
	var want struct {
		On *bool `json:"on"`
	}
	if err := json.NewDecoder(io.LimitReader(in.Body, 1<<10)).Decode(&want); err != nil || want.On == nil {
		http.Error(w, `claude-relay: send {"on":true} or {"on":false}`, http.StatusBadRequest)
		return
	}
	r.checkMu.Lock()
	err := saveProxySwitch(r.settingsPath, *want.On)
	r.checkMu.Unlock()
	if err != nil {
		log.Printf("cannot save the proxy switch: %v", err)
		http.Error(w, "claude-relay: cannot save the switch: "+err.Error(), http.StatusInternalServerError)
		return
	}
	r.check()
	r.writeStatus(w)
}
