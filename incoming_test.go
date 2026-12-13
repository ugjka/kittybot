package kitty

import (
	"bufio"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestScanFullLines(t *testing.T) {
	for _, tc := range []struct {
		in      string
		lines   []string
		partial string
	}{
		{"a\r\nb\nc", []string{"a", "b"}, "c"},
		{"a\r\nb\n", []string{"a", "b"}, ""},
		{"a\r\n\r", []string{"a"}, "\r"},
		{"no line ending", nil, "no line ending"},
		{"", nil, ""},
	} {
		var partial []byte
		sc := bufio.NewScanner(strings.NewReader(tc.in))
		sc.Split(scanFullLines(&partial))
		var lines []string
		for sc.Scan() {
			lines = append(lines, sc.Text())
		}
		if !reflect.DeepEqual(lines, tc.lines) || string(partial) != tc.partial {
			t.Errorf("%q: lines %q, partial %q, want %q, %q", tc.in, lines, partial, tc.lines, tc.partial)
		}
	}
}

// A connection that ended in the middle of a line used to have that
// line handled, cut short
func TestUnfinishedLineDropped(t *testing.T) {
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
		c.Write([]byte(":alice!a@h PRIVMSG #c :whole\r\n:alice!a@h PRIVMSG #c :!kick bo"))
		c.Close()
	}()
	var logs logCapture
	bot := NewBot(ln.Addr().String(), "cutbot", func(b *Bot) { b.Logger.SetHandler(logs.handler()) })
	got := make(chan string, 16)
	bot.AddTrigger(Trigger{
		Condition: func(b *Bot, m *Message) bool { return m.Command == "PRIVMSG" },
		Action:    func(b *Bot, m *Message) { got <- m.Content },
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
		t.Fatal("Run() didn't return when the server closed")
	}
	if c := <-got; c != "whole" {
		t.Errorf("got %q, want the whole line first", c)
	}
	select {
	case c := <-got:
		t.Errorf("handled %q from a line the server didn't finish", c)
	case <-time.After(100 * time.Millisecond):
	}
	if !strings.Contains(logs.all(), "dropped a line the server didn't finish") {
		t.Error("dropping the line wasn't logged")
	}
}
