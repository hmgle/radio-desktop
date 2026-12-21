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
	"sync"
	"sync/atomic"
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

// httpMediaReadTimeout bounds idle body reads so stalled HTTP media streams
// cannot hang indefinitely after headers arrive. Tests may override it.
var httpMediaReadTimeout = 20 * time.Second

var (
	errNeedsFFmpeg  = errors.New("audio format requires ffmpeg fallback")
	errHTTPStatus   = errors.New("unexpected media HTTP status")
	errMediaNetwork = errors.New("media network error")
)

type mediaNetworkError struct {
	msg string
	err error
}

func (e *mediaNetworkError) Error() string { return e.msg }
func (e *mediaNetworkError) Unwrap() error { return e.err }
func (e *mediaNetworkError) Is(target error) bool {
	return target == errMediaNetwork
}

func wrapMediaNetworkErr(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, errMediaNetwork) || errors.Is(err, errHTTPStatus) || errors.Is(err, errNeedsFFmpeg) {
		return err
	}
	detail := CleanText(RedactURLs(err.Error()))
	if detail == "" {
		detail = "network error"
	}
	msg := detail
	if op != "" {
		msg = fmt.Sprintf("%s: %s", op, detail)
	}
	return &mediaNetworkError{msg: msg, err: err}
}

type rangeBlock struct {
	data []byte
	tick uint64
}

// mediaStream is a sequential byte stream over an httpRangeReader that supports
// per-window context updates, immediate cancellation, and sticky transport errors.
type mediaStream interface {
	io.ReadCloser
	SetContext(ctx context.Context)
	Abort()
	Err() error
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
	expectedTotal int64 // Content-Length on 200 OK (-1 if unknown)
	supportsRange bool
	pos           int64
	probeHead     []byte
	lastReadErr   error

	// Block LRU cache for Range-capable servers.
	blocks   map[int64]*rangeBlock
	tick     uint64
	spoolBuf []byte

	// On-demand spool for servers that do not support Range.
	spoolFile  *os.File
	spoolPath  string
	spoolLen   int64
	spoolDone  bool
	spoolErr   error
	liveMu     sync.Mutex
	liveResp   *http.Response
	liveCancel context.CancelFunc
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
		url:           rawURL,
		userAgent:     cfg.UserAgent,
		client:        newMediaHTTPClient(cfg, rawURL),
		dataDir:       cfg.DataDir,
		ctx:           ctx,
		totalSize:     -1,
		expectedTotal: -1,
		blocks:        make(map[int64]*rangeBlock),
	}

	reqCtx, reqCancel := context.WithCancel(context.Background())
	stopOpen := context.AfterFunc(ctx, reqCancel)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		stopOpen()
		reqCancel()
		return nil, wrapMediaNetworkErr("invalid media URL", err)
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", rangeBlockSize-1))

	resp, err := r.client.Do(req)
	stopOpen()
	if err != nil {
		reqCancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, wrapMediaNetworkErr("media request failed", err)
	}
	r.contentType = strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if isHLSContentType(r.contentType) {
		_ = resp.Body.Close()
		reqCancel()
		return nil, errNeedsFFmpeg
	}

	switch resp.StatusCode {
	case http.StatusPartialContent:
		segEnd, total, verr := validatePartialResponse(resp, 0, -1)
		if verr != nil {
			_ = resp.Body.Close()
			reqCancel()
			return nil, verr
		}
		wantLen := int(segEnd + 1)
		if wantLen > rangeBlockSize {
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("HTTP range response exceeded requested window", io.ErrUnexpectedEOF)
		}
		initial, rerr := readExactBody(ctx, resp.Body, reqCancel, wantLen)
		_ = resp.Body.Close()
		reqCancel()
		if rerr != nil {
			return nil, rerr
		}
		if len(initial) == 0 {
			return nil, wrapMediaNetworkErr("empty HTTP range response", io.ErrUnexpectedEOF)
		}
		if looksLikeHLSPlaylist(initial) {
			return nil, errNeedsFFmpeg
		}
		r.supportsRange = true
		r.totalSize = total
		r.probeHead = make([]byte, len(initial))
		copy(r.probeHead, initial)
		if len(initial) == r.expectedBlockLen(0) {
			r.putBlock(0, initial)
		}
		return r, nil

	case http.StatusOK:
		if resp.ContentLength >= 0 {
			r.expectedTotal = resp.ContentLength
			if resp.ContentLength > 0 {
				r.totalSize = resp.ContentLength
			}
		}
		// Read up to 64 KiB to probe format and keep resp.Body open for on-demand spooling.
		probe := make([]byte, rangeBlockSize)
		n, rerr := readAtMostBody(ctx, resp.Body, reqCancel, probe)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			_ = resp.Body.Close()
			reqCancel()
			return nil, rerr
		}
		eof := errors.Is(rerr, io.EOF)
		if eof && r.expectedTotal >= 0 && int64(n) != r.expectedTotal {
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
		}
		if n == 0 {
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("empty HTTP response", io.ErrUnexpectedEOF)
		}
		if looksLikeHLSPlaylist(probe[:n]) {
			_ = resp.Body.Close()
			reqCancel()
			return nil, errNeedsFFmpeg
		}
		r.probeHead = make([]byte, n)
		copy(r.probeHead, probe[:n])
		if err := r.initSpool(probe[:n], eof, resp, reqCancel); err != nil {
			_ = resp.Body.Close()
			reqCancel()
			_ = r.Close()
			return nil, err
		}
		return r, nil

	case http.StatusRequestedRangeNotSatisfiable:
		_ = resp.Body.Close()
		reqCancel()
		return nil, fmt.Errorf("%w: %d", errHTTPStatus, resp.StatusCode)

	default:
		_ = resp.Body.Close()
		reqCancel()
		return nil, fmt.Errorf("%w: %d", errHTTPStatus, resp.StatusCode)
	}
}

