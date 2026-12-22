package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Autopsy returns the daemon's session autopsy as raw JSON. The daemon reads
// whole day files, so only ctx bounds the request. A non-200 answer is an
// *HTTPError. Redirects are not followed, so the request stays on BaseURL.
func (c *Client) Autopsy(ctx context.Context, id, source string) ([]byte, error) {
	path := "/sessions/" + url.PathEscape(id) + "/autopsy"
	if source != "" {
		path += "?source=" + url.QueryEscape(source)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	direct := *c.stream
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, &HTTPError{Operation: "autopsy", Status: resp.Status, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	return io.ReadAll(resp.Body)
}
