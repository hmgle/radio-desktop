package podcast

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
)

const (
	minFreeDiskBytes   = 200 << 20
	maxDownloadRetries = 3
	uiProgressInterval = 400 * time.Millisecond
	dbProgressInterval = 2500 * time.Millisecond
)

var (
	ErrInsufficientSpace    = errors.New("radio:podcastInsufficientSpace")
	ErrStorageLimitExceeded = errors.New("radio:podcastStorageLimitExceeded")
	ErrInvalidAudio         = errors.New("radio:podcastInvalidAudio")
	retryBackoffs           = []time.Duration{5 * time.Second, 30 * time.Second, 120 * time.Second}
)

// DownloadProgressEvent is emitted to the frontend during download state/byte updates.
type DownloadProgressEvent struct {
	EpisodeID      string `json:"episodeId"`
	State          string `json:"state"`
	Bytes          int64  `json:"bytes"`
	TotalBytes     int64  `json:"totalBytes"`
	BytesPerSecond int64  `json:"bytesPerSecond"`
	Error          string `json:"error,omitempty"`
}

// DownloadPath returns the managed destination path for an episode download.
func DownloadPath(downloadDir, episodeID string) string {
	return filepath.Join(downloadDir, sanitizeFileSegment(episodeID)+".audio")
}

func stagingPath(downloadDir, episodeID string) string {
	return filepath.Join(downloadDir, ".staging", sanitizeFileSegment(episodeID)+".part")
}

func sanitizeFileSegment(id string) string {
	var b strings.Builder
	b.Grow(len(id))
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "episode"
	}
	return b.String()
}

func isStrongETag(etag string) bool {
	etag = strings.TrimSpace(etag)
	return etag != "" && !strings.HasPrefix(etag, "W/")
}

func validateDownloadedAudio(path string, expectedSize int64, contentType string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() == 0 || (expectedSize > 0 && info.Size() != expectedSize) {
		return ErrInvalidAudio
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var buf [512]byte
	n, err := f.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	head := buf[:n]
	if media.LooksLikeErrorMarkup(head) {
		return ErrInvalidAudio
	}
	if media.LooksLikeAudioHeader(head) {
		return nil
	}
	ctRaw, _, _ := strings.Cut(contentType, ";")
	ct := strings.ToLower(strings.TrimSpace(ctRaw))
	if strings.HasPrefix(ct, "audio/") || ct == "application/ogg" || ct == "application/octet-stream" || ct == "binary/octet-stream" || ct == "" {
		if trimmed := bytes.TrimSpace(head); !bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
			return nil
		}
	}
	return ErrInvalidAudio
}

func (m *Manager) removePartIfOwned(dl model.PodcastDownload, partPath string) {
	m.dlStateMu.Lock()
	if m.isDownloadingOwnerLocked(dl.EpisodeID, dl.Generation) {
		_ = os.Remove(partPath)
	}
	m.dlStateMu.Unlock()
}

func hasFreeSpace(dlDir string, needBytes int64) bool {
	avail, err := media.AvailableDiskSpace(dlDir)
	return err != nil || avail >= minFreeDiskBytes+uint64(max(int64(0), needBytes))
}

