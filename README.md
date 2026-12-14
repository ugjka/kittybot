# KittyBot

[![GoDoc](https://godoc.org/github.com/ugjka/kittybot?status.png)](https://godoc.org/github.com/ugjka/kittybot)

A hard fork of [github.com/whyrusleeping/hellabot](https://github.com/whyrusleeping/hellabot)

![kittybot](kitty.png?raw=true)

Kitten approved Internet Relay Chat (IRC) bot. KittyBot is an easily hackable event-based IRC bot
framework with the ability to be updated without losing connection to the
server. To respond to an event, simply create a "Trigger" struct containing
two functions, one for the condition, and one for the action.

## Warning

We are at v0.0.X, the API may change without warning!!!

## Example Trigger

```go
var myTrigger = kitty.Trigger{
    Condition: func(bot *kitty.Bot, m *kitty.Message) bool {
        return m.Command == "PRIVMSG" && m.From == "ugjka"
    },
    Action: func(bot *kitty.Bot, m *kitty.Message) {
        bot.Reply(m, "ugjka said something")
    },
}
```

The trigger makes the bot reply whenever ugjka says something, in the channel or in private. Use the code snippet below to make the bot and add the trigger.

```go
bot := kitty.NewBot("irc.libera.chat:6667", "kittybot")
bot.AddTrigger(myTrigger)
bot.Run() // Blocks until disconnect
```

The 'To' field on the message object in triggers will refer to the channel that
a given message is in unless it is a server message or a user-to-user private message. In such cases, the field will be the target user's name.

For more example triggers, check the examples directory.

## The Message struct

The message struct is primarily what you will be dealing with when building
triggers.
This is mainly the ircmsg.Message struct with some additions.
See [ircmsg.Message](https://pkg.go.dev/github.com/ugjka/ircmsg#Message)

```go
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
```

## Connection Passing

KittyBot can restart without dropping its connection to the server
(on Linux machines, and BSD flavors) by passing the TCP connection through a UNIX domain socket.
This allows you to update triggers and other addons without actually logging
your bot out of the IRC, avoiding the loss of op status and spamming the channel
with constant join/part messages. To do this, run the program again with
the same nick and without killing the first program (different nicks won't reuse the same bot instance). The first program will shut down, and the new one
will take over. The new one needs session hijacking enabled:

```go
bot := kitty.NewBot("irc.libera.chat:6667", "kittybot", kitty.ReconOpt())
for !bot.Run() {
    // disconnected, reconnect after a while
    time.Sleep(time.Minute)
}
// taken over by a newer instance
```

Run returns true in the program that got taken over, so a reconnect loop like
this stops there. In the one that took over HijackAfterFunc runs, if you need to
restore some state.

**This does not work with SSL connections, because we can't hand over an SSL connection's state.**
With SSL, ReconOpt is ignored: the bot logs a warning and connects as usual.

## Security

KittyBot supports both SSL and SASL for secure connections to whichever server
you like. To enable SSL, pass the following option to the NewBot function.

```go
sslOption := func(bot *kitty.Bot) {
    bot.SSL = true
}

bot := kitty.NewBot("irc.libera.chat:6697", "kittybot", sslOption)
bot.Run() // Blocks until disconnect
```

To use SASL to authenticate with the server, as the account named like the bot's nick:

```go
bot := kitty.NewBot("irc.libera.chat:6697", "kittybot", sslOption, kitty.SaslAuth("somepassword"))
bot.Run() // Blocks until disconnect
```

To log in to another account, set SASLNick and SASLPassword:

```go
saslOption := func(bot *kitty.Bot) {
    bot.SASL = true
    bot.SASLNick = "myaccount"
    bot.SASLPassword = "somepassword"
}

bot := kitty.NewBot("irc.libera.chat:6697", "kittybot", sslOption, saslOption)
bot.Run() // Blocks until disconnect
```

Note: SASL does not require SSL but can be used in combination.

## Passwords

For servers that require a password in the initial registration (PASS), set
the Password field of the Bot struct in an option or before calling Run.
With SASLNick/SASLPassword set, Password is sent as PASS as well.

## Connect Commands

To send some commands every time the bot connects, set ConnectCommands. They go
out in order once the server has welcomed the bot, before it joins its channels.
For example, to log in to NickServ on a network without SASL:

```go
loginOption := func(bot *kitty.Bot) {
    bot.ConnectCommands = []string{"NICKSERV IDENTIFY kittybot somepassword"}
}

bot := kitty.NewBot("irc.example.org:6697", "kittybot", sslOption, loginOption)
bot.Run() // Blocks until disconnect
```

They are raw IRC lines, like Send takes, not client commands: NICKSERV is what
`/nickserv` sends in most clients. If the server doesn't know it, message
NickServ instead: `PRIVMSG NickServ :IDENTIFY kittybot somepassword`.

The bot pauses for a second after each one, so services have time to log it in
before it joins. A session taken over with ReconOpt doesn't send them again.

## Debugging

KittyBot uses github.com/inconshreveable/log15 for logging.
See [http://godoc.org/github.com/inconshreveable/log15](http://godoc.org/github.com/inconshreveable/log15)

By default, it discards all logs. To see any logs, give it a better handler,
either after NewBot or in an option.
Example: This would only show INFO level and above logs, logging to STDOUT

```go
import log "gopkg.in/inconshreveable/log15.v2"

logHandler := log.LvlFilterHandler(log.LvlInfo, log.StdoutHandler)
bot.Logger.SetHandler(logHandler)
```

DEBUG level logs every line sent and received. Parameters of PASS, OPER and
AUTHENTICATE are shown as `<redacted>`, but other text isn't, so if you send
a password some other way (like to NickServ) it shows up there.

Note: This might be revisited in the future.

## Why

What do you need an IRC bot for you ask? Well, I've gone through the trouble of
compiling a list of fun things for you! The following are some of the things KittyBot is
currently being used for:

- AutoOp Bot: ops you when you join the channel
- Stats counting bot: counts how often people talk in a channel
- Mock users, you don't like by repeating what they say
- Fire a USB dart launcher on a given command
- Control an MPD radio stream based on chat commands
- Award praise to people for guessing a random number
- Scrape news sites for relevant articles and send them to a channel
- And many other 'fun' things!

## References

- [Client Protocol, RFC 2812](http://tools.ietf.org/html/rfc2812)
- [SASL Authentication](https://ircv3.net/specs/extensions/sasl-3.1)
- [IRCv3 Documentation](https://ircv3.net/irc/)

## Contributors before the hard fork

- @[sorcix](https://github.com/sorcix)
- @[whyrusleeping](https://github.com/whyrusleeping)
- @[flexd](https://github.com/flexd)
- @[icholy](https://github.com/icholy)
- @[bbriggs](https://github.com/bbriggs)
- @[Luzifer](https://github.com/Luzifer)
- @[mudler](https://github.com/mudler)
- @[jonreyna](https://github.com/jonreyna)
- @[miloprice](https://github.com/miloprice)
- @[m-242](https://github.com/m-242)
- @[antifuchs](https://github.com/antifuchs)
- @[JReyLBC](https://github.com/)
- @[ForrestWeston](https://github.com/ForrestWeston)
- @[affankingkhan](https://github.com/affankingkhan)
- @[Villawhatever](https://github.com/Villawhatever)
