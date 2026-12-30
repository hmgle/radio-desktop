package translate

import (
	"bufio"
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/uuid"

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
)

const (
	translationCacheVersion = 2
	maxTranslationCacheSize = 16 << 20
	maxTextMemoEntries      = 4096
	deltaFileSuffix         = ".delta"
	deltaCompactMinEntries  = 256
	deltaCompactMinBytes    = 64 * 1024
	maxTrackedCacheStates   = 16
)

type cacheWriteState struct {
	media        model.PodcastEpisodeMedia
	modelVersion string
	generation   string
	baseSha256   string
	canonicalSz  int64
	canonicalMod int64
	entries      map[string]string
	deltaEntries int
	deltaBytes   int64
	lastUseTick  uint64
}

type deltaHeader struct {
	Version      int                       `json:"v"`
	Generation   string                    `json:"gen,omitempty"`
	ItemHash     string                    `json:"itemHash"`
	Media        model.PodcastEpisodeMedia `json:"media"`
	PackID       string                    `json:"packId"`
	ModelVersion string                    `json:"modelVersion"`
	VocabMode    string                    `json:"vocabMode"`
	BaseSHA256   string                    `json:"baseSha256"`
}

type deltaEntry struct {
	Key  string `json:"k"`
	Text string `json:"t"`
}

var (
	cacheWriteMu   sync.Mutex
	cacheStates    = map[string]*cacheWriteState{}
	cacheStateTick uint64
)

func normalizeCueText(s string) string { return strings.Join(strings.Fields(s), " ") }

func CueKey(cue model.PodcastTranscriptCue) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%s", cue.StartMs, cue.EndMs, normalizeCueText(cue.Text))))
	return hex.EncodeToString(sum[:8])
}

