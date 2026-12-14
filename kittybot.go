// Package kitty is IRCv3 enabled framework for writing IRC bots
package kitty

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/ugjka/ircmsg"
	log "gopkg.in/inconshreveable/log15.v2"

	"crypto/tls"
)

// Bot implements an irc bot to be connected to a given server
type Bot struct {

	// This is set if we have hijacked a connection
	reconnecting bool
	// This is set if we have been hijacked
	hijacked bool
	con      net.Conn
	// Outgoing queue of the current session, a new one for every
	// connection, sessionDone is closed when the session ends
	outgoing    chan string
	sessionDone chan struct{}
	handlers    []Handler
	// -race complained a lot, we are thread safe now
	mu sync.Mutex
	// When did we start? Used for uptime
	started  time.Time
	unixlist *net.UnixListener
	// Set when the current session starts closing.
	// con, outgoing, sessionDone, unixlist, closing and handlers are guarded by mu
	closing bool
	// Stops the connection attempt in progress, dialing or taking over
	// a session, guarded by mu
	cancelDial func()
	// Set while the incoming reader stops for a handover, guarded by mu
	pause *readerPause
	// The start of a line the instance we took the session over from
	// read but didn't handle, the rest follows on con. Guarded by mu
	unread []byte
	// Log15 loggger
	log.Logger
	// New ones for every session, so a join trigger or a Close() still
	// working on the last session never shares them, guarded by mu
	joinOnce  *sync.Once
	closeOnce *sync.Once
	wg        sync.WaitGroup
	// IRC CAPS and
	// SASL credentials
	capHandler *ircCaps
	// Exported fields
	Host string
	// Server password
	Password      string
	Channels      []string
	SSL           bool
	SASL          bool
	SASLNick      string
	SASLPassword  string
	HijackSession bool // see ReconOpt, ignored with SSL
	// Commands sent on every connection once the server has welcomed the
	// bot, in order and before it joins Channels, with a pause of a second
	// after each, so services have time to log the bot in. They are raw
	// IRC lines, like Send takes. To log in where there's no SASL, for
	// example: "NICKSERV IDENTIFY account password", what /nickserv sends
	// in most clients, or "PRIVMSG NickServ :IDENTIFY account password".
	// A session taken over with ReconOpt doesn't send them, the instance
	// it's taken from did. Read when Run starts
	ConnectCommands []string
	// Set it if long messages get truncated
	// on the receiving end
	MsgSafetyBuffer bool
	// HijackAfterFunc executes in its own goroutine after a succesful session hijack
	// If you need to do something after a hijack
	// for example, to run some irc commands or to restore some state.
	// A panic in it is logged at Error level and the bot carries on
	HijackAfterFunc func()
	// Closed after the bot joins its channels (sends the JOINs).
	// Once it has fired, Run puts a new one in its place before
	// returning, so it fires again after a reconnect. It doesn't
	// fire for a hijacked session, its channels are joined already.
	// Use JoinedChan to get it while Run may be running
	Joined chan struct{}
	// An optional function that connects to an IRC server over plaintext.
	// Unlike the default one, PingTimeout and Close() don't stop it
	Dial func(network, addr string) (net.Conn, error)
	// An optional function that connects to an IRC server over a secured connection.
	// Unlike the default one, PingTimeout and Close() don't stop it
	DialTLS func(network, addr string, tlsConf *tls.Config) (*tls.Conn, error)
	// This bots nick
	Nick string
	// Transient nick, that is used internally to track nick changes and calculate the prefix for the bot
	nick string
	// Nick handling of the current session, see nick.go, guarded by mu
	nickState nickState
	// How often to ask for Nick back after registering with another nick
	regainNickInterval time.Duration
	// How long the instance we take the session over from has to hand it over
	hijackTimeout time.Duration
	// How long to pause after each connect command
	connectCommandPause time.Duration
	// This bots realname
	Realname string
	// Duration to wait between sending of messages to avoid being
	// kicked by the server for flooding (default 300ms)
	ThrottleDelay time.Duration
	// Enable reply flood protection.
	// It and the limits below are read when Run starts
	LimitReplies bool
	// Strip irc formatting from incoming messages
	StripColors bool
	// Token bucket rate limiter constraints
	// default: 5 messages per 10 seconds
	ReplyMessageLimit int
	ReplyInterval     time.Duration
	// Maximum time between incoming data, 0 or less for no limit.
	// It also limits connecting, the TLS handshake included
	PingTimeout time.Duration

	TLSConfig tls.Config
	// Bot's prefix
	prefix   *ircmsg.Prefix
	prefixMu *sync.RWMutex
	// The current session's reply limiter, nil if replies
	// aren't limited, guarded by mu
	limiter *rateLimiter
	// The current session's connect commands, ConnectCommands
	// as Run found them, guarded by mu
	connectCommands []string
}

