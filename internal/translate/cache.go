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

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
)

const (
	translationCacheVersion = 2
	maxTranslationCacheSize = 16 << 20
	maxTextMemoEntries      = 4096
)

type savedDigest struct {
	hash [32]byte
	size int64
}

var (
	cacheWriteMu    sync.Mutex
	lastSavedDigest = map[string]savedDigest{}
)

func normalizeCueText(s string) string { return strings.Join(strings.Fields(s), " ") }

func CueKey(cue model.PodcastTranscriptCue) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%s", cue.StartMs, cue.EndMs, normalizeCueText(cue.Text))))
	return hex.EncodeToString(sum[:8])
}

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

func CacheDir(dataDir string) string { return filepath.Join(dataDir, "podcasts", "translations") }

func itemIDHash(itemID string) string {
	sum := sha256.Sum256([]byte(itemID))
	return hex.EncodeToString(sum[:])
}

func CachePath(dataDir, itemID, packID string) string {
	return filepath.Join(CacheDir(dataDir), itemIDHash(itemID)+"."+packID+"."+VocabModeFull+".json")
}

func parseCacheFileName(name string) (string, string, bool) {
	stem, ok := strings.CutSuffix(name, "."+VocabModeFull+".json")
	if !ok {
		return "", "", false
	}
	itemHash, packID, ok := strings.Cut(stem, ".")
	if !ok || len(itemHash) != 64 || !ValidatePackID(packID) {
		return "", "", false
	}
	for i := range 64 {
		if c := itemHash[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", "", false
		}
	}
	return itemHash, packID, true
}

func SanitizeCacheMedia(m model.PodcastEpisodeMedia, unwrap func(string) string) model.PodcastEpisodeMedia {
	if unwrap != nil && m.URL != "" {
		m.URL = unwrap(m.URL)
	}
	raw := strings.TrimSpace(m.URL)
	switch {
	case raw == "", strings.HasPrefix(raw, "http://127.0.0.1:"), strings.HasPrefix(raw, "http://localhost:"):
		m.URL = ""
	case strings.HasPrefix(raw, "sha256:") && len(raw) == 71:
		m.URL = raw
	default:
		sum := sha256.Sum256([]byte(raw))
		m.URL = "sha256:" + hex.EncodeToString(sum[:])
	}
	return m
}

func LoadCache(dataDir, itemID, packID string, m model.PodcastEpisodeMedia) (map[string]string, bool, error) {
	if !ValidatePackID(packID) || strings.TrimSpace(itemID) == "" {
		return nil, false, nil
	}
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
	if rec.Version != translationCacheVersion || rec.PackID != packID || rec.ModelVersion != packModelVersion(packID) ||
		rec.VocabMode != VocabModeFull || rec.Media != SanitizeCacheMedia(m, nil) {
		return nil, false, nil
	}
	if rec.Entries == nil {
		rec.Entries = map[string]string{}
	}
	return rec.Entries, true, nil
}

func SaveCache(dataDir, itemID, packID string, m model.PodcastEpisodeMedia, entries map[string]string) error {
	return SaveCacheIf(dataDir, itemID, packID, m, entries, nil)
}

func SaveCacheIf(dataDir, itemID, packID string, m model.PodcastEpisodeMedia, entries map[string]string, current func() bool) error {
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
	data, err := json.Marshal(CacheRecord{
		translationCacheVersion, itemIDHash(itemID), SanitizeCacheMedia(m, nil),
		packID, packModelVersion(packID), VocabModeFull, cp,
	})
	if err != nil {
		return err
	}
	dest := CachePath(dataDir, itemID, packID)
	sum := savedDigest{sha256.Sum256(data), int64(len(data))}
	if prev, ok := lastSavedDigest[dest]; ok && prev == sum {
		if info, serr := os.Stat(dest); serr == nil && info.Size() == sum.size {
			return nil
		}
	}
	if err := media.WriteFileAtomic(CacheDir(dataDir), ".trans-*.tmp", dest, data); err != nil {
		return err
	}
	lastSavedDigest[dest] = sum
	return nil
}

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

func walkManagedCaches(dataDir string, protectedItemIDs []string, fn func(string, int64, bool)) {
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
	for _, e := range entries {
		if hash, _, ok := parseCacheFileName(e.Name()); !e.IsDir() && ok {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				fn(filepath.Join(dir, e.Name()), info.Size(), protected[hash])
			}
		}
	}
}

func CacheStats(dataDir string, protectedItemIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	walkManagedCaches(dataDir, protectedItemIDs, func(_ string, sz int64, prot bool) {
		totalCount++
		totalBytes += sz
		if !prot {
			reclaimCount++
			reclaimBytes += sz
		}
	})
	return
}

func CleanupCache(dataDir string, protectedItemIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()
	walkManagedCaches(dataDir, protectedItemIDs, func(fullPath string, sz int64, prot bool) {
		if prot {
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
	return
}

type textMemoKey struct{ packID, modelPath, text string }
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
	return &textMemoCache{max: maxEntries, items: make(map[textMemoKey]*list.Element, min(maxEntries, 256)), order: list.New()}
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
	c.items[k] = c.order.PushFront(&textMemoEntry{k, val})
	for len(c.items) > c.max {
		if back := c.order.Back(); back != nil {
			c.order.Remove(back)
			delete(c.items, back.Value.(*textMemoEntry).key)
		}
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
