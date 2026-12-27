//go:build integration

package migrations_test

import (
	"errors"
	"testing"
	"testing/fstest"

	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
)

// v0.2.0 applied only the original baseline. Replicas migrating the same
// schema on successive starts must preserve the market and existing quotas.
func TestUpgradeSharedState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const name = "0001_init.sql"
	initSQL, err := migrations.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	db := casktest.Open(t, "BERTH_TEST_DATABASE_URL", fstest.MapFS{name: {Data: initSQL}})
	seedInstall(t, db)
	for _, state := range []string{"old1", "old2"} {
		if _, err := db.Exec(ctx, `INSERT INTO oauth_states(state,install_id,app_id,user_id,flow,expires_at)
 VALUES (@state,'i','app','user','sealed',now()+interval '5 minutes')`, cask.Args{"state": state}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		if err := migrations.Apply(ctx, db); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := db.Exec(ctx, "INSERT INTO call_limits(app_id,caller_id,full_at_ns) VALUES('app','user',42)"); err != nil {
				t.Fatal(err)
			}
		}
		ok, err := db.Get[bool](ctx, `SELECT EXISTS (SELECT FROM plugins WHERE id='mail' AND name='Mail')
			AND EXISTS (SELECT FROM approvals WHERE id='old' AND install_revision=0)
			AND EXISTS (SELECT FROM call_limits WHERE app_id='app' AND caller_id='user' AND full_at_ns=42)
			AND (SELECT count(*) FROM oauth_states WHERE install_id='i' AND claimed IS NULL)=2
   AND EXISTS (SELECT FROM credentials WHERE install_id='i' AND name='oauth' AND sealed='sealed')
   AND NOT EXISTS (SELECT FROM hosted_cells) AND NOT EXISTS (SELECT FROM hosted_jobs)`)
		if err != nil || !ok {
			t.Fatalf("start %d: preserved data and clean sandbox cache = %v, %v", i+1, ok, err)
		}
	}
}

func seedInstall(t *testing.T, db *cask.DB) {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Exec(ctx, "INSERT INTO plugins(id,name,runtime) VALUES('mail','Mail','remote')"); err != nil {
		t.Fatal(err)
	}
	// An old approval did not record the install revision. Do not grant
	// it permission to run against revision 7 merely because it is current.
	if _, err := db.Exec(ctx, `INSERT INTO installs
		(id, app_id, scope, owner_id, plugin_id, version, enabled, revision, created_at, updated_at)
		VALUES ('i', 'app', 'user', 'user', 'mail', '1.0.0', true, 7, now(), now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO approvals
		(id, app_id, install_id, plugin_id, tool, endpoint, call, digest, caller_id, owner_id, state, revision, created_at, expires_at)
		VALUES ('old', 'app', 'i', 'mail', 'send', '', '{}', 'digest', 'user', 'user', 'pending', 1, now(), now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO credentials(install_id,name,sealed) VALUES ('i','oauth','sealed')`); err != nil {
		t.Fatal(err)
	}
}

func throughSeven(t *testing.T, prefix string) fstest.MapFS {
	t.Helper()
	history := fstest.MapFS{}
	files, err := cask.Migrations(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Version > 7 {
			break
		}
		path := file.Name
		if file.Version == 7 {
			path = prefix + file.Name
		}
		data, err := migrations.FS.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		history[file.Name] = &fstest.MapFile{Data: data}
	}
	return history
}

func TestSignInHistories(t *testing.T) {
	const current = "a403fe76b9e58b0ef360d7f8353b280d6b8a146d1949ce984f90521271c5177f"
	for _, tc := range []struct{ name, prefix, checksum string }{
		{"fresh", "", current},
		{"current", "", current},
		{"early", "legacy/", "1033554a2116b03b02a4b427891d42db8ce75c43a87de94b4b3b98ad83aae23e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := casktest.Open(t, "BERTH_TEST_DATABASE_URL", nil)
			if tc.name == "fresh" {
				if err := migrations.Apply(ctx, db); err != nil {
					t.Fatal(err)
				}
			} else if err := db.Migrate(ctx, throughSeven(t, tc.prefix)); err != nil {
				t.Fatal(err)
			}
			seedInstall(t, db)
			if _, err := db.Exec(ctx, `INSERT INTO oauth_states(state,install_id,app_id,user_id,flow,expires_at)
				VALUES ('active','i','app','user','flow',now()+interval '5 minutes')`); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrations.Apply(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			ok, err := db.Get[bool](ctx, `SELECT
				EXISTS (SELECT FROM cask_migrations WHERE version=7 AND checksum=@checksum)
				AND EXISTS (SELECT FROM cask_migrations WHERE version=8 AND finished_at IS NOT NULL)
				AND EXISTS (SELECT FROM credentials WHERE install_id='i' AND sealed='sealed')
				AND EXISTS (SELECT FROM approvals WHERE id='old' AND state='pending')
				AND EXISTS (SELECT FROM oauth_states WHERE state='active' AND claimed=false)`,
				cask.Args{"checksum": tc.checksum})
			if err != nil || !ok {
				t.Fatalf("preserving history and live data: %v, %v", ok, err)
			}
			if _, err := db.Exec(ctx, `INSERT INTO oauth_states(state,install_id,app_id,user_id,flow,expires_at,claimed)
				VALUES ('old','i','app','user','old',now(),NULL)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, "UPDATE oauth_states SET claimed=true WHERE state='old'"); !errors.Is(err, cask.ErrConflict) {
				t.Fatalf("second active flow: %v", err)
			}
			// Even when the archive is selected, cask must check every other migration.
			version := 7
			if tc.name == "early" {
				version = 8
			}
			if _, err := db.Exec(ctx, "UPDATE cask_migrations SET checksum=repeat('0',64) WHERE version=@v", cask.Args{"v": version}); err != nil {
				t.Fatal(err)
			}
			if err := migrations.Apply(ctx, db); !errors.Is(err, cask.ErrChecksum) {
				t.Fatalf("modified history: %v", err)
			}
		})
	}
}
