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
	rangeBlockSize     = 64 * 1024
	rangeReadAhead     = 256 * 1024
	rangeMaxBlocks     = 128
	maxNoRangeSpoolLen = 256 << 20
	httpMediaTimeout   = 20 * time.Second
)

var (
	httpMediaReadTimeout = 20 * time.Second
	errNeedsFFmpeg       = errors.New("audio format requires ffmpeg fallback")
	errHTTPStatus        = errors.New("unexpected media HTTP status")
	errMediaNetwork      = errors.New("media network error")
)

type mediaNetworkError struct {
	msg string
	err error
}

func (e *mediaNetworkError) Error() string        { return e.msg }
func (e *mediaNetworkError) Unwrap() error        { return e.err }
func (e *mediaNetworkError) Is(target error) bool { return target == errMediaNetwork }

func ctxErr(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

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
		detail = op + ": " + detail
	}
	return &mediaNetworkError{detail, err}
}

func closeResp(body io.ReadCloser, cancel context.CancelFunc, wd *media.BodyWatchdog) {
	if wd != nil {
		wd.Close()
	}
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
}

func newMediaWatchdog(body io.ReadCloser, cancel context.CancelFunc) *media.BodyWatchdog {
	return media.NewBodyWatchdog(body, cancel, httpMediaReadTimeout, wrapMediaNetworkErr("media read timed out", ErrTimeout))
}

type watchedBody struct {
	mu     sync.Mutex
	body   io.ReadCloser
	cancel context.CancelFunc
	wd     *media.BodyWatchdog
	closed bool
}

func (w *watchedBody) set(body io.ReadCloser, cancel context.CancelFunc, wd *media.BodyWatchdog) bool {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		closeResp(body, cancel, wd)
		return false
	}
	w.body, w.cancel, w.wd = body, cancel, wd
	w.mu.Unlock()
	return true
}

func (w *watchedBody) watchdog() *media.BodyWatchdog { w.mu.Lock(); defer w.mu.Unlock(); return w.wd }

func (w *watchedBody) close(permanent, keepWD bool) {
	w.mu.Lock()
	if permanent {
		w.closed = true
	}
	b, c, wd := w.body, w.cancel, w.wd
	if !keepWD {
		w.body, w.cancel, w.wd = nil, nil, nil
	} else {
		wd = nil
	}
	w.mu.Unlock()
	closeResp(b, c, wd)
}

type rangeBlock struct {
	data []byte
	tick uint64
}

type httpRangeReader struct {
	url, userAgent, dataDir       string
	client                        *http.Client
	ctx                           context.Context
	totalSize, expectedTotal, pos int64
	supportsRange                 bool
	probeHead                     []byte
	lastReadErr                   error
	blocks                        map[int64]*rangeBlock
	tick                          uint64
	spoolBuf                      []byte
	spoolFile                     *os.File
	spoolPath                     string
	spoolLen                      int64
	spoolDone                     bool
	spoolErr                      error
	live                          watchedBody
}

func newMediaHTTPClient(cfg Config, targetURL string) *http.Client {
	rt := cfg.Transport
	if isLoopbackHTTPURL(targetURL) || rt == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		if isLoopbackHTTPURL(targetURL) {
			t.Proxy = nil
		}
		rt = t
	} else if t, ok := rt.(*http.Transport); ok {
		rt = t.Clone()
	} else {
		return &http.Client{Transport: rt}
	}
	t := rt.(*http.Transport)
	t.DisableCompression, t.ResponseHeaderTimeout = true, httpMediaTimeout
	return &http.Client{Transport: t}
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
		return nil, nil, ctxErr(ctx, wrapMediaNetworkErr(opErr, err))
	}
	return resp, reqCancel, nil
}

