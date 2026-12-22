package app

import (
	"context"
	"errors"
	"io"
	"log"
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
	ErrLocalAudioMissing = errors.New("radio:localAudioMissing")
	ErrLocalAudioInvalid = errors.New("radio:localAudioInvalid")
	ErrLocalAudioChanged = errors.New("radio:localAudioChanged")
)

// LocalAudioChangeEvent describes a local audio library change so all windows
// can stop invalidated playback or clear stale UI state for the exact item.
type LocalAudioChangeEvent struct {
	Action       string `json:"action"`
	ItemID       string `json:"itemId,omitempty"`
	MediaChanged bool   `json:"mediaChanged,omitempty"`
}

// EventLocalAudioChanged notifies the frontend when local audio items are
// imported, relocated, marked, updated, or removed.
var EventLocalAudioChanged = mygo.NewEvent[LocalAudioChangeEvent]("localAudioChanged")

// LocalAudioImportReport summarizes a user-initiated local audio file import.
type LocalAudioImportReport struct {
	Items   []model.LocalAudioItem `json:"items"`
	Added   int                    `json:"added"`
	Skipped int                    `json:"skipped"`
	Errors  []string               `json:"errors,omitempty"`
}

var allowedLocalAudioExts = map[string]string{
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".mp4":  "audio/mp4",
	".aac":  "audio/aac",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".oga":  "audio/ogg",
	".opus": "audio/ogg",
	".flac": "audio/flac",
	".webm": "audio/webm",
}

func validateLocalAudioFile(rawPath string) (canonPath, fileName, title, mime string, sizeBytes, mtimeNs, durationMs int64, err error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	canonPath, err = filepath.EvalSymlinks(rawPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", "", "", 0, 0, 0, ErrLocalAudioMissing
		}
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	canonPath, err = filepath.Abs(canonPath)
	if err != nil {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	info, err := os.Stat(canonPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", "", "", 0, 0, 0, ErrLocalAudioMissing
		}
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}

	ext := strings.ToLower(filepath.Ext(canonPath))
	mime, ok := allowedLocalAudioExts[ext]
	if !ok {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}

	// Open strictly read-only to verify audio header and probe duration if supported.
	f, err := os.Open(canonPath)
	if err != nil {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	defer f.Close()

	head := make([]byte, 512)
	n, rerr := f.Read(head)
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	head = head[:n]
	if media.LooksLikeErrorMarkup(head) {
		return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
	}
	if !media.LooksLikeAudioHeader(head) {
		// Allow raw WebM/EBML (0x1A 0x45 0xDF 0xA3) when extension is .webm.
		isEBML := ext == ".webm" && len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
		if !isEBML {
			return "", "", "", "", 0, 0, 0, ErrLocalAudioInvalid
		}
	}

	// Best-effort pure-Go duration probe via mygo/audio; unsupported codecs
	// leave durationMs=0 and rely on WebView observed duration during playback.
	if _, serr := f.Seek(0, io.SeekStart); serr == nil {
		if dec, _, derr := audio.NewDecoder(f); derr == nil {
			if sr := dec.SampleRate(); sr > 0 {
				if frames := dec.Len(); frames > 0 {
					durationMs = (frames * 1000) / int64(sr)
				}
			}
		}
	}

	fileName = filepath.Base(canonPath)
	title = strings.TrimSpace(strings.TrimSuffix(fileName, filepath.Ext(fileName)))
	if title == "" {
		title = fileName
	}
	return canonPath, fileName, title, mime, info.Size(), info.ModTime().UnixNano(), durationMs, nil
}

// LocalAudioList returns user-imported local audio items filtered by query, status, and sort.
func (s *Service) LocalAudioList(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	return s.store.ListLocalAudio(ctx, query, status, sortBy)
}

// LocalAudioImportDialog opens a native multi-file picker to import local audio files.
func (s *Service) LocalAudioImportDialog() (LocalAudioImportReport, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Multiple: true,
		Filters: []mygo.FileFilter{
			{
				Name:       "Audio Files",
				Extensions: []string{"mp3", "m4a", "mp4", "aac", "wav", "ogg", "oga", "opus", "flac", "webm"},
			},
		},
	})
	if err != nil || len(paths) == 0 {
		return LocalAudioImportReport{Items: []model.LocalAudioItem{}}, err
	}
	return s.importLocalAudioPaths(paths), nil
}

