package kitty

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Action sends an action to 'who' (user or channel).
// Every line of text, and every part of a long one,
// goes out as an action of its own
func (bot *Bot) Action(who, text string) {
	const command = "PRIVMSG"
	const start, end = "\x01ACTION ", "\x01"
	// \x01 in the text would end the action early
	text = strings.ReplaceAll(text, "\x01", "")
	room := bot.maxMsgSize(command, who) - len(start) - len(end)
	for _, line := range bot.splitToSize(text, who, room) {
		bot.Send(command + " " + who + " :" + start + line + end)
	}
}

// ChMode is used to change users modes in a channel
// operator = "+o" deop = "-o"
// ban = "+b"
func (bot *Bot) ChMode(user, channel, mode string) {
	bot.Send("MODE " + channel + " " + mode + " " + user)
}

// Join a channel
func (bot *Bot) Join(ch string) {
	bot.Send("JOIN " + ch)
}

// Msg sends a message to 'who' (user or channel)
func (bot *Bot) Msg(who, text string) {
	const command = "PRIVMSG"
	for _, line := range bot.splitText(text, command, who) {
		bot.Send(command + " " + who + " :" + line)
	}
}

// MsgMaxSize returns maximum number of bytes that fit into one message.
// Useful, for example, if you want to generate a wall of emojis that fit into one message,
// or you want to cap some output to one message
func (bot *Bot) MsgMaxSize(who string) int {
	const command = "PRIVMSG"
	maxSize := bot.maxMsgSize(command, who)
	return maxSize
}

// Notice sends a NOTICE message to 'who' (user or channel)
func (bot *Bot) Notice(who, text string) {
	const command = "NOTICE"
	for _, line := range bot.splitText(text, command, who) {
		bot.Send(command + " " + who + " :" + line)
	}
}

// NoticeMaxSize returns maximum number of bytes that fit into one message.
// Useful, for example, if you want to generate a wall of emojis that fit into one message,
// or you want to cap some output to one message
func (bot *Bot) NoticeMaxSize(who string) int {
	const command = "NOTICE"
	maxSize := bot.maxMsgSize(command, who)
	return maxSize
}

// Part a channel
func (bot *Bot) Part(ch, msg string) {
	if msg == "" {
		bot.Send("PART " + ch)
		return
	}
	// The ':' makes the whole message one parameter, not just its first word
	bot.Send("PART " + ch + " :" + oneLine.Replace(msg))
}

// Reply sends a message to where the message came from (user or channel)
func (bot *Bot) Reply(m *Message, text string) {
	const command = "PRIVMSG"
	who := replyTarget(m)
	bot.mu.Lock()
	limiter := bot.limiter
	bot.mu.Unlock()
	for _, line := range bot.splitText(text, command, who) {
		if limiter != nil && limiter.drop() {
			bot.Logger.Warn("reply-limiter", "dropped",
				func() string {
					if len(line) > 30 {
						return line[:30] + "..."
					}
					return line
				}(),
			)
			continue
		}
		bot.Send(command + " " + who + " :" + line)
	}
}

// ReplyMaxSize is just like MsgMaxSize
// but calculates message size for the reply target
func (bot *Bot) ReplyMaxSize(m *Message) int {
	const command = "PRIVMSG"
	maxSize := bot.maxMsgSize(command, replyTarget(m))
	return maxSize
}

// loggable masks the parameters of commands that carry credentials,
// so passwords never end up in the logs
func loggable(line string) string {
	cmd, params, _ := strings.Cut(line, " ")
	switch strings.ToUpper(cmd) {
	case "PASS", "OPER":
	case "AUTHENTICATE":
		// the mechanism and the empty payload give nothing away
		if params == "PLAIN" || params == "+" {
			return line
		}
	default:
		return line
	}
	if params == "" {
		return line
	}
	return cmd + " <redacted>"
}

