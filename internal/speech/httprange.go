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
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"radio-desktop/internal/media"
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

func (e *mediaNetworkError) Error() string        { return e.msg }
func (e *mediaNetworkError) Unwrap() error        { return e.err }
func (e *mediaNetworkError) Is(target error) bool { return target == errMediaNetwork }

func wrapMediaNetworkErr(op string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, errMediaNetwork) || errors.Is(err, errHTTPStatus) || errors.Is(err, errNeedsFFmpeg) {
		return err
	}
	detail := CleanText(RedactURLs(err.Error()))
	if detail == "" {
		detail = "network error"
	}
	if op != "" {
		return &mediaNetworkError{msg: op + ": " + detail, err: err}
	}
	return &mediaNetworkError{msg: detail, err: err}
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

	blocks   map[int64]*rangeBlock
	tick     uint64
	spoolBuf []byte

	spoolFile  *os.File
	spoolPath  string
	spoolLen   int64
	spoolDone  bool
	spoolErr   error
	liveMu     sync.Mutex
	liveResp   *http.Response
	liveCancel context.CancelFunc
	liveWD     *media.BodyWatchdog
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

func (r *httpRangeReader) doRangeGet(ctx context.Context, rangeHeader, opErr string) (*http.Response, context.CancelFunc, error) {
	reqCtx, reqCancel := context.WithCancel(context.Background())
	stopOpen := context.AfterFunc(ctx, reqCancel)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, r.url, nil)
	if err != nil {
		stopOpen()
		reqCancel()
		return nil, nil, wrapMediaNetworkErr("invalid media URL", err)
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := r.client.Do(req)
	stopOpen()
	if err != nil {
		reqCancel()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, wrapMediaNetworkErr(opErr, err)
	}
	return resp, reqCancel, nil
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

	resp, reqCancel, err := r.doRangeGet(ctx, fmt.Sprintf("bytes=0-%d", rangeBlockSize-1), "media request failed")
	if err != nil {
		return nil, err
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
		r.probeHead = initial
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
		wd := media.NewBodyWatchdog(resp.Body, reqCancel, httpMediaReadTimeout, wrapMediaNetworkErr("media read timed out", ErrTimeout))
		probe := make([]byte, rangeBlockSize)
		n, rerr := readAtMostWD(ctx, wd, probe)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			wd.Close()
			_ = resp.Body.Close()
			reqCancel()
			return nil, rerr
		}
		eof := errors.Is(rerr, io.EOF)
		if eof && r.expectedTotal >= 0 && int64(n) != r.expectedTotal {
			wd.Close()
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
		}
		if n == 0 {
			wd.Close()
			_ = resp.Body.Close()
			reqCancel()
			return nil, wrapMediaNetworkErr("empty HTTP response", io.ErrUnexpectedEOF)
		}
		if looksLikeHLSPlaylist(probe[:n]) {
			wd.Close()
			_ = resp.Body.Close()
			reqCancel()
			return nil, errNeedsFFmpeg
		}
		r.probeHead = probe[:n]
		if err := r.initSpool(probe[:n], eof, resp, reqCancel, wd); err != nil {
			wd.Close()
			_ = resp.Body.Close()
			reqCancel()
			_ = r.Close()
			return nil, err
		}
		return r, nil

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

func (r *httpRangeReader) clearLastErr() { r.lastReadErr = nil }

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
	return int(min(r.totalSize-start, int64(rangeBlockSize)))
}

func (r *httpRangeReader) initialBytes() []byte {
	if len(r.probeHead) > 0 {
		return r.probeHead
	}
	if r.supportsRange {
		if blk, ok := r.blocks[0]; ok {
			return blk.data
		}
		return nil
	}
	if r.spoolFile == nil {
		return nil
	}
	out := make([]byte, min(r.spoolLen, int64(rangeBlockSize)))
	got, _ := r.spoolFile.ReadAt(out, 0)
	return out[:got]
}

