package kitty

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ugjka/ircmsg"
)

// The handover must work with an older instance on either side
func TestHandoverCompat(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	t.Cleanup(func() { close(bot.sessionDone) }) // stops asking for kb back
	feedNick(bot, ":srv 433 * kb :Nickname is already in use")
	feedNick(bot, ":srv 001 kb_ :Welcome")
	bot.capHandler.capsEnabled = map[string]bool{"sasl": true}

	// Any bytes at all: a line cut anywhere, not even valid UTF-8
	unread := []byte(":alice!a@h PRIVMSG #c :caf\xe9 \r")
	var out bytes.Buffer
	if err := bot.writeHandover(&out, unread); err != nil {
		t.Fatal(err)
	}
	// An older instance reads the first two or three lines as before
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 3 || lines[0] != bot.Prefix().String() {
		t.Fatalf("handover %q doesn't start with the prefix", out.String())
	}
	var caps map[string]bool
	if err := json.Unmarshal([]byte(lines[1]), &caps); err != nil || !caps["sasl"] {
		t.Errorf("second line %q isn't the caps: %v", lines[1], err)
	}
	var nh nickHandover
	if err := json.Unmarshal([]byte(lines[2]), &nh); err != nil || nh != (nickHandover{Alt: "kb_"}) {
		t.Errorf("third line %q isn't the nick state: %v", lines[2], err)
	}

	prefix, caps, nh, got, err := readHandover(&out)
	if err != nil {
		t.Fatal(err)
	}
	if prefix.Name != "kb_" || !caps["sasl"] || nh != (nickHandover{Alt: "kb_"}) || !bytes.Equal(got, unread) {
		t.Errorf("read prefix %q, caps %v, nick state %+v, unread %q", prefix, caps, nh, got)
	}

	// From an older instance, or with a bad nick state: no asking for
	// the nick. Bad unread bytes are left out
	for _, in := range []string{
		"kb_!~kb@h\n{\"sasl\":true}\n",
		"kb_!~kb@h\n{\"sasl\":true}\nnot json\n",
		"kb_!~kb@h\n{\"sasl\":true}\n{}\n",
		"kb_!~kb@h\n{\"sasl\":true}\n{}\nnot json\n",
		"kb_!~kb@h\n{\"sasl\":true}\n{}\n{}\n",
	} {
		prefix, caps, nh, unread, err := readHandover(strings.NewReader(in))
		if err != nil || prefix.String() != "kb_!~kb@h" || !caps["sasl"] || nh != (nickHandover{}) || unread != nil {
			t.Errorf("readHandover(%q) = %q, %v, %+v, %q, %v", in, prefix, caps, nh, unread, err)
		}
	}
	for _, in := range []string{"", "kb_!~kb@h\n", "kb_!~kb@h\nnot json\n"} {
		if _, _, _, _, err := readHandover(strings.NewReader(in)); err == nil {
			t.Errorf("readHandover(%q) took a broken handover", in)
		}
	}
}

// The reader holds up to bufio.MaxScanTokenSize bytes of a line,
// readHandover's default line limit was too short for them in base64
func TestHandoverLongUnread(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	unread := bytes.Repeat([]byte("x"), bufio.MaxScanTokenSize)
	var out bytes.Buffer
	if err := bot.writeHandover(&out, unread); err != nil {
		t.Fatal(err)
	}
	_, _, _, got, err := readHandover(&out)
	if err != nil || !bytes.Equal(got, unread) {
		t.Errorf("got %d unread bytes, want %d: %v", len(got), len(unread), err)
	}
}

// An older instance reads two or three lines and closes the socket. The
// nick state written after that failed with a broken pipe, crashing the
// instance handing over
func TestHandoverToOlderInstance(t *testing.T) {
	for _, n := range []int{2, 3} {
		n := n
		var logs logCapture
		bot := registeringBot("kb", &logs)
		w, r := net.Pipe()
		readErr := make(chan error, 1)
		go func() {
			sc := bufio.NewScanner(r)
			for i := 0; i < n && sc.Scan(); i++ {
			}
			r.Close()
			readErr <- sc.Err()
		}()
		if err := bot.writeHandover(w, []byte(":alice!a@h PRIVMSG")); err != nil {
			t.Errorf("handover to an older instance reading %d lines: %v", n, err)
		}
		w.Close()
		if err := <-readErr; err != nil {
			t.Errorf("the older instance's read: %v", err)
		}
	}
}

// Only a bot still on its other nick hands over asking for its own back
func TestNickHandover(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	t.Cleanup(func() { close(bot.sessionDone) })
	feedNick(bot, ":srv 433 * kb :Nickname is already in use")
	feedNick(bot, ":srv 001 kb_ :Welcome")
	if nh := bot.nickHandover(); nh != (nickHandover{Alt: "kb_"}) {
		t.Errorf("on the other nick: %+v", nh)
	}
	setNick.Handle(bot, parseMessage(":kb_!~kb@h NICK :other"))
	if nh := bot.nickHandover(); nh.Alt != "" {
		t.Errorf("after changing to another nick: %+v", nh)
	}
}

func TestRestoreSessionAsksForNick(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	bot.regainNickInterval = time.Millisecond
	done := bot.sessionDone
	t.Cleanup(func() { close(done) })
	bot.restoreSession(&ircmsg.Prefix{Name: "kb_", User: "~kb", Host: "h"}, map[string]bool{}, nickHandover{Alt: "kb_", Limit: 9})
	eventually(t, "asking for kb back", func() bool {
		for _, l := range sent(bot) {
			if l == "NICK kb" {
				return true
			}
		}
		return false
	})
	bot.mu.Lock()
	st := bot.nickState
	bot.mu.Unlock()
	if want := (nickState{tried: "kb", registered: true, limit: 9, alt: "kb_"}); !reflect.DeepEqual(st, want) {
		t.Errorf("nick state %+v, want %+v", st, want)
	}

	// Not on the nick handed over: nothing to ask for
	bot = registeringBot("kb", &logs)
	bot.regainNickInterval = time.Millisecond
	done2 := bot.sessionDone
	t.Cleanup(func() { close(done2) })
	bot.restoreSession(&ircmsg.Prefix{Name: "other", User: "~kb", Host: "h"}, map[string]bool{}, nickHandover{Alt: "kb_"})
	time.Sleep(50 * time.Millisecond)
	expectSent(t, sent(bot))
}
