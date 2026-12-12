package kitty

import (
	"net"
	"reflect"
	"testing"
	"time"
)

// The keepalive cut the host at its first colon, for IPv6 that left "[2001"
func TestKeepalivePing(t *testing.T) {
	for host, want := range map[string]string{
		"irc.example.org:6667": "PING :irc.example.org",
		"203.0.113.5:6667":     "PING :203.0.113.5",
		"[2001:db8::1]:6697":   "PING :2001:db8::1",
		"irc.example.org":      "PING :irc.example.org",
	} {
		bot := NewBot(host, "kittybot")
		if got := bot.keepalivePing(); got != want {
			t.Errorf("host %q: keepalive %q, want %q", host, got, want)
		}
	}
}

// PingTimeout 0 set a read deadline of now, so the bot disconnected
// right after the first line
func TestPingTimeoutZero(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.PingTimeout = 0
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "JOIN #test")
	c := <-conns
	time.Sleep(100 * time.Millisecond)
	c.Write([]byte("PING :still-there\r\n"))
	waitFor(t, lines, "PONG :still-there")
	c.Close()
	<-done
}

// The read deadline was only set after the first line, so a server
// that never said anything kept Run waiting forever
func TestPingTimeoutBeforeFirstLine(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		// read the registration, say nothing
		buf := make([]byte, 512)
		for {
			if _, err := c.Read(buf); err != nil {
				return
			}
		}
	}()
	bot := NewBot(ln.Addr().String(), "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.PingTimeout = 100 * time.Millisecond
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
		t.Fatal("Run() kept waiting for a server that never said anything")
	}
}

// Only #channels counted as channels, a reply to &channel went to the sender
func TestReplyTarget(t *testing.T) {
	for to, want := range map[string]string{
		"#chan":      "#chan",
		"&local":     "&local",
		"!ABCDEchan": "!ABCDEchan",
		"+modeless":  "+modeless",
		"@#chan":     "@#chan",
		"kittybot":   "alice",
		"":           "alice",
	} {
		if got := replyTarget(&Message{To: to, From: "alice"}); got != want {
			t.Errorf("message to %q: reply goes to %q, want %q", to, got, want)
		}
	}
}

// Blank lines became PRIVMSGs without text, which the server rejects
func TestBlankLinesNotSent(t *testing.T) {
	bot := liveBot()
	bot.Msg("#c", "first\n\nsecond\r\n\r\n")
	bot.Notice("#c", "\n")
	want := []string{"PRIVMSG #c :first", "PRIVMSG #c :second"}
	if got := sent(bot); !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}
