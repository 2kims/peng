package conformance

import "github.com/2kims/peng/pg"

// *pg.Provider must satisfy the frozen Provider interface.
var _ Provider = (*pg.Provider)(nil)
