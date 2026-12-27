package hosted

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/seal/safe"
)

// Tickets authorizes two one-use reads in order, even when different
// replicas handle the requests. The sandbox API must stay private.
type Tickets struct {
	db    *sql.DB
	keys  *safe.Keyring
	ttl   time.Duration
	mu    sync.Mutex
	local map[string]*ticket
}
type ticket struct {
	header, archive []byte
	expires         time.Time
}

// NewTickets is an in-memory store for a single launcher.
func NewTickets(ttl time.Duration) *Tickets {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	return &Tickets{ttl: ttl, local: make(map[string]*ticket)}
}

// NewSharedTickets uses the deployment's existing shared keyring.
func NewSharedTickets(db *sql.DB, keys *safe.Keyring) *Tickets {
	return &Tickets{db: db, keys: keys, ttl: 2 * time.Minute}
}

// Issue binds the job and its package to the same unpredictable ticket.
func (t *Tickets) Issue(ctx context.Context, j Job) (string, error) {
	id := rand.Text() + rand.Text()
	body := j.payload()
	body["package_url"] = id + "/package"
	header, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	archive := j.Spec.Package.Tarball
	if t.db != nil {
		digest := sha256.Sum256([]byte(id))
		_, err = t.db.ExecContext(ctx, `INSERT INTO cell_tickets(digest,header,archive,expires_at)
   VALUES($1,$2,$3,clock_timestamp()+$4 * interval '1 second')`, digest[:],
			t.keys.Seal(header, []byte("header:"+id)), t.keys.Seal(archive, []byte("archive:"+id)), t.ttl.Seconds())
		if err != nil {
			return "", err
		}
		return id, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.local {
		if !now.Before(v.expires) {
			delete(t.local, k)
		}
	}
	t.local[id] = &ticket{header: header, archive: archive, expires: now.Add(t.ttl)}
	return id, nil
}

func (t *Tickets) revoke(ctx context.Context, id string) error {
	if t.db != nil {
		digest := sha256.Sum256([]byte(id))
		_, err := t.db.ExecContext(ctx, "DELETE FROM cell_tickets WHERE digest=$1", digest[:])
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.local, id)
	return nil
}

// Prune removes unclaimed tickets of launchers that stopped mid-job.
func (t *Tickets) Prune(ctx context.Context) error {
	if t.db == nil {
		return nil
	}
	_, err := t.db.ExecContext(ctx, "DELETE FROM cell_tickets WHERE expires_at<=clock_timestamp()")
	return err
}

func (t *Tickets) take(ctx context.Context, id string, archive bool) ([]byte, error) {
	if t.db != nil {
		digest := sha256.Sum256([]byte(id))
		query := `UPDATE cell_tickets SET claimed=true WHERE digest=$1 AND NOT claimed AND expires_at>clock_timestamp() RETURNING header`
		part := "header:"
		if archive {
			query = `DELETE FROM cell_tickets WHERE digest=$1 AND claimed AND expires_at>clock_timestamp() RETURNING archive`
			part = "archive:"
		}
		var sealed []byte
		if err := t.db.QueryRowContext(ctx, query, digest[:]).Scan(&sealed); err != nil {
			return nil, err
		}
		return t.keys.Open(sealed, []byte(part+id))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	job, ok := t.local[id]
	if !ok || !time.Now().Before(job.expires) || archive != (job.header == nil) {
		return nil, sql.ErrNoRows
	}
	if archive {
		delete(t.local, id)
		return job.archive, nil
	}
	data := job.header
	job.header = nil
	return data, nil
}

// Handler serves one job description followed by its tarball.
func (t *Tickets) Handler(prefix string) http.Handler {
	mux := http.NewServeMux()
	route := "GET " + strings.TrimSuffix(prefix, "/") + "/jobs/{ticket}"
	serve := func(archive bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			data, err := t.take(r.Context(), r.PathValue("ticket"), archive)
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if archive {
				w.Header().Set("Content-Type", "application/gzip")
				w.Header().Set("Content-Disposition", "attachment")
				_, _ = w.Write(data) // #nosec G705 -- fixed gzip attachment with nosniff, never rendered as HTML.
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(json.RawMessage(data))
		}
	}
	mux.HandleFunc(route, serve(false))
	mux.HandleFunc(route+"/package", serve(true))
	return mux
}