func (r *httpRangeReader) fetchPartial(ctx context.Context, start, end int64, allow200 bool, opErr string) (*http.Response, context.CancelFunc, int64, int64, error) {
	hdr := fmt.Sprintf("bytes=%d-", start)
	if end >= 0 {
		hdr = fmt.Sprintf("bytes=%d-%d", start, end)
	}
	resp, cancel, err := r.doRangeGet(ctx, hdr, opErr)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		segEnd, total, verr := validatePartialResponse(resp, start, r.totalSize)
		if verr != nil || (end >= 0 && segEnd > end) {
			closeResp(resp.Body, cancel, nil)
			if verr != nil {
				return nil, nil, 0, 0, verr
			}
			return nil, nil, 0, 0, wrapMediaNetworkErr("HTTP range response exceeded requested end", io.ErrUnexpectedEOF)
		}
		return resp, cancel, segEnd, total, nil
	case http.StatusOK:
		if allow200 && start == 0 && (r.totalSize < 0 || resp.ContentLength < 0 || resp.ContentLength == r.totalSize) {
			return resp, cancel, r.totalSize - 1, r.totalSize, nil
		}
	}
	code := resp.StatusCode
	closeResp(resp.Body, cancel, nil)
	return nil, nil, 0, 0, fmt.Errorf("%w: expected 206 from offset %d, got %d", errHTTPStatus, start, code)
}

func openHTTPRangeReader(ctx context.Context, cfg Config, rawURL string) (*httpRangeReader, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := &httpRangeReader{
		url: rawURL, userAgent: cfg.UserAgent, client: newMediaHTTPClient(cfg, rawURL),
		dataDir: cfg.DataDir, ctx: ctx, totalSize: -1, expectedTotal: -1, blocks: map[int64]*rangeBlock{},
	}
	resp, reqCancel, err := r.doRangeGet(ctx, fmt.Sprintf("bytes=0-%d", rangeBlockSize-1), "media request failed")
	if err != nil {
		return nil, err
	}
	var wd *media.BodyWatchdog
	keep := false
	defer func() {
		if !keep {
			closeResp(resp.Body, reqCancel, wd)
		}
	}()
	if ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type"))); strings.Contains(ct, "mpegurl") || strings.Contains(ct, "m3u8") {
		return nil, errNeedsFFmpeg
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		segEnd, total, verr := validatePartialResponse(resp, 0, -1)
		if verr != nil {
			return nil, verr
		}
		if segEnd+1 > rangeBlockSize {
			return nil, wrapMediaNetworkErr("HTTP range response exceeded requested window", io.ErrUnexpectedEOF)
		}
		initial, rerr := readExactBody(ctx, resp.Body, reqCancel, int(segEnd+1))
		if rerr != nil {
			return nil, rerr
		}
		if len(initial) == 0 {
			return nil, wrapMediaNetworkErr("empty HTTP range response", io.ErrUnexpectedEOF)
		}
		if looksLikeHLSPlaylist(initial) {
			return nil, errNeedsFFmpeg
		}
		r.supportsRange, r.totalSize, r.probeHead = true, total, initial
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
		wd = newMediaWatchdog(resp.Body, reqCancel)
		probe := make([]byte, rangeBlockSize)
		n, rerr := io.ReadFull(wdReader{ctx, wd}, probe)
		eof := errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF)
		if rerr != nil && !eof {
			return nil, ctxErr(ctx, wrapMediaNetworkErr("media read failed", rerr))
		}
		if n == 0 || (eof && r.expectedTotal >= 0 && int64(n) != r.expectedTotal) {
			return nil, wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF)
		}
		if looksLikeHLSPlaylist(probe[:n]) {
			return nil, errNeedsFFmpeg
		}
		r.probeHead = probe[:n]
		if err := os.MkdirAll(TempDir(r.dataDir), 0o755); err != nil {
			return nil, err
		}
		p := filepath.Join(TempDir(r.dataDir), "captions-spool-"+uuid.NewString()+".audio")
		f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(r.probeHead); err != nil {
			_ = f.Close()
			_ = os.Remove(p)
			return nil, err
		}
		r.spoolFile, r.spoolPath, r.spoolLen = f, p, int64(n)
		if eof {
			r.spoolDone, r.totalSize = true, r.spoolLen
		} else {
			r.live.set(resp.Body, reqCancel, wd)
			keep = true
		}
		return r, nil

	default:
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
	return int(min(max(int64(0), r.totalSize-blkIdx*rangeBlockSize), int64(rangeBlockSize)))
}

