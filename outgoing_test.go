package kitty

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// Lines queued in one session used to be sent on the next connection,
// ahead of registration, and Send blocked forever once the queue filled
func TestNoStaleLinesAfterReconnect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
		}
	}()
	// lineReader reads what the bot sends on one connection
	type lineReader struct {
		lines chan string
		err   error // why reading stopped, set before lines is closed
	}
	readLines := func(c net.Conn) *lineReader {
		r := &lineReader{lines: make(chan string, 1024)}
		go func() {
			sc := bufio.NewScanner(c)
			for sc.Scan() {
				r.lines <- sc.Text()
			}
			r.err = sc.Err()
			close(r.lines)
		}()
		return r
	}
	waitFor := func(r *lineReader, prefix string) []string {
		var seen []string
		timeout := time.After(5 * time.Second)
		for {
			select {
			case l, ok := <-r.lines:
				if !ok {
					t.Fatalf("connection closed waiting for %q (read error: %v), got %q", prefix, r.err, seen)
				}
				seen = append(seen, l)
				if strings.HasPrefix(l, prefix) {
					return seen
				}
			case <-timeout:
				t.Fatalf("timed out waiting for %q, got %q", prefix, seen)
			}
		}
	}

	bot := NewBot(ln.Addr().String(), "stalebot", func(b *Bot) { b.ThrottleDelay = 5 * time.Millisecond })
	floodDone := make(chan struct{})
	bot.AddTrigger(Trigger{
		Condition: func(b *Bot, m *Message) bool { return m.Command == "PRIVMSG" && m.Content == "!flood" },
		Action: func(b *Bot, m *Message) {
			for i := 0; i < 40; i++ {
				b.Msg("#chan", fmt.Sprintf("reply %d from the first session", i))
			}
			close(floodDone)
		},
	})
	runDone := make(chan struct{}, 2)
	go func() {
		bot.Run()
		runDone <- struct{}{}
	}()

	c1 := <-conns
	in1 := readLines(c1)
	waitFor(in1, "NICK")
	c1.Write([]byte(":alice!a@h PRIVMSG #chan :!flood\r\n"))
	waitFor(in1, "PRIVMSG #chan :reply 2 ")
	c1.Close() // drop the connection in the middle of the reply
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("first Run() did not return")
	}
	select {
	case <-floodDone:
	case <-time.After(2 * time.Second):
		t.Fatal("trigger is stuck in Send after the connection dropped")
	}

	go func() {
		bot.Run()
		runDone <- struct{}{}
	}()
	c2 := <-conns
	in2 := readLines(c2)
	seen := waitFor(in2, "NICK")
	if seen[0] != "CAP LS" {
		t.Errorf("first line on the new connection is %q, want CAP LS", seen[0])
	}
	for _, l := range seen {
		if strings.Contains(l, "first session") {
			t.Errorf("line from the first session sent on the new connection: %q", l)
		}
	}
	bot.Close()
	<-runDone
}

func TestSendWithoutConnectionDoesNotBlock(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "sendbot")
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			bot.Msg("#chan", "nobody is listening")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Send blocked while the bot was not connected")
	}
}
