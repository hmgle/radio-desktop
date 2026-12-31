package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"
	"github.com/egoist/mygo/transfer"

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

const defaultVolume = 80

var (
	EventICYMeta               = mygo.NewEvent[PlaybackMeta]("icyMeta")
	EventSyncStarted           = mygo.NewEvent[bool]("syncStarted")
	EventRadioLibraryChanged   = mygo.NewEvent[RadioLibraryChange]("radioLibraryChanged")
	EventStationSourcesChanged = mygo.NewEvent[string]("stationSourcesChanged")
	EventSyncProgress          = mygo.NewEvent[directory.Progress]("syncProgress")
	EventSyncDone              = mygo.NewEvent[SyncResult]("syncDone")
	EventPlaybackRecovery      = mygo.NewEvent[string]("playbackRecovery")
)

type SyncResult struct {
	Error         string `json:"error"`
	Total         int    `json:"total"`
	UserRequested bool   `json:"userRequested"`
	Phase         string `json:"phase"`
}
type PlayInfo struct {
	SessionID        uint64        `json:"sessionId"`
	Station          model.Station `json:"station"`
	Candidates       []string      `json:"candidates"`
	NativeCandidates []string      `json:"nativeCandidates,omitempty"`
}
type PlaybackMeta struct {
	SessionID uint64   `json:"sessionId"`
	SourceID  uint64   `json:"sourceId"`
	Meta      icy.Meta `json:"meta"`
}
type Status struct {
	Volume          int     `json:"volume"`
	LastSource      string  `json:"lastSource"`
	LastStationUUID string  `json:"lastStationUUID"`
	LastMediaKind   string  `json:"lastMediaKind"`
	LastEpisodeID   string  `json:"lastEpisodeId"`
	PodcastSpeed    float64 `json:"podcastSpeed"`
	LastSyncAt      int64   `json:"lastSyncAt"`
	CatalogSize     int     `json:"catalogSize"`
	Syncing         bool    `json:"syncing"`
}
type podcastSessionSnapshot struct {
	sessionID uint64
	episodeID string
	media     model.PodcastEpisodeMedia
}
type RadioLibraryChange struct {
	Kind        string `json:"kind"`
	StationUUID string `json:"stationUuid,omitempty"`
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func orStr(v, def string) string { return pick(v != "", v, def) }
func callIf(fn func()) {
	if fn != nil {
		fn()
	}
}
func sendLatest[T any](ch chan T, v T) {
	select {
	case ch <- v:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- v:
		default:
		}
	}
}

type Service struct {
	ctx                                                   context.Context
	cancel                                                context.CancelFunc
	workers                                               sync.WaitGroup
	closing, syncing, updateInstalled, zenKeepAwakeActive bool
	closeOnce                                             sync.Once
	mediaOff, updaterOff                                  func()
	store                                                 *store.Store
	dir                                                   *directory.Client
	np                                                    *nowPlaying
	network                                               *network.Session
	networkCfg                                            network.Config
	playlistFetcher                                       *playlist.Fetcher
	sourceMu, browseCacheMu, settingsMu, sleepMu          sync.Mutex
	deepLinkMu, updaterMu, mu, lastStationMu              sync.Mutex
	podcastProgressMu, localAudioOpMu, metaMu             sync.Mutex
	sourceFlights                                         map[string]*sourceRefreshFlight
	sourceLastAttempt                                     map[string]time.Time
	sourceInitDelay, sourceTickInterval                   time.Duration
	dataDir, currentUUID, currentEpisodeID, playbackState string
	volumeKnown, mutedKnown, muted                        bool
	volume                                                int
	podcastClient                                         *podcast.Client
	discovery                                             discoveryState
	podcastMgr                                            *podcast.Manager
	podcastCoord                                          *podcast.EpisodeCoordinator
	speechMgr                                             *speech.Manager
	subtitles                                             *subtitleController
	liveSubtitles                                         *liveSubtitleController
	recorder                                              *recordingController
	recordingDirOverride                                  string
	translateMgr                                          *translate.Manager
	translation                                           *translationController
	browseCache                                           map[string]podcastBrowseCacheEntry
	subtitleCheckFn                                       func(context.Context, speech.Config) error
	subtitleGenerateFn                                    func(context.Context, podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error)
	bookmarkChangeHook                                    func(PodcastBookmarksChanged)
	subtitleCuesHook                                      func(PodcastSubtitleCuesEvent)
	subtitleStateHook                                     func(PodcastSubtitleState)
	translationUpdateHook                                 func(PodcastTranslationUpdateEvent)
	translationStateHook                                  func(PodcastTranslationState)
	translateDoctorFn                                     func(context.Context, translate.Config) translate.DoctorReport
	translateBatchFn                                      func(context.Context, translate.Config, string, []translate.BatchItem) ([]translate.BatchItem, error)
	OnUIStateChange, OnPowerStateChange                   func()
	OnZenKeepAwakeChange                                  func(active bool)
	OnSettingsChange                                      func(Settings)
	settingsPending                                       []Settings
	settings                                              Settings
	settingsPtr                                           atomic.Pointer[Settings]
	sleepTimer                                            *time.Timer
	sleepState                                            SleepTimer
	sleepEndSessionID, consumedSleepEndSessionID          uint64
	deepLinks                                             []string
	updater                                               UpdateBackend
	currentEpisodeMedia                                   model.PodcastEpisodeMedia
	episodeRemoteIndex, candidate                         int
	transientEpisode                                      *model.PodcastEpisodeDetail
	stoppedPodcast                                        podcastSessionSnapshot
	sidecar                                               *icy.Sidecar
	sessionID, sourceID, captionPublisherID, metaEpoch    uint64
	selected                                              PlayInfo
	localAudioBusy                                        map[string]string
	control                                               *controlBridge
	overlay                                               *CaptionOverlayController
}

