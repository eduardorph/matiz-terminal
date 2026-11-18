//go:build darwin && !cgo

package procinfo

import (
	"os/exec"
	"strconv"
	"strings"
)

// Cwd without cgo (cross-compiled builds): ask lsof. Slower, same answer.
func Cwd(pid int) string {
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "n") {
			return l[1:]
		}
	}
	return ""
}
