// Package ipc implements gindog's framed JSON-RPC transport for
// embedding hosts like gindog-viz.
//
// Frames are LSP-style: a sequence of `Header: Value\r\n` lines (only
// `Content-Length` is interpreted), an empty `\r\n`, then exactly
// Content-Length bytes of JSON payload. Multiple frames can flow in
// either direction over the same stream; each is self-delimited.
package ipc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const (
	// maxFrameBytes guards against runaway Content-Length values that
	// could be used to exhaust memory. 64 MiB comfortably fits any
	// realistic SQL body or schema dump; raise if a use case needs it.
	maxFrameBytes = 64 << 20
)

// ErrBadFrame is returned when the header section is malformed or
// Content-Length is missing/invalid.
var ErrBadFrame = errors.New("ipc: malformed frame")

// ReadFrame consumes one frame from r and returns its raw JSON payload.
// On EOF before any header bytes are read, returns io.EOF unwrapped so
// the caller can detect graceful shutdown.
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	headerSeen := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if err == io.EOF && !headerSeen && line == "" {
				return nil, io.EOF
			}
			return nil, fmt.Errorf("ipc: read header: %w", err)
		}
		headerSeen = true
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("%w: header missing colon: %q", ErrBadFrame, line)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		// Header names are case-insensitive per HTTP/LSP convention.
		if strings.EqualFold(k, "Content-Length") {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("%w: invalid Content-Length %q", ErrBadFrame, v)
			}
			contentLength = n
		}
		// Other headers reserved for future use; ignored.
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("%w: missing Content-Length", ErrBadFrame)
	}
	if contentLength > maxFrameBytes {
		return nil, fmt.Errorf("%w: payload %d exceeds limit %d",
			ErrBadFrame, contentLength, maxFrameBytes)
	}
	buf := make([]byte, contentLength)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, fmt.Errorf("ipc: read body: %w", err)
	}
	return buf, nil
}

// FrameWriter serializes writes to an underlying io.Writer. Multiple
// goroutines (request responses, stream chunks, events) post frames
// concurrently; the writer's mutex serializes them so they don't
// interleave on the wire.
type FrameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// NewFrameWriter wraps w. Caller retains ownership of w; closing the
// writer is the caller's responsibility (typically the IPC server's
// shutdown path).
func NewFrameWriter(w io.Writer) *FrameWriter {
	return &FrameWriter{w: w}
}

// WriteFrame emits header + body as one frame. Returns the byte count
// written and any underlying writer error.
func (fw *FrameWriter) WriteFrame(body []byte) (int, error) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	n, err := io.WriteString(fw.w, header)
	if err != nil {
		return n, err
	}
	m, err := fw.w.Write(body)
	return n + m, err
}
