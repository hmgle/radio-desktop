// Package app wires the store, directory client and ICY sidecar into the
// service mygo.Bind exposes to the frontend: the typed IPC surface of the
// app, plus the events pushed to the page.
package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/directory"
	"radio-desktop/internal/icy"
	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/playlist"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

// defaultVolume matches radio-cli's default.
const defaultVolume = 80

// Events pushed to the frontend. Subscribe with the generated client.
var (
	// EventICYMeta carries ICY name/genre/title of the playing stream.
	EventICYMeta               = mygo.NewEvent[PlaybackMeta]("icyMeta")
	EventSyncStarted           = mygo.NewEvent[bool]("syncStarted")
	EventRadioLibraryChanged   = mygo.NewEvent[RadioLibraryChange]("radioLibraryChanged")
	EventStationSourcesChanged = mygo.NewEvent[string]("stationSourcesChanged")
	// EventSyncProgress reports catalog sync page progress.
	EventSyncProgress = mygo.NewEvent[directory.Progress]("syncProgress")
	// EventSyncDone fires when a sync finishes (Error == "" on success).
	EventSyncDone = mygo.NewEvent[SyncResult]("syncDone")
)

// SyncResult is the outcome of a catalog sync.
type SyncResult struct {
	Error string `json:"error"`
	Total int    `json:"total"`
	// UserRequested is fixed when a sync starts, including both phases.
	// A coalesced manual request cannot promote an existing automatic sync.
	UserRequested bool `json:"userRequested"`
	// Phase is "bootstrap" for the quick first-run top list, "full" for
	// the complete catalog.
	Phase string `json:"phase"`
}

// PlayInfo is returned by PlayStation/PlayURL: what to load into the
// <audio> element and in which order to fall back.
type PlayInfo struct {
	SessionID        uint64        `json:"sessionId"`
	Station          model.Station `json:"station"`
	Candidates       []string      `json:"candidates"`
	NativeCandidates []string      `json:"nativeCandidates,omitempty"`
}

// PlaybackMeta identifies the playback session that produced the metadata.
type PlaybackMeta struct {
	SessionID uint64   `json:"sessionId"`
	SourceID  uint64   `json:"sourceId"`
	Meta      icy.Meta `json:"meta"`
}

// Status is the startup snapshot for resuming the previous session.
type Status struct {
	Volume          int     `json:"volume"`
	LastSource      string  `json:"lastSource"`
	LastStationUUID string  `json:"lastStationUUID"`
	LastMediaKind   string  `json:"lastMediaKind"`
	LastEpisodeID   string  `json:"lastEpisodeId"`
	PodcastSpeed    float64 `json:"podcastSpeed"`
	LastSyncAt      int64   `json:"lastSyncAt"` // unix seconds, 0 = never
	CatalogSize     int     `json:"catalogSize"`
	Syncing         bool    `json:"syncing"`
}

type podcastSessionSnapshot struct {
	sessionID uint64
	episodeID string
	media     model.PodcastEpisodeMedia
}

