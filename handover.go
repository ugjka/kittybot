package kitty

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"

	"github.com/ugjka/ircmsg"
)

// After the connection's fd, the instance handing over its session sends
// a line each with its prefix, its enabled caps (JSON), its nick state
// (JSON) and what it read from the server but didn't handle (JSON). Older
// instances send and read only the first two or three lines, so either
// side may be an older one

// nickHandover is the nick handling the hijacking instance carries on with
type nickHandover struct {
	// the other nick we registered with, while we still ask for ours back
	Alt string `json:"alt,omitempty"`
	// longest nick the server takes, 0 if we don't know
	Limit int `json:"limit,omitempty"`
}

// incomingHandover is what the instance handing over read from the server
// but didn't handle: the start of a line, the rest follows on the connection
type incomingHandover struct {
	Unread []byte `json:"unread,omitempty"`
}

// maxHandoverLine is the longest line readHandover takes. The longest is
// the unread bytes, base64 in JSON: less than a line the reader takes
// (bufio.MaxScanTokenSize) in base64
const maxHandoverLine = 128 * 1024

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

// writeHandover sends the session's state and the unread bytes to the
// hijacking instance, in one write: an older instance closes the socket
// once it has read two or three lines, so a later write of the rest would
// fail with a broken pipe
func (bot *Bot) writeHandover(w io.Writer, unread []byte) error {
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
	err = enc.Encode(incomingHandover{Unread: unread})
	if err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}

// readHandover reads what writeHandover sent. An older instance sends no
// nick state or unread bytes. A bad nick state only means we don't ask for
// our nick back, and bad unread bytes cost a line, so neither is an error
func readHandover(r io.Reader) (prefix *ircmsg.Prefix, caps map[string]bool, nh nickHandover, unread []byte, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, maxHandoverLine)
	if !sc.Scan() {
		return nil, nil, nh, nil, scanError(sc)
	}
	prefix = ircmsg.ParsePrefix(sc.Text())
	if !sc.Scan() {
		return nil, nil, nh, nil, scanError(sc)
	}
	caps = make(map[string]bool)
	err = json.Unmarshal(sc.Bytes(), &caps)
	if err != nil {
		return nil, nil, nh, nil, err
	}
	if sc.Scan() {
		var got nickHandover
		if json.Unmarshal(sc.Bytes(), &got) == nil {
			nh = got
		}
	}
	if sc.Scan() {
		var in incomingHandover
		if json.Unmarshal(sc.Bytes(), &in) == nil {
			unread = in.Unread
		}
	}
	return prefix, caps, nh, unread, nil
}

// scanError is why sc stopped, io.ErrUnexpectedEOF if it ran out of input
func scanError(sc *bufio.Scanner) error {
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
