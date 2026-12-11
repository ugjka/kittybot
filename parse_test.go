package kitty

import "testing"

func TestParseMessageMalformed(t *testing.T) {
	for _, raw := range []string{"", " ", "x", ":srv.example", "@tagonly", "@a=b :srv", "@a "} {
		if m := parseMessage(raw); m != nil {
			t.Errorf("parseMessage(%q) = %+v, want nil", raw, m)
		}
	}
}

func TestParseMessageValid(t *testing.T) {
	m := parseMessage(":nick!user@host PRIVMSG #chan :hello world")
	if m == nil {
		t.Fatal("parseMessage returned nil for a valid PRIVMSG")
	}
	if m.Command != "PRIVMSG" || m.To != "#chan" || m.From != "nick" || m.Content != "hello world" {
		t.Errorf("got Command=%q To=%q From=%q Content=%q", m.Command, m.To, m.From, m.Content)
	}
}

func TestGetPrefixWithoutPrefix(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	if getPrefix.Condition(bot, parseMessage("JOIN #chan")) {
		t.Error("getPrefix matched a JOIN without a prefix")
	}
}