// Service is bound to the frontend with mygo.Bind. All methods are safe
// to call from the UI.
type Service struct {
	ctx       context.Context
	cancel    context.CancelFunc
	workers   sync.WaitGroup
	closing   bool // guarded by mu; also gates WaitGroup.Add
	closeOnce sync.Once
	mediaOff  func()

	store           *store.Store
	dir             *directory.Client
	np              *nowPlaying
	network         *network.Session
	networkCfg      network.Config
	playlistFetcher *playlist.Fetcher

	sourceMu           sync.Mutex
	sourceFlights      map[string]*sourceRefreshFlight
	sourceLastAttempt  map[string]time.Time
	sourceInitDelay    time.Duration
	sourceTickInterval time.Duration

	dataDir       string
	podcastClient *podcast.Client
	discovery     discoveryState
	podcastMgr    *podcast.Manager
	podcastCoord  *podcast.EpisodeCoordinator
	speechMgr     *speech.Manager
	subtitles     *subtitleController
	liveSubtitles *liveSubtitleController
	translateMgr  *translate.Manager
	translation   *translationController

	browseCacheMu sync.Mutex
	browseCache   map[string]podcastBrowseCacheEntry

	// Optional test hooks for deterministic concurrency & lifecycle tests.
	subtitleCheckFn       func(ctx context.Context, cfg speech.Config) error
	subtitleGenerateFn    func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error)
	bookmarkChangeHook    func(PodcastBookmarksChanged)
	subtitleCuesHook      func(ev PodcastSubtitleCuesEvent)
	subtitleStateHook     func(st PodcastSubtitleState)
	translationUpdateHook func(ev PodcastTranslationUpdateEvent)
	translationStateHook  func(st PodcastTranslationState)
	translateDoctorFn     func(ctx context.Context, cfg translate.Config) translate.DoctorReport
	translateBatchFn      func(ctx context.Context, cfg translate.Config, packID string, items []translate.BatchItem) ([]translate.BatchItem, error)

	// OnUIStateChange, when set, runs after anything the tray and the
	// menu bar show changes: the current station, its playback state or
	// its favorite mark.
	OnUIStateChange func()

	// OnPowerStateChange, when set, runs when background playback or catalog
	// sync starts or stops, so the host can acquire or release Power.KeepRunning.
	OnPowerStateChange func()

	// OnZenKeepAwakeChange, when set, runs when Zen Mode requests or releases
	// display keep-awake.
	OnZenKeepAwakeChange func(active bool)

	// OnSettingsChange applies persisted settings outside the settings lock.
	OnSettingsChange func(Settings)
	settingsMu       sync.Mutex
	settingsPending  []Settings
	settings         Settings

	sleepMu                   sync.Mutex
	sleepTimer                *time.Timer
	sleepState                SleepTimer
	sleepEndSessionID         uint64
	consumedSleepEndSessionID uint64

	deepLinkMu sync.Mutex
	deepLinks  []string

	updaterMu       sync.Mutex
	updater         UpdateBackend
	updateInstalled bool
	updaterOff      func()

	mu                  sync.Mutex
	currentUUID         string
	currentEpisodeID    string
	currentEpisodeMedia model.PodcastEpisodeMedia
	episodeRemoteIndex  int
	transientEpisode    *model.PodcastEpisodeDetail
	stoppedPodcast      podcastSessionSnapshot
	sidecar             *icy.Sidecar
	sessionID           uint64
	syncing             bool
	selected            PlayInfo
	sourceID            uint64
	candidate           int
	lastStationMu       sync.Mutex
	podcastProgressMu   sync.Mutex // serializes session starts and progress writes before taking mu
	localAudioOpMu      sync.Mutex
	localAudioBusy      map[string]string // itemID -> "removing" | "mutating"; guards concurrent replay/ASR/translation during mutation
	playbackState       string
	control             *controlBridge
	zenKeepAwakeActive  bool
	overlay             *CaptionOverlayController
	captionPublisherID  uint64

	// Sidecar callbacks never take mu: Stop waits for them outside mu, and
	// metaEpoch drops late callbacks before Stop finishes.
	metaMu    sync.Mutex
	metaEpoch uint64
}

// uiChanged fires the state hook, if any.
func (s *Service) uiChanged() {
	if s.OnUIStateChange != nil {
		s.OnUIStateChange()
	}
	s.notifyControlStatus()
}

// PlayingNow reports active playback intent, including connecting.
// Kept as a package-level helper so it stays out of the frontend IPC surface.
func PlayingNow(s *Service) bool {
	s.np.mu.Lock()
	defer s.np.mu.Unlock()
	return s.np.state == mygo.PlaybackPlaying
}

// CurrentStationName is the selected station or episode title, "" without one.
func CurrentStationName(s *Service) string {
	s.np.mu.Lock()
	defer s.np.mu.Unlock()
	return s.np.station
}

// CurrentFavorite reports whether the current station is favorited or the
// current podcast episode is saved; false without an active item.
func CurrentFavorite(s *Service) bool {
	s.mu.Lock()
	uuid := s.currentUUID
	epID := s.currentEpisodeID
	transient := s.transientEpisode != nil
	s.mu.Unlock()
	if s.store == nil || transient {
		return false
	}
	if epID != "" {
		saved, err := s.store.IsPodcastSaved(epID)
		return err == nil && saved
	}
	if uuid == "" {
		return false
	}
	fav, err := s.store.IsFavorite(uuid)
	return err == nil && fav
}

