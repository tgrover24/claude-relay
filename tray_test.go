package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDescribe(t *testing.T) {
	status := func(claude, codex string, off bool) *statusJSON {
		return &statusJSON{Mode: claude, ProxyOff: off, Codex: codexJSON{Mode: codex}}
	}
	for _, c := range []struct {
		s    *statusJSON
		icon trayIcon
		text string
	}{
		{nil, iconStopped, "Stopped"},
		{status("proxy", "proxy", false), iconProxy, "through the proxy"},
		{status("proxy", "direct", false), iconDirect, "Codex direct"},
		{status("direct", "proxy", false), iconDirect, "Claude direct"},
		{status("direct", "direct", false), iconDirect, "not reachable"},
		{status("direct", "direct", true), iconDirect, "switched off"},
	} {
		got := describe(c.s)
		if got.icon != c.icon || !strings.Contains(got.text, c.text) || got.running != (c.s != nil) {
			t.Errorf("%+v: got %+v", c.s, got)
		}
		if len("Claude relay\n"+got.text) > 127 {
			t.Errorf("%q does not fit in a tooltip", got.text)
		}
	}
}

func TestKeeperStartsStopsAndRevives(t *testing.T) {
	r := newTestRelay(t, "http://127.0.0.1:1")
	up := false
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, in *http.Request) {
		if !up {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		r.ServeHTTP(w, in)
	}))
	defer front.Close()
	r.quit = func() { up = false }
	launches := 0
	k := &keeper{client: newTrayClient(strings.TrimPrefix(front.URL, "http://")), wanted: true,
		launch: func() error { launches++; up = true; return nil }}
	now := time.Now()
	if k.poll(now); launches != 1 {
		t.Fatalf("%d launches at the start, want 1", launches)
	}
	if k.poll(now) == nil {
		t.Fatal("the relay runs but was not seen")
	}

	up = false // it dies
	now = now.Add(time.Minute)
	if k.poll(now); launches != 1 {
		t.Fatal("restarted after a single missed answer")
	}
	if k.poll(now); launches != 2 {
		t.Fatalf("%d launches after it died, want 2", launches)
	}

	if err := k.stop(); err != nil || up {
		t.Fatalf("stop: %v, still up %v", err, up)
	}
	for range 5 {
		now = now.Add(time.Hour)
		k.poll(now)
	}
	if launches != 2 {
		t.Fatal("a relay stopped on purpose was started again")
	}

	// One that cannot start is tried less and less often.
	k.launch = func() error { launches++; return nil }
	k.start(now)
	for range 60 {
		now = now.Add(time.Second)
		k.poll(now)
	}
	if got := launches - 2; got < 3 || got > 4 {
		t.Fatalf("%d starts in a minute, want 3 or 4", got)
	}
}

func TestStopRefusesOtherWebsites(t *testing.T) {
	r := newTestRelay(t, "http://127.0.0.1:1")
	r.quit = func() { t.Error("stopped") }
	req := httptest.NewRequest(http.MethodPost, "/relay/stop", nil)
	req.Host = "127.0.0.1:8318"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/relay/stop", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: got %d", rec.Code)
	}
}

func TestIconFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.ico")
	if err := writeIconFile(path); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for i := range int(binary.LittleEndian.Uint16(data[4:])) {
		entry := data[6+16*i:]
		size, offset := binary.LittleEndian.Uint32(entry[8:]), binary.LittleEndian.Uint32(entry[12:])
		img, err := png.Decode(bytes.NewReader(data[offset : offset+size]))
		if err != nil || byte(img.Bounds().Dx()) != entry[0] {
			t.Fatalf("image %d: %v", i, err)
		}
	}
}
