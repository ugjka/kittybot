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

// Reading the Joined field while Run puts a new channel in its place is
// a data race, JoinedChan is the safe way to get it
func TestJoinedChanWhileRunning(t *testing.T) {
	addr, lines, conns := welcomeServer(t)
	bot := NewBot(addr, "kb", func(b *Bot) { b.ThrottleDelay = time.Millisecond })
	stop := make(chan struct{})
	watched := make(chan int)
	go func() {
		seen := make(map[<-chan struct{}]bool)
		for {
			select {
			case <-stop:
				watched <- len(seen)
				return
			default:
			}
			ch := bot.JoinedChan()
			select {
			case <-ch:
				seen[ch] = true
			default:
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	for run := 1; run <= 3; run++ {
		joined := bot.JoinedChan()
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
		time.Sleep(10 * time.Millisecond)
		(<-conns).Close()
		<-done
	}
	close(stop)
	if n := <-watched; n == 0 {
		t.Error("the watcher never saw Joined fire")
	}
}
