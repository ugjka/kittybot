package kitty

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func capBot(sasl bool, pass string) *Bot {
	bot := NewBot("irc.example.org:6667", "capbot")
	// pretend a session is up, so Send queues instead of dropping
	bot.outgoing = make(chan string, 16)
	bot.sessionDone = make(chan struct{})
	bot.capHandler.reset()
	if sasl {
		bot.capHandler.saslEnable()
		bot.capHandler.saslCreds("capbot", pass)
	}
	return bot
}

// feed hands one server line to the CAP handler and returns what it sent
func feed(bot *Bot, line string) []string {
	bot.capHandler.Handle(bot, parseMessage(line))
	var out []string
	for {
		select {
		case l := <-bot.outgoing:
			out = append(out, l)
		default:
			return out
		}
	}
}

func expectSent(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

func TestCapACK(t *testing.T) {
	bot := capBot(false, "")
	expectSent(t, feed(bot, ":srv CAP * LS :multi-prefix foo "), "CAP REQ :multi-prefix")
	if enabled, present := bot.CapStatus(CapMultiPrefix); enabled || !present {
		t.Errorf("before ACK: CapStatus = %v, %v, want false, true", enabled, present)
	}
	expectSent(t, feed(bot, ":srv CAP * ACK :multi-prefix"), "CAP END")
	if enabled, present := bot.CapStatus(CapMultiPrefix); !enabled || !present {
		t.Errorf("after ACK: CapStatus = %v, %v, want true, true", enabled, present)
	}
	if _, present := bot.CapStatus(""); present {
		t.Error("trailing space in CAP LS produced an empty cap")
	}
}

func TestCapNAKEndsNegotiation(t *testing.T) {
	bot := capBot(false, "")
	expectSent(t, feed(bot, ":srv CAP * LS :multi-prefix away-notify"), "CAP REQ :multi-prefix away-notify")
	expectSent(t, feed(bot, ":srv CAP * NAK :multi-prefix away-notify"), "CAP END")
	if enabled, present := bot.CapStatus(CapMultiPrefix); enabled || !present {
		t.Errorf("after NAK: CapStatus = %v, %v, want false, true", enabled, present)
	}
}

func TestCapNothingToRequest(t *testing.T) {
	bot := capBot(false, "")
	expectSent(t, feed(bot, ":srv CAP * LS :foo bar"), "CAP END")
}

func TestSASLNotOffered(t *testing.T) {
	bot := capBot(true, "secret")
	expectSent(t, feed(bot, ":srv CAP * LS :multi-prefix"), "CAP REQ :multi-prefix")
	expectSent(t, feed(bot, ":srv CAP * ACK :multi-prefix"), "CAP END")
}

func TestSASLLongPasswordIsChunked(t *testing.T) {
	pass := strings.Repeat("p", 600)
	bot := capBot(true, pass)
	expectSent(t, feed(bot, ":srv CAP * LS :sasl"), "CAP REQ :sasl")
	expectSent(t, feed(bot, ":srv CAP * ACK :sasl"), "AUTHENTICATE PLAIN")
	var payload string
	for _, l := range feed(bot, "AUTHENTICATE +") {
		chunk := strings.TrimPrefix(l, "AUTHENTICATE ")
		if len(chunk) > 400 {
			t.Fatalf("AUTHENTICATE line carries %d bytes, max is 400", len(chunk))
		}
		if chunk != "+" {
			payload += chunk
		}
	}
	creds, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	if want := "capbot\x00capbot\x00" + pass; string(creds) != want {
		t.Fatalf("reassembled credentials don't match")
	}
	expectSent(t, feed(bot, ":srv 903 capbot :SASL authentication successful"), "CAP END")
}

func TestSASLErrorsEndNegotiation(t *testing.T) {
	for _, numeric := range []string{"902", "904", "905", "906", "907"} {
		bot := capBot(true, "secret")
		feed(bot, ":srv CAP * LS :sasl")
		feed(bot, ":srv CAP * ACK :sasl")
		feed(bot, "AUTHENTICATE +")
		got := feed(bot, fmt.Sprintf(":srv %s capbot :SASL error", numeric))
		if !reflect.DeepEqual(got, []string{"CAP END"}) {
			t.Errorf("after %s: sent %q, want CAP END", numeric, got)
		}
	}
}

func TestAuthenticateLines(t *testing.T) {
	for _, tc := range []struct {
		size  int
		lines int
		plus  bool // ends with "AUTHENTICATE +"
	}{
		{0, 1, true}, {10, 1, false}, {399, 1, false}, {400, 2, true},
		{424, 2, false}, {800, 3, true}, {801, 3, false},
	} {
		got := authenticateLines(strings.Repeat("A", tc.size))
		if len(got) != tc.lines || (got[len(got)-1] == "AUTHENTICATE +") != tc.plus {
			t.Errorf("payload of %d bytes: got %d lines ending %q", tc.size, len(got), got[len(got)-1])
		}
	}
}
