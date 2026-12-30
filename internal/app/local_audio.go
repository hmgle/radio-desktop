package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"
	_ "github.com/egoist/mygo/audio/aac"
	_ "github.com/egoist/mygo/audio/flac"
	_ "github.com/egoist/mygo/audio/mp3"
	_ "github.com/egoist/mygo/audio/mp4"
	_ "github.com/egoist/mygo/audio/vorbis"

	"radio-desktop/internal/icy"
	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/translate"
)

var (
	ErrLocalAudioMissing   = errors.New("radio:localAudioMissing")
	ErrLocalAudioInvalid   = errors.New("radio:localAudioInvalid")
	ErrLocalAudioChanged   = errors.New("radio:localAudioChanged")
	EventLocalAudioChanged = mygo.NewEvent[LocalAudioChangeEvent]("localAudioChanged")
	localAudioFileFilter   = []mygo.FileFilter{{Name: "Audio Files", Extensions: []string{"mp3", "m4a", "mp4", "aac", "wav", "ogg", "oga", "opus", "flac", "webm"}}}
	allowedLocalAudioExts  = map[string]string{
		".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".mp4": "audio/mp4", ".aac": "audio/aac",
		".wav": "audio/wav", ".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg",
		".flac": "audio/flac", ".webm": "audio/webm",
	}
)

type LocalAudioChangeEvent struct {
	Action       string `json:"action"`
	ItemID       string `json:"itemId,omitempty"`
	MediaChanged bool   `json:"mediaChanged,omitempty"`
}

type LocalAudioImportReport struct {
	Items   []model.LocalAudioItem `json:"items"`
	Added   int                    `json:"added"`
	Skipped int                    `json:"skipped"`
	Errors  []string               `json:"errors,omitempty"`
}

type localAudioProbe struct {
	canonPath, fileName, title, mime string
	sizeBytes, mtimeNs, durationMs   int64
	contentInvalid                   bool
}

func probeLocalAudioFile(rawPath string) (localAudioProbe, error) {
	var p localAudioProbe
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return p, ErrLocalAudioInvalid
	}
	canon, err := filepath.EvalSymlinks(rawPath)
	if err != nil {
		if os.IsNotExist(err) {
			return p, ErrLocalAudioMissing
		}
		return p, ErrLocalAudioInvalid
	}
	if canon, err = filepath.Abs(canon); err != nil {
		return p, ErrLocalAudioInvalid
	}
	info, err := os.Stat(canon)
	if err != nil {
		if os.IsNotExist(err) {
			return p, ErrLocalAudioMissing
		}
		return p, ErrLocalAudioInvalid
	}
	if !info.Mode().IsRegular() {
		return p, ErrLocalAudioInvalid
	}
	ext := strings.ToLower(filepath.Ext(canon))
	mime, ok := allowedLocalAudioExts[ext]
	if info.Size() <= 0 || !ok {
		p.contentInvalid = true
		return p, ErrLocalAudioInvalid
	}
	f, err := os.Open(canon)
	if err != nil {
		return p, ErrLocalAudioInvalid
	}
	defer f.Close()
	head := make([]byte, 512)
	n, rerr := f.Read(head)
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return p, ErrLocalAudioInvalid
	}
	head = head[:n]
	isWebM := ext == ".webm" && len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
	if media.LooksLikeErrorMarkup(head) || (!media.LooksLikeAudioHeader(head) && !isWebM) {
		p.contentInvalid = true
		return p, ErrLocalAudioInvalid
	}
	if _, serr := f.Seek(0, io.SeekStart); serr == nil {
		if dec, _, derr := audio.NewDecoder(f); derr == nil && dec.SampleRate() > 0 && dec.Len() > 0 {
			p.durationMs = (dec.Len() * 1000) / int64(dec.SampleRate())
		}
	}
	fileName := filepath.Base(canon)
	title := strings.TrimSpace(strings.TrimSuffix(fileName, filepath.Ext(fileName)))
	if title == "" {
		title = fileName
	}
	p.canonPath, p.fileName, p.title, p.mime, p.sizeBytes, p.mtimeNs = canon, fileName, title, mime, info.Size(), info.ModTime().UnixNano()
	return p, nil
}