func (m *Manager) downloadOne(ctx context.Context, claimed model.PodcastDownload) error {
	defer m.releaseDownloadBudget(claimed.EpisodeID)

	epDetail, err := m.store.GetPodcastEpisode(claimed.EpisodeID)
	if err != nil {
		return m.failDownload(claimed, err.Error(), false, 0)
	}
	ep := epDetail.PodcastEpisode
	u, err := ValidateURL(ep.URL, nil)
	if err != nil {
		return m.failDownload(claimed, ErrInvalidURL.Error(), false, 0)
	}

	dlDir := m.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
		return m.failDownload(claimed, err.Error(), false, 0)
	}
	canon := newDirCanon(dlDir)
	finalPath, partPath := DownloadPath(dlDir, ep.ID), stagingPath(dlDir, ep.ID)

	dl := claimed
	var staleOldPaths []string
	if claimed.Path != "" {
		cPaths, pPaths := downloadFilePathsCanon(canon, claimed)
		curComplete, curPartial := filepath.Clean(finalPath), filepath.Clean(partPath)
		for _, p := range append(cPaths, pPaths...) {
			if p != curComplete && p != curPartial {
				staleOldPaths = append(staleOldPaths, p)
			}
		}
	}

	if dl.MatchesMedia(ep) {
		m.dlStateMu.Lock()
		reused, canceled := false, false
		if !m.isDownloadingOwnerLocked(dl.EpisodeID, dl.Generation) || ctx.Err() != nil {
			canceled = true
		} else if info, statErr := os.Stat(finalPath); statErr == nil && !info.IsDir() && info.Size() > 0 && dl.Bytes == info.Size() {
			if _, _, rmErr := removeFilesStrict(staleOldPaths); rmErr == nil {
				done := dl
				done.Path, done.State, done.BytesPerSecond, done.Error = finalPath, model.DownloadComplete, 0, ""
				if ok, uerr := m.store.UpdatePodcastDownloadCAS(done); uerr == nil && ok {
					_ = os.Remove(partPath)
					dl, reused = done, true
				}
			}
		}
		m.dlStateMu.Unlock()
		if canceled {
			return context.Canceled
		}
		if reused {
			m.emitProgress(dl)
			m.emitChanged("downloads")
			return nil
		}
	}

	var offset int64
	if dl.MatchesMedia(ep) && (isStrongETag(dl.ETag) || dl.Modified != "") {
		if info, statErr := os.Stat(partPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
			offset = info.Size()
		}
	}
	if !hasFreeSpace(dlDir, ep.Bytes-offset) {
		return m.failDownload(dl, ErrInsufficientSpace.Error(), false, 0)
	}

	dlClient := &http.Client{Transport: m.client.transport, CheckRedirect: safeRedirectPolicy}
	doRequest := func(rangeOffset int64) (*http.Response, error) {
		req, err := newPodcastRequest(ctx, u.String())
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept-Encoding", "identity")
		if rangeOffset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeOffset))
			if isStrongETag(dl.ETag) {
				req.Header.Set("If-Range", dl.ETag)
			} else if dl.Modified != "" {
				req.Header.Set("If-Range", dl.Modified)
			}
		}
		return dlClient.Do(req)
	}

	resp, err := doRequest(offset)
	if err == nil && offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		offset, dl.Bytes, dl.ETag, dl.Modified = 0, 0, "", ""
		resp, err = doRequest(0)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.failDownload(dl, err.Error(), true, 0)
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 599) {
		return m.failDownload(dl, fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), true, time.Duration(parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 0))*time.Second)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return m.failDownload(dl, fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), false, 0)
	}

	resuming := resp.StatusCode == http.StatusPartialContent
	var totalBytes, knownContentLength int64
	if resuming {
		cr, ok := media.ParseContentRange(resp.Header.Get("Content-Range"))
		if !ok || cr.Start != offset || cr.Total <= 0 || cr.End != cr.Total-1 ||
			(resp.ContentLength >= 0 && resp.ContentLength != cr.End-cr.Start+1) {
			return m.failDownload(dl, ErrInvalidAudio.Error(), false, 0)
		}
		totalBytes, knownContentLength = cr.Total, cr.Total
	} else {
		offset = 0
		if resp.ContentLength > 0 {
			totalBytes, knownContentLength = resp.ContentLength, resp.ContentLength
		}
	}
	if totalBytes == 0 && ep.Bytes > 0 {
		totalBytes = ep.Bytes
	}
	if totalBytes > offset && !hasFreeSpace(dlDir, totalBytes-offset) {
		return m.failDownload(dl, ErrInsufficientSpace.Error(), false, 0)
	}

	var reservedBudget, reservedCap int64
	var reservedEpoch uint64
	ensureBudget := func(wantMin, ideal int64, removePartOnFail bool) error {
		granted, gCap, gEpoch, berr := m.ensureDownloadBudget(ctx, ep.ID, dl.Generation, wantMin, ideal)
		if berr != nil {
			if errors.Is(berr, context.Canceled) {
				return context.Canceled
			}
			if removePartOnFail {
				m.removePartIfOwned(dl, partPath)
				dl.Bytes = 0
			}
			return m.failDownload(dl, berr.Error(), false, 0)
		}
		reservedBudget, reservedCap, reservedEpoch = granted, gCap, gEpoch
		return nil
	}
	if knownContentLength > 0 && m.maxStorageBytes() > 0 {
		if err := ensureBudget(knownContentLength, knownContentLength, false); err != nil {
			return err
		}
	}

	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if resuming && offset > 0 {
		flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	nextDL := dl
	nextDL.Path, nextDL.URL, nextDL.Media = finalPath, ep.URL, ep.Media()
	nextDL.Bytes, nextDL.TotalBytes = offset, totalBytes
	nextDL.ETag, nextDL.Modified = strings.TrimSpace(resp.Header.Get("ETag")), strings.TrimSpace(resp.Header.Get("Last-Modified"))

	m.dlStateMu.Lock()
	if !m.isDownloadingOwnerLocked(dl.EpisodeID, dl.Generation) {
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	if len(staleOldPaths) > 0 {
		if _, _, rmErr := removeFilesStrict(staleOldPaths); rmErr != nil {
			m.dlStateMu.Unlock()
			return m.failDownload(dl, rmErr.Error(), false, 0)
		}
	}
	partFile, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		m.dlStateMu.Unlock()
		return m.failDownload(dl, err.Error(), false, 0)
	}
	if ok, uerr := m.store.UpdatePodcastDownloadCAS(nextDL); uerr != nil || !ok {
		partFile.Close()
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	dl = nextDL
	m.dlStateMu.Unlock()
	m.emitProgress(dl)

	buf := make([]byte, 32<<10)
	written, lastBytes := offset, offset
	lastTick := time.Now()
	lastDBPersist := lastTick
	var readErr error

	for {
		if ctx.Err() != nil {
			partFile.Close()
			return ctx.Err()
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if ctx.Err() != nil {
				partFile.Close()
				return ctx.Err()
			}
			if curCap := m.maxStorageBytes(); curCap > 0 {
				wantMin := max(written+int64(n), knownContentLength)
				if wantMin > reservedBudget || curCap != reservedCap || m.currentBudgetEpoch() != reservedEpoch {
					ideal := wantMin
					if knownContentLength == 0 {
						ideal += downloadBudgetLeaseStep
					}
					if err := ensureBudget(wantMin, ideal, true); err != nil {
						partFile.Close()
						return err
					}
				}
			}
			if _, werr := partFile.Write(buf[:n]); werr != nil {
				partFile.Close()
				return m.failDownload(dl, werr.Error(), false, 0)
			}
			written += int64(n)
			now := time.Now()
			if elapsed := now.Sub(lastTick); elapsed >= uiProgressInterval {
				dl.Bytes = written
				dl.BytesPerSecond = max(int64(0), int64(float64(written-lastBytes)/elapsed.Seconds()))
				if now.Sub(lastDBPersist) >= dbProgressInterval {
					if ok, uerr := m.store.UpdatePodcastDownloadCAS(dl); uerr != nil || !ok {
						partFile.Close()
						return context.Canceled
					}
					lastDBPersist = now
				}
				m.emitProgress(dl)
				lastTick, lastBytes = now, written
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				readErr = rerr
			}
			break
		}
	}

	if err := partFile.Sync(); err != nil {
		partFile.Close()
		return m.failDownload(dl, err.Error(), false, 0)
	}
	if err := partFile.Close(); err != nil {
		return m.failDownload(dl, err.Error(), false, 0)
	}
	if readErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dl.Bytes, dl.BytesPerSecond = written, 0
		return m.failDownload(dl, readErr.Error(), true, 0)
	}

	expectedSize := int64(0)
	if resuming {
		expectedSize = totalBytes
	} else if resp.ContentLength > 0 {
		expectedSize = resp.ContentLength
	}
	if err := validateDownloadedAudio(partPath, expectedSize, resp.Header.Get("Content-Type")); err != nil {
		m.removePartIfOwned(dl, partPath)
		return m.failDownload(dl, err.Error(), false, 0)
	}
	if curCap := m.maxStorageBytes(); curCap > 0 && (written > reservedBudget || curCap != reservedCap || m.currentBudgetEpoch() != reservedEpoch) {
		if err := ensureBudget(written, written, true); err != nil {
			return err
		}
	}

	dl.State, dl.Bytes, dl.TotalBytes = model.DownloadComplete, written, max(dl.TotalBytes, written)
	dl.BytesPerSecond, dl.Error, dl.Retries, dl.RetryAt = 0, "", 0, ""

	m.dlStateMu.Lock()
	if !m.isDownloadingOwnerLocked(dl.EpisodeID, dl.Generation) {
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		m.dlStateMu.Unlock()
		return m.failDownload(dl, err.Error(), false, 0)
	}
	if ok, uerr := m.store.UpdatePodcastDownloadCAS(dl); uerr != nil || !ok {
		if os.Rename(finalPath, partPath) != nil {
			_ = os.Remove(finalPath)
		}
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	m.dlStateMu.Unlock()

	m.releaseDownloadBudget(ep.ID)
	m.emitProgress(dl)
	m.emitChanged("downloads")
	m.enforceStorageLimitIdle()
	return nil
}

func (m *Manager) failDownload(dl model.PodcastDownload, errMsg string, transient bool, retryAfter time.Duration) error {
	dl.BytesPerSecond, dl.Error = 0, errMsg
	if transient && dl.Retries < maxDownloadRetries {
		delay := max(retryBackoffs[min(dl.Retries, len(retryBackoffs)-1)], retryAfter)
		dl.Retries++
		dl.State = model.DownloadQueued
		dl.RetryAt = time.Now().UTC().Add(delay).Format(time.RFC3339Nano)
	} else {
		dl.State, dl.RetryAt = model.DownloadFailed, ""
	}
	m.dlStateMu.Lock()
	ok, err := m.store.UpdatePodcastDownloadCAS(dl)
	m.dlStateMu.Unlock()
	if err == nil && ok {
		m.emitProgress(dl)
		m.emitChanged("downloads")
	}
	return errors.New(errMsg)
}
