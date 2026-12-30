package media

import (
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestLineProcessConcurrentWriteStdinAndReapNoRaceOrPanic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh subprocess race test")
	}
	for range 8 {
		cmd := exec.Command("sh", "-c", `printf 'ready\n'; cat >/dev/null`)
		proc, err := StartLineProcess(cmd, 4096, 4096, 4, 4096, true)
		if err != nil {
			t.Fatalf("StartLineProcess: %v", err)
		}
		if res, ok := <-proc.Lines; !ok || res.Err != nil {
			proc.Reap("", 0, true)
			t.Fatalf("expected ready line, got ok=%v err=%v", ok, res.Err)
		}

		payload := make([]byte, 8192)
		for i := range payload {
			payload[i] = 'a'
		}
		var wg sync.WaitGroup
		stopWrite := make(chan struct{})
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stopWrite:
						return
					default:
					}
					if _, err := proc.WriteStdin(payload); err != nil {
						return
					}
				}
			}()
		}

		// Concurrently trigger CloseStdin, Kill, StopReader, Reap, and Stderr.
		time.Sleep(5 * time.Millisecond)
		var reapWG sync.WaitGroup
		reapWG.Add(3)
		go func() { defer reapWG.Done(); _ = proc.CloseStdin() }()
		go func() { defer reapWG.Done(); proc.Reap("", 0, true) }()
		go func() { defer reapWG.Done(); _ = proc.Stderr() }()

		reapWG.Wait()
		close(stopWrite)
		wg.Wait()
	}
}

func TestLineProcessReapDoesNotDeadlockWhenStdoutChannelFull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh subprocess deadlock test")
	}
	// Child floods stdout so Lines buffer (cap=1) fills up while no consumer drains it.
	cmd := exec.Command("sh", "-c", `i=0; while [ "$i" -lt 200 ]; do printf 'line-%d\n' "$i"; i=$((i+1)); done; sleep 10`)
	proc, err := StartLineProcess(cmd, 4096, 4096, 1, 4096, true)
	if err != nil {
		t.Fatalf("StartLineProcess: %v", err)
	}
	time.Sleep(20 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		proc.Reap("", 0, true)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Reap deadlocked with full stdout channel")
	}
}
