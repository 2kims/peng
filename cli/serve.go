package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"

	"github.com/2kims/peng"
	"github.com/2kims/peng/eventbus"
	"github.com/2kims/peng/server"
	"github.com/2kims/peng/server/handlers"
	"github.com/2kims/peng/transport/httpx"
	"github.com/2kims/peng/transport/ipc"

	"gopkg.in/yaml.v3"
)

// serveOpenProvider builds the provider for `peng serve`. It is
// openProvider; tests swap it to observe the config it receives.
var serveOpenProvider = openProvider

// openServeProvider opens cfg's provider through openProvider and
// checks that it offers what the server handlers need.
func openServeProvider(ctx context.Context, cfg *fileConfig) (handlers.Provider, error) {
	p, err := serveOpenProvider(ctx, cfg)
	if err != nil {
		return nil, err
	}
	hp, ok := p.(handlers.Provider)
	if !ok {
		p.Close()
		return nil, fmt.Errorf("serve: the %s provider does not implement what the server needs", cfg.Dialect)
	}
	return hp, nil
}

// liveDSNDialect picks the dialect for `peng serve --live-dsn`: the
// --dialect flag when given, else the one inferred from the DSN. A
// DSN whose dialect can't be inferred falls back to Postgres, which
// is how every --live-dsn was treated before SQLite support.
func liveDSNDialect(dsn, override string) (string, error) {
	if override != "" {
		switch override {
		case peng.DialectPostgres, peng.DialectSQLite:
			return override, nil
		default:
			return "", fmt.Errorf("--dialect: unsupported dialect %q (expected %s or %s)", override, peng.DialectPostgres, peng.DialectSQLite)
		}
	}
	d, err := peng.DialectFromDSN(dsn)
	if err != nil {
		return peng.DialectPostgres, nil
	}
	return d, nil
}

// runServe spins up peng as a long-lived server.
//
// Flags:
//
//	--ipc           Serve IPC over stdin/stdout (default if stdout is a pipe).
//	--http <addr>   Serve HTTP on the given address (e.g. ":8080", "127.0.0.1:0").
//	--no-db         Skip provider construction (smoke handlers only).
//	--config <path> Override peng.yaml location.
//	--live-dsn <dsn> Start without peng.yaml against this database.
//	--dialect <d>   Dialect of --live-dsn (inferred from the DSN when omitted).
//
// At least one transport must be enabled. Both can run concurrently in
// one process — useful for letting peng-tui attach via IPC while a
// developer pokes the same server with curl.
func runServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var (
		enableIPC     bool
		httpAddr      string
		noDB          bool
		configPath    string
		liveDSNFlag   string
		migrationsDir string
	)
	fs.BoolVar(&enableIPC, "ipc", false, "serve IPC over stdin/stdout")
	fs.StringVar(&httpAddr, "http", "", "serve HTTP on `addr`")
	fs.BoolVar(&noDB, "no-db", false, "skip provider construction (smoke handlers only)")
	fs.StringVar(&configPath, "config", defaultConfigPath, "peng.yaml `path`")
	fs.StringVar(&liveDSNFlag, "live-dsn", "",
		"`dsn` overriding peng.yaml's database_url; lets the server start without a config file")
	fs.StringVar(&migrationsDir, "migrations-dir", "",
		"override the migrations directory path (used with --live-dsn for yaml-less startup)")
	var queriesDir string
	fs.StringVar(&queriesDir, "queries-dir", "",
		"override the queries directory path")
	var dialectFlag string
	fs.StringVar(&dialectFlag, "dialect", "",
		"database `dialect` for --live-dsn (postgres | sqlite); inferred from the DSN when omitted")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !enableIPC && httpAddr == "" {
		if stdoutIsPipe() {
			enableIPC = true
		} else {
			return errors.New("no transport selected: pass --ipc and/or --http=<addr>")
		}
	}

	// Build provider + resolve config. Three modes:
	//   --no-db                              → no provider; meta-only.
	//   --live-dsn provided (+ optional dir) → skip peng.yaml entirely;
	//                                          use flags. Lets viz spawn
	//                                          the server with an
	//                                          ephemeral config.
	//   default                              → read peng.yaml.
	var (
		provider handlers.Provider
		liveDSN  string
	)
	if migrationsDir == "" {
		migrationsDir = peng.DefaultMigrationsDir
	}
	if queriesDir == "" {
		queriesDir = peng.DefaultQueriesDir
	}
	switch {
	case noDB:
		// nothing further to wire
	case liveDSNFlag != "":
		dialect, err := liveDSNDialect(liveDSNFlag, dialectFlag)
		if err != nil {
			return err
		}
		dsn, err := normalizeDatabaseURL(dialect, liveDSNFlag, "")
		if err != nil {
			return fmt.Errorf("--live-dsn: %w", err)
		}
		liveDSN = dsn
		p, err := openServeProvider(ctx, &fileConfig{
			Dialect:       dialect,
			DatabaseURL:   dsn,
			MigrationsDir: migrationsDir,
			QueriesDir:    queriesDir,
			RequireOrder:  requireOrderFor(configPath, migrationsDir),
		})
		if err != nil {
			return err
		}
		defer p.Close()
		provider = p
	default:
		cfg, err := loadFileConfig(configPath)
		if err != nil {
			return err
		}
		if cfg.MigrationsDir != "" {
			migrationsDir = cfg.MigrationsDir
		}
		if cfg.QueriesDir != "" {
			queriesDir = cfg.QueriesDir
		}
		liveDSN = cfg.DatabaseURL
		p, err := openServeProvider(ctx, cfg)
		if err != nil {
			return err
		}
		defer p.Close()
		provider = p
	}

	bus := eventbus.New()
	deps := &handlers.Deps{
		Provider:      provider,
		MigrationsDir: migrationsDir,
		QueriesDir:    queriesDir,
		LiveDSN:       liveDSN,
		Version:       Version,
		Bus:           bus,
	}

	mux := server.NewMux()
	handlers.RegisterMeta(mux, deps)
	handlers.RegisterMigrations(mux, deps)
	handlers.RegisterSchema(mux, deps)
	handlers.RegisterQuery(mux, deps)
	handlers.RegisterQueries(mux, deps)

	// fsnotify watcher publishes migration_added / migration_modified
	// events when the migrations dir changes on disk (external edits,
	// `peng create` from another shell, etc.). IPC + HTTP clients see
	// these via /events; the handler-side publishes (e.g. POST /migrations)
	// are already covered by the handler code itself.
	if !noDB || migrationsDir != "" {
		stopWatcher, err := watchMigrationsDir(migrationsDir, bus)
		if err != nil {
			// Non-fatal: log and continue. External-edit detection just
			// won't fire; viz will need a manual refresh.
			fmt.Fprintf(os.Stderr, "peng serve: migration watcher disabled (%v)\n", err)
		} else {
			defer stopWatcher()
		}
	}

	// Each transport runs in its own goroutine. The first error from
	// either ends the server; we collect via a buffered channel rather
	// than errgroup to keep deps minimal.
	errCh := make(chan error, 2)
	transports := 0

	if enableIPC {
		transports++
		srv := ipc.New(mux, bus, os.Stdin, os.Stdout)
		go func() { errCh <- srv.Serve(ctx) }()
	}

	var httpSrv *http.Server
	if httpAddr != "" {
		transports++
		ln, err := net.Listen("tcp", httpAddr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", httpAddr, err)
		}
		httpSrv = &http.Server{Handler: httpx.Wrap(mux)}
		fmt.Fprintf(os.Stderr, "peng serve: HTTP listening on %s\n", ln.Addr())
		go func() {
			err := httpSrv.Serve(ln)
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			errCh <- err
		}()
	}

	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			if httpSrv != nil {
				_ = httpSrv.Close()
			}
			return err
		}
		transports--
	}
	if httpSrv != nil {
		shutCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}
	// Wait for the remaining transports to stop. Cancellation is the
	// expected way for them to end here (HTTP's ErrServerClosed is
	// already nil); anything else is a real failure worth reporting.
	var drainErrs []error
	for i := 0; i < transports; i++ {
		if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			drainErrs = append(drainErrs, err)
		}
	}
	return errors.Join(drainErrs...)
}

