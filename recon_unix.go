//go:build freebsd || openbsd || dragonfly || netbsd || darwin || solaris || illumos

package kitty

import (
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
)

// Unix domain socket address for other Unixes
func (bot *Bot) unixSockPath() string {
	return fmt.Sprintf("/tmp/%s-%s-bot.sock", bot.Host, bot.Nick)
}

// The instance listening on the socket holds a lock on this file
func (bot *Bot) unixLockPath() string {
	return fmt.Sprintf("/tmp/%s-%s-bot.lock", bot.Host, bot.Nick)
}

// listenHijack listens for an instance that hijacks our session. A socket
// file stays behind when its instance is gone, and only the lock tells
// that from one in use: without it we'd take over the socket of another
// instance of this bot that's running. unlock releases the lock.
// The lock is an fcntl one (Solaris has no flock), so it doesn't keep
// out another bot with the same host and nick in this process
func (bot *Bot) listenHijack() (*net.UnixListener, func(), error) {
	lock, err := os.OpenFile(bot.unixLockPath(), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, nil, err
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	err = syscall.FcntlFlock(lock.Fd(), syscall.F_SETLK, &lk)
	if err != nil {
		lock.Close()
		return nil, nil, fmt.Errorf("%s is locked: %w", bot.unixLockPath(), err)
	}
	var once sync.Once
	unlock := func() { once.Do(func() { lock.Close() }) }

	// Left behind by an instance that's gone, we can ignore any error here
	syscall.Unlink(bot.unixSockPath())

	unaddr, err := net.ResolveUnixAddr("unix", bot.unixSockPath())
	if err != nil {
		unlock()
		return nil, nil, err
	}
	list, err := net.ListenUnix("unix", unaddr)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return list, unlock, nil
}

// dialHijack connects to the instance whose session we hijack
func (bot *Bot) dialHijack() (net.Conn, error) {
	return net.Dial("unix", bot.unixSockPath())
}