func (s *Service) uiChanged() {
	callIf(s.OnUIStateChange)
	s.notifyControlStatus()
}
func (s *Service) notifyPlaybackChanged() { s.np.announce(); s.powerChanged(); s.uiChanged() }

func PlayingNow(s *Service) bool {
	s.np.mu.Lock()
	defer s.np.mu.Unlock()
	return s.np.state == mygo.PlaybackPlaying
}
func CurrentStationName(s *Service) string {
	s.np.mu.Lock()
	defer s.np.mu.Unlock()
	return s.np.station
}
func CurrentFavorite(s *Service) bool {
	s.mu.Lock()
	uuid, epID, transient := s.currentUUID, s.currentEpisodeID, s.transientEpisode != nil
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

func New(st *store.Store, dir *directory.Client) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		ctx: ctx, cancel: cancel, store: st, dir: dir, np: newNowPlayingContext(ctx),
		control: newControlBridge(), podcastCoord: podcast.NewEpisodeCoordinator(),
		subtitles: newSubtitleController(), translation: newTranslationController(),
		browseCache: make(map[string]podcastBrowseCacheEntry), localAudioBusy: make(map[string]string),
	}
	s.liveSubtitles = newLiveSubtitleController(s)
	s.volume, s.volumeKnown = defaultVolume, true
	s.muted, s.mutedKnown = false, true
	if st != nil {
		if v, ok, err := st.GetMeta("pref_volume"); err == nil && ok {
			if n, err := strconv.Atoi(v); err == nil {
				s.volume = min(100, max(0, n))
			}
		}
	}
	s.storeSettings(loadSettings(st))
	cmdMap := map[mygo.MediaCommand]string{mygo.MediaPlay: "play", mygo.MediaPause: "pause", mygo.MediaStop: "stop", mygo.MediaNext: "next", mygo.MediaPrevious: "previous"}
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
		if action := cmdMap[cmd]; action != "" {
			if err := EventMediaCommand.Broadcast(action); err != nil {
				log.Printf("media command: %v", err)
			}
		}
	})
	return s
}

func (s *Service) beginJob() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.workers.Add(1)
	return true
}
func (s *Service) runJob(work func(context.Context)) bool {
	if !s.beginJob() {
		return false
	}
	go func() { defer s.workers.Done(); work(s.ctx) }()
	return true
}

