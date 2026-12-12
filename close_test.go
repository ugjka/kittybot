package kitty

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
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

// Close() while Run() keeps reconnecting used to race with
// reset() replacing closeOnce, run with -race
func TestCloseDuringReconnects(t *testing.T) {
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
	bot := NewBot(ln.Addr().String(), "reconnbot", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	stop := make(chan struct{})
	closerDone := make(chan struct{})
	go func() {
		defer close(closerDone)
		for {
			select {
			case <-stop:
				return
			default:
				bot.Close()
				time.Sleep(50 * time.Microsecond)
			}
		}
	}()
	for i := 0; i < 100; i++ {
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: Run() did not return", i)
		}
	}
	close(stop)
	<-closerDone
}

// Rejoining after a reconnect used to race on resetting joinOnce
// while the last session's join trigger was finishing, run with -race
func TestRejoinAfterReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 2)
	joined := make(chan struct{}, 2)
	readErr := make(chan error, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
			go func() {
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					switch {
					case strings.HasPrefix(sc.Text(), "NICK"):
						c.Write([]byte(":srv 001 joinbot :Welcome\r\n"))
					case sc.Text() == "JOIN #test":
						joined <- struct{}{}
					}
				}
				// closing it ourselves is expected
				if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
					readErr <- err
				}
			}()
		}
	}()
	waitJoin := func(session int) {
		select {
		case <-joined:
		case err := <-readErr:
			t.Fatalf("session %d: read error before the bot joined: %v", session, err)
		case <-time.After(5 * time.Second):
			t.Fatalf("session %d: bot never joined", session)
		}
	}

	bot := NewBot(ln.Addr().String(), "joinbot", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	runDone := make(chan struct{}, 2)
	run := func() {
		go func() {
			bot.Run()
			runDone <- struct{}{}
		}()
	}

	run()
	c1 := <-conns
	waitJoin(1)
	c1.Close()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first Run() did not return")
	}

	run() // reconnect, the bot must join again
	waitJoin(2)
	bot.Close()
	<-runDone
}
