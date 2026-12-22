package main

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// Codex keeps one WebSocket open and runs every turn of a session over it. One that was opened
// while the proxy was away would stay on the laptop's own login long after the proxy is back.
// So the relay follows the messages on such a direct connection, and closes it once the proxy
// can take Codex again and no reply is under way. Codex then reconnects, through the proxy.
// It does the same the other way round when the proxy is switched off on the status page.

const (
	returnCheckInterval = time.Second
	closeLinger         = 2 * time.Second
)

// goingAway is an unmasked WebSocket close frame with status 1001 (going away).
var goingAway = []byte{0x88, 0x02, 0x03, 0xe9}

// wsParser follows one direction of an uncompressed WebSocket.
type wsParser struct {
	header    []byte // the frame header read so far
	remaining uint64 // payload bytes of the current frame still to come
	inPayload bool
	opcode    byte
	fin       bool
	mask      []byte // nil when the frame is not masked
	maskPos   int
	message   []byte
	inMessage bool
	broken    bool // not something this parser can follow
}

// atBoundary reports that no frame and no message is half-way through.
func (p *wsParser) atBoundary() bool {
	return !p.broken && len(p.header) == 0 && !p.inPayload && !p.inMessage
}

// feed takes the next bytes and calls onMessage with each complete text or binary message.
func (p *wsParser) feed(data []byte, onMessage func([]byte)) {
	for len(data) > 0 && !p.broken {
		if p.inPayload {
			n := len(data)
			if uint64(n) > p.remaining {
				n = int(p.remaining)
			}
			p.payload(data[:n])
			data = data[n:]
			p.remaining -= uint64(n)
			if p.remaining == 0 {
				p.endFrame(onMessage)
			}
			continue
		}
		p.header = append(p.header, data[0])
		data = data[1:]
		if p.parseHeader() && p.remaining == 0 {
			p.endFrame(onMessage)
		}
	}
}

// parseHeader starts the payload once the header is complete, and reports whether it was.
func (p *wsParser) parseHeader() bool {
	h := p.header
	if len(h) < 2 {
		return false
	}
	lengthBytes := 0
	switch h[1] & 0x7f {
	case 126:
		lengthBytes = 2
	case 127:
		lengthBytes = 8
	}
	masked := h[1]&0x80 != 0
	size := 2 + lengthBytes
	if masked {
		size += 4
	}
	if len(h) < size {
		return false
	}
	switch lengthBytes {
	case 0:
		p.remaining = uint64(h[1] & 0x7f)
	case 2:
		p.remaining = uint64(binary.BigEndian.Uint16(h[2:]))
	case 8:
		p.remaining = binary.BigEndian.Uint64(h[2:])
	}
	p.fin, p.opcode = h[0]&0x80 != 0, h[0]&0x0f
	if h[0]&0x70 != 0 { // compressed, or another extension
		p.broken = true
		return false
	}
	p.mask, p.maskPos = nil, 0
	if masked {
		p.mask = append([]byte(nil), h[size-4:size]...)
	}
	p.header = p.header[:0]
	p.inPayload = true
	if p.opcode < 8 {
		p.inMessage = true
	}
	return true
}

func (p *wsParser) payload(data []byte) {
	if p.opcode >= 8 { // ping, pong, close
		return
	}
	if len(p.message)+len(data) > maxRequestBytes {
		p.broken, p.message = true, nil
		return
	}
	start := len(p.message)
	p.message = append(p.message, data...)
	if p.mask != nil {
		for i := start; i < len(p.message); i++ {
			p.message[i] ^= p.mask[p.maskPos&3]
			p.maskPos++
		}
	}
}

func (p *wsParser) endFrame(onMessage func([]byte)) {
	p.inPayload = false
	if p.broken || p.opcode >= 8 || !p.fin {
		return
	}
	message := p.message
	p.message, p.inMessage = nil, false
	onMessage(message)
}

func messageType(message []byte) string {
	var m struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(message, &m)
	return m.Type
}

