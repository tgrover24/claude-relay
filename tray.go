package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// "claude-relay -tray" shows an icon by the clock that tells whether the relay runs, and starts
// and stops it. It is a process of its own, so it is still there while the relay is stopped. The
// Windows part is in tray_windows.go; this file is what it shows and does.

type trayIcon int

const (
	iconStopped trayIcon = iota
	iconProxy            // everything goes through the proxy
	iconDirect           // Claude or Codex uses the laptop's own login
)

// trayStatus is what the icon, its tooltip and its menu show.
type trayStatus struct {
	running  bool
	proxyOff bool
	icon     trayIcon
	text     string
}

func describe(s *statusJSON) trayStatus {
	if s == nil {
		return trayStatus{icon: iconStopped, text: "Stopped: Claude Code and Codex cannot connect"}
	}
	t := trayStatus{running: true, proxyOff: s.ProxyOff, icon: iconDirect}
	claude, codex := s.Mode == "proxy", s.Codex.Mode == "proxy"
	switch {
	case s.ProxyOff:
		t.text = "Running: direct, the proxy is switched off"
	case claude && codex:
		t.icon, t.text = iconProxy, "Running: through the proxy"
	case claude:
		t.text = "Running: Claude through the proxy, Codex direct"
	case codex:
		t.text = "Running: Codex through the proxy, Claude direct"
	default:
		t.text = "Running: direct, the proxy is not reachable"
	}
	return t
}

// trayClient talks to the relay on this laptop.
type trayClient struct {
	base string
	http *http.Client
}

func newTrayClient(listen string) *trayClient {
	host, port, err := net.SplitHostPort(listen)
	if err == nil && (host == "" || host == "0.0.0.0" || host == "::") {
		listen = net.JoinHostPort("127.0.0.1", port)
	}
	// Its own transport: a corporate HTTPS_PROXY has no business here.
	return &trayClient{base: "http://" + listen, http: &http.Client{Transport: &http.Transport{}, Timeout: 12 * time.Second}}
}

func (c *trayClient) do(method, path, body string) (*statusJSON, error) {
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the relay answered %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	s := &statusJSON{}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, err
	}
	if s.Version == "" {
		return nil, errors.New("something else answers at " + c.base)
	}
	return s, nil
}

// status does not make the relay check the proxy, as an open status page does.
func (c *trayClient) status() (*statusJSON, error) {
	return c.do(http.MethodGet, "/relay/status.json?quiet=1", "")
}

func (c *trayClient) setProxy(on bool) (*statusJSON, error) {
	return c.do(http.MethodPost, "/relay/proxy", fmt.Sprintf(`{"on":%t}`, on))
}

// keeper starts the relay, stops it, and starts it again if it died. One goroutine uses it.
type keeper struct {
	client *trayClient
	launch func() error
	wanted bool // the relay should run: nobody stopped it from the menu
	tries  int  // starts since it last answered
	next   time.Time
	misses int
}

// poll returns the relay's state, and starts it when it should run but does not.
func (k *keeper) poll(now time.Time) *statusJSON {
	s, err := k.client.status()
	if err == nil {
		k.wanted, k.tries, k.misses = true, 0, 0
		return s
	}
	k.misses++
	// Look twice before restarting: an update stops the relay for a moment too.
	if k.wanted && (k.misses >= 2 || k.tries == 0 && k.next.IsZero()) && !now.Before(k.next) {
		k.start(now)
	}
	return nil
}

func (k *keeper) start(now time.Time) {
	k.wanted = true
	k.tries++
	k.next = now.Add(min(time.Duration(k.tries)*10*time.Second, 5*time.Minute))
	log.Printf("starting the relay (try %d)", k.tries)
	if err := k.launch(); err != nil {
		log.Printf("cannot start the relay: %v", err)
	}
}

