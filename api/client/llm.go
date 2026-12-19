package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/kardolus/chatgpt-cli/api"
	"github.com/kardolus/chatgpt-cli/history"
	"github.com/kardolus/chatgpt-cli/internal"
)

const (
	ErrEmptyResponse   = "empty response"
	ErrRealTime        = "model %q requires the Realtime API (WebSocket/WebRTC) and is not supported yet"
	ErrWebSearch       = "model %q is not compatible with the web search feature"
	ErrWebCombination  = "web search cannot be combined with %s; disable one of them"
	SearchModelPattern = "-search"
	gptPrefix          = "gpt"
	o1Prefix           = "o1"
	o1ProPattern       = "o1-pro"
	gpt5Pattern        = "gpt-5"
	realTimePattern    = "realtime"
	messageType        = "message"
	outputTextType     = "output_text"
	openAIHost         = "api.openai.com"

	reasoningEffortNone = "none"
)

var gptGenerationRegex = regexp.MustCompile(`^gpt-(\d+)(?:[.-]|$)`)

// ListModels retrieves a list of all available models from the OpenAI API.
// The models are returned as a slice of strings, each entry representing a model ID.
// Models that have an ID starting with 'gpt' are included.
// The currently active model is marked with an asterisk (*) in the list.
// In case of an error during the retrieval or processing of the models,
// the method returns an error. If the API response is empty, an error is returned as well.
func (c *Client) ListModels() ([]string, error) {
	var result []string

	endpoint := c.getEndpoint(c.Config.ModelsPath)

	c.printRequestDebugInfo(endpoint, nil, nil)

	raw, err := c.Caller.Get(context.Background(), c.getEndpoint(c.Config.ModelsPath))
	c.printResponseDebugInfo(raw)

	if err != nil {
		return nil, err
	}

	var response api.ListModelsResponse
	if err := c.processResponse(raw, &response); err != nil {
		return nil, err
	}

	sort.Slice(response.Data, func(i, j int) bool {
		return response.Data[i].Id < response.Data[j].Id
	})

	for _, model := range response.Data {
		if strings.HasPrefix(model.Id, gptPrefix) || strings.HasPrefix(model.Id, o1Prefix) {
			if model.Id != c.Config.Model {
				result = append(result, fmt.Sprintf("- %s", model.Id))
				continue
			}
			result = append(result, fmt.Sprintf("* %s (current)", model.Id))
		}
	}

	return result, nil
}

// Query sends a query to the API, returning the response as a string along with the token usage.
//
// It takes a context `ctx` and an input string, constructs a request body, and makes a POST API call.
// The context allows for request scoping, timeouts, and cancellation handling.
//
// Returns the API response string, the number of tokens used, and an error if any issues occur.
// If the response contains choices, it decodes the JSON and returns the content of the first choice.
//
// Parameters:
//   - ctx: A context.Context that controls request cancellation and deadlines.
//   - input: The query string to send to the API.
//
// Returns:
//   - string: The content of the first response choice from the API.
//   - int: The total number of tokens used in the request.
//   - error: An error if the request fails or the response is invalid.
func (c *Client) Query(ctx context.Context, input string) (string, int, error) {
	c.prepareQuery(input)

	var (
		response   string
		tokensUsed int
		err        error
	)

	if c.useResponsesAPI(ctx) {
		response, tokensUsed, err = c.queryResponses(ctx)
	} else {
		// The Completions path also handles model-driven tool calls (looping
		// when tools are enabled); with tools off it is a single request.
		response, tokensUsed, err = c.queryCompletions(ctx)
	}
	if err != nil {
		return "", tokensUsed, err
	}

	c.updateHistory(response)

	return response, tokensUsed, nil
}

func (c *Client) queryResponses(ctx context.Context) (string, int, error) {
	body, err := c.createBody(ctx, false)
	if err != nil {
		return "", 0, err
	}

	endpoint := c.getChatEndpoint(ctx)
	c.printRequestDebugInfo(endpoint, body, nil)

	raw, err := c.Caller.Post(ctx, endpoint, body, false)
	c.printResponseDebugInfo(raw)
	if err != nil {
		return "", 0, err
	}

	var res api.ResponsesResponse
	if err := c.processResponse(raw, &res); err != nil {
		return "", 0, err
	}
	tokensUsed := res.Usage.TotalTokens

	var response string
	for _, output := range res.Output {
		if output.Type != messageType {
			continue
		}
		for _, content := range output.Content {
			if content.Type == outputTextType {
				response = content.Text
				break
			}
		}
	}

	if response == "" {
		return "", tokensUsed, errors.New("no response returned")
	}

	return response, tokensUsed, nil
}

