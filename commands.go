package kitty

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Action sends an action to 'who' (user or channel)
func (bot *Bot) Action(who, text string) {
	msg := fmt.Sprintf("\u0001ACTION %s\u0001", text)
	bot.Msg(who, msg)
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
	bot.Send("PART " + ch + " " + msg)
}

// Reply sends a message to where the message came from (user or channel)
func (bot *Bot) Reply(m *Message, text string) {
	const command = "PRIVMSG"
	who := replyTarget(m)
	for _, line := range bot.splitText(text, command, who) {
		if bot.LimitReplies && bot.limiter.drop() {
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

// Send any command to the server.
// Commands sent while the bot isn't connected are dropped,
// they never carry over to the next connection
func (bot *Bot) Send(command string) {
	bot.mu.Lock()
	outgoing, done := bot.outgoing, bot.sessionDone
	bot.mu.Unlock()
	if outgoing == nil {
		bot.Debug("not connected, dropping", "raw", command)
		return
	}
	select {
	case <-done:
		bot.Debug("not connected, dropping", "raw", command)
		return
	default:
	}
	select {
	case outgoing <- command:
	case <-done:
		bot.Debug("not connected, dropping", "raw", command)
	}
}

// SetNick sets the bots nick on the irc server.
// This does not alter *Bot.Nick, so be vary of that
func (bot *Bot) SetNick(nick string) {
	bot.Send(fmt.Sprintf("NICK %s", nick))
}

// Topic sets the channel 'c' topic (requires bot has proper permissions)
func (bot *Bot) Topic(c, topic string) {
	str := fmt.Sprintf("TOPIC %s :%s", c, topic)
	bot.Send(str)
}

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

func replyTarget(m *Message) string {
	var target string
	if strings.Contains(m.To, "#") {
		target = m.To
	} else {
		target = m.From
	}
	return target
}

// Splits a given string into a string slice, in chunks ending
// either with \n, or with \r\n, or splitting text to maximally allowed size.
func (bot *Bot) splitText(text, command, who string) []string {
	var ret []string

	// Sanitize input
	text = strings.ToValidUTF8(text, "")

	maxSize := bot.maxMsgSize(command, who)
	if maxSize < utf8.UTFMax {
		// Not even one character is sure to fit,
		// splitting could never make progress
		bot.Error("no room for message text, target too long", "target", who, "room", maxSize)
		return nil
	}

	// Split on \n, dropping one \r before it, like bufio.ScanLines
	// but without its 64KiB line limit
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		// text was empty or ended with a newline
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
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