func (k *keeper) stop() error {
	k.wanted = false
	_, err := k.client.do(http.MethodPost, "/relay/stop", "")
	if err != nil {
		if _, errStatus := k.client.status(); errStatus != nil {
			return nil // it was not running
		}
		k.wanted = true
		return err
	}
	k.waitUntil(false)
	return nil
}

// waitUntil waits a few seconds for the relay to answer, or to stop answering.
func (k *keeper) waitUntil(running bool) *statusJSON {
	for range 40 {
		s, err := k.client.status()
		if (err == nil) == running {
			return s
		}
		time.Sleep(150 * time.Millisecond)
	}
	return nil
}

// stopRelay answers POST /relay/stop, then ends the relay.
func (r *relay) stopRelay(w http.ResponseWriter, in *http.Request) {
	if !r.allowPost(w, in) {
		return
	}
	log.Printf("stopped from the icon by the clock")
	r.writeStatus(w)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	r.quit()
}

// drawIcon draws a coloured disc with an arrow (running) or a cross (stopped), so the state does
// not depend on the colour alone.
func drawIcon(icon trayIcon, size int) *image.NRGBA {
	disc := map[trayIcon]color.NRGBA{
		iconProxy: {0x16, 0xa3, 0x4a, 255}, iconDirect: {0xd9, 0x77, 0x06, 255}, iconStopped: {0x6b, 0x72, 0x80, 255},
	}[icon]
	near := func(x, y, x1, y1, x2, y2, half float64) bool { // within half of a line segment
		dx, dy := x2-x1, y2-y1
		t := max(0, min(1, ((x-x1)*dx+(y-y1)*dy)/(dx*dx+dy*dy)))
		ex, ey := x-x1-t*dx, y-y1-t*dy
		return ex*ex+ey*ey <= half*half
	}
	const samples = 8
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for py := range size {
		for px := range size {
			inDisc, inMark := 0, 0
			for i := range samples * samples {
				x := (float64(px) + (float64(i%samples)+.5)/samples) / float64(size)
				y := (float64(py) + (float64(i/samples)+.5)/samples) / float64(size)
				if (x-.5)*(x-.5)+(y-.5)*(y-.5) > .49*.49 {
					continue
				}
				inDisc++
				mark := near(x, y, .24, .5, .74, .5, .065) || near(x, y, .54, .29, .75, .5, .065) || near(x, y, .54, .71, .75, .5, .065)
				if icon == iconStopped {
					mark = near(x, y, .33, .33, .67, .67, .07) || near(x, y, .67, .33, .33, .67, .07)
				}
				if mark {
					inMark++
				}
			}
			if inDisc == 0 {
				continue
			}
			mix := func(c uint8) uint8 { return uint8((int(c)*(inDisc-inMark) + 255*inMark) / inDisc) }
			img.SetNRGBA(px, py, color.NRGBA{mix(disc.R), mix(disc.G), mix(disc.B), uint8(255 * inDisc / (samples * samples))})
		}
	}
	return img
}

func iconPNG(icon trayIcon, size int) []byte {
	var b bytes.Buffer
	_ = png.Encode(&b, drawIcon(icon, size)) // writing to memory does not fail
	return b.Bytes()
}

// writeIconFile saves the icon for the shortcuts the installer makes.
func writeIconFile(path string) error {
	sizes := []int{16, 24, 32, 48, 256}
	var head, images bytes.Buffer
	_ = binary.Write(&head, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))})
	for _, size := range sizes {
		data := iconPNG(iconProxy, size)
		head.Write([]byte{byte(size), byte(size), 0, 0}) // 256 is written as 0
		_ = binary.Write(&head, binary.LittleEndian, []uint16{1, 32})
		_ = binary.Write(&head, binary.LittleEndian, []uint32{uint32(len(data)), uint32(6 + 16*len(sizes) + images.Len())})
		images.Write(data)
	}
	return os.WriteFile(path, append(head.Bytes(), images.Bytes()...), 0o644)
}
