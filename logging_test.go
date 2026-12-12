package kitty

import (
	"bufio"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	log "gopkg.in/inconshreveable/log15.v2"
)

// logCapture keeps every record, formatted, at every level
type logCapture struct {
	mu   sync.Mutex
	logs []string
}

func (c *logCapture) handler() log.Handler {
	return log.FuncHandler(func(r *log.Record) error {
		c.mu.Lock()
		c.logs = append(c.logs, string(log.LogfmtFormat().Format(r)))
		c.mu.Unlock()
		return nil
	})
}

func (c *logCapture) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.logs, "")
}

// NewBot used to replace the logger after running the options,
// so an option setting it up had no effect
func TestLoggerFromOption(t *testing.T) {
	var c logCapture
	bot := NewBot("irc.example.org:6667", "kittybot", func(b *Bot) { b.Logger.SetHandler(c.handler()) })
	bot.Info("from the option's handler")
	if !strings.Contains(c.all(), "from the option's handler") {
		t.Error("the handler set in an option got replaced")
	}

	own := log.New("bot", "mine")
	bot = NewBot("irc.example.org:6667", "kittybot", func(b *Bot) { b.Logger = own })
	if bot.Logger != own {
		t.Error("the logger set in an option got replaced")
	}

	bot = NewBot("irc.example.org:6667", "kittybot", func(b *Bot) { b.Logger = nil })
	if bot.Logger == nil {
		t.Fatal("an option clearing the logger leaves the bot without one")
	}
	bot.Info("dropped")
}

func TestLoggable(t *testing.T) {
	for _, tc := range []struct{ line, want string }{
		{"PASS hunter2", "PASS <redacted>"},
		{"pass hunter2", "pass <redacted>"},
		{"OPER admin hunter2", "OPER <redacted>"},
		{"AUTHENTICATE a2IAa2IAaHVudGVyMg==", "AUTHENTICATE <redacted>"},
		{"AUTHENTICATE PLAIN", "AUTHENTICATE PLAIN"},
		{"AUTHENTICATE +", "AUTHENTICATE +"},
		{"PASS", "PASS"},
		{"PRIVMSG #c :PASS hunter2", "PRIVMSG #c :PASS hunter2"},
		{"NICK kittybot", "NICK kittybot"},
	} {
		if got := loggable(tc.line); got != tc.want {
			t.Errorf("loggable(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

// The debug log showed the server password, the SASL payload and
// OPER passwords as they were sent
func TestCredentialsNotLogged(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 16)
	readErr := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			readErr <- err
			return
		}
		defer c.Close()
		reply := func(l string) { c.Write([]byte(l + "\r\n")) }
		sc := bufio.NewScanner(c)
		for sc.Scan() {
			l := sc.Text()
			switch {
			case l == "CAP LS":
				reply(":srv CAP * LS :sasl")
			case strings.HasPrefix(l, "CAP REQ :"):
				reply(":srv CAP * ACK :" + strings.TrimPrefix(l, "CAP REQ :"))
			case l == "AUTHENTICATE PLAIN":
				reply("AUTHENTICATE +")
			case strings.HasPrefix(l, "AUTHENTICATE "):
				reply(":srv 903 kb :SASL authentication successful")
			case l == "CAP END":
				reply(":srv 001 kb :Welcome")
			}
			got <- l
		}
		readErr <- sc.Err()
	}()
	waitLine := func(want string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for {
			select {
			case l := <-got:
				if l == want {
					return
				}
			case err := <-readErr:
				t.Fatalf("connection ended before %q (read error: %v)", want, err)
			case <-timeout:
				t.Fatalf("server never got %q", want)
			}
		}
	}

	var logs logCapture
	bot := NewBot(ln.Addr().String(), "kb", func(b *Bot) {
		b.ThrottleDelay = time.Millisecond
		b.Password = "server-secret"
		b.SASL = true
		b.SASLPassword = "sasl-secret"
		b.Logger.SetHandler(logs.handler())
	})
	done := make(chan struct{})
	go func() {
		bot.Run()
		close(done)
	}()
	waitLine("PASS server-secret")
	waitLine("JOIN #test")
	bot.Send("OPER kb oper-secret")
	waitLine("OPER kb oper-secret")
	bot.Close()
	<-done
	// dropped while disconnected, and cut at a line break
	bot.Send("PASS late-secret")
	bot.Send("PASS first\nlinebreak-secret")

	all := logs.all()
	payload := base64.StdEncoding.EncodeToString([]byte("kb\x00kb\x00sasl-secret"))
	for _, secret := range []string{"secret", payload} {
		if strings.Contains(all, secret) {
			t.Errorf("logs contain %q:\n%s", secret, all)
		}
	}
	for _, want := range []string{"PASS <redacted>", "AUTHENTICATE PLAIN", "AUTHENTICATE <redacted>", "OPER <redacted>"} {
		if !strings.Contains(all, want) {
			t.Errorf("logs are missing %q, did the line get logged at all?", want)
		}
	}
	select {
	case err := <-readErr:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("read error: %v", err)
		}
	default:
	}
}
