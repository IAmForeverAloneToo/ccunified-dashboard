package ccusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/mix"
)

// MixCommand is the hidden command that reads the logs for Mix as another
// account (see cli).
const MixCommand = "internal-mix"

// mixExecutable is the program Mix runs as another account (replaced in tests).
var mixExecutable = os.Executable

// Mix reads the logs ccusage reads for how each day's tokens were billed
// (see package mix). Like ccusage, it runs as AsUser when set: in a
// ccunified process of its own, so the account's files are read only with
// the account's rights.
func (r *Runner) Mix(ctx context.Context, opts mix.Options) (*mix.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	if r.AsUser == nil {
		if r.Env != nil {
			opts.Getenv = lookup(r.Env)
		}
		return mix.Read(opts)
	}
	exe, err := mixExecutable()
	if err != nil {
		return nil, err
	}
	args := []string{MixCommand, "--timezone", opts.Timezone}
	if opts.Since != "" {
		args = append(args, "--since", opts.Since)
	}
	if len(opts.Sizes) > 0 {
		sizes := make([]string, len(opts.Sizes))
		for i, s := range opts.Sizes {
			sizes[i] = strconv.FormatInt(s, 10)
		}
		args = append(args, "--sizes", strings.Join(sizes, ","))
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.WaitDelay = 5 * time.Second
	hideWindow(cmd)
	runAs(cmd, r.AsUser)
	cmd.Env = r.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("reading the logs took too long and was stopped")
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		return nil, fmt.Errorf("reading the logs failed: %w: %s", err, msg)
	}
	var report mix.Report
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		return nil, fmt.Errorf("reading the logs: unexpected output: %w", err)
	}
	return &report, nil
}

// lookup finds variables in an environment list (the last one wins, as in exec).
func lookup(env []string) func(string) string {
	return func(key string) string {
		v := ""
		for _, kv := range env {
			if k, val, ok := strings.Cut(kv, "="); ok && k == key {
				v = val
			}
		}
		return v
	}
}
