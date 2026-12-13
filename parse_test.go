package kitty

import (
	"testing"

	"github.com/ugjka/ircmsg"
)

var malformedLines = []string{
	"", " ", ":srv.example", "@tagonly", "@a=b :srv", "@a ", "@a  ", "@a=b ", "@a :srv ",
	// since ircmsg v0.0.5 the command must be letters or three digits
	"PRIV1MSG #chan :hi", "PRIV-MSG #chan :hi", ":srv.example 0001 kittybot :hi", ":srv.example 01 kittybot :hi",
}

// Lines ircmsg v0.0.4 rejected and v0.0.5 parses: a one-letter command
// is one, and tags with an empty key are skipped (IRCv3 forbids
// rejecting a message for an invalid tag key)
var shortLines = []string{"x", "@;; x"}

func TestParseMessageMalformed(t *testing.T) {
	for _, raw := range malformedLines {
		if m := parseMessage(raw); m != nil {
			t.Errorf("parseMessage(%q) = %+v, want nil", raw, m)
		}
	}
}

func TestParseMessageShort(t *testing.T) {
	for _, raw := range shortLines {
		m := parseMessage(raw)
		if m == nil {
			t.Errorf("parseMessage(%q) = nil, want command X", raw)
			continue
		}
		if m.Command != "X" || len(m.Params) != 0 || len(m.Tags) != 0 || m.From != "" || m.To != "" || m.Content != "" {
			t.Errorf("parseMessage(%q) = %+v %+v, want command X and nothing else", raw, m, m.Message)
		}
	}
}

// ircmsg v0.0.3 panicked on some of these, which parseMessage only hid with
// recover. Call it directly so a downgrade shows up here
func TestIrcmsgParseDoesNotPanic(t *testing.T) {
	for _, raw := range append(append([]string{}, malformedLines...), shortLines...) {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ircmsg.ParseMessage(%q) panicked: %v", raw, r)
				}
			}()
			ircmsg.ParseMessage(raw)
		}()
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

// Tag values are unescaped as IRCv3 says: v0.0.3 got "\\" wrong
func TestParseMessageTags(t *testing.T) {
	m := parseMessage(`@account=a\\b;label=x\sy\:z;+draft/reply=\\s :nick!user@host PRIVMSG #chan :hi`)
	if m == nil {
		t.Fatal("parseMessage returned nil for a tagged PRIVMSG")
	}
	for key, want := range map[string]string{
		"account":      `a\b`,
		"label":        "x y;z",
		"+draft/reply": `\s`,
	} {
		if got, ok := m.GetTag(key); !ok || got != want {
			t.Errorf("GetTag(%q) = %q, %v, want %q", key, got, ok, want)
		}
	}
	if m.To != "#chan" || m.From != "nick" || m.Content != "hi" {
		t.Errorf("got To=%q From=%q Content=%q", m.To, m.From, m.Content)
	}
}

func TestGetPrefixWithoutPrefix(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	if getPrefix.Condition(bot, parseMessage("JOIN #chan")) {
		t.Error("getPrefix matched a JOIN without a prefix")
	}
}
