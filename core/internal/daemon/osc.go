package daemon

import (
	"bytes"
	"net/url"
	"runtime"
	"strings"
)

// cwdTracker follows the directory the shell reports in its prompt:
//
//	OSC 7   ESC ] 7 ; file://host/path  (BEL | ESC \)   bash/zsh/fish integration
//	OSC 9;9 ESC ] 9 ; 9 ; "C:\path"     (BEL | ESC \)   PowerShell / Windows Terminal
//
// It is the only portable way to know the cwd on Windows.
type cwdTracker struct {
	tail []byte // unterminated sequence carried to the next chunk
	cwd  string
}

const maxOSC = 4096

func (t *cwdTracker) feed(data []byte) {
	buf := data
	if len(t.tail) > 0 {
		buf = append(t.tail, data...)
		t.tail = nil
	}
	for {
		i := bytes.Index(buf, []byte("\x1b]"))
		if i < 0 {
			if len(buf) > 0 && buf[len(buf)-1] == 0x1b {
				t.tail = []byte{0x1b}
			}
			return
		}
		buf = buf[i+2:]
		end, termLen := -1, 0
		for j := 0; j < len(buf) && j < maxOSC; j++ {
			if buf[j] == 0x07 {
				end, termLen = j, 1
				break
			}
			if buf[j] == 0x1b && j+1 < len(buf) && buf[j+1] == '\\' {
				end, termLen = j, 2
				break
			}
		}
		if end < 0 {
			if len(buf) < maxOSC {
				t.tail = append([]byte("\x1b]"), buf...)
			}
			return
		}
		if d := parseCwdOSC(string(buf[:end])); d != "" {
			t.cwd = d
		}
		buf = buf[end+termLen:]
	}
}

func parseCwdOSC(body string) string {
	switch {
	case strings.HasPrefix(body, "7;"):
		u, err := url.Parse(body[2:])
		if err != nil || u.Scheme != "file" || u.Path == "" {
			return ""
		}
		p := u.Path
		if runtime.GOOS == "windows" && len(p) > 2 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // /C:/Users → C:/Users
		}
		return p
	case strings.HasPrefix(body, "9;9;"):
		return strings.Trim(body[4:], `"`)
	}
	return ""
}
