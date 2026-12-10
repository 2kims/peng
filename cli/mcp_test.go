package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/mark3labs/mcp-go/mcp"
)

// callToolReq constructs an mcp.CallToolRequest with the given
// arguments. Tests for filesystem-only and validation-only handlers
// don't need a real protocol round-trip — they just need a request
// shape mcp.ParseString / mcp.ParseBoolean understand.
func callToolReq(name string, args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      name,
			Arguments: args,
		},
	}
}

// resultText extracts the concatenated text content from a tool
// result, ignoring structured content. Useful for asserting on
// error messages.
func resultText(r *mcp.CallToolResult) string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// ── requireConfirm ───────────────────────────────────────────────

func TestRequireConfirm_RejectsMissingFlag(t *testing.T) {
	err := requireConfirm(callToolReq("migrate_down", nil))
	if err == nil {
		t.Fatal("expected error when confirm flag absent")
	}
	if !strings.Contains(err.Error(), "confirm:true") {
		t.Errorf("error should reference confirm:true, got: %v", err)
	}
}

func TestRequireConfirm_RejectsFalseFlag(t *testing.T) {
	err := requireConfirm(callToolReq("migrate_down", map[string]any{"confirm": false}))
	if err == nil {
		t.Fatal("expected error when confirm:false")
	}
}

func TestRequireConfirm_AcceptsTrueFlag(t *testing.T) {
	if err := requireConfirm(callToolReq("migrate_down", map[string]any{"confirm": true})); err != nil {
		t.Errorf("expected nil error for confirm:true, got: %v", err)
	}
}

// emptyServer returns an mcpServer with no provider — enough to test
// destructive gates and validation paths that error before reaching
// any DB operation.
func emptyServer() *mcpServer { return &mcpServer{} }

// ── handleMigrateDown destructive gate ───────────────────────────

func TestHandleMigrateDown_WithoutConfirm_ReturnsToolError(t *testing.T) {
	res, err := emptyServer().handleMigrateDown(context.Background(), callToolReq("migrate_down", nil))
	if err != nil {
		t.Fatalf("transport error unexpected: %v", err)
	}
	if res == nil || !res.IsError {
		t.Fatal("expected an IsError=true tool result")
	}
	if !strings.Contains(resultText(res), "confirm:true") {
		t.Errorf("expected confirm-required message, got: %q", resultText(res))
	}
}

func TestHandleMigrateRedo_WithoutConfirm_ReturnsToolError(t *testing.T) {
	res, _ := emptyServer().handleMigrateRedo(context.Background(), callToolReq("migrate_redo", nil))
	if res == nil || !res.IsError {
		t.Fatal("expected an IsError=true tool result")
	}
}

func TestHandleMigrateReset_WithoutConfirm_ReturnsToolError(t *testing.T) {
	res, _ := emptyServer().handleMigrateReset(context.Background(), callToolReq("migrate_reset", nil))
	if res == nil || !res.IsError {
		t.Fatal("expected an IsError=true tool result")
	}
}

// ── handleMigrateCreate filesystem path ──────────────────────────

func TestHandleMigrateCreate_RejectsMissingName(t *testing.T) {
	withTempProject(t, "testmod")
	res, _ := emptyServer().handleMigrateCreate(context.Background(), callToolReq("migrate_create", nil))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError=true for missing name")
	}
	if !strings.Contains(resultText(res), "name is required") {
		t.Errorf("got %q", resultText(res))
	}
}

func TestHandleMigrateCreate_RejectsInvalidName(t *testing.T) {
	withTempProject(t, "testmod")
	res, _ := emptyServer().handleMigrateCreate(context.Background(), callToolReq("migrate_create",
		map[string]any{"name": "Capitals"}))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError=true for invalid name")
	}
}

func TestHandleMigrateCreate_Succeeds(t *testing.T) {
	withTempProject(t, "testmod")
	res, err := emptyServer().handleMigrateCreate(context.Background(), callToolReq("migrate_create",
		map[string]any{"name": "via_mcp"}))
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	if res == nil || res.IsError {
		t.Fatalf("expected success result, got IsError=%v text=%q", res != nil && res.IsError, resultText(res))
	}
	if !strings.Contains(resultText(res), "via_mcp") {
		t.Errorf("expected name in output: %q", resultText(res))
	}
}

// ── handleSeedApply mutual-exclusion ─────────────────────────────

func TestHandleSeedApply_RequiresNameOrAll(t *testing.T) {
	res, _ := emptyServer().handleSeedApply(context.Background(), callToolReq("seed_apply", nil))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError for missing args")
	}
	if !strings.Contains(resultText(res), "name or set all") {
		t.Errorf("got %q", resultText(res))
	}
}

func TestHandleSeedApply_RejectsBothNameAndAll(t *testing.T) {
	res, _ := emptyServer().handleSeedApply(context.Background(), callToolReq("seed_apply",
		map[string]any{"name": "demo", "all": true}))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError for mutually-exclusive args")
	}
	if !strings.Contains(resultText(res), "mutually exclusive") {
		t.Errorf("got %q", resultText(res))
	}
}

// ── handleSeedCreate filesystem path ─────────────────────────────

func TestHandleSeedCreate_RejectsMissingName(t *testing.T) {
	withTempProject(t, "testmod")
	res, _ := emptyServer().handleSeedCreate(context.Background(), callToolReq("seed_create", nil))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError for missing name")
	}
}

func TestHandleSeedCreate_RejectsInvalidName(t *testing.T) {
	withTempProject(t, "testmod")
	res, _ := emptyServer().handleSeedCreate(context.Background(), callToolReq("seed_create",
		map[string]any{"name": "Bad-Name"}))
	if res == nil || !res.IsError {
		t.Fatal("expected IsError for invalid name")
	}
}

func TestHandleSeedCreate_SQLiteProjectGetsSQLiteTemplate(t *testing.T) {
	withTempProject(t, "example.com/app")
	if err := runInitTo(io.Discard, []string{"--dialect=sqlite"}); err != nil {
		t.Fatal(err)
	}
	// The trailing regenerate step may fail without sqlc on PATH; the
	// seed files are written before it, which is what this checks.
	_, _ = emptyServer().handleSeedCreate(context.Background(), callToolReq("seed_create",
		map[string]any{"name": "demo"}))
	matches, err := filepath.Glob(".peng/seeds/*_demo/seed.go")
	if err != nil || len(matches) != 1 {
		t.Fatalf("seed.go not created: %v %v", matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "db *sql.DB") || strings.Contains(string(body), "pgx") {
		t.Fatalf("expected the SQLite (database/sql) seed template, got:\n%s", body)
	}
}

// ── pure-function helpers ────────────────────────────────────────

func TestSeedResultsToOut(t *testing.T) {
	in := []peng.SeedRunResult{
		{Version: "v1", Name: "a", Applied: true, DurationMs: 42},
		{Version: "v2", Name: "b", Applied: false, DurationMs: 0},
	}
	out := seedResultsToOut(in)
	if len(out) != 2 {
		t.Fatalf("len=%d, want 2", len(out))
	}
	if out[0].Name != "a" || !out[0].Applied || out[0].DurationMs != 42 {
		t.Errorf("out[0] = %+v", out[0])
	}
	if out[1].Name != "b" || out[1].Applied {
		t.Errorf("out[1] = %+v", out[1])
	}
}
