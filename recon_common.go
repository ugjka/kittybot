//go:build linux || freebsd || openbsd || dragonfly || netbsd || darwin || solaris || illumos

package kitty

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/ftrvxmtrx/fd"
)

// errNoConnection is when the other instance closed before passing its
// connection
var errNoConnection = errors.New("no connection was handed over")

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
	for {
		list, unlock, err := bot.listenHijack()
		if err != nil {
			bot.Warn("not listening for session hijacks, is another instance of this bot running?", "err", err)
			return
		}
		if !bot.setUnixListener(list) {
			unlock()
			return
		}
		con, err := list.AcceptUnix()
		// One hijack at a time
		list.Close()
		if err != nil {
			unlock()
			return
		}
		handedOver := bot.handOver(con, tcpCon, unlock)
		con.Close()
		unlock()
		if handedOver {
			bot.close("", nil)
			bot.hijacked = true
			return
		}
		// The session is still ours, wait for another hijack
	}
}

// handOver passes the connection and the session's state to the hijacking
// instance on con. It returns false if the connection wasn't passed, then
// the session is still ours. Once it's passed unlock lets the other
// instance listen for hijacks in turn
func (bot *Bot) handOver(con *net.UnixConn, tcpCon *net.TCPConn, unlock func()) bool {
	fi, err := tcpCon.File()
	if err != nil {
		bot.Error("session hijack failed, keeping the session", "err", err)
		return false
	}
	// A duplicate of the connection's fd, keeping it would keep
	// the connection open after the new instance closes it
	defer fi.Close()
	// Stop reading, what the server sends from here on is for the other
	// instance. So is the start of a line we have, the rest is on its way
	unread, resume, ok := bot.pauseIncoming()
	if !ok {
		// The session is over
		return false
	}
	err = fd.Put(con, fi)
	setNonblock(tcpCon)
	if err != nil {
		resume()
		bot.Error("session hijack failed, keeping the session", "err", err)
		return false
	}
	unlock()
	// Send own prefix, CAPs, nick state and the unread bytes
	err = bot.writeHandover(con, unread)
	if err != nil {
		// The other instance has the connection but not our state,
		// it drops the connection and connects anew
		bot.Error("couldn't send the session's state to the hijacking instance", "err", err)
	}
	return true
}

// setNonblock puts con back in non-blocking mode. fd.Put took the fd of
// its duplicate with Fd(), which puts it in blocking mode, and the two
// share it: a read would block where deadlines and Close() can't stop it
func setNonblock(con *net.TCPConn) {
	rc, err := con.SyscallConn()
	if err != nil {
		return
	}
	rc.Control(func(fd uintptr) {
		syscall.SetNonblock(int(fd), true)
	})
}

// Attempt to hijack session previously running bot
func (bot *Bot) hijackSession() bool {
	con, err := bot.dialHijack()
	if err != nil {
		bot.Info("Couldnt restablish connection, no prior bot.", "err", err)
		return false
	}
	defer con.Close()
	// Close() stops waiting for the other instance
	if !bot.setCancelDial(func() { con.Close() }) {
		return false
	}
	defer func() {
		bot.mu.Lock()
		bot.cancelDial = nil
		bot.mu.Unlock()
	}()
	// The other instance accepts and hands over in milliseconds. One
	// that's frozen never does, though connecting to it works: the
	// kernel queues the connection without it
	con.SetDeadline(time.Now().Add(bot.hijackTimeout))
	file, err := receiveFile(con.(*net.UnixConn))
	if err != nil {
		bot.hijackFailed(err)
		return false
	}
	defer file.Close()
	netcon, err := net.FileConn(file)
	if err != nil {
		bot.hijackFailed(err)
		return false
	}

	// Read the reminder which should be our prefix, CAPs, nick state
	// and the start of a line, if the other instance got only part of one
	prefix, caps, nh, unread, err := readHandover(con)
	if err != nil {
		// Without the state we can't carry on with the session
		netcon.Close()
		bot.hijackFailed(err)
		return false
	}
	if !bot.setCon(netcon) {
		return false
	}
	bot.restoreSession(prefix, caps, nh)
	bot.mu.Lock()
	bot.unread = unread
	bot.mu.Unlock()
	bot.reconnecting = true
	return true
}

// receiveFile receives the connection's fd as fd.Put sends it, on a byte
// of its own. fd.Get would wait in a recvmsg of its own, on a blocking
// copy of con's fd, where neither con's deadline nor Close() stops it
func receiveFile(con *net.UnixConn) (*os.File, error) {
	b := make([]byte, 1)
	oob := make([]byte, syscall.CmsgSpace(4))
	_, oobn, _, _, err := con.ReadMsgUnix(b, oob)
	if errors.Is(err, io.EOF) {
		return nil, errNoConnection
	}
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return nil, err
	}
	var fds []int
	for i := range msgs {
		got, err := syscall.ParseUnixRights(&msgs[i])
		if err == nil {
			fds = append(fds, got...)
		}
	}
	if len(fds) == 0 {
		return nil, errNoConnection
	}
	for _, extra := range fds[1:] {
		syscall.Close(extra)
	}
	return os.NewFile(uintptr(fds[0]), "hijacked connection"), nil
}

// hijackFailed logs why taking over the session failed, Run connects anew
// after it. Not if Close() stopped it
func (bot *Bot) hijackFailed(err error) {
	bot.mu.Lock()
	closing := bot.closing
	bot.mu.Unlock()
	switch {
	case closing:
	case errors.Is(err, os.ErrDeadlineExceeded):
		bot.Error("session hijack failed, connecting anew", "err", err,
			"why", "the other instance didn't hand over its session in time, is it stopped?")
	default:
		bot.Error("session hijack failed, connecting anew", "err", err)
	}
}
