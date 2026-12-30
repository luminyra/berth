// Package console calls Berth's interactive HTTP API as a signed-in Ward
// user. It never exchanges a user's session for a backend key.
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Client can be shared across sessions. It retains no user credentials.
type Client struct {
	origin string
	http   *http.Client
}

// New accepts an HTTPS origin or loopback HTTP and sets a 30-second timeout.
func New(origin string) (*Client, error) {
	return NewWithClient(origin, &http.Client{Timeout: 30 * time.Second})
}

// NewWithClient copies h and disables redirects and cookies. Use a trusted
// transport without automatic retries for writes.
func NewWithClient(origin string, h *http.Client) (*Client, error) {
	u, err := url.Parse(origin)
	if h == nil || err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(origin, "?#") ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return nil, errors.New("berth console: invalid origin or HTTP client")
	}
	hc := *h
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	hc.Jar = nil
	return &Client{origin: u.Scheme + "://" + u.Host, http: &hc}, nil
}

// Error preserves the HTTP status and the gateway's public problem details.
type Error struct {
	Status    int               `json:"-"`
	RequestID string            `json:"-"`
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Code      string            `json:"code"`
	Detail    string            `json:"detail"`
	Details   []json.RawMessage `json:"details"`
}

func (e *Error) Error() string { return fmt.Sprintf("berth console: HTTP %d", e.Status) }

var (
	bearer     = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
	serviceKey = regexp.MustCompile(`(?i)^(berth_|(?:[a-z0-9]+_)?(?:sk|rk|mk|mo|enroll)_)`)
	segment    = regexp.MustCompile(`^[a-zA-Z0-9_+-][a-zA-Z0-9_.+-]*$`)
)

// route accepts only a single opaque path segment per placeholder. In
// particular an ID cannot add a gateway action such as :sync.
func route(pattern string, ids ...string) string {
	for _, id := range ids {
		if !segment.MatchString(id) {
			return ""
		}
		pattern = strings.Replace(pattern, "{}", id, 1)
	}
	return pattern
}

func encode(body any) ([]byte, error) {
	if msg, ok := body.(proto.Message); ok {
		if !msg.ProtoReflect().IsValid() {
			return nil, errors.New("berth console: missing request")
		}
		return protojson.Marshal(msg)
	}
	return json.Marshal(body)
}

func call[T any](ctx context.Context, c *Client, token, method, path string, q url.Values, body any) (*T, error) {
	if !bearer.MatchString(token) || serviceKey.MatchString(token) || path == "" {
		return nil, errors.New("berth console: invalid Ward token or path parameter")
	}
	var reader io.Reader
	if body != nil {
		data, err := encode(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	endpoint := c.origin + "/v1/console/" + path
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		problem := &Error{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id")}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(problem)
		return nil, problem
	}
	const limit = 16 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("berth console: response too large")
	}
	out := new(T)
	data = bytes.TrimSpace(data)
	if len(data) == 0 && method == http.MethodDelete {
		return out, nil
	}
	if len(data) == 0 || data[0] != '{' {
		return nil, errors.New("berth console: expected JSON object")
	}
	if msg, ok := any(out).(proto.Message); ok {
		err = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(data, msg)
	} else {
		err = json.Unmarshal(data, out)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
