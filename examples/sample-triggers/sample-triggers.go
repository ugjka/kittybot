// Some sample triggers, run them with:
// go run ./examples/sample-triggers -server irc.example.org:6667 -channel '#test'
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	kitty "github.com/ugjka/kittybot"
	log "gopkg.in/inconshreveable/log15.v2"
)

var serv = flag.String("server", "irc.coldfront.net:6667", "hostname and port for irc server to connect to")
var nick = flag.String("nick", "kittybot", "nickname for the bot")
var channel = flag.String("channel", "#test", "channel to join")

func main() {
	flag.Parse()
	bot := kitty.NewBot(*serv, *nick, func(bot *kitty.Bot) {
		bot.Channels = []string{*channel}
		bot.Logger.SetHandler(log.LvlFilterHandler(log.LvlInfo, log.StdoutHandler))
	})
	bot.AddTrigger(opPeople)
	bot.AddTrigger(sayInfoMessage)
	bot.AddTrigger(mpc)
	bot.Run()
}

// This trigger will op people in the given list who ask by saying "-opme"
// in a channel where the bot has ops.
// The list has services accounts, not nicks: anyone can take a nick,
// but the account tag is only there for someone who is logged in
// (the server needs to support the account-tag capability)
var oplist = []string{"ugjka", "madcotto", "bagpuss"}
var opPeople = kitty.Trigger{
	Condition: func(bot *kitty.Bot, m *kitty.Message) bool {
		if m.Command != "PRIVMSG" || m.Content != "-opme" || !strings.HasPrefix(m.To, "#") {
			return false
		}
		account, ok := m.GetTag("account")
		if !ok {
			return false
		}
		for _, s := range oplist {
			if account == s {
				return true
			}
		}
		return false
	},
	Action: func(bot *kitty.Bot, m *kitty.Message) {
		bot.ChMode(m.From, m.To, "+o")
	},
}

// This trigger will say the contents of the file "info" when prompted
var sayInfoMessage = kitty.Trigger{
	Condition: func(bot *kitty.Bot, m *kitty.Message) bool {
		return m.Command == "PRIVMSG" && m.Content == "-info"
	},
	Action: func(bot *kitty.Bot, m *kitty.Message) {
		info, err := os.ReadFile("info")
		if err != nil {
			bot.Error("can't read info", "err", err)
			return
		}
		// Msg splits the text into lines that fit
		bot.Msg(m.From, string(info))
	},
}

// This trigger will listen for -toggle, -next and -prev and then
// perform the mpc action of the same name to control an mpd server running
// on localhost
var mpc = kitty.Trigger{
	Condition: func(bot *kitty.Bot, m *kitty.Message) bool {
		return m.Command == "PRIVMSG" && (m.Content == "-toggle" || m.Content == "-next" || m.Content == "-prev")
	},
	Action: func(bot *kitty.Bot, m *kitty.Message) {
		var mpcCMD string
		switch m.Content {
		case "-toggle":
			mpcCMD = "toggle"
		case "-next":
			mpcCMD = "next"
		case "-prev":
			mpcCMD = "prev"
		default:
			fmt.Println("Invalid command.")
			return
		}
		cmd := exec.Command("/usr/bin/mpc", mpcCMD)
		err := cmd.Run()
		if err != nil {
			fmt.Printf("error: %s\n", err)
		}
	},
}