// New creates the service.
func New(st *store.Store, dir *directory.Client) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	np := newNowPlayingContext(ctx)
	s := &Service{ctx: ctx, cancel: cancel, store: st, dir: dir, np: np, settings: loadSettings(st)}
	// The media keys and Control Center drive playback through the
	// frontend's player, the only thing that can touch the audio element.
	s.mediaOff = mygo.NowPlaying.OnCommand(func(cmd mygo.MediaCommand, pos time.Duration) {
		if cmd == mygo.MediaSeek {
			posMs := max(int64(0), pos.Milliseconds())
			s.np.seekPosition(posMs)
			s.np.announce()
			if err := EventMediaSeek.Broadcast(posMs); err != nil {
				log.Printf("media seek: %v", err)
			}
			return
		}
		var action string
		switch cmd {
		case mygo.MediaPlay:
			action = "play"
		case mygo.MediaPause:
			action = "pause"
		case mygo.MediaStop:
			action = "stop"
		case mygo.MediaNext:
			action = "next"
		case mygo.MediaPrevious:
			action = "previous"
		default:
			return
		}
		if err := EventMediaCommand.Broadcast(action); err != nil {
			log.Printf("media command: %v", err)
		}
	})
	return s
}

// StartupSync kicks a background sync when the catalog is empty or stale.
// Call once after the app is ready. Kept outside the bound service API.
func StartupSync(s *Service) {
	s.runJob(func(ctx context.Context) {
		last, _ := s.lastSyncTime()
		size, err := s.store.CatalogSize()
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("startup sync: %v", err)
			}
			return
		}
		days := s.GetSettings().AutoSyncDays
		if shouldStartupSync(size, last, days, time.Now()) {
			s.startSync(false, broadcastSyncDone)
		}
	})
}

// ---- station queries ----

// Search runs a station list query.
func (s *Service) Search(ctx context.Context, req store.SearchRequest) (store.SearchResult, error) {
	result, err := s.store.SearchContext(ctx, req)
	for i := range result.Items {
		result.Items[i].Favicon = s.mediaURL(result.Items[i].Favicon)
	}
	return result, err
}

// GetStation returns one station by uuid.
func (s *Service) GetStation(uuid string) (model.Station, error) {
	st, ok, err := s.store.GetStation(uuid)
	if err != nil {
		return model.Station{}, err
	}
	if !ok {
		return model.Station{}, fmt.Errorf("station %s not found", uuid)
	}
	st.Favicon = s.mediaURL(st.Favicon)
	return st, nil
}

// Countries lists country facets for the filter dropdown.
func (s *Service) Countries(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.CountriesContext(ctx, prefix, source, 300)
}

// Languages lists language facets for the filter dropdown.
func (s *Service) Languages(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.LanguagesContext(ctx, prefix, source, 300)
}

// Tags lists tag facets for the filter dropdown.
func (s *Service) Tags(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.TagsContext(ctx, prefix, source, 300)
}

// ---- favorites ----

// AddFavorite marks a station favorite.
func (s *Service) AddFavorite(uuid string) error {
	err := s.store.AddFavorite(uuid)
	if err == nil && s.isCurrentStation(uuid) {
		s.uiChanged()
	}
	return err
}

// RemoveFavorite unmarks a station.
func (s *Service) RemoveFavorite(uuid string) error {
	err := s.store.RemoveFavorite(uuid)
	if err == nil && s.isCurrentStation(uuid) {
		s.uiChanged()
	}
	return err
}

func (s *Service) isCurrentStation(uuid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uuid != "" && s.currentUUID == uuid
}

// ---- custom stations ----

type RadioLibraryChange struct {
	Kind        string `json:"kind"`
	StationUUID string `json:"stationUuid,omitempty"`
}

// AddCustomStation adds a user-defined station.
func (s *Service) AddCustomStation(name, url, homepage string) (model.Station, error) {
	name = strings.TrimSpace(name)
	url = strings.TrimSpace(url)
	if name == "" {
		return model.Station{}, errors.New("radio:nameRequired")
	}
	st := model.Station{
		Name:     name,
		URL:      url,
		Homepage: strings.TrimSpace(homepage),
	}
	if len(st.StreamCandidates(nil)) == 0 {
		return model.Station{}, errors.New("radio:invalidURL")
	}
	if err := s.store.AddCustomStation(&st); err != nil {
		return model.Station{}, err
	}
	st.TagsList = st.TagList()
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "added", StationUUID: st.StationUUID})
	return st, nil
}

