package podcast

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"radio-desktop/internal/buildinfo"
)

var (
	ErrDirectoryRedirect = errors.New("podcast directory redirect rejected")
	ErrDirectoryRequest  = errors.New("podcast directory request failed")
	ErrDirectoryResponse = errors.New("invalid podcast directory response")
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
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := c.directoryHTTP.Do(req)
	if err != nil {
		return nil, directoryRequestError(err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return nil, ErrDirectoryRedirect
	}
	return resp, nil
}

// Never expose request URLs, malformed Location values or transport details.
func directoryRequestError(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return ErrDirectoryRequest
	}
}

func readDirectoryBody(resp *http.Response) ([]byte, error) {
	data, err := readBoundedBody(resp, maxFeedBytes)
	if errors.Is(err, ErrLimit) {
		return nil, ErrDirectoryResponse
	}
	if err != nil {
		return nil, directoryRequestError(err)
	}
	return data, nil
}
