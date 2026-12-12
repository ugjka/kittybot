package kitty

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

const readErrorLine = "read error: "

// welcomeServer welcomes every connection and passes on what the bot sends,
// a session ends when the test closes its conn from conns
func welcomeServer(t *testing.T) (addr string, lines <-chan string, conns <-chan net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	l := make(chan string, 64)
	c := make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			c <- conn
			go func() {
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
					if strings.HasPrefix(sc.Text(), "NICK ") {
						conn.Write([]byte(":srv 001 kb :Welcome\r\n"))
					}
					l <- sc.Text()
				}
				// the test closing the conn is no error
				if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
					l <- readErrorLine + err.Error()
				}
			}()
		}
	}()
	return ln.Addr().String(), l, c
}

// countReplies sends 10 replies and counts how many get through
func countReplies(t *testing.T, bot *Bot, lines <-chan string) int {
	t.Helper()
	for i := 0; i < 10; i++ {
		bot.Reply(&Message{To: "#test"}, "hi")
	}
	bot.Send("NOTICE #test :done")
	n := 0
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l := <-lines:
			switch {
			case strings.HasPrefix(l, readErrorLine):
				t.Fatal(l)
			case l == "PRIVMSG #test :hi":
				n++
			case l == "NOTICE #test :done":
				return n
			}
		case <-timeout:
			t.Fatal("the replies never arrived")
		}
	}
}

func waitFor(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, readErrorLine) {
				t.Fatal(l)
			}
			if l == want {
				return
			}
		case <-timeout:
			t.Fatalf("server never got %q", want)
		}
	}
}

// ReplyMessageLimit 0 divided by zero, a negative one made a channel
// of negative size, ReplyInterval 0 spun the refill goroutine
func TestBadReplyLimits(t *testing.T) {
	for _, tc := range []struct {
		limit    int
		interval time.Duration
	}{{0, 10 * time.Second}, {-1, 10 * time.Second}, {5, 0}, {5, -time.Second}} {
		addr, lines, conns := welcomeServer(t)
		bot := NewBot(addr, "kb", func(b *Bot) {
			b.ThrottleDelay = time.Millisecond
			b.LimitReplies = true
			b.ReplyMessageLimit = tc.limit
			b.ReplyInterval = tc.interval
		})
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		waitFor(t, lines, "NICK kb")
		if n := countReplies(t, bot, lines); n != 5 {
			t.Errorf("limit %d per %v: %d of 10 replies got through, want the default burst of 5", tc.limit, tc.interval, n)
		}
		(<-conns).Close()
		<-done
	}
}

// Turning LimitReplies off for the next Run closed the last run's
// limiter again, replying with it on before any Run used a nil limiter
func TestToggleLimitReplies(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.LimitReplies = true
	})
	bot.Reply(&Message{To: "#test"}, "not connected yet")

	run := func(limit bool, want int) {
		t.Helper()
		bot.LimitReplies = limit
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		waitFor(t, lines, "NICK kb")
		if n := countReplies(t, bot, lines); n != want {
			t.Errorf("LimitReplies %v: %d of 10 replies got through, want %d", limit, n, want)
		}
		(<-conns).Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run() did not return")
		}
	}
	run(true, 5)
	run(false, 10)
	run(true, 5)
}

// The default prefix padded the host with a negative count
// for nicks of 149 bytes or more
func TestLongNick(t *testing.T) {
	for n := 1; n <= 300; n++ {
		nick := strings.Repeat("n", n)
		p := defaultPrefix(nick)
		// the server's prefix is at most this long, assuming
		// more is fine, assuming less overfills lines
		if len(p.String()) < 159 {
			t.Fatalf("nick of %d bytes: default prefix %q is too short", n, p)
		}
	}
	NewBot("irc.example.org:6667", strings.Repeat("n", 200))
}
