package daemon

import "testing"

func TestCwdTracker(t *testing.T) {
	var tr cwdTracker
	tr.feed([]byte("hello \x1b]7;file://host/home/u/my%20dir\x07$ "))
	if tr.cwd != "/home/u/my dir" {
		t.Fatalf("cwd = %q", tr.cwd)
	}
	// split across chunks, ST terminator
	tr.feed([]byte("\x1b]0;title\x07\x1b]7;file://h/tm"))
	tr.feed([]byte("p/x\x1b"))
	tr.feed([]byte("\\ rest"))
	if tr.cwd != "/tmp/x" {
		t.Fatalf("cwd = %q", tr.cwd)
	}
	tr.feed([]byte("\x1b]9;9;\"C:\\Users\\me\"\x07"))
	if tr.cwd != `C:\Users\me` {
		t.Fatalf("cwd = %q", tr.cwd)
	}
}
