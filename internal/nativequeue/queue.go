package nativequeue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"agent-harness/internal/nativecontrol"
)

const maxCommandOutput = 64 << 10

type cappedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len() < maxCommandOutput {
		remaining := maxCommandOutput - b.Len()
		if len(p) > remaining {
			_, _ = b.Buffer.Write(p[:remaining])
			b.overflow = true
			return len(p), nil
		}
		return b.Buffer.Write(p)
	}
	b.overflow = true
	return len(p), nil
}

type Runner func(context.Context, string, []string) ([]byte, error)

type notStartedError struct{ cause error }

func (e notStartedError) Error() string { return e.cause.Error() }
func (e notStartedError) Unwrap() error { return e.cause }

// NotStarted reports whether the queue attempt failed before starting a local
// command. A failure after launch cannot establish absence of a native effect.
func NotStarted(err error) bool {
	for err != nil {
		if _, ok := err.(notStartedError); ok {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

type Result struct {
	QueuedID string `json:"queued_message_id,omitempty"`
	Output   string `json:"output,omitempty"`
}

var queuedPattern = regexp.MustCompile(`Queued message ([^ ]+) for thread ([^ .]+)`)
var threadIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func ValidThreadID(thread string) bool {
	return threadIDPattern.MatchString(thread)
}

func Queue(ctx context.Context, codexPath, thread, message string) (Result, error) {
	return queueWithRunner(ctx, codexPath, thread, message, "", runQueueCommand)
}

func QueueAtSocket(ctx context.Context, codexPath, thread, message, socketPath string) (Result, error) {
	if err := nativecontrol.ValidateControlSocket(socketPath); err != nil {
		return Result{}, notStartedError{cause: err}
	}
	return queueWithRunner(ctx, codexPath, thread, message, socketPath, runQueueCommand)
}

func runQueueCommand(ctx context.Context, path string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var output cappedBuffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		return nil, notStartedError{cause: err}
	}
	err := cmd.Wait()
	if output.overflow {
		return output.Bytes(), errors.New("native queue output exceeded bound")
	}
	return output.Bytes(), err
}

func QueueWithRunner(ctx context.Context, codexPath, thread, message string, runner Runner) (Result, error) {
	return queueWithRunner(ctx, codexPath, thread, message, "", runner)
}

func queueWithRunner(ctx context.Context, codexPath, thread, message, socketPath string, runner Runner) (Result, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if strings.TrimSpace(codexPath) == "" || strings.TrimSpace(thread) == "" || strings.TrimSpace(message) == "" {
		return Result{}, notStartedError{cause: errors.New("codex path, thread and message are required")}
	}
	if len(message) > 2000 || !ValidThreadID(thread) {
		return Result{}, notStartedError{cause: errors.New("native queue requires a thread UUID and a bounded directive")}
	}
	args := []string{"queue", "--thread", thread, "--message", message}
	if socketPath != "" {
		args = append(args, "--remote", "unix://"+socketPath, "--resume")
	}
	data, err := runner(ctx, codexPath, args)
	result := Result{Output: strings.TrimSpace(string(data))}
	if err != nil {
		return result, err
	}
	match := queuedPattern.FindStringSubmatch(result.Output)
	if len(match) != 3 || !strings.EqualFold(match[2], thread) {
		return result, fmt.Errorf("native queue returned no verified queued message for target")
	}
	result.QueuedID = match[1]
	return result, nil
}
