//go:build unix

package daemon

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

func lock(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

// notifyStop closes stop on SIGTERM. SIGHUP/SIGINT are caught and dropped
// (catching instead of ignoring matters: ignored signals survive exec and
// would be inherited by the shells).
func notifyStop(stop chan struct{}) {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	drop := make(chan os.Signal, 8)
	signal.Notify(drop, syscall.SIGHUP, syscall.SIGINT)
	go func() {
		for range drop {
		}
	}()
	go func() {
		<-term
		close(stop)
	}()
}
