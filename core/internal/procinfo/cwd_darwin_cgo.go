//go:build darwin && cgo

package procinfo

/*
#include <libproc.h>
#include <string.h>
#include <sys/proc_info.h>

static int matiz_cwd(int pid, char *buf, int n) {
	struct proc_vnodepathinfo vpi;
	if (proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &vpi, sizeof(vpi)) <= 0) return -1;
	strlcpy(buf, vpi.pvi_cdir.vip_path, n);
	return 0;
}
*/
import "C"

import "unsafe"

// Cwd uses proc_pidinfo(PROC_PIDVNODEPATHINFO).
func Cwd(pid int) string {
	buf := make([]byte, 1024)
	if C.matiz_cwd(C.int(pid), (*C.char)(unsafe.Pointer(&buf[0])), C.int(len(buf))) != 0 {
		return ""
	}
	return C.GoString((*C.char)(unsafe.Pointer(&buf[0])))
}
