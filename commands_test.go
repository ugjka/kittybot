package kitty

import (
	"bufio"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ugjka/ircmsg"
)

// scanLines is what splitText used to do for short lines,
// minus blank lines: an empty PRIVMSG only gets an error back
func scanLines(text string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		if sc.Text() != "" {
			out = append(out, sc.Text())
		}
	}
	if err := sc.Err(); err != nil {
		panic(err)
	}
	return out
}

func TestSplitTextLineEndings(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	for _, text := range []string{
		"", "a", "a\n", "a\r\n", "a\r", "\n", "a\n\n", "a\n\nb",
		"a\r\nb\r\n", "a\n\r",
	} {
		got := bot.splitText(text, "PRIVMSG", "#chan")
		if want := scanLines(text); !reflect.DeepEqual(got, want) {
			t.Errorf("splitText(%q) = %q, want %q", text, got, want)
		}
	}
	// Unlike bufio.ScanLines a lone \r is a line break too,
	// and NUL can't be part of an IRC line
	for text, want := range map[string][]string{
		"a\rb":            {"a", "b"},
		"a\r\r\nb":        {"a", "b"},
		"title\rQUIT :x":  {"title", "QUIT :x"},
		"a\x00b\x00":      {"ab"},
		"one\rtwo\nthree": {"one", "two", "three"},
	} {
		if got := bot.splitText(text, "PRIVMSG", "#chan"); !reflect.DeepEqual(got, want) {
			t.Errorf("splitText(%q) = %q, want %q", text, got, want)
		}
	}
}

// liveBot is a bot with a session up, so Send queues instead of dropping
func liveBot() *Bot {
	bot := NewBot("irc.example.org:6667", "kittybot")
	bot.outgoing = make(chan string, 64)
	bot.sessionDone = make(chan struct{})
	return bot
}

func sent(bot *Bot) []string {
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

// Text handed to any command must not be able to start a command of its own
func TestCommandsCannotInject(t *testing.T) {
	for _, evil := range []string{"\rQUIT :pwned", "\nQUIT :pwned", "\r\nQUIT :pwned", "\x00QUIT :pwned"} {
		bot := liveBot()
		bot.Msg("#c", "hi"+evil)
		bot.Notice("#c", "hi"+evil)
		bot.Action("#c", "waves"+evil)
		bot.Reply(&Message{To: "#c"}, "hi"+evil)
		bot.Topic("#c", "topic"+evil)
		bot.Part("#c", "bye"+evil)
		bot.Part("#c"+evil, "bye")
		bot.Join("#c" + evil)
		bot.ChMode("nick"+evil, "#c", "+o")
		bot.SetNick("nick" + evil)
		bot.Send("PRIVMSG #c :raw" + evil)
		for _, line := range sent(bot) {
			if strings.ContainsAny(line, "\r\n\x00") || strings.HasPrefix(line, "QUIT") {
				t.Errorf("payload %q: sent %q", evil, line)
			}
		}
	}
}

// The part message used to lose everything after its first word
func TestPartMessage(t *testing.T) {
	bot := liveBot()
	bot.Part("#chan", "see you later")
	bot.Part("#chan", "")
	got := sent(bot)
	if want := []string{"PART #chan :see you later", "PART #chan"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
	if params := ircmsg.ParseMessage(got[0]).Params; !reflect.DeepEqual(params, []string{"#chan", "see you later"}) {
		t.Errorf("server would read params %q", params)
	}
}

func TestSendKeepsFirstLine(t *testing.T) {
	bot := liveBot()
	bot.Send("PASS secret\n") // e.g. read from a file
	bot.Send("JOIN #a\r\nPRIVMSG #b :x")
	bot.Send("\r\nQUIT")
	bot.Topic("#c", "line one\r\nline two")
	want := []string{"PASS secret", "JOIN #a", "TOPIC #c :line one line two"}
	if got := sent(bot); !reflect.DeepEqual(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

// A line over bufio.Scanner's 64KiB limit used to be dropped,
// along with every line after it
func TestSplitTextLongLine(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	max := bot.maxMsgSize("PRIVMSG", "#chan")
	long := strings.Repeat("a", 70000)
	got := bot.splitText("first\n"+long+"\nlast", "PRIVMSG", "#chan")
	if len(got) < 3 || got[0] != "first" || got[len(got)-1] != "last" {
		t.Fatalf("got %d lines, first and last should be \"first\" and \"last\"", len(got))
	}
	middle := got[1 : len(got)-1]
	if strings.Join(middle, "") != long {
		t.Fatal("the long line did not survive splitting intact")
	}
	if want := (len(long) + max - 1) / max; len(middle) != want {
		t.Errorf("long line split into %d chunks, want %d", len(middle), want)
	}
	for i, l := range middle {
		if len(l) > max {
			t.Fatalf("chunk %d is %d bytes, max is %d", i, len(l), max)
		}
	}
}

func TestSplitTextUTF8(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	max := bot.maxMsgSize("PRIVMSG", "#chan")
	text := strings.Repeat("ā😀b", 200)
	got := bot.splitText(text, "PRIVMSG", "#chan")
	if strings.Join(got, "") != text {
		t.Fatal("chunks don't add back up to the text")
	}
	for i, l := range got {
		if len(l) > max || !utf8.ValidString(l) {
			t.Fatalf("chunk %d: %d bytes (max %d), valid utf-8: %v", i, len(l), max, utf8.ValidString(l))
		}
		// greedy: only the last chunk may leave more than a rune's room
		if i < len(got)-1 && len(l) <= max-utf8.UTFMax {
			t.Errorf("chunk %d is only %d bytes, more would fit", i, len(l))
		}
	}
}

// With less room than one character splitting used to loop forever
func TestSplitTextTinyRoom(t *testing.T) {
	bot := NewBot("irc.example.org:6667", "kittybot")
	for _, who := range []string{strings.Repeat("#c,", 113), strings.Repeat("#", 336)} {
		room := bot.maxMsgSize("PRIVMSG", who)
		done := make(chan []string, 1)
		go func() { done <- bot.splitText("hi 😀", "PRIVMSG", who) }()
		select {
		case got := <-done:
			if got != nil {
				t.Errorf("room %d: got %q, want nothing sent", room, got)
			}
		case <-time.After(2 * time.Second):
			// the runaway loop eats memory fast, stop everything
			panic("splitText did not terminate")
		}
	}
}