// LocalAudioImportPaths imports audio files explicitly selected/dropped in the desktop GUI.
// Never exposed to CLI/MCP control surfaces.
func (s *Service) LocalAudioImportPaths(paths []string) LocalAudioImportReport {
	return s.importLocalAudioPaths(paths)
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
	if s.localAudioBusy == nil {
		return "", false
	}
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
	stopped := false
	if s.currentEpisodeID == itemID {
		sc = s.stopPlaybackLocked()
		stopped = true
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
	var modifiedIDs []string
	for _, raw := range paths {
		canon, fileName, title, mime, sizeBytes, mtimeNs, durMs, err := validateLocalAudioFile(raw)
		if err != nil {
			rep.Skipped++
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		saved, created, mediaChanged, err := s.store.UpsertLocalAudio(model.LocalAudioItem{
			FilePath:   canon,
			FileName:   fileName,
			Title:      title,
			Mime:       mime,
			SizeBytes:  sizeBytes,
			MtimeNs:    mtimeNs,
			DurationMs: durMs,
		})
		if err != nil {
			rep.Skipped++
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		if created {
			rep.Added++
		}
		if mediaChanged {
			// Same path was replaced with different content on disk: stop any
			// active workers/playback for this item, revoke old loopback token,
			// and remove stale transcript/translation caches.
			marked := s.beginLocalAudioOp(saved.ID, "mutating")
			if s.network != nil {
				s.network.RevokeApprovedLocalFile(saved.ID)
			}
			s.stopActiveLocalPlayback(saved.ID, false)
			s.cancelAndWaitTranscription(saved.ID)
			s.cancelAndWaitTranslationDiscard(saved.ID)
			_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), saved.ID)
			_ = translate.RemoveItemCaches(s.podcastDataDir(), saved.ID)
			if marked {
				s.endLocalAudioOp(saved.ID)
			}
			modifiedIDs = append(modifiedIDs, saved.ID)
		}
		rep.Items = append(rep.Items, saved)
	}
	if s.ctx.Err() == nil {
		for _, id := range modifiedIDs {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
				Action:       "modified",
				ItemID:       id,
				MediaChanged: true,
			})
		}
		if len(rep.Items) > 0 {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "import"})
		}
	}
	return rep
}

// refreshLocalAudioFile re-verifies the approved original audio file on disk.
// If the file moved/vanished, returns ErrLocalAudioMissing.
// If the file changed size or mtime in place, revokes old tokens, updates the
// DB record (invalidating stale ASR/translation caches via Media()), and returns
// the refreshed item plus changed=true.
func (s *Service) refreshLocalAudioFile(itemID string) (model.LocalAudioItem, bool, error) {
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return model.LocalAudioItem{}, false, s.localAudioBusyErr(op)
	}
	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return model.LocalAudioItem{}, false, err
	}
	info, statErr := os.Stat(item.FilePath)
	if statErr != nil || !info.Mode().IsRegular() {
		if s.network != nil {
			s.network.RevokeApprovedLocalFile(item.ID)
		}
		item.Missing = true
		return item, false, ErrLocalAudioMissing
	}
	if info.Size() == item.SizeBytes && info.ModTime().UnixNano() == item.MtimeNs {
		return item, false, nil
	}
	if !s.beginLocalAudioOp(item.ID, "mutating") {
		if op, busy := s.isLocalAudioBusy(item.ID); busy {
			return model.LocalAudioItem{}, false, s.localAudioBusyErr(op)
		}
		return model.LocalAudioItem{}, false, ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(item.ID)

	// File was modified/replaced externally: stop active playback/workers, revalidate as audio, and invalidate old tokens & caches.
	if s.network != nil {
		s.network.RevokeApprovedLocalFile(item.ID)
	}
	s.stopActiveLocalPlayback(item.ID, false)
	s.cancelAndWaitTranscription(item.ID)
	s.cancelAndWaitTranslationDiscard(item.ID)
	canon, fileName, _, mime, sizeBytes, mtimeNs, durMs, verr := validateLocalAudioFile(item.FilePath)
	if verr != nil {
		return item, false, verr
	}
	updated, uerr := s.store.UpdateLocalAudioFile(item.ID, canon, fileName, mime, sizeBytes, mtimeNs, durMs, true)
	if uerr != nil {
		return item, false, uerr
	}
	_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), item.ID)
	_ = translate.RemoveItemCaches(s.podcastDataDir(), item.ID)
	if s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
			Action:       "modified",
			ItemID:       item.ID,
			MediaChanged: true,
		})
	}
	return updated, true, nil
}

