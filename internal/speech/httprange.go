package speech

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

	"github.com/google/uuid"
)

const (
	rangeBlockSize     = 64 * 1024  // 64 KiB cache block
	rangeReadAhead     = 256 * 1024 // 256 KiB per HTTP Range fetch
	rangeMaxBlocks     = 128        // up to 8 MiB cached in memory
	maxNoRangeSpoolLen = 256 << 20  // 256 MiB cap for non-Range server temp spool
	httpMediaTimeout   = 20 * time.Second
)

var (
	errNeedsFFmpeg = errors.New("audio format requires ffmpeg fallback")
	errHTTPStatus  = errors.New("unexpected media HTTP status")
)

type rangeBlock struct {
	data []byte
	tick uint64
}

// httpRangeReader provides a context-aware io.ReadSeeker over an HTTP(S) media
// URL without downloading the entire file upfront when the server supports
// HTTP Range requests. For servers that ignore Range (200 OK), it spools on
// demand into a bounded temporary file so sequential and backward seeks still work.
type httpRangeReader struct {
	url           string
	userAgent     string
	client        *http.Client
	dataDir       string
	ctx           context.Context
	contentType   string
	totalSize     int64 // -1 if unknown
	supportsRange bool
	pos           int64

	// Block LRU cache for Range-capable servers.
	blocks map[int64]*rangeBlock
	tick   uint64

	// On-demand spool for servers that do not support Range.
	spoolFile *os.File
	spoolPath string
	spoolLen  int64
	spoolDone bool
	liveResp  *http.Response
}

func newMediaHTTPClient(cfg Config, targetURL string) *http.Client {
	var base *http.Transport
	if isLoopbackHTTPURL(targetURL) {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil
		base = t
	} else if cfg.Transport != nil {
		if t, ok := cfg.Transport.(*http.Transport); ok {
			base = t.Clone()
		} else {
			return &http.Client{Transport: cfg.Transport}
		}
	} else {
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	base.DisableCompression = true
	base.ResponseHeaderTimeout = httpMediaTimeout
	return &http.Client{Transport: base}
}

func openHTTPRangeReader(ctx context.Context, cfg Config, rawURL string) (*httpRangeReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := &httpRangeReader{
		url:       rawURL,
		userAgent: cfg.UserAgent,
		client:    newMediaHTTPClient(cfg, rawURL),
		dataDir:   cfg.DataDir,
		ctx:       ctx,
		totalSize: -1,
		blocks:    make(map[int64]*rangeBlock),
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", rangeBlockSize-1))

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	r.contentType = strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if isHLSContentType(r.contentType) {
		_ = resp.Body.Close()
		return nil, errNeedsFFmpeg
	}

	switch resp.StatusCode {
	case http.StatusPartialContent:
		total, ok := parseContentRangeTotal(resp.Header.Get("Content-Range"))
		if !ok || total <= 0 {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("%w: invalid Content-Range %q", errNeedsFFmpeg, resp.Header.Get("Content-Range"))
		}
		initial, rerr := readAllWithContext(ctx, resp.Body, rangeBlockSize+1)
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, rerr
		}
		if len(initial) == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		if looksLikeHLSPlaylist(initial) {
			return nil, errNeedsFFmpeg
		}
		r.supportsRange = true
		r.totalSize = total
		r.putBlock(0, initial)
		return r, nil

	case http.StatusOK:
		if resp.ContentLength > 0 {
			r.totalSize = resp.ContentLength
		}
		// Read up to 64 KiB to probe format and keep resp.Body open for on-demand spooling.
		probe := make([]byte, rangeBlockSize)
		n, rerr := readAtMostWithContext(ctx, resp.Body, probe)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			_ = resp.Body.Close()
			return nil, rerr
		}
		if n == 0 {
			_ = resp.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		if looksLikeHLSPlaylist(probe[:n]) {
			_ = resp.Body.Close()
			return nil, errNeedsFFmpeg
		}
		if err := r.initSpool(probe[:n], errors.Is(rerr, io.EOF), resp); err != nil {
			_ = resp.Body.Close()
			_ = r.Close()
			return nil, err
		}
		return r, nil

	case http.StatusRequestedRangeNotSatisfiable:
		_ = resp.Body.Close()
		return nil, io.ErrUnexpectedEOF

	default:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: %d", errHTTPStatus, resp.StatusCode)
	}
}

func (r *httpRangeReader) setContext(ctx context.Context) {
	if ctx != nil {
		r.ctx = ctx
	}
}

func (r *httpRangeReader) initialBytes() []byte {
	if r.supportsRange {
		if blk, ok := r.blocks[0]; ok {
			out := make([]byte, len(blk.data))
			copy(out, blk.data)
			return out
		}
		return nil
	}
	if r.spoolFile == nil {
		return nil
	}
	n := min(r.spoolLen, int64(rangeBlockSize))
	out := make([]byte, n)
	got, _ := r.spoolFile.ReadAt(out, 0)
	return out[:got]
}

func (r *httpRangeReader) initSpool(initial []byte, eof bool, resp *http.Response) error {
	tmpDir := TempDir(r.dataDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	p := filepath.Join(tmpDir, "captions-spool-"+uuid.NewString()+".audio")
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(initial); err != nil {
		_ = f.Close()
		_ = os.Remove(p)
		return err
	}
	r.spoolFile = f
	r.spoolPath = p
	r.spoolLen = int64(len(initial))
	if eof {
		r.spoolDone = true
		r.totalSize = r.spoolLen
		_ = resp.Body.Close()
	} else {
		r.liveResp = resp
	}
	return nil
}

func (r *httpRangeReader) ensureSpooled(target int64) error {
	if r.spoolDone || target <= r.spoolLen {
		return nil
	}
	if target > maxNoRangeSpoolLen {
		return fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen)
	}
	if r.liveResp == nil {
		return io.ErrUnexpectedEOF
	}
	buf := make([]byte, 64*1024)
	for r.spoolLen < target && !r.spoolDone {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		n, rerr := r.liveResp.Body.Read(buf)
		if n > 0 {
			if r.spoolLen+int64(n) > maxNoRangeSpoolLen {
				return fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen)
			}
			if _, werr := r.spoolFile.WriteAt(buf[:n], r.spoolLen); werr != nil {
				return werr
			}
			r.spoolLen += int64(n)
		}
		if rerr == io.EOF {
			r.spoolDone = true
			r.totalSize = r.spoolLen
			_ = r.liveResp.Body.Close()
			r.liveResp = nil
			break
		}
		if rerr != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			return rerr
		}
	}
	return nil
}

