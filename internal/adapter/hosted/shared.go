package hosted

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/luminyra/isle"
)

// SharedCells owns the OpenSandbox instances of all replicas. Local pools
// cache handles and tool descriptions only. No connection is held while
// creating a sandbox, uploading a job or running plugin code.
type SharedCells struct {
	db       *sql.DB
	maxCells int
	idle     time.Duration
}

// Status returns aggregate cache information without exposing cache keys or
// sandbox identifiers.
func (s *SharedCells) Status(ctx context.Context) (SharedStats, error) {
	var out SharedStats
	err := s.db.QueryRowContext(ctx, `SELECT count(*)::int,
		count(*) FILTER (WHERE instance_id <> '')::int,
		count(*) FILTER (WHERE EXISTS (SELECT FROM hosted_jobs j WHERE j.request_id=hosted_cells.request_id AND j.deadline>clock_timestamp()))::int,
		(SELECT count(*)::int FROM hosted_jobs WHERE deadline>clock_timestamp())
		FROM hosted_cells`).Scan(&out.Cells, &out.Instances, &out.BusyCells, &out.Jobs)
	if err != nil {
		return SharedStats{}, err
	}
	out.Healthy = true
	return out, nil
}

// NewSharedCells uses the same limits for the shared cache as for each
// replica's in-memory handles.
func NewSharedCells(db *sql.DB, cfg PoolConfig) *SharedCells {
	cfg.defaults()
	return &SharedCells{db: db, maxCells: cfg.MaxCells, idle: cfg.Idle}
}

// Jobs are bounded locally. The longer database lease protects a job
// through cleanup and expires on its own if the replica stops.
const jobLimit = 90 * time.Second
const jobLease = 2 * time.Minute

type reservation struct {
	request, instance, job string
	expires                time.Time
	evicted                string
}

var errStarting = errors.New("sandbox is starting on another replica")

// reserve pins an instance or elects one caller to create it. The row lock
// orders job registration against eviction. Only cache misses need to
// serialize capacity decisions.
func (s *SharedCells) reserve(ctx context.Context, key string, life time.Duration) (reservation, error) {
	var r reservation
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer func() { _ = tx.Rollback() }()
	var valid bool
	lookup := func() error {
		return tx.QueryRowContext(ctx, `SELECT request_id, instance_id, expires_at, expires_at > clock_timestamp() + $2 * interval '1 second'
			FROM hosted_cells WHERE cache_key=$1 FOR UPDATE`, key, jobLease.Seconds()).Scan(&r.request, &r.instance, &r.expires, &valid)
	}
	err = lookup()
	if errors.Is(err, sql.ErrNoRows) {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext(current_schema()),hashtext('berth.hosted_cells'))`); err != nil {
			return r, err
		}
		err = lookup()
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if err == nil && (r.instance == "" || !valid) {
		var busy bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM hosted_jobs WHERE request_id=$1 AND deadline>clock_timestamp())`, r.request).Scan(&busy); err != nil {
			return r, err
		}
		if busy {
			return r, errStarting
		}
		if !valid {
			r.evicted = r.instance
			if _, err = tx.ExecContext(ctx, "DELETE FROM hosted_cells WHERE request_id=$1", r.request); err != nil {
				return r, err
			}
			r.request, r.instance = "", ""
		}
	}
	if r.request == "" {
		var full bool
		if err = tx.QueryRowContext(ctx, `SELECT count(*) >= $1 FROM hosted_cells`, s.maxCells).Scan(&full); err != nil {
			return r, err
		}
		if full {
			r.evicted, err = evictOne(ctx, tx, 0)
			if errors.Is(err, sql.ErrNoRows) {
				return r, errors.New("all hosted cells are in use")
			}
			if err != nil {
				return r, err
			}
		}
		r.request = "berth-" + rand.Text()
		err = tx.QueryRowContext(ctx, `INSERT INTO hosted_cells(cache_key,request_id,expires_at)
			VALUES ($1,$2,clock_timestamp()+$3 * interval '1 second') RETURNING expires_at`, key, r.request, life.Seconds()).Scan(&r.expires)
		if err != nil {
			return r, err
		}
	}
	r.job = rand.Text()
	if _, err = tx.ExecContext(ctx, `INSERT INTO hosted_jobs(job_id,request_id,deadline) VALUES($1,$2,clock_timestamp()+$3 * interval '1 second')`, r.job, r.request, jobLease.Seconds()); err != nil {
		return r, err
	}
	return r, tx.Commit()
}

