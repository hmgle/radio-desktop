package podcast

import (
	"bytes"
	"cmp"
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

type DownloadProgressEvent struct {
	EpisodeID      string `json:"episodeId"`
	State          string `json:"state"`
	Bytes          int64  `json:"bytes"`
	TotalBytes     int64  `json:"totalBytes"`
	BytesPerSecond int64  `json:"bytesPerSecond"`
	Error          string `json:"error,omitempty"`
}

func DownloadPath(downloadDir, episodeID string) string {
	return filepath.Join(downloadDir, sanitizeFileSegment(episodeID)+".audio")
}
func stagingPath(downloadDir, episodeID string) string {
	return filepath.Join(downloadDir, ".staging", sanitizeFileSegment(episodeID)+".part")
}
func isStrongETag(etag string) bool {
	etag = strings.TrimSpace(etag)
	return etag != "" && !strings.HasPrefix(etag, "W/")
}

func sanitizeFileSegment(id string) string {
	return cmp.Or(strings.Map(func(r rune) rune {
		return pick((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_', r, rune(-1))
	}, id), "episode")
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
	trimmed := bytes.TrimSpace(head)
	if (strings.HasPrefix(ct, "audio/") || ct == "application/ogg" || ct == "application/octet-stream" || ct == "binary/octet-stream" || ct == "") &&
		!bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
		return nil
	}
	return ErrInvalidAudio
}

func hasFreeSpace(dlDir string, needBytes int64) bool {
	avail, err := media.AvailableDiskSpace(dlDir)
	return err != nil || avail >= minFreeDiskBytes+uint64(max(int64(0), needBytes))
}

func (m *Manager) withOwnedDownload(dl model.PodcastDownload, fn func() error) error {
	m.dlStateMu.Lock()
	defer m.dlStateMu.Unlock()
	if !m.isDownloadingOwnerLocked(dl.EpisodeID, dl.Generation) {
		return context.Canceled
	}
	return fn()
}

func (m *Manager) downloadOne(ctx context.Context, claimed model.PodcastDownload) error {
	defer m.releaseDownloadBudget(claimed.EpisodeID)
	dl := claimed
	fail := func(msg string, transient bool, retry time.Duration) error {
		return m.failDownload(dl, msg, transient, retry)
	}
	failOrCancel := func(err error) error {
		if errors.Is(err, context.Canceled) {
			return context.Canceled
		}
		return fail(err.Error(), false, 0)
	}

	epDetail, err := m.store.GetPodcastEpisode(dl.EpisodeID)
	if err != nil {
		return fail(err.Error(), false, 0)
	}
	ep := epDetail.PodcastEpisode
	u, err := ValidateURL(ep.URL, nil)
	if err != nil {
		return fail(ErrInvalidURL.Error(), false, 0)
	}
	dlDir := m.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
		return fail(err.Error(), false, 0)
	}
	finalPath, partPath := DownloadPath(dlDir, ep.ID), stagingPath(dlDir, ep.ID)

	var staleOldPaths []string
	if dl.Path != "" {
		curC, curP := filepath.Clean(finalPath), filepath.Clean(partPath)
		for _, p := range allDownloadPathsCanon(newDirCanon(dlDir), dl) {
			if p != curC && p != curP {
				staleOldPaths = append(staleOldPaths, p)
			}
		}
	}
	if dl.MatchesMedia(ep) {
		reused := false
		if err := m.withOwnedDownload(dl, func() error {
			if ctx.Err() != nil {
				return context.Canceled
			}
			if info, serr := os.Stat(finalPath); serr == nil && !info.IsDir() && info.Size() > 0 && dl.Bytes == info.Size() {
				if _, _, rmErr := removeFilesStrict(staleOldPaths); rmErr == nil {
					done := dl
					done.Path, done.State, done.BytesPerSecond, done.Error = finalPath, model.DownloadComplete, 0, ""
					if ok, uerr := m.store.UpdatePodcastDownloadCAS(done); uerr == nil && ok {
						_ = os.Remove(partPath)
						dl, reused = done, true
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if reused {
			m.emitDownloads(dl)
			return nil
		}
	}

	var offset int64
	if dl.MatchesMedia(ep) && (isStrongETag(dl.ETag) || dl.Modified != "") {
		if info, serr := os.Stat(partPath); serr == nil && !info.IsDir() && info.Size() > 0 {
			offset = info.Size()
		}
	}
	if !hasFreeSpace(dlDir, ep.Bytes-offset) {
		return fail(ErrInsufficientSpace.Error(), false, 0)
	}

	dlClient := &http.Client{Transport: m.client.transport, CheckRedirect: safeRedirectPolicy}
	doRequest := func(rangeOffset int64) (*http.Response, error) {
		req, rerr := newPodcastRequest(ctx, u.String())
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("Accept-Encoding", "identity")
		if rangeOffset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeOffset))
			if ifRange := pick(isStrongETag(dl.ETag), dl.ETag, dl.Modified); ifRange != "" {
				req.Header.Set("If-Range", ifRange)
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
		return fail(err.Error(), true, 0)
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 599) {
		return fail(fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), true, time.Duration(parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 0))*time.Second)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fail(fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), false, 0)
	}

	resuming := resp.StatusCode == http.StatusPartialContent
	var totalBytes, knownContentLength int64
	if resuming {
		cr, ok := media.ParseContentRange(resp.Header.Get("Content-Range"))
		if !ok || cr.Start != offset || cr.Total <= 0 || cr.End != cr.Total-1 || (resp.ContentLength >= 0 && resp.ContentLength != cr.End-cr.Start+1) {
			return fail(ErrInvalidAudio.Error(), false, 0)
		}
		totalBytes, knownContentLength = cr.Total, cr.Total
	} else {
		offset, totalBytes, knownContentLength = 0, max(int64(0), resp.ContentLength), max(int64(0), resp.ContentLength)
	}
	totalBytes = cmp.Or(totalBytes, max(int64(0), ep.Bytes))
	if totalBytes > offset && !hasFreeSpace(dlDir, totalBytes-offset) {
		return fail(ErrInsufficientSpace.Error(), false, 0)
	}

	var partFile *os.File
	defer func() {
		if partFile != nil {
			_ = partFile.Close()
		}
	}()

	var reservedBudget, reservedCap int64
	var reservedEpoch uint64
	needBudget := func(wantMin int64) bool {
		curCap := m.maxStorageBytes()
		return curCap > 0 && (wantMin > reservedBudget || curCap != reservedCap || m.budgetEpoch.Load() != reservedEpoch)
	}
	ensureBudget := func(wantMin, ideal int64, rmPart bool) error {
		granted, gCap, gEpoch, berr := m.ensureDownloadBudget(ctx, ep.ID, dl.Generation, wantMin, ideal)
		if berr != nil {
			if !errors.Is(berr, context.Canceled) && rmPart {
				if partFile != nil {
					_ = partFile.Close()
					partFile = nil
				}
				_ = m.withOwnedDownload(dl, func() error { _ = os.Remove(partPath); return nil })
				dl.Bytes = 0
			}
			return failOrCancel(berr)
		}
		reservedBudget, reservedCap, reservedEpoch = granted, gCap, gEpoch
		return nil
	}
	if knownContentLength > 0 && m.maxStorageBytes() > 0 {
		if err := ensureBudget(knownContentLength, knownContentLength, false); err != nil {
			return err
		}
	}

	flags := os.O_CREATE | os.O_WRONLY | pick(resuming && offset > 0, os.O_APPEND, os.O_TRUNC)
	nextDL := dl
	nextDL.Path, nextDL.URL, nextDL.Media, nextDL.Bytes, nextDL.TotalBytes = finalPath, ep.URL, ep.Media(), offset, totalBytes
	nextDL.ETag, nextDL.Modified = strings.TrimSpace(resp.Header.Get("ETag")), strings.TrimSpace(resp.Header.Get("Last-Modified"))
	if err := m.withOwnedDownload(dl, func() error {
		if len(staleOldPaths) > 0 {
			if _, _, rmErr := removeFilesStrict(staleOldPaths); rmErr != nil {
				return rmErr
			}
		}
		f, oerr := os.OpenFile(partPath, flags, 0o644)
		if oerr != nil {
			return oerr
		}
		if ok, uerr := m.store.UpdatePodcastDownloadCAS(nextDL); uerr != nil || !ok {
			f.Close()
			return context.Canceled
		}
		partFile, dl = f, nextDL
		return nil
	}); err != nil {
		return failOrCancel(err)
	}
	m.emitProgress(dl)

	written, lastBytes, buf := offset, offset, make([]byte, 32<<10)
	lastTick, lastDBPersist := time.Now(), time.Now()
	var readErr error
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if wantMin := max(written+int64(n), knownContentLength); needBudget(wantMin) {
				if berr := ensureBudget(wantMin, wantMin+pick(knownContentLength == 0, int64(downloadBudgetLeaseStep), 0), true); berr != nil {
					return berr
				}
			}
			if _, werr := partFile.Write(buf[:n]); werr != nil {
				return fail(werr.Error(), false, 0)
			}
			written += int64(n)
			if now := time.Now(); now.Sub(lastTick) >= uiProgressInterval {
				dl.Bytes, dl.BytesPerSecond = written, max(int64(0), int64(float64(written-lastBytes)/now.Sub(lastTick).Seconds()))
				if now.Sub(lastDBPersist) >= dbProgressInterval {
					if ok, uerr := m.store.UpdatePodcastDownloadCAS(dl); uerr != nil || !ok {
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
	f := partFile
	partFile = nil
	if err := cmp.Or(f.Sync(), f.Close()); err != nil {
		return fail(err.Error(), false, 0)
	}
	if readErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dl.Bytes, dl.BytesPerSecond = written, 0
		return fail(readErr.Error(), true, 0)
	}
	if err := validateDownloadedAudio(partPath, knownContentLength, resp.Header.Get("Content-Type")); err != nil {
		_ = m.withOwnedDownload(dl, func() error { _ = os.Remove(partPath); return nil })
		return fail(err.Error(), false, 0)
	}
	if needBudget(written) {
		if err := ensureBudget(written, written, true); err != nil {
			return err
		}
	}
	dl.State, dl.Bytes, dl.TotalBytes = model.DownloadComplete, written, max(dl.TotalBytes, written)
	dl.BytesPerSecond, dl.Error, dl.Retries, dl.RetryAt = 0, "", 0, ""
	if err := m.withOwnedDownload(dl, func() error {
		if rerr := os.Rename(partPath, finalPath); rerr != nil {
			return rerr
		}
		if ok, uerr := m.store.UpdatePodcastDownloadCAS(dl); uerr != nil || !ok {
			if os.Rename(finalPath, partPath) != nil {
				_ = os.Remove(finalPath)
			}
			return context.Canceled
		}
		return nil
	}); err != nil {
		return failOrCancel(err)
	}
	m.releaseDownloadBudget(ep.ID)
	m.emitDownloads(dl)
	m.enforceStorageLimitIdle()
	return nil
}

func (m *Manager) failDownload(dl model.PodcastDownload, errMsg string, transient bool, retryAfter time.Duration) error {
	dl.BytesPerSecond, dl.Error = 0, errMsg
	if transient && dl.Retries < maxDownloadRetries {
		delay := max(retryBackoffs[min(dl.Retries, len(retryBackoffs)-1)], retryAfter)
		dl.Retries, dl.State, dl.RetryAt = dl.Retries+1, model.DownloadQueued, time.Now().UTC().Add(delay).Format(time.RFC3339Nano)
	} else {
		dl.State, dl.RetryAt = model.DownloadFailed, ""
	}
	m.dlStateMu.Lock()
	ok, err := m.store.UpdatePodcastDownloadCAS(dl)
	m.dlStateMu.Unlock()
	if err == nil && ok {
		m.emitDownloads(dl)
	}
	return errors.New(errMsg)
}