func (r *httpRangeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if !r.supportsRange {
		if r.totalSize >= 0 && r.pos >= r.totalSize {
			return 0, io.EOF
		}
		if err := r.ensureSpooled(r.pos + int64(len(p))); err != nil {
			return 0, err
		}
		if r.pos >= r.spoolLen {
			if r.spoolDone {
				return 0, io.EOF
			}
			return 0, io.ErrUnexpectedEOF
		}
		n, err := r.spoolFile.ReadAt(p, r.pos)
		r.pos += int64(n)
		if err == io.EOF && n > 0 {
			return n, nil
		}
		return n, err
	}

	if r.totalSize >= 0 && r.pos >= r.totalSize {
		return 0, io.EOF
	}
	blkIdx := r.pos / rangeBlockSize
	blk, err := r.getBlock(blkIdx)
	if err != nil {
		return 0, err
	}
	off := int(r.pos - blkIdx*rangeBlockSize)
	if off >= len(blk.data) {
		return 0, io.EOF
	}
	n := copy(p, blk.data[off:])
	r.pos += int64(n)
	return n, nil
}

func (r *httpRangeReader) Seek(offset int64, whence int) (int64, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	var target int64
	switch whence {
	case io.SeekStart:
		target = offset
	case io.SeekCurrent:
		target = r.pos + offset
	case io.SeekEnd:
		if !r.supportsRange && !r.spoolDone {
			if r.totalSize > maxNoRangeSpoolLen {
				return 0, fmt.Errorf("%w: non-range seek-end exceeds spool limit", errNeedsFFmpeg)
			}
			if err := r.ensureSpooled(maxNoRangeSpoolLen); err != nil {
				return 0, err
			}
		}
		if r.totalSize < 0 {
			return 0, fmt.Errorf("%w: unknown remote media size", errNeedsFFmpeg)
		}
		target = r.totalSize + offset
	default:
		return 0, errors.New("invalid seek whence")
	}
	if target < 0 {
		return 0, errors.New("negative seek position")
	}
	r.pos = target
	return target, nil
}

