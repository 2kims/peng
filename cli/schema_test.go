package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/2kims/peng"
)

// fakePreviewProvider implements Provider and SchemaPreview, records
// what it's called with, and (via scratchingPreviewProvider) offers a
// peng.Scratcher.
type fakePreviewProvider struct {
	diff         string
	previewCalls [][2]string // {liveDSN, scratchDSN}
	closed       bool
}

func (f *fakePreviewProvider) Up(context.Context) ([]peng.Migration, error)  { return nil, nil }
func (f *fakePreviewProvider) Down(context.Context) (*peng.Migration, error) { return nil, nil }
func (f *fakePreviewProvider) Status(context.Context) ([]peng.MigrationStatus, error) {
	return nil, nil
}
func (f *fakePreviewProvider) ApplySeed(context.Context, string, ...peng.ApplySeedOption) (*peng.SeedRunResult, error) {
	return nil, nil
}
func (f *fakePreviewProvider) ApplyAllSeeds(context.Context, ...peng.ApplySeedOption) ([]peng.SeedRunResult, error) {
	return nil, nil
}
func (f *fakePreviewProvider) SeedStatus(context.Context) ([]peng.SeedStatus, error) {
	return nil, nil
}
func (f *fakePreviewProvider) Close() { f.closed = true }
func (f *fakePreviewProvider) SchemaPreview(_ context.Context, liveDSN, scratchDSN string) (string, error) {
	f.previewCalls = append(f.previewCalls, [2]string{liveDSN, scratchDSN})
	return f.diff, nil
}

type scratchingPreviewProvider struct {
	*fakePreviewProvider
	scratchLive []string
	inScratch   bool
	dropped     bool
}

func (s *scratchingPreviewProvider) WithScratch(_ context.Context, liveDSN string, fn func(string) error) error {
	s.scratchLive = append(s.scratchLive, liveDSN)
	s.inScratch = true
	defer func() { s.inScratch = false; s.dropped = true }()
	return fn("fake://scratch-from-provider")
}

// SchemaPreview checks it runs inside WithScratch.
func (s *scratchingPreviewProvider) SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error) {
	if !s.inScratch {
		return "", errSchemaPreviewOutsideScratch
	}
	return s.fakePreviewProvider.SchemaPreview(ctx, liveDSN, scratchDSN)
}

var errSchemaPreviewOutsideScratch = errors.New("SchemaPreview called outside WithScratch")

func withSchemaTestSeams(t *testing.T, cfg *fileConfig, p Provider) {
	t.Helper()
	oldLoad, oldOpen := schemaLoadConfig, schemaOpen
	t.Cleanup(func() { schemaLoadConfig, schemaOpen = oldLoad, oldOpen })
	schemaLoadConfig = func(string) (*fileConfig, error) {
		c := *cfg
		return &c, nil
	}
	schemaOpen = func(context.Context, *fileConfig) (Provider, error) { return p, nil }
}

func TestSchemaPreview_UsesProviderScratcher(t *testing.T) {
	cfg := &fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "fake://live-from-config"}

	t.Run("auto scratch comes from the provider", func(t *testing.T) {
		p := &scratchingPreviewProvider{fakePreviewProvider: &fakePreviewProvider{diff: "+ CREATE TABLE widgets\n"}}
		withSchemaTestSeams(t, cfg, p)

		var out bytes.Buffer
		if err := runSchemaPreviewTo(context.Background(), &out, nil); err != nil {
			t.Fatal(err)
		}
		if len(p.scratchLive) != 1 || p.scratchLive[0] != "fake://live-from-config" {
			t.Fatalf("WithScratch live DSNs = %q, want [fake://live-from-config]", p.scratchLive)
		}
		if !p.dropped {
			t.Fatal("scratch was not released")
		}
		want := [][2]string{{"fake://live-from-config", "fake://scratch-from-provider"}}
		if len(p.previewCalls) != 1 || p.previewCalls[0] != want[0] {
			t.Fatalf("SchemaPreview calls = %q, want %q", p.previewCalls, want)
		}
		if !strings.Contains(out.String(), "+ CREATE TABLE widgets") {
			t.Fatalf("output missing diff:\n%s", out.String())
		}
		if !p.closed {
			t.Fatal("provider was not closed")
		}
	})

	t.Run("explicit scratch DSN bypasses the scratcher", func(t *testing.T) {
		p := &scratchingPreviewProvider{fakePreviewProvider: &fakePreviewProvider{}}
		p.inScratch = true // allow SchemaPreview without WithScratch
		withSchemaTestSeams(t, cfg, p)

		var out bytes.Buffer
		if err := runSchemaPreviewTo(context.Background(), &out, []string{"--scratch-dsn", "fake://explicit"}); err != nil {
			t.Fatal(err)
		}
		if len(p.scratchLive) != 0 {
			t.Fatalf("WithScratch should not run with --scratch-dsn, got %q", p.scratchLive)
		}
		if len(p.previewCalls) != 1 || p.previewCalls[0][1] != "fake://explicit" {
			t.Fatalf("SchemaPreview calls = %q", p.previewCalls)
		}
		if !strings.Contains(out.String(), "No pending migrations") {
			t.Fatalf("unexpected output:\n%s", out.String())
		}
	})

	t.Run("provider without a scratcher gets a clear error", func(t *testing.T) {
		p := &fakePreviewProvider{diff: "x"}
		withSchemaTestSeams(t, cfg, p)

		err := runSchemaPreviewTo(context.Background(), &bytes.Buffer{}, nil)
		if err == nil || !strings.Contains(err.Error(), "scratch") || !strings.Contains(err.Error(), "--scratch-dsn") {
			t.Fatalf("expected a no-scratcher error mentioning --scratch-dsn, got %v", err)
		}
		if len(p.previewCalls) != 0 {
			t.Fatalf("SchemaPreview should not run without a scratch DB, got %q", p.previewCalls)
		}
	})
}

func TestSchemaPreview_ScratchUsesEffectiveLiveDSN(t *testing.T) {
	cfg := &fileConfig{Dialect: peng.DialectPostgres, DatabaseURL: "postgres://u@configured/app"}
	for _, tc := range []struct {
		name, flag, want string
	}{
		{"configured DSN", "", "postgres://u@configured/app"},
		{"--live-dsn override", "postgres://u@other-server/app", "postgres://u@other-server/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &scratchingPreviewProvider{fakePreviewProvider: &fakePreviewProvider{}}
			withSchemaTestSeams(t, cfg, p)
			var args []string
			if tc.flag != "" {
				args = []string{"--live-dsn", tc.flag}
			}
			if err := runSchemaPreviewTo(context.Background(), &bytes.Buffer{}, args); err != nil {
				t.Fatal(err)
			}
			if len(p.scratchLive) != 1 || len(p.previewCalls) != 1 {
				t.Fatalf("WithScratch=%q SchemaPreview=%q", p.scratchLive, p.previewCalls)
			}
			if p.scratchLive[0] != tc.want || p.previewCalls[0][0] != tc.want {
				t.Fatalf("WithScratch live = %q, SchemaPreview live = %q; both want %q", p.scratchLive[0], p.previewCalls[0][0], tc.want)
			}
		})
	}
}
