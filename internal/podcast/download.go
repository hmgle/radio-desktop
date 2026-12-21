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
	"strconv"
	"strings"
	"time"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

const (
	minFreeDiskBytes   = 200 << 20 // 200 MiB safety reserve matching radio-cli
	maxDownloadRetries = 3
)

var (
	ErrInsufficientSpace    = errors.New("radio:podcastInsufficientSpace")
	ErrStorageLimitExceeded = errors.New("radio:podcastStorageLimitExceeded")
	ErrInvalidAudio         = errors.New("radio:podcastInvalidAudio")
)

var retryBackoffs = []time.Duration{
	5 * time.Second,
	30 * time.Second,
	120 * time.Second,
}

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

type contentRange struct {
	start int64
	end   int64
	total int64 // -1 when "*"
}

func parseContentRange(header string) (contentRange, bool) {
	// RFC 9110 format: "bytes <start>-<end>/<total|*>"
	header = strings.TrimSpace(header)
	if len(header) < 6 || !strings.EqualFold(header[:6], "bytes ") {
		return contentRange{}, false
	}
	rest := strings.TrimSpace(header[6:])
	rangePart, totalPart, ok := strings.Cut(rest, "/")
	if !ok {
		return contentRange{}, false
	}
	startStr, endStr, ok := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !ok {
		return contentRange{}, false
	}
	start, err1 := strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	end, err2 := strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err1 != nil || err2 != nil || start < 0 || end < start {
		return contentRange{}, false
	}
	totalPart = strings.TrimSpace(totalPart)
	var total int64
	if totalPart == "*" {
		total = -1
	} else {
		t, err := strconv.ParseInt(totalPart, 10, 64)
		if err != nil || t <= 0 || end >= t {
			return contentRange{}, false
		}
		total = t
	}
	return contentRange{start: start, end: end, total: total}, true
}

// validateDownloadedAudio performs pure-Go verification (no external ffprobe):
// rejects empty files, HTML/XML error pages, and Content-Length mismatches,
// and verifies common audio container headers or audio MIME types.
func validateDownloadedAudio(path string, expectedSize int64, contentType string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return ErrInvalidAudio
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return ErrInvalidAudio
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, err := f.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	head := buf[:n]
	trimmed := bytes.TrimSpace(head)
	lowerHead := bytes.ToLower(trimmed)
	if bytes.HasPrefix(lowerHead, []byte("<!doctype")) ||
		bytes.HasPrefix(lowerHead, []byte("<html")) ||
		bytes.HasPrefix(lowerHead, []byte("<?xml")) ||
		bytes.HasPrefix(lowerHead, []byte("<error")) {
		return ErrInvalidAudio
	}
	if looksLikeAudioHeader(head) {
		return nil
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if strings.HasPrefix(ct, "audio/") || ct == "application/ogg" || ct == "application/octet-stream" || ct == "binary/octet-stream" || ct == "" {
		// Accept valid binary audio streams that lack a leading ID3/container tag
		// (e.g. raw AAC/MP3 mid-frame) as long as they are not text/HTML/JSON.
		if !bytes.HasPrefix(trimmed, []byte("{")) && !bytes.HasPrefix(trimmed, []byte("[")) {
			return nil
		}
	}
	return ErrInvalidAudio
}

func looksLikeAudioHeader(b []byte) bool {
	if len(b) >= 3 && bytes.HasPrefix(b, []byte("ID3")) { // MP3 with ID3v2
		return true
	}
	if len(b) >= 2 && b[0] == 0xff && (b[1]&0xe0) == 0xe0 { // MP3 / ADTS AAC frame sync
		return true
	}
	if len(b) >= 4 && (bytes.HasPrefix(b, []byte("OggS")) || bytes.HasPrefix(b, []byte("fLaC")) || bytes.HasPrefix(b, []byte("RIFF"))) {
		return true
	}
	if len(b) >= 8 && bytes.Equal(b[4:8], []byte("ftyp")) { // M4A / MP4 / 3GP
		return true
	}
	if len(b) >= 4 && bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) { // WebM / Matroska
		return true
	}
	if len(b) >= 4 && bytes.HasPrefix(b, []byte("FORM")) { // AIFF
		return true
	}
	return false
}

