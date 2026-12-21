package podcast

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

// ParseOPML validates an OPML 2.0 document and returns deduplicated HTTP(S) feed URLs.
func ParseOPML(data []byte) ([]string, error) {
	if int64(len(data)) > maxFeedBytes {
		return nil, ErrLimit
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = xml.HTMLEntity

	var urls []string
	seen := make(map[string]struct{})
	hasOPML := false
	depth := 0

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrInvalidFeed
		}
		switch t := tok.(type) {
		case xml.Directive:
			if bytes.Contains(bytes.ToUpper(t), []byte("DOCTYPE")) || bytes.Contains(bytes.ToUpper(t), []byte("ENTITY")) {
				return nil, ErrInvalidFeed
			}
		case xml.StartElement:
			depth++
			if depth > maxXMLDepth {
				return nil, ErrLimit
			}
			local := strings.ToLower(t.Name.Local)
			if depth == 1 {
				if local != "opml" {
					return nil, ErrInvalidFeed
				}
				hasOPML = true
			}
			if local == "outline" {
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "xmlurl") {
						if u, err := ValidateURL(a.Value, nil); err == nil {
							s := u.String()
							if _, dup := seen[s]; !dup {
								seen[s] = struct{}{}
								urls = append(urls, s)
							}
						}
					}
				}
			}
		case xml.EndElement:
			depth--
		}
	}
	if !hasOPML {
		return nil, ErrInvalidFeed
	}
	return urls, nil
}

// ImportOPML validates OPML bytes, fetches up to 4 feeds concurrently, and
// subscribes each feed while reporting per-feed outcomes.
func (c *Client) ImportOPML(ctx context.Context, st *store.Store, data []byte) (model.PodcastOPMLImportReport, error) {
	urls, err := ParseOPML(data)
	if err != nil {
		return model.PodcastOPMLImportReport{}, err
	}
	report := model.PodcastOPMLImportReport{
		Total:   len(urls),
		Results: make([]model.PodcastRefreshResult, 0, len(urls)),
	}
	if len(urls) == 0 {
		return report, nil
	}

	for start := 0; start < len(urls); start += 4 {
		if ctx.Err() != nil {
			report.Cancelled = true
			return report, ctx.Err()
		}
		end := min(start+4, len(urls))
		batch := urls[start:end]
		type fetchRes struct {
			preview *model.PodcastPreview
			aliases []string
			err     error
		}
		fetched := make([]fetchRes, len(batch))
		var wg sync.WaitGroup
		for i, u := range batch {
			wg.Add(1)
			go func(idx int, rawURL string) {
				defer wg.Done()
				if IsApplePodcastURL(rawURL) {
					p, aliases, ferr := c.FetchAppleOrRSS(ctx, rawURL, 0, false)
					fetched[idx] = fetchRes{preview: p, aliases: aliases, err: ferr}
					return
				}
				p, _, ferr := c.Fetch(ctx, rawURL, nil)
				fetched[idx] = fetchRes{preview: p, err: ferr}
			}(i, u)
		}
		wg.Wait()

		for i, u := range batch {
			if ctx.Err() != nil {
				report.Cancelled = true
				return report, ctx.Err()
			}
			res := fetched[i]
			if res.err != nil {
				// Parent context cancellation is handled above via ctx.Err();
				// a single feed's per-request client timeout must record a failed
				// entry and continue importing the remaining OPML outlines.
				report.Failed++
				report.Results = append(report.Results, model.PodcastRefreshResult{
					URL:   u,
					OK:    false,
					Error: res.err.Error(),
				})
				continue
			}
			if res.preview == nil {
				report.Failed++
				report.Results = append(report.Results, model.PodcastRefreshResult{
					URL:   u,
					OK:    false,
					Error: ErrInvalidFeed.Error(),
				})
				continue
			}
			feed, err := st.SubscribePodcastWithAliases(*res.preview, u, res.aliases...)
			if err != nil {
				report.Failed++
				report.Results = append(report.Results, model.PodcastRefreshResult{
					URL:   u,
					OK:    false,
					Error: err.Error(),
				})
				continue
			}
			report.Imported++
			report.Results = append(report.Results, model.PodcastRefreshResult{
				FeedID: feed.ID,
				Title:  feed.Title,
				URL:    feed.URL,
				OK:     true,
			})
		}
	}
	return report, nil
}

// ExportOPML writes all subscribed feeds atomically to an OPML 2.0 file.
func ExportOPML(st *store.Store, targetPath string) (int, error) {
	feeds, err := st.ListPodcastFeeds(context.Background(), "")
	if err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	buf.WriteString(`<opml version="2.0">` + "\n")
	buf.WriteString("  <head><title>Radio Desktop Podcasts</title></head>\n")
	buf.WriteString("  <body>\n")
	for _, f := range feeds {
		buf.WriteString(`    <outline type="rss" text="`)
		_ = xml.EscapeText(&buf, []byte(xmlSafeString(f.Title)))
		buf.WriteString(`" xmlUrl="`)
		_ = xml.EscapeText(&buf, []byte(xmlSafeString(f.URL)))
		if f.Website != "" {
			buf.WriteString(`" htmlUrl="`)
			_ = xml.EscapeText(&buf, []byte(xmlSafeString(f.Website)))
		}
		buf.WriteString("\"/>\n")
	}
	buf.WriteString("  </body>\n</opml>\n")

	if err := writeFileAtomic(targetPath, buf.Bytes(), 0o644); err != nil {
		return 0, err
	}
	return len(feeds), nil
}

func xmlSafeString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x20 || r == '\t' || r == '\n' || r == '\r' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func writeFileAtomic(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
