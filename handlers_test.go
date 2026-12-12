package kitty

import (
	"bufio"
	"fmt"
	"net"
	"testing"
	"time"
)

// AddTrigger used to race with message dispatch, run with -race to catch it
func TestAddTriggerWhileRunning(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conns := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			conns <- c
		}
	}()
	bot := NewBot(ln.Addr().String(), "latebot", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	var c net.Conn
	select {
	case c = <-conns:
	case <-time.After(5 * time.Second):
		t.Fatal("bot never connected")
	}
	defer c.Close()

	// Keep the bot busy dispatching while triggers get added
	flooded := make(chan struct{})
	go func() {
		w := bufio.NewWriter(c)
		for i := 0; i < 500; i++ {
			fmt.Fprintf(w, ":alice!a@h PRIVMSG #chan :%d\r\n", i)
		}
		w.Flush()
		close(flooded)
	}()
	for i := 0; i < 50; i++ {
		bot.AddTrigger(Trigger{
			Condition: func(*Bot, *Message) bool { return false },
			Action:    func(*Bot, *Message) {},
		})
	}
	fired := make(chan struct{}, 1)
	bot.AddTrigger(Trigger{
		Condition: func(b *Bot, m *Message) bool { return m.Command == "PRIVMSG" && m.Content == "!late" },
		Action: func(b *Bot, m *Message) {
			select {
			case fired <- struct{}{}:
			default:
			}
		},
	})
	<-flooded
	c.Write([]byte(":alice!a@h PRIVMSG #chan :!late\r\n"))
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Error("trigger added while running never fired")
	}
	bot.Close()
	<-done
}