func (r *httpRangeReader) initialBytes() []byte {
	if len(r.probeHead) > 0 {
		return r.probeHead
	}
	if r.supportsRange {
		if blk, ok := r.blocks[0]; ok {
			return blk.data
		}
	} else if r.spoolFile != nil {
		out := make([]byte, min(r.spoolLen, int64(rangeBlockSize)))
		got, _ := r.spoolFile.ReadAt(out, 0)
		return out[:got]
	}
	return nil
}

func (r *httpRangeReader) ensureSpooled(target int64) error {
	if r.spoolErr != nil || r.spoolDone || target <= r.spoolLen {
		return r.spoolErr
	}
	if target > maxNoRangeSpoolLen {
		return fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen)
	}
	fail := func(err error) error {
		r.live.close(false, false)
		if r.ctx.Err() != nil {
			return r.ctx.Err()
		}
		r.spoolErr = err
		return err
	}
	wd := r.live.watchdog()
	if wd == nil {
		return fail(wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF))
	}
	if len(r.spoolBuf) == 0 {
		r.spoolBuf = make([]byte, 64*1024)
	}
	for r.spoolLen < target && !r.spoolDone {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		n, rerr := wd.Read(r.ctx, r.spoolBuf)
		if n > 0 {
			if r.spoolLen+int64(n) > maxNoRangeSpoolLen {
				return fail(fmt.Errorf("%w: non-range media exceeds %d bytes", errNeedsFFmpeg, maxNoRangeSpoolLen))
			}
			if _, werr := r.spoolFile.WriteAt(r.spoolBuf[:n], r.spoolLen); werr != nil {
				return werr
			}
			if r.spoolLen += int64(n); r.expectedTotal >= 0 && r.spoolLen > r.expectedTotal {
				return fail(wrapMediaNetworkErr("HTTP response exceeded Content-Length", io.ErrUnexpectedEOF))
			}
		}
		if rerr == io.EOF {
			r.live.close(false, false)
			if r.expectedTotal >= 0 && r.spoolLen != r.expectedTotal {
				return fail(wrapMediaNetworkErr("truncated HTTP response", io.ErrUnexpectedEOF))
			}
			r.spoolDone, r.totalSize = true, r.spoolLen
		} else if rerr != nil {
			return fail(wrapMediaNetworkErr("media stream read failed", rerr))
		}
	}
	return nil
}

