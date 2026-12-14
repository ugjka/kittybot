package kitty

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ftrvxmtrx/fd"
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
// and fired Joined. It mustn't send the connect commands again either.
// A panic in HijackAfterFunc crashed the program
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
	const login = "PRIVMSG NickServ :IDENTIFY nickbot hunter2"
	fast := func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.ConnectCommands = []string{login}
	}

	old := NewBot(ln.Addr().String(), "nickbot", fast)
	old.connectCommandPause = time.Millisecond
	oldDone := make(chan bool, 1)
	go func() { oldDone <- old.Run() }()
	waitLine("NICK nickbot")
	c := <-srv
	defer c.Close()
	c.Write([]byte(":srv 001 nickbot :Welcome\r\n:nickbot!~nb@203.0.113.5 JOIN #test\r\n"))
	waitLine(login)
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
			if l == login {
				t.Errorf("hijacked session sent the connect commands again: %q", l)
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

// A second instance of a bot that's running (same host and nick) panicked
// when it couldn't listen on the hijack socket, taking its program down
func TestSecondInstanceKeepsRunning(t *testing.T) {
	addr, lines := nickServer(t, func(c net.Conn, line string) {
		if line == "NICK dupbot" {
			c.Write([]byte(":srv 001 dupbot :Welcome\r\n"))
		}
	})
	var logs logCapture
	bot := NewBot(addr, "dupbot", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Logger.SetHandler(logs.handler())
	})
	other, err := net.ListenUnix("unix", &net.UnixAddr{Name: bot.unixAbstractAddr(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	done := make(chan bool, 1)
	go func() { done <- bot.Run() }()
	waitFor(t, lines, "NICK dupbot")
	eventually(t, "the warning", func() bool {
		return strings.Contains(logs.all(), "not listening for session hijacks")
	})
	eventually(t, "registration", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.nickState.registered
	})
	bot.Close()
	select {
	case hijacked := <-done:
		if hijacked {
			t.Error("Run reported a hijack")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return after Close")
	}
}

// A hijack that failed on our side (no connection, or no state with it)
// panicked. Now the bot connects anew
func TestFailedHijackConnectsAnew(t *testing.T) {
	for _, tc := range []struct {
		name string
		pass bool // pass a connection, then close without the state
		hold bool // and keep the socket open, frozen
	}{
		{"no connection", false, false},
		{"no state", true, false},
		{"frozen after the connection", true, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			lines := make(chan string, 64)
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					defer c.Close()
					go func() {
						sc := bufio.NewScanner(c)
						for sc.Scan() {
							lines <- sc.Text()
						}
						if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
							lines <- readErrorLine + err.Error()
						}
					}()
				}
			}()
			var logs logCapture
			bot := NewBot(ln.Addr().String(), "hjbot", ReconOpt(), func(b *Bot) {
				b.ThrottleDelay = time.Millisecond
				b.Logger.SetHandler(logs.handler())
			})
			bot.hijackTimeout = 300 * time.Millisecond
			frozen := make(chan struct{})
			defer close(frozen)
			// The instance we hijack from, failing
			old, err := net.ListenUnix("unix", &net.UnixAddr{Name: bot.unixAbstractAddr(), Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				con, err := old.AcceptUnix()
				old.Close()
				if err != nil {
					return
				}
				defer con.Close()
				if !tc.pass {
					return
				}
				tcp, err := net.Dial("tcp", ln.Addr().String())
				if err != nil {
					return
				}
				defer tcp.Close()
				f, err := tcp.(*net.TCPConn).File()
				if err != nil {
					return
				}
				defer f.Close()
				fd.Put(con, f)
				if tc.hold {
					<-frozen
				}
			}()
			done := make(chan struct{})
			go func() {
				bot.Run()
				close(done)
			}()
			waitFor(t, lines, "NICK hjbot")
			if !strings.Contains(logs.all(), "session hijack failed, connecting anew") {
				t.Error("the failed hijack wasn't logged")
			}
			bot.Close()
			<-done
		})
	}
}

