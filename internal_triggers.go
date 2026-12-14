package kitty

import (
	"fmt"
	"strings"
	"time"

	"github.com/ugjka/ircmsg"
)

// A trigger to respond to the servers ping pong messages.
// If PingPong messages are not responded to, the server assumes the
// client has timed out and will close the connection.
// Note: this is automatically added in the IrcCon constructor.
var pingPong = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "PING"
	},
	Action: func(bot *Bot, m *Message) {
		bot.Send("PONG :" + m.Content)
	},
}

// joinChannels sends the connect commands and joins the channels,
// once per session, when the server has welcomed us
var joinChannels = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "001" || m.Command == "372"
	},
	Action: func(bot *Bot, m *Message) {
		bot.mu.Lock()
		once, done := bot.joinOnce, bot.sessionDone
		bot.mu.Unlock()
		once.Do(func() {
			// Before the JOINs, so a login is through
			// before we join a channel that needs it
			if !bot.sendConnectCommands(done) {
				// The session ended, there's nothing to join
				return
			}
			for _, channel := range bot.Channels {
				splitchan := strings.SplitN(channel, ":", 2)
				bot.Info("joining", "splitchan", splitchan)
				if len(splitchan) == 2 {
					channel = splitchan[0]
					password := splitchan[1]
					bot.Send(fmt.Sprintf("JOIN %s %s", channel, password))
				} else {
					bot.Send(fmt.Sprintf("JOIN %s", channel))
				}
			}
			// Fire Joined
			bot.mu.Lock()
			select {
			case <-bot.Joined:
			default:
				close(bot.Joined)
			}
			bot.mu.Unlock()
		})
	},
}

// sendConnectCommands sends the session's connect commands, pausing after
// each one. It returns false if the session ended meanwhile, done closed:
// what's left of them, or a JOIN, would go to the next session
func (bot *Bot) sendConnectCommands(done <-chan struct{}) bool {
	bot.mu.Lock()
	cmds, pause := bot.connectCommands, bot.connectCommandPause
	bot.mu.Unlock()
	if len(cmds) == 0 {
		return true
	}
	bot.Info("sending connect commands", "count", len(cmds))
	for _, c := range cmds {
		bot.Send(c)
		t := time.NewTimer(pause)
		select {
		case <-t.C:
		case <-done:
			t.Stop()
			return false
		}
	}
	return true
}

// Get bot's prefix by catching its own join
var getPrefix = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "JOIN" && m.Prefix != nil && m.Name == bot.getNick()
	},
	Action: func(bot *Bot, m *Message) {
		bot.prefixMu.Lock()
		bot.prefix = &ircmsg.Prefix{
			Name: m.Prefix.Name,
			User: m.Prefix.User,
			Host: m.Prefix.Host,
		}
		bot.prefixMu.Unlock()
		bot.Debug("got prefix", "prefix", bot.Prefix().String())
	},
}

// Track changes of our own user/host, so the prefix and with it the
// room left for message text stays right (we request chghost, so the
// server sends CHGHOST instead of a QUIT and JOIN)
var hostChange = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		switch m.Command {
		case "CHGHOST": // :nick!olduser@oldhost CHGHOST newuser newhost
			return len(m.Params) >= 2 && m.Prefix != nil && m.Name == bot.getNick()
		case "396": // :server 396 nick [user@]host :is now your displayed host
			return len(m.Params) >= 2
		}
		return false
	},
	Action: func(bot *Bot, m *Message) {
		if m.Command == "CHGHOST" {
			bot.PrefixChange("", m.Param(0), m.Param(1))
		} else if user, host, ok := strings.Cut(m.Param(1), "@"); ok {
			bot.PrefixChange("", user, host)
		} else {
			bot.PrefixChange("", "", m.Param(1))
		}
		bot.Info("host changed", "prefix", bot.Prefix().String())
	},
}

// Track nick changes internally so we can adjust the bot's prefix
var setNick = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "NICK" && m.From == bot.getNick()
	},
	Action: func(bot *Bot, m *Message) {
		bot.mu.Lock()
		bot.nick = m.To
		bot.mu.Unlock()
		bot.PrefixChange(m.To, "", "")
		bot.Info("nick changed successfully")
	},
}

// Throw errors on invalid nick changes
var nickError = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "436" || m.Command == "433" ||
			m.Command == "432" || m.Command == "431" || m.Command == "400" ||
			nickDelayed(m)
	},
	Action: func(bot *Bot, m *Message) {
		if bot.handleNickInUse(m) {
			return
		}
		bot.Error("nick change error", m.Param(1), m.Content)
	},
}

var saslFail = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "902" || m.Command == "904" || m.Command == "905" ||
			m.Command == "906" || m.Command == "907"
	},
	Action: func(bot *Bot, m *Message) {
		bot.Crit("sasl fail", "error", m.Content)
	},
}

var saslSuccess = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "900" || m.Command == "903"
	},
	Action: func(bot *Bot, m *Message) {
		bot.Info("sasl success", "info", m.Content)
	},
}

var passwdFail = Trigger{
	Condition: func(bot *Bot, m *Message) bool {
		return m.Command == "464"
	},
	Action: func(bot *Bot, m *Message) {
		bot.Crit("passwd fail", "error", m.Content)
	},
}
