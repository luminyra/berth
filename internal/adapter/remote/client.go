// Package remote calls remote plugins' MCP servers over Streamable HTTP,
// as the user whose install it is.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
)

// ProtocolVersion is the MCP revision berth speaks to servers.
const ProtocolVersion = "2025-06-18"

// maxResponse bounds a server's answer.
const maxResponse = 16 << 20

// Client calls remote MCP servers.
type Client struct {
	http    *http.Client
	name    string
	version string
	ids     atomic.Int64
}

// New returns a client that sends requests with h, which should be guarded
// against server-side request forgery, such as by trans.Guard.
func New(h *http.Client, version string) *Client {
	return &Client{http: h, name: "berth", version: version}
}

// session is one exchange with a server: initialize, then the request.
type session struct {
	c       *Client
	url     string
	header  http.Header
	id      string
	version string
}

func (c *Client) open(ctx context.Context, t plugins.Target) (*session, error) {
	srv := t.Manifest.Server
	if srv == nil {
		return nil, errs.Wrap(plugin.ErrUnsupported, "not a remote plugin")
	}
	h := http.Header{}
	switch srv.Auth.Type {
	case plugin.AuthBearer:
		h.Set("Authorization", "Bearer "+t.Credentials[srv.Auth.Credential])
	case plugin.AuthHeader:
		h.Set(srv.Auth.Header, t.Credentials[srv.Auth.Credential])
	case plugin.AuthOAuth:
		h.Set("Authorization", "Bearer "+t.Token)
	}
	s := &session{c: c, url: srv.URL, header: h}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	raw, err := s.rpc(ctx, "initialize", map[string]any{
		"protocolVersion": ProtocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": c.name, "version": c.version},
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(raw, &init)
	s.version = init.ProtocolVersion
	if err := s.notify(ctx, "notifications/initialized"); err != nil {
		return nil, err
	}
	return s, nil
}

// closeTimeout bounds ending a session, which the caller's result waits
// for.
const closeTimeout = 5 * time.Second

// close ends the session on the server, for a few seconds at most, even
// when ctx is done.
func (s *session) close(ctx context.Context) {
	if s.id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.url, nil)
	if err != nil {
		return
	}
	s.headers(req)
	if res, err := s.c.http.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

func (s *session) headers(req *http.Request) {
	maps.Copy(req.Header, s.header)
	req.Header.Set("Accept", "application/json, text/event-stream")
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	}
	if s.version != "" {
		req.Header.Set("Mcp-Protocol-Version", s.version)
	}
}

func (s *session) post(ctx context.Context, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	s.headers(req)
	res, err := s.c.http.Do(req)
	if err != nil {
		return nil, errs.Wrap(plugin.ErrUnavailable, "the plugin's server: "+err.Error())
	}
	if id := res.Header.Get("Mcp-Session-Id"); id != "" {
		s.id = id
	}
	switch {
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		_ = res.Body.Close()
		return nil, errs.Wrap(plugin.ErrCredentials, fmt.Sprintf("the plugin's server answered %d", res.StatusCode),
			errs.Public.Attr("The plugin's server refused its credentials. Set them again, or sign in again."))
	case res.StatusCode >= 300:
		_ = res.Body.Close()
		return nil, errs.Wrap(plugin.ErrUnavailable, fmt.Sprintf("the plugin's server answered %d", res.StatusCode))
	}
	return res, nil
}

func (s *session) notify(ctx context.Context, method string) error {
	res, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "method": method})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxResponse))
	return res.Body.Close()
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// rpc sends a request and reads its response, from JSON or an event
// stream.
func (s *session) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.c.ids.Add(1)
	res, err := s.post(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body := io.LimitReader(res.Body, maxResponse)
	want := fmt.Sprint(id)
	var msg *rpcMessage
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		msg, err = readStream(body, want)
	} else {
		msg = &rpcMessage{}
		err = json.NewDecoder(body).Decode(msg)
	}
	if err != nil {
		return nil, errs.Wrap(plugin.ErrUnavailable, "the plugin's server answered badly: "+err.Error())
	}
	if msg.Error != nil {
		return nil, errs.Wrap(plugin.ErrUnavailable, fmt.Sprintf("the plugin's server: %s (%d)", msg.Error.Message, msg.Error.Code))
	}
	return msg.Result, nil
}

func readStream(r io.Reader, id string) (*rpcMessage, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxResponse)
	var data strings.Builder
	flush := func() *rpcMessage {
		defer data.Reset()
		if data.Len() == 0 {
			return nil
		}
		var m rpcMessage
		if json.Unmarshal([]byte(data.String()), &m) != nil || string(m.ID) != id {
			return nil
		}
		return &m
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if m := flush(); m != nil {
				return m, nil
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(v, " "))
		}
	}
	if m := flush(); m != nil {
		return m, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("the stream ended without a response")
}

// Tools lists the server's tools.
func (c *Client) Tools(ctx context.Context, t plugins.Target) ([]plugin.Tool, error) {
	s, err := c.open(ctx, t)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	var out []plugin.Tool
	cursor := ""
	for range 20 {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := s.rpc(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Tools []struct {
				Name        string          `json:"name"`
				Description string          `json:"description"`
				InputSchema json.RawMessage `json:"inputSchema"`
				Annotations struct {
					ReadOnly *bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, errs.Wrap(plugin.ErrUnavailable, "tools/list: "+err.Error())
		}
		for _, tl := range page.Tools {
			if !plugin.ValidTool(tl.Name) {
				continue
			}
			out = append(out, plugin.Tool{Name: tl.Name, Description: tl.Description, Input: tl.InputSchema,
				ReadOnly: tl.Annotations.ReadOnly != nil && *tl.Annotations.ReadOnly})
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return out, nil
}

// Call calls a tool of the server.
func (c *Client) Call(ctx context.Context, t plugins.Target, tool string, args json.RawMessage) (*dock.Result, error) {
	s, err := c.open(ctx, t)
	if err != nil {
		return nil, err
	}
	defer s.close(ctx)
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	raw, err := s.rpc(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	var r struct {
		Content    []json.RawMessage `json:"content"`
		Structured json.RawMessage   `json:"structuredContent"`
		IsError    bool              `json:"isError"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, errs.Wrap(plugin.ErrUnavailable, "tools/call: "+err.Error())
	}
	res := &dock.Result{IsError: r.IsError}
	for _, block := range r.Content {
		var b struct {
			Type     string
			Text     string
			Data     json.RawMessage
			MIMEType string
		}
		if err := json.Unmarshal(block, &b); err != nil {
			return nil, errs.Wrap(plugin.ErrUnavailable, "tools/call: "+err.Error())
		}
		switch b.Type {
		case "text":
			res.Content = append(res.Content, dock.Text(b.Text))
		case "image", "audio":
			var data []byte
			if err := json.Unmarshal(b.Data, &data); err != nil {
				return nil, errs.Wrap(plugin.ErrUnavailable, "tools/call: "+err.Error())
			}
			if b.Type == "image" {
				res.Content = append(res.Content, dock.Image(data, b.MIMEType))
			} else {
				res.Content = append(res.Content, dock.Audio(data, b.MIMEType))
			}
		default:
			// Preserve links, embedded resources and extension fields as JSON text.
			res.Content = append(res.Content, dock.Text(string(block)))
		}
	}
	if len(r.Structured) > 0 && r.Structured[0] == '{' {
		res.Structured = []byte(r.Structured)
	}
	return res, nil
}
