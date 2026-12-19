package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/kardolus/chatgpt-cli/agent/types"
	"os/exec"
	"strings"
	"time"
)

type Shell interface {
	Run(
		ctx context.Context,
		workDir string,
		name string,
		args ...string,
	) (types.Result, error)
}

type ExecShellRunner struct{}

func NewExecShellRunner() *ExecShellRunner {
	return &ExecShellRunner{}
}

func (r *ExecShellRunner) Run(
	ctx context.Context,
	workDir string,
	name string,
	args ...string,
) (types.Result, error) {
	start := time.Now()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = workDir

	var outb, errb bytes.Buffer
	cmd.Stdout = &outb
	cmd.Stderr = &errb

	err := cmd.Run()

	exit := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			// The command never started (e.g. not found). Report it: an empty
			// "success" would leave the agent guessing.
			return types.Result{}, startError(name, err)
		}
	}

	return types.Result{
		Stdout:   outb.String(),
		Stderr:   errb.String(),
		ExitCode: exit,
		Duration: time.Since(start),
	}, nil
}

func startError(name string, err error) error {
	if strings.ContainsAny(name, " \t\n|&;<>") {
		return fmt.Errorf("could not run %q: command must be a single executable with its arguments in args; "+
			"there is no shell, so pipes and redirects don't work: %w", name, err)
	}
	return fmt.Errorf("could not run %q: %w", name, err)
}
