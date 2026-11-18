// Package protocol implements the framing between Matiz windows and the daemon.
//
// Each message: 1 type byte + 4 length bytes (big-endian) + payload.
// See matiz/protocol.py for the list of message types; both must stay in sync.
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

const (
	Proto     = 1
	HeaderLen = 5
	MaxFrame  = 64 * 1024 * 1024
)

var ErrTooLarge = errors.New("message too large")

// Frame builds one message.
func Frame(kind byte, payload []byte) []byte {
	b := make([]byte, HeaderLen+len(payload))
	b[0] = kind
	binary.BigEndian.PutUint32(b[1:5], uint32(len(payload)))
	copy(b[HeaderLen:], payload)
	return b
}

// JFrame builds one message whose payload is v encoded as JSON.
func JFrame(kind byte, v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return Frame(kind, data)
}

type Message struct {
	Kind    byte
	Payload []byte
}

// Decoder accumulates bytes and returns complete messages.
type Decoder struct{ buf []byte }

func (d *Decoder) Feed(data []byte) ([]Message, error) {
	d.buf = append(d.buf, data...)
	var out []Message
	for len(d.buf) >= HeaderLen {
		n := binary.BigEndian.Uint32(d.buf[1:5])
		if n > MaxFrame {
			return out, ErrTooLarge
		}
		if len(d.buf) < HeaderLen+int(n) {
			break
		}
		p := make([]byte, n)
		copy(p, d.buf[HeaderLen:HeaderLen+int(n)])
		out = append(out, Message{Kind: d.buf[0], Payload: p})
		d.buf = d.buf[HeaderLen+int(n):]
	}
	if len(d.buf) == 0 {
		d.buf = nil // let the backing array go
	}
	return out, nil
}

// RuntimeDir is where the socket, lock and log live (private to the user).
func RuntimeDir() string {
	if d := os.Getenv("MATIZ_RUNTIME_DIR"); d != "" {
		return d
	}
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = os.TempDir()
		}
		return filepath.Join(base, "matiz", "run")
	case "darwin":
		// $TMPDIR is per user on macOS; XDG_RUNTIME_DIR normally does not exist.
		if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
			return filepath.Join(x, "matiz")
		}
		return filepath.Join(os.TempDir(), "matiz")
	default:
		base := os.Getenv("XDG_RUNTIME_DIR")
		if base == "" {
			base = "/tmp/matiz-" + strconv.Itoa(os.Getuid())
		}
		return filepath.Join(base, "matiz")
	}
}

func SocketPath() string { return filepath.Join(RuntimeDir(), "daemon.sock") }
