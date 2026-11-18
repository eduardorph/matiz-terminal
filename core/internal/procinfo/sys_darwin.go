package procinfo

import (
	"bytes"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// Cmdline reads kern.procargs2: argc (int32), exec path, padding, argv…, env…
func Cmdline(pid int) []string {
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	rest := buf[4:]
	i := bytes.IndexByte(rest, 0) // end of exec path
	if i < 0 {
		return nil
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	var argv []string
	for len(argv) < argc && len(rest) > 0 {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			argv = append(argv, string(rest))
			break
		}
		argv = append(argv, string(rest[:j]))
		rest = rest[j+1:]
	}
	return argv
}

func listProcs() []proc {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil
	}
	out := make([]proc, 0, len(kps))
	for _, kp := range kps {
		pid := int(kp.Proc.P_pid)
		name := unix.ByteSliceToString(kp.Proc.P_comm[:]) // truncated to 16 chars
		if argv := Cmdline(pid); len(argv) > 0 {
			name = argv[0]
		}
		out = append(out, proc{pid: pid, ppid: int(kp.Eproc.Ppid), name: name})
	}
	return out
}
