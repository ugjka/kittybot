package kitty

import (
	"strings"
	"testing"
	"time"
)

// A trigger reading m.Name on a line without a prefix (like PING)
// panicked in its own goroutine and took the whole program down
func TestTriggerPanicDoesNotCrash(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	var logs logCapture
	bot := NewBot(addr, "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Logger.SetHandler(logs.handler())
	})
	bot.AddTrigger(Trigger{
		Condition: func(bot *Bot, m *Message) bool {
			return m.Name == "ugjka" && m.Command == "PRIVMSG"
		},
		Action: func(bot *Bot, m *Message) {
			bot.Reply(m, "hi ugjka")
		},
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitFor(t, lines, "JOIN #test")
	c := <-conns
	c.Write([]byte("PING :prefixless\r\n"))
	waitFor(t, lines, "PONG :prefixless")
	c.Write([]byte(":ugjka!u@h PRIVMSG #test :hello\r\n"))
	waitFor(t, lines, "PRIVMSG #test :hi ugjka")
	eventually(t, "the panic in the log", func() bool {
		all := logs.all()
		return strings.Contains(all, "handler panicked") && strings.Contains(all, "PING :prefixless")
	})
	c.Close()
	<-done
}