func (r *httpRangeReader) setContext(ctx context.Context) {
	if ctx != nil {
		r.ctx = ctx
	}
}

func (r *httpRangeReader) clearLastErr() {
	r.lastReadErr = nil
}

func (r *httpRangeReader) lastErr() error {
	if r == nil {
		return nil
	}
	if r.spoolErr != nil {
		return r.spoolErr
	}
	return r.lastReadErr
}

func (r *httpRangeReader) recordReadErr(err error) error {
	if err != nil && !errors.Is(err, io.EOF) {
		r.lastReadErr = err
	}
	return err
}

func (r *httpRangeReader) expectedBlockLen(blkIdx int64) int {
	if r.totalSize < 0 {
		return rangeBlockSize
	}
	start := blkIdx * rangeBlockSize
	if start >= r.totalSize {
		return 0
	}
	rem := r.totalSize - start
	if rem < rangeBlockSize {
		return int(rem)
	}
	return rangeBlockSize
}

func (r *httpRangeReader) initialBytes() []byte {
	if len(r.probeHead) > 0 {
		out := make([]byte, len(r.probeHead))
		copy(out, r.probeHead)
		return out
	}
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

func (r *httpRangeReader) initSpool(initial []byte, eof bool, resp *http.Response, reqCancel context.CancelFunc) error {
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
		reqCancel()
	} else {
		r.liveResp = resp
		r.liveMu.Lock()
		r.liveCancel = reqCancel
		r.liveMu.Unlock()
	}
	return nil
}