func BeginShutdown(s *Service) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.closing = true
	rec := s.recorder
	s.mu.Unlock()

	// Finalize any active recording BEFORE cancelling the global context so the encoder
	// can flush buffered PCM and commit the finalized file atomically without main-thread deadlock.
	if rec != nil {
		rec.stopForShutdown(5 * time.Second)
	}

	s.mu.Lock()
	s.cancel()
	sub, live, tr := s.subtitles, s.liveSubtitles, s.translation
	s.mu.Unlock()
	if live != nil {
		live.stop()
	}
	sub.cancelAll()
	tr.cancelAll()
	s.sleepMu.Lock()
	s.stopSleepTimerLocked()
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepMu.Unlock()
	s.powerChanged()
}

func Close(s *Service) {
	s.closeOnce.Do(func() {
		BeginShutdown(s)
		if s.podcastMgr != nil {
			s.podcastMgr.Close()
		}
		s.mu.Lock()
		sc := s.stopPlaybackLocked()
		s.mu.Unlock()
		stopSidecar(sc)
		s.np.close()
		s.workers.Wait()
		if s.translateMgr != nil {
			s.translateMgr.Close()
		}
		callIf(s.mediaOff)
		s.closeUpdater()
	})
}

func WatchPlaybackRecovery() {
	online := mygo.Network.Status().Online
	mygo.Network.OnChanged(func(status mygo.NetworkStatus) {
		was := online
		online = status.Online
		if online && !was {
			_ = EventPlaybackRecovery.Broadcast("online")
		}
	})
	mygo.Power.OnResume(func() { _ = EventPlaybackRecovery.Broadcast("resume") })
}

func StartNetwork(s *Service) (*network.Session, error) {
	v := s.GetSettings()
	cfg := network.Config{Mode: v.ProxyMode, URL: v.ProxyURL}
	n, err := network.New(cfg)
	if err != nil {
		return nil, err
	}
	s.network, s.networkCfg = n, cfg
	s.dir = directory.New(directory.Options{UserAgent: buildinfo.UserAgent(), Transport: n.Transport})
	s.playlistFetcher = playlist.NewFetcher(n.Transport)
	s.np.httpClient = &http.Client{Transport: n.Transport, Timeout: 10 * time.Second}
	return n, nil
}

func (s *Service) mediaURL(raw string) string { return s.network.ResourceURL(raw) }
func (s *Service) preparePlayInfo(info PlayInfo) PlayInfo {
	info.Station.Favicon = s.mediaURL(info.Station.Favicon)
	if s.network != nil {
		info.NativeCandidates = make([]string, len(info.Candidates))
		for i, raw := range info.Candidates {
			info.NativeCandidates[i] = s.network.StreamURL(raw, info.Station.HLS == 1)
		}
	}
	return info
}
func (s *Service) playbackTarget(sessionID uint64, candidate int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.network == nil || sessionID == 0 || sessionID != s.sessionID || candidate < 0 {
		return ""
	}
	if candidate < len(s.selected.Candidates) {
		return s.selected.Candidates[candidate]
	}
	if candidate != s.episodeRemoteIndex {
		return ""
	}
	if s.transientEpisode != nil {
		return s.transientEpisode.URL
	}
	return s.currentEpisodeMedia.URL
}
func (s *Service) ResolvePlaybackFallback(ctx context.Context, sessionID uint64, candidate int) network.PlaybackFallback {
	raw := s.playbackTarget(sessionID, candidate)
	if raw == "" {
		return network.PlaybackFallback{Kind: "network-error"}
	}
	res := s.network.ResolvePlaybackFallback(ctx, raw)
	if ctx.Err() != nil || s.playbackTarget(sessionID, candidate) != raw {
		return network.PlaybackFallback{Kind: "network-error"}
	}
	return res
}
func (s *Service) PlaybackRelayFailure(sessionID uint64, candidate int, loadID uint64) network.PlaybackFallback {
	if raw := s.playbackTarget(sessionID, candidate); raw != "" {
		return s.network.RelayFailure(raw, sessionID, loadID)
	}
	return network.PlaybackFallback{}
}
func (s *Service) CopyText(text string) error { return mygo.Clipboard.Write(transfer.TextData(text)) }
func (s *Service) OpenHomepage(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("radio:invalidURL")
	}
	return mygo.Shell.OpenExternal(u.String())
}
func (s *Service) SetFullScreen(ctx context.Context, on bool) error {
	if win := mygo.CallerWindow(ctx); win != nil {
		mygo.RunOnMain(func() {
			if !win.IsDestroyed() {
				win.SetFullScreen(on)
			}
		})
	}
	return nil
}
func (s *Service) IsFullScreen(ctx context.Context) bool {
	win := mygo.CallerWindow(ctx)
	return win != nil && !win.IsDestroyed() && win.IsFullScreen()
}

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
		if shouldStartupSync(size, last, s.GetSettings().AutoSyncDays, time.Now()) {
			s.startSync(false, broadcastSyncDone)
		}
	})
}