// codexSession is one Codex WebSocket, straight to ChatGPT or through the proxy.
type codexSession struct {
	client   net.Conn
	upstream io.ReadWriteCloser

	writeMu sync.Mutex // held while writing to client; taken before mu

	mu         sync.Mutex
	fromClient wsParser
	fromServer wsParser
	busy       bool // a request was sent and its reply has not finished
	closing    bool
}

// clientBytes notes bytes from Codex before they are sent on. It reports false when the
// connection is being closed: they must not be sent on, and Codex sends them again.
func (s *codexSession) clientBytes(data []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.fromClient.feed(data, func(message []byte) {
		// response.processed only acknowledges a finished reply; nothing answers it.
		if messageType(message) != "response.processed" {
			s.busy = true
		}
	})
	return true
}

// serverBytes passes bytes from the upstream to Codex, then notes whether a reply finished.
func (s *codexSession) serverBytes(data []byte) (finished, ok bool) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	closing := s.closing // set only while writeMu is held, so it cannot change below
	s.mu.Unlock()
	if closing {
		return false, false
	}
	if _, err := s.client.Write(data); err != nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fromServer.feed(data, func(message []byte) {
		switch messageType(message) {
		case "response.completed", "response.failed", "response.incomplete", "response.done", "error":
			s.busy, finished = false, true
		}
	})
	return finished, true
}

// closeIfIdle tells Codex the connection is going away, unless a request or reply is under way.
func (s *codexSession) closeIfIdle() bool {
	if !s.writeMu.TryLock() {
		return false // a reply is being written
	}
	defer s.writeMu.Unlock()
	s.mu.Lock()
	idle := !s.closing && !s.busy && s.fromClient.atBoundary() && s.fromServer.atBoundary()
	if idle {
		s.closing = true
	}
	s.mu.Unlock()
	if !idle {
		return false
	}
	// Give Codex time to read the end of the last reply and to close its side.
	_ = s.client.SetDeadline(time.Now().Add(closeLinger))
	_, _ = s.client.Write(goingAway)
	return true
}

// carryCodex relays a Codex WebSocket, and ends it when Codex should take the other route: a
// direct one once the proxy can take Codex, one through the proxy once that is switched off.
func (r *relay) carryCodex(w http.ResponseWriter, resp *http.Response, viaProxy bool) {
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Extensions") != "" {
		relayWebSocket(w, resp)
		return
	}
	conn, fromClient, upstream, ok := switchProtocols(w, resp)
	if !ok {
		return
	}
	defer func() { _ = upstream.Close() }()
	defer func() { _ = conn.Close() }()
	r.addSession(viaProxy, 1)
	defer r.addSession(viaProxy, -1)

	s := &codexSession{client: conn, upstream: upstream}
	finished := make(chan struct{}, 1)
	clientDone, serverDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(clientDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := fromClient.Read(buf)
			// Once closing, keep reading so that Codex gets the close frame, not a reset.
			if n > 0 && s.clientBytes(buf[:n]) {
				if _, errWrite := upstream.Write(buf[:n]); errWrite != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer close(serverDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := upstream.Read(buf)
			if n > 0 {
				done, okWrite := s.serverBytes(buf[:n])
				if !okWrite {
					return
				}
				if done {
					select {
					case finished <- struct{}{}:
					default:
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()

	ticker := time.NewTicker(returnCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-clientDone:
			return
		case <-serverDone:
			return
		case <-finished:
		case <-ticker.C:
		}
		cfg, up := r.snapshot(&r.codex)
		move := up
		if viaProxy {
			move = cfg.proxyOff
		}
		if move && s.closeIfIdle() {
			if viaProxy {
				log.Printf("closed a Codex connection to the proxy between replies, so Codex reconnects straight to ChatGPT")
			} else {
				log.Printf("closed a Codex connection to ChatGPT between replies, so Codex reconnects through the proxy")
			}
			<-clientDone // at most closeLinger
			return
		}
	}
}

func (r *relay) addSession(viaProxy bool, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if viaProxy {
		r.codexProxyOpen += n
		return
	}
	r.codexDirectOpen += n
}
