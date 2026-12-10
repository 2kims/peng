//go:build integration

package baseline

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/integtest"
	"github.com/2kims/peng/pg"
	"github.com/2kims/peng/server"
	"github.com/2kims/peng/server/handlers"
)

// TestBaseline_MCPToolList: the tools `peng mcp` advertises, with
// their descriptions and input schemas, against a live Postgres.
func TestBaseline_MCPToolList(t *testing.T) {
	pool := integtest.StartPostgres(t)
	dsn := pool.Config().ConnString()

	dir := newProject(t)
	mustPeng(t, dir, "init")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pengBin, "mcp")
	cmd.WaitDelay = 10 * time.Second
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "PENG_DATABASE_URL="+dsn)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	send := func(msg string) {
		if _, err := io.WriteString(stdin, msg+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"baseline","version":"0"}}}`)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)

	type tool struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	var resp struct {
		ID     int `json:"id"`
		Result struct {
			Tools []tool `json:"tools"`
		} `json:"result"`
	}
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			if err := json.Unmarshal(sc.Bytes(), &resp); err == nil && resp.ID == 2 {
				done <- nil
				return
			}
		}
		done <- io.ErrUnexpectedEOF
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("no tools/list response: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for tools/list")
	}

	tools := resp.Result.Tools
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	var b strings.Builder
	for _, tl := range tools {
		var schema any
		_ = json.Unmarshal(tl.InputSchema, &schema)
		s, _ := json.MarshalIndent(schema, "", "  ")
		b.WriteString("=== " + tl.Name + "\n" + tl.Description + "\n" + string(s) + "\n")
	}
	golden(t, "mcp_tools", b.String())
}

// TestBaseline_ServerQueryAndInfo: POST /query and GET /info through
// the server mux with a real Postgres provider.
func TestBaseline_ServerQueryAndInfo(t *testing.T) {
	prevLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = prevLocal })

	pool := integtest.StartPostgres(t)
	p, err := pg.NewProvider(peng.Config{Dialect: peng.DialectPostgres, MigrationsDir: t.TempDir()}, pool)
	if err != nil {
		t.Fatal(err)
	}
	m := server.NewMux()
	d := &handlers.Deps{Provider: p, Version: "test"}
	handlers.RegisterMeta(m, d)
	handlers.RegisterQuery(m, d)
	ctx := context.Background()

	render := func(resp server.Response) string {
		raw, err := json.Marshal(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body any
		_ = json.Unmarshal(raw, &body)
		if mp, ok := body.(map[string]any); ok {
			if _, has := mp["duration_ms"]; has {
				mp["duration_ms"] = 0
			}
		}
		out, _ := json.MarshalIndent(map[string]any{"status": resp.Status, "body": body}, "", "  ")
		return string(out)
	}

	cases := []struct{ name, body string }{
		{"types", `{"sql":"SELECT 1::int AS i, 'x'::text AS t, true AS b, 1.5::numeric AS n, NULL::text AS nul, '{\"a\":1}'::jsonb AS j, '2026-01-02T03:04:05Z'::timestamptz AS ts, '\\x00ff'::bytea AS by, '00000000-0000-0000-0000-000000000001'::uuid AS u"}`},
		{"ddl", `{"sql":"CREATE TABLE baseline_t (id int)"}`},
		{"insert", `{"sql":"INSERT INTO baseline_t SELECT generate_series(1,3)"}`},
		{"truncated", `{"sql":"SELECT id FROM baseline_t ORDER BY id","row_limit":2}`},
		{"empty_result", `{"sql":"SELECT id FROM baseline_t WHERE id > 100"}`},
		{"syntax_error", `{"sql":"SELEC 1"}`},
		{"missing_table", `{"sql":"SELECT * FROM no_such_table"}`},
		{"empty_sql", `{"sql":""}`},
		{"bad_json", `{"sql":`},
	}
	var b strings.Builder
	for _, c := range cases {
		resp := m.Dispatch(ctx, "POST", "/query", nil, nil, json.RawMessage(c.body))
		b.WriteString("=== " + c.name + "\n" + render(resp) + "\n")
	}
	golden(t, "server_query", b.String())

	info := m.Dispatch(ctx, "GET", "/info", nil, nil, nil)
	golden(t, "server_info", render(info)+"\n")
}