func (s *Service) Search(ctx context.Context, req store.SearchRequest) (store.SearchResult, error) {
	res, err := s.store.SearchContext(ctx, req)
	for i := range res.Items {
		res.Items[i].Favicon = s.mediaURL(res.Items[i].Favicon)
	}
	return res, err
}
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
func (s *Service) Countries(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.CountriesContext(ctx, prefix, source, 300)
}
func (s *Service) Languages(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.LanguagesContext(ctx, prefix, source, 300)
}
func (s *Service) Tags(ctx context.Context, prefix, source string) ([]store.Facet, error) {
	return s.store.TagsContext(ctx, prefix, source, 300)
}
func (s *Service) setFavorite(uuid string, add bool) error {
	var err error
	if add {
		err = s.store.AddFavorite(uuid)
	} else {
		err = s.store.RemoveFavorite(uuid)
	}
	s.mu.Lock()
	cur := uuid != "" && s.currentUUID == uuid
	s.mu.Unlock()
	if err == nil && cur {
		s.uiChanged()
	}
	return err
}
func (s *Service) AddFavorite(uuid string) error    { return s.setFavorite(uuid, true) }
func (s *Service) RemoveFavorite(uuid string) error { return s.setFavorite(uuid, false) }

func (s *Service) AddCustomStation(name, url, homepage string) (model.Station, error) {
	name, url = strings.TrimSpace(name), strings.TrimSpace(url)
	if name == "" {
		return model.Station{}, errors.New("radio:nameRequired")
	}
	st := model.Station{Name: name, URL: url, Homepage: strings.TrimSpace(homepage)}
	if len(st.StreamCandidates(nil)) == 0 {
		return model.Station{}, errors.New("radio:invalidURL")
	}
	if err := s.store.AddCustomStation(&st); err != nil {
		return model.Station{}, err
	}
	st.TagsList = st.TagList()
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{"added", st.StationUUID})
	return st, nil
}

func (s *Service) RemoveCustomStation(uuid string) error {
	s.lastStationMu.Lock()
	if err := s.store.RemoveCustomStation(uuid); err != nil {
		s.lastStationMu.Unlock()
		return err
	}
	s.mu.Lock()
	cur := s.currentUUID == uuid
	if cur {
		s.currentUUID = ""
		s.selected.Station.StationUUID, s.selected.Station.Custom, s.selected.Station.Favorite = "", false, false
	}
	s.mu.Unlock()
	s.lastStationMu.Unlock()
	if cur {
		s.uiChanged()
	}
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{"removed", uuid})
	return nil
}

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
func (s *Service) PlayStation(uuid string) (PlayInfo, error) {
	info, err := s.selectStation(uuid)
	if err != nil {
		return PlayInfo{}, err
	}
	s.notifyPlaybackChanged()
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
	if !stale {
		if err := s.store.SetMeta("pref_last_station", uuid); err != nil {
			log.Printf("save last station: %v", err)
		}
		_ = s.store.SetMeta("pref_last_media_kind", "radio")
	}
	return info, nil
}

func (s *Service) PlayURL(rawURL string) (PlayInfo, error) {
	rawURL = strings.TrimSpace(rawURL)
	st := model.Station{Name: hostOf(rawURL), URL: rawURL, TagsList: []string{}}
	candidates := st.StreamCandidates(nil)
	if len(candidates) == 0 {
		return PlayInfo{}, errors.New("radio:invalidURL")
	}
	info := PlayInfo{Station: st, Candidates: candidates}
	if err := s.selectPlayback(&info); err != nil {
		return PlayInfo{}, err
	}
	s.notifyPlaybackChanged()
	return s.preparePlayInfo(info), nil
}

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
	if model.ValidUUID(uuid) && s.dir != nil {
		s.runJob(func(ctx context.Context) { s.dir.ReportClickContext(ctx, uuid) })
	}
	return nil
}