func (s *Service) LocalAudioList(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	return s.store.ListLocalAudio(ctx, query, status, sortBy)
}
func (s *Service) LocalAudioImportPaths(paths []string) LocalAudioImportReport {
	return s.importLocalAudioPaths(paths)
}
func (s *Service) LocalAudioImportDialog() (LocalAudioImportReport, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Multiple: true, Filters: localAudioFileFilter})
	if err != nil || len(paths) == 0 {
		return LocalAudioImportReport{Items: []model.LocalAudioItem{}}, err
	}
	return s.importLocalAudioPaths(paths), nil
}

func (s *Service) beginLocalAudioOp(itemID, op string) bool {
	s.localAudioOpMu.Lock()
	defer s.localAudioOpMu.Unlock()
	if s.localAudioBusy == nil {
		s.localAudioBusy = make(map[string]string)
	}
	if _, exists := s.localAudioBusy[itemID]; exists {
		return false
	}
	s.localAudioBusy[itemID] = op
	return true
}

func (s *Service) isLocalAudioBusy(itemID string) (string, bool) {
	s.localAudioOpMu.Lock()
	defer s.localAudioOpMu.Unlock()
	op, ok := s.localAudioBusy[itemID]
	return op, ok
}

func (s *Service) endLocalAudioOp(itemID string) {
	s.localAudioOpMu.Lock()
	delete(s.localAudioBusy, itemID)
	s.localAudioOpMu.Unlock()
}

func (s *Service) localAudioBusyErr(op string) error {
	if op == "removing" {
		return ErrLocalAudioMissing
	}
	return ErrLocalAudioChanged
}

func (s *Service) stopActiveLocalPlayback(itemID string, clearLastEpisode bool) {
	s.podcastProgressMu.Lock()
	s.mu.Lock()
	var sc *icy.Sidecar
	stopped := s.currentEpisodeID == itemID
	if stopped {
		sc = s.stopPlaybackLocked()
	}
	s.mu.Unlock()
	s.podcastProgressMu.Unlock()
	if stopped {
		s.clearSleepEnd()
		stopSidecar(sc)
		s.powerChanged()
		s.uiChanged()
	}
	if clearLastEpisode && s.store != nil {
		s.lastStationMu.Lock()
		if lastEp, ok, err := s.store.GetMeta("pref_last_episode"); err == nil && ok && lastEp == itemID {
			_ = s.store.SetMeta("pref_last_episode", "")
			if lastKind, kindOK, kerr := s.store.GetMeta("pref_last_media_kind"); kerr == nil && kindOK && lastKind == "podcast" {
				_ = s.store.SetMeta("pref_last_media_kind", "radio")
			}
		}
		s.lastStationMu.Unlock()
	}
}

func (s *Service) importLocalAudioPaths(paths []string) LocalAudioImportReport {
	rep := LocalAudioImportReport{Items: make([]model.LocalAudioItem, 0, len(paths))}
	for _, raw := range paths {
		p, err := probeLocalAudioFile(raw)
		if err != nil {
			rep.Skipped++
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		saved, created, err := s.store.InsertOrGetLocalAudio(model.LocalAudioItem{
			FilePath: p.canonPath, FileName: p.fileName, Title: p.title, Mime: p.mime,
			SizeBytes: p.sizeBytes, MtimeNs: p.mtimeNs, DurationMs: p.durationMs,
		})
		if err == nil && !created {
			if saved, _, err = s.refreshLocalAudioFile(saved.ID); err == nil && saved.FilePath != p.canonPath {
				err = ErrLocalAudioChanged
			}
		}
		if err != nil {
			rep.Skipped++
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		if created {
			rep.Added++
		}
		rep.Items = append(rep.Items, saved)
	}
	if len(rep.Items) > 0 && s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "import"})
	}
	return rep
}

