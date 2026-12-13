package kitty

import (
	"bufio"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ugjka/ircmsg"
)

// nickServer passes every line the bot sends to respond, which may answer
func nickServer(t *testing.T, respond func(c net.Conn, line string)) (addr string, lines <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	l := make(chan string, 64)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			respond(c, sc.Text())
			l <- sc.Text()
		}
		// waitFor fails on it
		if err := sc.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
			l <- readErrorLine + err.Error()
		}
	}()
	return ln.Addr().String(), l
}

// registeringBot is a bot at the start of a session, so Send queues
func registeringBot(nick string, logs *logCapture) *Bot {
	bot := liveBot()
	bot.Nick = nick
	bot.Logger.SetHandler(logs.handler())
	bot.reset()
	return bot
}

func feedNick(bot *Bot, line string) []string {
	m := parseMessage(line)
	nickError.Handle(bot, m)
	welcome.Handle(bot, m)
	return sent(bot)
}

// Our nick taken while registering (our last connection is still on the
// server) used to leave the bot unregistered until the server dropped it
func TestAltNickWhileRegistering(t *testing.T) {
	addr, lines := nickServer(t, func(c net.Conn, line string) {
		switch line {
		case "NICK kb":
			c.Write([]byte(":srv 433 * kb :Nickname is already in use\r\n"))
		case "NICK kb_":
			c.Write([]byte(":srv 001 kb_ :Welcome\r\n"))
		case "JOIN #test":
			c.Write([]byte(":kb_!~kb@198.51.100.7 JOIN #test\r\n"))
		}
	})
	var logs logCapture
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Channels = []string{"#test"}
		b.Logger.SetHandler(logs.handler())
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "NICK kb_")
	waitFor(t, lines, "JOIN #test")
	select {
	case <-bot.JoinedChan():
	case <-time.After(2 * time.Second):
		t.Error("Joined never fired")
	}
	eventually(t, "the prefix of the other nick", func() bool {
		return bot.Prefix().String() == "kb_!~kb@198.51.100.7"
	})
	if got := bot.getNick(); got != "kb_" {
		t.Errorf("bot tracks nick %q, want kb_", got)
	}
	if strings.Contains(logs.all(), "nick change error") {
		t.Error("the nick taken while registering was logged as an error")
	}
	bot.Close()
	<-done
}

// A server that cuts nicks to its limit answers kitty_ with 433 for
// kitty again, one that refuses long nicks answers with 432
func TestAltNickFitsServerLimit(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kitty", &logs)
	expectSent(t, feedNick(bot, ":srv 433 * kitty :Nickname is already in use"), "NICK kitty_")
	expectSent(t, feedNick(bot, ":srv 433 * kitty :Nickname is already in use"), "NICK kit_2")
	expectSent(t, feedNick(bot, ":srv 433 * kit_2 :Nickname is already in use"), "NICK kit_3")

	bot = registeringBot("kitty", &logs)
	expectSent(t, feedNick(bot, ":srv 433 * kitty :Nickname is already in use"), "NICK kitty_")
	expectSent(t, feedNick(bot, ":srv 432 * kitty_ :Erroneous Nickname"), "NICK kit_2")

	// 432 for our own nick: another nick won't fix it, left to the error log
	bot = registeringBot("k!tty", &logs)
	expectSent(t, feedNick(bot, ":srv 432 * k!tty :Erroneous Nickname"))
	if !strings.Contains(logs.all(), "nick change error") {
		t.Error("432 for the configured nick wasn't logged")
	}
}

func TestAltNickGivesUp(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	nicks := 0
	for i := 0; i < maxNickAttempts+5; i++ {
		for _, l := range feedNick(bot, ":srv 433 * kb :Nickname is already in use") {
			if strings.HasPrefix(l, "NICK ") {
				nicks++
			}
		}
	}
	if nicks != maxNickAttempts {
		t.Errorf("sent %d other nicks, want %d", nicks, maxNickAttempts)
	}
	if n := strings.Count(logs.all(), "no free nick found"); n != 1 {
		t.Errorf("logged giving up %d times, want once", n)
	}
}

