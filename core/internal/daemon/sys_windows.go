//go:build windows

package daemon

import (
	"os"
	"os/signal"

	"golang.org/x/sys/windows"
)

func lock(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, false, err
	}
	ol := new(windows.Overlapped)
	err = windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, ol)
	if err != nil {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

func notifyStop(stop chan struct{}) {
	term := make(chan os.Signal, 1)
	signal.Notify(term, os.Interrupt)
	go func() {
		<-term
		close(stop)
	}()
}