func (r *httpRangeReader) ensureSpooled(target int64) error {
	if r.spoolErr != nil {
		return r.spoolErr
	}
	if r.spoolDone || target <= r.spoolLen {
		return nil
	}
	if target > maxNoRangeSpoolLen {
		return fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen)
	}
	if r.liveResp == nil {
		r.spoolErr = wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
		return r.spoolErr
	}
	if len(r.spoolBuf) == 0 {
		r.spoolBuf = make([]byte, 64*1024)
	}
	buf := r.spoolBuf
	for r.spoolLen < target && !r.spoolDone {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		r.liveMu.Lock()
		cancel := r.liveCancel
		r.liveMu.Unlock()
		n, rerr := readBodyOnce(r.ctx, r.liveResp.Body, cancel, buf)
		if n > 0 {
			if r.spoolLen+int64(n) > maxNoRangeSpoolLen {
				r.closeLiveResp()
				r.spoolErr = fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen)
				return r.spoolErr
			}
			if _, werr := r.spoolFile.WriteAt(buf[:n], r.spoolLen); werr != nil {
				return werr
			}
			r.spoolLen += int64(n)
			if r.expectedTotal >= 0 && r.spoolLen > r.expectedTotal {
				r.closeLiveResp()
				r.spoolErr = wrapMediaNetworkErr("HTTP response exceeded Content-Length", io.ErrUnexpectedEOF)
				return r.spoolErr
			}
		}
		if rerr == io.EOF {
			r.closeLiveResp()
			if r.expectedTotal >= 0 && r.spoolLen != r.expectedTotal {
				r.spoolErr = wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
				return r.spoolErr
			}
			r.spoolDone = true
			r.totalSize = r.spoolLen
			break
		}
		if rerr != nil {
			r.closeLiveResp()
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			r.spoolErr = wrapMediaNetworkErr("media stream read failed", rerr)
			return r.spoolErr
		}
	}
	return nil
}

func (r *httpRangeReader) abortLive() {
	r.liveMu.Lock()
	cancel := r.liveCancel
	r.liveMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *httpRangeReader) closeLiveResp() {
	r.liveMu.Lock()
	cancel := r.liveCancel
	r.liveCancel = nil
	r.liveMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if r.liveResp != nil {
		_ = r.liveResp.Body.Close()
		r.liveResp = nil
	}
}

