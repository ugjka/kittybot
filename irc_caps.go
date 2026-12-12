package kitty

import (
	"bytes"
	"encoding/base64"
	"strings"
	"sync"
)

type ircCaps struct {
	saslOn      bool
	saslUser    string
	saslPass    string
	caps        []string
	capsEnabled map[string]bool
	mu          sync.Mutex
	done        bool
}

// enabled returns a copy of capsEnabled
func (c *ircCaps) enabled() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	caps := make(map[string]bool, len(c.capsEnabled))
	for k, v := range c.capsEnabled {
		caps[k] = v
	}
	return caps
}

func (c *ircCaps) saslEnable() {
	c.mu.Lock()
	c.saslOn = true
	c.mu.Unlock()
}

func (c *ircCaps) saslCreds(user, pass string) {
	c.mu.Lock()
	c.saslUser = user
	c.saslPass = pass
	c.mu.Unlock()
}

func (c *ircCaps) reset() {
	c.mu.Lock()
	c.saslOn = false
	c.done = false
	c.caps = []string{}
	c.capsEnabled = make(map[string]bool)
	c.mu.Unlock()
}

func (c *ircCaps) isSaslAuth(m *Message) bool {
	return (m.Command == "AUTHENTICATE" && m.Param(0) == "+")
}

// Every numeric that ends a SASL attempt, successful or not:
// 902 ERR_NICKLOCKED, 903 RPL_SASLSUCCESS, 904 ERR_SASLFAIL,
// 905 ERR_SASLTOOLONG, 906 ERR_SASLABORTED, 907 ERR_SASLALREADY
func (c *ircCaps) isSaslFinished(m *Message) bool {
	switch m.Command {
	case "902", "903", "904", "905", "906", "907":
		return true
	}
	return false
}

func (c *ircCaps) isCapLS(m *Message) bool {
	return m.Command == "CAP" && m.Param(1) == "LS"
}

func (c *ircCaps) isCapACK(m *Message) bool {
	return m.Command == "CAP" && m.Param(1) == "ACK"
}

func (c *ircCaps) isCapNAK(m *Message) bool {
	return m.Command == "CAP" && m.Param(1) == "NAK"
}

func (c *ircCaps) Handle(bot *Bot, m *Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done {
		return
	}

	switch {
	case c.isCapLS(m):
		for _, cap := range strings.Fields(m.Content) {
			// present, but only enabled once the server ACKs it
			c.capsEnabled[cap] = false
			if _, ok := allowedCAPs[cap]; ok {
				c.caps = append(c.caps, cap)
			}
		}
		if len(c.caps) == 0 {
			// nothing we want, an empty CAP REQ might never be answered
			c.end(bot)
			return
		}
		bot.Send("CAP REQ :" + strings.Join(c.caps, " "))

	case c.isCapACK(m):
		bot.Info("ircv3", "capabilities", m.Content)
		for _, cap := range strings.Fields(m.Content) {
			if strings.HasPrefix(cap, "-") {
				c.capsEnabled[cap[1:]] = false
			} else {
				c.capsEnabled[cap] = true
			}
		}
		if c.saslOn && c.capsEnabled[CapSASL] {
			bot.Debug("recieved sasl ack")
			bot.Send("AUTHENTICATE PLAIN")
		} else {
			c.end(bot)
		}

	case c.isCapNAK(m):
		// The whole request got rejected, nothing was enabled
		bot.Error("ircv3 capability request rejected", "capabilities", m.Content)
		c.end(bot)

	case c.isSaslAuth(m):
		bot.Debug("got auth message")
		out := bytes.Join([][]byte{[]byte(c.saslUser), []byte(c.saslUser), []byte(c.saslPass)}, []byte{0})
		for _, line := range authenticateLines(base64.StdEncoding.EncodeToString(out)) {
			bot.Send(line)
		}

	case c.isSaslFinished(m):
		c.end(bot)
	}
}

// end finishes capability negotiation,
// the server holds our registration until CAP END
func (c *ircCaps) end(bot *Bot) {
	if c.saslOn && !c.capsEnabled[CapSASL] {
		bot.Crit("sasl not supported")
	}
	bot.Send("CAP END")
	c.done = true
}

// authenticateLines splits a base64 SASL payload into AUTHENTICATE
// lines of at most 400 bytes, if the last line is exactly 400 bytes
// (or there is no payload) a final "AUTHENTICATE +" ends it
// ref: https://ircv3.net/specs/extensions/sasl-3.1#the-authenticate-command
func authenticateLines(payload string) []string {
	const chunk = 400
	var lines []string
	for len(payload) >= chunk {
		lines = append(lines, "AUTHENTICATE "+payload[:chunk])
		payload = payload[chunk:]
	}
	if payload == "" {
		payload = "+"
	}
	return append(lines, "AUTHENTICATE "+payload)
}

// Capabilities we can deal with
// without doing crazy things in the library
var allowedCAPs = map[string]struct{}{
	CapAccountNotify: {},
	CapAwayNotify:    {},
	CapExtendedJoin:  {},
	CapSASL:          {},
	CapChghost:       {},
	CapInviteNotify:  {},
	CapMultiPrefix:   {},
	CapCapNotify:     {},
	CapSetName:       {},
	CapServerTime:    {},
	CapAccountTag:    {},
	CapMessageTags:   {},
}

// CapAccountNotify is account-notify CAP
const CapAccountNotify = "account-notify"

// CapAwayNotify is away-notify CAP
const CapAwayNotify = "away-notify"

// CapExtendedJoin is extended-join CAP
const CapExtendedJoin = "extended-join"

// CapSASL is SASL CAP
const CapSASL = "sasl"

// CapChghost is chghost CAP
const CapChghost = "chghost"

// CapInviteNotify is invite-notify CAP
const CapInviteNotify = "invite-notify"

// CapMultiPrefix is multi-prefix CAP
const CapMultiPrefix = "multi-prefix"

// CapUserhostInNames is userhost-in-names CAP
const CapUserhostInNames = "userhost-in-names"

// CapCapNotify is cap-notify CAP
const CapCapNotify = "cap-notify"

// CapIdentifyMsg is identify-msg CAP
const CapIdentifyMsg = "identify-msg"

// CapTLS is tls CAP
const CapTLS = "tls"

// CapSetName is setname CAP
const CapSetName = "setname"

// CapServerTime is server-time CAP
const CapServerTime = "server-time"

// CapAccountTag is account-tag CAP
const CapAccountTag = "account-tag"

// CapMessageTags is message-tags CAP
const CapMessageTags = "message-tags"