type CacheRecord struct {
	Version      int                       `json:"version"`
	Generation   string                    `json:"generation,omitempty"`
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

func deltaCachePath(canonicalPath string) string {
	return canonicalPath + deltaFileSuffix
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

func parseDeltaFileName(name string) (string, string, bool) {
	base, ok := strings.CutSuffix(name, deltaFileSuffix)
	if !ok {
		return "", "", false
	}
	return parseCacheFileName(base)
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

func applyDeltaFile(deltaPath string, rec *CacheRecord, baseHex string, budget int64) (applied int, deltaBytes int64, clean bool) {
	f, err := os.Open(deltaPath)
	if err != nil {
		return 0, 0, os.IsNotExist(err)
	}
	defer f.Close()
	if budget <= 0 {
		return 0, 0, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, budget+1))
	if err != nil || int64(len(raw)) > budget || len(raw) == 0 {
		return 0, 0, false
	}
	clean = raw[len(raw)-1] == '\n'
	br := bufio.NewReader(bytes.NewReader(raw))
	firstLine, _ := br.ReadBytes('\n')
	if len(bytes.TrimSpace(firstLine)) == 0 {
		return 0, 0, false
	}
	var hdr deltaHeader
	if err := json.Unmarshal(bytes.TrimSpace(firstLine), &hdr); err != nil {
		return 0, 0, false
	}
	if hdr.Version != translationCacheVersion || hdr.Generation != rec.Generation ||
		hdr.ItemHash != rec.ItemHash || hdr.PackID != rec.PackID ||
		hdr.ModelVersion != rec.ModelVersion || hdr.VocabMode != VocabModeFull ||
		hdr.Media != rec.Media || hdr.BaseSHA256 != baseHex {
		return 0, 0, false
	}
	for {
		line, rerr := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var e deltaEntry
			if uerr := json.Unmarshal(trimmed, &e); uerr != nil {
				// Tolerate a truncated/corrupt trailing WAL line from a mid-write crash,
				// but force compaction on the next SaveCache instead of appending to it.
				clean = false
				break
			}
			if e.Key != "" && e.Text != "" {
				rec.Entries[e.Key] = e.Text
				applied++
			}
		}
		if rerr != nil {
			break
		}
	}
	return applied, int64(len(raw)), clean
}

func putCacheStateLocked(dest string, st *cacheWriteState) {
	cacheStateTick++
	st.lastUseTick = cacheStateTick
	if _, exists := cacheStates[dest]; !exists && len(cacheStates) >= maxTrackedCacheStates {
		var oldestKey string
		oldestTick := ^uint64(0)
		for k, v := range cacheStates {
			if v.lastUseTick < oldestTick {
				oldestTick, oldestKey = v.lastUseTick, k
			}
		}
		delete(cacheStates, oldestKey)
	}
	cacheStates[dest] = st
}

func LoadCache(dataDir, itemID, packID string, m model.PodcastEpisodeMedia) (map[string]string, bool, error) {
	if !ValidatePackID(packID) || strings.TrimSpace(itemID) == "" {
		return nil, false, nil
	}
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()

	dest := CachePath(dataDir, itemID, packID)
	f, err := os.Open(dest)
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
	sanMedia := SanitizeCacheMedia(m, nil)
	modelVer := packModelVersion(packID)
	if rec.Version != translationCacheVersion || rec.PackID != packID || rec.ModelVersion != modelVer ||
		rec.VocabMode != VocabModeFull || rec.Media != sanMedia {
		return nil, false, nil
	}
	if rec.Entries == nil {
		rec.Entries = map[string]string{}
	}
	sum := sha256.Sum256(raw)
	baseHex := hex.EncodeToString(sum[:])
	applied, deltaBytes, cleanDelta := applyDeltaFile(deltaCachePath(dest), &rec, baseHex, maxTranslationCacheSize-int64(len(raw)))

	if cleanDelta {
		if info, serr := f.Stat(); serr == nil {
			putCacheStateLocked(dest, &cacheWriteState{
				media:        sanMedia,
				modelVersion: modelVer,
				generation:   rec.Generation,
				baseSha256:   baseHex,
				canonicalSz:  info.Size(),
				canonicalMod: info.ModTime().UnixNano(),
				entries:      maps.Clone(rec.Entries),
				deltaEntries: applied,
				deltaBytes:   deltaBytes,
			})
		}
	} else {
		delete(cacheStates, dest)
	}
	return rec.Entries, true, nil
}

func SaveCache(dataDir, itemID, packID string, m model.PodcastEpisodeMedia, entries map[string]string) error {
	return SaveCacheIf(dataDir, itemID, packID, m, entries, nil)
}

func canAppendDeltaLocked(dest, deltaPath string, prev *cacheWriteState, sanMedia model.PodcastEpisodeMedia, modelVer string) bool {
	if prev == nil || prev.media != sanMedia || prev.modelVersion != modelVer {
		return false
	}
	cInfo, err := os.Stat(dest)
	if err != nil || cInfo.Size() != prev.canonicalSz || cInfo.ModTime().UnixNano() != prev.canonicalMod {
		return false
	}
	if prev.deltaEntries > 0 {
		dInfo, derr := os.Stat(deltaPath)
		if derr != nil || dInfo.Size() != prev.deltaBytes {
			return false
		}
	}
	return true
}

func encodeDeltaPayload(includeHeader bool, hdr deltaHeader, changed []deltaEntry) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(len(changed) * 96)
	if includeHeader {
		hb, err := json.Marshal(hdr)
		if err != nil {
			return nil, err
		}
		buf.Write(hb)
		buf.WriteByte('\n')
	}
	for _, e := range changed {
		eb, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		buf.Write(eb)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func appendDeltaBytes(deltaPath string, createFresh bool, payload []byte) (int64, error) {
	flags := os.O_WRONLY | os.O_APPEND
	if createFresh {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(deltaPath, flags, 0o644)
	if err != nil {
		return 0, err
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		return 0, err
	}
	info, serr := f.Stat()
	if err := f.Close(); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	return info.Size(), nil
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

	sanMedia := SanitizeCacheMedia(m, nil)
	modelVer := packModelVersion(packID)
	itemHash := itemIDHash(itemID)
	dest := CachePath(dataDir, itemID, packID)
	deltaPath := deltaCachePath(dest)

	if prev := cacheStates[dest]; canAppendDeltaLocked(dest, deltaPath, prev, sanMedia, modelVer) {
		overlap := 0
		var changed []deltaEntry
		for k, v := range entries {
			if k == "" || v == "" {
				continue
			}
			if old, existed := prev.entries[k]; existed {
				overlap++
				if old == v {
					continue
				}
			}
			changed = append(changed, deltaEntry{Key: k, Text: v})
		}
		hasDeletes := overlap < len(prev.entries)
		if !hasDeletes && len(changed) == 0 {
			cacheStateTick++
			prev.lastUseTick = cacheStateTick
			return nil
		}
		if !hasDeletes && len(changed) > 0 {
			createFresh := prev.deltaEntries == 0
			hdr := deltaHeader{
				Version:      translationCacheVersion,
				Generation:   prev.generation,
				ItemHash:     itemHash,
				Media:        sanMedia,
				PackID:       packID,
				ModelVersion: modelVer,
				VocabMode:    VocabModeFull,
				BaseSHA256:   prev.baseSha256,
			}
			payload, err := encodeDeltaPayload(createFresh, hdr, changed)
			if err != nil {
				return err
			}
			nextDeltaEntries := prev.deltaEntries + len(changed)
			nextDeltaBytes := prev.deltaBytes + int64(len(payload))
			compactEntryLimit := max(len(prev.entries)/2, deltaCompactMinEntries)
			compactByteLimit := max(prev.canonicalSz, int64(deltaCompactMinBytes))
			if nextDeltaEntries < compactEntryLimit && nextDeltaBytes < compactByteLimit && prev.canonicalSz+nextDeltaBytes <= maxTranslationCacheSize {
				newSize, aerr := appendDeltaBytes(deltaPath, createFresh, payload)
				if aerr == nil {
					for _, e := range changed {
						prev.entries[e.Key] = e.Text
					}
					prev.deltaEntries = nextDeltaEntries
					prev.deltaBytes = newSize
					cacheStateTick++
					prev.lastUseTick = cacheStateTick
					return nil
				}
			}
		}
	}

	cp := make(map[string]string, len(entries))
	for k, v := range entries {
		if k != "" && v != "" {
			cp[k] = v
		}
	}
	gen := uuid.NewString()
	data, err := json.Marshal(CacheRecord{
		Version:      translationCacheVersion,
		Generation:   gen,
		ItemHash:     itemHash,
		Media:        sanMedia,
		PackID:       packID,
		ModelVersion: modelVer,
		VocabMode:    VocabModeFull,
		Entries:      cp,
	})
	if err != nil {
		return err
	}
	if err := media.WriteFileAtomic(CacheDir(dataDir), ".trans-*.tmp", dest, data); err != nil {
		return err
	}
	if rerr := os.Remove(deltaPath); rerr != nil && !os.IsNotExist(rerr) {
		delete(cacheStates, dest)
		return rerr
	}

	sum := sha256.Sum256(data)
	var modNano int64
	if info, serr := os.Stat(dest); serr == nil {
		modNano = info.ModTime().UnixNano()
	}
	putCacheStateLocked(dest, &cacheWriteState{
		media:        sanMedia,
		modelVersion: modelVer,
		generation:   gen,
		baseSha256:   hex.EncodeToString(sum[:]),
		canonicalSz:  int64(len(data)),
		canonicalMod: modNano,
		entries:      cp,
	})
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
		delete(cacheStates, p)
		for _, path := range [2]string{p, deltaCachePath(p)} {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type managedCacheGroup struct {
	canonicalPath string
	deltaPath     string
	totalBytes    int64
	hasCanonical  bool
	protected     bool
}

func walkManagedCaches(dataDir string, protectedItemIDs []string, fn func(managedCacheGroup)) {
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
	groups := map[string]*managedCacheGroup{}
	var order []string
	getGroup := func(hash, packID string) *managedCacheGroup {
		key := hash + "." + packID
		if g, ok := groups[key]; ok {
			return g
		}
		g := &managedCacheGroup{protected: protected[hash]}
		groups[key] = g
		order = append(order, key)
		return g
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if hash, packID, ok := parseCacheFileName(name); ok {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				g := getGroup(hash, packID)
				g.canonicalPath = filepath.Join(dir, name)
				g.hasCanonical = true
				g.totalBytes += info.Size()
			}
			continue
		}
		if hash, packID, ok := parseDeltaFileName(name); ok {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				g := getGroup(hash, packID)
				g.deltaPath = filepath.Join(dir, name)
				g.totalBytes += info.Size()
			}
		}
	}
	for _, key := range order {
		fn(*groups[key])
	}
}

func CacheStats(dataDir string, protectedItemIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	walkManagedCaches(dataDir, protectedItemIDs, func(g managedCacheGroup) {
		if g.hasCanonical {
			totalCount++
			if !g.protected {
				reclaimCount++
			}
		}
		totalBytes += g.totalBytes
		if !g.protected {
			reclaimBytes += g.totalBytes
		}
	})
	return
}

func CleanupCache(dataDir string, protectedItemIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	cacheWriteMu.Lock()
	defer cacheWriteMu.Unlock()
	walkManagedCaches(dataDir, protectedItemIDs, func(g managedCacheGroup) {
		if g.protected {
			if g.hasCanonical {
				skipped++
			}
			return
		}
		if g.canonicalPath != "" {
			delete(cacheStates, g.canonicalPath)
		}
		var groupErr error
		for _, p := range [2]string{g.canonicalPath, g.deltaPath} {
			if p == "" {
				continue
			}
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				if groupErr == nil {
					groupErr = err
				}
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		if groupErr != nil {
			return
		}
		if g.hasCanonical {
			removed++
		}
		freedBytes += g.totalBytes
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