// RemoveCustomStation deletes a user-defined station.
func (s *Service) RemoveCustomStation(uuid string) error {
	// Serialize deletion with selection and preference writes. Keep the stream
	// running as a temporary URL, without a dangling library identity.
	s.lastStationMu.Lock()
	err := s.store.RemoveCustomStation(uuid)
	if err != nil {
		s.lastStationMu.Unlock()
		return err
	}
	s.mu.Lock()
	current := s.currentUUID == uuid
	if current {
		s.currentUUID = ""
		st := &s.selected.Station
		st.StationUUID, st.Custom, st.Favorite = "", false, false
	}
	s.mu.Unlock()
	s.lastStationMu.Unlock()
	if current {
		s.uiChanged()
	}
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "removed", StationUUID: uuid})
	return nil
}

// ---- playback ----

// GetPlayInfo returns a station with its candidate URLs without starting
// playback — used to arm the last session's station on startup.
func (s *Service) GetPlayInfo(uuid string) (PlayInfo, error) {
	info, err := s.playInfo(uuid)
	return s.preparePlayInfo(info), err
}

func (s *Service) playInfo(uuid string) (PlayInfo, error) {
	st, ok, err := s.store.GetStation(uuid)
	if err != nil {
		return PlayInfo{}, err
	}
	if !ok {
		return PlayInfo{}, fmt.Errorf("station %s not found", uuid)
	}
	return PlayInfo{Station: st, Candidates: st.StreamCandidates(nil)}, nil
}

// PlayStation selects a session and saves the last-station preference.
// The frontend reports its chosen candidate before ICY starts, then plays
// Candidates in order.
func (s *Service) PlayStation(uuid string) (PlayInfo, error) {
	info, err := s.selectStation(uuid)
	if err != nil {
		return PlayInfo{}, err
	}
	s.np.announce()
	s.powerChanged()
	s.uiChanged()
	return s.preparePlayInfo(info), nil
}

func (s *Service) selectStation(uuid string) (PlayInfo, error) {
	s.lastStationMu.Lock()
	defer s.lastStationMu.Unlock()
	info, err := s.playInfo(uuid)
	if err != nil {
		return PlayInfo{}, err
	}
	if len(info.Candidates) == 0 {
		return PlayInfo{}, errors.New("radio:noPlayableURL")
	}
	if err := s.selectPlayback(&info); err != nil {
		return PlayInfo{}, err
	}
	s.mu.Lock()
	stale := s.sessionID != info.SessionID
	s.mu.Unlock()
	if stale {
		return info, nil
	}
	if err := s.store.SetMeta("pref_last_station", uuid); err != nil {
		log.Printf("save last station: %v", err)
	}
	_ = s.store.SetMeta("pref_last_media_kind", "radio")
	return info, nil
}

// PlayURL plays an arbitrary stream URL without adding it to the catalog.
func (s *Service) PlayURL(url string) (PlayInfo, error) {
	url = strings.TrimSpace(url)
	st := model.Station{Name: hostOf(url), URL: url}
	candidates := st.StreamCandidates(nil)
	if len(candidates) == 0 {
		return PlayInfo{}, errors.New("radio:invalidURL")
	}
	st.TagsList = []string{}
	info := PlayInfo{Station: st, Candidates: candidates}
	if err := s.selectPlayback(&info); err != nil {
		return PlayInfo{}, err
	}
	s.np.announce()
	s.powerChanged()
	s.uiChanged()
	// Ephemeral streams are not persisted as the last station.
	return s.preparePlayInfo(info), nil
}

// ReportStarted is called by the frontend once the <audio> element is
// actually playing: it records history and reports the click to
// Radio Browser. Ephemeral URL plays pass an empty uuid and do nothing.
func (s *Service) ReportStarted(uuid string) error {
	if uuid == "" {
		return nil
	}
	if !s.beginJob() {
		return context.Canceled
	}
	defer s.workers.Done()
	if err := s.store.AddPlay(uuid); err != nil {
		return err
	}
	if model.ValidUUID(uuid) && s.dir != nil { // only catalog stations are known upstream
		s.runJob(func(ctx context.Context) { s.dir.ReportClickContext(ctx, uuid) })
	}
	return nil
}

