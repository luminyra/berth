package berth_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/event"
	berth "github.com/luminyra/berth/sdk/go"
	"github.com/luminyra/hail"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type admin struct {
	pluginv1.UnimplementedAdminServiceServer
	auth  string
	event *pluginv1.PublishEventRequest
}

func (a *admin) PublishEvent(ctx context.Context, r *pluginv1.PublishEventRequest) (*pluginv1.PublishEventResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	a.auth = strings.Join(md.Get("authorization"), ",")
	a.event = r
	return &pluginv1.PublishEventResponse{Id: "e1", Queued: 2}, nil
}

func (a *admin) DecideAppApproval(_ context.Context, r *pluginv1.DecideAppApprovalRequest) (*pluginv1.Approval, error) {
	return &pluginv1.Approval{Id: r.ApprovalId, State: pluginv1.ApprovalState_APPROVAL_STATE_DONE, DecidedBy: r.DecidedBy}, nil
}

func start(t *testing.T) (*admin, string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	a := &admin{}
	pluginv1.RegisterAdminServiceServer(s, a)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return a, l.Addr().String()
}

func TestAdmin(t *testing.T) {
	a, addr := start(t)
	c, err := berth.Dial(berth.ClientConfig{Address: addr, AdminKey: "berth_key ", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// The admin key wins over a user's token.
	ctx := berth.AsUser(t.Context(), "user-token")
	id, n, err := c.Publish(ctx, berth.Event{Type: "message.created", UserIDs: []string{"u1"}, Data: map[string]string{"text": "hi"}})
	if err != nil || id != "e1" || n != 2 {
		t.Fatalf("Publish: %v %d %v", id, n, err)
	}
	if a.auth != "Bearer berth_key" || a.event.GetDataJson() != `{"text":"hi"}` || a.event.GetType() != "message.created" {
		t.Fatalf("server saw %q %+v", a.auth, a.event)
	}
	if _, _, err := c.Publish(ctx, berth.Event{Type: "x", Data: func() {}}); err == nil {
		t.Fatal("unencodable data published")
	}
	ap, err := c.Decide(t.Context(), "a1", true, "", "u1")
	if err != nil || ap.GetState() != pluginv1.ApprovalState_APPROVAL_STATE_DONE || ap.GetDecidedBy() != "u1" {
		t.Fatalf("Decide: %+v %v", ap, err)
	}

	none, err := berth.Dial(berth.ClientConfig{Address: addr, Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	defer none.Close()
	if _, _, err := none.Publish(t.Context(), berth.Event{Type: "x"}); !errors.Is(err, berth.ErrNoAdminKey) {
		t.Fatalf("without a key: %v", err)
	}
	if _, err := berth.Dial(berth.ClientConfig{}); err == nil {
		t.Fatal("dialed no address")
	}
	if tlsClient, err := berth.Dial(berth.ClientConfig{Address: addr}); err != nil {
		t.Fatal(err)
	} else {
		_ = tlsClient.Close()
	}
}

// A later AsUser takes the place of an earlier one.
func TestAsUser(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(berth.AsUser(berth.AsUser(t.Context(), "token"), "other"))
	if got := md.Get("authorization"); !slices.Equal(got, []string{"Bearer other"}) {
		t.Fatalf("authorization %q", got)
	}
}

func TestWebhooks(t *testing.T) {
	secret := hail.NewSecret()
	var got []string
	h, err := berth.Webhooks{
		Secrets: []string{secret.Encode()},
		Approval: func(_ context.Context, id string, typ event.Type, a event.Approval) error {
			got = append(got, id+" "+string(typ)+" "+a.ApprovalID())
			return nil
		},
		Install: func(_ context.Context, id string, typ event.Type, i event.Install) error {
			if i.PluginID == "broken" {
				return errors.New("down")
			}
			got = append(got, id+" "+string(typ)+" "+i.InstallID())
			return nil
		},
	}.Handler()
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, body string, sign bool) int {
		r := httptest.NewRequest(method, "/hooks/berth", strings.NewReader(body))
		if sign {
			r.Header.Set(hail.HeaderID, "w1")
			r.Header.Set(hail.HeaderTimestamp, strconv.FormatInt(time.Now().Unix(), 10))
			r.Header.Set(hail.HeaderSignature, hail.Sign("w1", time.Now(), []byte(body), secret))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := send("POST", `{"type":"approval.requested","data":{"aggregate":"a1"}}`, true); code != http.StatusNoContent {
		t.Fatalf("approval: %d", code)
	}
	if code := send("POST", `{"type":"install.created","data":{"aggregate":"i1"}}`, true); code != http.StatusNoContent {
		t.Fatalf("install: %d", code)
	}
	if code := send("POST", `{"type":"install.created","data":{"plugin_id":"broken"}}`, true); code != http.StatusInternalServerError {
		t.Fatalf("failing handler: %d", code)
	}
	if code := send("POST", `{"type":"other","data":{}}`, true); code != http.StatusNoContent {
		t.Fatalf("unknown type: %d", code)
	}
	// berth would send a body that does not decode again and again.
	for _, body := range []string{`{`, `{"type":"install.created","data":"i1"}`} {
		if code := send("POST", body, true); code != http.StatusNoContent {
			t.Fatalf("bad body %s: %d", body, code)
		}
	}
	if code := send("POST", strings.Repeat(" ", hail.DefaultMaxBody+1), true); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body over the limit: %d", code)
	}
	if code := send("POST", `{"type":"install.created","data":{}}`, false); code != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", code)
	}
	if code := send("GET", ``, false); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", code)
	}
	if strings.Join(got, ";") != "w1 approval.requested a1;w1 install.created i1" {
		t.Fatalf("got %q", got)
	}
	if _, err := (berth.Webhooks{}).Handler(); err == nil {
		t.Fatal("no secrets accepted")
	}
	if _, err := (berth.Webhooks{Secrets: []string{"whsec_x"}}).Handler(); err == nil {
		t.Fatal("a bad secret accepted")
	}
}