// evictOne locks a candidate, then checks its jobs again with a fresh
// snapshot in case another replica just registered one.
func evictOne(ctx context.Context, tx *sql.Tx, idle time.Duration) (string, error) {
	var req, id string
	err := tx.QueryRowContext(ctx, `SELECT request_id FROM hosted_cells c
		WHERE (used_at <= clock_timestamp()-$1 * interval '1 second' OR expires_at <= clock_timestamp())
		AND NOT EXISTS (SELECT FROM hosted_jobs j WHERE j.request_id=c.request_id AND j.deadline>clock_timestamp())
		ORDER BY used_at LIMIT 1 FOR UPDATE SKIP LOCKED`, idle.Seconds()).Scan(&req)
	if err != nil {
		return "", err
	}
	err = tx.QueryRowContext(ctx, `DELETE FROM hosted_cells WHERE request_id=$1
		AND NOT EXISTS (SELECT FROM hosted_jobs WHERE request_id=$1 AND deadline>clock_timestamp())
		RETURNING instance_id`, req).Scan(&id)
	return id, err
}

func (s *SharedCells) release(ctx context.Context, r reservation, discard bool) error {
	// Expire a broken instance without deleting anyone else's lease. Both
	// reserve and Reap wait for the last job before removing the instance.
	_, err := s.db.ExecContext(ctx, `WITH done AS (DELETE FROM hosted_jobs WHERE job_id=$1 RETURNING request_id)
		UPDATE hosted_cells SET used_at=clock_timestamp(),
			expires_at=CASE WHEN $2 THEN clock_timestamp() ELSE expires_at END
		WHERE request_id IN (SELECT request_id FROM done)`, r.job, discard)
	return err
}

func (l *Isle) remove(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	err := l.cfg.Provider.Delete(ctx, id)
	if errors.Is(err, isle.ErrMissing) {
		return nil
	}
	return err
}

// Reap removes idle entries in small transactions. The provider's hard
// expiry also bounds orphan lifetime if a replica dies after committing.
func (l *Isle) Reap(ctx context.Context) error {
	_, err := l.ReapCount(ctx)
	return err
}

// ReapCount is Reap with the number of shared entries retired. It only
// removes idle entries that have no active jobs.
func (l *Isle) ReapCount(ctx context.Context) (int, error) {
	s := l.cfg.Shared
	if s == nil {
		return 0, nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM hosted_jobs WHERE deadline<=clock_timestamp()`); err != nil {
		return 0, err
	}
	n := 0
	for range s.maxCells {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return n, err
		}
		id, err := evictOne(ctx, tx, s.idle)
		if err != nil {
			_ = tx.Rollback()
			if errors.Is(err, sql.ErrNoRows) {
				return n, nil
			}
			return n, err
		}
		if err = tx.Commit(); err != nil {
			return n, err
		}
		if err = l.remove(ctx, id); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (c *isleCell) sharedRun(ctx context.Context, j Job) ([]byte, error) {
	s := c.l.cfg.Shared
	ctx, cancel := context.WithTimeout(ctx, jobLimit)
	defer cancel()
	var r reservation
	for {
		var err error
		r, err = s.reserve(ctx, c.key, c.l.cfg.Lifetime)
		if !errors.Is(err, errStarting) {
			if err != nil {
				return nil, err
			}
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	worker := &isleCell{l: c.l, key: c.key, spec: c.spec, policy: c.policy, id: r.instance}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if err := s.release(cleanup, r, worker.closed.Load()); err != nil {
			c.l.cfg.Logger.Warn("release sandbox job", "error", err)
		}
	}()
	if err := c.l.remove(ctx, r.evicted); err != nil {
		return nil, fmt.Errorf("evict sandbox: %w", err)
	}
	if r.instance == "" {
		spec := c.l.sandbox(c.spec, r.request, r.expires)
		spec.Require.AutoDelete = true
		inst, err := c.l.start(ctx, spec)
		if err != nil {
			return nil, err
		}
		var id string
		err = s.db.QueryRowContext(ctx, `UPDATE hosted_cells SET instance_id=$1 WHERE request_id=$2 AND instance_id=''
			AND EXISTS (SELECT FROM hosted_jobs WHERE job_id=$3 AND deadline>clock_timestamp()) RETURNING instance_id`, inst.ID, r.request, r.job).Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("register sandbox: %w", err)
		}
		r.instance, worker.id = id, id
	}
	return worker.runBound(ctx, j)
}
