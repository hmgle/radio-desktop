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

func hasKey[K comparable](m map[K]struct{}, k K) bool { _, ok := m[k]; return ok }
func isDisallowedXMLDirective(d xml.Directive) bool {
	u := bytes.ToUpper(d)
	return bytes.Contains(u, []byte("DOCTYPE")) || bytes.Contains(u, []byte("ENTITY"))
}

func ParseOPML(data []byte) ([]string, error) {
	if int64(len(data)) > maxFeedBytes {
		return nil, ErrLimit
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	dec.Strict, dec.Entity = true, xml.HTMLEntity
	var urls []string
	seen, hasOPML, depth := make(map[string]struct{}), false, 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return urls, pick[error](hasOPML, nil, ErrInvalidFeed)
		}
		if err != nil {
			return nil, ErrInvalidFeed
		}
		switch t := tok.(type) {
		case xml.Directive:
			if isDisallowedXMLDirective(t) {
				return nil, ErrInvalidFeed
			}
		case xml.StartElement:
			if depth++; depth > maxXMLDepth {
				return nil, ErrLimit
			}
			local := strings.ToLower(t.Name.Local)
			if depth == 1 {
				if local != "opml" {
					return nil, ErrInvalidFeed
				}
				hasOPML = true
			} else if local == "outline" {
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "xmlurl") {
						if u, verr := ValidateURL(a.Value, nil); verr == nil && markSeen(seen, u.String()) {
							urls = append(urls, u.String())
						}
					}
				}
			}
		case xml.EndElement:
			depth--
		}
	}
}

func (c *Client) ImportOPML(ctx context.Context, st *store.Store, data []byte) (model.PodcastOPMLImportReport, error) {
	urls, err := ParseOPML(data)
	if err != nil {
		return model.PodcastOPMLImportReport{}, err
	}
	report := model.PodcastOPMLImportReport{Total: len(urls), Results: make([]model.PodcastRefreshResult, 0, len(urls))}
	type fetchRes struct {
		preview *model.PodcastPreview
		aliases []string
		err     error
	}
	for start := 0; start < len(urls); start += 4 {
		if ctx.Err() != nil {
			report.Cancelled = true
			return report, ctx.Err()
		}
		batch := urls[start:min(start+4, len(urls))]
		fetched := make([]fetchRes, len(batch))
		var wg sync.WaitGroup
		for i, u := range batch {
			wg.Go(func() {
				if IsApplePodcastURL(u) {
					p, aliases, ferr := c.FetchAppleOrRSS(ctx, u, 0, false)
					fetched[i] = fetchRes{p, aliases, ferr}
					return
				}
				p, _, ferr := c.Fetch(ctx, u, nil)
				fetched[i] = fetchRes{preview: p, err: ferr}
			})
		}
		wg.Wait()
		for i, u := range batch {
			if ctx.Err() != nil {
				report.Cancelled = true
				return report, ctx.Err()
			}
			res, errMsg := fetched[i], ""
			if res.err != nil {
				errMsg = res.err.Error()
			} else if res.preview == nil {
				errMsg = ErrInvalidFeed.Error()
			} else if feed, serr := st.SubscribePodcastWithAliases(*res.preview, u, res.aliases...); serr != nil {
				errMsg = serr.Error()
			} else {
				report.Imported++
				report.Results = append(report.Results, model.PodcastRefreshResult{FeedID: feed.ID, Title: feed.Title, URL: feed.URL, OK: true})
				continue
			}
			report.Failed++
			report.Results = append(report.Results, model.PodcastRefreshResult{URL: u, Error: errMsg})
		}
	}
	return report, nil
}

func ExportOPML(st *store.Store, targetPath string) (int, error) {
	feeds, err := st.ListPodcastFeeds(context.Background(), "")
	if err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	esc := func(prefix, s string) {
		buf.WriteString(prefix)
		_ = xml.EscapeText(&buf, []byte(strings.Map(func(r rune) rune { return pick(r >= 0x20 || r == '\t' || r == '\n' || r == '\r', r, rune(-1)) }, s)))
	}
	buf.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<opml version=\"2.0\">\n  <head><title>Radio Desktop Podcasts</title></head>\n  <body>\n")
	for _, f := range feeds {
		esc(`    <outline type="rss" text="`, f.Title)
		esc(`" xmlUrl="`, f.URL)
		if f.Website != "" {
			esc(`" htmlUrl="`, f.Website)
		}
		buf.WriteString("\"/>\n")
	}
	buf.WriteString("  </body>\n</opml>\n")
	if err := writeFileAtomic(targetPath, buf.Bytes(), 0o644); err != nil {
		return 0, err
	}
	return len(feeds), nil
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
	tmpName, ok := tmp.Name(), false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err == nil {
		if err = tmp.Chmod(perm); err == nil {
			if err = tmp.Sync(); err == nil {
				if err = tmp.Close(); err == nil {
					if err = os.Rename(tmpName, targetPath); err == nil {
						ok = true
					}
				}
			}
		}
	}
	return err
}