// downloadOne streams an episode enclosure into .staging/<id>.part, resumes
// via Range when validators match, verifies the result in pure Go, and atomically
// publishes to the final destination.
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

	dlDir := m.downloadDir()
	if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
		return m.failDownload(claimed, err.Error(), false, 0)
	}
	finalPath := DownloadPath(dlDir, ep.ID)
	partPath := stagingPath(dlDir, ep.ID)

	dl := claimed
	prevPath := claimed.Path
	var staleOldPaths []string
	if prevPath != "" {
		if !sameFileIdentity(prevPath, finalPath) && !sameFileIdentity(prevPath, partPath) {
			staleOldPaths = appendUniquePath(staleOldPaths, prevPath)
		}
		if oldDir := filepath.Dir(prevPath); oldDir != "" && oldDir != "." && !sameDirIdentity(oldDir, dlDir) {
			oldPart := stagingPath(oldDir, ep.ID)
			if !sameFileIdentity(oldPart, partPath) && !sameFileIdentity(oldPart, finalPath) {
				staleOldPaths = appendUniquePath(staleOldPaths, oldPart)
			}
		}
	}

	// Reuse complete file on disk if it already matches current media.
	if dl.MatchesMedia(ep) {
		m.dlStateMu.Lock()
		reused := false
		canceled := false
		latest, found, gerr := m.store.GetPodcastDownload(dl.EpisodeID)
		if gerr != nil || !found || latest.Generation != dl.Generation || latest.State != model.DownloadDownloading || ctx.Err() != nil {
			canceled = true
		} else if info, statErr := os.Stat(finalPath); statErr == nil && !info.IsDir() && info.Size() > 0 && dl.Bytes == info.Size() {
			if _, rmErr := removeFilesStrict(staleOldPaths); rmErr == nil {
				done := dl
				done.Path = finalPath
				done.State = model.DownloadComplete
				done.BytesPerSecond = 0
				done.Error = ""
				if ok, uerr := m.store.UpdatePodcastDownloadCAS(done); uerr == nil && ok {
					_ = os.Remove(partPath)
					dl = done
					reused = true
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

	// Determine whether we can safely resume from existing .part file.
	var offset int64
	if dl.MatchesMedia(ep) && (isStrongETag(dl.ETag) || dl.Modified != "") {
		if info, statErr := os.Stat(partPath); statErr == nil && !info.IsDir() && info.Size() > 0 {
			offset = info.Size()
		}
	}

	// Check 200 MiB free-space safety reserve.
	if avail, spaceErr := availableDiskSpace(dlDir); spaceErr == nil {
		remaining := max(int64(0), ep.Bytes-offset)
		if avail < minFreeDiskBytes+uint64(remaining) {
			return m.failDownload(dl, ErrInsufficientSpace.Error(), false, 0)
		}
	}

	// Stream with no overall deadline (long episodes can take minutes); keep
	// transport header timeout bounded.
	dlClient := &http.Client{
		Transport:     m.client.transport,
		CheckRedirect: safeRedirectPolicy,
	}
	doRequest := func(rangeOffset int64) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", buildinfo.UserAgent())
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
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return m.failDownload(dl, err.Error(), true, 0)
	}
	// If resuming from an existing .part (e.g. paused at EOF before rename)
	// returns HTTP 416 Range Not Satisfiable, perform one bounded full-GET retry
	// without deleting .part early; truncation only occurs under dlStateMu after
	// a valid full response arrives and CAS confirms we still own this download.
	if offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		offset = 0
		dl.Bytes = 0
		dl.ETag = ""
		dl.Modified = ""
		resp, err = doRequest(0)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return m.failDownload(dl, err.Error(), true, 0)
		}
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 599) {
		retryAfter := time.Duration(parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 0)) * time.Second
		return m.failDownload(dl, fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), true, retryAfter)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return m.failDownload(dl, fmt.Sprintf("radio:podcastHTTP: %d", resp.StatusCode), false, 0)
	}

	resuming := resp.StatusCode == http.StatusPartialContent
	var totalBytes int64
	var knownContentLength int64
	if resuming {
		cr, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || cr.start != offset || cr.total <= 0 || cr.end != cr.total-1 {
			return m.failDownload(dl, ErrInvalidAudio.Error(), false, 0)
		}
		expectedRangeLen := cr.end - cr.start + 1
		if resp.ContentLength >= 0 && resp.ContentLength != expectedRangeLen {
			return m.failDownload(dl, ErrInvalidAudio.Error(), false, 0)
		}
		totalBytes = cr.total
		knownContentLength = cr.total
	} else {
		offset = 0
		if resp.ContentLength > 0 {
			totalBytes = resp.ContentLength
			knownContentLength = resp.ContentLength
		}
	}
	if totalBytes == 0 && ep.Bytes > 0 {
		totalBytes = ep.Bytes
	}

	if avail, spaceErr := availableDiskSpace(dlDir); spaceErr == nil && totalBytes > offset {
		if avail < minFreeDiskBytes+uint64(totalBytes-offset) {
			return m.failDownload(dl, ErrInsufficientSpace.Error(), false, 0)
		}
	}
	var reservedBudget int64
	var reservedCap int64
	var reservedEpoch uint64
	if knownContentLength > 0 && m.maxStorageBytes() > 0 {
		granted, gCap, gEpoch, berr := m.ensureDownloadBudget(ctx, ep.ID, dl.Generation, knownContentLength, knownContentLength)
		if berr != nil {
			if errors.Is(berr, context.Canceled) {
				return context.Canceled
			}
			return m.failDownload(dl, berr.Error(), false, 0)
		}
		reservedBudget = granted
		reservedCap = gCap
		reservedEpoch = gEpoch
	}

	flags := os.O_CREATE | os.O_WRONLY
	if resuming && offset > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}

	nextDL := dl
	nextDL.Path = finalPath
	nextDL.URL = ep.URL
	nextDL.Media = ep.Media()
	nextDL.Bytes = offset
	nextDL.TotalBytes = totalBytes
	nextDL.ETag = strings.TrimSpace(resp.Header.Get("ETag"))
	nextDL.Modified = strings.TrimSpace(resp.Header.Get("Last-Modified"))

	// Verify ownership under dlStateMu BEFORE removing old-dir staging files or
	// opening/truncating .part so a late response after Pause/Cancel/Remove
	// cannot wipe partial bytes or recreate a removed staging file, and persist
	// the new Path/validators via CAS only AFTER stale old-dir files are cleared
	// and OpenFile succeeds so old .part files are never orphaned across dir switches.
	m.dlStateMu.Lock()
	latest, found, gerr := m.store.GetPodcastDownload(dl.EpisodeID)
	if gerr != nil || !found || latest.Generation != dl.Generation || latest.State != model.DownloadDownloading {
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	if len(staleOldPaths) > 0 {
		if _, rmErr := removeFilesStrict(staleOldPaths); rmErr != nil {
			m.dlStateMu.Unlock()
			return m.failDownload(dl, rmErr.Error(), false, 0)
		}
	}
	partFile, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		m.dlStateMu.Unlock()
		return m.failDownload(dl, err.Error(), false, 0)
	}
	ok, uerr := m.store.UpdatePodcastDownloadCAS(nextDL)
	if uerr != nil || !ok {
		partFile.Close()
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	dl = nextDL
	m.dlStateMu.Unlock()
	m.emitProgress(dl)

	buf := make([]byte, 32<<10)
	written := offset
	lastTick := time.Now()
	lastBytes := written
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
				wantMin := written + int64(n)
				if knownContentLength > wantMin {
					wantMin = knownContentLength
				}
				if wantMin > reservedBudget || curCap != reservedCap || m.currentBudgetEpoch() != reservedEpoch {
					ideal := wantMin
					if knownContentLength == 0 {
						ideal = wantMin + downloadBudgetLeaseStep
					}
					granted, gCap, gEpoch, berr := m.ensureDownloadBudget(ctx, ep.ID, dl.Generation, wantMin, ideal)
					if berr != nil {
						partFile.Close()
						if errors.Is(berr, context.Canceled) {
							return context.Canceled
						}
						m.dlStateMu.Lock()
						if latest, found, gerr := m.store.GetPodcastDownload(dl.EpisodeID); gerr == nil && found &&
							latest.Generation == dl.Generation && latest.State == model.DownloadDownloading {
							_ = os.Remove(partPath)
						}
						m.dlStateMu.Unlock()
						dl.Bytes = 0
						return m.failDownload(dl, berr.Error(), false, 0)
					}
					reservedBudget = granted
					reservedCap = gCap
					reservedEpoch = gEpoch
				}
			}
			if _, werr := partFile.Write(buf[:n]); werr != nil {
				partFile.Close()
				return m.failDownload(dl, werr.Error(), false, 0)
			}
			written += int64(n)
			now := time.Now()
			if elapsed := now.Sub(lastTick); elapsed >= 400*time.Millisecond {
				bps := int64(float64(written-lastBytes) / elapsed.Seconds())
				dl.Bytes = written
				dl.BytesPerSecond = max(int64(0), bps)
				ok, uerr := m.store.UpdatePodcastDownloadCAS(dl)
				if uerr != nil || !ok {
					partFile.Close()
					return context.Canceled
				}
				m.emitProgress(dl)
				lastTick = now
				lastBytes = written
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			readErr = rerr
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
		dl.Bytes = written
		dl.BytesPerSecond = 0
		return m.failDownload(dl, readErr.Error(), true, 0)
	}

	expectedSize := int64(0)
	if resuming {
		expectedSize = totalBytes
	} else if resp.ContentLength > 0 {
		expectedSize = resp.ContentLength
	}
	if err := validateDownloadedAudio(partPath, expectedSize, resp.Header.Get("Content-Type")); err != nil {
		m.dlStateMu.Lock()
		if latest, found, gerr := m.store.GetPodcastDownload(dl.EpisodeID); gerr == nil && found &&
			latest.Generation == dl.Generation && latest.State == model.DownloadDownloading {
			_ = os.Remove(partPath)
		}
		m.dlStateMu.Unlock()
		return m.failDownload(dl, err.Error(), false, 0)
	}

	// Final cap verification before publishing in case the storage limit was
	// newly enabled or tightened after the final body chunk was written.
	if curCap := m.maxStorageBytes(); curCap > 0 && (written > reservedBudget || curCap != reservedCap || m.currentBudgetEpoch() != reservedEpoch) {
		granted, gCap, gEpoch, berr := m.ensureDownloadBudget(ctx, ep.ID, dl.Generation, written, written)
		if berr != nil {
			if errors.Is(berr, context.Canceled) {
				return context.Canceled
			}
			m.dlStateMu.Lock()
			if latest, found, gerr := m.store.GetPodcastDownload(dl.EpisodeID); gerr == nil && found &&
				latest.Generation == dl.Generation && latest.State == model.DownloadDownloading {
				_ = os.Remove(partPath)
			}
			m.dlStateMu.Unlock()
			dl.Bytes = 0
			return m.failDownload(dl, berr.Error(), false, 0)
		}
		reservedBudget = granted
		reservedCap = gCap
		reservedEpoch = gEpoch
	}

	// Re-check CAS right before publishing final file so a concurrent cancel/remove
	// never gets resurrected by a late rename.
	dl.State = model.DownloadComplete
	dl.Bytes = written
	if dl.TotalBytes < written {
		dl.TotalBytes = written
	}
	dl.BytesPerSecond = 0
	dl.Error = ""
	dl.Retries = 0
	dl.RetryAt = ""

	// Serialize final publish (rename + CAS) with Pause/Cancel/Remove/Enqueue so
	// concurrent state transitions can neither clobber DownloadComplete nor leave
	// finalPath orphaned on disk.
	m.dlStateMu.Lock()
	latest, found, gerr = m.store.GetPodcastDownload(dl.EpisodeID)
	if gerr != nil || !found || latest.Generation != dl.Generation || latest.State != model.DownloadDownloading {
		m.dlStateMu.Unlock()
		return context.Canceled
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		m.dlStateMu.Unlock()
		return m.failDownload(dl, err.Error(), false, 0)
	}
	ok, uerr = m.store.UpdatePodcastDownloadCAS(dl)
	if uerr != nil || !ok {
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
	dl.BytesPerSecond = 0
	dl.Error = errMsg
	if transient && dl.Retries < maxDownloadRetries {
		delay := retryBackoffs[min(dl.Retries, len(retryBackoffs)-1)]
		if retryAfter > delay {
			delay = retryAfter
		}
		dl.Retries++
		dl.State = model.DownloadQueued
		dl.RetryAt = time.Now().UTC().Add(delay).Format(time.RFC3339Nano)
	} else {
		dl.State = model.DownloadFailed
		dl.RetryAt = ""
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
