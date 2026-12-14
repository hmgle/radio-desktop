package speech

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"time"
)

type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remain := b.max - b.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			b.buf.Write(p[:remain])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func runCommandBoundedCore(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, maxOut int, split bool) ([]byte, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	configureProcessGroup(cmd)
	outBuf := &boundedBuffer{max: maxOut}
	errBuf := outBuf
	if split {
		errBuf = &boundedBuffer{max: maxOut}
	}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		outBytes := outBuf.buf.Bytes()
		var errBytes []byte
		if split {
			errBytes = errBuf.buf.Bytes()
		}
		if err != nil {
			if ctx.Err() != nil {
				return outBytes, errBytes, ctx.Err()
			}
			msg := CleanText(RedactURLs(errBuf.buf.String()))
			if split && msg == "" {
				msg = CleanText(RedactURLs(outBuf.buf.String()))
			}
			if msg != "" {
				return outBytes, errBytes, fmt.Errorf("%w: %s", err, msg)
			}
			return outBytes, errBytes, err
		}
		return outBytes, errBytes, nil
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		var errBytes []byte
		if split {
			errBytes = errBuf.buf.Bytes()
		}
		return outBuf.buf.Bytes(), errBytes, ctx.Err()
	}
}

func runCommandBounded(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, maxOut int) ([]byte, error) {
	out, _, err := runCommandBoundedCore(ctx, cmd, timeout, maxOut, false)
	return out, err
}

func runCommandBoundedSplit(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, maxOut int) ([]byte, []byte, error) {
	return runCommandBoundedCore(ctx, cmd, timeout, maxOut, true)
}

func drainBounded(r io.Reader, limit int) <-chan []byte {
	ch := make(chan []byte, 1)
	go func() {
		defer close(ch)
		data, _ := io.ReadAll(io.LimitReader(r, int64(limit)))
		_, _ = io.Copy(io.Discard, r)
		ch <- data
	}()
	return ch
}
