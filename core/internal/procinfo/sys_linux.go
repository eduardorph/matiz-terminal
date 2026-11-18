package procinfo

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// Cmdline returns the argv of pid (nil if unknown).
func Cmdline(pid int) []string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(raw) == 0 {
		return nil
	}
	raw = bytes.TrimSuffix(raw, []byte{0})
	return strings.Split(string(raw), "\x00")
}

// Cwd returns the working directory of pid ("" if unknown).
func Cwd(pid int) string {
	d, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	return d
}

func listProcs() []proc {
	ents, _ := os.ReadDir("/proc")
	var out []proc
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		r := strings.LastIndexByte(s, ')')
		if r < 0 {
			continue
		}
		f := strings.Fields(s[r+1:])
		if len(f) < 2 {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		name := ""
		if argv := Cmdline(pid); len(argv) > 0 {
			name = argv[0]
		}
		out = append(out, proc{pid: pid, ppid: ppid, name: name})
	}
	return out
}