func (r *httpRangeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, r.recordReadErr(err)
	}
	if !r.supportsRange {
		if r.spoolErr != nil {
			return 0, r.recordReadErr(r.spoolErr)
		}
		if r.spoolDone && r.pos >= r.spoolLen {
			return 0, io.EOF
		}
		if err := r.ensureSpooled(r.pos + int64(len(p))); err != nil {
			return 0, r.recordReadErr(err)
		}
		if r.pos >= r.spoolLen {
			if r.spoolDone {
				return 0, io.EOF
			}
			return 0, r.recordReadErr(wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF))
		}
		n, err := r.spoolFile.ReadAt(p, r.pos)
		r.pos += int64(n)
		if err == io.EOF && n > 0 {
			return n, nil
		}
		if err != nil && err != io.EOF {
			return n, r.recordReadErr(err)
		}
		return n, err
	}

	if r.totalSize >= 0 && r.pos >= r.totalSize {
		return 0, io.EOF
	}
	blkIdx := r.pos / rangeBlockSize
	blk, err := r.getBlock(blkIdx)
	if err != nil {
		return 0, r.recordReadErr(err)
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
		return 0, r.recordReadErr(err)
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
				return 0, r.recordReadErr(err)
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
	wantTarget := r.expectedBlockLen(blkIdx)
	if wantTarget <= 0 {
		return &rangeBlock{}, nil
	}

	blkStart := blkIdx * rangeBlockSize
	readAheadEnd := blkStart + rangeReadAhead - 1
	if r.totalSize > 0 && readAheadEnd >= r.totalSize {
		readAheadEnd = r.totalSize - 1
	}

	var assembled []byte
	cur := blkStart
	// Loop to handle servers that legitimately cap each 206 response below
	// rangeReadAhead or even below rangeBlockSize.
	for len(assembled) < wantTarget {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		reqCtx, reqCancel := context.WithCancel(context.Background())
		stopReq := context.AfterFunc(r.ctx, reqCancel)

		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, r.url, nil)
		if err != nil {
			stopReq()
			reqCancel()
			return nil, wrapMediaNetworkErr("invalid media URL", err)
		}
		req.Header.Set("User-Agent", r.userAgent)
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", cur, readAheadEnd))

		resp, err := r.client.Do(req)
		stopReq()
		if err != nil {
			reqCancel()
			if r.ctx.Err() != nil {
				return nil, r.ctx.Err()
			}
			return nil, wrapMediaNetworkErr("media range request failed", err)
		}

		if resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			reqCancel()
			return nil, fmt.Errorf("%w: expected 206 for range %d-%d, got %d", errHTTPStatus, cur, readAheadEnd, resp.StatusCode)
		}
		segEnd, _, verr := validatePartialResponse(resp, cur, r.totalSize)
		if verr != nil {
			_ = resp.Body.Close()
			reqCancel()
			return nil, verr
		}
		if segEnd > readAheadEnd {
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("HTTP range response exceeded requested end", io.ErrUnexpectedEOF)
		}
		segLen := int(segEnd - cur + 1)
		segData, rerr := readExactBody(r.ctx, resp.Body, reqCancel, segLen)
		_ = resp.Body.Close()
		reqCancel()
		if rerr != nil {
			return nil, rerr
		}
		if len(segData) == 0 {
			return nil, wrapMediaNetworkErr("empty HTTP range segment", io.ErrUnexpectedEOF)
		}
		assembled = append(assembled, segData...)
		cur = segEnd + 1
		if cur >= r.totalSize {
			break
		}
	}

	if len(assembled) < wantTarget {
		return nil, wrapMediaNetworkErr("truncated HTTP range block", io.ErrUnexpectedEOF)
	}
	for off := 0; off < len(assembled); off += rangeBlockSize {
		idx := blkIdx + int64(off/rangeBlockSize)
		expLen := r.expectedBlockLen(idx)
		if expLen <= 0 || off+expLen > len(assembled) {
			break
		}
		cp := make([]byte, expLen)
		copy(cp, assembled[off:off+expLen])
		r.putBlock(idx, cp)
	}
	return r.blocks[blkIdx], nil
}

func (r *httpRangeReader) putBlock(idx int64, data []byte) {
	if r.blocks == nil {
		r.blocks = make(map[int64]*rangeBlock)
	}
	r.tick++
	if existing, ok := r.blocks[idx]; ok {
		existing.data = data
		existing.tick = r.tick
		return
	}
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
	r.blocks[idx] = &rangeBlock{data: data, tick: r.tick}
}

// openRangeStream opens a sequential, integrity-checked byte stream starting at
// byte offset. For Range-capable servers, it serves cached blocks when available
// and transparently continues across valid capped 206 segments while treating
// truncated segments or transport errors as hard non-EOF failures.
func (r *httpRangeReader) openRangeStream(ctx context.Context, offset int64) (mediaStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.supportsRange {
		return &spoolStreamReader{parent: r, ctx: ctx, pos: offset}, nil
	}
	if r.totalSize >= 0 && offset >= r.totalSize {
		return &eofMediaStream{}, nil
	}
	return &rangeStreamReader{
		parent:  r,
		readCtx: ctx,
		pos:     offset,
		segEnd:  -1,
	}, nil
}

func (r *httpRangeReader) Close() error {
	if r == nil {
		return nil
	}
	r.closeLiveResp()
	if r.spoolFile != nil {
		_ = r.spoolFile.Close()
		r.spoolFile = nil
	}
	if r.spoolPath != "" {
		_ = os.Remove(r.spoolPath)
		r.spoolPath = ""
	}
	r.blocks = nil
	r.probeHead = nil
	return nil
}

type eofMediaStream struct{}

