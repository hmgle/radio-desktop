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

var sha256BufPool = sync.Pool{New: func() any { b := make([]byte, 1<<20); return &b }}

func ReadLineBounded(br *bufio.Reader, maxBytes int, truncate bool) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		if truncate {
			out = append(out, frag[:min(len(frag), max(0, maxBytes-len(out)))]...)
		} else if len(out)+len(frag) > maxBytes {
			return nil, fmt.Errorf("line exceeds %d bytes", maxBytes)
		} else {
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

func DirRegularBytes(root string) (total int64) {
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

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

func SHA256File(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	bp := sha256BufPool.Get().(*[]byte)
	defer sha256BufPool.Put(bp)
	for buf := *bp; ; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if rerr != nil {
			return "", rerr
		}
	}
}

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

func CopyVerified(ctx context.Context, r io.Reader, dstPath string, perm os.FileMode, expectedSize, maxSlack int64, expectedHex string) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if out != nil {
			_ = out.Close()
		}
		if !keep {
			_ = os.Remove(dstPath)
		}
	}()
	h := sha256.New()
	mw := io.MultiWriter(out, h)
	buf := make([]byte, 64*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if written += int64(n); expectedSize > 0 && written > expectedSize+maxSlack {
				return errors.New("stream exceeded expected size")
			}
			if _, werr := mw.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		out = nil
		return err
	}
	out = nil
	if expectedSize > 0 && written != expectedSize {
		return fmt.Errorf("size %d != expected %d", written, expectedSize)
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expectedHex) {
		return errors.New("sha256 mismatch")
	}
	keep = true
	return nil
}

func WriteFileAtomic(dir, pattern, dest string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err = os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}

func DownloadHTTPClient(rt http.RoundTripper) *http.Client {
	if rt == nil {
		rt = http.DefaultTransport
	}
	if t, ok := rt.(*http.Transport); ok {
		c := t.Clone()
		c.DisableCompression = true
		return &http.Client{Transport: c}
	}
	return &http.Client{Transport: rt}
}

const (
	wdIdle uint32 = iota
	wdReading
	wdTimedOut
	wdCancelled
)

type BodyWatchdog struct {
	body       io.ReadCloser
	reqCancel  context.CancelFunc
	timeout    time.Duration
	errTimeout error
	outcome    atomic.Uint32
	abortOnce  sync.Once
	timer      *time.Timer
	ctx        context.Context
	stopCtx    func() bool
}

func NewBodyWatchdog(body io.ReadCloser, reqCancel context.CancelFunc, timeout time.Duration, errTimeout error) *BodyWatchdog {
	return &BodyWatchdog{body: body, reqCancel: reqCancel, timeout: timeout, errTimeout: errTimeout}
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

func (w *BodyWatchdog) onCancel() {
	for cur := w.outcome.Load(); cur != wdTimedOut && cur != wdCancelled; cur = w.outcome.Load() {
		if w.outcome.CompareAndSwap(cur, wdCancelled) {
			w.doAbort()
			return
		}
	}
}

func (w *BodyWatchdog) Read(ctx context.Context, p []byte) (int, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if ctx != w.ctx {
		if w.stopCtx != nil {
			w.stopCtx()
			w.stopCtx = nil
		}
		w.ctx = ctx
		if ctx != nil && ctx.Done() != nil {
			w.stopCtx = context.AfterFunc(ctx, w.onCancel)
		}
	}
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
			w.timer = time.AfterFunc(w.timeout, func() {
				if w.outcome.CompareAndSwap(wdReading, wdTimedOut) {
					w.doAbort()
				}
			})
		} else {
			w.timer.Reset(w.timeout)
		}
	}
	n, err := w.body.Read(p)
	wonRead := w.outcome.CompareAndSwap(wdReading, wdIdle)
	if w.timer != nil && !w.timer.Stop() {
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