// Send any command to the server.
// A command is one line: anything after a CR, LF or NUL is dropped,
// so text passed in can't add commands of its own.
// Commands sent while the bot isn't connected are dropped,
// they never carry over to the next connection
func (bot *Bot) Send(command string) {
	if i := strings.IndexAny(command, "\r\n\x00"); i >= 0 {
		if rest := strings.TrimLeft(command[i:], "\r\n\x00"); rest != "" {
			if loggable(command[:i]) != command[:i] {
				// could be the rest of a password
				rest = "<redacted>"
			}
			bot.Error("command had more than one line, sending only the first", "dropped", rest)
		}
		command = command[:i]
		if command == "" {
			return
		}
	}
	bot.mu.Lock()
	outgoing, done := bot.outgoing, bot.sessionDone
	bot.mu.Unlock()
	if outgoing == nil {
		bot.Debug("not connected, dropping", "raw", loggable(command))
		return
	}
	select {
	case <-done:
		bot.Debug("not connected, dropping", "raw", loggable(command))
		return
	default:
	}
	select {
	case outgoing <- command:
	case <-done:
		bot.Debug("not connected, dropping", "raw", loggable(command))
	}
}

// SetNick sets the bots nick on the irc server.
// This does not alter *Bot.Nick, so be vary of that
func (bot *Bot) SetNick(nick string) {
	bot.Send(fmt.Sprintf("NICK %s", nick))
}

// Topic sets the channel 'c' topic (requires bot has proper permissions)
func (bot *Bot) Topic(c, topic string) {
	str := fmt.Sprintf("TOPIC %s :%s", c, oneLine.Replace(topic))
	bot.Send(str)
}

// IRC servers may end a line at CR as well as at LF,
// and an IRC line can't contain NUL

// lineBreaks turns every line break into \n and drops NUL
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\x00", "")

// oneLine flattens free text, like a topic or part message, to one line
var oneLine = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", "")

func (bot *Bot) maxMsgSize(command, who string) int {
	// Maximum message size that fits into 512 bytes.
	// Carriage return and linefeed are not counted here as they
	// are added by handleOutgoingMessages()
	maxSize := 510 - len(fmt.Sprintf(":%s %s %s :", bot.Prefix(), command, who))
	if _, present := bot.CapStatus(CapIdentifyMsg); present {
		maxSize--
	}
	// https://ircv3.net/specs/extensions/multiline
	if bot.MsgSafetyBuffer {
		maxSize -= 10
	}
	return maxSize
}

// replyTarget is where a message was sent to if that was a channel
// (any channel type, or like @#chan for its ops), else its sender.
// Nicks can't start with a channel type or a status prefix
func replyTarget(m *Message) string {
	if m.To != "" && strings.IndexByte("#&+!@%~", m.To[0]) >= 0 {
		return m.To
	}
	return m.From
}

// Splits a given string into a string slice, in chunks ending
// either with \n, \r\n or a lone \r, or splitting text to maximally allowed size.
// Blank lines are skipped, the server rejects messages without text.
func (bot *Bot) splitText(text, command, who string) []string {
	return bot.splitToSize(text, who, bot.maxMsgSize(command, who))
}

// splitToSize is splitText with the room for text worked out already
func (bot *Bot) splitToSize(text, who string, maxSize int) []string {
	var ret []string

	// Sanitize input, a lone \r must not reach the server
	// where it could end the line and start a command
	text = lineBreaks.Replace(strings.ToValidUTF8(text, ""))

	if maxSize < utf8.UTFMax {
		// Not even one character is sure to fit,
		// splitting could never make progress
		bot.Error("no room for message text, target too long", "target", who, "room", maxSize)
		return nil
	}

	// Split into lines, without bufio.Scanner's 64KiB line limit
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		for len(line) > maxSize {
			// utf-8 aware splitting: cut at the last rune boundary that
			// fits, at most 3 bytes back as maxSize >= utf8.UTFMax
			cut := maxSize
			for !utf8.RuneStart(line[cut]) {
				cut--
			}
			ret = append(ret, line[:cut])
			line = line[cut:]
		}
		ret = append(ret, line)
	}
	return ret
}
