package directory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

const (
	defaultServersURL = "https://all.api.radio-browser.info/json/servers"
	MaxRows           = 200_000
	PageSize          = 1000
	maxBodyBytes      = 16 << 20
	requestTimeout    = 20 * time.Second
	maxServerTries    = 3
)

var ErrNoServers = errors.New("directory: no usable radio-browser server")

type Options struct {
	ServersURL, APIURL, UserAgent string
	Transport                     http.RoundTripper
}

type Client struct {
	opts        Options
	httpClient  *http.Client
	mu          sync.Mutex
	servers     []string
	current     int
	serverKnown bool
}

type Progress struct {
	Pages    int `json:"pages"`
	Fetched  int `json:"fetched"`
	Accepted int `json:"accepted"`
}

func New(opts Options) *Client {
	if opts.ServersURL == "" {
		opts.ServersURL = defaultServersURL
	}
	if opts.UserAgent == "" {
		opts.UserAgent = buildinfo.UserAgent()
	}
	if opts.Transport == nil {
		opts.Transport = netproxy.Transport()
	}
	return &Client{opts: opts, httpClient: &http.Client{Transport: opts.Transport, Timeout: requestTimeout}}
}

func (c *Client) doRequest(ctx context.Context, method, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	return c.httpClient.Do(req)
}

func (c *Client) serverList(ctx context.Context) ([]string, error) {
	if c.opts.APIURL != "" {
		return []string{strings.TrimRight(c.opts.APIURL, "/")}, nil
	}
	c.mu.Lock()
	if c.serverKnown {
		servers := c.servers
		c.mu.Unlock()
		return servers, nil
	}
	c.mu.Unlock()

	resp, err := c.doRequest(ctx, http.MethodGet, c.opts.ServersURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("directory: servers endpoint: %s", resp.Status)
	}
	var entries []struct{ Name string }
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&entries); err != nil {
		return nil, err
	}
	servers := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Name == "" {
			continue
		}
		if !strings.HasPrefix(e.Name, "http://") && !strings.HasPrefix(e.Name, "https://") {
			e.Name = "https://" + e.Name
		}
		servers = append(servers, strings.TrimRight(e.Name, "/"))
	}
	if len(servers) == 0 {
		return nil, ErrNoServers
	}
	rand.Shuffle(len(servers), func(i, j int) { servers[i], servers[j] = servers[j], servers[i] })
	c.mu.Lock()
	c.servers, c.current, c.serverKnown = servers, 0, true
	c.mu.Unlock()
	return servers, nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	servers, err := c.serverList(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	start := c.current
	c.mu.Unlock()
	var lastErr error
	for try := range min(maxServerTries, len(servers)) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		idx := (start + try) % len(servers)
		resp, err := c.doRequest(ctx, http.MethodGet, servers[idx]+path)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = fmt.Errorf("directory: %s: %s", servers[idx], resp.Status)
			continue
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		c.mu.Lock()
		c.current = idx
		c.mu.Unlock()
		return nil
	}
	if ctx.Err() == nil && c.opts.APIURL == "" {
		c.mu.Lock()
		c.serverKnown = false
		c.mu.Unlock()
	}
	return lastErr
}

func (c *Client) fetchPage(ctx context.Context, order string, reverse bool, offset int) ([]model.Station, error) {
	q := url.Values{"limit": {strconv.Itoa(PageSize)}, "offset": {strconv.Itoa(offset)}, "hidebroken": {"true"}, "order": {order}, "reverse": {strconv.FormatBool(reverse)}}
	var stations []model.Station
	return stations, c.getJSON(ctx, "/json/stations/search?"+q.Encode(), &stations)
}

func appendValid(dst, src []model.Station) []model.Station {
	for _, st := range src {
		if strings.TrimSpace(st.Name) != "" && model.ValidUUID(st.StationUUID) {
			dst = append(dst, st)
		}
	}
	return dst
}

func (c *Client) FetchByUUIDs(ctx context.Context, uuids []string) ([]model.Station, error) {
	cleaned := make([]string, 0, len(uuids))
	for _, id := range uuids {
		if id = strings.TrimSpace(id); model.ValidUUID(id) {
			cleaned = append(cleaned, id)
		}
	}
	if len(cleaned) == 0 {
		return nil, nil
	}
	var stations []model.Station
	if err := c.getJSON(ctx, "/json/stations/byuuid?"+url.Values{"uuids": {strings.Join(cleaned, ",")}}.Encode(), &stations); err != nil {
		return nil, err
	}
	return appendValid(make([]model.Station, 0, len(stations)), stations), nil
}

func (c *Client) Bootstrap(ctx context.Context) ([]model.Station, error) {
	page, err := c.fetchPage(ctx, "clickcount", true, 0)
	if err != nil {
		return nil, err
	}
	return appendValid(make([]model.Station, 0, len(page)), page), nil
}

func (c *Client) FetchAll(ctx context.Context, onProgress func(Progress)) ([]model.Station, error) {
	var all []model.Station
	seen := 0
	consume := func(offset int, page []model.Station) (bool, error) {
		if len(page) > PageSize {
			return false, fmt.Errorf("directory: page at offset %d returned %d rows (pagination error)", offset, len(page))
		}
		all, seen = appendValid(all, page), seen+len(page)
		if onProgress != nil {
			onProgress(Progress{offset/PageSize + 1, seen, len(all)})
		}
		return len(page) < PageSize, nil
	}
	page0, err := c.fetchPage(ctx, "name", false, 0)
	if err != nil {
		return nil, err
	}
	if done, err := consume(0, page0); err != nil || done {
		return all, err
	}
	const fetchWorkers = 4
	type wavePage struct {
		offset int
		rows   []model.Station
		err    error
	}
	for base := PageSize; base < MaxRows; base += fetchWorkers * PageSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n := min(fetchWorkers, (MaxRows-base+PageSize-1)/PageSize)
		results := make([]wavePage, n)
		var wg sync.WaitGroup
		for i := range n {
			off := base + i*PageSize
			results[i].offset = off
			wg.Go(func() { results[i].rows, results[i].err = c.fetchPage(ctx, "name", false, off) })
		}
		wg.Wait()
		for _, r := range results {
			if r.err != nil {
				return nil, r.err
			}
			if done, err := consume(r.offset, r.rows); err != nil || done {
				return all, err
			}
		}
	}
	return all, nil
}

func (c *Client) ReportClick(uuid string) { c.ReportClickContext(context.Background(), uuid) }

func (c *Client) ReportClickContext(parent context.Context, uuid string) {
	ctx, cancel := context.WithTimeout(parent, requestTimeout)
	defer cancel()
	servers, err := c.serverList(ctx)
	if err != nil {
		return
	}
	c.mu.Lock()
	base := servers[c.current%len(servers)]
	c.mu.Unlock()
	if resp, err := c.doRequest(ctx, http.MethodPost, base+"/json/url/"+url.PathEscape(uuid)); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
	}
}
