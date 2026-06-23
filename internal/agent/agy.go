package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"github.com/kunchenguid/no-mistakes/internal/shellenv"
)

// agyAgent spawns the agy CLI for each invocation. agy reads its prompt via
// --print/-p and emits plain text on stdout. The lifecycle mirrors pi/codex:
// one process per Run, no managed server.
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
	prompt := buildAgyPrompt(opts.Prompt, opts.JSONSchema)
	args := a.buildArgs(prompt)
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

	text, err := readAgyOutput(ctx, stdout, opts.OnChunk)
	if err != nil {
		stderrWG.Wait()
		_ = cmd.Wait()
		return nil, fmt.Errorf("agy read output: %w", err)
	}

	stderrWG.Wait()
	if err := cmd.Wait(); err != nil {
		stderr := strings.TrimSpace(string(stderrBuf))
		if stderr != "" {
			return nil, fmt.Errorf("agy exited: %w: %s", err, stderr)
		}
		return nil, fmt.Errorf("agy exited: %w", err)
	}

	return finalizeTextResult("agy", text, opts.JSONSchema, TokenUsage{})
}

func (a *agyAgent) Close() error { return nil }

// buildArgs constructs the agy CLI arguments. User-supplied extraArgs are
// inserted before the managed prompt flag so user flags (e.g. --model) take
// effect first.
func (a *agyAgent) buildArgs(prompt string) []string {
	args := make([]string, 0, len(a.extraArgs)+4)
	args = append(args, a.extraArgs...)
	args = append(args, "--print", prompt)
	if !agyUserSetPermissionMode(a.extraArgs) {
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

// buildAgyPrompt appends a JSON-output contract to the user prompt when a
// schema is provided. agy has no equivalent of --json-schema, so we inline
// the schema requirement in the prompt the same way pi does.
func buildAgyPrompt(prompt string, schema json.RawMessage) string {
	if len(schema) == 0 {
		return prompt
	}
	pretty, err := json.MarshalIndent(json.RawMessage(schema), "", "  ")
	if err != nil {
		pretty = []byte(schema)
	}
	return prompt + "\n\n## no-mistakes final output contract\n\n" +
		"When the iteration is complete, your final assistant response must be only valid JSON matching this JSON Schema. " +
		"Do not wrap it in Markdown fences. Do not include prose before or after the JSON object.\n\n" +
		string(pretty)
}

// readAgyOutput reads plain text from agy's stdout, emitting chunks via
// onChunk if set, and returns the full response text.
func readAgyOutput(ctx context.Context, r io.Reader, onChunk func(string)) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 256*1024*1024)
	var sb strings.Builder
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}
		line := scanner.Text()
		sb.WriteString(line)
		sb.WriteByte('\n')
		if onChunk != nil {
			onChunk(line + "\n")
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return strings.TrimSpace(sb.String()), nil
}

func agyUserSetPermissionMode(extraArgs []string) bool {
	for _, arg := range extraArgs {
		if arg == "--dangerously-skip-permissions" ||
			arg == "--sandbox" ||
			strings.HasPrefix(arg, "--sandbox=") {
			return true
		}
	}
	return false
}
