// Package journal writes entries with fields of their own to the systemd
// journal, so they can be found again by a field (journalctl FIELD=value).
package journal

import (
	"bytes"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
)

// Socket is where journald takes native entries.
const Socket = "/run/systemd/journal/socket"

// Priorities, as syslog numbers them.
const (
	Err     = 3
	Warning = 4
	Info    = 6
)

// Send writes one entry: its message, its priority and the fields given
// (upper-case names). It returns an error when journald is not there; the
// caller decides whether that matters.
func Send(priority int, message string, fields map[string]string) error {
	return send(Socket, priority, message, fields)
}

func send(socket string, priority int, message string, fields map[string]string) error {
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(encode(priority, message, fields))
	return err
}

// encode is journald's native format: NAME=value and a newline, or for a
// value with a newline in it the name, a newline, the value's length as 64
// bits little-endian, the value and a newline.
func encode(priority int, message string, fields map[string]string) []byte {
	var b bytes.Buffer
	put := func(name, value string) {
		if !strings.Contains(value, "\n") {
			b.WriteString(name + "=" + value + "\n")
			return
		}
		b.WriteString(name + "\n")
		_ = binary.Write(&b, binary.LittleEndian, uint64(len(value)))
		b.WriteString(value + "\n")
	}
	put("MESSAGE", message)
	put("PRIORITY", strconv.Itoa(priority))
	for name, value := range fields {
		put(name, value)
	}
	return b.Bytes()
}