func (r *httpRangeReader) getBlock(blkIdx int64) (*rangeBlock, error) {
	if blk, ok := r.blocks[blkIdx]; ok {
		r.tick++
		blk.tick = r.tick
		return blk, nil
	}
	start := blkIdx * rangeBlockSize
	if r.totalSize >= 0 && start >= r.totalSize {
		return &rangeBlock{}, nil
	}
	end := start + rangeReadAhead - 1
	if r.totalSize > 0 && end >= r.totalSize {
		end = r.totalSize - 1
	}

	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("%w: expected 206 for range %d-%d, got %d", errHTTPStatus, start, end, resp.StatusCode)
	}
	wantLen := int(end - start + 1)
	data, err := readAllWithContext(r.ctx, resp.Body, wantLen+1)
	if err != nil {
		return nil, err
	}
	if len(data) != wantLen {
		return nil, fmt.Errorf("short HTTP range body: got %d, want %d", len(data), wantLen)
	}
	for off := 0; off < len(data); off += rangeBlockSize {
		chunkEnd := min(off+rangeBlockSize, len(data))
		cp := make([]byte, chunkEnd-off)
		copy(cp, data[off:chunkEnd])
		r.putBlock(blkIdx+int64(off/rangeBlockSize), cp)
	}
	return r.blocks[blkIdx], nil
}

func (r *httpRangeReader) putBlock(idx int64, data []byte) {
	if len(r.blocks) >= rangeMaxBlocks {
		var oldestKey int64
		var oldestTick uint64 = ^uint64(0)
		for k, v := range r.blocks {
			if v.tick < oldestTick {
				oldestTick = v.tick
				oldestKey = k
			}
		}
		delete(r.blocks, oldestKey)
	}
	r.tick++
	r.blocks[idx] = &rangeBlock{data: data, tick: r.tick}
}

// openRangeStream opens a sequential HTTP stream starting at byte offset.
// For Range-capable servers, it issues a single Range GET from offset to EOF.
// For non-Range servers, it returns a reader backed by the on-demand spool.
func (r *httpRangeReader) openRangeStream(ctx context.Context, offset int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.supportsRange {
		return &spoolStreamReader{parent: r, ctx: ctx, pos: offset}, nil
	}
	if r.totalSize >= 0 && offset >= r.totalSize {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	if offset > 0 && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: expected 206 from offset %d, got %d", errHTTPStatus, offset, resp.StatusCode)
	}
	if offset == 0 && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: %d", errHTTPStatus, resp.StatusCode)
	}
	return resp.Body, nil
}

func (r *httpRangeReader) Close() error {
	if r == nil {
		return nil
	}
	if r.liveResp != nil {
		_ = r.liveResp.Body.Close()
		r.liveResp = nil
	}
	if r.spoolFile != nil {
		_ = r.spoolFile.Close()
		r.spoolFile = nil
	}
	if r.spoolPath != "" {
		_ = os.Remove(r.spoolPath)
		r.spoolPath = ""
	}
	r.blocks = nil
	return nil
}

type spoolStreamReader struct {
	parent *httpRangeReader
	ctx    context.Context
	pos    int64
}

func (s *spoolStreamReader) Read(p []byte) (int, error) {
	s.parent.setContext(s.ctx)
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if err := s.parent.ensureSpooled(s.pos + int64(len(p))); err != nil {
		return 0, err
	}
	if s.pos >= s.parent.spoolLen {
		if s.parent.spoolDone {
			return 0, io.EOF
		}
		return 0, io.ErrUnexpectedEOF
	}
	n, err := s.parent.spoolFile.ReadAt(p, s.pos)
	s.pos += int64(n)
	if err == io.EOF && n > 0 {
		return n, nil
	}
	return n, err
}

func (s *spoolStreamReader) Close() error { return nil }

func parseContentRangeTotal(hdr string) (int64, bool) {
	// Expected format: "bytes 0-65535/1234567"
	hdr = strings.TrimSpace(hdr)
	if !strings.HasPrefix(strings.ToLower(hdr), "bytes ") {
		return 0, false
	}
	slash := strings.LastIndexByte(hdr, '/')
	if slash < 0 || slash+1 >= len(hdr) {
		return 0, false
	}
	totalStr := strings.TrimSpace(hdr[slash+1:])
	if totalStr == "*" {
		return 0, false
	}
	total, err := strconv.ParseInt(totalStr, 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

func isHLSContentType(ct string) bool {
	return strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8")
}

func looksLikeHLSPlaylist(b []byte) bool {
	trimmed := bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	return bytes.HasPrefix(trimmed, []byte("#EXTM3U"))
}

func readAllWithContext(ctx context.Context, r io.Reader, limit int) ([]byte, error) {
	var out bytes.Buffer
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			if out.Len()+n > limit {
				return nil, errors.New("HTTP range response exceeded expected size")
			}
			out.Write(buf[:n])
		}
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
}

func readAtMostWithContext(ctx context.Context, r io.Reader, dst []byte) (int, error) {
	total := 0
	for total < len(dst) {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, err := r.Read(dst[total:])
		total += n
		if err != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			return total, err
		}
	}
	return total, nil
}
