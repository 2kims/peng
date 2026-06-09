// Package httpx wraps a [server.Mux] as an http.Handler. Stream
// responses are emitted as SSE; everything else is JSON.
package httpx

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/2kims/gindog/server"
)

// Wrap returns an http.Handler that proxies every request into the
// mux's Dispatch. Auth/CORS/logging belong in middleware around the
// returned handler, not in here — the mux itself is transport-agnostic.
func Wrap(m *server.Mux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "read body", err.Error())
			return
		}
		headers := pickHeaders(r.Header)

		res := m.Dispatch(r.Context(), r.Method, r.URL.Path, r.URL.Query(), headers, body)
		if res.Stream != nil {
			serveSSE(w, r, res)
			return
		}
		writeJSON(w, res)
	})
}

// pickHeaders narrows to the headers the mux actually consumes. Bulk
// HTTP-specific headers (User-Agent, Accept-Encoding, etc.) don't reach
// handlers — they're a transport concern, not a request concern.
func pickHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for _, k := range []string{"Authorization", "Idempotency-Key", "X-Gindog-API"} {
		if v := h.Get(k); v != "" {
			out[k] = v
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, res server.Response) {
	for k, v := range res.Headers {
		w.Header().Set(k, v)
	}
	if res.Body == nil {
		w.WriteHeader(res.Status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.Status)
	_ = json.NewEncoder(w).Encode(res.Body)
}

func writeProblem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "about:blank",
		"title":  title,
		"status": status,
		"detail": detail,
	})
}

func serveSSE(w http.ResponseWriter, r *http.Request, res server.Response) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeProblem(w, http.StatusInternalServerError,
			"streaming unsupported", "response writer cannot flush")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(res.Status)
	flusher.Flush()

	defer res.Stream.Close()
	for {
		frame, done, err := res.Stream.Next(r.Context())
		if err != nil || done {
			return
		}
		buf, err := json.Marshal(frame)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", buf)
		flusher.Flush()
	}
}
