package sqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/2kims/peng"
)

// ErrNotSupportedYet is returned by schema operations the SQLite
// dialect does not implement yet (scratch databases, schema
// preview/diff/apply, squash).
var ErrNotSupportedYet = errors.New("not supported yet on sqlite")

var _ peng.Scratcher = (*Provider)(nil)

// WithScratch implements peng.Scratcher. Not supported yet on SQLite:
// it returns ErrNotSupportedYet without calling fn.
func (p *Provider) WithScratch(_ context.Context, _ string, _ func(scratchDSN string) error) error {
	return fmt.Errorf("peng/sqlite: scratch databases: %w", ErrNotSupportedYet)
}
