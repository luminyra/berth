// Package migrations holds berth's PostgreSQL schema, which cask's
// DB.Migrate applies at startup.
package migrations

import (
	"context"
	"embed"
	"errors"
	"io/fs"

	"github.com/luminyra/cask"
)

// FS holds the migrations, applied in file name order.
//
//go:embed *.sql legacy/0007_sign_in_claims.sql
var FS embed.FS

const signInClaims = "0007_sign_in_claims.sql"

// Apply lets cask validate either published history without changing a row
// in cask_migrations. Only a completed early 0007 may select the archive.
// New and pre-0007 databases always run the non-destructive root script.
func Apply(ctx context.Context, db *cask.DB) error {
	err := db.Migrate(ctx, FS)
	if !errors.Is(err, cask.ErrChecksum) {
		return err
	}
	legacy, lookupErr := db.Get[bool](ctx, `SELECT EXISTS (
		SELECT FROM cask_migrations WHERE version=7 AND name=@name AND finished_at IS NOT NULL
		AND checksum='1033554a2116b03b02a4b427891d42db8ce75c43a87de94b4b3b98ad83aae23e'
	)`, cask.Args{"name": signInClaims})
	if lookupErr != nil || !legacy {
		return errors.Join(err, lookupErr)
	}
	return db.Migrate(ctx, legacyFS{FS})
}

type legacyFS struct{ fs.FS }

func (f legacyFS) Open(name string) (fs.File, error) {
	if name == signInClaims {
		name = "legacy/" + name
	}
	return f.FS.Open(name)
}
