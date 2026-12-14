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
