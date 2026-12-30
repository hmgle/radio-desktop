package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/egoist/mygo"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
)

const (
	DeepLinkScheme        = "radiodesktop"
	maxPendingDeepLinks   = 4
	maxDeepLinkRawLength  = 4096
	maxDeepLinkURLLength  = 2048
	maxDeepLinkTextLength = 512
)

var (
	EventDeepLinkPending = mygo.NewEvent[int]("deepLinkPending")
	ErrDeepLinkInvalid   = errors.New("radio:deepLinkInvalid")
	ErrDeepLinkBlocked   = errors.New("radio:deepLinkBlockedHost")
)

type ParsedDeepLink struct {
	Kind, StationUUID, CustomName, CustomURL, Homepage, FeedURL, FallbackURL, GUID, Enclosure string
	StartAtMs                                                                                 *int64
}

type DeepLinkTarget struct {
	Kind                string                         `json:"kind"`
	NeedsConfirmation   bool                           `json:"needsConfirmation"`
	Host                string                         `json:"host,omitempty"`
	Station             *model.Station                 `json:"station,omitempty"`
	ExistingStationUUID string                         `json:"existingStationUuid,omitempty"`
	CustomName          string                         `json:"customName,omitempty"`
	CustomURL           string                         `json:"customUrl,omitempty"`
	CustomHomepage      string                         `json:"customHomepage,omitempty"`
	FeedID              string                         `json:"feedId,omitempty"`
	FeedURL             string                         `json:"feedUrl,omitempty"`
	FallbackURL         string                         `json:"fallbackUrl,omitempty"`
	EpisodeID           string                         `json:"episodeId,omitempty"`
	GUID                string                         `json:"guid,omitempty"`
	Enclosure           string                         `json:"enclosure,omitempty"`
	StartAtMs           *int64                         `json:"startAtMs,omitempty"`
	Transient           *model.PodcastTransientEpisode `json:"transient,omitempty"`
}

type DeepLinkRegistrationStatus struct {
	Scheme     string `json:"scheme"`
	Packaged   bool   `json:"packaged"`
	Registered bool   `json:"registered"`
}

func EnqueueDeepLink(s *Service, raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if s == nil || trimmed == "" || len(trimmed) > maxDeepLinkRawLength {
		return false
	}
	if _, err := ParseDeepLink(trimmed); err != nil {
		return false
	}
	s.deepLinkMu.Lock()
	if !slices.Contains(s.deepLinks, trimmed) {
		if len(s.deepLinks) >= maxPendingDeepLinks {
			s.deepLinks = append(s.deepLinks[1:], trimmed)
		} else {
			s.deepLinks = append(s.deepLinks, trimmed)
		}
	}
	n := len(s.deepLinks)
	s.deepLinkMu.Unlock()
	_ = EventDeepLinkPending.Broadcast(n)
	return true
}

func (s *Service) TakeDeepLinks() []string {
	s.deepLinkMu.Lock()
	out := s.deepLinks
	s.deepLinks = nil
	s.deepLinkMu.Unlock()
	if len(out) == 0 {
		return []string{}
	}
	return out
}

func (s *Service) DeepLinkStatus() DeepLinkRegistrationStatus {
	return DeepLinkRegistrationStatus{Scheme: DeepLinkScheme, Packaged: mygo.App.IsPackaged(), Registered: mygo.App.IsURLSchemeRegistered(DeepLinkScheme)}
}

func (s *Service) RegisterDeepLinkHandler() (DeepLinkRegistrationStatus, error) {
	return s.DeepLinkStatus(), mygo.App.RegisterURLScheme(DeepLinkScheme)
}

