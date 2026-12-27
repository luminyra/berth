//go:build integration

package hosted_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/seal/safe"
)

func TestSharedTickets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pools := replicaPools(t)
	key := safe.Key{Secret: make([]byte, safe.KeySize)}
	rand.Read(key.Secret)
	var replicas [2]*hosted.Tickets
	var handlers [2]http.Handler
	for i, db := range pools {
		keys, err := safe.NewKeyring(key)
		if err != nil {
			t.Fatal(err)
		}
		replicas[i] = hosted.NewSharedTickets(db, keys)
		handlers[i] = replicas[i].Handler("/cell")
	}
	secret := rand.Text()
	job := hosted.Job{Spec: hosted.Spec{Package: calcPackage(t), Env: map[string]string{"TEST_TOKEN": secret}}}
	issue := func() string {
		t.Helper()
		id, err := replicas[0].Issue(ctx, job)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	get := func(h http.Handler, id, part string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/cell/jobs/"+id+part, nil)
		r.Header.Set("Authorization", "Bearer "+id)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const archive = "/package"
	id := issue()
	var digest, header, tgz []byte
	if err := pools[1].QueryRowContext(ctx, "SELECT digest, header, archive FROM cell_tickets").Scan(&digest, &header, &tgz); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(id))
	if !bytes.Equal(digest, want[:]) || bytes.Contains(header, []byte(secret)) || bytes.Contains(header, []byte(id)) || bytes.Contains(tgz, job.Spec.Package.Tarball) {
		t.Fatal("ticket or payload was stored in plaintext")
	}
	if get(handlers[1], id, archive).Code != http.StatusNotFound {
		t.Fatal("archive available before job")
	}
	w := get(handlers[1], id, "")
	var payload struct {
		Env map[string]string
		URL string `json:"package_url"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &payload) != nil || payload.Env["TEST_TOKEN"] != secret || payload.URL != id+archive {
		t.Fatal("other replica did not return the original job")
	}
	w = get(handlers[0], id, archive)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), job.Spec.Package.Tarball) {
		t.Fatal("issuer did not return the original package")
	}

	// Two replicas contend for each part. Exactly one must win each time.
	id = issue()
	for _, part := range []string{"", archive} {
		start := make(chan struct{})
		codes := make(chan int, len(handlers))
		for _, h := range handlers {
			go func() {
				<-start
				codes <- get(h, id, part).Code
			}()
		}
		close(start)
		a, b := <-codes, <-codes
		if min(a, b) != http.StatusOK || max(a, b) != http.StatusNotFound {
			t.Fatalf("concurrent reads of %q: %d and %d", part, a, b)
		}
	}

	// Expire one unclaimed ticket and one already claimed header.
	unclaimed, claimed := issue(), issue()
	if get(handlers[1], claimed, "").Code != http.StatusOK {
		t.Fatal("could not claim header")
	}
	if _, err := pools[0].ExecContext(ctx, "UPDATE cell_tickets SET expires_at=clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
	if get(handlers[1], unclaimed, "").Code != http.StatusNotFound || get(handlers[0], claimed, archive).Code != http.StatusNotFound {
		t.Fatal("expired job or archive available")
	}
	if err := replicas[1].Prune(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := pools[0].QueryRowContext(ctx, "SELECT count(*) FROM cell_tickets").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining tickets: %d, %v", remaining, err)
	}
}