func (e *eofMediaStream) Read([]byte) (int, error)   { return 0, io.EOF }
func (e *eofMediaStream) Close() error               { return nil }
func (e *eofMediaStream) SetContext(context.Context) {}
func (e *eofMediaStream) Abort()                     {}
func (e *eofMediaStream) Err() error                 { return nil }

type rangeStreamReader struct {
	parent  *httpRangeReader
	pos     int64
	segEnd  int64
	sticky  error
	readCtx context.Context

	mu        sync.Mutex
	body      io.ReadCloser
	reqCancel context.CancelFunc
	closed    bool
}

func (s *rangeStreamReader) SetContext(ctx context.Context) {
	if ctx != nil {
		s.readCtx = ctx
	}
}

func (s *rangeStreamReader) Err() error {
	return s.sticky
}

func (s *rangeStreamReader) Abort() {
	s.mu.Lock()
	cancel := s.reqCancel
	body := s.body
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
}

func (s *rangeStreamReader) closeSegment() {
	s.mu.Lock()
	cancel := s.reqCancel
	body := s.body
	s.reqCancel = nil
	s.body = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
	s.segEnd = -1
}

func (s *rangeStreamReader) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.closeSegment()
	return nil
}

func (s *rangeStreamReader) openNextSegment(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reqCtx, reqCancel := context.WithCancel(context.Background())
	stopOpen := context.AfterFunc(ctx, reqCancel)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.parent.url, nil)
	if err != nil {
		stopOpen()
		reqCancel()
		return wrapMediaNetworkErr("invalid media URL", err)
	}
	req.Header.Set("User-Agent", s.parent.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", s.pos))

	resp, err := s.parent.client.Do(req)
	stopOpen()
	if err != nil {
		reqCancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return wrapMediaNetworkErr("media stream request failed", err)
	}

	var segEnd int64
	switch resp.StatusCode {
	case http.StatusPartialContent:
		var verr error
		segEnd, _, verr = validatePartialResponse(resp, s.pos, s.parent.totalSize)
		if verr != nil {
			_ = resp.Body.Close()
			reqCancel()
			return verr
		}
	case http.StatusOK:
		// Only accept 200 OK when starting at byte 0 and length matches totalSize.
		if s.pos != 0 || (resp.ContentLength >= 0 && resp.ContentLength != s.parent.totalSize) {
			_ = resp.Body.Close()
			reqCancel()
			return fmt.Errorf("%w: expected 206 from offset %d, got 200", errHTTPStatus, s.pos)
		}
		segEnd = s.parent.totalSize - 1
	default:
		_ = resp.Body.Close()
		reqCancel()
		return fmt.Errorf("%w: expected 206 from offset %d, got %d", errHTTPStatus, s.pos, resp.StatusCode)
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = resp.Body.Close()
		reqCancel()
		return io.ErrClosedPipe
	}
	s.body = resp.Body
	s.reqCancel = reqCancel
	s.mu.Unlock()
	s.segEnd = segEnd
	return nil
}