// watchMigrationsDir installs an fsnotify watcher on dir and publishes
// migration_added / migration_modified events. The returned stop func
// closes the watcher; the goroutine exits when the watcher closes.
//
// Filename filter: only events on files matching <version>_<name>.up.sql
// or <version>_<name>.down.sql produce bus events — editor swap files,
// .lock files, and other noise are silently dropped.
func watchMigrationsDir(dir string, bus *eventbus.Bus) (func(), error) {
	if dir == "" {
		return func() {}, nil
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		// Dir doesn't exist yet — that's fine, peng create will make
		// it. We don't watch a non-existent path because fsnotify on
		// macOS / linux errors rather than waiting for creation.
		return func() {}, nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("fsnotify: %w", err)
	}
	if err := w.Add(dir); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("watch %s: %w", dir, err)
	}
	go func() {
		for {
			ev, ok := <-w.Events
			if !ok {
				return
			}
			version, name := parseMigrationFilename(ev.Name)
			if version == "" {
				continue
			}
			kind := ""
			switch {
			case ev.Op&fsnotify.Create == fsnotify.Create:
				kind = "migration_added"
			case ev.Op&fsnotify.Write == fsnotify.Write:
				kind = "migration_modified"
			case ev.Op&fsnotify.Remove == fsnotify.Remove:
				kind = "migration_deleted"
			case ev.Op&fsnotify.Rename == fsnotify.Rename:
				kind = "migration_deleted"
			default:
				continue
			}
			bus.Publish(eventbus.Event{
				Kind: kind,
				Payload: map[string]string{
					"version": version,
					"name":    name,
					"source":  "fs",
				},
			})
		}
	}()
	return func() { _ = w.Close() }, nil
}

func parseMigrationFilename(p string) (version, name string) {
	base := filepath.Base(p)
	switch {
	case strings.HasSuffix(base, ".up.sql"):
		base = strings.TrimSuffix(base, ".up.sql")
	case strings.HasSuffix(base, ".down.sql"):
		base = strings.TrimSuffix(base, ".down.sql")
	default:
		return "", ""
	}
	parts := strings.SplitN(base, "_", 2)
	if len(parts) != 2 {
		return "", ""
	}
	v, n := parts[0], parts[1]
	for _, r := range v {
		if r < '0' || r > '9' {
			return "", ""
		}
	}
	return v, n
}

func stdoutIsPipe() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) == 0
}

// requireOrderFor returns require_order from the peng.yaml at configPath,
// for `serve --live-dsn`, which does not read the rest of it. It applies
// only if that config is about the same migrations directory.
func requireOrderFor(configPath, migrationsDir string) bool {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return false
	}
	var cfg fileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return false
	}
	cfg.applyDefaults()
	a, errA := filepath.Abs(cfg.MigrationsDir)
	b, errB := filepath.Abs(migrationsDir)
	return errA == nil && errB == nil && a == b && cfg.RequireOrder
}
