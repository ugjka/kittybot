package kitty

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// eventually polls cond, handlers run in their own goroutines
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Nick set by an option used to leave the internal nick, the prefix
// and Realname on the constructor's nick
func TestNickFromOption(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "first", func(b *Bot) { b.Nick = "second" })
	if bot.getNick() != "second" || bot.Prefix().Name != "second" || bot.Realname != "second" {
		t.Errorf("nick %q, prefix %q, realname %q, want all \"second\"", bot.getNick(), bot.Prefix(), bot.Realname)
	}
	bot = NewBot("irc.example.org:6667", "first", func(b *Bot) { b.Realname = "Kitty Bot" })
	if bot.Realname != "Kitty Bot" {
		t.Errorf("Realname set by an option got replaced by %q", bot.Realname)
	}
}

// With chghost negotiated our own host changes arrive as CHGHOST,
// many servers also send 396 when they apply a cloak
func TestHostChange(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	bot.PrefixChange("", "~kitty", "198.51.100.7")
	for _, tc := range []struct{ line, want string }{
		{":kittybot!~kitty@198.51.100.7 CHGHOST kitty user/kittybot", "kittybot!kitty@user/kittybot"},
		{":alice!a@h CHGHOST x not.ours", "kittybot!kitty@user/kittybot"},
		{":srv 396 kittybot vhost.example :is now your displayed host", "kittybot!kitty@vhost.example"},
		{":srv 396 kittybot ident@other.example :is now your displayed host", "kittybot!ident@other.example"},
	} {
		hostChange.Handle(bot, parseMessage(tc.line))
		if got := bot.Prefix().String(); got != tc.want {
			t.Errorf("after %q: prefix %q, want %q", tc.line, got, tc.want)
		}
	}
}

// A reconnect registers as Nick again, the last session's nick and
// prefix used to stick around
func TestNickAndPrefixResetOnReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 2)
	nicks := make(chan string, 4)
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
					if strings.HasPrefix(sc.Text(), "NICK ") {
						nicks <- strings.TrimPrefix(sc.Text(), "NICK ")
					}
				}
				if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
					readErr <- err
				}
			}()
		}
	}()
	waitNick := func(want string) {
		t.Helper()
		select {
		case got := <-nicks:
			if got != want {
				t.Fatalf("bot sent NICK %q, want %q", got, want)
			}
		case err := <-readErr:
			t.Fatalf("read error: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatalf("bot never sent NICK %s", want)
		}
	}

	bot := NewBot(ln.Addr().String(), "kb", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	runDone := make(chan struct{}, 2)
	run := func() {
		go func() {
			bot.Run()
			runDone <- struct{}{}
		}()
	}

	run()
	c1 := <-conns
	waitNick("kb")
	c1.Write([]byte(":srv 001 kb :Welcome\r\n:kb!~kb@198.51.100.7 JOIN #test\r\n"))
	eventually(t, "prefix from our JOIN", func() bool { return bot.Prefix().String() == "kb!~kb@198.51.100.7" })
	c1.Write([]byte(":kb!~kb@198.51.100.7 CHGHOST ~kb user/kb\r\n"))
	eventually(t, "prefix from CHGHOST", func() bool { return bot.Prefix().String() == "kb!~kb@user/kb" })
	bot.SetNick("kb2")
	waitNick("kb2")
	c1.Write([]byte(":kb!~kb@user/kb NICK :kb2\r\n"))
	eventually(t, "nick change", func() bool { return bot.getNick() == "kb2" })
	c1.Close()
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first Run() did not return")
	}

	run()
	waitNick("kb")
	if got := bot.getNick(); got != "kb" {
		t.Errorf("after reconnect the bot tracks nick %q, it registered as kb", got)
	}
	if got, want := bot.Prefix().String(), defaultPrefix("kb").String(); got != want {
		t.Errorf("after reconnect prefix is %q, want the default %q", got, want)
	}
	bot.Close()
	<-runDone
}
