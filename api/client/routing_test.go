package client_test

import (
	"context"
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/sclevine/spec"
	"github.com/sclevine/spec/report"

	"github.com/kardolus/chatgpt-cli/api"
	config2 "github.com/kardolus/chatgpt-cli/config"
	"github.com/kardolus/chatgpt-cli/internal"
)

const responsesFinal = `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"total_tokens":3}}`

func TestUnitRouting(t *testing.T) {
	spec.Run(t, "Testing API routing", testRouting, spec.Report(report.Terminal{}))
}

func testRouting(t *testing.T, when spec.G, it spec.S) {
	it.Before(func() { RegisterTestingT(t) })

	cfg := func(model string) config2.Config {
		return config2.Config{
			Model: model, OmitHistory: true, URL: "https://api.openai.com", Effort: "low",
			MaxTokens: 4096, Temperature: 0.5, TopP: 0.9, FrequencyPenalty: 0.1, PresencePenalty: 0.2,
		}
	}

	// run performs one query and returns the request body as a generic map.
	run := func(ctx context.Context, c config2.Config, exec *stubExec, responses ...string) map[string]any {
		caller := &scriptCaller{}
		for _, r := range responses {
			caller.responses = append(caller.responses, []byte(r))
		}
		var err error
		if exec != nil {
			_, _, err = buildToolClient(caller, exec, c).Query(ctx, "hi")
		} else {
			_, _, err = buildToolClient(caller, nil, c).Query(ctx, "hi")
		}
		Expect(err).NotTo(HaveOccurred())
		var body map[string]any
		Expect(json.Unmarshal(caller.bodies[0], &body)).To(Succeed())
		return body
	}

	expectNoSampling := func(body map[string]any) {
		for _, k := range []string{"temperature", "top_p", "frequency_penalty", "presence_penalty"} {
			Expect(body).NotTo(HaveKey(k))
		}
	}

	it("sends plain GPT-6 queries to the Responses API without sampling parameters", func() {
		body := run(context.Background(), cfg("gpt-6-luna"), nil, responsesFinal)
		Expect(body).To(HaveKey("input"))
		Expect(body["reasoning"]).To(HaveKeyWithValue("effort", "low"))
		expectNoSampling(body)
	})

	it("sends JSON mode to Chat Completions with the configured effort", func() {
		c := cfg("gpt-6-luna")
		c.ResponseFormat = "json_object"
		body := run(context.Background(), c, nil, finalResp)
		Expect(body).To(HaveKey("messages"))
		Expect(body).To(HaveKey("response_format"))
		Expect(body).To(HaveKeyWithValue("reasoning_effort", "low"))
		expectNoSampling(body)
	})

	it("sends images to Chat Completions", func() {
		ctx := context.WithValue(context.Background(), internal.ImagePathKey, "https://example.com/a.png")
		for _, m := range []string{"gpt-5.2", "gpt-6-luna"} {
			Expect(run(ctx, cfg(m), nil, finalResp)).To(HaveKey("messages"), m)
		}
	})

	it("turns reasoning off for function calling", func() {
		c := cfg("gpt-6-luna")
		c.Tools = true
		exec := &stubExec{defs: []api.FunctionTool{weatherTool()}}
		body := run(context.Background(), c, exec, toolCallResp, finalResp)
		Expect(body).To(HaveKey("tools"))
		Expect(body).To(HaveKeyWithValue("reasoning_effort", "none"))
		Expect(exec.calls).To(HaveLen(1))
	})

	it("keeps GPT-6 on Chat Completions for other hosts, except for web search", func() {
		c := cfg("gpt-6-luna")
		c.URL = "https://api.openai.com.example.com"
		body := run(context.Background(), c, nil, finalResp)
		Expect(body).To(HaveKey("messages"))
		Expect(body).NotTo(HaveKey("reasoning_effort"))

		c.Web = true
		Expect(run(context.Background(), c, nil, responsesFinal)).To(HaveKey("input"))
	})

	it("treats regional OpenAI hosts as OpenAI", func() {
		c := cfg("gpt-6-luna")
		c.URL = "https://eu.api.openai.com"
		Expect(run(context.Background(), c, nil, responsesFinal)).To(HaveKey("input"))
	})

	it("rejects web search combined with a Chat Completions feature, before any request", func() {
		c := cfg("gpt-6-luna")
		c.Web = true
		c.ResponseFormat = "json_object"
		caller := &scriptCaller{}
		_, _, err := buildToolClient(caller, nil, c).Query(context.Background(), "hi")
		Expect(err).To(MatchError(ContainSubstring("cannot be combined")))
		Expect(caller.bodies).To(BeEmpty())
	})

	it("leaves gpt-4o requests unchanged", func() {
		body := run(context.Background(), cfg("gpt-4o"), nil, finalResp)
		Expect(body).To(HaveKeyWithValue("temperature", 0.5))
		Expect(body).To(HaveKeyWithValue("top_p", 0.9))
		Expect(body).To(HaveKeyWithValue("frequency_penalty", 0.1))
		Expect(body).NotTo(HaveKey("reasoning_effort"))
	})
}
