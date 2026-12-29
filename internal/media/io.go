package media

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var sha256BufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 1<<20)
		return &b
	},
}

// ReadLineBounded reads a single line (up to '\n') from br bounded to maxBytes.
// When truncate is false, lines exceeding maxBytes return an error; when
// truncate is true, excess bytes before '\n' are discarded without error.
func ReadLineBounded(br *bufio.Reader, maxBytes int, truncate bool) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		if truncate {
			if len(out) < maxBytes {
				out = append(out, frag[:min(len(frag), maxBytes-len(out))]...)
			}
		} else {
			if len(out)+len(frag) > maxBytes {
				return nil, fmt.Errorf("line exceeds %d bytes", maxBytes)
			}
			out = append(out, frag...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(out) > 0 && !truncate {
			return out, nil
		}
		return out, err
	}
}

// DirRegularBytes returns the sum of sizes of regular files under root.
func DirRegularBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// FilePresent reports whether filePath is a regular file with exact expectedSize.
func FilePresent(filePath string, expectedSize int64) (bool, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() == expectedSize, nil
}

// SHA256File computes the lowercase hex SHA-256 digest of filePath using a
// pooled 1 MiB read buffer, aborting promptly when ctx is cancelled.
func SHA256File(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	bufPtr := sha256BufPool.Get().(*[]byte)
	defer sha256BufPool.Put(bufPtr)
	buf := *bufPtr
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFileSHA256 checks that filePath is a regular file matching expectedSize
// (when > 0) and expectedHex (case-insensitive SHA-256).
func VerifyFileSHA256(ctx context.Context, filePath string, expectedSize int64, expectedHex string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return fmt.Errorf("size %d != expected %d", info.Size(), expectedSize)
	}
	sum, err := SHA256File(ctx, filePath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, expectedHex) {
		return errors.New("sha256 mismatch")
	}
	return nil
}

// DownloadHTTPClient returns an http.Client with DisableCompression enabled on
// a cloned http.Transport when possible so Content-Length/Range stay exact.
func DownloadHTTPClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		return &http.Client{Transport: t}
	}
	if t, ok := rt.(*http.Transport); ok {
		cloned := t.Clone()
		cloned.DisableCompression = true
		return &http.Client{Transport: cloned}
	}
	return &http.Client{Transport: rt}
}

const (
	wdIdle uint32 = iota
	wdReading
	wdTimedOut
	wdCancelled
)

// BodyWatchdog guards an io.ReadCloser with a single persistent stall timer
// and a single context.AfterFunc registration across arbitrarily many Read
// calls, eliminating per-read goroutine and timer allocations.
type BodyWatchdog struct {
	body       io.ReadCloser
	reqCancel  context.CancelFunc
	timeout    time.Duration
	errTimeout error

	outcome   atomic.Uint32
	abortOnce sync.Once
	timer     *time.Timer
	ctx       context.Context
	stopCtx   func() bool
}

// NewBodyWatchdog constructs a persistent watchdog for body. Call Close when
// finished reading from body to disarm the timer and context callback.
func NewBodyWatchdog(body io.ReadCloser, reqCancel context.CancelFunc, timeout time.Duration, errTimeout error) *BodyWatchdog {
	return &BodyWatchdog{
		body:       body,
		reqCancel:  reqCancel,
		timeout:    timeout,
		errTimeout: errTimeout,
	}
}

func (w *BodyWatchdog) doAbort() {
	w.abortOnce.Do(func() {
		if w.reqCancel != nil {
			w.reqCancel()
		}
		if w.body != nil {
			_ = w.body.Close()
		}
	})
}

func (w *BodyWatchdog) onTimeout() {
	if w.outcome.CompareAndSwap(wdReading, wdTimedOut) {
		w.doAbort()
	}
}

func (w *BodyWatchdog) onCancel() {
	for {
		cur := w.outcome.Load()
		if cur == wdTimedOut || cur == wdCancelled {
			return
		}
		if w.outcome.CompareAndSwap(cur, wdCancelled) {
			w.doAbort()
			return
		}
	}
}

func (w *BodyWatchdog) bindContext(ctx context.Context) {
	if ctx == w.ctx {
		return
	}
	if w.stopCtx != nil {
		w.stopCtx()
		w.stopCtx = nil
	}
	w.ctx = ctx
	if ctx != nil && ctx.Done() != nil {
		w.stopCtx = context.AfterFunc(ctx, w.onCancel)
	}
}

// Read performs one bounded read from the watched body.
func (w *BodyWatchdog) Read(ctx context.Context, p []byte) (int, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	}
	w.bindContext(ctx)
	if !w.outcome.CompareAndSwap(wdIdle, wdReading) {
		if ctx != nil && ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if w.outcome.Load() == wdTimedOut {
			return 0, w.errTimeout
		}
		return 0, io.ErrClosedPipe
	}
	if w.timeout > 0 {
		if w.timer == nil {
			w.timer = time.AfterFunc(w.timeout, w.onTimeout)
		} else {
			w.timer.Reset(w.timeout)
		}
	}
	n, err := w.body.Read(p)
	wonRead := w.outcome.CompareAndSwap(wdReading, wdIdle)
	if w.timer != nil && !w.timer.Stop() {
		// Timer fired concurrently; drop handle so a subsequent Read cannot race it.
		w.timer = nil
	}
	if ctx != nil && ctx.Err() != nil {
		return n, ctx.Err()
	}
	if !wonRead && w.outcome.Load() == wdTimedOut {
		return n, w.errTimeout
	}
	return n, err
}

// Close disarms the timer and context callback without closing the underlying body.
func (w *BodyWatchdog) Close() {
	if w == nil {
		return
	}
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if w.stopCtx != nil {
		w.stopCtx()
		w.stopCtx = nil
	}
	w.ctx = nil
}
