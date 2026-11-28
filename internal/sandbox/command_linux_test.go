package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCommandCancellationTerminatesChildProcess(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (Commands{}).Run(ctx, "", nil, nil, "sh", "-c", `sleep 60 & echo $! > "$1"; wait`, "fixture", marker)
		done <- err
	}()
	var pid int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(marker); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("child fixture did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected cancellation result: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("command did not stop")
	}
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if os.IsNotExist(err) {
			return
		}
		fields := strings.Fields(string(b))
		if len(fields) > 2 && fields[2] == "Z" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("child process is still running")
}

func TestCommandKeepsStderrOutOfParsedOutput(t *testing.T) {
	out, err := (Commands{}).Run(context.Background(), "", nil, nil, "sh", "-c", "printf '6.8.3'; printf 'diagnostic' >&2")
	if err != nil || out != "6.8.3" {
		t.Fatalf("stdout was contaminated: %q %v", out, err)
	}
}
