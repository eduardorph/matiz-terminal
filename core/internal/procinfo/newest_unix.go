//go:build unix

package procinfo

// NewestChild is only needed on Windows; Unix uses the terminal's foreground group.
func NewestChild(pid int) int { return 0 }
