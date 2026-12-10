package books

import (
	"context"
	"database/sql"
	"fmt"
)

// shelf is the demo data: each author's slug (written by the authors
// SQL seed) and a few of their books.
var shelf = []struct {
	slug  string
	books []CreateBookParams
}{
	{"ursula-k-le-guin", []CreateBookParams{
		{Title: "A Wizard of Earthsea", Published: sql.NullInt64{Int64: 1968, Valid: true}},
		{Title: "The Left Hand of Darkness", Published: sql.NullInt64{Int64: 1969, Valid: true}},
		{Title: "The Dispossessed", Published: sql.NullInt64{Int64: 1974, Valid: true}},
	}},
	{"octavia-e-butler", []CreateBookParams{
		{Title: "Kindred", Published: sql.NullInt64{Int64: 1979, Valid: true}},
		{Title: "Parable of the Sower", Published: sql.NullInt64{Int64: 1993, Valid: true}},
	}},
	{"ted-chiang", []CreateBookParams{
		{Title: "Stories of Your Life and Others", Published: sql.NullInt64{Int64: 2002, Valid: true}},
		{Title: "Exhalation", Published: sql.NullInt64{Int64: 2019, Valid: true}},
	}},
}

// Run seeds the books table. peng's seed-runner opens db from
// PENG_DSN with foreign keys on and calls Run; peng records the seed
// in peng_seeds only if Run returns nil.
//
// Everything runs in one transaction so a failure part-way leaves no
// half-seeded shelf behind. sqlc's New accepts the *sql.Tx.
func Run(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	q := New(tx)
	for _, entry := range shelf {
		author, err := q.GetAuthorBySlug(ctx, entry.slug)
		if err != nil {
			return fmt.Errorf("look up author %q (did the authors seed run?): %w", entry.slug, err)
		}
		for _, b := range entry.books {
			b.AuthorID = author.ID
			if _, err := q.CreateBook(ctx, b); err != nil {
				return fmt.Errorf("create book %q: %w", b.Title, err)
			}
		}
	}
	return tx.Commit()
}
