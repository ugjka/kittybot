package kitty

import (
	"fmt"
	"net"
)

// Unix domain abstract socket address for reconnects
func (bot *Bot) unixAbstractAddr() string {
	return fmt.Sprintf("@%s-%s/bot", bot.Host, bot.Nick)
}

// listenHijack listens for an instance that hijacks our session. An abstract
// socket goes away with its instance, so if the address is in use another
// instance of this bot is running. Nothing to unlock here
func (bot *Bot) listenHijack() (*net.UnixListener, func(), error) {
	unaddr, err := net.ResolveUnixAddr("unix", bot.unixAbstractAddr())
	if err != nil {
		return nil, nil, err
	}
	list, err := net.ListenUnix("unix", unaddr)
	if err != nil {
		return nil, nil, err
	}
	return list, func() {}, nil
}

// dialHijack connects to the instance whose session we hijack
func (bot *Bot) dialHijack() (net.Conn, error) {
	return net.Dial("unix", bot.unixAbstractAddr())
}
