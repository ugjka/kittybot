package kitty

import (
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// linesUntil returns what the server got up to and including want
func linesUntil(t *testing.T, lines <-chan string, want string) []string {
	t.Helper()
	var got []string
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, readErrorLine) {
				t.Fatal(l)
			}
			got = append(got, l)
			if l == want {
				return got
			}
		case <-timeout:
			t.Fatalf("server never got %q, got %q", want, got)
		}
	}
}

// Connect commands go out when the server has welcomed the bot,
// in order and before the JOINs, on every connection
func TestConnectCommands(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.ConnectCommands = []string{"PRIVMSG NickServ :IDENTIFY kb hunter2", "MODE kb +i"}
	})
	bot.connectCommandPause = time.Millisecond
	want := []string{"PRIVMSG NickServ :IDENTIFY kb hunter2", "MODE kb +i", "JOIN #test"}
	for run := 1; run <= 2; run++ {
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		got := linesUntil(t, lines, "JOIN #test")
		// welcomeServer welcomes the bot when it gets its NICK
		var welcomed []string
		for i, l := range got {
			if l == "NICK kb" {
				welcomed = got[i+1:]
			}
		}
		if !reflect.DeepEqual(welcomed, want) {
			t.Errorf("run %d: after NICK the server got %q, want %q", run, welcomed, want)
		}
		(<-conns).Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: Run() did not return", run)
		}
	}
}

// They wait for the welcome, NickServ isn't there
// for a client that hasn't registered yet
func TestConnectCommandsWaitForWelcome(t *testing.T) {
	const login = "PRIVMSG NickServ :IDENTIFY kb hunter2"
	registering := make(chan net.Conn, 1)
	addr, lines := nickServer(t, func(c net.Conn, line string) {
		if line == "NICK kb" {
			registering <- c
		}
	})
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.ConnectCommands = []string{login}
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	var c net.Conn
	select {
	case c = <-registering:
	case <-time.After(5 * time.Second):
		t.Fatal("the bot never sent its NICK")
	}
	quiet := time.After(200 * time.Millisecond)
	for waiting := true; waiting; {
		select {
		case l := <-lines:
			if l == login {
				t.Fatalf("sent %q before the server welcomed the bot", l)
			}
		case <-quiet:
			waiting = false
		}
	}
	c.Write([]byte(":srv 001 kb :Welcome\r\n"))
	waitFor(t, lines, login)
	bot.Close()
	<-done
}

// The bot pauses after each connect command, also before the JOINs,
// so services have time to log it in
func TestConnectCommandsPause(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.ConnectCommands = []string{"PRIVMSG NickServ :IDENTIFY kb hunter2", "MODE kb +i"}
	})
	const pause = 300 * time.Millisecond
	bot.connectCommandPause = pause
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	var times []time.Time
	for _, want := range []string{"PRIVMSG NickServ :IDENTIFY kb hunter2", "MODE kb +i", "JOIN #test"} {
		waitFor(t, lines, want)
		times = append(times, time.Now())
	}
	// less than the pause, as the first line may have been late
	const least = pause * 2 / 3
	if gap := times[1].Sub(times[0]); gap < least {
		t.Errorf("the second command came %v after the first, want a pause of %v", gap, pause)
	}
	if gap := times[2].Sub(times[1]); gap < least {
		t.Errorf("the JOIN came %v after the last command, want a pause of %v", gap, pause)
	}
	(<-conns).Close()
	<-done
}

// The session ending stops the pause. What's left would go to the next
// session, and there's nothing to join, so Joined doesn't fire
func TestConnectCommandPauseStops(t *testing.T) {
	bot := liveBot()
	bot.ConnectCommands = []string{"PRIVMSG NickServ :IDENTIFY kb hunter2", "MODE kb +i"}
	bot.reset()
	bot.connectCommandPause = time.Hour
	handled := make(chan struct{})
	go func() {
		joinChannels.Handle(bot, parseMessage(":srv 001 kittybot :Welcome"))
		close(handled)
	}()
	select {
	case l := <-bot.outgoing:
		if l != "PRIVMSG NickServ :IDENTIFY kb hunter2" {
			t.Fatalf("sent %q, want the first connect command", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first connect command was never sent")
	}
	close(bot.sessionDone)
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("the pause went on after the session ended")
	}
	expectSent(t, sent(bot))
	select {
	case <-bot.JoinedChan():
		t.Error("Joined fired for a session that ended before joining")
	default:
	}
}
