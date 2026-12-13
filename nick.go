package kitty

import (
	"strconv"
	"strings"
	"time"
)

// When our nick is taken while we register (say, our last connection is
// still on the server after a network drop), or held by the server's nick
// delay, the server never welcomes us and drops us after a while. So we
// register with another nick (nick_, nick_2, ...) and keep asking for ours
// back

// maxNickAttempts is how many other nicks we try while registering
const maxNickAttempts = 10

// defaultRegainNickInterval is how often a bot that registered
// with another nick asks for its own back
const defaultRegainNickInterval = 30 * time.Second

// nickState is the current session's nick handling, guarded by Bot.mu
type nickState struct {
	// got 001, the server welcomed us
	registered bool
	// nick of the last NICK sent while registering
	tried string
	// other nicks tried while registering
	attempts int
	// longest nick the server takes, 0 if we don't know
	limit int
	// the other nick we registered with, if we did
	alt string
}

// nickDelayed reports whether m is a 437 for a nick: servers with nick
// delay (RFC 2812) send it for a nick that was in use moments ago, say by
// our last connection before a network drop. They also send it for a
// channel held after a split, which is no nick error
func nickDelayed(m *Message) bool {
	p := m.Param(1)
	return m.Command == "437" && p != "" && strings.IndexByte("#&+!", p[0]) < 0
}

// handleNickInUse picks another nick when ours is taken while we register,
// and keeps failed attempts to get our nick back out of the error log.
// It returns false for nick errors it leaves to the caller
func (bot *Bot) handleNickInUse(m *Message) bool {
	inUse := m.Command == "433" || m.Command == "436" || nickDelayed(m)
	bot.mu.Lock()
	st := &bot.nickState
	if st.registered {
		// A server that cuts long nicks names ours cut to its length
		reported := m.Param(1)
		regaining := inUse && st.alt != "" && bot.nick == st.alt &&
			(strings.EqualFold(reported, bot.Nick) ||
				strings.EqualFold(reported, cutNick(bot.Nick, st.limit)))
		bot.mu.Unlock()
		if regaining {
			bot.Debug("nick still in use", "nick", bot.Nick)
		}
		return regaining
	}
	// 432 for one of our other nicks: too long for the server
	tooLong := m.Command == "432" && st.attempts > 0
	if !inUse && !tooLong {
		bot.mu.Unlock()
		return false
	}
	if st.attempts >= maxNickAttempts {
		st.attempts++
		gaveUp := st.attempts == maxNickAttempts+1
		bot.mu.Unlock()
		if gaveUp {
			bot.Error("no free nick found, giving up", "tried", maxNickAttempts)
		}
		return true
	}
	tried := st.tried
	switch reported := m.Param(1); {
	case tooLong:
		st.limit = len(tried) - 1
	case len(reported) < len(tried) && strings.HasPrefix(tried, reported):
		// the server cut our nick to the length it takes
		st.limit = len(reported)
	}
	st.attempts++
	alt := altNick(bot.Nick, st.attempts, st.limit)
	st.tried = alt
	bot.nick = alt
	bot.mu.Unlock()
	bot.PrefixChange(alt, "", "")
	bot.Warn("nick in use, trying another", "nick", tried, "trying", alt)
	bot.SetNick(alt)
	return true
}

// altNick returns the n-th other nick for nick: nick_, nick_2, nick_3...
// shortened to fit limit, if that's known
func altNick(nick string, n, limit int) string {
	suffix := "_"
	if n > 1 {
		suffix += strconv.Itoa(n)
	}
	if limit > 0 && len(nick)+len(suffix) > limit {
		cut := limit - len(suffix)
		if cut < 1 {
			cut = 1
		}
		// Shortened it can come out as our nick cut to limit, the one
		// that's taken: kittybot_helper cut to 9 and kittybot+_ both
		// are kittybot_. One more character off makes it another
		if cut > 1 && cut < len(nick) &&
			strings.EqualFold(nick[:cut]+suffix, cutNick(nick, limit)) {
			cut--
		}
		if cut < len(nick) {
			nick = nick[:cut]
		}
	}
	return nick + suffix
}

// cutNick returns nick cut to limit, if that's known
func cutNick(nick string, limit int) string {
	if limit > 0 && len(nick) > limit {
		return nick[:limit]
	}
	return nick
}

// welcome marks the session registered and takes our nick from it, as the
// server may have cut the one we sent to its length. If we registered with
// another nick it starts asking for ours back
var welcome = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "001"
	},
	Action: func(bot *Bot, m *Message) {
		bot.mu.Lock()
		st := &bot.nickState
		if st.registered {
			bot.mu.Unlock()
			return
		}
		st.registered = true
		sent := bot.nick
		nick := m.Param(0)
		if nick == "" {
			nick = sent
		}
		bot.nick = nick
		// Only when ours was taken: asking for a nick the server cut
		// would get it cut again, every time
		alt := ""
		if st.attempts > 0 && !strings.EqualFold(nick, bot.Nick) {
			alt = nick
			st.alt = alt
		}
		done := bot.sessionDone
		bot.mu.Unlock()
		if nick != sent {
			bot.PrefixChange(nick, "", "")
			bot.Warn("registered with another nick than sent", "sent", sent, "nick", nick)
		}
		if alt != "" {
			go bot.regainNick(alt, done)
		}
	},
}

// regainNick asks for our nick every regainNickInterval
// while we still have the other one, until the session ends
func (bot *Bot) regainNick(alt string, done <-chan struct{}) {
	bot.Info("registered with another nick, will ask for ours back", "nick", alt, "ours", bot.Nick)
	t := time.NewTicker(bot.regainNickInterval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		// we have ours back, or the nick was changed some other way
		if bot.getNick() != alt {
			return
		}
		bot.SetNick(bot.Nick)
	}
}
