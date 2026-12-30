package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/buildinfo"
)

var (
	EventMediaCommand = mygo.NewEvent[string]("mediaCommand")
	EventMediaSeek    = mygo.NewEvent[int64]("mediaSeek")
	EventUICommand    = mygo.NewEvent[string]("uiCommand")
)

type nowPlaying struct {
	mu             sync.Mutex
	ctx            context.Context
	closed         bool
	workers        sync.WaitGroup
	title          string
	station        string
	country        string
	isPodcast      bool
	duration       time.Duration
	position       time.Duration
	rate           float64
	state          mygo.PlaybackState
	artURL         string
	fallbackArtURL string
	revision       uint64
	announced      uint64
	publishing     bool
	artCancel      context.CancelFunc
	artC           map[string][]byte
	httpClient     *http.Client
}

func newNowPlaying() *nowPlaying { return newNowPlayingContext(context.Background()) }

func newNowPlayingContext(ctx context.Context) *nowPlaying {
	return &nowPlaying{ctx: ctx, state: mygo.PlaybackStopped, artC: map[string][]byte{}, httpClient: npHTTPClient}
}

func (n *nowPlaying) setStation(name, country string) {
	n.mu.Lock()
	n.changedLocked()
	n.isPodcast = false
	n.duration, n.position, n.rate = 0, 0, 0
	n.title, n.station, n.country = "", name, country
	n.mu.Unlock()
}

func (n *nowPlaying) setEpisode(title, show, author, artURL string, durationMs, positionMs int64, rate float64, state mygo.PlaybackState) {
	n.mu.Lock()
	n.changedLocked()
	n.isPodcast = true
	n.title, n.station, n.country = title, show, author
	n.artURL, n.fallbackArtURL = artURL, artURL
	n.duration = time.Duration(max(int64(0), durationMs)) * time.Millisecond
	n.position = time.Duration(max(int64(0), positionMs)) * time.Millisecond
	n.rate, n.state = rate, state
	n.mu.Unlock()
}

func (n *nowPlaying) updateTimeline(state mygo.PlaybackState, positionMs, durationMs int64, rate float64) {
	n.mu.Lock()
	if !n.isPodcast {
		n.mu.Unlock()
		return
	}
	dur := time.Duration(max(int64(0), durationMs)) * time.Millisecond
	pos := time.Duration(max(int64(0), positionMs)) * time.Millisecond
	if n.state != state || n.duration != dur || n.position != pos || n.rate != rate {
		n.changedLocked()
		n.state, n.position = state, pos
		if dur > 0 {
			n.duration = dur
		}
		if rate > 0 {
			n.rate = rate
		}
	}
	n.mu.Unlock()
}

func (n *nowPlaying) seekPosition(positionMs int64) {
	n.mu.Lock()
	if !n.isPodcast || n.station == "" {
		n.mu.Unlock()
		return
	}
	pos := time.Duration(max(int64(0), positionMs)) * time.Millisecond
	if n.duration > 0 && pos > n.duration {
		pos = n.duration
	}
	if n.position != pos {
		n.changedLocked()
		n.position = pos
		mygo.NowPlaying.Set(n.buildInfoLocked(n.artC[n.artURL]))
	}
	n.mu.Unlock()
}

func (n *nowPlaying) setArtURL(url string) {
	n.mu.Lock()
	if n.artURL != url || n.fallbackArtURL != url {
		n.changedLocked()
		n.artURL, n.fallbackArtURL = url, url
	}
	n.mu.Unlock()
}

func (n *nowPlaying) setMeta(title, artURL string) {
	n.mu.Lock()
	if artURL == "" {
		artURL = n.fallbackArtURL
	}
	if n.title != title || n.artURL != artURL {
		n.changedLocked()
		n.title, n.artURL = title, artURL
	}
	n.mu.Unlock()
}

func (n *nowPlaying) setState(state mygo.PlaybackState) {
	n.mu.Lock()
	if n.state != state {
		n.changedLocked()
		n.state = state
	}
	n.mu.Unlock()
}

func (n *nowPlaying) clear() {
	n.mu.Lock()
	n.changedLocked()
	n.isPodcast = false
	n.duration, n.position, n.rate = 0, 0, 0
	n.title, n.station, n.country, n.artURL, n.fallbackArtURL = "", "", "", "", ""
	n.state = mygo.PlaybackStopped
	mygo.NowPlaying.Clear()
	n.mu.Unlock()
}

func (n *nowPlaying) changedLocked() {
	n.revision++
	if n.artCancel != nil {
		n.artCancel()
	}
}

