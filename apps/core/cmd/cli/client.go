package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const socketPath = "/run/homelab-daemon/daemon.sock"

// daemonSocket is the unix socket the CLI talks to; tests point it at a
// temporary listener.
var daemonSocket = socketPath

// httpClient talks to the daemon over its unix socket. The "unix" host in
// request URLs is a placeholder: the transport always dials daemonSocket.
func httpClient() *http.Client {
	sock := daemonSocket
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 60 * time.Second,
	}
}

// call sends one request and decodes a 2xx JSON answer into O. The input and
// output types are the daemon's own handler types. Path segments taken from
// user input must be escaped with url.PathEscape by the caller; in, when not
// nil, is sent as the JSON body. Transport errors become "contacting daemon",
// non-2xx answers an *APIError.
func call[O any](ctx context.Context, method, path string, in any) (*O, error) {
	return callWithClient[O](ctx, httpClient(), method, path, in)
}

func callWithClient[O any](ctx context.Context, client *http.Client, method, path string, in any) (*O, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("encoding request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://unix/api"+path, body)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("contacting daemon: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading daemon answer: %w", err)
	}
	if err := check(resp.StatusCode, data); err != nil {
		return nil, err
	}
	out := new(O)
	if len(data) > 0 && resp.StatusCode != http.StatusNoContent {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, fmt.Errorf("decoding daemon answer: %w", err)
		}
	}
	return out, nil
}

// send is call for operations whose answer has no body the caller needs.
func send(ctx context.Context, method, path string, in any) error {
	_, err := call[json.RawMessage](ctx, method, path, in)
	return err
}

// APIError is a non-2xx daemon answer, decoded from application/problem+json
// when the body is one. Ext holds any non-standard RFC 9457 extension members
// (such as needed_by or service).
type APIError struct {
	Status int
	Code   string
	Title  string
	Detail string
	Ext    map[string]any
}

// String returns a string extension member from the problem body, or "".
func (e *APIError) String(key string) string {
	if e == nil || e.Ext == nil {
		return ""
	}
	s, _ := e.Ext[key].(string)
	return s
}

// StringSlice returns a string-slice extension member from the problem body.
func (e *APIError) StringSlice(key string) []string {
	if e == nil || e.Ext == nil {
		return nil
	}
	switch v := e.Ext[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func (e *APIError) Error() string {
	msg := e.Detail
	if msg == "" {
		msg = e.Title
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	out := fmt.Sprintf("daemon returned status %d: %s", e.Status, msg)
	if e.Code != "" {
		out += " [" + e.Code + "]"
	}
	return out
}

// check turns a non-2xx answer into an *APIError, keeping the daemon's
// problem detail and extension members instead of only the status number.
func check(status int, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	e := &APIError{Status: status}
	var raw map[string]any
	if json.Unmarshal(body, &raw) == nil {
		title, _ := raw["title"].(string)
		detail, _ := raw["detail"].(string)
		if title != "" || detail != "" {
			e.Code, _ = raw["code"].(string)
			e.Title, e.Detail = title, detail
			for k, v := range raw {
				switch k {
				case "type", "title", "status", "detail", "instance", "code":
					continue
				}
				if e.Ext == nil {
					e.Ext = make(map[string]any)
				}
				e.Ext[k] = v
			}
			return e
		}
	}
	e.Detail = strings.TrimSpace(string(body))
	if len(e.Detail) > 512 {
		e.Detail = e.Detail[:512] + "…"
	}
	return e
}

// isUnreachable reports whether err means the daemon socket could not be
// dialed (daemon down, socket missing or not permitted), as opposed to the
// daemon answering with an error.
func isUnreachable(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

func renderError(w io.Writer, asJSON bool, err error) {
	if asJSON {
		out := map[string]any{"success": false, "error": err.Error()}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			out["status"] = apiErr.Status
			if apiErr.Code != "" {
				out["code"] = apiErr.Code
			}
			if apiErr.Detail != "" {
				out["detail"] = apiErr.Detail
			}
			for k, v := range apiErr.Ext {
				if _, reserved := out[k]; !reserved {
					out[k] = v
				}
			}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	fmt.Fprintf(w, "Error: %v\n", err)
}