// defaultHijackTimeout is how long the instance we take the session over
// from has to hand it over. It takes milliseconds, unless that instance is
// frozen: stopped with Ctrl-Z, at a breakpoint, in a paused container
const defaultHijackTimeout = 10 * time.Second

// defaultConnectCommandPause is the pause after each connect command, so
// services have time to log us in before the next one or the JOINs
const defaultConnectCommandPause = time.Second

// Default reply limits: 5 messages per 10 seconds
const (
	defaultReplyMessageLimit = 5
	defaultReplyInterval     = 10 * time.Second
)

func (bot *Bot) String() string {
	return fmt.Sprintf("Server: %s, Channels: %v, Nick: %s", bot.Host, bot.Channels, bot.getNick())
}

// defaultPrefix is a somewhat sane stand-in for the bot's prefix until
// the server shows us the real one (our own JOIN), for example if the
// server doesn't advertise joins. Its host is padded long, so the
// room for message text is never overestimated
func defaultPrefix(nick string) *ircmsg.Prefix {
	user := nick
	if len(user) > 9 {
		user = user[:9]
	}
	// pad to 157 bytes, a very long nick still gets a host
	pad := 510 - 353 - len(nick) - len(user)
	if pad < 1 {
		pad = 1
	}
	return &ircmsg.Prefix{
		Name: nick,
		User: user,
		Host: strings.Repeat("*", pad),
	}
}

// discardLogger is the default logger, it drops everything.
// Options can give it a handler or replace it
func discardLogger() log.Logger {
	l := log.New()
	l.SetHandler(log.DiscardHandler())
	return l
}

// NewBot creates a new instance of Bot
func NewBot(host, nick string, options ...func(*Bot)) *Bot {
	// Defaults are set here
	bot := Bot{
		started:           time.Now(),
		joinOnce:          &sync.Once{},
		closeOnce:         &sync.Once{},
		Host:              host,
		Nick:              nick,
		nick:              nick,
		capHandler:        &ircCaps{},
		ThrottleDelay:     time.Millisecond * 300,
		PingTimeout:       300 * time.Second,
		HijackSession:     false,
		HijackAfterFunc:   func() {},
		Joined:            make(chan struct{}),
		SSL:               false,
		SASL:              false,
		Channels:          []string{"#test"},
		Password:          "",
		prefix:            defaultPrefix(nick),
		Logger:            discardLogger(),
		prefixMu:          &sync.RWMutex{},
		ReplyMessageLimit: defaultReplyMessageLimit,
		ReplyInterval:     defaultReplyInterval,
	}
	for _, option := range options {
		option(&bot)
	}
	bot.regainNickInterval = defaultRegainNickInterval
	bot.hijackTimeout = defaultHijackTimeout
	bot.connectCommandPause = defaultConnectCommandPause
	// Options may have changed Nick
	bot.nick = bot.Nick
	bot.prefix = defaultPrefix(bot.Nick)
	if bot.Realname == "" {
		bot.Realname = bot.Nick
	}
	if bot.Logger == nil {
		bot.Logger = discardLogger()
	}
	if bot.Joined == nil {
		bot.Joined = make(chan struct{})
	}
	bot.AddTrigger(pingPong)
	bot.AddTrigger(joinChannels)
	bot.AddTrigger(getPrefix)
	bot.AddTrigger(hostChange)
	bot.AddTrigger(setNick)
	bot.AddTrigger(nickError)
	bot.AddTrigger(welcome)
	bot.AddTrigger(bot.capHandler)
	bot.AddTrigger(saslFail)
	bot.AddTrigger(saslSuccess)
	bot.AddTrigger(passwdFail)
	return &bot
}

