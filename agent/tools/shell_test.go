package tools_test

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/sclevine/spec"
	"github.com/sclevine/spec/report"

	"github.com/kardolus/chatgpt-cli/agent/tools"
)

func TestUnitShellRunner(t *testing.T) {
	spec.Run(t, "Testing ExecShellRunner", testShellRunner, spec.Report(report.Terminal{}))
}

func testShellRunner(t *testing.T, when spec.G, it spec.S) {
	it.Before(func() { RegisterTestingT(t) })

	run := tools.NewExecShellRunner().Run

	it("captures output", func() {
		res, err := run(context.Background(), t.TempDir(), "echo", "hi")
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Stdout).To(Equal("hi\n"))
		Expect(res.ExitCode).To(BeZero())
	})

	it("returns a non-zero exit code as a result, not an error", func() {
		res, err := run(context.Background(), t.TempDir(), "ls", "does-not-exist")
		Expect(err).NotTo(HaveOccurred())
		Expect(res.ExitCode).NotTo(BeZero())
		Expect(res.Stderr).NotTo(BeEmpty())
	})

	it("returns an error when the command cannot be started", func() {
		_, err := run(context.Background(), t.TempDir(), "no-such-command-xyz")
		Expect(err).To(MatchError(ContainSubstring("could not run")))
	})

	it("explains that there is no shell when given a pipeline", func() {
		_, err := run(context.Background(), t.TempDir(), "ls | wc -l")
		Expect(err).To(MatchError(ContainSubstring("there is no shell")))
	})
}
