package kitty

import (
	"fmt"
	"net"
	"testing"
	"time"
)

// A server that drops us right away used to race close() against the
// unix listener setup, leaving Run() stuck in wg.Wait() forever
func TestRunReturnsOnImmediateDisconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte("ERROR :Closing Link (Throttled: Reconnecting too fast)\r\n"))
			c.Close()
		}
	}()
	// Give the server time to close, so the EOF is already
	// waiting when the bot's goroutines start
	dial := func(network, addr string) (net.Conn, error) {
		c, err := net.Dial(network, addr)
		time.Sleep(2 * time.Millisecond)
		return c, err
	}
	for i := 0; i < 200; i++ {
		bot := NewBot(ln.Addr().String(), fmt.Sprintf("closebot%d", i), func(b *Bot) {
			b.Dial = dial
			b.ThrottleDelay = time.Millisecond
		})
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: Run() did not return after the server closed the connection", i)
		}
	}
}

// Close() while dialing must stop the bot instead of being forgotten
func TestCloseWhileConnecting(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	dialing := make(chan struct{})
	bot := NewBot(ln.Addr().String(), "closedialbot", func(b *Bot) {
		b.Dial = func(network, addr string) (net.Conn, error) {
			close(dialing)
			time.Sleep(200 * time.Millisecond)
			return net.Dial(network, addr)
		}
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	<-dialing
	bot.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run() kept going after Close() was called during connect")
	}
	c := <-accepted
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 64)
	if n, err := c.Read(buf); err == nil {
		t.Fatalf("bot sent %q after Close(), want the connection closed", buf[:n])
	}
}

func TestCloseWithoutConnection(t *testing.T) {
	NewBot("127.0.0.1:1", "closenocon").Close()
}
