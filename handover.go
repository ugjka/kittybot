package kitty

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"

	"github.com/ugjka/ircmsg"
)

// After the connection's fd, the instance handing over its session sends
// a line each with its prefix, its enabled caps (JSON) and its nick state
// (JSON). Older instances send and read only the first two lines, so
// either side may be an older one

// nickHandover is the nick handling the hijacking instance carries on with
type nickHandover struct {
	// the other nick we registered with, while we still ask for ours back
	Alt string `json:"alt,omitempty"`
	// longest nick the server takes, 0 if we don't know
	Limit int `json:"limit,omitempty"`
}

// nickHandover returns the nick state to hand over
func (bot *Bot) nickHandover() nickHandover {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	st := bot.nickState
	nh := nickHandover{Limit: st.limit}
	// still on the other nick, not one changed to since
	if st.alt != "" && bot.nick == st.alt {
		nh.Alt = st.alt
	}
	return nh
}

// writeHandover sends the session's state to the hijacking instance, in one
// write: an older instance closes the socket once it has read two lines,
// so a later write of the third would fail with a broken pipe
func (bot *Bot) writeHandover(w io.Writer) error {
	var buf bytes.Buffer
	buf.WriteString(bot.Prefix().String())
	buf.WriteByte('\n')
	enc := json.NewEncoder(&buf)
	err := enc.Encode(bot.capHandler.enabled())
	if err != nil {
		return err
	}
	err = enc.Encode(bot.nickHandover())
	if err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// readHandover reads what writeHandover sent. An older instance sends no
// nick state, and a bad one only means we don't ask for our nick back, so
// neither is an error
func readHandover(r io.Reader) (prefix *ircmsg.Prefix, caps map[string]bool, nh nickHandover, err error) {
	sc := bufio.NewScanner(r)
	if !sc.Scan() {
		return nil, nil, nh, scanError(sc)
	}
	prefix = ircmsg.ParsePrefix(sc.Text())
	if !sc.Scan() {
		return nil, nil, nh, scanError(sc)
	}
	caps = make(map[string]bool)
	err = json.Unmarshal(sc.Bytes(), &caps)
	if err != nil {
		return nil, nil, nh, err
	}
	if sc.Scan() {
		var got nickHandover
		if json.Unmarshal(sc.Bytes(), &got) == nil {
			nh = got
		}
	}
	return prefix, caps, nh, nil
}

// scanError is why sc stopped, io.ErrUnexpectedEOF if it ran out of input
func scanError(sc *bufio.Scanner) error {
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
