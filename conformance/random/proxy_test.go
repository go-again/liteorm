package random_test

import (
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// cutKind is what the proxy does when the client sends something.
type cutKind int

const (
	cutRequest    cutKind = iota // closes the connection in place of passing the request on
	cutAnswer                    // closes it in place of passing the answer on
	cutMiddle                    // closes it in the middle of the answer
	cancelRequest                // ends the context, and then passes the request on
	cancelAnswer                 // ends the context once the answer is there, and then passes it on
)

// proxy passes what a client and its server send each other, and breaks the connection where
// it is told to.
type proxy struct {
	ln     net.Listener
	server string

	mu     sync.Mutex
	conns  map[net.Conn]net.Conn // the client's side to the server's
	armed  bool
	kind   cutKind
	left   int    // the requests until the one to act on
	cancel func() // for the kinds that end a context
	waits  *pipe  // the one whose next answer is to act on
}

func newProxy(t *testing.T, server string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, server: server, conns: map[net.Conn]net.Conn{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp", server)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.mu.Lock()
			p.conns[c] = s
			p.mu.Unlock()
			pipe := &pipe{p: p, client: c, server: s}
			go pipe.requests()
			go pipe.answers()
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); p.cutAll() })
	return p
}

// arm makes the proxy act on the n-th request from now on.
func (p *proxy) arm(kind cutKind, n int, cancel func()) {
	p.mu.Lock()
	p.armed, p.kind, p.left, p.cancel, p.waits = true, kind, n, cancel, nil
	p.mu.Unlock()
}

// disarm reports whether the proxy has acted.
func (p *proxy) disarm() (fired bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fired = !p.armed && p.waits == nil
	p.armed, p.waits = false, nil
	return fired
}

// next counts a request of c, and reports what to do with it now.
func (p *proxy) next(c *pipe) (kind cutKind, act bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.armed {
		return 0, false
	}
	if p.left--; p.left > 0 {
		return 0, false
	}
	p.armed = false
	if p.kind == cutRequest || p.kind == cancelRequest {
		return p.kind, true
	}
	p.waits = c
	return 0, false
}

// answered reports what to do with an answer to c.
func (p *proxy) answered(c *pipe) (kind cutKind, act bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waits != c {
		return 0, false
	}
	p.waits = nil
	return p.kind, true
}

// cutAll closes every connection.
func (p *proxy) cutAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c, s := range p.conns {
		_, _ = c.Close(), s.Close()
	}
	clear(p.conns)
}

// pipe is one connection through the proxy.
type pipe struct {
	p              *proxy
	client, server net.Conn
}

func (c *pipe) close() {
	_, _ = c.client.Close(), c.server.Close()
	c.p.mu.Lock()
	delete(c.p.conns, c.client)
	c.p.mu.Unlock()
}

func (c *pipe) requests() {
	defer c.close()
	buf := make([]byte, 64<<10)
	for {
		n, err := c.client.Read(buf)
		if err != nil {
			return
		}
		if kind, act := c.p.next(c); act {
			if kind == cutRequest {
				return
			}
			c.p.cancel()
			time.Sleep(2 * time.Millisecond)
		}
		if _, err := c.server.Write(buf[:n]); err != nil {
			return
		}
	}
}

func (c *pipe) answers() {
	defer c.close()
	buf := make([]byte, 64<<10)
	for {
		n, err := c.server.Read(buf)
		if err != nil {
			return
		}
		if kind, act := c.p.answered(c); act {
			switch kind {
			case cutAnswer:
				return
			case cutMiddle:
				_, _ = c.client.Write(buf[:n/2])
				return
			case cancelAnswer:
				c.p.cancel()
				time.Sleep(2 * time.Millisecond)
			}
		}
		if _, err := c.client.Write(buf[:n]); err != nil {
			return
		}
	}
}

// serverOf returns the address of the server in dsn.
func serverOf(t *testing.T, dsn string) string {
	t.Helper()
	if _, rest, ok := strings.Cut(dsn, "tcp("); ok {
		addr, _, _ := strings.Cut(rest, ")")
		return addr
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if u.Port() == "" && u.Scheme == "postgres" {
		return u.Host + ":5432"
	}
	if u.Port() == "" && u.Scheme == "sqlserver" {
		return u.Host + ":1433"
	}
	return u.Host
}

// through returns dsn with the address of p for that of the server.
func (p *proxy) through(t *testing.T, dsn string) string {
	t.Helper()
	to := p.ln.Addr().String()
	if before, rest, ok := strings.Cut(dsn, "tcp("); ok {
		_, rest, _ = strings.Cut(rest, ")")
		return before + "tcp(" + to + ")" + rest
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = to
	return u.String()
}
