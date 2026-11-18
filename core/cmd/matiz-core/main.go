// matiz-core: the cross-platform core shared by the Matiz apps.
//
//	matiz-core daemon            serve in the foreground
//	matiz-core daemon --detach   start the daemon in the background and return
//	matiz-core socket            print the daemon socket path
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"matiz/core/internal/daemon"
	"matiz/core/internal/protocol"
)

func main() {
	if len(os.Args) < 2 {
		usage()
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
	case "socket":
		fmt.Println(protocol.SocketPath())
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: matiz-core daemon [--detach] | socket")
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