func ParseDeepLink(raw string) (ParsedDeepLink, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxDeepLinkRawLength {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, DeepLinkScheme) || u.User != nil {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
	var segs []string
	for _, seg := range strings.Split(u.Path, "/") {
		if seg != "" {
			segs = append(segs, seg)
		}
	}
	if len(segs) != 1 {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
	target, q := strings.TrimSpace(segs[0]), u.Query()
	switch strings.ToLower(strings.TrimSpace(u.Host)) {
	case "station":
		if strings.EqualFold(target, "custom") {
			streamURL, err := validateExternalDeepLinkURL(q.Get("url"))
			if err != nil {
				return ParsedDeepLink{}, err
			}
			name := sanitizeDisplayParam(q.Get("name"), maxDeepLinkTextLength)
			if name == "" {
				name = displayHost(streamURL)
			}
			homepage, _ := validateExternalDeepLinkURL(q.Get("homepage"))
			return ParsedDeepLink{Kind: "custom_station", CustomName: name, CustomURL: streamURL, Homepage: homepage}, nil
		}
		if !model.ValidUUID(target) {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}
		return ParsedDeepLink{Kind: "station", StationUUID: strings.ToLower(target)}, nil

	case "podcast":
		var feedURL, fallbackURL string
		if rawFeed := strings.TrimSpace(q.Get("feed")); rawFeed != "" {
			if feedURL, err = validateExternalDeepLinkURL(rawFeed); err != nil {
				return ParsedDeepLink{}, err
			}
		}
		if rawFB := strings.TrimSpace(q.Get("fallback")); rawFB != "" {
			if fallbackURL, err = validateExternalDeepLinkURL(rawFB); err != nil {
				return ParsedDeepLink{}, err
			}
		}
		if feedURL == "" && fallbackURL == "" {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}
		switch strings.ToLower(target) {
		case "show":
			return ParsedDeepLink{Kind: "podcast_show", FeedURL: feedURL, FallbackURL: fallbackURL}, nil
		case "episode":
			guid := sanitizeDisplayParam(q.Get("guid"), maxDeepLinkTextLength)
			var enclosure string
			if encRaw := strings.TrimSpace(q.Get("enclosure")); encRaw != "" {
				if enclosure, err = validateExternalDeepLinkURL(encRaw); err != nil {
					return ParsedDeepLink{}, err
				}
			}
			if guid == "" && enclosure == "" {
				if legacy := strings.TrimSpace(q.Get("ep")); legacy != "" {
					if v, err := validateExternalDeepLinkURL(legacy); err == nil {
						enclosure = v
					} else {
						guid = sanitizeDisplayParam(legacy, maxDeepLinkTextLength)
					}
				}
			}
			if guid == "" && enclosure == "" {
				return ParsedDeepLink{}, ErrDeepLinkInvalid
			}
			var startAtMs *int64
			if rawT := strings.TrimSpace(q.Get("t")); rawT != "" {
				if len(rawT) > 32 {
					return ParsedDeepLink{}, ErrDeepLinkInvalid
				}
				ms, err := control.ParsePositionMs(rawT)
				if err != nil {
					return ParsedDeepLink{}, ErrDeepLinkInvalid
				}
				secMs := (ms / 1000) * 1000
				startAtMs = &secMs
			}
			return ParsedDeepLink{Kind: "podcast_episode", FeedURL: feedURL, FallbackURL: fallbackURL, GUID: guid, Enclosure: enclosure, StartAtMs: startAtMs}, nil
		}
	}
	return ParsedDeepLink{}, ErrDeepLinkInvalid
}

func sanitizeDisplayParam(raw string, limit int) string {
	var b strings.Builder
	b.Grow(min(len(raw), limit))
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || r == '\u200b' || r == '\ufeff' {
			continue
		}
		if b.Len()+len(string(r)) > limit {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func validateExternalDeepLinkURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxDeepLinkURLLength {
		return "", ErrDeepLinkInvalid
	}
	u, err := podcast.ValidateURL(raw, nil)
	if err != nil {
		return "", ErrDeepLinkInvalid
	}
	if isBlockedDeepLinkHost(strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))) {
		return "", ErrDeepLinkBlocked
	}
	return u.String(), nil
}

func isBlockedDeepLinkHost(host string) bool {
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() || addr.IsInterfaceLocalMulticast()
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	return !strings.Contains(host, ".")
}

func displayHost(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		return u.Hostname()
	}
	return ""
}

func (s *Service) ResolveDeepLink(ctx context.Context, raw string) (DeepLinkTarget, error) {
	parsed, err := ParseDeepLink(raw)
	if err != nil {
		return DeepLinkTarget{}, err
	}
	primary := parsed.FeedURL
	if primary == "" {
		primary = parsed.FallbackURL
	}
	switch parsed.Kind {
	case "station":
		if st, ok, err := s.store.GetStation(parsed.StationUUID); err != nil {
			return DeepLinkTarget{}, err
		} else if ok {
			st.Favicon = s.mediaURL(st.Favicon)
			kind := "station"
			if st.Inactive {
				kind = "station_delisted"
			}
			return DeepLinkTarget{Kind: kind, Station: &st}, nil
		}
		if s.dir == nil {
			return DeepLinkTarget{}, fmt.Errorf("station %s not found", parsed.StationUUID)
		}
		fetched, err := s.dir.FetchByUUIDs(ctx, []string{parsed.StationUUID})
		if err != nil {
			return DeepLinkTarget{}, err
		}
		if len(fetched) == 0 {
			return DeepLinkTarget{}, fmt.Errorf("station %s not found", parsed.StationUUID)
		}
		st := fetched[0]
		if err := s.store.UpsertCatalogStation(st); err != nil {
			return DeepLinkTarget{}, err
		}
		st.Favicon, st.TagsList = s.mediaURL(st.Favicon), st.TagList()
		return DeepLinkTarget{Kind: "station", Station: &st}, nil

	case "custom_station":
		if existing, ok, err := s.store.FindStationByStreamURL(parsed.CustomURL); err == nil && ok {
			existing.Favicon = s.mediaURL(existing.Favicon)
			return DeepLinkTarget{Kind: "station", ExistingStationUUID: existing.StationUUID, Station: &existing}, nil
		}
		return DeepLinkTarget{Kind: "custom_station_confirm", NeedsConfirmation: true, Host: displayHost(parsed.CustomURL), CustomName: parsed.CustomName, CustomURL: parsed.CustomURL, CustomHomepage: parsed.Homepage}, nil

	case "podcast_show":
		if feed, ok := s.findSubscribedFeed(parsed.FeedURL, parsed.FallbackURL); ok {
			return DeepLinkTarget{Kind: "podcast_show", FeedID: feed.ID, FeedURL: parsed.FeedURL, FallbackURL: parsed.FallbackURL}, nil
		}
		return DeepLinkTarget{Kind: "podcast_show_confirm", NeedsConfirmation: true, Host: displayHost(primary), FeedURL: parsed.FeedURL, FallbackURL: parsed.FallbackURL}, nil

	case "podcast_episode":
		if feed, ok := s.findSubscribedFeed(parsed.FeedURL, parsed.FallbackURL); ok {
			if epID, found, err := s.store.FindPodcastEpisodeID(feed.ID, parsed.GUID, parsed.Enclosure); err == nil && found {
				return DeepLinkTarget{Kind: "podcast_episode", FeedID: feed.ID, EpisodeID: epID, StartAtMs: parsed.StartAtMs}, nil
			}
		}
		return DeepLinkTarget{Kind: "podcast_episode_confirm", NeedsConfirmation: true, Host: displayHost(primary), FeedURL: parsed.FeedURL, FallbackURL: parsed.FallbackURL, GUID: parsed.GUID, Enclosure: parsed.Enclosure, StartAtMs: parsed.StartAtMs}, nil
	}
	return DeepLinkTarget{}, ErrDeepLinkInvalid
}

