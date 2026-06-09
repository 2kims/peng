package server

import "context"

// Stream is a unidirectional producer of JSON-encodable frames. The
// transport drives [Next] until done is true or ctx is canceled. HTTP
// formats each frame as an SSE event; IPC wraps each as a "chunk"
// envelope on the same channel as request/response; MCP refuses to
// register streaming routes.
type Stream interface {
	Next(ctx context.Context) (frame any, done bool, err error)
	Close() error
}

// ChannelStream adapts a channel of frames to the [Stream] interface.
// Closing the underlying channel (or canceling the context) ends the
// stream; transports always call Close, so it's safe to wire a cleanup
// goroutine there.
type ChannelStream struct {
	Ch        <-chan any
	OnClose   func()
	closed    bool
}

// Next blocks until a frame arrives, the channel closes (done=true), or
// the context is canceled.
func (s *ChannelStream) Next(ctx context.Context) (any, bool, error) {
	select {
	case <-ctx.Done():
		return nil, true, nil
	case f, ok := <-s.Ch:
		if !ok {
			return nil, true, nil
		}
		return f, false, nil
	}
}

// Close runs the OnClose hook exactly once.
func (s *ChannelStream) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.OnClose != nil {
		s.OnClose()
	}
	return nil
}

// --- response helpers --------------------------------------------------

// JSON returns a Response with status, JSON body, and standard headers
// implicitly set by transports.
func JSON(status int, body any) Response {
	return Response{Status: status, Body: body}
}

// NoContent returns a 204 with no body.
func NoContent() Response { return Response{Status: 204} }

// Streaming returns a Response that pumps frames from the given stream.
func Streaming(s Stream) Response {
	return Response{Status: 200, Stream: s}
}

// Problem returns an RFC 7807 problem+json error response. Handlers can
// return this directly when a request is invalid or fails.
func Problem(status int, title, detail string) Response {
	return Response{
		Status: status,
		Body: map[string]any{
			"type":   "about:blank",
			"title":  title,
			"status": status,
			"detail": detail,
		},
	}
}