func (r *httpRangeReader) readSpoolAt(pos int64, p []byte) (int, error) {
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

func (r *httpRangeReader) readCached(pos int64, p []byte) (int, bool) {
	blkIdx := pos / rangeBlockSize
	if blk, ok := r.blocks[blkIdx]; ok {
		r.tick++
		blk.tick = r.tick
		if off := int(pos - blkIdx*rangeBlockSize); off < len(blk.data) {
			return copy(p, blk.data[off:]), true
		}
	}
	return 0, false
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
	if n, ok := r.readCached(r.pos, p); ok {
		r.pos += int64(n)
		return n, nil
	}
	blkIdx := r.pos / rangeBlockSize
	blk, err := r.getBlock(blkIdx)
	if err != nil {
		return 0, r.recordReadErr(err)
	}
	if off := int(r.pos - blkIdx*rangeBlockSize); off < len(blk.data) {
		n := copy(p, blk.data[off:])
		r.pos += int64(n)
		return n, nil
	}
	return 0, io.EOF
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
	wantTarget := r.expectedBlockLen(blkIdx)
	if wantTarget <= 0 {
		return &rangeBlock{}, nil
	}
	blkStart := blkIdx * rangeBlockSize
	readAheadEnd := blkStart + rangeReadAhead - 1
	if r.totalSize > 0 {
		readAheadEnd = min(readAheadEnd, r.totalSize-1)
	}
	var assembled []byte
	for cur := blkStart; len(assembled) < wantTarget; {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		resp, cancel, segEnd, _, err := r.fetchPartial(r.ctx, cur, readAheadEnd, false, "media range request failed")
		if err != nil {
			return nil, err
		}
		segData, rerr := readExactBody(r.ctx, resp.Body, cancel, int(segEnd-cur+1))
		closeResp(resp.Body, cancel, nil)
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
		if cur = segEnd + 1; cur >= r.totalSize {
			break
		}
	}
	if len(assembled) < wantTarget {
		return nil, wrapMediaNetworkErr("truncated HTTP range block", io.ErrUnexpectedEOF)
	}
	for off := 0; off < len(assembled); off += rangeBlockSize {
		idx := blkIdx + int64(off/rangeBlockSize)
		if expLen := r.expectedBlockLen(idx); expLen <= 0 || off+expLen > len(assembled) {
			break
		} else {
			r.putBlock(idx, assembled[off:off+expLen:off+expLen])
		}
	}
	return r.blocks[blkIdx], nil
}

func (r *httpRangeReader) putBlock(idx int64, data []byte) {
	if r.blocks == nil {
		r.blocks = map[int64]*rangeBlock{}
	}
	r.tick++
	if existing, ok := r.blocks[idx]; ok {
		existing.data, existing.tick = data, r.tick
		return
	}
	if len(r.blocks) >= rangeMaxBlocks {
		var oldestKey int64
		oldestTick := ^uint64(0)
		for k, v := range r.blocks {
			if v.tick < oldestTick {
				oldestTick, oldestKey = v.tick, k
			}
		}
		delete(r.blocks, oldestKey)
	}
	r.blocks[idx] = &rangeBlock{data, r.tick}
}

func (r *httpRangeReader) openRangeStream(ctx context.Context, offset int64) (*httpMediaStream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &httpMediaStream{parent: r, readCtx: ctx, pos: offset, segEnd: -1, eof: r.supportsRange && r.totalSize >= 0 && offset >= r.totalSize}, nil
}

func (r *httpRangeReader) Close() error {
	if r == nil {
		return nil
	}
	r.live.close(true, false)
	if r.spoolFile != nil {
		_ = r.spoolFile.Close()
		r.spoolFile = nil
	}
	if r.spoolPath != "" {
		_ = os.Remove(r.spoolPath)
		r.spoolPath = ""
	}
	r.blocks, r.probeHead = nil, nil
	return nil
}

type httpMediaStream struct {
	parent      *httpRangeReader
	readCtx     context.Context
	pos, segEnd int64
	eof         bool
	sticky      error
	wb          watchedBody
}

func (s *httpMediaStream) SetContext(ctx context.Context) {
	if ctx != nil {
		s.readCtx = ctx
	}
}
func (s *httpMediaStream) Err() error {
	if s.sticky != nil || s.parent.supportsRange {
		return s.sticky
	}
	return s.parent.lastErr()
}
func (s *httpMediaStream) Abort() {
	if !s.eof {
		if !s.parent.supportsRange {
			s.parent.live.close(false, true)
		} else {
			s.wb.close(false, true)
		}
	}
}
func (s *httpMediaStream) Close() error {
	if s.parent.supportsRange && !s.eof {
		s.wb.close(true, false)
		s.segEnd = -1
	}
	return nil
}

func (s *httpMediaStream) Read(p []byte) (int, error) {
	if s.eof {
		return 0, io.EOF
	}
	if len(p) == 0 || s.sticky != nil {
		return 0, s.sticky
	}
	ctx := s.readCtx
	if ctx == nil {
		ctx = context.Background()
	}
	if !s.parent.supportsRange {
		s.parent.setContext(ctx)
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := s.parent.readSpoolAt(s.pos, p)
		s.pos += int64(n)
		if err != nil && !errors.Is(err, io.EOF) && ctx.Err() == nil {
			s.sticky = err
		}
		return n, err
	}
	fail := func(err error) (int, error) {
		s.wb.close(false, false)
		s.segEnd = -1
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		s.sticky = err
		return 0, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if s.parent.totalSize >= 0 && s.pos >= s.parent.totalSize {
			return 0, io.EOF
		}
		wd := s.wb.watchdog()
		if wd == nil {
			if n, ok := s.parent.readCached(s.pos, p); ok {
				s.pos += int64(n)
				return n, nil
			}
			resp, cancel, segEnd, _, err := s.parent.fetchPartial(ctx, s.pos, -1, true, "media stream request failed")
			if err != nil {
				return fail(err)
			}
			if !s.wb.set(resp.Body, cancel, newMediaWatchdog(resp.Body, cancel)) {
				return fail(io.ErrClosedPipe)
			}
			s.segEnd, wd = segEnd, s.wb.watchdog()
		}
		n, rerr := wd.Read(ctx, p)
		if n > 0 {
			if s.pos += int64(n); s.pos > s.segEnd+1 {
				return fail(wrapMediaNetworkErr("HTTP range segment exceeded Content-Range", io.ErrUnexpectedEOF))
			}
		}
		if rerr == nil {
			if n > 0 {
				return n, nil
			}
			continue
		}
		if !errors.Is(rerr, io.EOF) {
			return fail(wrapMediaNetworkErr("media stream read failed", rerr))
		}
		expectedEnd := s.segEnd + 1
		s.wb.close(false, false)
		s.segEnd = -1
		if s.pos < expectedEnd {
			return fail(wrapMediaNetworkErr("truncated HTTP range stream", io.ErrUnexpectedEOF))
		}
		if s.pos >= s.parent.totalSize {
			return n, io.EOF
		}
		if n > 0 {
			return n, nil
		}
	}
}

func validatePartialResponse(resp *http.Response, wantStart, knownTotal int64) (int64, int64, error) {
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
	if segLen := cr.End - cr.Start + 1; resp.ContentLength >= 0 && resp.ContentLength != segLen {
		return 0, 0, wrapMediaNetworkErr("Content-Length does not match Content-Range", fmt.Errorf("got %d, want %d", resp.ContentLength, segLen))
	}
	return cr.End, cr.Total, nil
}

func looksLikeHLSPlaylist(b []byte) bool {
	return bytes.HasPrefix(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), []byte("#EXTM3U"))
}

