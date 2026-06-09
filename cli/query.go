package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	flag "github.com/spf13/pflag"

	"github.com/2kims/gindog"
)

func runQuery(ctx context.Context, args []string) error {
	return runQueryTo(ctx, os.Stdout, args)
}

func runQueryTo(ctx context.Context, w io.Writer, args []string) error {
	if len(args) == 0 {
		return runQueryList(ctx, w)
	}
	switch args[0] {
	case "list":
		return runQueryList(ctx, w)
	default:
		return runQueryRun(ctx, w, args)
	}
}

// ── query list ────────────────────────────────────────────────────

func runQueryList(ctx context.Context, w io.Writer) error {
	queriesDir := resolveQueriesDir()
	queries, err := gindog.DiscoverQueries(queriesDir)
	if err != nil {
		return err
	}
	if len(queries) == 0 {
		fmt.Fprintf(w, "No queries found in %s\n", queriesDir)
		fmt.Fprintln(w, "Create a .sql file there to get started.")
		return nil
	}

	fmt.Fprintf(w, "  %-24s  %-10s  %s\n", "name", "params", "description")
	fmt.Fprintf(w, "  %s  %s  %s\n",
		strings.Repeat("─", 24), strings.Repeat("─", 10), strings.Repeat("─", 36))
	for _, q := range queries {
		paramNames := make([]string, len(q.Params))
		for i, p := range q.Params {
			paramNames[i] = "@" + p.Name
		}
		params := strings.Join(paramNames, ", ")
		if params == "" {
			params = "—"
		}
		fmt.Fprintf(w, "  %-24s  %-10s  %s\n", q.Name, params, q.Description)
	}
	return nil
}

// ── query run ─────────────────────────────────────────────────────

func runQueryRun(ctx context.Context, w io.Writer, args []string) error {
	name := args[0]
	rest := args[1:]

	queriesDir := resolveQueriesDir()
	path := fmt.Sprintf("%s/%s.sql", queriesDir, name)
	qd, err := gindog.ParseQueryFile(path)
	if err != nil {
		return fmt.Errorf("query %q: %w", name, err)
	}

	// Build a dynamic FlagSet with one string flag per declared param.
	fs := flag.NewFlagSet("query "+name, flag.ContinueOnError)
	fs.SetOutput(w)
	paramFlags := make(map[string]*string, len(qd.Params))
	for _, p := range qd.Params {
		usage := p.Description
		if p.Type != "" {
			usage = fmt.Sprintf("(%s) %s", p.Type, p.Description)
		}
		paramFlags[p.Name] = fs.String(p.Name, "", usage)
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}

	values := make(map[string]string, len(qd.Params))
	for _, p := range qd.Params {
		v := *paramFlags[p.Name]
		if v == "" {
			return fmt.Errorf("query %s: --%-s is required", name, p.Name)
		}
		values[p.Name] = v
	}

	sql, sqlArgs, err := qd.BuildSQL(values)
	if err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		qp, ok := p.(queryRunProvider)
		if !ok {
			return fmt.Errorf("query: this dialect's Provider does not support RunQuery")
		}
		result, err := qp.RunQuery(ctx, sql, sqlArgs)
		if err != nil {
			return err
		}
		printQueryResult(w, result)
		return nil
	})
}

func printQueryResult(w io.Writer, r *gindog.QueryResult) {
	if len(r.Columns) == 0 {
		fmt.Fprintln(w, "(no columns returned)")
		return
	}

	// Compute column widths.
	widths := make([]int, len(r.Columns))
	for i, c := range r.Columns {
		widths[i] = len(c)
	}
	for _, row := range r.Rows {
		for i, v := range row {
			if len(v) > widths[i] {
				widths[i] = len(v)
			}
		}
	}

	// Header.
	printQueryRow(w, r.Columns, widths)
	sep := make([]string, len(widths))
	for i, w := range widths {
		sep[i] = strings.Repeat("─", w)
	}
	printQueryRow(w, sep, widths)

	// Rows.
	for _, row := range r.Rows {
		printQueryRow(w, row, widths)
	}

	fmt.Fprintf(w, "\n(%d row(s))\n", len(r.Rows))
}

func printQueryRow(w io.Writer, cols []string, widths []int) {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = fmt.Sprintf("%-*s", widths[i], c)
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(parts, "  "))
}

// ── helpers ───────────────────────────────────────────────────────

func resolveQueriesDir() string {
	if cfg, err := loadFileConfig(defaultConfigPath); err == nil && cfg.QueriesDir != "" {
		return cfg.QueriesDir
	}
	return gindog.DefaultQueriesDir
}
