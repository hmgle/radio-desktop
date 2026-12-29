package translate

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"radio-desktop/internal/model"
)

const (
	translationCacheVersion = 2
	maxTranslationCacheSize = 16 << 20 // 16 MiB
	maxTextMemoEntries      = 4096
)

var (
	cacheWriteMu    sync.Mutex
	lastSavedDigest = map[string]savedDigest{}
)

type savedDigest struct {
	hash [32]byte
	size int64
}

func normalizeCueText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// CueKey returns a stable per-cue identity key derived from timing and
// normalized cue text so incremental ASR and subtitle edits never map stale
// translations onto changed source lines.
func CueKey(cue model.PodcastTranscriptCue) string {
	raw := fmt.Sprintf("%d|%d|%s", cue.StartMs, cue.EndMs, normalizeCueText(cue.Text))
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

// CacheRecord persists translated cues in <dataDir>/podcasts/translations/.
type CacheRecord struct {
	Version      int                       `json:"version"`
	ItemHash     string                    `json:"itemHash"`
	Media        model.PodcastEpisodeMedia `json:"media"`
	PackID       string                    `json:"packId"`
	ModelVersion string                    `json:"modelVersion"`
	VocabMode    string                    `json:"vocabMode"`
	Entries      map[string]string         `json:"entries"`
}

func packModelVersion(packID string) string {
	if spec, err := LookupSpec(packID); err == nil {
		return spec.Version
	}
	return ""
}

// CacheDir returns <dataDir>/podcasts/translations.
func CacheDir(dataDir string) string {
	return filepath.Join(dataDir, "podcasts", "translations")
}

func itemIDHash(itemID string) string {
	sum := sha256.Sum256([]byte(itemID))
	return hex.EncodeToString(sum[:])
}

// CachePath returns the managed cache file path for (itemID, packID).
// File name format: <64-hex(itemID)>.<packID>.full.json so protected-item
// matching and per-item invalidation work without reading file contents.
func CachePath(dataDir, itemID, packID string) string {
	return filepath.Join(CacheDir(dataDir), fmt.Sprintf("%s.%s.%s.json", itemIDHash(itemID), packID, VocabModeFull))
}

func parseCacheFileName(name string) (itemHash, packID string, ok bool) {
	const suffix = "." + VocabModeFull + ".json"
	if !strings.HasSuffix(name, suffix) {
		return "", "", false
	}
	stem := name[:len(name)-len(suffix)]
	dot := strings.IndexByte(stem, '.')
	if dot != 64 {
		return "", "", false
	}
	itemHash, packID = stem[:dot], stem[dot+1:]
	if !ValidatePackID(packID) {
		return "", "", false
	}
	for i := range len(itemHash) {
		c := itemHash[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", "", false
		}
	}
	return itemHash, packID, true
}

// SanitizeCacheMedia strips loopback relay URLs and replaces any remote URL
// with its SHA-256 digest before persistence so neither local relay tokens nor
// remote signed/tokenized CDN URLs are ever written in plaintext to disk caches.
func SanitizeCacheMedia(m model.PodcastEpisodeMedia, unwrap func(string) string) model.PodcastEpisodeMedia {
	out := m
	if unwrap != nil && out.URL != "" {
		out.URL = unwrap(out.URL)
	}
	raw := strings.TrimSpace(out.URL)
	if raw == "" || strings.HasPrefix(raw, "http://127.0.0.1:") || strings.HasPrefix(raw, "http://localhost:") {
		out.URL = ""
		return out
	}
	if strings.HasPrefix(raw, "sha256:") && len(raw) == len("sha256:")+64 {
		out.URL = raw
		return out
	}
	sum := sha256.Sum256([]byte(raw))
	out.URL = "sha256:" + hex.EncodeToString(sum[:])
	return out
}

// LoadCache reads persisted translations for (itemID, packID) if the cache
// matches media, modelVersion, and vocabMode. Missing or stale caches return nil, false, nil.
func LoadCache(dataDir, itemID, packID string, media model.PodcastEpisodeMedia) (map[string]string, bool, error) {
	if !ValidatePackID(packID) || strings.TrimSpace(itemID) == "" {
		return nil, false, nil
	}
	sanMedia := SanitizeCacheMedia(media, nil)
	wantModelVer := packModelVersion(packID)
	f, err := os.Open(CachePath(dataDir, itemID, packID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxTranslationCacheSize+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > maxTranslationCacheSize {
		return nil, false, errors.New("translation cache exceeds size limit")
	}
	var rec CacheRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, false, err
	}
	if rec.Version != translationCacheVersion || rec.PackID != packID || rec.ModelVersion != wantModelVer || rec.VocabMode != VocabModeFull || rec.Media != sanMedia {
		return nil, false, nil
	}
	if rec.Entries == nil {
		return map[string]string{}, true, nil
	}
	return rec.Entries, true, nil
}

// SaveCache atomically persists entries for (itemID, packID).
func SaveCache(dataDir, itemID, packID string, media model.PodcastEpisodeMedia, entries map[string]string) error {
	return SaveCacheIf(dataDir, itemID, packID, media, entries, nil)
}

// SaveCacheIf skips obsolete writes. The predicate runs under the same lock
// as RemoveItemCaches and must not call back into cache operations.
func SaveCacheIf(dataDir, itemID, packID string, media model.PodcastEpisodeMedia, entries map[string]string, current func() bool) error {
	if !ValidatePackID(packID) || strings.TrimSpace(itemID) == "" {
		return ErrSettings
	}
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()
	if current != nil && !current() {
		return nil
	}

	cp := make(map[string]string, len(entries))
	for k, v := range entries {
		if k != "" && v != "" {
			cp[k] = v
		}
	}
	rec := CacheRecord{
		Version:      translationCacheVersion,
		ItemHash:     itemIDHash(itemID),
		Media:        SanitizeCacheMedia(media, nil),
		PackID:       packID,
		ModelVersion: packModelVersion(packID),
		VocabMode:    VocabModeFull,
		Entries:      cp,
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}

	dest := CachePath(dataDir, itemID, packID)
	sum := savedDigest{hash: sha256.Sum256(data), size: int64(len(data))}
	if prev, ok := lastSavedDigest[dest]; ok && prev == sum {
		if info, serr := os.Stat(dest); serr == nil && info.Size() == sum.size {
			return nil
		}
	}

	dir := CacheDir(dataDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".trans-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	lastSavedDigest[dest] = sum
	return nil
}

// RemoveItemCaches deletes all managed translation cache files for itemID.
func RemoveItemCaches(dataDir, itemID string) error {
	if strings.TrimSpace(itemID) == "" {
		return nil
	}
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()

	var firstErr error
	for _, packID := range []string{PackEnZh, PackZhEn} {
		p := CachePath(dataDir, itemID, packID)
		delete(lastSavedDigest, p)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func walkManagedCaches(dataDir string, protectedItemIDs []string, fn func(path string, sz int64, protected bool)) {
	dir := CacheDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	protected := make(map[string]bool, len(protectedItemIDs))
	for _, id := range protectedItemIDs {
		if id != "" {
			protected[itemIDHash(id)] = true
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		hash, _, ok := parseCacheFileName(name)
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		fn(filepath.Join(dir, name), info.Size(), protected[hash])
	}
}

// CacheStats returns total and reclaimable counts and bytes for managed
// translation caches under <dataDir>/podcasts/translations/.
func CacheStats(dataDir string, protectedItemIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	walkManagedCaches(dataDir, protectedItemIDs, func(_ string, sz int64, isProtected bool) {
		totalCount++
		totalBytes += sz
		if !isProtected {
			reclaimCount++
			reclaimBytes += sz
		}
	})
	return totalCount, totalBytes, reclaimCount, reclaimBytes
}

// CleanupCache removes managed translation cache files excluding protectedItemIDs.
func CleanupCache(dataDir string, protectedItemIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()

	walkManagedCaches(dataDir, protectedItemIDs, func(fullPath string, sz int64, isProtected bool) {
		if isProtected {
			skipped++
			return
		}
		delete(lastSavedDigest, fullPath)
		if err := os.Remove(fullPath); err != nil {
			if !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
			return
		}
		removed++
		freedBytes += sz
	})
	return removed, freedBytes, skipped, firstErr
}

// textMemoCache is a bounded LRU cache mapping (packID, modelPath, normalizedText)
// to translated output so repeated utterances skip NMT subprocess round-trips.
type textMemoKey struct {
	packID    string
	modelPath string
	text      string
}

type textMemoEntry struct {
	key textMemoKey
	val string
}

type textMemoCache struct {
	mu    sync.Mutex
	max   int
	items map[textMemoKey]*list.Element
	order *list.List
}

func newTextMemoCache(maxEntries int) *textMemoCache {
	return &textMemoCache{
		max:   maxEntries,
		items: make(map[textMemoKey]*list.Element, min(maxEntries, 256)),
		order: list.New(),
	}
}

func (c *textMemoCache) get(k textMemoKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		c.order.MoveToFront(el)
		return el.Value.(*textMemoEntry).val, true
	}
	return "", false
}

func (c *textMemoCache) put(k textMemoKey, val string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		el.Value.(*textMemoEntry).val = val
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(&textMemoEntry{key: k, val: val})
	c.items[k] = el
	for len(c.items) > c.max {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.order.Remove(back)
		delete(c.items, back.Value.(*textMemoEntry).key)
	}
}

func (c *textMemoCache) clearPack(packID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if packID == "" || k.packID == packID {
			c.order.Remove(el)
			delete(c.items, k)
		}
	}
}