func (n *nowPlaying) buildInfo(art []byte) mygo.NowPlayingInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.buildInfoLocked(art)
}

func (n *nowPlaying) buildInfoLocked(art []byte) mygo.NowPlayingInfo {
	if n.isPodcast {
		rate := n.rate
		if rate <= 0 {
			rate = 1
		}
		return mygo.NowPlayingInfo{
			Title: n.title, Artist: n.station, Album: n.country,
			Duration: n.duration, Position: n.position, Rate: rate, State: n.state,
			Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop | mygo.MediaNext | mygo.MediaPrevious | mygo.MediaSeek,
			Artwork:  art,
		}
	}
	info := mygo.NowPlayingInfo{
		Title: n.title, Artist: n.station, Album: n.country, State: n.state,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaStop, Artwork: art,
	}
	if info.Title == "" {
		info.Title, info.Artist, info.Album = n.station, n.country, ""
	}
	return info
}

// announce pushes the current info to system media controls, taking a zero-goroutine
// synchronous fast path when artwork is absent or already cached.
func (n *nowPlaying) announce() {
	n.mu.Lock()
	if n.closed || n.ctx.Err() != nil || n.publishing || n.announced == n.revision || n.station == "" {
		n.mu.Unlock()
		return
	}
	if art, cached := n.artC[n.artURL]; n.artURL == "" || cached {
		info := n.buildInfoLocked(art)
		n.announced = n.revision
		mygo.NowPlaying.Set(info)
		n.mu.Unlock()
		return
	}
	n.publishing = true
	n.workers.Add(1)
	n.mu.Unlock()
	go n.publish()
}

func (n *nowPlaying) publish() {
	defer n.workers.Done()
	for {
		n.mu.Lock()
		if n.closed || n.ctx.Err() != nil || n.announced == n.revision || n.station == "" {
			n.publishing = false
			n.mu.Unlock()
			return
		}
		revision, artURL := n.revision, n.artURL
		info := n.buildInfoLocked(nil)
		art, cached := n.artC[artURL]
		ctx, cancel := context.WithCancel(n.ctx)
		n.artCancel = cancel
		if !cached && artURL != "" {
			mygo.NowPlaying.Set(info)
		}
		n.mu.Unlock()
		if !cached && artURL != "" {
			if fetched, err := fetchArtworkWithClient(ctx, artURL, n.httpClient); err == nil {
				n.rememberArt(artURL, fetched)
				art = fetched
			} else if ctx.Err() == nil {
				log.Printf("now playing artwork %s: %v", artURL, err)
				n.rememberArt(artURL, nil)
			}
		}
		cancel()
		n.mu.Lock()
		n.artCancel = nil
		if n.closed || n.ctx.Err() != nil {
			n.publishing = false
			n.mu.Unlock()
			return
		}
		if revision != n.revision {
			n.mu.Unlock()
			continue
		}
		info.Artwork = art
		mygo.NowPlaying.Set(info)
		n.announced = revision
		n.publishing = false
		n.mu.Unlock()
		return
	}
}

func (n *nowPlaying) close() {
	n.mu.Lock()
	n.closed = true
	n.changedLocked()
	n.station, n.title, n.artURL, n.fallbackArtURL = "", "", "", ""
	n.state = mygo.PlaybackStopped
	mygo.NowPlaying.Clear()
	n.mu.Unlock()
	n.workers.Wait()
}

func (n *nowPlaying) rememberArt(url string, art []byte) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.artC) >= 64 {
		n.artC = map[string][]byte{}
	}
	n.artC[url] = art
}

var (
	npHTTPClient = &http.Client{Transport: netproxy.Transport(), Timeout: 10 * time.Second}
	errNotImage  = errors.New("not a PNG or JPEG image")
	errTooLarge  = errors.New("image over the 256KB cap")
)

func fetchArtwork(rawURL string) ([]byte, error) {
	return fetchArtworkWithClient(context.Background(), rawURL, npHTTPClient)
}

func fetchArtworkContext(parent context.Context, rawURL string) ([]byte, error) {
	return fetchArtworkWithClient(parent, rawURL, npHTTPClient)
}

func fetchArtworkWithClient(parent context.Context, rawURL string, client *http.Client) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %s", resp.Status)
	}
	const cap = 256 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, cap+1))
	if err != nil {
		return nil, err
	}
	if len(body) > cap {
		return nil, errTooLarge
	}
	if !bytes.HasPrefix(body, []byte("\x89PNG")) && !bytes.HasPrefix(body, []byte("\xFF\xD8\xFF")) {
		return nil, errNotImage
	}
	return body, nil
}
