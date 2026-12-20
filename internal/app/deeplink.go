package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"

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

// EventDeepLinkPending signals the frontend to drain Service.TakeDeepLinks().
var EventDeepLinkPending = mygo.NewEvent[int]("deepLinkPending")

// ParsedDeepLink represents a validated radiodesktop:// URI before resolution.
type ParsedDeepLink struct {
	Kind        string // "station" | "custom_station" | "podcast_show" | "podcast_episode"
	StationUUID string
	CustomName  string
	CustomURL   string
	Homepage    string
	FeedURL     string
	FallbackURL string
	GUID        string
	Enclosure   string
	StartAtMs   *int64
}

// DeepLinkTarget is the resolved action returned to the frontend by ResolveDeepLink.
type DeepLinkTarget struct {
	Kind                string                         `json:"kind"` // "station" | "station_delisted" | "custom_station_confirm" | "podcast_show" | "podcast_show_confirm" | "podcast_episode" | "podcast_episode_confirm"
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

// DeepLinkRegistrationStatus reports whether the OS URL scheme handler is registered.
type DeepLinkRegistrationStatus struct {
	Scheme     string `json:"scheme"`
	Packaged   bool   `json:"packaged"`
	Registered bool   `json:"registered"`
}

var (
	ErrDeepLinkInvalid = errors.New("radio:deepLinkInvalid")
	ErrDeepLinkBlocked = errors.New("radio:deepLinkBlockedHost")
)

// EnqueueDeepLink validates and pushes a raw deep-link URI onto the bounded,
// deduplicated pull queue and broadcasts EventDeepLinkPending so the frontend
// drains it via Service.TakeDeepLinks(). Kept outside the bound IPC surface.
func EnqueueDeepLink(s *Service, raw string) bool {
	if s == nil {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxDeepLinkRawLength {
		return false
	}
	if _, err := ParseDeepLink(trimmed); err != nil {
		return false
	}
	s.deepLinkMu.Lock()
	for _, existing := range s.deepLinks {
		if existing == trimmed {
			n := len(s.deepLinks)
			s.deepLinkMu.Unlock()
			_ = EventDeepLinkPending.Broadcast(n)
			return true
		}
	}
	if len(s.deepLinks) >= maxPendingDeepLinks {
		s.deepLinks = append(s.deepLinks[1:], trimmed)
	} else {
		s.deepLinks = append(s.deepLinks, trimmed)
	}
	n := len(s.deepLinks)
	s.deepLinkMu.Unlock()
	_ = EventDeepLinkPending.Broadcast(n)
	return true
}

// TakeDeepLinks atomically consumes and clears all queued deep links.
// Consuming prevents dev reloads from replaying cold-start links.
func (s *Service) TakeDeepLinks() []string {
	s.deepLinkMu.Lock()
	if len(s.deepLinks) == 0 {
		s.deepLinkMu.Unlock()
		return []string{}
	}
	out := s.deepLinks
	s.deepLinks = nil
	s.deepLinkMu.Unlock()
	return out
}

// DeepLinkStatus reports whether the custom radiodesktop:// scheme is registered.
func (s *Service) DeepLinkStatus() DeepLinkRegistrationStatus {
	return DeepLinkRegistrationStatus{
		Scheme:     DeepLinkScheme,
		Packaged:   mygo.App.IsPackaged(),
		Registered: mygo.App.IsURLSchemeRegistered(DeepLinkScheme),
	}
}

// RegisterDeepLinkHandler explicitly registers radiodesktop:// with the OS
// (called only from a user action, never automatically on startup).
func (s *Service) RegisterDeepLinkHandler() (DeepLinkRegistrationStatus, error) {
	if err := mygo.App.RegisterURLScheme(DeepLinkScheme); err != nil {
		return s.DeepLinkStatus(), err
	}
	return s.DeepLinkStatus(), nil
}

// ParseDeepLink parses and strictly validates a radiodesktop:// URI.
// Unknown query parameters (e.g. v=1) are ignored so the format can evolve.
func ParseDeepLink(raw string) (ParsedDeepLink, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxDeepLinkRawLength {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
	if !strings.EqualFold(u.Scheme, DeepLinkScheme) || u.User != nil {
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	pathSegs := splitNonEmptyPath(u.Path)
	q := u.Query()

	switch host {
	case "station":
		if len(pathSegs) != 1 {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}
		target := strings.TrimSpace(pathSegs[0])
		if strings.EqualFold(target, "custom") {
			streamURL, err := validateExternalDeepLinkURL(q.Get("url"))
			if err != nil {
				return ParsedDeepLink{}, err
			}
			name := sanitizeDisplayParam(q.Get("name"), maxDeepLinkTextLength)
			if name == "" {
				if parsed, perr := url.Parse(streamURL); perr == nil {
					name = parsed.Hostname()
				}
			}
			var homepage string
			if rawHome := strings.TrimSpace(q.Get("homepage")); rawHome != "" {
				if validHome, herr := validateExternalDeepLinkURL(rawHome); herr == nil {
					homepage = validHome
				}
			}
			return ParsedDeepLink{
				Kind:       "custom_station",
				CustomName: name,
				CustomURL:  streamURL,
				Homepage:   homepage,
			}, nil
		}
		if !model.ValidUUID(target) {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}
		return ParsedDeepLink{
			Kind:        "station",
			StationUUID: strings.ToLower(target),
		}, nil

	case "podcast":
		if len(pathSegs) != 1 {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}
		sub := strings.ToLower(pathSegs[0])
		feedRaw := strings.TrimSpace(q.Get("feed"))
		fallbackRaw := strings.TrimSpace(q.Get("fallback"))
		var feedURL, fallbackURL string
		if feedRaw != "" {
			v, err := validateExternalDeepLinkURL(feedRaw)
			if err != nil {
				return ParsedDeepLink{}, err
			}
			feedURL = v
		}
		if fallbackRaw != "" {
			v, err := validateExternalDeepLinkURL(fallbackRaw)
			if err != nil {
				return ParsedDeepLink{}, err
			}
			fallbackURL = v
		}
		if feedURL == "" && fallbackURL == "" {
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}

		switch sub {
		case "show":
			return ParsedDeepLink{
				Kind:        "podcast_show",
				FeedURL:     feedURL,
				FallbackURL: fallbackURL,
			}, nil
		case "episode":
			guid := sanitizeDisplayParam(q.Get("guid"), maxDeepLinkTextLength)
			enclosureRaw := strings.TrimSpace(q.Get("enclosure"))
			var enclosure string
			if enclosureRaw != "" {
				v, err := validateExternalDeepLinkURL(enclosureRaw)
				if err != nil {
					return ParsedDeepLink{}, err
				}
				enclosure = v
			}
			// Backward compatibility if a caller passes legacy ep=.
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
				sec, ok := parseDeepLinkTimestampSeconds(rawT)
				if !ok {
					return ParsedDeepLink{}, ErrDeepLinkInvalid
				}
				ms := sec * 1000
				startAtMs = &ms
			}
			return ParsedDeepLink{
				Kind:        "podcast_episode",
				FeedURL:     feedURL,
				FallbackURL: fallbackURL,
				GUID:        guid,
				Enclosure:   enclosure,
				StartAtMs:   startAtMs,
			}, nil
		default:
			return ParsedDeepLink{}, ErrDeepLinkInvalid
		}

	default:
		return ParsedDeepLink{}, ErrDeepLinkInvalid
	}
}

func splitNonEmptyPath(p string) []string {
	raw := strings.Split(p, "/")
	out := make([]string, 0, len(raw))
	for _, seg := range raw {
		if seg != "" {
			out = append(out, seg)
		}
	}
	return out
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

// validateExternalDeepLinkURL enforces http(s), length cap, no userinfo, and
// rejects loopback, private, link-local, and local mDNS hosts so untrusted web
// links cannot trigger requests into the user's LAN or local media proxy.
func validateExternalDeepLinkURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxDeepLinkURLLength {
		return "", ErrDeepLinkInvalid
	}
	u, err := podcast.ValidateURL(raw, nil)
	if err != nil {
		return "", ErrDeepLinkInvalid
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if isBlockedDeepLinkHost(host) {
		return "", ErrDeepLinkBlocked
	}
	return u.String(), nil
}

func isBlockedDeepLinkHost(host string) bool {
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return true
	}
	// Reject decimal/octal/hex single-label IP encodings or bare hostnames without a dot.
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() ||
			addr.IsPrivate() ||
			addr.IsLinkLocalUnicast() ||
			addr.IsLinkLocalMulticast() ||
			addr.IsMulticast() ||
			addr.IsUnspecified() ||
			addr.IsInterfaceLocalMulticast()
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	if !strings.Contains(host, ".") {
		return true
	}
	return false
}

// parseDeepLinkTimestampSeconds accepts integer seconds ("754"), duration
// units ("12m34s", "1h2m3s"), or colon timestamps ("12:34", "00:12:34").
func parseDeepLinkTimestampSeconds(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 32 || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, false
	}
	if secs, err := strconv.ParseInt(s, 10, 64); err == nil {
		if secs < 0 || secs > 365*24*3600 {
			return 0, false
		}
		return secs, true
	}
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) != 2 && len(parts) != 3 {
			return 0, false
		}
		var h, m, sec int64
		var err error
		if len(parts) == 2 {
			m, err = strconv.ParseInt(parts[0], 10, 64)
			if err != nil || m < 0 || m > 365*24*60 {
				return 0, false
			}
			sec, err = strconv.ParseInt(parts[1], 10, 64)
			if err != nil || sec < 0 || sec >= 60 {
				return 0, false
			}
		} else {
			h, err = strconv.ParseInt(parts[0], 10, 64)
			if err != nil || h < 0 || h > 9999 {
				return 0, false
			}
			m, err = strconv.ParseInt(parts[1], 10, 64)
			if err != nil || m < 0 || m >= 60 {
				return 0, false
			}
			sec, err = strconv.ParseInt(parts[2], 10, 64)
			if err != nil || sec < 0 || sec >= 60 {
				return 0, false
			}
		}
		total := h*3600 + m*60 + sec
		return total, total <= 365*24*3600
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 && d <= 365*24*time.Hour {
		return int64(d / time.Second), true
	}
	return 0, false
}

func displayHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// ResolveDeepLink parses, validates, and resolves a radiodesktop:// URI into a
// concrete DeepLinkTarget. Unknown external feeds and custom stream URLs return
// a confirmation target with Host populated BEFORE making any network fetch.
func (s *Service) ResolveDeepLink(ctx context.Context, raw string) (DeepLinkTarget, error) {
	parsed, err := ParseDeepLink(raw)
	if err != nil {
		return DeepLinkTarget{}, err
	}

	switch parsed.Kind {
	case "station":
		if st, ok, err := s.store.GetStation(parsed.StationUUID); err != nil {
			return DeepLinkTarget{}, err
		} else if ok {
			st.Favicon = s.mediaURL(st.Favicon)
			if st.Inactive {
				return DeepLinkTarget{
					Kind:    "station_delisted",
					Station: &st,
				}, nil
			}
			return DeepLinkTarget{
				Kind:    "station",
				Station: &st,
			}, nil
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
		st.Favicon = s.mediaURL(st.Favicon)
		st.TagsList = st.TagList()
		return DeepLinkTarget{
			Kind:    "station",
			Station: &st,
		}, nil

	case "custom_station":
		if existing, ok, err := s.store.FindStationByStreamURL(parsed.CustomURL); err == nil && ok {
			existing.Favicon = s.mediaURL(existing.Favicon)
			return DeepLinkTarget{
				Kind:                "station",
				ExistingStationUUID: existing.StationUUID,
				Station:             &existing,
			}, nil
		}
		return DeepLinkTarget{
			Kind:              "custom_station_confirm",
			NeedsConfirmation: true,
			Host:              displayHost(parsed.CustomURL),
			CustomName:        parsed.CustomName,
			CustomURL:         parsed.CustomURL,
			CustomHomepage:    parsed.Homepage,
		}, nil

	case "podcast_show":
		if feed, ok := s.findSubscribedFeed(parsed.FeedURL, parsed.FallbackURL); ok {
			return DeepLinkTarget{
				Kind:        "podcast_show",
				FeedID:      feed.ID,
				FeedURL:     parsed.FeedURL,
				FallbackURL: parsed.FallbackURL,
			}, nil
		}
		primary := parsed.FeedURL
		if primary == "" {
			primary = parsed.FallbackURL
		}
		return DeepLinkTarget{
			Kind:              "podcast_show_confirm",
			NeedsConfirmation: true,
			Host:              displayHost(primary),
			FeedURL:           parsed.FeedURL,
			FallbackURL:       parsed.FallbackURL,
		}, nil

	case "podcast_episode":
		if feed, ok := s.findSubscribedFeed(parsed.FeedURL, parsed.FallbackURL); ok {
			if epID, found, err := s.store.FindPodcastEpisodeID(feed.ID, parsed.GUID, parsed.Enclosure); err == nil && found {
				return DeepLinkTarget{
					Kind:      "podcast_episode",
					FeedID:    feed.ID,
					EpisodeID: epID,
					StartAtMs: parsed.StartAtMs,
				}, nil
			}
		}
		primary := parsed.FeedURL
		if primary == "" {
			primary = parsed.FallbackURL
		}
		return DeepLinkTarget{
			Kind:              "podcast_episode_confirm",
			NeedsConfirmation: true,
			Host:              displayHost(primary),
			FeedURL:           parsed.FeedURL,
			FallbackURL:       parsed.FallbackURL,
			GUID:              parsed.GUID,
			Enclosure:         parsed.Enclosure,
			StartAtMs:         parsed.StartAtMs,
		}, nil

	default:
		return DeepLinkTarget{}, ErrDeepLinkInvalid
	}
}

func (s *Service) findSubscribedFeed(candidates ...string) (model.PodcastFeed, bool) {
	if s.store == nil {
		return model.PodcastFeed{}, false
	}
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if feed, ok, err := s.store.PodcastFeedByURL(raw); err == nil && ok && feed.Subscribed {
			return feed, true
		}
	}
	return model.PodcastFeed{}, false
}

// ResolveConfirmedPodcastEpisode fetches an unsubscribed feed AFTER user
// confirmation, first with the default episode limit (50) and retrying with
// limit=0 if an older episode is not in the initial page.
func (s *Service) ResolveConfirmedPodcastEpisode(
	ctx context.Context,
	feedURL, fallbackURL, guid, enclosure string,
	startAtMs *int64,
) (model.PodcastTransientEpisode, error) {
	primary := strings.TrimSpace(feedURL)
	if primary == "" {
		primary = strings.TrimSpace(fallbackURL)
		fallbackURL = ""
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
		fullPreview, ferr := s.PodcastBrowseShow(ctx, primary, fallbackURL, 0)
		if ferr != nil {
			return model.PodcastTransientEpisode{}, ferr
		}
		preview = fullPreview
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
		Title:           ep.Title,
		FeedTitle:       preview.Feed.Title,
		FeedAuthor:      preview.Feed.Author,
		FeedImage:       preview.Feed.Image,
		FeedURL:         preview.Feed.URL,
		SubscriptionURL: subURL,
		LocalFeedID:     preview.Feed.ID,
		GUID:            ep.GUID,
		Published:       ep.Published,
		Description:     ep.Description,
		Website:         ep.Website,
		URL:             ep.URL,
		Mime:            ep.Mime,
		Bytes:           ep.Bytes,
		DurationMs:      ep.DurationMs,
		StartAtMs:       startAtMs,
		Chapters:        ep.Chapters,
		ChaptersURL:     ep.ChaptersURL,
	}, nil
}

func matchPreviewEpisode(episodes []model.PodcastEpisode, guid, enclosure string) (model.PodcastEpisode, bool) {
	guid = strings.TrimSpace(guid)
	enclosure = strings.TrimSpace(enclosure)
	if guid != "" {
		for _, ep := range episodes {
			if strings.TrimSpace(ep.GUID) == guid {
				return ep, true
			}
		}
	}
	if enclosure != "" {
		for _, ep := range episodes {
			if strings.TrimSpace(ep.URL) == enclosure {
				return ep, true
			}
		}
	}
	return model.PodcastEpisode{}, false
}