func (s *rangeStreamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.sticky != nil {
		return 0, s.sticky
	}
	ctx := s.readCtx
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if s.parent.totalSize >= 0 && s.pos >= s.parent.totalSize {
			return 0, io.EOF
		}

		s.mu.Lock()
		body := s.body
		reqCancel := s.reqCancel
		s.mu.Unlock()

		// Serve already-cached probe/range blocks without issuing a duplicate request.
		if body == nil {
			blkIdx := s.pos / rangeBlockSize
			if blk, ok := s.parent.blocks[blkIdx]; ok {
				off := int(s.pos - blkIdx*rangeBlockSize)
				if off < len(blk.data) {
					n := copy(p, blk.data[off:])
					s.pos += int64(n)
					return n, nil
				}
			}
			if err := s.openNextSegment(ctx); err != nil {
				if ctx.Err() == nil {
					s.sticky = err
				}
				return 0, err
			}
			s.mu.Lock()
			body = s.body
			reqCancel = s.reqCancel
			s.mu.Unlock()
		}

		n, rerr := readBodyOnce(ctx, body, reqCancel, p)
		if n > 0 {
			s.pos += int64(n)
			if s.pos > s.segEnd+1 {
				s.closeSegment()
				s.sticky = wrapMediaNetworkErr("HTTP range segment exceeded Content-Range", io.ErrUnexpectedEOF)
				return 0, s.sticky
			}
		}

		if rerr == nil {
			if n > 0 {
				return n, nil
			}
			continue
		}

		if errors.Is(rerr, io.EOF) {
			expectedEnd := s.segEnd + 1
			s.closeSegment()
			if s.pos < expectedEnd {
				s.sticky = wrapMediaNetworkErr("truncated HTTP range stream", io.ErrUnexpectedEOF)
				return 0, s.sticky
			}
			if s.pos >= s.parent.totalSize {
				return n, io.EOF
			}
			// Valid capped 206 segment completed cleanly; continue with next range.
			if n > 0 {
				return n, nil
			}
			continue
		}

		s.closeSegment()
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		s.sticky = wrapMediaNetworkErr("media stream read failed", rerr)
		return 0, s.sticky
	}
}

type spoolStreamReader struct {
	parent *httpRangeReader
	ctx    context.Context
	pos    int64
	sticky error
}

func (s *spoolStreamReader) SetContext(ctx context.Context) {
	if ctx != nil {
		s.ctx = ctx
	}
}

func (s *spoolStreamReader) Abort() {
	if s.parent != nil {
		s.parent.abortLive()
	}
}

func (s *spoolStreamReader) Err() error {
	if s.sticky != nil {
		return s.sticky
	}
	return s.parent.lastErr()
}

func (s *spoolStreamReader) Read(p []byte) (int, error) {
	if s.sticky != nil {
		return 0, s.sticky
	}
	s.parent.setContext(s.ctx)
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if err := s.parent.ensureSpooled(s.pos + int64(len(p))); err != nil {
		if s.ctx.Err() == nil {
			s.sticky = err
		}
		return 0, err
	}
	if s.pos >= s.parent.spoolLen {
		if s.parent.spoolDone {
			return 0, io.EOF
		}
		s.sticky = wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
		return 0, s.sticky
	}
	n, err := s.parent.spoolFile.ReadAt(p, s.pos)
	s.pos += int64(n)
	if err == io.EOF && n > 0 {
		return n, nil
	}
	if err != nil && err != io.EOF {
		s.sticky = err
	}
	return n, err
}

func (s *spoolStreamReader) Close() error { return nil }

func parseContentRange(hdr string) (start, end, total int64, ok bool) {
	// Expected format: "bytes <start>-<end>/<total>"
	hdr = strings.TrimSpace(hdr)
	if len(hdr) < 6 || !strings.EqualFold(hdr[:6], "bytes ") {
		return 0, 0, 0, false
	}
	spec := strings.TrimSpace(hdr[6:])
	slash := strings.IndexByte(spec, '/')
	if slash <= 0 || slash != strings.LastIndexByte(spec, '/') || slash+1 >= len(spec) {
		return 0, 0, 0, false
	}
	rangePart := strings.TrimSpace(spec[:slash])
	totalStr := strings.TrimSpace(spec[slash+1:])
	if totalStr == "*" {
		return 0, 0, 0, false
	}
	dash := strings.IndexByte(rangePart, '-')
	if dash <= 0 || dash != strings.LastIndexByte(rangePart, '-') || dash+1 >= len(rangePart) {
		return 0, 0, 0, false
	}
	var err error
	start, err = strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(strings.TrimSpace(rangePart[dash+1:]), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false
	}
	total, err = strconv.ParseInt(totalStr, 10, 64)
	if err != nil || total <= 0 || end >= total {
		return 0, 0, 0, false
	}
	return start, end, total, true
}