// saslAuthenticate performs SASL authentication
// ref: https://github.com/atheme/charybdis/blob/master/doc/sasl.txt
func (bot *Bot) saslAuthenticate(user, pass string) {
	bot.capHandler.saslEnable()
	bot.capHandler.saslCreds(user, pass)
	bot.Debug("beginning sasl authentication")
	bot.Send("CAP LS")
	bot.SetNick(bot.Nick)
	bot.sendUserCommand(bot.Nick, bot.Realname, "0")
}

// standardRegistration performs a basic set of registration commands
func (bot *Bot) standardRegistration() {
	bot.Send("CAP LS")
	//Server registration
	if bot.Password != "" {
		bot.Send("PASS " + bot.Password)
	}
	bot.Debug("sending standard registration")
	bot.sendUserCommand(bot.Nick, bot.Realname, "0")
	bot.SetNick(bot.Nick)
}

// Set username, real name, and mode
func (bot *Bot) sendUserCommand(user, realname, mode string) {
	bot.Send(fmt.Sprintf("USER %s %s * :%s", user, mode, realname))
}

func (bot *Bot) getNick() string {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	return bot.nick
}

// errClosedWhileConnecting is when Close() was called before we connected
var errClosedWhileConnecting = errors.New("bot closed while connecting")

func (bot *Bot) connect(host string) error {
	bot.Debug("connecting")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !bot.setCancelDial(cancel) {
		return errClosedWhileConnecting
	}

	con, err := bot.dial(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return errClosedWhileConnecting
		}
		return err
	}
	if !bot.setCon(con) {
		return errClosedWhileConnecting
	}
	return nil
}

// setCancelDial sets how Close() stops the connection attempt in progress,
// unless the bot is closing already, then it returns false
func (bot *Bot) setCancelDial(cancel func()) bool {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if bot.closing {
		return false
	}
	bot.cancelDial = cancel
	return true
}

// dial connects with Dial or DialTLS if set. Otherwise connecting, the TLS
// handshake included, times out after PingTimeout and stops when ctx is
// cancelled: tls.Dial waits forever for a handshake the server never answers
func (bot *Bot) dial(ctx context.Context, host string) (net.Conn, error) {
	switch {
	case bot.SSL && bot.DialTLS != nil:
		con, err := bot.DialTLS("tcp", host, &bot.TLSConfig)
		if err != nil {
			return nil, err
		}
		return con, nil
	case !bot.SSL && bot.Dial != nil:
		return bot.Dial("tcp", host)
	}
	dialer := &net.Dialer{}
	if bot.PingTimeout > 0 {
		dialer.Timeout = bot.PingTimeout
	}
	if bot.SSL {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: &bot.TLSConfig}
		return tlsDialer.DialContext(ctx, "tcp", host)
	}
	return dialer.DialContext(ctx, "tcp", host)
}

// setCon installs the session's connection with a fresh outgoing queue,
// unless Close() was called while we were connecting, then it closes con
// and returns false
func (bot *Bot) setCon(con net.Conn) bool {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if bot.closing {
		con.Close()
		return false
	}
	bot.con = con
	bot.outgoing = make(chan string, 16)
	bot.sessionDone = make(chan struct{})
	return true
}

// setUnixListener records the session's listener, unless the session
// is already closing, then it closes list and returns false
func (bot *Bot) setUnixListener(list *net.UnixListener) bool {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if bot.closing {
		list.Close()
		return false
	}
	bot.unixlist = list
	return true
}

// https://modern.ircdocs.horse/formatting.html#characters
var stripReg = regexp.MustCompile(
	"[\x02\x1d\x1f\x1e\x11\x16\x0f]|\x03(\\d{1,2}(,\\d{1,2})?)?",
)