func checkLocalAudioFile(item model.LocalAudioItem) error {
	info, err := os.Stat(item.FilePath)
	if err != nil || !info.Mode().IsRegular() {
		return ErrLocalAudioMissing
	}
	if item.SizeBytes != info.Size() || item.MtimeNs != info.ModTime().UnixNano() {
		return ErrLocalAudioChanged
	}
	return nil
}

func (s *Service) validateLocalCaptionMedia(ep model.PodcastEpisode) error {
	if op, busy := s.isLocalAudioBusy(ep.ID); busy {
		return s.localAudioBusyErr(op)
	}
	current, err := s.lookupAudioEpisodeReadOnly(ep.ID)
	if err != nil {
		return err
	}
	if current.Media() != ep.Media() {
		return ErrLocalAudioChanged
	}
	return nil
}

func (s *Service) refreshLocalAudioFile(itemID string) (model.LocalAudioItem, bool, error) {
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return model.LocalAudioItem{}, false, s.localAudioBusyErr(op)
	}
	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return model.LocalAudioItem{}, false, err
	}
	switch checkLocalAudioFile(item) {
	case nil:
		return item, false, nil
	case ErrLocalAudioMissing:
		if s.network != nil {
			s.network.RevokeApprovedLocalFile(item.ID)
		}
		item.Missing = true
		return item, false, ErrLocalAudioMissing
	}
	if !s.beginLocalAudioOp(item.ID, "mutating") {
		return model.LocalAudioItem{}, false, ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(item.ID)
	s.cancelAndWaitTranscription(item.ID)
	return s.updateLocalAudioSource(item.ID, "")
}

func (s *Service) handleLocalAudioChangedDuringASR(itemID string) {
	if s.beginLocalAudioOp(itemID, "mutating") {
		defer s.endLocalAudioOp(itemID)
		_, _, _ = s.updateLocalAudioSource(itemID, "")
	}
}

func (s *Service) updateLocalAudioSource(itemID, newPath string) (model.LocalAudioItem, bool, error) {
	prev, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return model.LocalAudioItem{}, false, err
	}
	action := "relocated"
	if newPath == "" {
		action, newPath = "modified", prev.FilePath
	}
	p, validationErr := probeLocalAudioFile(newPath)
	if validationErr != nil && action == "relocated" {
		return prev, false, validationErr
	}
	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, false)
	changed := (p.contentInvalid && checkLocalAudioFile(prev) == ErrLocalAudioChanged) ||
		(validationErr == nil && (prev.SizeBytes != p.sizeBytes || prev.MtimeNs != p.mtimeNs))
	if changed {
		s.cancelAndWaitTranslationDiscard(itemID)
	} else {
		s.cancelAndWaitTranslation(itemID)
	}
	updated := prev
	if validationErr == nil {
		if updated, err = s.store.UpdateLocalAudioFile(itemID, p.canonPath, p.fileName, p.mime, p.sizeBytes, p.mtimeNs, p.durationMs, changed); err != nil {
			return prev, false, err
		}
	}
	if changed {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
	}
	if s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: action, ItemID: itemID, MediaChanged: changed})
	}
	return updated, changed, validationErr
}

func (s *Service) LocalAudioRelocateDialog(itemID string) (model.LocalAudioItem, error) {
	if !model.IsLocalAudioID(itemID) {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	if _, err := s.store.GetLocalAudio(itemID); err != nil {
		return model.LocalAudioItem{}, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Filters: localAudioFileFilter})
	if err != nil || len(paths) == 0 {
		return model.LocalAudioItem{}, err
	}
	return s.relocateLocalAudioFile(itemID, paths[0])
}

func (s *Service) relocateLocalAudioFile(itemID, newPath string) (model.LocalAudioItem, error) {
	if !s.beginLocalAudioOp(itemID, "mutating") {
		return model.LocalAudioItem{}, ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(itemID)
	if newPath == "" {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	s.cancelAndWaitTranscription(itemID)
	updated, _, err := s.updateLocalAudioSource(itemID, newPath)
	return updated, err
}

func (s *Service) LocalAudioRemove(itemID string) error {
	if !model.IsLocalAudioID(itemID) {
		return ErrLocalAudioInvalid
	}
	if !s.beginLocalAudioOp(itemID, "removing") {
		return ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(itemID)
	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, true)
	s.cancelAndWaitTranscription(itemID)
	s.cancelAndWaitTranslationDiscard(itemID)

	deleted, err := s.store.DeleteLocalAudio(itemID)
	if err != nil {
		return err
	}
	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, true)
	if deleted {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
		if s.ctx.Err() == nil {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "removed", ItemID: itemID, MediaChanged: true})
			_ = EventPodcastChanged.Broadcast("storage")
		}
	}
	return nil
}

