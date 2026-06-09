// Command embed-server shows how to build a gindog-tui-style application
// from inside a Go binary, without shelling out to the gindog CLI.
//
// What it demonstrates:
//
//   - Constructing your own pgxpool + *pg.Provider.
//   - Building a server.Mux and registering gindog's handlers
//     (RegisterMeta/Migrations/Schema/Query) against it.
//   - Adding a custom application route alongside gindog's surface.
//   - Subscribing to the in-process event bus to observe migration
//     events without going through HTTP/IPC.
//   - Wiring two transports (IPC over stdio + HTTP) against the same
//     mux so the same handlers serve embedded clients (gindog-tui),
//     curl, and your own browser dashboard.
//
// Run with:
//
//	DATABASE_URL=postgres://user@localhost/your_db?sslmode=disable \
//	  MIGRATIONS_DIR=.gindog/migrations \
//	  go run . --http=127.0.0.1:8080
//
// Then poke it:
//
//	curl http://127.0.0.1:8080/healthz
//	curl http://127.0.0.1:8080/migrations
//	curl http://127.0.0.1:8080/my/about
//	curl -N http://127.0.0.1:8080/events     # SSE stream
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/eventbus"
	"github.com/2kims/gindog/pg"
	"github.com/2kims/gindog/server"
	"github.com/2kims/gindog/server/handlers"
	"github.com/2kims/gindog/transport/httpx"
	"github.com/2kims/gindog/transport/ipc"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	httpAddr := flag.String("http", "", "HTTP listen address, e.g. :8080 (omit to disable)")
	enableIPC := flag.Bool("ipc", false, "Serve IPC over stdin/stdout")
	flag.Parse()
	if *httpAddr == "" && !*enableIPC {
		return errors.New("pass at least one of --http=<addr> or --ipc")
	}

	// 1. Resolve config from your application's conventions. gindog
	// doesn't impose a specific source — you can read gindog.yaml,
	// pull from a secret manager, or hard-code for a dev tool.
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	migrationsDir := os.Getenv("MIGRATIONS_DIR")
	if migrationsDir == "" {
		migrationsDir = gindog.DefaultMigrationsDir
	}

	// Trap Ctrl-C so shutdowns are clean (HTTP server drains, the IPC
	// server unwinds via stdin EOF or ctx cancel).
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 2. Build the database connection + Provider. The pool is yours;
	// gindog doesn't own its lifetime.
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open pool: %w", err)
	}
	defer pool.Close()

	provider, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: migrationsDir,
	}, pool)
	if err != nil {
		return fmt.Errorf("build provider: %w", err)
	}
	defer provider.Close()

	// 3. The in-process event bus. Server handlers publish to it on
	// migration_added / schema_changed / etc. Subscribers can be other
	// goroutines in your binary — metrics emitters, audit loggers,
	// cache invalidators — or HTTP/IPC clients via the /events route.
	bus := eventbus.New()
	go logEventsToStderr(ctx, bus)

	// 4. Build the mux. Register gindog's handler families against it
	// — these are the same handlers `gindog serve` uses.
	mux := server.NewMux()
	deps := &handlers.Deps{
		Provider:      provider,
		MigrationsDir: migrationsDir,
		LiveDSN:       dsn,
		Version:       "embed-server-example/0.1",
		Bus:           bus,
	}
	handlers.RegisterMeta(mux, deps)
	handlers.RegisterMigrations(mux, deps)
	handlers.RegisterSchema(mux, deps)
	handlers.RegisterQuery(mux, deps)

	// 5. Mix in your own application routes. Same Handler signature,
	// same Mux — there's no distinction between "gindog routes" and
	// "your routes" at the dispatch layer.
	mux.Handle("GET", "/my/about", func(req *server.Request) server.Response {
		return server.JSON(200, map[string]any{
			"app":            "embed-server-example",
			"gindog_version": deps.Version,
			"dialect":        gindog.DialectPostgres,
		})
	},
		server.WithMCP("my_about", false),
		server.WithSummary("Application-defined about endpoint"),
		server.WithOpID("myAbout"))

	// 6. Pick transports. Both can run concurrently — useful for
	// letting gindog-tui attach via IPC while you simultaneously
	// poke the same handlers via curl/browser over HTTP.
	errCh := make(chan error, 2)
	transports := 0

	if *enableIPC {
		transports++
		srv := ipc.New(mux, bus, os.Stdin, os.Stdout)
		go func() { errCh <- srv.Serve(ctx) }()
	}

	var httpSrv *http.Server
	if *httpAddr != "" {
		transports++
		httpSrv = &http.Server{Addr: *httpAddr, Handler: httpx.Wrap(mux)}
		fmt.Fprintf(os.Stderr, "embed-server: HTTP listening on %s\n", *httpAddr)
		go func() {
			err := httpSrv.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			errCh <- err
		}()
	}

	// 7. Wait for either a signal or a transport error. On either,
	// gracefully tear down whatever's still running.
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
	for i := 0; i < transports; i++ {
		<-errCh
	}
	return nil
}

// logEventsToStderr is a tiny in-process subscriber — purely to show
// the pattern. A real application would route events to a metrics
// sink, an audit log, or a notification system.
func logEventsToStderr(ctx context.Context, bus *eventbus.Bus) {
	sub := bus.Subscribe(64)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.Ch:
			if !ok {
				return
			}
			fmt.Fprintf(os.Stderr, "[event] %s: %v\n", ev.Kind, ev.Payload)
		}
	}
}