// Stream sends a query to the API and processes the response as a stream.
//
// It takes a context `ctx` and an input string, constructs a request body, and makes a POST API call.
// The context allows for request scoping, timeouts, and cancellation handling.
//
// The method creates a request body with the input and calls the API using the `Post` method.
// The actual processing of the streamed response is handled inside the `Post` method.
//
// Parameters:
//   - ctx: A context.Context that controls request cancellation and deadlines.
//   - input: The query string to send to the API.
//
// Returns:
//   - error: An error if the request fails or the response is invalid.
func (c *Client) Stream(ctx context.Context, input string) error {
	c.prepareQuery(input)

	body, err := c.createBody(ctx, true)
	if err != nil {
		return err
	}

	endpoint := c.getChatEndpoint(ctx)

	c.printRequestDebugInfo(endpoint, body, nil)

	result, err := c.Caller.Post(ctx, endpoint, body, true)
	if err != nil {
		return err
	}

	c.updateHistory(string(result))

	return nil
}

func (c *Client) addQuery(query string) {
	message := api.Message{
		Role:    UserRole,
		Content: query,
	}

	c.History = append(c.History, history.History{
		Message:   message,
		Timestamp: c.timer.Now(),
	})
	c.truncateHistory()
}

func (c *Client) createBody(ctx context.Context, stream bool) ([]byte, error) {
	caps := GetCapabilities(c.Config.Model)

	if caps.IsRealtime {
		return nil, fmt.Errorf(ErrRealTime, c.Config.Model)
	}

	if c.Config.Web && !caps.SupportsWebSearch {
		return nil, fmt.Errorf(ErrWebSearch, c.Config.Model)
	}

	if c.Config.Web {
		if feature := c.completionsOnlyFeature(ctx); feature != "" {
			return nil, fmt.Errorf(ErrWebCombination, feature)
		}
	}

	if c.useResponsesAPI(ctx) {
		req, err := c.createResponsesRequest(ctx, stream)
		if err != nil {
			return nil, err
		}
		return json.Marshal(req)
	}

	req, err := c.createCompletionsRequest(ctx, stream)
	if err != nil {
		return nil, err
	}
	return json.Marshal(req)
}

func (c *Client) createCompletionsRequest(ctx context.Context, stream bool) (*api.CompletionsRequest, error) {
	var messages []api.Message
	caps := GetCapabilities(c.Config.Model)

	for index, item := range c.History {
		if caps.OmitFirstSystemMsg && index == 0 {
			continue
		}
		messages = append(messages, item.Message)
	}

	messages, err := c.appendMediaMessages(ctx, messages)
	if err != nil {
		return nil, err
	}

	req := &api.CompletionsRequest{
		Messages:  messages,
		Model:     c.Config.Model,
		MaxTokens: c.Config.MaxTokens,
		Seed:      c.Config.Seed,
		Stream:    stream,
	}

	if caps.SupportsPenalties {
		req.FrequencyPenalty = c.Config.FrequencyPenalty
		req.PresencePenalty = c.Config.PresencePenalty
	}
	if caps.SupportsReasoningEffort && c.isOpenAIHost() {
		req.ReasoningEffort = c.Config.Effort
	}

	if caps.SupportsTemperature {
		req.Temperature = c.Config.Temperature
	}
	if caps.SupportsTopP {
		req.TopP = c.Config.TopP
	}

	rf, err := buildResponseFormat(c.Config.ResponseFormat)
	if err != nil {
		return nil, err
	}
	req.ResponseFormat = rf

	if c.toolsEnabled() {
		defs, err := c.toolExecutor.Definitions(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to load tool definitions: %w", err)
		}
		if len(defs) > 0 {
			req.Tools = defs
			req.ToolChoice = "auto"
			if caps.SupportsReasoningEffort {
				// Chat Completions rejects function tools on these models
				// unless reasoning is switched off.
				req.ReasoningEffort = reasoningEffortNone
			}
		}
	}

	return req, nil
}

// buildResponseFormat maps the response_format config into an API value:
//   - ""            -> nil (no structured output)
//   - "json_object" -> plain JSON mode
//   - anything else -> treated as a JSON Schema and wrapped as json_schema
func buildResponseFormat(spec string) (*api.ResponseFormat, error) {
	spec = strings.TrimSpace(spec)
	switch spec {
	case "":
		return nil, nil
	case "json_object":
		return &api.ResponseFormat{Type: "json_object"}, nil
	default:
		if !json.Valid([]byte(spec)) {
			return nil, fmt.Errorf("response_format must be \"json_object\" or a valid JSON schema")
		}
		// strict:false is the safe default — OpenAI strict mode only accepts a
		// subset of JSON Schema (objects with additionalProperties:false, all
		// fields required, ...), so forcing it would 400 on many valid schemas.
		wrapped, err := json.Marshal(map[string]interface{}{
			"name":   "response",
			"strict": false,
			"schema": json.RawMessage(spec),
		})
		if err != nil {
			return nil, err
		}
		return &api.ResponseFormat{Type: "json_schema", JSONSchema: wrapped}, nil
	}
}

