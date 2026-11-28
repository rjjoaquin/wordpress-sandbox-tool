package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type Executor interface {
	Run(context.Context, string, io.Reader, io.Writer, string, ...string) (string, error)
}

type Commands struct{}

// Bound diagnostic output so a failed build cannot fill application memory.
type tailBuffer struct {
	mu   sync.Mutex
	data []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.data = append(b.data, p...)
	if len(b.data) > 16000 {
		b.data = b.data[len(b.data)-16000:]
	}
	return n, nil
}
func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(bytes.Clone(b.data))
}

func (Commands) Run(ctx context.Context, dir string, input io.Reader, output io.Writer, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Stdin = dir, input
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var diagnostics tailBuffer
	var stdout tailBuffer
	cmd.Stderr = &diagnostics
	if output != nil {
		cmd.Stdout = output
	} else {
		cmd.Stdout = &stdout
	}
	prepareCommand(cmd)
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	cleanup, err := containCommand(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", err
	}
	defer cleanup()
	if err = cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%s failed: %s", name, strings.TrimSpace(diagnostics.String()+"\n"+stdout.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
