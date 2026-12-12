package kitty

import (
	"testing"
	"time"
)

// Joined used to fire only for the first session: on a reconnect
// it was closed already, so waiting on it returned before the joins
func TestJoinedFiresOnReconnect(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	for run := 1; run <= 3; run++ {
		joined := bot.Joined
		select {
		case <-joined:
			t.Fatalf("run %d: Joined fired before the bot connected", run)
		default:
		}
		done := make(chan struct{})
		go func() {
			bot.Run()
			close(done)
		}()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: Joined never fired", run)
		}
		waitFor(t, lines, "JOIN #test")
		(<-conns).Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: Run() did not return", run)
		}
	}
}