func (r *httpRangeReader) initSpool(initial []byte, eof bool, resp *http.Response, reqCancel context.CancelFunc, wd *media.BodyWatchdog) error {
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
		wd.Close()
		_ = resp.Body.Close()
		reqCancel()
	} else {
		r.liveResp = resp
		r.liveWD = wd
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
	if r.liveResp == nil || r.liveWD == nil {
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
		n, rerr := r.liveWD.Read(r.ctx, buf)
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
	if r.liveWD != nil {
		r.liveWD.Close()
		r.liveWD = nil
	}
	if cancel != nil {
		cancel()
	}
	if r.liveResp != nil {
		_ = r.liveResp.Body.Close()
		r.liveResp = nil
	}
}

func (r *httpRangeReader) readSpoolAt(pos int64, p []byte) (int, error) {
	if r.spoolErr != nil {
		return 0, r.spoolErr
	}
	if r.spoolDone && pos >= r.spoolLen {
		return 0, io.EOF
	}
	if err := r.ensureSpooled(pos + int64(len(p))); err != nil {
		return 0, err
	}
	if pos >= r.spoolLen {
		if r.spoolDone {
			return 0, io.EOF
		}
		return 0, wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
	}
	n, err := r.spoolFile.ReadAt(p, pos)
	if err == io.EOF && n > 0 {
		return n, nil
	}
	return n, err
}

func (r *httpRangeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, r.recordReadErr(err)
	}
	if !r.supportsRange {
		n, err := r.readSpoolAt(r.pos, p)
		r.pos += int64(n)
		return n, r.recordReadErr(err)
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
	for len(assembled) < wantTarget {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		resp, reqCancel, err := r.doRangeGet(r.ctx, fmt.Sprintf("bytes=%d-%d", cur, readAheadEnd), "media range request failed")
		if err != nil {
			return nil, err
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
		segData, rerr := readExactBody(r.ctx, resp.Body, reqCancel, int(segEnd-cur+1))
		_ = resp.Body.Close()
		reqCancel()
		if rerr != nil {
			return nil, rerr
		}
		if len(segData) == 0 {
			return nil, wrapMediaNetworkErr("empty HTTP range segment", io.ErrUnexpectedEOF)
		}
		if len(assembled) == 0 {
			assembled = segData
		} else {
			assembled = append(assembled, segData...)
		}
		cur = segEnd + 1
		if cur >= r.totalSize {
			break
		}
	}

	if len(assembled) < wantTarget {
		return nil, wrapMediaNetworkErr("truncated HTTP range block", io.ErrUnexpectedEOF)
	}
	// Slice blocks directly out of assembled without extra per-block copies.
	for off := 0; off < len(assembled); off += rangeBlockSize {
		idx := blkIdx + int64(off/rangeBlockSize)
		expLen := r.expectedBlockLen(idx)
		if expLen <= 0 || off+expLen > len(assembled) {
			break
		}
		r.putBlock(idx, assembled[off:off+expLen:off+expLen])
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
		oldestTick := ^uint64(0)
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
	return &rangeStreamReader{parent: r, readCtx: ctx, pos: offset, segEnd: -1}, nil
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

func (eofMediaStream) Read([]byte) (int, error)   { return 0, io.EOF }
func (eofMediaStream) Close() error               { return nil }
func (eofMediaStream) SetContext(context.Context) {}
func (eofMediaStream) Abort()                     {}
func (eofMediaStream) Err() error                 { return nil }

type rangeStreamReader struct {
	parent  *httpRangeReader
	pos     int64
	segEnd  int64
	sticky  error
	readCtx context.Context

	mu        sync.Mutex
	body      io.ReadCloser
	reqCancel context.CancelFunc
	wd        *media.BodyWatchdog
	closed    bool
}

func (s *rangeStreamReader) SetContext(ctx context.Context) {
	if ctx != nil {
		s.readCtx = ctx
	}
}

func (s *rangeStreamReader) Err() error { return s.sticky }

func (s *rangeStreamReader) Abort() {
	s.mu.Lock()
	cancel, body := s.reqCancel, s.body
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
	cancel, body, wd := s.reqCancel, s.body, s.wd
	s.reqCancel, s.body, s.wd = nil, nil, nil
	s.mu.Unlock()
	if wd != nil {
		wd.Close()
	}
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
	resp, reqCancel, err := s.parent.doRangeGet(ctx, fmt.Sprintf("bytes=%d-", s.pos), "media stream request failed")
	if err != nil {
		return err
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

	wd := media.NewBodyWatchdog(resp.Body, reqCancel, httpMediaReadTimeout, wrapMediaNetworkErr("media read timed out", ErrTimeout))
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		wd.Close()
		_ = resp.Body.Close()
		reqCancel()
		return io.ErrClosedPipe
	}
	s.body = resp.Body
	s.reqCancel = reqCancel
	s.wd = wd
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
		wd := s.wd
		s.mu.Unlock()

		if wd == nil {
			blkIdx := s.pos / rangeBlockSize
			if blk, ok := s.parent.blocks[blkIdx]; ok {
				if off := int(s.pos - blkIdx*rangeBlockSize); off < len(blk.data) {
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
			wd = s.wd
			s.mu.Unlock()
		}

		n, rerr := wd.Read(ctx, p)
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
	n, err := s.parent.readSpoolAt(s.pos, p)
	s.pos += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && s.ctx.Err() == nil {
		s.sticky = err
	}
	return n, err
}

func (s *spoolStreamReader) Close() error { return nil }

func validatePartialResponse(resp *http.Response, wantStart, knownTotal int64) (segEnd, total int64, err error) {
	hdr := resp.Header.Get("Content-Range")
	cr, ok := media.ParseContentRange(hdr)
	if !ok || cr.Total <= 0 {
		return 0, 0, wrapMediaNetworkErr("invalid Content-Range header", fmt.Errorf("%q", hdr))
	}
	if cr.Start != wantStart {
		return 0, 0, wrapMediaNetworkErr("unexpected Content-Range start", fmt.Errorf("got %d, want %d", cr.Start, wantStart))
	}
	if knownTotal > 0 && cr.Total != knownTotal {
		return 0, 0, wrapMediaNetworkErr("remote media size changed", fmt.Errorf("got %d, want %d", cr.Total, knownTotal))
	}
	segLen := cr.End - cr.Start + 1
	if resp.ContentLength >= 0 && resp.ContentLength != segLen {
		return 0, 0, wrapMediaNetworkErr("Content-Length does not match Content-Range", fmt.Errorf("got %d, want %d", resp.ContentLength, segLen))
	}
	return cr.End, cr.Total, nil
}

func isHLSContentType(ct string) bool {
	return strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8")
}

func looksLikeHLSPlaylist(b []byte) bool {
	return bytes.HasPrefix(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), []byte("#EXTM3U"))
}

// readBodyOnce reads once from body guarded by a stall timeout and ctx cancel.
func readBodyOnce(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, p []byte) (int, error) {
	wd := media.NewBodyWatchdog(body, reqCancel, httpMediaReadTimeout, wrapMediaNetworkErr("media read timed out", ErrTimeout))
	defer wd.Close()
	return wd.Read(ctx, p)
}

func readExactBody(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, wantLen int) ([]byte, error) {
	wd := media.NewBodyWatchdog(body, reqCancel, httpMediaReadTimeout, wrapMediaNetworkErr("media read timed out", ErrTimeout))
	defer wd.Close()

	out := make([]byte, wantLen)
	got := 0
	for got < wantLen {
		n, err := wd.Read(ctx, out[got:])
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
	var extra [1]byte
	n, err := wd.Read(ctx, extra[:])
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

func readAtMostWD(ctx context.Context, wd *media.BodyWatchdog, dst []byte) (int, error) {
	total := 0
	for total < len(dst) {
		n, err := wd.Read(ctx, dst[total:])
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