// Servers with nick delay answer 437 for a nick that was in use moments ago,
// which used to leave the bot unregistered just like a 433 did
func TestAltNickWhenDelayed(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	t.Cleanup(func() { close(bot.sessionDone) }) // stops asking for kb back
	expectSent(t, feedNick(bot, ":srv 437 * kb :Nick/channel is temporarily unavailable"), "NICK kb_")
	expectSent(t, feedNick(bot, ":srv 001 kb_ :Welcome"))
	if got := bot.getNick(); got != "kb_" {
		t.Errorf("bot tracks nick %q, want kb_", got)
	}
	// still held when we ask for it back, and a channel held after a split
	expectSent(t, feedNick(bot, ":srv 437 kb_ kb :Nick/channel is temporarily unavailable"))
	expectSent(t, feedNick(bot, ":srv 437 kb_ #chan :Nick/channel is temporarily unavailable"))
	if strings.Contains(logs.all(), "nick change error") {
		t.Error("a 437 for our own nick or a channel was logged as a nick change error")
	}
	// a nick change to a held nick is one
	expectSent(t, feedNick(bot, ":srv 437 kb_ other :Nick/channel is temporarily unavailable"))
	if !strings.Contains(logs.all(), "nick change error") {
		t.Error("437 for a nick change after registration wasn't logged")
	}
}

// A server that cuts long nicks registers us with the cut one. The bot kept
// the nick it sent, so it didn't know its own JOIN, NICK or CHGHOST
func TestWelcomeNickCut(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kittyhelper", &logs)
	bot.regainNickInterval = time.Millisecond
	t.Cleanup(func() { close(bot.sessionDone) })
	expectSent(t, feedNick(bot, ":srv 001 kittyhelp :Welcome"))
	if got := bot.getNick(); got != "kittyhelp" {
		t.Errorf("bot tracks nick %q, want kittyhelp", got)
	}
	if got := bot.Prefix().Name; got != "kittyhelp" {
		t.Errorf("prefix name %q, want kittyhelp", got)
	}
	if !getPrefix.Condition(bot, parseMessage(":kittyhelp!~kb@198.51.100.7 JOIN #test")) {
		t.Error("the bot's own JOIN wasn't recognized")
	}
	if !strings.Contains(logs.all(), "registered with another nick than sent") {
		t.Error("the cut nick wasn't logged")
	}
	// It wasn't taken, asking for it would only get it cut again
	time.Sleep(50 * time.Millisecond)
	expectSent(t, sent(bot))
}

// Our long nick taken on a server that cuts nicks: failed attempts to get
// it back name the cut nick, and were logged as errors every time
func TestRegainCutNick(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kittyhelper", &logs)
	t.Cleanup(func() { close(bot.sessionDone) }) // stops asking for it back
	expectSent(t, feedNick(bot, ":srv 433 * kittyhelp :Nickname is already in use"), "NICK kittyhel_")
	expectSent(t, feedNick(bot, ":srv 001 kittyhel_ :Welcome"))
	expectSent(t, feedNick(bot, ":srv 433 kittyhel_ kittyhelp :Nickname is already in use"))
	if strings.Contains(logs.all(), "nick change error") {
		t.Error("a failed attempt to get the cut nick back was logged as an error")
	}
}

// On a server that cuts nicks, our first other nick used to be the taken
// one again when the cut fell on an underscore: kittybot_helper cut to 9
// and kittybot+_ both are kittybot_
func TestAltNickNotTheTakenOne(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kittybot_helper", &logs)
	expectSent(t, feedNick(bot, ":srv 433 * kittybot_ :Nickname is already in use"), "NICK kittybo_")
}

// Nick errors in a registered session are left to the error log as before,
// also in a session taken over from another instance
func TestNickErrorAfterRegistration(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	expectSent(t, feedNick(bot, ":srv 001 kb :Welcome"))
	expectSent(t, feedNick(bot, ":srv 433 kb other :Nickname is already in use"))
	if !strings.Contains(logs.all(), "nick change error") {
		t.Error("433 for a nick change after registration wasn't logged")
	}

	var hlogs logCapture
	bot = registeringBot("kb", &hlogs)
	bot.restoreSession(&ircmsg.Prefix{Name: "kb", User: "~kb", Host: "h"}, map[string]bool{}, nickHandover{})
	expectSent(t, feedNick(bot, ":srv 433 kb other :Nickname is already in use"))
	if !strings.Contains(hlogs.all(), "nick change error") {
		t.Error("433 in a taken over session wasn't logged")
	}
}

