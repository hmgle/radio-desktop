package podcast

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

var (
	ErrDirectoryRedirect = errors.New("podcast directory redirect rejected")
	ErrDirectoryRequest  = errors.New("podcast directory request failed")
)

// directoryGet accepts only paths built by the search, lookup and chart code.
// Keep the configured proxy and TLS verification, even when the system resolver
// returns synthetic addresses. URLs in directory results remain untrusted.
func (c *Client) directoryGet(ctx context.Context, path string) (*http.Response, error) {
	target := strings.TrimRight(c.appleBase, "/") + "/" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, ErrDirectoryRequest
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.directoryHTTP.Do(req)
	if err != nil {
		// net/http errors may contain search terms or a malformed Location.
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrDirectoryRequest
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, ErrDirectoryRedirect
	}
	return resp, nil
}