// StopPlayback stops the ICY sidecar and the system's Now Playing entry.
func StopPlayback(s *Service) {
	s.mu.Lock()
	sc := s.stopPlaybackLocked()
	sessionID := s.sessionID
	s.mu.Unlock()
	s.stopLiveSubtitleBeforeSession(sessionID)
	s.cancelOtherTranslations(sessionID)
	s.clearSleepEnd()
	stopSidecar(sc)
	s.powerChanged()
	s.uiChanged()
}

func (s *Service) stopPlaybackLocked() *icy.Sidecar {
	if s.currentEpisodeID != "" && s.transientEpisode == nil {
		s.stoppedPodcast = podcastSessionSnapshot{
			sessionID: s.sessionID,
			episodeID: s.currentEpisodeID,
			media:     s.currentEpisodeMedia,
		}
	} else if s.currentUUID != "" || s.transientEpisode != nil {
		s.stoppedPodcast = podcastSessionSnapshot{}
	}
	s.sessionID++ // invalidate reports still queued for the stopped session
	sc := s.detachSidecarLocked()
	s.selected = PlayInfo{}
	s.sourceID = 0
	s.currentUUID = ""
	s.currentEpisodeID = ""
	s.currentEpisodeMedia = model.PodcastEpisodeMedia{}
	s.transientEpisode = nil
	s.playbackState = "idle"
	s.np.clear()
	return sc
}

// ReportPlaybackState mirrors the frontend audio element's state into
// the system's media controls. Connecting exposes Pause so the media toggle
// can cancel initial loads and reconnects.
func (s *Service) ReportPlaybackState(state string, sessionID uint64) {
	var sc *icy.Sidecar
	s.mu.Lock()
	if s.closing || sessionID == 0 || sessionID != s.sessionID {
		s.mu.Unlock()
		return
	}
	s.playbackState = state
	switch state {
	case "playing", "connecting":
		s.resumeSidecarLocked()
		s.np.setState(mygo.PlaybackPlaying)
	case "paused", "ready":
		sc = s.detachSidecarLocked()
		s.np.setState(mygo.PlaybackPaused)
	default: // idle, failed
		sc = s.stopPlaybackLocked()
		nextSessionID := s.sessionID
		s.mu.Unlock()
		s.stopLiveSubtitleBeforeSession(nextSessionID)
		s.cancelActiveTranslation("")
		s.clearSleepEnd()
		stopSidecar(sc)
		s.powerChanged()
		s.uiChanged()
		return
	}
	s.mu.Unlock()
	stopSidecar(sc)
	s.np.announce()
	s.powerChanged()
	s.uiChanged()
}

// SetVolume persists the volume preference.
func (s *Service) SetVolume(volume int) error {
	if volume < 0 {
		volume = 0
	}
	if volume > 100 {
		volume = 100
	}
	return s.store.SetMeta("pref_volume", strconv.Itoa(volume))
}

// Match the writer lock so a status request cannot mix two selections.
func (s *Service) lastSelection() (station, episode, kind string, err error) {
	s.lastStationMu.Lock()
	defer s.lastStationMu.Unlock()
	if station, _, err = s.store.GetMeta("pref_last_station"); err != nil {
		return
	}
	if episode, _, err = s.store.GetMeta("pref_last_episode"); err != nil {
		return
	}
	kind, _, err = s.store.GetMeta("pref_last_media_kind")
	return
}

// GetStatus returns the startup snapshot: volume, last station, sync state.
func (s *Service) GetStatus() (Status, error) {
	vol := defaultVolume
	if v, ok, err := s.store.GetMeta("pref_volume"); err != nil {
		return Status{}, err
	} else if ok {
		if n, err := strconv.Atoi(v); err == nil {
			vol = min(100, max(0, n))
		}
	}
	lastUUID, lastEpisodeID, lastMediaKind, err := s.lastSelection()
	if err != nil {
		return Status{}, err
	}
	if lastMediaKind != "podcast" {
		lastMediaKind = "radio"
	}
	lastSource, _, err := s.store.GetMeta("pref_last_source")
	if err != nil {
		return Status{}, err
	}
	if !validSource(lastSource) {
		lastSource = "all"
	}
	size, err := s.store.CatalogSize()
	if err != nil {
		return Status{}, err
	}
	lastSync, err := s.lastSyncTime()
	if err != nil {
		return Status{}, err
	}
	var lastSyncAt int64
	if !lastSync.IsZero() {
		lastSyncAt = lastSync.Unix()
	}
	s.mu.Lock()
	syncing := s.syncing
	s.mu.Unlock()
	settings := s.GetSettings()
	return Status{
		Volume:          vol,
		LastSource:      lastSource,
		LastStationUUID: lastUUID,
		LastMediaKind:   lastMediaKind,
		LastEpisodeID:   lastEpisodeID,
		PodcastSpeed:    settings.PodcastSpeed,
		LastSyncAt:      lastSyncAt,
		CatalogSize:     size,
		Syncing:         syncing,
	}, nil
}

