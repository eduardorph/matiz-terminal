//go:build windows

package ptyproc

import (
	"errors"
	"os"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type winProc struct {
	hpc     windows.Handle // pseudo console
	process windows.Handle
	job     windows.Handle
	pid     int
	in      *os.File
	out     *os.File
	exited  chan struct{}
	code    int

	closeOnce sync.Once
}

// Start runs opts.Argv attached to a ConPTY. The process (and everything it
// starts) is placed in a Job Object so that closing the tab kills the tree.
func Start(opts Options) (Process, error) {
	opts.normalize()
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	closeAll := func(hs ...windows.Handle) {
		for _, h := range hs {
			if h != 0 {
				windows.CloseHandle(h)
			}
		}
	}
	var hpc windows.Handle
	size := windows.Coord{X: int16(opts.Cols), Y: int16(opts.Rows)}
	if err := windows.CreatePseudoConsole(size, inR, outW, 0, &hpc); err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, err
	}
	// The pseudo console keeps its own duplicates of these ends.
	closeAll(inR, outW)

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		closeAll(inW, outR)
		return nil, err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&hpc)), unsafe.Sizeof(hpc)); err != nil {
		windows.ClosePseudoConsole(hpc)
		closeAll(inW, outR)
		return nil, err
	}

	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	si.Flags = windows.STARTF_USESTDHANDLES // no inherited std handles: everything goes through the ConPTY

	argv := append([]string{lookPath(opts.Argv[0], opts.Env)}, opts.Argv[1:]...)
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		closeAll(inW, outR)
		return nil, err
	}
	dir, _ := windows.UTF16PtrFromString(opts.Dir)
	env := envBlock(opts.Env)

	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := windows.CreateProcess(nil, cmdline, nil, nil, false, flags, &env[0], dir, &si.StartupInfo, &pi); err != nil {
		windows.ClosePseudoConsole(hpc)
		closeAll(inW, outR)
		return nil, err
	}
	job, _ := windows.CreateJobObject(nil, nil)
	if job != 0 {
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, _ = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
		_ = windows.AssignProcessToJobObject(job, pi.Process)
	}
	windows.ResumeThread(pi.Thread)
	windows.CloseHandle(pi.Thread)

	p := &winProc{
		hpc: hpc, process: pi.Process, job: job, pid: int(pi.ProcessId),
		in:     os.NewFile(uintptr(inW), "conpty-in"),
		out:    os.NewFile(uintptr(outR), "conpty-out"),
		exited: make(chan struct{}),
	}
	go func() {
		windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		var code uint32
		_ = windows.GetExitCodeProcess(pi.Process, &code)
		p.code = int(code)
		close(p.exited)
		// The output pipe only reaches EOF once the pseudo console is closed.
		p.closeConsole()
	}()
	return p, nil
}

// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION (not exposed by x/sys/windows).
type jobAccounting struct {
	TotalUserTime, TotalKernelTime                 int64
	ThisPeriodTotalUserTime, ThisPeriodTotalKernel int64
	TotalPageFaultCount, TotalProcesses            uint32
	ActiveProcesses, TotalTerminatedProcesses      uint32
}

const jobObjectBasicAccountingInformation = 1

func envBlock(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	return append(b, 0, 0)
}

func (p *winProc) closeConsole() {
	p.closeOnce.Do(func() { windows.ClosePseudoConsole(p.hpc) })
}

func (p *winProc) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *winProc) Write(b []byte) (int, error) { return p.in.Write(b) }

func (p *winProc) Resize(rows, cols int) error {
	return windows.ResizePseudoConsole(p.hpc, windows.Coord{X: int16(max(1, cols)), Y: int16(max(1, rows))})
}

func (p *winProc) Nudge(rows, cols int) {
	_ = p.Resize(rows, max(1, cols-1))
	_ = p.Resize(rows, cols)
}

func (p *winProc) Pid() int { return p.pid }

// Foreground: Windows has no process groups; the daemon asks procinfo instead.
func (p *winProc) Foreground() int { return 0 }

// Hangup: Windows has no SIGHUP; closing the pseudo console sends
// CTRL_CLOSE_EVENT to the attached processes, which is the closest equivalent.
func (p *winProc) Hangup() { p.closeConsole() }

func (p *winProc) Gone() bool {
	if p.job == 0 {
		ev, _ := windows.WaitForSingleObject(p.process, 0)
		return ev == windows.WAIT_OBJECT_0
	}
	var info jobAccounting
	err := windows.QueryInformationJobObject(p.job, jobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return err == nil && info.ActiveProcesses == 0
}

func (p *winProc) ForceKill() {
	if p.job != 0 {
		_ = windows.TerminateJobObject(p.job, 1)
	} else {
		_ = windows.TerminateProcess(p.process, 1)
	}
}

func (p *winProc) Exited() <-chan struct{} { return p.exited }
func (p *winProc) ExitCode() int           { return p.code }

func (p *winProc) Close() error {
	p.closeConsole()
	err := errors.Join(p.in.Close(), p.out.Close())
	if p.job != 0 {
		windows.CloseHandle(p.job) // KILL_ON_JOB_CLOSE: nothing outlives the tab
	}
	return err
}
