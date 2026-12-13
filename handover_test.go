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

	var out bytes.Buffer
	if err := bot.writeHandover(&out); err != nil {
		t.Fatal(err)
	}
	// An older instance reads the first two lines as before
	lines := strings.Split(out.String(), "\n")
	if len(lines) < 2 || lines[0] != bot.Prefix().String() {
		t.Fatalf("handover %q doesn't start with the prefix", out.String())
	}
	var caps map[string]bool
	if err := json.Unmarshal([]byte(lines[1]), &caps); err != nil || !caps["sasl"] {
		t.Errorf("second line %q isn't the caps: %v", lines[1], err)
	}

	prefix, caps, nh, err := readHandover(&out)
	if err != nil {
		t.Fatal(err)
	}
	if prefix.Name != "kb_" || !caps["sasl"] || nh != (nickHandover{Alt: "kb_"}) {
		t.Errorf("read prefix %q, caps %v, nick state %+v", prefix, caps, nh)
	}

	// From an older instance, or with a bad nick state: no asking for the nick
	for _, in := range []string{
		"kb_!~kb@h\n{\"sasl\":true}\n",
		"kb_!~kb@h\n{\"sasl\":true}\nnot json\n",
	} {
		prefix, caps, nh, err := readHandover(strings.NewReader(in))
		if err != nil || prefix.String() != "kb_!~kb@h" || !caps["sasl"] || nh != (nickHandover{}) {
			t.Errorf("readHandover(%q) = %q, %v, %+v, %v", in, prefix, caps, nh, err)
		}
	}
	for _, in := range []string{"", "kb_!~kb@h\n", "kb_!~kb@h\nnot json\n"} {
		if _, _, _, err := readHandover(strings.NewReader(in)); err == nil {
			t.Errorf("readHandover(%q) took a broken handover", in)
		}
	}
}

// An older instance reads two lines and closes the socket. The nick state
// written after that failed with a broken pipe, crashing the instance
// handing over
func TestHandoverToOlderInstance(t *testing.T) {
	var logs logCapture
	bot := registeringBot("kb", &logs)
	w, r := net.Pipe()
	defer w.Close()
	go func() {
		sc := bufio.NewScanner(r)
		sc.Scan()
		sc.Scan()
		r.Close()
	}()
	if err := bot.writeHandover(w); err != nil {
		t.Errorf("handover to an older instance: %v", err)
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