// ---- sync ----

// SyncNow starts a background catalog sync. It returns immediately; the
// UI follows progress via the syncProgress/syncDone events. On an empty
// catalog the quick bootstrap lands first so stations are playable within
// seconds, then the full sync continues. Requests coalesced into an existing
// sync preserve its original source.
func (s *Service) SyncNow() {
	s.startSync(true, broadcastSyncDone)
}

func broadcastSyncDone(result SyncResult) {
	EventSyncDone.Broadcast(result)
}

func (s *Service) startSync(userRequested bool, done func(SyncResult)) bool {
	s.mu.Lock()
	if s.syncing || s.closing {
		s.mu.Unlock()
		return false
	}
	s.syncing = true
	s.workers.Add(1)
	s.mu.Unlock()
	s.powerChanged()

	EventSyncStarted.Broadcast(userRequested)
	publish := func(result SyncResult) {
		result.UserRequested = userRequested
		if s.ctx.Err() == nil {
			done(result)
		}
	}
	go func() {
		defer s.workers.Done()
		result := s.sync(s.ctx, publish)
		if result.Error != "" && s.ctx.Err() == nil {
			log.Printf("sync: %s", result.Error)
		}
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
		s.powerChanged()
		publish(result)
	}()
	return true
}

func (s *Service) sync(ctx context.Context, publish func(SyncResult)) SyncResult {
	if s.dir == nil {
		return SyncResult{Error: "radio:syncFailed: directory client unavailable"}
	}
	size, err := s.store.CatalogSize()
	if err != nil {
		return SyncResult{Error: err.Error()}
	}
	if size == 0 {
		top, err := s.dir.Bootstrap(ctx)
		if err != nil {
			return SyncResult{Error: "radio:syncFailed: " + err.Error()}
		}
		if err := s.store.PublishCatalogContext(ctx, top); err != nil {
			return SyncResult{Error: "radio:syncFailed: " + err.Error()}
		}
		publish(SyncResult{Total: len(top), Phase: "bootstrap"})
	}

	stations, err := s.dir.FetchAll(ctx, func(p directory.Progress) {
		if ctx.Err() == nil {
			EventSyncProgress.Broadcast(p)
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			return SyncResult{Error: "radio:syncCancelled"}
		}
		return SyncResult{Error: "radio:syncFailed: " + err.Error()}
	}
	if err := s.store.PublishCatalogContext(ctx, stations); err != nil {
		if errors.Is(err, store.ErrShrink) {
			return SyncResult{Error: "radio:syncShrink: " + err.Error()}
		}
		return SyncResult{Error: "radio:syncFailed: " + err.Error()}
	}
	if ctx.Err() != nil {
		return SyncResult{Error: "radio:syncCancelled"}
	}
	if err := s.store.SetMeta("last_sync", strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
		log.Printf("save last_sync: %v", err)
	}
	return SyncResult{Total: len(stations), Phase: "full"}
}

// ---- helpers ----

func (s *Service) selectPlayback(info *PlayInfo) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return context.Canceled
	}
	sc := s.detachSidecarLocked()
	s.sessionID++
	info.SessionID = s.sessionID
	s.selected = *info
	s.sourceID, s.candidate = 0, -1
	s.currentUUID = info.Station.StationUUID
	s.currentEpisodeID = ""
	s.currentEpisodeMedia = model.PodcastEpisodeMedia{}
	s.transientEpisode = nil
	s.stoppedPodcast = podcastSessionSnapshot{}
	s.playbackState = "connecting"
	s.np.setStation(info.Station.Name, info.Station.Country)
	s.np.setArtURL(info.Station.Favicon)
	s.np.setState(mygo.PlaybackPlaying)
	s.mu.Unlock()
	s.stopLiveSubtitleBeforeSession(info.SessionID)
	s.cancelOtherTranslations(info.SessionID)
	s.clearSleepEnd()
	stopSidecar(sc)
	return nil
}

