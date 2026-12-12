package kitty

import (
	"reflect"
	"strings"
	"testing"
)

// Action wrapped the whole text once and then split it, so a second line
// or the rest of a long one went out without the CTCP framing
func TestActionFraming(t *testing.T) {
	bot := liveBot()
	bot.Action("#c", "waves\nsmiles")
	want := []string{"PRIVMSG #c :\x01ACTION waves\x01", "PRIVMSG #c :\x01ACTION smiles\x01"}
	if got := sent(bot); !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}

	// \x01 in the text would end the action early
	bot.Action("#c", "a\x01b")
	want = []string{"PRIVMSG #c :\x01ACTION ab\x01"}
	if got := sent(bot); !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}

	long := strings.Repeat("ā", 600)
	bot.Action("#c", long)
	var text string
	lines := sent(bot)
	if len(lines) < 2 {
		t.Fatalf("a long action went out as %d line(s)", len(lines))
	}
	for _, l := range lines {
		body := strings.TrimPrefix(l, "PRIVMSG #c :\x01ACTION ")
		if body == l || !strings.HasSuffix(body, "\x01") {
			t.Fatalf("part without the CTCP framing: %q", l)
		}
		// as the server relays it, with our prefix
		if relayed := ":" + bot.Prefix().String() + " " + l; len(relayed) > 510 {
			t.Errorf("part is %d bytes relayed, the limit is 510", len(relayed))
		}
		text += strings.TrimSuffix(body, "\x01")
	}
	if text != long {
		t.Error("the parts don't add up to the text")
	}
}
