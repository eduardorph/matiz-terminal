package protocol

import (
	"bytes"
	"testing"
)

func TestRoundTripAndPartialFeed(t *testing.T) {
	stream := append(Frame('O', []byte("hello")), JFrame('R', map[string]int{"rows": 3})...)
	stream = append(stream, Frame('K', nil)...)
	var d Decoder
	var got []Message
	for i := range stream { // one byte at a time
		m, err := d.Feed(stream[i : i+1])
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, m...)
	}
	if len(got) != 3 {
		t.Fatalf("got %d messages", len(got))
	}
	if got[0].Kind != 'O' || !bytes.Equal(got[0].Payload, []byte("hello")) {
		t.Fatalf("bad first message %+v", got[0])
	}
	if got[1].Kind != 'R' || string(got[1].Payload) != `{"rows":3}` {
		t.Fatalf("bad second message %q", got[1].Payload)
	}
	if got[2].Kind != 'K' || len(got[2].Payload) != 0 {
		t.Fatalf("bad third message %+v", got[2])
	}
}

func TestTooLarge(t *testing.T) {
	var d Decoder
	if _, err := d.Feed([]byte{'O', 0xff, 0xff, 0xff, 0xff}); err != ErrTooLarge {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}