// After registering with another nick the bot asks for its own back
// until it gets it, failed attempts stay out of the error log
func TestRegainNick(t *testing.T) {
	asked := 0 // only the server goroutine touches it
	addr, lines := nickServer(t, func(c net.Conn, line string) {
		switch line {
		case "NICK kb":
			asked++
			switch {
			case asked == 1:
				c.Write([]byte(":srv 433 * kb :Nickname is already in use\r\n"))
			case asked < 4:
				c.Write([]byte(":srv 433 kb_ kb :Nickname is already in use\r\n"))
			default:
				c.Write([]byte(":kb_!~kb@198.51.100.7 NICK :kb\r\n"))
			}
		case "NICK kb_":
			c.Write([]byte(":srv 001 kb_ :Welcome\r\n"))
		}
	})
	var logs logCapture
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Logger.SetHandler(logs.handler())
	})
	bot.regainNickInterval = 50 * time.Millisecond
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	eventually(t, "the nick back", func() bool { return bot.getNick() == "kb" })
	if bot.Prefix().Name != "kb" {
		t.Errorf("prefix %q after getting the nick back", bot.Prefix())
	}
	// the registration, 2 refused asks and the one that worked,
	// maybe one more that was on its way, then no more asking
	time.Sleep(300 * time.Millisecond)
	nicks := 0
	for drained := false; !drained; {
		select {
		case l := <-lines:
			if l == "NICK kb" {
				nicks++
			}
		default:
			drained = true
		}
	}
	if nicks < 4 || nicks > 5 {
		t.Errorf("sent NICK kb %d times, want 4 (or 5)", nicks)
	}
	if strings.Contains(logs.all(), "nick change error") {
		t.Error("failed attempts to get the nick back were logged as errors")
	}
	bot.Close()
	<-done
}

// A nick change some other way (SetNick) stops the asking
func TestRegainNickStopsAfterOtherChange(t *testing.T) {
	addr, lines := nickServer(t, func(c net.Conn, line string) {
		switch line {
		case "NICK kb":
			c.Write([]byte(":srv 433 * kb :Nickname is already in use\r\n"))
		case "NICK kb_":
			c.Write([]byte(":srv 001 kb_ :Welcome\r\n"))
		case "NICK other":
			c.Write([]byte(":kb_!~kb@198.51.100.7 NICK :other\r\n"))
		}
	})
	bot := NewBot(addr, "kb", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	bot.regainNickInterval = 50 * time.Millisecond
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "NICK kb_")
	eventually(t, "registration", func() bool {
		bot.mu.Lock()
		defer bot.mu.Unlock()
		return bot.nickState.registered
	})
	bot.SetNick("other")
	eventually(t, "the nick change", func() bool { return bot.getNick() == "other" })
	quiet := time.After(300 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case l := <-lines:
			if l == "NICK kb" {
				t.Fatal("still asking for the nick after it was changed to another one")
			}
		case <-quiet:
			waiting = false
		}
	}
	bot.Close()
	<-done
}

func TestAltNickNames(t *testing.T) {
	for _, tc := range []struct {
		nick  string
		n     int
		limit int
		want  string
	}{
		{"kb", 1, 0, "kb_"},
		{"kb", 2, 0, "kb_2"},
		{"kb", 10, 0, "kb_10"},
		{"kitty", 1, 5, "kitt_"},
		{"kitty", 2, 5, "kit_2"},
		{"kitty", 10, 5, "ki_10"},
		{"kb", 10, 3, "k_10"},
		// shortened, these came out as the taken nick cut to the limit
		{"kittybot_helper", 1, 9, "kittybo_"},
		{"bot_2_backup", 2, 5, "bo_2"},
		{"KittyBot_helper", 1, 9, "KittyBo_"},
		// the limit isn't known yet, the nick isn't shortened
		{"kittybot_helper", 1, 0, "kittybot_helper_"},
	} {
		if got := altNick(tc.nick, tc.n, tc.limit); got != tc.want {
			t.Errorf("altNick(%q, %d, %d) = %q, want %q", tc.nick, tc.n, tc.limit, got, tc.want)
		}
	}
}
