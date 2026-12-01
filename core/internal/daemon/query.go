package daemon

import (
	"encoding/json"
	"os"
	"runtime"
	"slices"
	"time"

	"matiz/core/internal/limits"
	"matiz/core/internal/procinfo"
	"matiz/core/internal/usage"
)

// usageCollector is kept for the daemon's lifetime: later collections only
// read what was appended to the logs.
var usageCollector = usage.NewCollector()

// query answers a 'Q' request (on any connection, attached or not):
//
//	{"op":"info","id":<session>,"rerun":[[...]]?,"rerun_extra":[[...]]?}
//	                                               what runs in that session; "rerun" replaces
//	                                               the default list, "rerun_extra" extends it
//	{"op":"procs_named","name":"codex"}            how many such processes run
//	{"op":"sessions"}                              ids of the live sessions
//	{"op":"usage","refresh_auth"?:bool}            AI tool usage (see package usage)
//	{"op":"limits_enable"} / {"op":"limits_disable"}  Claude plan limits wrapper
//
// The answer ('A') echoes "op"; failures carry "error".
func (d *Daemon) query(payload []byte) map[string]any {
	var req struct {
		Op          string     `json:"op"`
		ID          string     `json:"id"`
		Name        string     `json:"name"`
		Rerun       [][]string `json:"rerun"`
		RerunExtra  [][]string `json:"rerun_extra"`
		RefreshAuth bool       `json:"refresh_auth"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return map[string]any{"error": err.Error()}
	}
	switch req.Op {
	case "info":
		rerun := req.Rerun
		if rerun == nil && len(req.RerunExtra) > 0 {
			rerun = append(slices.Clone(procinfo.DefaultRerun), req.RerunExtra...)
		}
		return d.info(req.ID, rerun)
	case "procs_named":
		return map[string]any{"op": req.Op, "count": procinfo.ProcsNamed(req.Name)}
	case "usage":
		if req.RefreshAuth {
			limits.ForgetAuthCache()
		}
		return map[string]any{"op": req.Op, "tools": usageCollector.Collect(time.Now())}
	case "limits_enable", "limits_disable":
		var err error
		if req.Op == "limits_enable" {
			var self string
			if self, err = os.Executable(); err == nil {
				err = limits.Enable(self)
			}
		} else {
			err = limits.Disable()
		}
		if err != nil {
			return map[string]any{"op": req.Op, "error": err.Error()}
		}
		return map[string]any{"op": req.Op, "enabled": limits.IsEnabled()}
	case "sessions":
		d.mu.Lock()
		ids := make([]string, 0, len(d.sessions))
		for id := range d.sessions {
			ids = append(ids, id)
		}
		d.mu.Unlock()
		return map[string]any{"op": req.Op, "ids": ids}
	}
	return map[string]any{"op": req.Op, "error": "unknown op"}
}

// info is what the window's probe needs, without reading /proc itself:
// the foreground program, the directories and how to resume it.
func (d *Daemon) info(id string, rerun [][]string) map[string]any {
	d.mu.Lock()
	s := d.sessions[id]
	if s == nil {
		d.mu.Unlock()
		return map[string]any{"op": "info", "error": "no such session"}
	}
	shell := s.proc.Pid()
	fg := s.proc.Foreground()
	oscCwd := s.osc.cwd
	d.mu.Unlock()
	if fg == 0 && runtime.GOOS == "windows" {
		fg = procinfo.NewestChild(shell)
	}

	shellCwd := procinfo.Cwd(shell)
	if shellCwd == "" {
		shellCwd = oscCwd
	}
	out := map[string]any{
		"op": "info", "id": id, "shell_pid": shell, "shell_cwd": nullable(shellCwd),
		"osc_cwd": nullable(oscCwd), "fg_pid": nil, "fg_cwd": nil, "resume": nil,
		"command": nil, "claude_status": nil, "cwd": nullable(shellCwd),
	}
	if fg == 0 {
		return out
	}
	out["fg_pid"] = fg
	fgCwd := procinfo.Cwd(fg)
	out["fg_cwd"] = nullable(fgCwd)
	if fgCwd != "" {
		out["cwd"] = fgCwd // directory of the foreground program, else the shell's
	}
	if r := procinfo.ResumeFor(fg, rerun); r != nil {
		out["resume"] = r
		out["command"] = procinfo.CommandLine(r.Argv)
		if r.Kind == "claude" {
			if sess := procinfo.ClaudeSession(fg); sess != nil {
				out["claude_status"] = sess["status"]
			}
		}
	}
	return out
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}