// Handing over to an instance that's gone panicked, now we keep the session
func TestHandOverFailsKeepsSession(t *testing.T) {
	// With PingTimeout 0 the deadline that stopped the reader must
	// go, with a PingTimeout it must be the usual one again. Passing
	// the fd also put the connection in blocking mode, where neither
	// PingTimeout nor Close() could stop a read
	for _, pingTimeout := range []time.Duration{0, time.Second} {
		pingTimeout := pingTimeout
		t.Run(fmt.Sprint("PingTimeout ", pingTimeout), func(t *testing.T) {
			tl, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer tl.Close()
			tc, err := net.Dial("tcp", tl.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer tc.Close()
			srv, err := tl.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			ul, err := net.ListenUnix("unix", &net.UnixAddr{Name: "@kittybot-test/" + t.Name(), Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer ul.Close()
			peer, err := net.Dial("unix", ul.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			con, err := ul.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer con.Close()
			peer.Close()

			var logs logCapture
			bot := NewBot("irc.example.org:6667", "kb", func(b *Bot) {
				b.PingTimeout = pingTimeout
				b.Logger.SetHandler(logs.handler())
			})
			got := make(chan string, 16)
			bot.AddTrigger(Trigger{
				Condition: func(b *Bot, m *Message) bool { return m.Command == "PRIVMSG" },
				Action:    func(b *Bot, m *Message) { got <- m.Content },
			})
			if !bot.setCon(tc) {
				t.Fatal("setCon failed")
			}
			bot.wg.Add(1)
			go bot.handleIncomingMessages()
			defer bot.wg.Wait()
			defer bot.Close()

			// Half a line before the hand over, the rest after it
			srv.Write([]byte(":alice!a@h PRIVMSG #c :hello "))
			time.Sleep(100 * time.Millisecond)
			unlocked := false
			if bot.handOver(con, tc.(*net.TCPConn), func() { unlocked = true }) {
				t.Error("handed over to an instance that's gone")
			}
			if unlocked {
				t.Error("unlocked for an instance that never got the connection")
			}
			if !strings.Contains(logs.all(), "session hijack failed, keeping the session") {
				t.Error("the failed hand over wasn't logged")
			}
			srv.Write([]byte("there\r\n"))
			select {
			case c := <-got:
				if c != "hello there" {
					t.Errorf("after the failed hand over the bot read %q, want %q", c, "hello there")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the bot stopped reading after the failed hand over")
			}
			if pingTimeout > 0 {
				select {
				case <-bot.sessionDone:
				case <-time.After(5 * time.Second):
					t.Error("PingTimeout didn't end the silent session after the failed hand over")
				}
			}
		})
	}
}

// The instance handing over used to read on until it closed its copy of
// the connection. It handled a line it had only part of, and the other
// instance took the rest for a line of its own
func TestHandoverHalfLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srvc := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		srvc <- c
		io.Copy(io.Discard, c)
	}()
	fast := func(b *Bot) { b.ThrottleDelay = time.Millisecond }
	collect := func(b *Bot) <-chan string {
		got := make(chan string, 16)
		b.AddTrigger(Trigger{
			Condition: func(b *Bot, m *Message) bool { return m.Command != "" },
			Action:    func(b *Bot, m *Message) { got <- m.Raw },
		})
		return got
	}

	old := NewBot(ln.Addr().String(), "halfbot", fast)
	oldGot := collect(old)
	oldDone := make(chan bool, 1)
	go func() { oldDone <- old.Run() }()
	var srv net.Conn
	select {
	case srv = <-srvc:
	case <-time.After(5 * time.Second):
		t.Fatal("the bot never connected")
	}
	defer srv.Close()
	eventually(t, "the hijack socket", func() bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return old.unixlist != nil
	})
	srv.Write([]byte(":alice!a@h PRIVMSG #c :hello there "))
	time.Sleep(200 * time.Millisecond)

	bot := NewBot(ln.Addr().String(), "halfbot", fast, ReconOpt())
	got := collect(bot)
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	defer func() {
		bot.Close()
		<-done
	}()
	select {
	case hijacked := <-oldDone:
		if !hijacked {
			t.Fatal("old instance stopped without being hijacked")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session was never hijacked")
	}
	srv.Write([]byte("QUIT :bye\r\n"))
	want := ":alice!a@h PRIVMSG #c :hello there QUIT :bye"
	select {
	case l := <-got:
		if l != want {
			t.Errorf("new instance got %q, want %q", l, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("new instance got nothing")
	}
	select {
	case l := <-oldGot:
		t.Errorf("old instance handled %q, a line it had only part of", l)
	case <-time.After(100 * time.Millisecond):
	}
}

// With SSL, ReconOpt made Run return false at once without connecting, so a
// reconnect loop never connected. Now it connects as usual, and doesn't
// take over a session it couldn't carry on over ssl
func TestSSLWithReconOptConnects(t *testing.T) {
	var logs logCapture
	dialed := make(chan string, 1)
	bot := NewBot("irc.example.org:6697", "sslbot", ReconOpt(), func(b *Bot) {
		b.SSL = true
		b.Logger.SetHandler(logs.handler())
		b.DialTLS = func(network, addr string, _ *tls.Config) (*tls.Conn, error) {
			dialed <- addr
			return nil, errors.New("no tls server in this test")
		}
	})
	// A running instance of this bot, without ssl
	other, err := net.ListenUnix("unix", &net.UnixAddr{Name: bot.unixAbstractAddr(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := other.AcceptUnix(); err == nil {
			accepted <- struct{}{}
			c.Close()
		}
	}()

	if bot.Run() {
		t.Error("Run reported a hijack")
	}
	select {
	case addr := <-dialed:
		if addr != "irc.example.org:6697" {
			t.Errorf("dialed %q", addr)
		}
	default:
		t.Error("Run returned without connecting")
	}
	select {
	case <-accepted:
		t.Error("tried to take over the session of an instance without ssl")
	case <-time.After(100 * time.Millisecond):
	}
	if !strings.Contains(logs.all(), "session hijacking doesn't work with ssl, connecting without it") {
		t.Error("ignoring ReconOpt wasn't logged")
	}
}

// A server that records the lines it gets, for the frozen instance tests
func lineServer(t *testing.T) (addr string, lines <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan string, 64)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					out <- sc.Text()
				}
				if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
					out <- readErrorLine + err.Error()
				}
			}()
		}
	}()
	return ln.Addr().String(), out
}

// Connecting to the socket of an instance that's frozen (stopped with
// Ctrl-Z, at a breakpoint) works, the kernel queues the connection. Then
// waiting for the session it never hands over kept Run from ever
// connecting
func TestHijackFrozenInstance(t *testing.T) {
	addr, lines := lineServer(t)
	var logs logCapture
	bot := NewBot(addr, "frozenbot", ReconOpt(), func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Logger.SetHandler(logs.handler())
	})
	bot.hijackTimeout = 300 * time.Millisecond
	// Listens, never accepts
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: bot.unixAbstractAddr(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "NICK frozenbot")
	if !strings.Contains(logs.all(), "is it stopped?") {
		t.Errorf("the timeout wasn't logged, logs:\n%s", logs.all())
	}
	bot.Close()
	<-done
}

// Close() while waiting for a frozen instance must stop the bot
func TestCloseStopsHijack(t *testing.T) {
	addr, lines := lineServer(t)
	var logs logCapture
	bot := NewBot(addr, "frozenbot", ReconOpt(), func(b *Bot) {
		b.Logger.SetHandler(logs.handler())
	})
	// Accepts, never hands over
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: bot.unixAbstractAddr(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	accepted := make(chan *net.UnixConn, 1)
	go func() {
		c, err := old.AcceptUnix()
		if err == nil {
			accepted <- c
		}
	}()
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	select {
	case c := <-accepted:
		defer c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("the bot never tried to take over the session")
	}
	bot.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run() kept waiting for the frozen instance after Close()")
	}
	select {
	case l := <-lines:
		t.Errorf("connected after Close(), the server got %q", l)
	default:
	}
	if strings.Contains(logs.all(), "session hijack failed") {
		t.Errorf("Close() was logged as a failed hijack, logs:\n%s", logs.all())
	}
}
