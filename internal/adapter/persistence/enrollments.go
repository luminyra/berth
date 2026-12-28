package persistence

import (
	"context"

	"github.com/luminyra/cask"
)

func (s *Store) Enrolled(ctx context.Context, issuer, app string) (bool, error) {
	return s.db.Get[bool](ctx, "SELECT EXISTS (SELECT FROM berth_app_enrollments WHERE issuer=@issuer AND app_id=@app)", cask.Args{"issuer": issuer, "app": app})
}

// Enroll records the first activation and its actor atomically. Replays never
// replace the original actor or reapply/change a tenant's configuration.
func (s *Store) Enroll(ctx context.Context, issuer, app, controller, user string) (bool, error) {
	res, err := s.db.Exec(ctx, "INSERT INTO berth_app_enrollments (issuer, app_id, controller_app_id, enrolled_by) VALUES (@issuer,@app,@controller,@user) ON CONFLICT (issuer,app_id) DO NOTHING", cask.Args{"issuer": issuer, "app": app, "controller": controller, "user": user})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
