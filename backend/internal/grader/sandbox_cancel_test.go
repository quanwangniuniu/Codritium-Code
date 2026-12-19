package grader

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Stopping a turn that runs tests may not wait for a child of the wrapper
// that still holds its output.
func TestSandbox_CancelReturnsQuickly(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	started, script := filepath.Join(dir, "started"), filepath.Join(dir, "slow.sh")
	if err := os.WriteFile(script, []byte("touch '"+started+"'; sleep 8; echo '{}'\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Sandbox{Python: bash, Script: script}.RunPytest(ctx, SandboxInput{})
		done <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the wrapper never started")
		}
	}

	cancelled := time.Now()
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled run reported success")
	}
	if took := time.Since(cancelled); took > 4*time.Second {
		t.Fatalf("returned %s after the cancel, want under the 5s stop limit", took)
	}
}
