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
	if c, err := net.Dial("unix", bot.unixAbstractAddr()); err == nil {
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

// The hijack socket was named after the constructor's nick, so a bot
// whose Nick is set by an option couldn't find its old instance
func TestHijackSocketUsesOptionNick(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "first", func(b *Bot) { b.Nick = "second" })
	if got, want := bot.unixAbstractAddr(), "@irc.example.org:6667-second/bot"; got != want {
		t.Errorf("hijack socket %q, want %q", got, want)
	}
}

// The bot taking over a session used to carry on with its configured
// nick, so it missed renames of the nick it really has.
// Its channels are joined already, but a MOTD line joined them again
// and fired Joined. A panic in HijackAfterFunc crashed the program
func TestHijackedSession(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := make(chan net.Conn, 1)
	lines := make(chan string, 16)
	readErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			readErr <- err
			return
		}
		srv <- c
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
		readErr <- sc.Err()
	}()
	waitLine := func(want string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case l := <-lines:
				if l == want {
					return
				}
			case err := <-readErr:
				t.Fatalf("connection ended before %q (read error: %v)", want, err)
			case <-timeout:
				t.Fatalf("server never got %q", want)
			}
		}
	}
	fast := func(b *Bot) { b.ThrottleDelay = time.Millisecond }

	old := NewBot(ln.Addr().String(), "nickbot", fast)
	oldDone := make(chan bool, 1)
	go func() { oldDone <- old.Run() }()
	waitLine("NICK nickbot")
	c := <-srv
	defer c.Close()
	c.Write([]byte(":srv 001 nickbot :Welcome\r\n:nickbot!~nb@203.0.113.5 JOIN #test\r\n"))
	waitLine("JOIN #test")
	old.SetNick("nickbot2")
	waitLine("NICK nickbot2")
	c.Write([]byte(":nickbot!~nb@203.0.113.5 NICK :nickbot2\r\n"))
	eventually(t, "the rename", func() bool { return old.Prefix().String() == "nickbot2!~nb@203.0.113.5" })
	eventually(t, "the hijack socket", func() bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return old.unixlist != nil
	})

	var logs logCapture
	bot := NewBot(ln.Addr().String(), "nickbot", fast, ReconOpt(), func(b *Bot) {
		b.Logger.SetHandler(logs.handler())
		b.HijackAfterFunc = func() { panic("can't restore state") }
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case hijacked := <-oldDone:
		if !hijacked {
			t.Fatal("old instance stopped without being hijacked")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session was never hijacked")
	}
	eventually(t, "the session handed over", func() bool { return bot.Prefix().String() == "nickbot2!~nb@203.0.113.5" })
	if got := bot.getNick(); got != "nickbot2" {
		t.Errorf("after the hijack the bot tracks nick %q, the session's nick is nickbot2", got)
	}
	c.Write([]byte(":nickbot2!~nb@203.0.113.5 NICK :nickbot3\r\n"))
	eventually(t, "the rename after the hijack", func() bool { return bot.getNick() == "nickbot3" })

	c.Write([]byte(":srv 372 nickbot3 :- message of the day\r\n"))
	quiet := time.After(300 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, "JOIN") {
				t.Errorf("hijacked session joined again: %q", l)
			}
		case <-quiet:
			waiting = false
		}
	}
	select {
	case <-bot.JoinedChan():
		t.Error("Joined fired for a hijacked session")
	default:
	}
	eventually(t, "the HijackAfterFunc panic in the log", func() bool {
		return strings.Contains(logs.all(), "HijackAfterFunc panicked")
	})
	bot.Close()
	<-done
	// The old instance used to keep a copy of the connection open
	select {
	case err := <-readErr:
		if err != nil {
			t.Errorf("read error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the connection stayed open after the new instance closed it")
	}
}

// A bot that took over a session on another nick (nick_) used to stay
// on it, as asking for its own nick back ended with the old instance
func TestHijackedSessionAsksForNick(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := make(chan net.Conn, 1)
	lines := make(chan string, 64)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		srv <- c
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			lines <- sc.Text()
		}
		if err := sc.Err(); err != nil {
			lines <- readErrorLine + err.Error()
		}
	}()
	fast := func(b *Bot) { b.ThrottleDelay = time.Millisecond }

	old := NewBot(ln.Addr().String(), "rgbot", fast)
	old.regainNickInterval = time.Hour
	oldDone := make(chan bool, 1)
	go func() { oldDone <- old.Run() }()
	waitFor(t, lines, "NICK rgbot")
	c := <-srv
	defer c.Close()
	c.Write([]byte(":srv 433 * rgbot :Nickname is already in use\r\n"))
	waitFor(t, lines, "NICK rgbot_")
	c.Write([]byte(":srv 001 rgbot_ :Welcome\r\n"))
	eventually(t, "the old instance registered and taking hijacks", func() bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return old.nickState.registered && old.unixlist != nil
	})

	bot := NewBot(ln.Addr().String(), "rgbot", fast, ReconOpt())
	bot.regainNickInterval = 20 * time.Millisecond
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case hijacked := <-oldDone:
		if !hijacked {
			t.Fatal("old instance stopped without being hijacked")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session was never hijacked")
	}
	waitFor(t, lines, "NICK rgbot")
	c.Write([]byte(":rgbot_!~rg@203.0.113.5 NICK :rgbot\r\n"))
	eventually(t, "the nick back", func() bool { return bot.getNick() == "rgbot" })
	bot.Close()
	<-done
}
