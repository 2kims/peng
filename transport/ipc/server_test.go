package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"

	"github.com/2kims/gindog/eventbus"
	"github.com/2kims/gindog/server"
)

// pipePair returns two net.Pipe halves wrapped in {reader, writer}
// pairs the IPC server expects.
func pipePair() (net.Conn, net.Conn) { return net.Pipe() }

func TestIPCRoundTripRequestResponse(t *testing.T) {
	mux := server.NewMux()
	mux.Handle("GET", "/echo", func(r *server.Request) server.Response {
		return server.JSON(200, map[string]string{"path": r.Path})
	})
	mux.Handle("POST", "/migrations/{version}", func(r *server.Request) server.Response {
		return server.JSON(201, map[string]string{
			"version": r.Params["version"],
			"body":    string(r.Body),
		})
	})

	serverSide, clientSide := pipePair()
	defer serverSide.Close()
	defer clientSide.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New(mux, nil, serverSide, serverSide)
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.Serve(ctx) }()

	clientReader := bufio.NewReader(clientSide)
	clientWriter := NewFrameWriter(clientSide)

	// case 1: GET /echo
	send(t, clientWriter, map[string]any{
		"id":     "r1",
		"type":   "request",
		"method": "GET",
		"path":   "/echo",
	})
	resp := recv(t, clientReader)
	if resp["type"] != "response" || resp["id"] != "r1" {
		t.Fatalf("unexpected envelope: %+v", resp)
	}
	if int(resp["status"].(float64)) != 200 {
		t.Errorf("status: %v", resp["status"])
	}

	// case 2: POST /migrations/{version} with a body
	send(t, clientWriter, map[string]any{
		"id":     "r2",
		"type":   "request",
		"method": "POST",
		"path":   "/migrations/20260101120000",
		"body":   map[string]string{"name": "init"},
	})
	resp = recv(t, clientReader)
	if int(resp["status"].(float64)) != 201 {
		t.Errorf("status: %v", resp["status"])
	}
	body, _ := json.Marshal(resp["body"])
	want := `{"body":"{\"name\":\"init\"}","version":"20260101120000"}`
	if string(body) != want {
		t.Errorf("body: got %s, want %s", body, want)
	}

	// case 3: unknown path → error envelope with 404 problem
	send(t, clientWriter, map[string]any{
		"id":     "r3",
		"type":   "request",
		"method": "GET",
		"path":   "/nope",
	})
	resp = recv(t, clientReader)
	if int(resp["status"].(float64)) != 404 {
		t.Errorf("404 path: %v", resp["status"])
	}

	cancel()
	clientSide.Close()
	select {
	case <-srvDone:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not exit after cancel")
	}
}

func TestIPCEventDelivery(t *testing.T) {
	mux := server.NewMux()
	bus := eventbus.New()

	serverSide, clientSide := pipePair()
	defer serverSide.Close()
	defer clientSide.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New(mux, bus, serverSide, serverSide)
	go func() { _ = srv.Serve(ctx) }()

	// Give the event loop a moment to subscribe.
	time.Sleep(10 * time.Millisecond)

	bus.Publish(eventbus.Event{
		Kind:    "schema_changed",
		Payload: map[string]string{"at": "2026-01-01T00:00:00Z"},
	})

	clientReader := bufio.NewReader(clientSide)
	resp := recv(t, clientReader)
	if resp["type"] != "event" {
		t.Fatalf("want event, got %+v", resp)
	}
	if resp["kind"] != "schema_changed" {
		t.Errorf("kind: %v", resp["kind"])
	}
	if int(resp["event_id"].(float64)) != 1 {
		t.Errorf("event_id: %v", resp["event_id"])
	}
}

// --- helpers -----------------------------------------------------------

func send(t *testing.T, fw *FrameWriter, env map[string]any) {
	t.Helper()
	buf, _ := json.Marshal(env)
	if _, err := fw.WriteFrame(buf); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func recv(t *testing.T, r *bufio.Reader) map[string]any {
	t.Helper()
	body, err := ReadFrame(r)
	if err != nil {
		if err == io.EOF {
			t.Fatal("unexpected EOF")
		}
		t.Fatalf("recv: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}