func (s *Service) findSubscribedFeed(candidates ...string) (model.PodcastFeed, bool) {
	if s.store == nil {
		return model.PodcastFeed{}, false
	}
	for _, raw := range candidates {
		if raw = strings.TrimSpace(raw); raw != "" {
			if feed, ok, err := s.store.PodcastFeedByURL(raw); err == nil && ok && feed.Subscribed {
				return feed, true
			}
		}
	}
	return model.PodcastFeed{}, false
}

func (s *Service) ResolveConfirmedPodcastEpisode(ctx context.Context, feedURL, fallbackURL, guid, enclosure string, startAtMs *int64) (model.PodcastTransientEpisode, error) {
	primary := strings.TrimSpace(feedURL)
	if primary == "" {
		primary, fallbackURL = strings.TrimSpace(fallbackURL), ""
	}
	if _, err := validateExternalDeepLinkURL(primary); err != nil {
		return model.PodcastTransientEpisode{}, err
	}
	if fallbackURL != "" {
		if _, err := validateExternalDeepLinkURL(fallbackURL); err != nil {
			return model.PodcastTransientEpisode{}, err
		}
	}
	preview, err := s.PodcastBrowseShow(ctx, primary, fallbackURL, podcast.DefaultBrowseEpisodes)
	if err != nil {
		return model.PodcastTransientEpisode{}, err
	}
	ep, ok := matchPreviewEpisode(preview.Episodes, guid, enclosure)
	if !ok && preview.EpisodesTruncated {
		if preview, err = s.PodcastBrowseShow(ctx, primary, fallbackURL, 0); err != nil {
			return model.PodcastTransientEpisode{}, err
		}
		ep, ok = matchPreviewEpisode(preview.Episodes, guid, enclosure)
	}
	if !ok {
		return model.PodcastTransientEpisode{}, errors.New("radio:podcastEpisodeNotFound")
	}
	subURL := preview.SubscriptionURL
	if subURL == "" {
		subURL = preview.Feed.URL
	}
	if subURL == "" {
		subURL = primary
	}
	return model.PodcastTransientEpisode{
		Title: ep.Title, FeedTitle: preview.Feed.Title, FeedAuthor: preview.Feed.Author, FeedImage: preview.Feed.Image,
		FeedURL: preview.Feed.URL, SubscriptionURL: subURL, LocalFeedID: preview.Feed.ID,
		GUID: ep.GUID, Published: ep.Published, Description: ep.Description, Website: ep.Website,
		URL: ep.URL, Mime: ep.Mime, Bytes: ep.Bytes, DurationMs: ep.DurationMs,
		StartAtMs: startAtMs, Chapters: ep.Chapters, ChaptersURL: ep.ChaptersURL,
	}, nil
}

func matchPreviewEpisode(episodes []model.PodcastEpisode, guid, enclosure string) (model.PodcastEpisode, bool) {
	if guid = strings.TrimSpace(guid); guid != "" {
		for _, ep := range episodes {
			if strings.TrimSpace(ep.GUID) == guid {
				return ep, true
			}
		}
	}
	if enclosure = strings.TrimSpace(enclosure); enclosure != "" {
		for _, ep := range episodes {
			if strings.TrimSpace(ep.URL) == enclosure {
				return ep, true
			}
		}
	}
	return model.PodcastEpisode{}, false
}
