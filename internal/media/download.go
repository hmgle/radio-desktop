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

// DownloadConfig configures a resumable, integrity-checked HTTP file download.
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

type dlOutcome struct {
	inlineSHA  string
	retry      bool
	resetPart  bool
	resetOn416 bool
	err        error
}

// DownloadResumable downloads cfg.URL into cfg.PartPath with HTTP Range resume,
// strict Content-Range validation, 416 single-reset recovery, persistent stall
// watchdog, and optional inline SHA-256 computation when downloaded from byte 0.
func DownloadResumable(ctx context.Context, cfg DownloadConfig) (string, error) {
	attempts := max(1, cfg.MaxAttempts)
	resetOn416Used := false
	var lastErr error
	for range attempts {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		out := downloadResumableAttempt(ctx, cfg, resetOn416Used)
		if out.err == nil {
			return out.inlineSHA, nil
		}
		lastErr = out.err
		if errors.Is(out.err, context.Canceled) || errors.Is(out.err, context.DeadlineExceeded) {
			return "", out.err
		}
		if out.resetPart {
			_ = os.Remove(cfg.PartPath)
		}
		if out.resetOn416 {
			resetOn416Used = true
		}
		if !out.retry {
			return "", out.err
		}
	}
	return "", lastErr
}

func downloadResumableAttempt(ctx context.Context, cfg DownloadConfig, resetOn416Used bool) dlOutcome {
	wrapIntegrity := func(format string, args ...any) error {
		msg := fmt.Sprintf(format, args...)
		if cfg.ErrIntegrity != nil {
			return fmt.Errorf("%w: %s", cfg.ErrIntegrity, msg)
		}
		return errors.New(msg)
	}

	var existing int64
	if info, err := os.Stat(cfg.PartPath); err == nil && info.Mode().IsRegular() {
		existing = info.Size()
		if cfg.ExpectedSize > 0 && existing == cfg.ExpectedSize {
			if cfg.OnProgress != nil {
				cfg.OnProgress(existing)
			}
			return dlOutcome{}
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
		return dlOutcome{err: err}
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
		return dlOutcome{retry: true, err: err}
	}
	defer func() {
		_ = resp.Body.Close()
		reqCancel()
	}()

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		cr, ok := ParseContentRange(resp.Header.Get("Content-Range"))
		if !ok {
			return dlOutcome{retry: sentRange, resetPart: true, err: wrapIntegrity("invalid Content-Range header")}
		}
		if cr.Start != existing {
			return dlOutcome{retry: sentRange, resetPart: true, err: wrapIntegrity("Content-Range start %d != requested %d", cr.Start, existing)}
		}
		if cfg.ExpectedSize > 0 {
			if cr.Total >= 0 && cr.Total != cfg.ExpectedSize {
				return dlOutcome{resetPart: true, err: wrapIntegrity("Content-Range total %d != expected %d", cr.Total, cfg.ExpectedSize)}
			}
			if cr.End+1 > cfg.ExpectedSize {
				return dlOutcome{resetPart: true, err: wrapIntegrity("Content-Range end %d exceeds expected %d", cr.End, cfg.ExpectedSize)}
			}
		}
		if existing == 0 {
			flags |= os.O_TRUNC
		} else {
			flags |= os.O_APPEND
		}
	case http.StatusOK:
		existing = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		if sentRange && !resetOn416Used {
			return dlOutcome{retry: true, resetPart: true, resetOn416: true, err: fmt.Errorf("HTTP %d downloading file", resp.StatusCode)}
		}
		return dlOutcome{resetPart: sentRange, err: fmt.Errorf("HTTP %d downloading file", resp.StatusCode)}
	default:
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return dlOutcome{retry: retryable, err: fmt.Errorf("HTTP %d downloading file", resp.StatusCode)}
	}

	if cfg.CheckSpace != nil && cfg.ExpectedSize > existing {
		if err := cfg.CheckSpace(cfg.ExpectedSize - existing); err != nil {
			return dlOutcome{err: err}
		}
	}

	f, err := os.OpenFile(cfg.PartPath, flags, 0o644)
	if err != nil {
		return dlOutcome{err: err}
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
	minStep := cfg.ProgressMinStep
	if minStep <= 0 {
		minStep = 100 * time.Millisecond
	}
	lastEmit := time.Now().Add(-minStep)

	for {
		n, rerr := wd.Read(ctx, buf)
		if n > 0 {
			if cfg.ExpectedSize > 0 && done+int64(n) > cfg.ExpectedSize {
				_ = f.Close()
				f = nil
				return dlOutcome{resetPart: true, err: wrapIntegrity("download exceeded expected size")}
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return dlOutcome{err: werr}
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
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			_ = f.Sync()
			return dlOutcome{retry: true, err: rerr}
		}
	}
	if err := f.Sync(); err != nil {
		return dlOutcome{err: err}
	}
	if err := f.Close(); err != nil {
		f = nil
		return dlOutcome{err: err}
	}
	f = nil

	if cfg.ExpectedSize > 0 && done < cfg.ExpectedSize {
		return dlOutcome{retry: true, err: fmt.Errorf("%w: truncated download (%d/%d bytes)", io.ErrUnexpectedEOF, done, cfg.ExpectedSize)}
	}
	if cfg.OnProgress != nil {
		cfg.OnProgress(done)
	}
	var inlineSHA string
	if hashInline {
		inlineSHA = hex.EncodeToString(hasher.Sum(nil))
	}
	return dlOutcome{inlineSHA: inlineSHA}
}
