package sqlite

import (
	"context"
	"fmt"

	"github.com/2kims/peng"
)

// SchemaPreview would render the schema change pending migrations make.
// Not supported yet on SQLite: it returns ErrNotSupportedYet.
func (p *Provider) SchemaPreview(_ context.Context, _, _ string) (string, error) {
	return "", fmt.Errorf("peng/sqlite: schema preview: %w", ErrNotSupportedYet)
}

// SchemaPreviewModels is SchemaPreview with before/after schema
// models. Not supported yet on SQLite: it returns ErrNotSupportedYet.
func (p *Provider) SchemaPreviewModels(_ context.Context, _, _ string) (string, *peng.Schema, *peng.Schema, error) {
	return "", nil, nil, fmt.Errorf("peng/sqlite: schema preview: %w", ErrNotSupportedYet)
}
