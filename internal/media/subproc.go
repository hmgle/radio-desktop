package media

import (
	"bufio"
	"io"
	"os/exec"
	"sync"
	"time"
)

type LineResult struct {
	Line []byte
	Err  error
}

type LineProcess struct {
	Cmd        *exec.Cmd
	Stdin      io.WriteCloser
	Lines      <-chan LineResult
	stderrCh   <-chan []byte
	stderrOnce sync.Once
	stderrRaw  []byte
	readerStop chan struct{}
	readerDone chan struct{}
	reapOnce   sync.Once
}

func StartLineProcess(cmd *exec.Cmd, maxLineBytes, lineBufSize, lineChanCap, stderrLimit int, useProcessGroup bool) (*LineProcess, error) {
	if useProcessGroup {
		ConfigureProcessGroup(cmd)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	var stderr io.ReadCloser
	if stderrLimit > 0 {
		if stderr, err = cmd.StderrPipe(); err != nil {
			_ = stdin.Close()
			return nil, err
		}
	} else {
		cmd.Stderr = io.Discard
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	p := &LineProcess{Cmd: cmd, Stdin: stdin, readerStop: make(chan struct{}), readerDone: make(chan struct{})}
	if stderr != nil {
		ch := make(chan []byte, 1)
		go func() {
			defer close(ch)
			data, _ := io.ReadAll(io.LimitReader(stderr, int64(stderrLimit)))
			_, _ = io.Copy(io.Discard, stderr)
			ch <- data
		}()
		p.stderrCh = ch
	}
	lines := make(chan LineResult, max(1, lineChanCap))
	p.Lines = lines
	go func() {
		defer close(p.readerDone)
		defer close(lines)
		br := bufio.NewReaderSize(stdout, max(4096, lineBufSize))
		for {
			line, rerr := ReadLineBounded(br, maxLineBytes, false)
			select {
			case lines <- LineResult{line, rerr}:
			case <-p.readerStop:
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	return p, nil
}

func (p *LineProcess) Reap(shutdownMsg string, grace time.Duration, killGroup bool) {
	p.reapOnce.Do(func() {
		if p.Stdin != nil {
			if shutdownMsg != "" {
				_, _ = io.WriteString(p.Stdin, shutdownMsg)
			}
			_ = p.Stdin.Close()
			p.Stdin = nil
		}
		kill := func() {
			if killGroup {
				KillProcessGroup(p.Cmd)
			} else if p.Cmd.Process != nil {
				_ = p.Cmd.Process.Kill()
			}
		}
		if p.Cmd != nil {
			if grace > 0 {
				done := make(chan struct{})
				go func() { _ = p.Cmd.Wait(); close(done) }()
				select {
				case <-done:
				case <-time.After(grace):
					kill()
					<-done
				}
			} else {
				kill()
				_ = p.Cmd.Wait()
			}
		}
		if p.readerStop != nil {
			close(p.readerStop)
			p.readerStop = nil
		}
		if p.readerDone != nil {
			<-p.readerDone
			p.readerDone = nil
		}
	})
}

func (p *LineProcess) Stderr() []byte {
	p.Reap("", 0, true)
	p.stderrOnce.Do(func() {
		if p.stderrCh != nil {
			p.stderrRaw = <-p.stderrCh
		}
	})
	return p.stderrRaw
}
