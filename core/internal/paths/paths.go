// Package paths: where Matiz keeps state and configuration on each OS.
// On Linux they match matiz/session.py (XDG); keep both in sync.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// StateDir: session.json, scrollback/, claude-limits.json.
func StateDir() string {
	if d := os.Getenv("MATIZ_STATE_DIR"); d != "" {
		return d
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home(), "Library", "Application Support", "Matiz")
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "Matiz")
		}
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		base = filepath.Join(home(), ".local", "state")
	}
	return filepath.Join(base, "matiz")
}

// ConfigDir: config.json, statusline-original.json.
func ConfigDir() string {
	if d := os.Getenv("MATIZ_CONFIG_DIR"); d != "" {
		return d
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home(), "Library", "Application Support", "Matiz")
	case "windows":
		if d := os.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, "Matiz")
		}
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(home(), ".config")
	}
	return filepath.Join(base, "matiz")
}

// EnvOr returns $name, or the path under the home directory.
func EnvOr(name string, rel ...string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return filepath.Join(append([]string{home()}, rel...)...)
}

// AtomicWrite (tmp + fsync + rename): survives a power loss.
func AtomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