// ReportPlaybackSource follows the audio element's actual candidate. A new
// source ID invalidates metadata from retries of the same URL too. Index -1
// disconnects during backoff; callers cannot supply arbitrary sidecar URLs.
func (s *Service) ReportPlaybackSource(sessionID, sourceID uint64, candidate int) {
	s.mu.Lock()
	if s.closing || sessionID == 0 || sessionID != s.sessionID || sourceID <= s.sourceID ||
		candidate < -1 || candidate >= len(s.selected.Candidates) {
		s.mu.Unlock()
		return
	}
	sc := s.detachSidecarLocked()
	s.sourceID, s.candidate = sourceID, candidate
	s.np.setMeta("", "")
	if candidate >= 0 {
		s.startSidecarLocked()
	}
	s.mu.Unlock()
	stopSidecar(sc)
	s.np.announce()
}

func (s *Service) detachSidecarLocked() *icy.Sidecar {
	s.metaMu.Lock()
	s.metaEpoch++
	s.metaMu.Unlock()
	sc := s.sidecar
	s.sidecar = nil
	return sc
}

func stopSidecar(sc *icy.Sidecar) {
	if sc != nil {
		sc.Stop()
	}
}

func isHLSStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	return strings.HasSuffix(p, ".m3u8")
}

func (s *Service) startSidecarLocked() {
	if s.selected.Station.HLS == 1 || isHLSStreamURL(s.selected.Candidates[s.candidate]) {
		return
	}
	s.metaMu.Lock()
	epoch := s.metaEpoch
	s.metaMu.Unlock()
	sessionID, sourceID := s.sessionID, s.sourceID
	transport := netproxy.Transport()
	if s.network != nil {
		transport = s.network.Transport
	}
	s.sidecar = icy.StartWithContext(s.ctx, s.selected.Candidates[s.candidate], buildinfo.UserAgent(), func(m icy.Meta) {
		s.applySidecarMeta(epoch, sessionID, sourceID, m)
	}, transport)
}

func (s *Service) resumeSidecarLocked() {
	if s.sidecar == nil && s.sourceID != 0 && s.candidate >= 0 && s.candidate < len(s.selected.Candidates) {
		s.np.setMeta("", "")
		s.startSidecarLocked()
	}
}

func (s *Service) applySidecarMeta(epoch, sessionID, sourceID uint64, m icy.Meta) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if epoch != s.metaEpoch || s.ctx.Err() != nil {
		return
	}
	publicMeta := m
	publicMeta.ArtworkURL = s.mediaURL(m.ArtworkURL)
	EventICYMeta.Broadcast(PlaybackMeta{SessionID: sessionID, SourceID: sourceID, Meta: publicMeta})
	s.np.setMeta(m.Title, m.ArtworkURL)
	s.np.announce()
}

func (s *Service) lastSyncTime() (time.Time, error) {
	v, ok, err := s.store.GetMeta("last_sync")
	if err != nil || !ok {
		return time.Time{}, err
	}
	sec, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, nil
	}
	return time.Unix(sec, 0), nil
}

func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}

func validSource(source string) bool {
	switch source {
	case "all", "favorites", "history", "custom", "subscriptions",
		"podcast-subscriptions", "podcast-discover", "podcast-library", "podcast-queue", "podcast-downloads", "podcast-local":
		return true
	}
	return false
}

// SetLastSource remembers the selected station list for startup restoration.
func (s *Service) SetLastSource(source string) error {
	if !validSource(source) {
		return errors.New("radio:invalidSettings")
	}
	return s.store.SetMeta("pref_last_source", source)
}

func shouldStartupSync(size int, last time.Time, days int, now time.Time) bool {
	return size == 0 || days > 0 && now.Sub(last) > time.Duration(days)*24*time.Hour
}

// ClearHistory deletes listening records and preserves the current selection.
func (s *Service) ClearHistory() error { _, err := s.deleteHistory(nil); return err }

// RemoveHistory removes one station's listening records without changing playback.
func (s *Service) RemoveHistory(uuid string) error { _, err := s.deleteHistory(&uuid); return err }

func (s *Service) deleteHistory(uuid *string) (int64, error) {
	n, err := s.store.DeleteHistory(uuid)
	if err == nil && n > 0 {
		EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "history"})
	}
	return n, err
}