// handleLocalAudioChangedDuringASR runs on the ASR goroutine itself when a
// local file vanishes or changes mid-transcription. It never calls
// cancelAndWaitTranscription (avoiding self-deadlock on its own doneCh),
// immediately stops stale playback and translation, clears stale caches, and
// refreshes the DB record if the replacement file is still valid audio.
func (s *Service) handleLocalAudioChangedDuringASR(itemID string) {
	if _, busy := s.isLocalAudioBusy(itemID); busy {
		return
	}
	if !s.beginLocalAudioOp(itemID, "mutating") {
		return
	}
	defer s.endLocalAudioOp(itemID)

	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, false)
	s.cancelAndWaitTranslationDiscard(itemID)
	_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
	_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)

	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return
	}
	if canon, fileName, _, mime, sizeBytes, mtimeNs, durMs, verr := validateLocalAudioFile(item.FilePath); verr == nil {
		_, _ = s.store.UpdateLocalAudioFile(item.ID, canon, fileName, mime, sizeBytes, mtimeNs, durMs, true)
	}
	if s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
			Action:       "modified",
			ItemID:       itemID,
			MediaChanged: true,
		})
	}
}

// LocalAudioRelocateDialog lets the user pick the new path for a missing or moved
// local audio item. Preserves progress and bookmarks; invalidates old tokens and
// stale transcript/translation caches when file size or mtime changed.
func (s *Service) LocalAudioRelocateDialog(itemID string) (model.LocalAudioItem, error) {
	if !model.IsLocalAudioID(itemID) {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	if _, err := s.store.GetLocalAudio(itemID); err != nil {
		return model.LocalAudioItem{}, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Filters: []mygo.FileFilter{
			{
				Name:       "Audio Files",
				Extensions: []string{"mp3", "m4a", "mp4", "aac", "wav", "ogg", "oga", "opus", "flac", "webm"},
			},
		},
	})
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

	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, false)
	s.cancelAndWaitTranscription(itemID)

	prev, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return model.LocalAudioItem{}, err
	}
	canon, fileName, _, mime, sizeBytes, mtimeNs, durMs, err := validateLocalAudioFile(newPath)
	if err != nil {
		return model.LocalAudioItem{}, err
	}
	sameMedia := prev.SizeBytes == sizeBytes && prev.MtimeNs == mtimeNs
	if sameMedia {
		s.cancelAndWaitTranslation(itemID)
	} else {
		s.cancelAndWaitTranslationDiscard(itemID)
	}
	updated, err := s.store.UpdateLocalAudioFile(itemID, canon, fileName, mime, sizeBytes, mtimeNs, durMs, !sameMedia)
	if err != nil {
		return model.LocalAudioItem{}, err
	}
	s.stopActiveLocalPlayback(itemID, false)
	if !sameMedia {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
	}
	if s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
			Action:       "relocated",
			ItemID:       itemID,
			MediaChanged: !sameMedia,
		})
	}
	return updated, nil
}

// LocalAudioRemove removes a local audio item from the app library along with
// its managed progress, bookmarks, and cached captions/translations.
// Stops active playback and synchronously cancels active ASR/translation workers
// so no background task can recreate caches after deletion.
// NEVER deletes or modifies the user's original audio file on disk.
func (s *Service) LocalAudioRemove(itemID string) error {
	if !model.IsLocalAudioID(itemID) {
		return ErrLocalAudioInvalid
	}
	if !s.beginLocalAudioOp(itemID, "removing") {
		return ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(itemID)

	// Stop active playback and revoke loopback token first so WebView cannot
	// fetch further bytes or commit late progress.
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
	// Re-sweep active playback and pref_last_episode after DB deletion while
	// localAudioBusy still blocks new starts, eliminating any race window.
	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, true)
	if deleted {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
		if s.ctx.Err() == nil {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
				Action:       "removed",
				ItemID:       itemID,
				MediaChanged: true,
			})
			_ = EventPodcastChanged.Broadcast("storage")
		}
	}
	return nil
}

// LocalAudioMark marks a local audio item played or unplayed.
func (s *Service) LocalAudioMark(itemID string, played bool) (model.LocalAudioItem, error) {
	if !model.IsLocalAudioID(itemID) {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	item, err := s.store.MarkLocalAudio(itemID, played)
	if err != nil {
		return model.LocalAudioItem{}, err
	}
	if s.ctx.Err() == nil {
		_ = EventPodcastEpisodesMarked.Broadcast(PodcastEpisodesMarked{EpisodeIDs: []string{itemID}, Played: played})
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "marked", ItemID: itemID})
	}
	return item, nil
}