// Incoming message gathering routine
func (bot *Bot) handleIncomingMessages() {
	defer bot.wg.Done()
	bot.mu.Lock()
	con, done := bot.con, bot.sessionDone
	var r io.Reader = con
	if len(bot.unread) > 0 {
		r = io.MultiReader(bytes.NewReader(bot.unread), con)
		bot.unread = nil
	}
	bot.mu.Unlock()
	for {
		partial, err := bot.readLines(r)
		bot.mu.Lock()
		p := bot.pause
		bot.mu.Unlock()
		if p == nil || !errors.Is(err, os.ErrDeadlineExceeded) {
			if len(partial) > 0 {
				bot.Debug("dropped a line the server didn't finish", "raw", string(partial))
			}
			bot.close("incoming", err)
			return
		}
		// Stopped for a handover, what we have of a line goes with it
		p.stopped <- partial
		select {
		case <-p.resume:
		case <-done:
			return
		}
		// The session is still ours, read on where we stopped
		con.SetReadDeadline(time.Time{})
		r = io.MultiReader(bytes.NewReader(partial), con)
	}
}

// readLines handles the lines read from r until reading fails. It returns
// the error, and the start of a line the server didn't finish: it's never
// handled, cut short it can read as something else
func (bot *Bot) readLines(r io.Reader) (partial []byte, err error) {
	bot.setDeadline()
	scan := bufio.NewScanner(r)
	scan.Split(scanFullLines(&partial))
	for scan.Scan() {
		bot.setDeadline()
		raw := scan.Text()
		if bot.StripColors {
			raw = stripReg.ReplaceAllString(raw, "")
		}
		bot.Debug(fmt.Sprintf("[incoming]-[%s]", bot.Host), "raw", scan.Text())
		msg := parseMessage(raw)
		if msg == nil {
			// blank or malformed line, nothing to dispatch
			continue
		}
		bot.mu.Lock()
		handlers := bot.handlers
		bot.mu.Unlock()
		go func() {
			for _, h := range handlers {
				go bot.handle(h, msg)
			}
		}()
	}
	return partial, scan.Err()
}

// scanFullLines is bufio.ScanLines without a last line that has no line
// ending, which it puts in partial
func scanFullLines(partial *[]byte) bufio.SplitFunc {
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if bytes.IndexByte(data, '\n') >= 0 {
			return bufio.ScanLines(data, atEOF)
		}
		if atEOF && len(data) > 0 {
			*partial = append([]byte(nil), data...)
		}
		return 0, nil, nil
	}
}

// setDeadline disconnects if we have seen absolutely nothing for PingTimeout
// (the keepalive PING gets a PONG back, if the connection is alive). Not
// while the reader stops for a handover, that needs the deadline it set
func (bot *Bot) setDeadline() {
	if bot.PingTimeout <= 0 {
		return
	}
	bot.mu.Lock()
	defer bot.mu.Unlock()
	if bot.pause == nil {
		bot.con.SetDeadline(time.Now().Add(bot.PingTimeout))
	}
}

// readerPause stops the incoming reader for a handover
type readerPause struct {
	// the reader sends the start of an unfinished line on it once it stopped
	stopped chan []byte
	// closed when the session stays ours, the reader carries on
	resume chan struct{}
}

// pauseIncoming stops the incoming reader for a handover: whatever the
// server sends from here on is for the other instance, and so is the start
// of a line we got only part of, partial. resume lets the reader carry on
// if the session stays ours. ok is false if the session ended meanwhile
func (bot *Bot) pauseIncoming() (partial []byte, resume func(), ok bool) {
	p := &readerPause{stopped: make(chan []byte, 1), resume: make(chan struct{})}
	bot.mu.Lock()
	if bot.closing || bot.con == nil {
		bot.mu.Unlock()
		return nil, nil, false
	}
	bot.pause = p
	done := bot.sessionDone
	// A read waiting for data returns at once, and under mu
	// setDeadline can't put the deadline back
	bot.con.SetReadDeadline(time.Now())
	bot.mu.Unlock()
	select {
	case partial = <-p.stopped:
	case <-done:
		return nil, nil, false
	}
	return partial, func() {
		bot.mu.Lock()
		bot.pause = nil
		bot.mu.Unlock()
		close(p.resume)
	}, true
}

// Handles message speed throtling,
// drains the session's queue until the session is done
func (bot *Bot) handleOutgoingMessages(outgoing <-chan string, done <-chan struct{}) {
	defer bot.wg.Done()
	ticker := time.NewTicker(time.Second * 30)
	defer ticker.Stop()
	send := func(msg string) (err error) {
		bot.Debug(fmt.Sprintf("[outgoing]-[%s]", bot.Host), "raw", loggable(msg))
		_, err = fmt.Fprint(bot.con, msg+"\r\n")
		return err
	}
	for {
		select {
		case <-done:
			return
		case msg := <-outgoing:
			err := send(msg)
			if err != nil {
				bot.close("outgoing", err)
				return
			}
		case <-ticker.C:
			err := send(bot.keepalivePing())
			if err != nil {
				bot.close("outgoing", err)
				return
			}
		}
		time.Sleep(bot.ThrottleDelay)
	}
}

