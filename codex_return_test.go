package main

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func wsFrame(opcode byte, fin, masked bool, payload string) []byte {
	b := []byte{opcode, 0}
	if fin {
		b[0] |= 0x80
	}
	switch n := len(payload); {
	case n < 126:
		b[1] = byte(n)
	case n < 1<<16:
		b[1] = 126
		b = binary.BigEndian.AppendUint16(b, uint16(n))
	default:
		b[1] = 127
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	if !masked {
		return append(b, payload...)
	}
	b[1] |= 0x80
	mask := []byte{1, 2, 3, 4}
	b = append(b, mask...)
	for i := 0; i < len(payload); i++ {
		b = append(b, payload[i]^mask[i&3])
	}
	return b
}

func TestWSParserFollowsMessagesByteByByte(t *testing.T) {
	long, huge := strings.Repeat("x", 300), strings.Repeat("y", 70000)
	for _, masked := range []bool{false, true} {
		var wire []byte
		wire = append(wire, wsFrame(1, true, masked, "one")...)
		wire = append(wire, wsFrame(1, false, masked, "tw")...)
		wire = append(wire, wsFrame(9, true, masked, "ping")...) // may sit between fragments
		wire = append(wire, wsFrame(0, true, masked, "o")...)
		wire = append(wire, wsFrame(1, true, masked, "")...)
		wire = append(wire, wsFrame(1, true, masked, long)...)
		wire = append(wire, wsFrame(2, true, masked, huge)...)
		for _, step := range []int{1, 7, len(wire)} {
			var p wsParser
			var got []string
			for i := 0; i < len(wire); i += step {
				p.feed(wire[i:min(i+step, len(wire))], func(m []byte) { got = append(got, string(m)) })
			}
			if want := []string{"one", "two", "", long, huge}; strings.Join(got, "|") != strings.Join(want, "|") {
				t.Fatalf("masked=%v step=%d: got %d messages, want %d with the same text", masked, step, len(got), len(want))
			}
			if !p.atBoundary() {
				t.Fatal("not at a boundary after whole messages")
			}
		}
	}
	var p wsParser
	p.feed(wsFrame(1, false, false, "half"), func([]byte) { t.Fatal("half a message reported") })
	if p.atBoundary() {
		t.Fatal("at a boundary inside a fragmented message")
	}
	p = wsParser{}
	p.feed([]byte{0xc1, 0x01, 'x'}, func([]byte) { t.Fatal("compressed message reported") })
	if p.atBoundary() {
		t.Fatal("a stream that cannot be followed must never look idle")
	}
}

// directWS is a Codex session opened while the proxy is down. fromCodex receives what ChatGPT
// was sent, and chatgpt is ChatGPT's end of the connection.
func directWS(t *testing.T) (r *relay, codex net.Conn, reader *bufio.Reader, chatgpt net.Conn, fromCodex chan string, header http.Header) {
	t.Helper()
	conns, headers := make(chan net.Conn, 1), make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		headers <- req.Header.Clone()
		conns <- conn
	}))
	t.Cleanup(srv.Close)
	r = newTestRelay(t, "http://127.0.0.1:1")
	r.codexBase = srv.URL
	r.setLane(&r.codex, false, "unreachable")
	front := httptest.NewServer(r)
	t.Cleanup(front.Close)
	codex, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = codex.Close() })
	_, _ = io.WriteString(codex, "GET /backend-api/codex/responses HTTP/1.1\r\nHost: relay\r\nConnection: Upgrade\r\n"+
		"Upgrade: websocket\r\nSec-WebSocket-Extensions: permessage-deflate\r\n\r\n")
	reader = bufio.NewReader(codex)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	header, chatgpt = <-headers, <-conns
	t.Cleanup(func() { _ = chatgpt.Close() })
	fromCodex = make(chan string, 8)
	go func() {
		defer close(fromCodex)
		var p wsParser
		buf := make([]byte, 4096)
		for {
			n, errRead := chatgpt.Read(buf)
			p.feed(buf[:n], func(m []byte) { fromCodex <- string(m) })
			if errRead != nil {
				return
			}
		}
	}()
	return r, codex, reader, chatgpt, fromCodex, header
}

func expect(t *testing.T, codex net.Conn, reader *bufio.Reader, want []byte) {
	t.Helper()
	_ = codex.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(want))
	if _, err := io.ReadFull(reader, got); err != nil || string(got) != string(want) {
		t.Fatalf("Codex read %q (%v), want %q", got, err, want)
	}
}

func TestDirectCodexSessionReturnsToProxyOnlyBetweenReplies(t *testing.T) {
	r, codex, reader, chatgpt, fromCodex, header := directWS(t)
	if got := header.Get("Sec-WebSocket-Extensions"); got != "" {
		t.Fatalf("ChatGPT was offered %q, want no compression", got)
	}
	_, _ = codex.Write(wsFrame(1, true, true, `{"type":"response.create"}`))
	if got := <-fromCodex; got != `{"type":"response.create"}` {
		t.Fatalf("ChatGPT got %q", got)
	}
	r.setLane(&r.codex, true, "") // the proxy is back, in the middle of the reply

	delta := wsFrame(1, true, false, `{"type":"response.output_text.delta"}`)
	_, _ = chatgpt.Write(delta)
	expect(t, codex, reader, delta)
	_ = codex.SetReadDeadline(time.Now().Add(returnCheckInterval + 500*time.Millisecond))
	if b, err := reader.ReadByte(); err == nil {
		t.Fatalf("Codex got byte %#x during a silent stretch of the reply", b)
	}

	completed := wsFrame(1, true, false, `{"type":"response.completed","response":{"id":"r1"}}`)
	_, _ = chatgpt.Write(completed)
	expect(t, codex, reader, append(completed, goingAway...))

	// A request sent just as the connection closes must not reach ChatGPT.
	_, _ = codex.Write(wsFrame(1, true, true, `{"type":"response.create","late":true}`))
	_ = codex.Close()
	for m := range fromCodex {
		t.Fatalf("ChatGPT got %q after the close", m)
	}
}

func TestIdleDirectCodexSessionReturnsWhenProxyComesBack(t *testing.T) {
	r, codex, reader, chatgpt, fromCodex, _ := directWS(t)
	_, _ = codex.Write(wsFrame(1, true, true, `{"type":"response.create"}`))
	<-fromCodex
	completed := wsFrame(1, true, false, `{"type":"response.completed"}`)
	_, _ = chatgpt.Write(completed)
	expect(t, codex, reader, completed)
	_, _ = codex.Write(wsFrame(1, true, true, `{"type":"response.processed"}`))
	<-fromCodex
	_ = codex.SetReadDeadline(time.Now().Add(returnCheckInterval + 500*time.Millisecond))
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("the connection was closed while the proxy is still down")
	}
	r.setLane(&r.codex, true, "")
	expect(t, codex, reader, goingAway)
}