type wdReader struct {
	ctx context.Context
	wd  *media.BodyWatchdog
}

func (w wdReader) Read(p []byte) (int, error) { return w.wd.Read(w.ctx, p) }

func readBodyOnce(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, p []byte) (int, error) {
	wd := newMediaWatchdog(body, reqCancel)
	defer wd.Close()
	return wd.Read(ctx, p)
}

func readExactBody(ctx context.Context, body io.ReadCloser, reqCancel context.CancelFunc, wantLen int) ([]byte, error) {
	wd := newMediaWatchdog(body, reqCancel)
	defer wd.Close()
	out := make([]byte, wantLen)
	if _, err := io.ReadFull(wdReader{ctx, wd}, out); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, wrapMediaNetworkErr("truncated HTTP range response", io.ErrUnexpectedEOF)
		}
		return nil, ctxErr(ctx, wrapMediaNetworkErr("media read failed", err))
	}
	var extra [1]byte
	if n, err := wd.Read(ctx, extra[:]); n > 0 {
		return nil, wrapMediaNetworkErr("HTTP range response exceeded Content-Range", io.ErrUnexpectedEOF)
	} else if err != nil && !errors.Is(err, io.EOF) {
		return nil, ctxErr(ctx, wrapMediaNetworkErr("media read failed", err))
	}
	return out, nil
}
