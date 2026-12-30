package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

type DownloadConfig struct {
	Client          *http.Client
	UserAgent       string
	URL             string
	PartPath        string
	ExpectedSize    int64
	StallTimeout    time.Duration
	MaxAttempts     int
	ProgressMinStep time.Duration
	CheckSpace      func(need int64) error
	ErrTimeout      error
	ErrIntegrity    error
	OnProgress      func(done int64)
}

func DownloadResumable(ctx context.Context, cfg DownloadConfig) (string, error) {
	resetOn416Used := false
	var lastErr error
	for range max(1, cfg.MaxAttempts) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sha, retry, resetPart, reset416, err := downloadAttempt(ctx, cfg, resetOn416Used)
		if err == nil {
			return sha, nil
		}
		lastErr = err
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		if resetPart {
			_ = os.Remove(cfg.PartPath)
		}
		if reset416 {
			resetOn416Used = true
		}
		if !retry {
			return "", err
		}
	}
	return "", lastErr
}

func downloadAttempt(ctx context.Context, cfg DownloadConfig, resetOn416Used bool) (inlineSHA string, retry, resetPart, reset416 bool, err error) {
	wrapInt := func(format string, args ...any) error {
		msg := fmt.Sprintf(format, args...)
		if cfg.ErrIntegrity != nil {
			return fmt.Errorf("%w: %s", cfg.ErrIntegrity, msg)
		}
		return errors.New(msg)
	}

	var existing int64
	if info, serr := os.Stat(cfg.PartPath); serr == nil && info.Mode().IsRegular() {
		existing = info.Size()
		if cfg.ExpectedSize > 0 && existing == cfg.ExpectedSize {
			if cfg.OnProgress != nil {
				cfg.OnProgress(existing)
			}
			return "", false, false, false, nil
		}
		if cfg.ExpectedSize > 0 && existing > cfg.ExpectedSize {
			_ = os.Remove(cfg.PartPath)
			existing = 0
		}
	}

	reqCtx, reqCancel := context.WithCancel(context.Background())
	stopOpen := context.AfterFunc(ctx, reqCancel)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cfg.URL, nil)
	if err != nil {
		stopOpen()
		reqCancel()
		return "", false, false, false, err
	}
	if cfg.UserAgent != "" {
		req.Header.Set("User-Agent", cfg.UserAgent)
	}
	req.Header.Set("Accept-Encoding", "identity")
	sentRange := existing > 0
	if sentRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existing))
	}

	resp, err := cfg.Client.Do(req)
	stopOpen()
	if err != nil {
		reqCancel()
		return "", true, false, false, err
	}
	defer func() {
		_ = resp.Body.Close()
		reqCancel()
	}()

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		cr, ok := ParseContentRange(resp.Header.Get("Content-Range"))
		if !ok || cr.Start != existing {
			return "", sentRange, true, false, wrapInt("invalid Content-Range for offset %d", existing)
		}
		if cfg.ExpectedSize > 0 && ((cr.Total >= 0 && cr.Total != cfg.ExpectedSize) || cr.End+1 > cfg.ExpectedSize) {
			return "", false, true, false, wrapInt("Content-Range exceeds expected size %d", cfg.ExpectedSize)
		}
		if existing == 0 {
			flags |= os.O_TRUNC
		} else {
			flags |= os.O_APPEND
		}
	case http.StatusOK:
		existing, flags = 0, flags|os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		if sentRange && !resetOn416Used {
			return "", true, true, true, fmt.Errorf("HTTP %d downloading file", resp.StatusCode)
		}
		return "", false, sentRange, false, fmt.Errorf("HTTP %d downloading file", resp.StatusCode)
	default:
		return "", resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, false, false, fmt.Errorf("HTTP %d downloading file", resp.StatusCode)
	}

	if cfg.CheckSpace != nil && cfg.ExpectedSize > existing {
		if err := cfg.CheckSpace(cfg.ExpectedSize - existing); err != nil {
			return "", false, false, false, err
		}
	}
	f, err := os.OpenFile(cfg.PartPath, flags, 0o644)
	if err != nil {
		return "", false, false, false, err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()

	wd := NewBodyWatchdog(resp.Body, reqCancel, cfg.StallTimeout, cfg.ErrTimeout)
	defer wd.Close()

	buf := make([]byte, 64*1024)
	hashInline := existing == 0
	hasher := sha256.New()
	done := existing
	minStep := max(time.Duration(0), cfg.ProgressMinStep)
	if minStep == 0 {
		minStep = 100 * time.Millisecond
	}
	lastEmit := time.Now().Add(-minStep)

	for {
		n, rerr := wd.Read(ctx, buf)
		if n > 0 {
			if cfg.ExpectedSize > 0 && done+int64(n) > cfg.ExpectedSize {
				_ = f.Close()
				f = nil
				return "", false, true, false, wrapInt("download exceeded expected size")
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return "", false, false, false, werr
			}
			if hashInline {
				_, _ = hasher.Write(buf[:n])
			}
			done += int64(n)
			if cfg.OnProgress != nil && time.Since(lastEmit) >= minStep {
				lastEmit = time.Now()
				cfg.OnProgress(done)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = f.Sync()
			return "", true, false, false, rerr
		}
	}
	if err := f.Sync(); err != nil {
		return "", false, false, false, err
	}
	if err := f.Close(); err != nil {
		f = nil
		return "", false, false, false, err
	}
	f = nil

	if cfg.ExpectedSize > 0 && done < cfg.ExpectedSize {
		return "", true, false, false, fmt.Errorf("%w: truncated download (%d/%d bytes)", io.ErrUnexpectedEOF, done, cfg.ExpectedSize)
	}
	if cfg.OnProgress != nil {
		cfg.OnProgress(done)
	}
	if hashInline {
		inlineSHA = hex.EncodeToString(hasher.Sum(nil))
	}
	return inlineSHA, false, false, false, nil
}
