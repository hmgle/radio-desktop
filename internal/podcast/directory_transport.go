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

func (c *Client) directoryGet(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.appleBase, "/")+"/"+path, nil)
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
