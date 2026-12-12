package kitty

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

// wrappedConn stands in for anything that isn't a *net.TCPConn,
// like a TLS conn or a proxy conn from a custom Dial
type wrappedConn struct{ net.Conn }

// Connecting to the hijack socket of a bot whose connection can't be
// handed over used to panic on the *net.TCPConn type assertion
func TestNoHijackListenerForNonTCPConn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	joined := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			readErr <- err
			return
		}
		defer c.Close()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "NICK") {
				c.Write([]byte(":srv 001 wrapbot :Welcome\r\n"))
			}
			if strings.HasPrefix(sc.Text(), "JOIN") {
				close(joined)
			}
		}
		readErr <- sc.Err()
	}()
	bot := NewBot(ln.Addr().String(), "wrapbot", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Dial = func(network, addr string) (net.Conn, error) {
			c, err := net.Dial(network, addr)
			if err != nil {
				return nil, err
			}
			return wrappedConn{c}, nil
		}
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case <-joined:
	case err := <-readErr:
		t.Fatalf("connection ended before the bot joined (read error: %v)", err)
	case <-time.After(5 * time.Second):
		t.Fatal("bot never registered")
	}
	if c, err := net.Dial("unix", bot.unixastr); err == nil {
		c.Close()
		t.Fatal("hijack socket is listening for a connection that can't be handed over")
	}
	select {
	case <-done:
		t.Fatal("Run() returned, the bot should still be connected")
	case <-time.After(200 * time.Millisecond):
	}
	bot.Close()
	<-done
}
