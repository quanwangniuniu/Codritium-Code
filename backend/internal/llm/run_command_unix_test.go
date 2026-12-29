//go:build unix

package llm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A command's own child used to keep a stopped turn busy until it finished.
func TestRunCommand_CancelKillsWhatTheCommandStarted(t *testing.T) {
	tmp, err := NewSessionTmpFS(uuid.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tmp.Cleanup() })
	pidFile := filepath.Join(tmp.Dir(), "child.pid")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct{ out string }
	done := make(chan result, 1)
	go func() {
		out, _, _ := runCommandTool{}.Execute(ctx,
			map[string]any{"command": "sleep 30 & echo $! > child.pid; wait; echo finished"}, ToolDeps{TmpFS: tmp})
		done <- result{out}
	}()

	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0; {
		raw, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		if time.Now().After(deadline) {
			t.Fatal("the command never started its child")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancelled := time.Now()
	cancel()
	res := <-done
	if took := time.Since(cancelled); took > time.Second {
		t.Fatalf("returned %s after the cancel", took)
	}
	if !strings.Contains(res.out, `"cancelled":true`) || strings.Contains(res.out, "finished") {
		t.Fatalf("result = %s", res.out)
	}
	for deadline := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("the child is still running")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