func StopPlayback(s *Service) {
	s.mu.Lock()
	prevEpID := s.currentEpisodeID
	sc, sessionID := s.stopPlaybackLocked(), s.sessionID
	s.mu.Unlock()
	s.stopLiveSubtitleBeforeSession(sessionID)
	s.cancelOtherTranslations(sessionID)
	s.clearSleepEnd()
	stopSidecar(sc)
	if prevEpID != "" && s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	s.powerChanged()
	s.uiChanged()
}

func (s *Service) stopPlaybackLocked() *icy.Sidecar {
	if s.currentEpisodeID != "" && s.transientEpisode == nil {
		s.stoppedPodcast = podcastSessionSnapshot{s.sessionID, s.currentEpisodeID, s.currentEpisodeMedia}
	} else if s.currentUUID != "" || s.transientEpisode != nil {
		s.stoppedPodcast = podcastSessionSnapshot{}
	}
	s.sessionID++
	sc := s.detachSidecarLocked()
	s.selected, s.sourceID, s.currentUUID, s.currentEpisodeID = PlayInfo{}, 0, "", ""
	s.currentEpisodeMedia, s.transientEpisode, s.playbackState = model.PodcastEpisodeMedia{}, nil, "idle"
	s.np.clear()
	return sc
}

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
	default:
		prevEpID := s.currentEpisodeID
		sc = s.stopPlaybackLocked()
		nextID := s.sessionID
		s.mu.Unlock()
		s.stopLiveSubtitleBeforeSession(nextID)
		s.cancelActiveTranslation("")
		s.clearSleepEnd()
		stopSidecar(sc)
		if prevEpID != "" && s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
		s.powerChanged()
		s.uiChanged()
		return
	}
	s.mu.Unlock()
	stopSidecar(sc)
	s.notifyPlaybackChanged()
}

func (s *Service) SetVolume(volume int) error {
	clamped := min(100, max(0, volume))
	if s.store != nil {
		if err := s.store.SetMeta("pref_volume", strconv.Itoa(clamped)); err != nil {
			return err
		}
	}
	s.mu.Lock()
	changed := !s.volumeKnown || s.volume != clamped
	s.volume, s.volumeKnown = clamped, true
	s.mu.Unlock()
	if changed {
		s.scheduleVolumeControlStatus()
	}
	return nil
}

func (s *Service) GetStatus() (Status, error) {
	vol := defaultVolume
	if v, ok, err := s.store.GetMeta("pref_volume"); err != nil {
		return Status{}, err
	} else if ok {
		if n, err := strconv.Atoi(v); err == nil {
			vol = min(100, max(0, n))
		}
	}
	s.lastStationMu.Lock()
	lastUUID, _, err1 := s.store.GetMeta("pref_last_station")
	lastEpisodeID, _, err2 := s.store.GetMeta("pref_last_episode")
	lastMediaKind, _, err3 := s.store.GetMeta("pref_last_media_kind")
	s.lastStationMu.Unlock()
	lastSource, _, err4 := s.store.GetMeta("pref_last_source")
	size, err5 := s.store.CatalogSize()
	lastSync, err6 := s.lastSyncTime()
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		return Status{}, err
	}
	var lastSyncAt int64
	if !lastSync.IsZero() {
		lastSyncAt = lastSync.Unix()
	}
	s.mu.Lock()
	syncing := s.syncing
	s.mu.Unlock()
	return Status{
		Volume: vol, LastSource: pick(validSource(lastSource), lastSource, "all"),
		LastStationUUID: lastUUID, LastMediaKind: pick(lastMediaKind == "podcast", "podcast", "radio"),
		LastEpisodeID: lastEpisodeID, PodcastSpeed: s.GetSettings().PodcastSpeed,
		LastSyncAt: lastSyncAt, CatalogSize: size, Syncing: syncing,
	}, nil
}