// keepalivePing is the PING sent every 30 seconds,
// with the server's host name as its token
func (bot *Bot) keepalivePing() string {
	host, _, err := net.SplitHostPort(bot.Host)
	if err != nil {
		host = bot.Host
	}
	return "PING :" + host
}

// Run starts the bot and connects to the server. Blocks until we disconnect from the server.
// Returns true if we have been hijacked (if you loop over Run it might be wise to break on hijack
// to avoid looping between 2 instances).
func (bot *Bot) Run() (hijacked bool) {
	bot.Debug("starting bot goroutines")
	// Reset some things in case we re-run Run
	bot.reset()
	// Attempt reconnection
	var hijack bool
	// An ssl connection can't be handed over, so there's none to hijack
	// and we offer none. Connect as usual: returning here (false, so
	// "reconnect") kept a reconnect loop from ever connecting
	if bot.HijackSession && bot.SSL {
		bot.Warn("session hijacking doesn't work with ssl, connecting without it")
	} else if bot.HijackSession {
		hijack = bot.hijackSession()
		bot.Debug("hijack", "did we?", hijack)
	}

	if !hijack {
		err := bot.connect(bot.Host)
		if err != nil {
			bot.Crit("connect error", "err", err.Error())
			return
		}
		bot.Info("connected successfully!")
	}

	// token bucket rate limiter for reply spam
	var limiter *rateLimiter
	if bot.LimitReplies {
		limiter = newRateLimiter(bot.replyLimits())
		limiter.start()
		bot.mu.Lock()
		bot.limiter = limiter
		bot.mu.Unlock()
	}

	bot.mu.Lock()
	outgoing, done := bot.outgoing, bot.sessionDone
	bot.mu.Unlock()
	bot.wg.Add(1)
	go bot.handleIncomingMessages()
	bot.wg.Add(1)
	go bot.handleOutgoingMessages(outgoing, done)
	bot.wg.Add(1)
	go bot.startUnixListener()

	if hijack && bot.HijackAfterFunc != nil {
		go bot.hijackAfter()
	}

	// Only register on an initial connection
	if !bot.reconnecting {
		if bot.SASL {
			if bot.SASLPassword != "" {
				if bot.Password != "" {
					bot.Send("PASS " + bot.Password)
				}
				if bot.SASLNick == "" {
					bot.SASLNick = bot.Nick
				}
				bot.saslAuthenticate(bot.SASLNick, bot.SASLPassword)
			} else {
				bot.saslAuthenticate(bot.Nick, bot.Password)
			}
		} else {
			bot.standardRegistration()
		}
	}
	bot.wg.Wait()
	if limiter != nil {
		limiter.kill()
	}
	// Joined fired for this session, the next one gets a new channel
	bot.mu.Lock()
	select {
	case <-bot.Joined:
		bot.Joined = make(chan struct{})
	default:
	}
	bot.mu.Unlock()
	bot.Info("disconnected")
	return bot.hijacked

}

// CapStatus returns whether the server capability is enabled and present
func (bot *Bot) CapStatus(cap string) (enabled, present bool) {
	bot.capHandler.mu.Lock()
	defer bot.capHandler.mu.Unlock()
	if v, ok := bot.capHandler.capsEnabled[cap]; ok {
		return v, true
	}
	return false, false
}

// internal closer
func (bot *Bot) close(fault string, err error) {
	bot.mu.Lock()
	once := bot.closeOnce
	bot.mu.Unlock()
	once.Do(func() {
		if err != nil {
			bot.Error(fault, "error", err)
		}
		// Whatever isn't set up yet gets closed by
		// connect/setCon/setUnixListener when they see closing
		bot.mu.Lock()
		bot.closing = true
		if bot.cancelDial != nil {
			// Stops a connection attempt, does nothing once connected
			bot.cancelDial()
		}
		list, con := bot.unixlist, bot.con
		if con != nil {
			// The session was up, end its queue: stops the outgoing
			// goroutine and drops pending and future Sends
			close(bot.sessionDone)
		}
		bot.mu.Unlock()
		if list != nil {
			list.Close()
		}
		if con != nil {
			con.Close()
		}
	})
}