func validatePartialResponse(resp *http.Response, wantStart, knownTotal int64) (segEnd, total int64, err error) {
	hdr := resp.Header.Get("Content-Range")
	start, end, total, ok := parseContentRange(hdr)
	if !ok {
		return 0, 0, wrapMediaNetworkErr("invalid Content-Range header", fmt.Errorf("%q", hdr))
	}
	if start != wantStart {
		return 0, 0, wrapMediaNetworkErr("unexpected Content-Range start", fmt.Errorf("got %d, want %d", start, wantStart))
	}
	if knownTotal > 0 && total != knownTotal {
		return 0, 0, wrapMediaNetworkErr("remote media size changed", fmt.Errorf("got %d, want %d", total, knownTotal))
	}
	segLen := end - start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != segLen {
		return 0, 0, wrapMediaNetworkErr("Content-Length does not match Content-Range", fmt.Errorf("got %d, want %d", resp.ContentLength, segLen))
	}
	return end, total, nil
}

func isHLSContentType(ct string) bool {
	return strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8")
}

func looksLikeHLSPlaylist(b []byte) bool {
	trimmed := bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	return bytes.HasPrefix(trimmed, []byte("#EXTM3U"))
}

// readBodyOnce reads once from an HTTP response body with both caller-context
// cancellation and a per-read idle stall timeout watchdog.
// A finished atomic latch guarantees that once body.Read returns normally, a
// concurrently firing timeout or cancellation callback cannot close the live body.
func readBodyOnce(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var finished atomic.Bool
	var timedOut atomic.Bool
	abort := func(isTimeout bool) {
		if !finished.CompareAndSwap(false, true) {
			return
		}
		if isTimeout {
			timedOut.Store(true)
		}
		if reqCancel != nil {
			reqCancel()
		}
		if body != nil {
			_ = body.Close()
		}
	}
	stopCtx := context.AfterFunc(ctx, func() { abort(false) })
	var timer *time.Timer
	if timeout := httpMediaReadTimeout; timeout > 0 {
		timer = time.AfterFunc(timeout, func() { abort(true) })
	}
	n, err := body.Read(p)
	won := finished.CompareAndSwap(false, true)
	if timer != nil {
		timer.Stop()
	}
	stopCtx()
	if !won {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if timedOut.Load() {
			return n, wrapMediaNetworkErr("media read timed out", ErrTimeout)
		}
	}
	if ctx.Err() != nil {
		return n, ctx.Err()
	}
	return n, err
}

// readExactBody reads exactly wantLen bytes from an HTTP response body and
// confirms clean EOF immediately thereafter.
func readExactBody(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, wantLen int) ([]byte, error) {
	out := make([]byte, wantLen)
	got := 0
	for got < wantLen {
		n, err := readBodyOnce(ctx, body, reqCancel, out[got:])
		got += n
		if err == io.EOF {
			if got < wantLen {
				return nil, wrapMediaNetworkErr("truncated HTTP range response", io.ErrUnexpectedEOF)
			}
			return out, nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, wrapMediaNetworkErr("media read failed", err)
		}
	}
	// Verify no trailing bytes exceed the declared Content-Range length.
	var extra [1]byte
	n, err := readBodyOnce(ctx, body, reqCancel, extra[:])
	if n > 0 {
		return nil, wrapMediaNetworkErr("HTTP range response exceeded Content-Range", io.ErrUnexpectedEOF)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, wrapMediaNetworkErr("media read failed", err)
	}
	return out, nil
}

func readAtMostBody(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, dst []byte) (int, error) {
	total := 0
	for total < len(dst) {
		n, err := readBodyOnce(ctx, body, reqCancel, dst[total:])
		total += n
		if err != nil {
			if ctx.Err() != nil {
				return total, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return total, io.EOF
			}
			return total, wrapMediaNetworkErr("media read failed", err)
		}
	}
	return total, nil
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
