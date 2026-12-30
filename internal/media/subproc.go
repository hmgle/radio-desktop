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
	Cmd         *exec.Cmd
	Stdin       io.WriteCloser // immutable after StartLineProcess; prefer WriteStdin/CloseStdin
	Lines       <-chan LineResult
	stdinMu     sync.Mutex
	stdinClosed bool
	killMu      sync.Mutex
	waited      bool
	stderrCh    <-chan []byte
	stderrOnce  sync.Once
	stderrRaw   []byte
	readerStop  chan struct{} // immutable after StartLineProcess
	readerDone  chan struct{} // immutable after StartLineProcess
	stopOnce    sync.Once
	reapOnce    sync.Once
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
	readerStop := make(chan struct{})
	readerDone := make(chan struct{})
	p := &LineProcess{Cmd: cmd, Stdin: stdin, readerStop: readerStop, readerDone: readerDone}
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
		defer close(readerDone)
		defer close(lines)
		br := bufio.NewReaderSize(stdout, max(4096, lineBufSize))
		for {
			line, rerr := ReadLineBounded(br, maxLineBytes, false)
			select {
			case lines <- LineResult{line, rerr}:
			case <-readerStop:
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	return p, nil
}

func (p *LineProcess) WriteStdin(b []byte) (int, error) {
	if p == nil || p.Stdin == nil {
		return 0, io.ErrClosedPipe
	}
	p.stdinMu.Lock()
	closed := p.stdinClosed
	p.stdinMu.Unlock()
	if closed {
		return 0, io.ErrClosedPipe
	}
	return p.Stdin.Write(b)
}

func (p *LineProcess) CloseStdin() error {
	if p == nil || p.Stdin == nil {
		return nil
	}
	p.stdinMu.Lock()
	if p.stdinClosed {
		p.stdinMu.Unlock()
		return nil
	}
	p.stdinClosed = true
	p.stdinMu.Unlock()
	return p.Stdin.Close()
}

func (p *LineProcess) Kill(killGroup bool) {
	if p == nil || p.Cmd == nil {
		return
	}
	p.killMu.Lock()
	defer p.killMu.Unlock()
	if p.waited {
		return
	}
	if killGroup {
		KillProcessGroup(p.Cmd)
	} else if p.Cmd.Process != nil {
		_ = p.Cmd.Process.Kill()
	}
}

func (p *LineProcess) StopReader() {
	if p == nil || p.readerStop == nil {
		return
	}
	p.stopOnce.Do(func() {
		close(p.readerStop)
	})
}

func (p *LineProcess) Reap(shutdownMsg string, grace time.Duration, killGroup bool) {
	if p == nil {
		return
	}
	p.reapOnce.Do(func() {
		if shutdownMsg != "" {
			_, _ = p.WriteStdin([]byte(shutdownMsg))
		}
		_ = p.CloseStdin()
		if p.Cmd != nil {
			if grace > 0 {
				done := make(chan struct{})
				go func() {
					_ = p.Cmd.Wait()
					p.killMu.Lock()
					p.waited = true
					p.killMu.Unlock()
					close(done)
				}()
				select {
				case <-done:
				case <-time.After(grace):
					p.Kill(killGroup)
					<-done
				}
			} else {
				p.Kill(killGroup)
				_ = p.Cmd.Wait()
				p.killMu.Lock()
				p.waited = true
				p.killMu.Unlock()
			}
		}
		p.StopReader()
		if p.readerDone != nil {
			<-p.readerDone
		}
	})
}

func (p *LineProcess) Stderr() []byte {
	if p == nil {
		return nil
	}
	p.Reap("", 0, true)
	p.stderrOnce.Do(func() {
		if p.stderrCh != nil {
			p.stderrRaw = <-p.stderrCh
		}
	})
	return p.stderrRaw
}