// Close closes the bot
func (bot *Bot) Close() {
	bot.close("", nil)
}

// Prefix returns the bot's own prefix.
// Can be useful if for example you want to
// make an emoji wall that fits into one message perfectly
func (bot *Bot) Prefix() *ircmsg.Prefix {
	bot.prefixMu.RLock()
	prefix := &ircmsg.Prefix{
		Name: bot.prefix.Name,
		User: bot.prefix.User,
		Host: bot.prefix.Host,
	}
	bot.prefixMu.RUnlock()
	return prefix
}

// PrefixChange changes bot's prefix,
// use empty strings to make no change
func (bot *Bot) PrefixChange(name, user, host string) {
	bot.prefixMu.Lock()
	if name != "" {
		bot.prefix.Name = name
	}
	if user != "" {
		bot.prefix.User = user
	}
	if host != "" {
		bot.prefix.Host = host
	}
	bot.prefixMu.Unlock()
}

// ReconOpt enables session hijacking. With SSL it's ignored and
// the bot connects as usual
func ReconOpt() func(*Bot) {
	return func(bot *Bot) {
		bot.HijackSession = true
	}
}

// SaslAuth enables SASL authentification
func SaslAuth(pass string) func(*Bot) {
	return func(bot *Bot) {
		bot.SASL = true
		bot.Password = pass
	}
}

// Uptime returns the uptime of the bot
func (bot *Bot) Uptime() string {
	return fmt.Sprintf("Started: %s, Uptime: %s", bot.started, time.Since(bot.started))
}

func (bot *Bot) reset() {
	// These need to be reset on each run
	bot.mu.Lock()
	bot.joinOnce = &sync.Once{}
	bot.closeOnce = &sync.Once{}
	bot.closing = false
	// Drop the previous session's listener and connection,
	// they are closed already
	bot.unixlist = nil
	bot.con = nil
	bot.cancelDial = nil
	bot.pause = nil
	bot.unread = nil
	// Run sets up a new one if replies are limited
	bot.limiter = nil
	// A copy, so changing ConnectCommands while the bot runs
	// doesn't race sending them
	bot.connectCommands = append([]string(nil), bot.ConnectCommands...)
	// A new connection registers as Nick, so forget the last
	// session's nick and prefix (a hijack restores them)
	bot.nick = bot.Nick
	bot.nickState = nickState{tried: bot.Nick}
	bot.mu.Unlock()
	bot.prefixMu.Lock()
	bot.prefix = defaultPrefix(bot.Nick)
	bot.prefixMu.Unlock()
	bot.wg = sync.WaitGroup{}
	bot.hijacked = false
	bot.reconnecting = false
	bot.capHandler.reset()
}

// restoreSession carries on as the instance we hijacked from: its nick,
// prefix and enabled capabilities, and asking for our nick back if it was
func (bot *Bot) restoreSession(prefix *ircmsg.Prefix, caps map[string]bool, nh nickHandover) {
	bot.mu.Lock()
	bot.nick = prefix.Name
	// The session is registered already, a nick error in it
	// isn't one to pick another nick for
	bot.nickState.registered = true
	bot.nickState.limit = nh.Limit
	alt := ""
	if nh.Alt != "" && nh.Alt == prefix.Name {
		alt = nh.Alt
		bot.nickState.alt = alt
	}
	done := bot.sessionDone
	once := bot.joinOnce
	bot.mu.Unlock()
	if alt != "" {
		go bot.regainNick(alt, done)
	}
	// The channels are joined already, so never join them
	// (or fire Joined) again in this session, like on a 372
	once.Do(func() {})
	bot.prefixMu.Lock()
	bot.prefix = prefix
	bot.prefixMu.Unlock()
	bot.capHandler.mu.Lock()
	bot.capHandler.capsEnabled = caps
	bot.capHandler.mu.Unlock()
}