func (s *Service) LocalAudioMark(itemID string, played bool) (model.LocalAudioItem, error) {
	if !model.IsLocalAudioID(itemID) {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	item, err := s.store.MarkLocalAudio(itemID, played)
	if err == nil && s.ctx.Err() == nil {
		_ = EventPodcastEpisodesMarked.Broadcast(PodcastEpisodesMarked{EpisodeIDs: []string{itemID}, Played: played})
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "marked", ItemID: itemID})
	}
	return item, err
}

func (s *Service) buildLocalAudioPlayInfoFromItem(item model.LocalAudioItem, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if s.network == nil {
		return PodcastPlayInfo{}, errors.New("network session unavailable")
	}
	playURL, err := s.network.RegisterApprovedLocalFile(item.ID, item.FilePath, item.Mime, item.SizeBytes, item.MtimeNs)
	if err != nil {
		return PodcastPlayInfo{}, ErrLocalAudioMissing
	}
	epDetail := item.ToPodcastEpisodeDetail("Local Audio")
	rate, startMs, prevPos := playbackDefaults(epDetail, model.PodcastShowSettings{}, s.GetSettings(), fromStart, overrideStartMs)
	if dur := epDetail.EffectiveDurationMs(); dur > 0 && startMs >= dur {
		startMs = 0
	}
	return PodcastPlayInfo{Episode: epDetail, PlayURL: playURL, Offline: true, StartMs: startMs, PreviousPositionMs: prevPos, Rate: rate, SkipBack: 15, SkipForward: 15}, nil
}

func (s *Service) LocalAudioGetPlayInfo(itemID string) (PodcastPlayInfo, error) {
	item, _, err := s.refreshLocalAudioFile(itemID)
	if err != nil {
		return PodcastPlayInfo{}, err
	}
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return PodcastPlayInfo{}, s.localAudioBusyErr(op)
	}
	return s.buildLocalAudioPlayInfoFromItem(item, false, nil)
}
func (s *Service) LocalAudioPlay(itemID string, fromStart bool) (PodcastPlayInfo, error) {
	return s.localAudioPlayInternal(itemID, fromStart, nil)
}
func (s *Service) LocalAudioPlayAt(itemID string, startAtMs int64) (PodcastPlayInfo, error) {
	return s.localAudioPlayInternal(itemID, false, &startAtMs)
}

func (s *Service) localAudioPlayInternal(itemID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return PodcastPlayInfo{}, s.localAudioBusyErr(op)
	}
	if _, _, err := s.refreshLocalAudioFile(itemID); err != nil {
		return PodcastPlayInfo{}, err
	}
	return s.startEpisodeSession(fromStart, overrideStartMs, true, func() (PodcastPlayInfo, string, error) {
		if op, busy := s.isLocalAudioBusy(itemID); busy {
			return PodcastPlayInfo{}, "", s.localAudioBusyErr(op)
		}
		item, err := s.store.GetLocalAudio(itemID)
		if err != nil {
			return PodcastPlayInfo{}, "", err
		}
		info, err := s.buildLocalAudioPlayInfoFromItem(item, fromStart, overrideStartMs)
		return info, "", err
	})
}

func (s *Service) verifyLocalAudioForTranscription(itemID string, expected model.LocalAudioItem) error {
	latest, err := s.store.GetLocalAudio(itemID)
	if err != nil || latest.FilePath != expected.FilePath || latest.SizeBytes != expected.SizeBytes || latest.MtimeNs != expected.MtimeNs || checkLocalAudioFile(latest) != nil {
		return podcast.ErrSubtitleChanged
	}
	return nil
}
