package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	flag "github.com/spf13/pflag"

	"github.com/2kims/gindog"
)

func runDrift(ctx context.Context, args []string) error {
	return runDriftTo(ctx, os.Stdout, args)
}

// driftProvider is the Provider subset that drift uses. Defined
// separately because cli.Provider doesn't include Drift (it would
// force every dialect to implement it before that dialect ships).
type driftProvider interface {
	Provider
	Drift(ctx context.Context) (gindog.DriftReport, error)
}

func runDriftTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("drift", flag.ContinueOnError)
	fs.SetOutput(w)
	asJSON := fs.Bool("json", false, "emit results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		dp, ok := p.(driftProvider)
		if !ok {
			return fmt.Errorf("drift: this dialect's Provider does not implement Drift")
		}
		report, err := dp.Drift(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(w, driftReportToOut(report))
		}
		return printDriftText(w, report)
	})
}

func printDriftText(w io.Writer, report gindog.DriftReport) error {
	if len(report.Issues) == 0 {
		fmt.Fprintln(w, "✓  No drift detected.")
		return nil
	}
	fmt.Fprintf(w, "%d drift issue(s):\n", len(report.Issues))
	for _, i := range report.Issues {
		marker := driftMarker(i.Kind)
		fmt.Fprintf(w, "  %s  %-18s %s_%-30s %s\n", marker, i.Kind, i.Version, i.Name, i.Detail)
	}
	// Non-zero exit so CI can gate on drift.
	return fmt.Errorf("drift detected — %d issue(s)", len(report.Issues))
}

func driftMarker(k gindog.DriftKind) string {
	switch k {
	case gindog.DriftChecksumChanged:
		return "⚠"
	case gindog.DriftOrphaned:
		return "✗"
	case gindog.DriftOutOfOrder:
		return "⊘"
	default:
		return "•"
	}
}

type driftIssueOut struct {
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Name    string `json:"name"`
	Detail  string `json:"detail"`
}

func driftReportToOut(r gindog.DriftReport) struct {
	Issues []driftIssueOut `json:"issues"`
	Count  int             `json:"count"`
} {
	out := make([]driftIssueOut, len(r.Issues))
	for i, x := range r.Issues {
		out[i] = driftIssueOut{
			Kind:    x.Kind.String(),
			Version: x.Version,
			Name:    x.Name,
			Detail:  x.Detail,
		}
	}
	return struct {
		Issues []driftIssueOut `json:"issues"`
		Count  int             `json:"count"`
	}{Issues: out, Count: len(out)}
}