func (s *Service) SyncNow()               { s.startSync(true, broadcastSyncDone) }
func broadcastSyncDone(result SyncResult) { EventSyncDone.Broadcast(result) }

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
	publish := func(r SyncResult) {
		r.UserRequested = userRequested
		if s.ctx.Err() == nil {
			done(r)
		}
	}
	go func() {
		defer s.workers.Done()
		res := s.sync(s.ctx, publish)
		if res.Error != "" && s.ctx.Err() == nil {
			log.Printf("sync: %s", res.Error)
		}
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
		s.powerChanged()
		publish(res)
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

func (s *Service) selectPlayback(info *PlayInfo) error {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return context.Canceled
	}
	prevEpID := s.currentEpisodeID
	sc := s.detachSidecarLocked()
	s.sessionID++
	info.SessionID = s.sessionID
	s.selected, s.sourceID, s.candidate = *info, 0, -1
	s.currentUUID, s.currentEpisodeID = info.Station.StationUUID, ""
	s.currentEpisodeMedia, s.transientEpisode, s.stoppedPodcast = model.PodcastEpisodeMedia{}, nil, podcastSessionSnapshot{}
	s.playbackState = "connecting"
	s.np.setStation(info.Station.Name, info.Station.Country)
	s.np.setArtURL(info.Station.Favicon)
	s.np.setState(mygo.PlaybackPlaying)
	s.mu.Unlock()
	s.stopLiveSubtitleBeforeSession(info.SessionID)
	s.cancelOtherTranslations(info.SessionID)
	s.clearSleepEnd()
	stopSidecar(sc)
	if prevEpID != "" && s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	return nil
}

func (s *Service) ReportPlaybackSource(sessionID, sourceID uint64, candidate int) {
	s.mu.Lock()
	if s.closing || sessionID == 0 || sessionID != s.sessionID || sourceID <= s.sourceID || candidate < -1 || candidate >= len(s.selected.Candidates) {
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
	return err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
}
func (s *Service) startSidecarLocked() {
	if s.selected.Station.HLS == 1 || isHLSStreamURL(s.selected.Candidates[s.candidate]) {
		return
	}
	s.metaMu.Lock()
	epoch := s.metaEpoch
	s.metaMu.Unlock()
	sessionID, sourceID := s.sessionID, s.sourceID
	tr := netproxy.Transport()
	if s.network != nil {
		tr = s.network.Transport
	}
	s.sidecar = icy.StartWithContext(s.ctx, s.selected.Candidates[s.candidate], buildinfo.UserAgent(), func(m icy.Meta) {
		s.applySidecarMeta(epoch, sessionID, sourceID, m)
	}, tr)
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
	pub := m
	pub.ArtworkURL = s.mediaURL(m.ArtworkURL)
	EventICYMeta.Broadcast(PlaybackMeta{sessionID, sourceID, pub})
	s.np.setMeta(m.Title, m.ArtworkURL)
	s.np.announce()
}

func (s *Service) lastSyncTime() (time.Time, error) {
	v, ok, err := s.store.GetMeta("last_sync")
	if err != nil || !ok {
		return time.Time{}, err
	}
	if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(sec, 0), nil
	}
	return time.Time{}, nil
}
func hostOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	return rawURL
}
func validSource(source string) bool {
	switch source {
	case "all", "favorites", "history", "custom", "subscriptions", "recordings",
		"podcast-subscriptions", "podcast-discover", "podcast-library", "podcast-queue", "podcast-downloads", "podcast-local":
		return true
	}
	return false
}
func (s *Service) SetLastSource(source string) error {
	if !validSource(source) {
		return errors.New("radio:invalidSettings")
	}
	return s.store.SetMeta("pref_last_source", source)
}
func shouldStartupSync(size int, last time.Time, days int, now time.Time) bool {
	return size == 0 || (days > 0 && now.Sub(last) > time.Duration(days)*24*time.Hour)
}
func (s *Service) ClearHistory() error             { _, err := s.deleteHistory(nil); return err }
func (s *Service) RemoveHistory(uuid string) error { _, err := s.deleteHistory(&uuid); return err }
func (s *Service) deleteHistory(uuid *string) (int64, error) {
	n, err := s.store.DeleteHistory(uuid)
	if err == nil && n > 0 {
		EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "history"})
	}
	return n, err
}