func (s *Service) buildLocalAudioPlayInfoFromItem(item model.LocalAudioItem, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if s.network == nil {
		return PodcastPlayInfo{}, errors.New("network session unavailable")
	}
	playURL, err := s.network.RegisterApprovedLocalFile(item.ID, item.FilePath, item.Mime, item.SizeBytes, item.MtimeNs)
	if err != nil {
		return PodcastPlayInfo{}, ErrLocalAudioMissing
	}
	global := s.GetSettings()
	epDetail := item.ToPodcastEpisodeDetail("Local Audio")
	rate, startMs, prevPos := playbackDefaults(epDetail, model.PodcastShowSettings{}, global, fromStart, overrideStartMs)
	if dur := epDetail.EffectiveDurationMs(); dur > 0 && startMs >= dur {
		startMs = 0
	}
	return PodcastPlayInfo{
		Episode:            epDetail,
		ShowSettings:       model.PodcastShowSettings{},
		PlayURL:            playURL,
		Offline:            true,
		StartMs:            startMs,
		PreviousPositionMs: prevPos,
		Rate:               rate,
		SkipBack:           15,
		SkipForward:        15,
	}, nil
}

func (s *Service) buildLocalAudioPlayInfo(itemID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	item, _, err := s.refreshLocalAudioFile(itemID)
	if err != nil {
		return PodcastPlayInfo{}, err
	}
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return PodcastPlayInfo{}, s.localAudioBusyErr(op)
	}
	return s.buildLocalAudioPlayInfoFromItem(item, fromStart, overrideStartMs)
}

// LocalAudioGetPlayInfo prepares playback metadata for a local audio item without starting playback.
func (s *Service) LocalAudioGetPlayInfo(itemID string) (PodcastPlayInfo, error) {
	return s.buildLocalAudioPlayInfo(itemID, false, nil)
}

// LocalAudioPlay activates a local audio playback session reusing the shared podcast player pipeline.
func (s *Service) LocalAudioPlay(itemID string, fromStart bool) (PodcastPlayInfo, error) {
	return s.localAudioPlayInternal(itemID, fromStart, nil)
}

// LocalAudioPlayAt starts a local audio item at an explicit timestamp.
func (s *Service) LocalAudioPlayAt(itemID string, startAtMs int64) (PodcastPlayInfo, error) {
	return s.localAudioPlayInternal(itemID, false, &startAtMs)
}

func (s *Service) localAudioPlayInternal(itemID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		return PodcastPlayInfo{}, s.localAudioBusyErr(op)
	}
	if activeTr := s.ensureTranslation().activeEpisodeID(); activeTr != "" && activeTr != itemID {
		s.cancelActiveTranslation(activeTr)
	}
	// Refresh/validate on disk BEFORE acquiring podcastProgressMu so an
	// externally modified file can safely stop playback and drain workers
	// without deadlocking on podcastProgressMu.
	if _, _, err := s.refreshLocalAudioFile(itemID); err != nil {
		return PodcastPlayInfo{}, err
	}

	s.podcastProgressMu.Lock()
	if op, busy := s.isLocalAudioBusy(itemID); busy {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, s.localAudioBusyErr(op)
	}
	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, err
	}
	info, err := s.buildLocalAudioPlayInfoFromItem(item, fromStart, overrideStartMs)
	if err != nil {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, err
	}
	announce, err := s.activatePodcastSession(&info, "", nil)
	if err != nil {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, err
	}
	wasCompleted := info.Episode.Completed
	if fromStart || overrideStartMs != nil || wasCompleted {
		if err := s.store.ResetPodcastProgress(info.Episode.ID, info.Episode.Media(), info.StartMs); err != nil {
			log.Printf("local audio reset progress: %v", err)
		} else {
			info.Episode.PositionMs = info.StartMs
			info.Episode.Completed = false
		}
	}
	s.podcastProgressMu.Unlock()

	announce()
	if wasCompleted && !info.Episode.Completed {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "progress", ItemID: info.Episode.ID})
	}
	s.saveLastEpisode(info.SessionID, info.Episode.ID)
	return info, nil
}

// verifyLocalAudioForTranscription verifies the original file matches the stored
// fingerprint before and during progressive ASR so moved/replaced files abort cleanly.
func (s *Service) verifyLocalAudioForTranscription(itemID string, expected model.LocalAudioItem) error {
	latest, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return podcast.ErrSubtitleChanged
	}
	if latest.FilePath != expected.FilePath || latest.SizeBytes != expected.SizeBytes || latest.MtimeNs != expected.MtimeNs {
		return podcast.ErrSubtitleChanged
	}
	info, err := os.Stat(latest.FilePath)
	if err != nil || !info.Mode().IsRegular() {
		return podcast.ErrSubtitleChanged
	}
	if info.Size() != expected.SizeBytes || info.ModTime().UnixNano() != expected.MtimeNs {
		return podcast.ErrSubtitleChanged
	}
	return nil
}
