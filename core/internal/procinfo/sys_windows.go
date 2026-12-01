package procinfo

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

const processCommandLineInformation = 60 // Windows 8.1+

// Cmdline reads the command line of another process and splits it like the
// C runtime does.
func Cmdline(pid int) []string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, 4096)
	for {
		var n uint32
		err = windows.NtQueryInformationProcess(h, processCommandLineInformation,
			unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == nil {
			break
		}
		if n <= uint32(len(buf)) || n > 1<<20 {
			return nil
		}
		buf = make([]byte, n)
	}
	us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	argv, err := windows.DecomposeCommandLine(us.String())
	if err != nil {
		return nil
	}
	return argv
}

// Cwd of another process is not reliably readable on Windows (it lives in
// the target's PEB). The daemon uses the shell-reported directory (OSC 7 /
// OSC 9;9) instead.
func Cwd(pid int) string { return "" }

func listProcs() []proc {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var out []proc
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		out = append(out, proc{pid: int(e.ProcessID), ppid: int(e.ParentProcessID),
			name: windows.UTF16ToString(e.ExeFile[:])})
	}
	return out
}

// NewestChild approximates the "foreground job" on Windows, which has no
// process groups: the most recently started direct child of the shell.
func NewestChild(pid int) int {
	best, bestT := 0, int64(-1)
	for _, c := range Children(pid) {
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(c))
		if err != nil {
			continue
		}
		var created, exit, kernel, user windows.Filetime
		if windows.GetProcessTimes(h, &created, &exit, &kernel, &user) == nil {
			if t := created.Nanoseconds(); t > bestT {
				best, bestT = c, t
			}
		}
		windows.CloseHandle(h)
	}
	return best
}

func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

// terminate: Windows has no SIGTERM; console programs are ended outright.
func terminate(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}
