package httpx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/2kims/gindog/server"
)

func TestHTTPJSONRoundTrip(t *testing.T) {
	mux := server.NewMux()
	mux.Handle("GET", "/healthz", func(*server.Request) server.Response {
		return server.JSON(200, map[string]bool{"ok": true})
	})
	mux.Handle("POST", "/echo", func(r *server.Request) server.Response {
		var b map[string]string
		_ = json.Unmarshal(r.Body, &b)
		return server.JSON(201, b)
	})

	srv := httptest.NewServer(Wrap(mux))
	defer srv.Close()

	res, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Errorf("status: %d", res.StatusCode)
	}

	res, err = http.Post(srv.URL+"/echo", "application/json",
		strings.NewReader(`{"name":"gindog"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 201 {
		t.Errorf("status: %d", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), `"name":"gindog"`) {
		t.Errorf("echo body: %s", body)
	}
}

func TestHTTPStreamingAsSSE(t *testing.T) {
	mux := server.NewMux()
	mux.Handle("GET", "/events", func(r *server.Request) server.Response {
		// Producer: emit two frames then end.
		ch := make(chan any, 2)
		ch <- map[string]string{"kind": "first"}
		ch <- map[string]string{"kind": "second"}
		close(ch)
		return server.Streaming(&server.ChannelStream{Ch: ch})
	}, server.WithStreaming())

	srv := httptest.NewServer(Wrap(mux))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type: %q", ct)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), `"first"`) {
		t.Errorf("missing first frame: %s", body)
	}
	if !strings.Contains(string(body), `"second"`) {
		t.Errorf("missing second frame: %s", body)
	}
	// SSE framing: each frame has "data: " prefix and a blank-line terminator.
	if !strings.Contains(string(body), "data: ") {
		t.Errorf("missing SSE data prefix: %s", body)
	}
}

func TestHTTPProblemOn404(t *testing.T) {
	mux := server.NewMux()
	mux.Handle("GET", "/known", func(*server.Request) server.Response {
		return server.NoContent()
	})
	srv := httptest.NewServer(Wrap(mux))
	defer srv.Close()

	res, _ := http.Get(srv.URL + "/unknown")
	if res.StatusCode != 404 {
		t.Errorf("status: %d", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), `"title":"not found"`) {
		t.Errorf("body: %s", body)
	}
}
