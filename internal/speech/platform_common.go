package speech

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"time"

	"radio-desktop/internal/media"
)

type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if rem := b.max - b.buf.Len(); rem > 0 {
		b.buf.Write(p[:min(len(p), rem)])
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
	media.ConfigureProcessGroup(cmd)
	outBuf := &boundedBuffer{max: maxOut}
	errBuf := outBuf
	if split {
		errBuf = &boundedBuffer{max: maxOut}
	}
	cmd.Stdout, cmd.Stderr = outBuf, errBuf
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var errBytes []byte
	select {
	case err := <-done:
		outBytes := outBuf.buf.Bytes()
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
		}
		return outBytes, errBytes, err
	case <-ctx.Done():
		media.KillProcessGroup(cmd)
		<-done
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
