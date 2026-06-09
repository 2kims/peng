package ipc

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	fw := NewFrameWriter(&buf)

	payloads := [][]byte{
		[]byte(`{"id":"1","type":"request"}`),
		[]byte(`{"id":"2","type":"response","body":"multi\nline\nstring"}`),
		[]byte(`{}`),
	}
	for _, p := range payloads {
		if _, err := fw.WriteFrame(p); err != nil {
			t.Fatalf("WriteFrame: %v", err)
		}
	}

	r := bufio.NewReader(&buf)
	for i, want := range payloads {
		got, err := ReadFrame(r)
		if err != nil {
			t.Fatalf("frame %d: read: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("frame %d: got %q, want %q", i, got, want)
		}
	}
	if _, err := ReadFrame(r); !errors.Is(err, io.EOF) {
		t.Errorf("after last frame: want EOF, got %v", err)
	}
}

func TestReadFrameMalformed(t *testing.T) {
	cases := map[string]string{
		"missing content-length": "Foo: bar\r\n\r\n{}",
		"non-numeric length":     "Content-Length: NaN\r\n\r\n{}",
		"negative length":        "Content-Length: -1\r\n\r\n{}",
		"header missing colon":   "ContentLength 0\r\n\r\n",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			r := bufio.NewReader(strings.NewReader(raw))
			_, err := ReadFrame(r)
			if err == nil {
				t.Fatalf("want error, got nil")
			}
			if !errors.Is(err, ErrBadFrame) {
				t.Fatalf("want ErrBadFrame, got %v", err)
			}
		})
	}
}

func TestReadFrameEOFOnEmpty(t *testing.T) {
	r := bufio.NewReader(strings.NewReader(""))
	_, err := ReadFrame(r)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("want io.EOF on empty input, got %v", err)
	}
}
