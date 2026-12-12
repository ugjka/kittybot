package kitty

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"

	"github.com/ftrvxmtrx/fd"
	"github.com/ugjka/ircmsg"
)

// Unix domain abstract socket address for reconnects
func (bot *Bot) unixAbstractAddr() string {
	return fmt.Sprintf("@%s-%s/bot", bot.Host, bot.Nick)
}

// startUnixListener starts up a unix domain socket listener for reconnects to
// be sent through
func (bot *Bot) startUnixListener() {
	defer bot.wg.Done()
	// Only a plain TCP connection can be handed over (not TLS
	// or a wrapped conn from a custom Dial), so don't offer one
	tcpCon, ok := bot.con.(*net.TCPConn)
	if !ok {
		bot.Debug("not listening for session hijacks, only plain tcp connections can be handed over")
		return
	}
	unaddr, err := net.ResolveUnixAddr("unix", bot.unixAbstractAddr())
	if err != nil {
		panic(err)
	}

	list, err := net.ListenUnix("unix", unaddr)
	if err != nil {
		panic(err)
	}
	if !bot.setUnixListener(list) {
		return
	}
	con, err := list.AcceptUnix()
	if err != nil {
		return
	}
	defer con.Close()
	list.Close()

	fi, err := tcpCon.File()
	if err != nil {
		panic(err)
	}
	// A duplicate of the connection's fd, keeping it would keep
	// the connection open after the new instance closes it
	defer fi.Close()
	err = fd.Put(con, fi)
	if err != nil {
		panic(err)
	}

	// Send own prefix and CAPs
	_, err = io.WriteString(con, bot.Prefix().String()+"\n")
	if err != nil {
		panic(err)
	}
	err = json.NewEncoder(con).Encode(bot.capHandler.enabled())
	if err != nil {
		panic(err)
	}
	bot.close("", nil)
	bot.hijacked = true
}

// Attempt to hijack session previously running bot
func (bot *Bot) hijackSession() bool {
	con, err := net.Dial("unix", bot.unixAbstractAddr())
	if err != nil {
		bot.Info("Couldnt restablish connection, no prior bot.", "err", err)
		return false
	}
	defer con.Close()
	ncon, err := fd.Get(con.(*net.UnixConn), 1, nil)
	if err != nil {
		panic(err)
	}
	defer ncon[0].Close()

	netcon, err := net.FileConn(ncon[0])
	if err != nil {
		panic(err)
	}

	// Read the reminder which should be our prefix and CAPs
	sc := bufio.NewScanner(con)
	if !sc.Scan() {
		panic(sc.Err())
	}
	prefix := ircmsg.ParsePrefix(sc.Text())
	if !sc.Scan() {
		panic(sc.Err())
	}
	caps := make(map[string]bool)
	err = json.Unmarshal(sc.Bytes(), &caps)
	if err != nil {
		panic(err)
	}
	if !bot.setCon(netcon) {
		return false
	}
	bot.restoreSession(prefix, caps)
	bot.reconnecting = true
	return true
}