func (c *Client) createResponsesRequest(ctx context.Context, stream bool) (*api.ResponsesRequest, error) {
	var messages []api.Message
	caps := GetCapabilities(c.Config.Model)

	for index, item := range c.History {
		if caps.OmitFirstSystemMsg && index == 0 {
			continue
		}
		messages = append(messages, item.Message)
	}

	messages, err := c.appendMediaMessages(ctx, messages)
	if err != nil {
		return nil, err
	}

	req := &api.ResponsesRequest{
		Model:           c.Config.Model,
		Input:           messages,
		MaxOutputTokens: c.Config.MaxTokens,
		Reasoning: api.Reasoning{
			Effort: c.Config.Effort,
		},
		Stream: stream,
	}

	if caps.SupportsTemperature {
		req.Temperature = c.Config.Temperature
	}
	if caps.SupportsTopP {
		req.TopP = c.Config.TopP
	}

	if c.Config.Web {
		req.Tools = append(req.Tools, api.Tool{
			Type:              "web_search",
			SearchContextSize: c.Config.WebContextSize,
		})
	}

	return req, nil
}

// completionsOnlyFeature names the requested feature that is only implemented on
// the Chat Completions path, or returns "" when there is none.
func (c *Client) completionsOnlyFeature(ctx context.Context) string {
	if c.toolsEnabled() {
		return "function calling (--tools)"
	}
	if strings.TrimSpace(c.Config.ResponseFormat) != "" {
		return "structured output (--json / --response-format)"
	}
	if _, ok := ctx.Value(internal.BinaryDataKey).([]byte); ok {
		return "image input"
	}
	if _, ok := ctx.Value(internal.ImagePathKey).(string); ok {
		return "image input"
	}
	return ""
}

// isOpenAIHost reports whether requests go to OpenAI itself (including regional
// hosts such as eu.api.openai.com) rather than to a compatible provider.
func (c *Client) isOpenAIHost() bool {
	u, err := url.Parse(c.Config.URL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == openAIHost || strings.HasSuffix(host, "."+openAIHost)
}

// useResponsesAPI picks the API for this request. GPT-5 and later use the
// Responses API, except for the features only Chat Completions implements here.
// GPT-6 and later also stay on Chat Completions for non-OpenAI hosts, which
// often have no Responses API; web search always needs the Responses API.
func (c *Client) useResponsesAPI(ctx context.Context) bool {
	caps := GetCapabilities(c.Config.Model)
	if !caps.UsesResponsesAPI {
		return false
	}
	if c.Config.Web {
		return true
	}
	if caps.SupportsReasoningEffort && c.completionsOnlyFeature(ctx) != "" {
		return false
	}
	return gptGeneration(c.Config.Model) < 6 || c.isOpenAIHost()
}

func (c *Client) getChatEndpoint(ctx context.Context) string {
	var endpoint string
	if c.useResponsesAPI(ctx) {
		endpoint = c.getEndpoint(c.Config.ResponsesPath)
	} else {
		endpoint = c.getEndpoint(c.Config.CompletionsPath)
	}
	return endpoint
}

func (c *Client) getEndpoint(path string) string {
	return c.Config.URL + path
}

func (c *Client) prepareQuery(input string) {
	if c.Config.OmitHistory {
		c.History = nil
		c.addQuery(input)
		return
	}

	c.initHistory()
	c.addQuery(input)
}

func (c *Client) processResponse(raw []byte, v interface{}) error {
	if raw == nil {
		return errors.New(ErrEmptyResponse)
	}

	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("failed to decode response: %w", err)
	}

	return nil
}

type ModelCapabilities struct {
	SupportsTemperature bool
	SupportsTopP        bool
	SupportsStreaming   bool
	SupportsWebSearch   bool
	UsesResponsesAPI    bool
	OmitFirstSystemMsg  bool
	IsRealtime          bool
	SupportsPenalties   bool
	// SupportsReasoningEffort means Chat Completions accepts reasoning_effort.
	SupportsReasoningEffort bool
}

// gptGeneration returns the major version of an OpenAI GPT model name
// ("gpt-6.1-terra" -> 6), or 0 when the name isn't of that form.
func gptGeneration(model string) int {
	m := gptGenerationRegex.FindStringSubmatch(strings.ToLower(strings.TrimSpace(model)))
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	if n == 35 { // Azure spells GPT-3.5 "gpt-35-turbo"
		return 3
	}
	return n
}

func GetCapabilities(model string) ModelCapabilities {
	isSearch := strings.Contains(model, SearchModelPattern)
	generation := gptGeneration(model)
	// The substring match keeps provider-prefixed names ("openai/gpt-5") working.
	isGpt5Plus := generation >= 5 || strings.Contains(model, gpt5Pattern)

	// GPT-6 only accepts the default temperature, so it is never sent.
	supportsTemp := !isSearch && generation < 6
	supportsTopP := !isSearch && !isGpt5Plus

	return ModelCapabilities{
		SupportsTemperature: supportsTemp,
		SupportsTopP:        supportsTopP,
		SupportsStreaming:   !strings.Contains(model, o1ProPattern),
		UsesResponsesAPI:    strings.Contains(model, o1ProPattern) || isGpt5Plus,
		OmitFirstSystemMsg:  strings.HasPrefix(model, o1Prefix) && !strings.Contains(model, o1ProPattern),
		IsRealtime:          strings.Contains(model, realTimePattern),
		SupportsWebSearch:   isGpt5Plus && !isSearch,
		SupportsPenalties:   !isGpt5Plus,

		SupportsReasoningEffort: isGpt5Plus,
	}
}
