package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sync"

	"github.com/2kims/gindog/eventbus"
	"github.com/2kims/gindog/server"
)

// envelope is the JSON shape carried inside each frame's body. Type
// disambiguates the variants: client→server "request" / "cancel",
// server→client "response" / "chunk" / "stream_end" / "event" / "error".
type envelope struct {
	ID      string            `json:"id,omitempty"`
	Type    string            `json:"type"`
	Method  string            `json:"method,omitempty"`
	Path    string            `json:"path,omitempty"`
	Query   map[string]string `json:"query,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`

	// server→client only
	Status  int             `json:"status,omitempty"`
	Frame   json.RawMessage `json:"frame,omitempty"`
	Problem any             `json:"problem,omitempty"`
	EventID uint64          `json:"event_id,omitempty"`
	Kind    string          `json:"kind,omitempty"`
	Payload any             `json:"payload,omitempty"`
}

// Server runs the IPC dispatch loop against a [server.Mux]. One Server
// instance serves a single stdio pair (or any io.Reader/io.Writer
// combo — net.Pipe is used in tests).
type Server struct {
	mux *server.Mux
	bus *eventbus.Bus
	in  io.Reader
	out io.Writer

	fw       *FrameWriter
	inflight sync.Map // id (string) → context.CancelFunc
}

// New returns an IPC server. bus may be nil to disable event push.
func New(mux *server.Mux, bus *eventbus.Bus, in io.Reader, out io.Writer) *Server {
	return &Server{
		mux: mux,
		bus: bus,
		in:  in,
		out: out,
		fw:  NewFrameWriter(out),
	}
}

// Serve blocks until ctx is canceled or the input stream closes. It
// runs the event pump in a goroutine and the read loop on the caller's
// goroutine.
func (s *Server) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	if s.bus != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.eventLoop(ctx)
		}()
	}

	err := s.readLoop(ctx)
	cancel()
	wg.Wait()
	return err
}

func (s *Server) readLoop(ctx context.Context) error {
	r := bufio.NewReader(s.in)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		body, err := ReadFrame(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			// Malformed input: report and try to continue. If the
			// underlying reader is wedged we'll loop on the same error;
			// callers should treat repeated framing errors as fatal at
			// the process level (e.g. an EOF would have already returned).
			s.writeError("", 400, "malformed frame", err.Error())
			continue
		}
		var env envelope
		if err := json.Unmarshal(body, &env); err != nil {
			s.writeError("", 400, "invalid envelope", err.Error())
			continue
		}
		switch env.Type {
		case "request":
			go s.dispatch(ctx, env)
		case "cancel":
			if env.ID == "" {
				continue
			}
			if v, ok := s.inflight.LoadAndDelete(env.ID); ok {
				v.(context.CancelFunc)()
			}
		default:
			s.writeError(env.ID, 400, "unknown envelope type", env.Type)
		}
	}
}

func (s *Server) dispatch(parent context.Context, env envelope) {
	ctx, cancel := context.WithCancel(parent)
	if env.ID != "" {
		s.inflight.Store(env.ID, context.CancelFunc(cancel))
		defer s.inflight.Delete(env.ID)
	}
	defer cancel()

	query := url.Values{}
	for k, v := range env.Query {
		query.Set(k, v)
	}
	res := s.mux.Dispatch(ctx, env.Method, env.Path, query, env.Headers, env.Body)

	if res.Stream != nil {
		s.streamOut(ctx, env.ID, res.Stream)
		return
	}
	s.writeResponse(env.ID, res)
}

func (s *Server) streamOut(ctx context.Context, id string, st server.Stream) {
	defer st.Close()
	for {
		frame, done, err := st.Next(ctx)
		if err != nil {
			s.writeError(id, 500, "stream error", err.Error())
			return
		}
		if done {
			s.writeStreamEnd(id)
			return
		}
		s.writeChunk(id, frame)
	}
}

func (s *Server) eventLoop(ctx context.Context) {
	sub := s.bus.Subscribe(128)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.Ch:
			if !ok {
				return
			}
			s.writeEvent(ev)
		}
	}
}

// --- frame writers -----------------------------------------------------

func (s *Server) writeResponse(id string, res server.Response) {
	env := envelope{ID: id, Type: "response", Status: res.Status}
	if res.Body != nil {
		raw, err := json.Marshal(res.Body)
		if err != nil {
			s.writeError(id, 500, "encode response", err.Error())
			return
		}
		env.Body = raw
	}
	s.writeEnvelope(env)
}

func (s *Server) writeChunk(id string, frame any) {
	raw, err := json.Marshal(frame)
	if err != nil {
		s.writeError(id, 500, "encode chunk", err.Error())
		return
	}
	s.writeEnvelope(envelope{ID: id, Type: "chunk", Frame: raw})
}

func (s *Server) writeStreamEnd(id string) {
	s.writeEnvelope(envelope{ID: id, Type: "stream_end"})
}

func (s *Server) writeError(id string, status int, title, detail string) {
	s.writeEnvelope(envelope{
		ID:     id,
		Type:   "error",
		Status: status,
		Problem: map[string]any{
			"type":   "about:blank",
			"title":  title,
			"status": status,
			"detail": detail,
		},
	})
}

func (s *Server) writeEvent(ev eventbus.Event) {
	s.writeEnvelope(envelope{
		Type:    "event",
		EventID: ev.ID,
		Kind:    ev.Kind,
		Payload: ev.Payload,
	})
}

func (s *Server) writeEnvelope(env envelope) {
	buf, err := json.Marshal(env)
	if err != nil {
		// Should be unreachable for well-formed envelope structs.
		buf = []byte(fmt.Sprintf(`{"type":"error","problem":{"title":"marshal envelope","detail":%q}}`, err.Error()))
	}
	_, _ = s.fw.WriteFrame(buf)
}
