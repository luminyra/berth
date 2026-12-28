//go:build integration

package persistence_test

import (
	"testing"

	"github.com/luminyra/berth/internal/adapter/persistence"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
)

func TestActivationStoresTheFirstActorAndIssuer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := casktest.Open(t, "BERTH_TEST_DATABASE_URL", migrations.FS)
	s := persistence.New(db)
	for _, tc := range []struct {
		actor string
		want  bool
	}{{"first", true}, {"later", false}} {
		ok, err := s.Enroll(ctx, "one", "app", "source", tc.actor)
		if ok != tc.want || err != nil {
			t.Fatalf("insert %q: %v %v", tc.actor, ok, err)
		}
	}
	original, err := db.Get[bool](ctx, "SELECT controller_app_id='source' AND enrolled_by='first' AND enrolled_at IS NOT NULL FROM berth_app_enrollments WHERE issuer=@issuer AND app_id=@app", cask.Args{"issuer": "one", "app": "app"})
	if err != nil || !original {
		t.Fatal(original, err)
	}
	ok, err := s.Enrolled(ctx, "two", "app")
	if err != nil || ok {
		t.Fatal("activation crossed issuers", ok, err)
	}
}
