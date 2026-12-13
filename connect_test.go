package kitty

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// silentServer accepts connections and never says a word, like a server
// that hangs or something in the way that swallows the TLS handshake
func silentServer(t *testing.T) (addr string, accepted <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	acc := make(chan struct{}, 16)
	go func() {
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
			acc <- struct{}{}
		}
	}()
	return ln.Addr().String(), acc
}

// tls.Dial waited for the handshake forever
func TestTLSHandshakeTimesOut(t *testing.T) {
	addr, _ := silentServer(t)
	var logs logCapture
	bot := NewBot(addr, "tlsbot", func(b *Bot) {
		b.SSL = true
		b.PingTimeout = 300 * time.Millisecond
		b.Logger.SetHandler(logs.handler())
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		bot.Close()
		t.Fatal("Run() still waits for the TLS handshake, PingTimeout is 300ms")
	}
	if !strings.Contains(logs.all(), "connect error") {
		t.Errorf("the timeout wasn't logged as a connect error, logs:\n%s", logs.all())
	}
}

// Close() couldn't stop a TLS handshake that never ends, and with
// PingTimeout 0 nothing else does
func TestCloseStopsTLSHandshake(t *testing.T) {
	addr, accepted := silentServer(t)
	bot := NewBot(addr, "tlsclosebot", func(b *Bot) {
		b.SSL = true
		b.PingTimeout = 0
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the bot never connected")
	}
	bot.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run() kept waiting for the TLS handshake after Close()")
	}
}

// The default TLS dialer checks the server's certificate
// against TLSConfig and the host we connect to
func TestTLSConnects(t *testing.T) {
	certs := httptest.NewTLSServer(nil)
	defer certs.Close()
	pool := x509.NewCertPool()
	pool.AddCert(certs.Certificate())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certs.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	lines := make(chan string, 64)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
		if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
			lines <- readErrorLine + err.Error()
		}
	}()
	bot := NewBot(ln.Addr().String(), "tlsokbot", func(b *Bot) {
		b.SSL = true
		b.TLSConfig.RootCAs = pool
		b.ThrottleDelay = time.Millisecond
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "CAP LS")
	bot.Close()
	<-done
}
