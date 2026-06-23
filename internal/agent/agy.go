package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"github.com/kunchenguid/no-mistakes/internal/shellenv"
)

// agyAgent spawns the agy CLI for each invocation.
type agyAgent struct {
	bin       string
	extraArgs []string
}

func (a *agyAgent) Name() string { return "agy" }

func (a *agyAgent) Run(ctx context.Context, opts RunOpts) (*Result, error) {
	return runWithRetry(ctx, "agy", opts, claudeMaxRetries, agyRetryClassifier, nil, func() (*Result, error) {
		return a.runOnce(ctx, opts)
	})
}

func (a *agyAgent) runOnce(ctx context.Context, opts RunOpts) (*Result, error) {
	args := a.buildArgs(opts.Prompt, opts.JSONSchema)
	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Dir = opts.CWD
	cmd.Stdin = nil
	cmd.Env = gitSafeEnv(opts.CWD)
	// Run in a dedicated process group so cancelling ctx kills the agy CLI
	// and any subprocesses it spawns, not just the direct child.
	shellenv.ConfigureShellCommand(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("agy stdout pipe: %w", err)
	}

	var stderrBuf []byte
	var stderrWG sync.WaitGroup
	stderrR, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("agy stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("agy start: %w", err)
	}

	stderrWG.Add(1)
	go func() {
		defer stderrWG.Done()
		stderrBuf, _ = io.ReadAll(stderrR)
	}()

	var usage TokenUsage
	var result *claudeResult // reuse claudeResult since the wire event schema is identical
	if err := parseClaudeEvents(ctx, stdout, opts.OnChunk, &usage, &result); err != nil {
		stderrWG.Wait()
		_ = cmd.Wait()
		return nil, fmt.Errorf("agy parse events: %w", err)
	}

	stderrWG.Wait()
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("agy exited: %w: %s", err, string(stderrBuf))
	}

	if result == nil {
		return nil, fmt.Errorf("agy returned no result event")
	}

	res, err := finalizeClaudeResult(result, opts.JSONSchema, usage)
	if errors.Is(err, errNoStructuredOutput) && opts.OnChunk != nil {
		opts.OnChunk(fmt.Sprintf("structured output missing: subtype=%s, text_len=%d, input_tokens=%d, output_tokens=%d",
			result.Subtype, len(result.text), usage.InputTokens, usage.OutputTokens))
		opts.OnChunk(fmt.Sprintf("raw result event: %s", string(result.rawEvent)))
	}
	return res, err
}

func (a *agyAgent) Close() error { return nil }

// buildArgs constructs the agy CLI arguments. User-supplied extraArgs
// are inserted ahead of the managed flags.
func (a *agyAgent) buildArgs(prompt string, schema json.RawMessage) []string {
	args := make([]string, 0, len(a.extraArgs)+8)
	args = append(args, a.extraArgs...)
	args = append(args,
		"-p", prompt,
		"--verbose",
		"--output-format", "stream-json",
	)
	if len(schema) > 0 {
		args = append(args, "--json-schema", string(schema))
	}
	if !agyUserSetPermissionMode(a.extraArgs) {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

func agyUserSetPermissionMode(extraArgs []string) bool {
	for _, arg := range extraArgs {
		if arg == "--dangerously-skip-permissions" ||
			arg == "--permission-mode" ||
			strings.HasPrefix(arg, "--permission-mode=") {
			return true
		}
	}
	return false
}