// replyLimits returns ReplyMessageLimit and ReplyInterval,
// the defaults in place of values that make no sense
func (bot *Bot) replyLimits() (int, time.Duration) {
	limit, interval := bot.ReplyMessageLimit, bot.ReplyInterval
	if limit < 1 {
		bot.Error("ReplyMessageLimit must be at least 1, using the default",
			"ReplyMessageLimit", limit, "default", defaultReplyMessageLimit)
		limit = defaultReplyMessageLimit
	}
	if interval <= 0 {
		bot.Error("ReplyInterval must be more than 0, using the default",
			"ReplyInterval", interval, "default", defaultReplyInterval)
		interval = defaultReplyInterval
	}
	return limit, interval
}

// hijackAfter runs HijackAfterFunc, a panic in it
// is logged instead of crashing the whole program
func (bot *Bot) hijackAfter() {
	defer func() {
		if r := recover(); r != nil {
			bot.Error("HijackAfterFunc panicked", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	bot.HijackAfterFunc()
}

// JoinedChan returns the Joined channel of the current session,
// or of the next one if the last session has ended.
// It's closed once the bot has joined its channels (sent the JOINs)
// and stays closed until that session ends. Unlike reading the Joined
// field, it's safe to call while Run is running in another goroutine
func (bot *Bot) JoinedChan() <-chan struct{} {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	return bot.Joined
}

// handle runs one handler on a message. A panic in it, like from
// reading m.Name on a line without a prefix, is logged with its stack
// instead of crashing the whole program
func (bot *Bot) handle(h Handler, m *Message) {
	defer func() {
		if r := recover(); r != nil {
			bot.Error("handler panicked", "panic", r, "line", m.Raw, "stack", string(debug.Stack()))
		}
	}()
	h.Handle(bot, m)
}

// Handler is used to subscribe and react to events on the bot Server.
// Every handler runs in its own goroutine for every message,
// a panic in one is logged at Error level and the bot carries on
type Handler interface {
	Handle(*Bot, *Message)
}

// Trigger is a Handler which is guarded by a condition.
// DO NOT alter *Message in your triggers or you'll have strange things happen.
type Trigger struct {
	// Returns true if this trigger applies to the passed in message
	Condition func(*Bot, *Message) bool

	// The action to perform if Condition is true
	Action func(*Bot, *Message)
}

// AddTrigger adds a trigger to the bot's handlers.
// It is safe to call while the bot is running,
// the trigger sees messages that arrive after it was added
func (bot *Bot) AddTrigger(h Handler) {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	// Only ever appended to, so the snapshots
	// handleIncomingMessages takes stay valid
	bot.handlers = append(bot.handlers, h)
}

// Handle executes the trigger action if the condition is satisfied
func (t Trigger) Handle(bot *Bot, m *Message) {
	if t.Condition(bot, m) {
		t.Action(bot, m)
	}
}

// Message represents a message received from the server
type Message struct {
	// ircmsg.Message with extended data, like GetTag() for IRCv3 tags
	*ircmsg.Message
	// Content generally refers to the text of a PRIVMSG
	Content string

	// Raw contains the raw message
	Raw string

	//Time at which this message was recieved
	TimeStamp time.Time

	// Entity that this message was addressed to (channel or user)
	To string

	// Nick of the message's sender (Prefix.Name), empty if the line
	// has no prefix (like PING). Reading .Name on such a line panics,
	// as Prefix is nil, so From is the safe one to use in conditions
	From string
}

// parseMessage takes a string and attempts to create a Message struct.
// Returns nil if the Message is invalid.
func parseMessage(raw string) (m *Message) {
	// ircmsg v0.0.3 and older panicked on some malformed lines (e.g. "@a ").
	// Kept as a safety net: one bad line from the server must not take the
	// whole bot down
	defer func() {
		if recover() != nil {
			m = nil
		}
	}()
	msg := ircmsg.ParseMessage(raw)
	if msg == nil {
		return nil
	}
	m = new(Message)
	m.Message = msg
	m.Content = m.Trailing()

	if len(m.Params) > 0 {
		m.To = m.Params[0]
	} else if m.Command == "JOIN" {
		m.To = m.Trailing()
	}
	if m.Prefix != nil {
		m.From = m.Prefix.Name
	}
	m.TimeStamp = time.Now()

	m.Raw = raw

	return m
}
