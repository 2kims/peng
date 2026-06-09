package demo_org

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// Run seeds a demo organization with an admin user. The password is
// bcrypt-hashed so the seeded user can actually authenticate in dev.
//
// gindog's seed-runner subprocess opens conn from GINDOG_DSN and calls
// Run with it. We open our own transaction here so the multi-INSERT
// work either lands atomically or rolls back cleanly on a mid-run
// error.
func Run(ctx context.Context, conn *pgx.Conn) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	q := New(tx)

	org, err := q.CreateDemoOrg(ctx, CreateDemoOrgParams{
		Slug: "acme",
		Name: "Acme, Inc.",
	})
	if err != nil {
		return fmt.Errorf("create demo org: %w", err)
	}

	pw, err := bcrypt.GenerateFromPassword([]byte("demo-password"), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash demo password: %w", err)
	}

	if _, err := q.CreateDemoUser(ctx, CreateDemoUserParams{
		OrgID:        org.ID,
		Email:        "admin@acme.test",
		Name:         "Demo Admin",
		PasswordHash: string(pw),
		Role:         "owner",
	}); err != nil {
		return fmt.Errorf("create demo admin: %w", err)
	}

	return tx.Commit(ctx)
}
