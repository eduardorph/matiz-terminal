// matiz-core: the cross-platform core shared by the Matiz apps.
//
//	matiz-core daemon            serve in the foreground
//	matiz-core daemon --detach   start the daemon in the background and return
//	matiz-core socket            print the daemon socket path
//	matiz-core query '<json>'    send a query to the running daemon, e.g.
//	                             '{"op":"sessions"}' or '{"op":"info","id":"<pane id>"}'
//	matiz-core usage [--now T]   print AI tool usage as JSON (one-shot)
//	matiz-core statusline        Claude Code status line relay (records plan limits)
//	matiz-core limits enable|disable   install/remove that relay in ~/.claude/settings.json
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"matiz/core/internal/daemon"
	"matiz/core/internal/limits"
	"matiz/core/internal/protocol"
	"matiz/core/internal/usage"
)

func main() {
	if len(os.Args) < 2 {
		usage_()
	}
	switch os.Args[1] {
	case "daemon":
		if len(os.Args) > 2 && os.Args[2] == "--detach" {
			if err := detach(); err != nil {
				fmt.Fprintln(os.Stderr, "matiz-core:", err)
				os.Exit(1)
			}
			return
		}
		if err := daemon.Run(protocol.SocketPath()); err != nil {
			fmt.Fprintln(os.Stderr, "matiz-core:", err)
			os.Exit(1)
		}
	case "query":
		if len(os.Args) < 3 {
			usage_()
		}
		if err := query(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "matiz-core:", err)
			os.Exit(1)
		}
	case "usage":
		now := time.Now()
		if len(os.Args) > 3 && os.Args[2] == "--now" { // fixed clock, for tests
			if f, err := strconv.ParseFloat(os.Args[3], 64); err == nil {
				now = time.Unix(0, int64(f*1e9))
			}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(usage.NewCollector().Collect(now))
	case "statusline":
		os.Exit(limits.Statusline(os.Stdin, os.Stdout))
	case "limits":
		var err error
		switch {
		case len(os.Args) > 2 && os.Args[2] == "enable":
			var self string
			if self, err = os.Executable(); err == nil {
				err = limits.Enable(self)
			}
		case len(os.Args) > 2 && os.Args[2] == "disable":
			err = limits.Disable()
		default:
			usage_()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "matiz-core:", err)
			os.Exit(1)
		}
	case "socket":
		fmt.Println(protocol.SocketPath())
	default:
		usage_()
	}
}

func usage_() {
	fmt.Fprintln(os.Stderr, "usage: matiz-core daemon [--detach] | socket | query '<json>' | usage | statusline | limits enable|disable")
	os.Exit(2)
}

// detach starts "matiz-core daemon" independent from the caller (its own
// session / no console), so it survives the window that started it.
func detach() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := protocol.RuntimeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(self, "daemon")
	cmd.Dir = filepath.VolumeName(dir) + string(filepath.Separator)
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func query(req string) error {
	if !json.Valid([]byte(req)) {
		return errors.New("query must be JSON")
	}
	c, err := net.DialTimeout("unix", protocol.SocketPath(), time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write(protocol.Frame('Q', []byte(req))); err != nil {
		return err
	}
	var dec protocol.Decoder
	buf := make([]byte, 65536)
	for {
		n, err := c.Read(buf)
		msgs, derr := dec.Feed(buf[:n])
		for _, m := range msgs {
			if m.Kind == 'A' {
				fmt.Println(string(m.Payload))
				return nil
			}
		}
		if err != nil {
			return err
		}
		if derr != nil {
			return derr
		}
	}
}
