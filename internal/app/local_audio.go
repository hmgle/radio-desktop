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
	canonPath, fileName, title, mime, sizeBytes, mtimeNs, durationMs, _, err = probeLocalAudioFile(rawPath)
	return canonPath, fileName, title, mime, sizeBytes, mtimeNs, durationMs, err
}

// probeLocalAudioFile validates a local audio file read-only. contentInvalid is
// true ONLY when the path was accessible on disk (stat/open/read succeeded) and
// its content/type is confirmed invalid audio — never for OS access/permission/
// transient IO errors.
func probeLocalAudioFile(rawPath string) (canonPath, fileName, title, mime string, sizeBytes, mtimeNs, durationMs int64, contentInvalid bool, err error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	canonPath, err = filepath.EvalSymlinks(rawPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", "", "", 0, 0, 0, false, ErrLocalAudioMissing
		}
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	canonPath, err = filepath.Abs(canonPath)
	if err != nil {
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	info, err := os.Stat(canonPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", "", "", 0, 0, 0, false, ErrLocalAudioMissing
		}
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	if !info.Mode().IsRegular() {
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	if info.Size() <= 0 {
		return "", "", "", "", 0, 0, 0, true, ErrLocalAudioInvalid
	}

	ext := strings.ToLower(filepath.Ext(canonPath))
	mime, ok := allowedLocalAudioExts[ext]
	if !ok {
		return "", "", "", "", 0, 0, 0, true, ErrLocalAudioInvalid
	}

	// Open strictly read-only to verify audio header and probe duration if supported.
	f, err := os.Open(canonPath)
	if err != nil {
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	defer f.Close()

	head := make([]byte, 512)
	n, rerr := f.Read(head)
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return "", "", "", "", 0, 0, 0, false, ErrLocalAudioInvalid
	}
	head = head[:n]
	if media.LooksLikeErrorMarkup(head) {
		return "", "", "", "", 0, 0, 0, true, ErrLocalAudioInvalid
	}
	if !media.LooksLikeAudioHeader(head) {
		// Allow raw WebM/EBML (0x1A 0x45 0xDF 0xA3) when extension is .webm.
		isEBML := ext == ".webm" && len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
		if !isEBML {
			return "", "", "", "", 0, 0, 0, true, ErrLocalAudioInvalid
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
	return canonPath, fileName, title, mime, info.Size(), info.ModTime().UnixNano(), durationMs, false, nil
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
	for _, raw := range paths {
		canon, fileName, title, mime, sizeBytes, mtimeNs, durMs, err := validateLocalAudioFile(raw)
		if err != nil {
			rep.Skipped++
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		saved, created, err := s.store.InsertOrGetLocalAudio(model.LocalAudioItem{
			FilePath:   canon,
			FileName:   fileName,
			Title:      title,
			Mime:       mime,
			SizeBytes:  sizeBytes,
			MtimeNs:    mtimeNs,
			DurationMs: durMs,
		})
		if err == nil && !created {
			// Reuse the same reservation and cleanup as playback after an
			// external change. A concurrent relocation may have moved this ID.
			saved, _, err = s.refreshLocalAudioFile(saved.ID)
			if err == nil && saved.FilePath != canon {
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

// checkLocalAudioFile compares the disk fingerprint without changing playback,
// the store, or caches. A missing path alone cannot prove a replacement.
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

// validateLocalCaptionMedia rechecks the source after a slow caption operation.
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

// ASR teardown already owns the transcription slot. Never wait for it here.
func (s *Service) handleLocalAudioChangedDuringASR(itemID string) {
	if !s.beginLocalAudioOp(itemID, "mutating") {
		return
	}
	defer s.endLocalAudioOp(itemID)
	_, _, _ = s.updateLocalAudioSource(itemID, "")
}

// updateLocalAudioSource runs under the item's mutation reservation. An empty
// path means recheck the current file after a change detected on disk.
func (s *Service) updateLocalAudioSource(itemID, newPath string) (model.LocalAudioItem, bool, error) {
	prev, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return model.LocalAudioItem{}, false, err
	}
	action := "relocated"
	if newPath == "" {
		action = "modified"
		newPath = prev.FilePath
	}
	canon, fileName, _, mime, sizeBytes, mtimeNs, durMs, contentInvalid, validationErr := probeLocalAudioFile(newPath)
	if validationErr != nil && action == "relocated" {
		return prev, false, validationErr
	}

	if s.network != nil {
		s.network.RevokeApprovedLocalFile(itemID)
	}
	s.stopActiveLocalPlayback(itemID, false)
	// Missing, permission-denied, or transient IO failures cannot prove the
	// underlying audio was replaced, so preserve caches for later recovery or
	// relocation. Only confirmed content invalidation on a modified disk file
	// or a different valid audio fingerprint invalidates caches.
	corruptedInPlace := contentInvalid && checkLocalAudioFile(prev) == ErrLocalAudioChanged
	changed := corruptedInPlace || (validationErr == nil && (prev.SizeBytes != sizeBytes || prev.MtimeNs != mtimeNs))
	if changed {
		s.cancelAndWaitTranslationDiscard(itemID)
	} else {
		s.cancelAndWaitTranslation(itemID)
	}

	updated := prev
	if validationErr == nil {
		updated, err = s.store.UpdateLocalAudioFile(itemID, canon, fileName, mime, sizeBytes, mtimeNs, durMs, changed)
		if err != nil {
			return prev, false, err
		}
	}
	if changed {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
	}
	if s.ctx.Err() == nil {
		_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{
			Action: action, ItemID: itemID, MediaChanged: changed,
		})
	}
	return updated, changed, validationErr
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

	if newPath == "" {
		return model.LocalAudioItem{}, ErrLocalAudioInvalid
	}
	s.cancelAndWaitTranscription(itemID)
	updated, _, err := s.updateLocalAudioSource(itemID, newPath)
	return updated, err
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
	if checkLocalAudioFile(latest) != nil {
		return podcast.ErrSubtitleChanged
	}
	return nil
}
