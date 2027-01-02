package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	openai "github.com/openai/openai-go/v3"
	openaioption "github.com/openai/openai-go/v3/option"
	"google.golang.org/genai"

	"github.com/windoze95/cantinarr-server/internal/mcp"
)

const (
	httpProviderMaxOutputTokens int64 = 16000
	httpProviderStreamTimeout         = 5 * time.Minute
	geminiStreamMaxAttempts           = 3
	geminiRetryBaseDelay              = 100 * time.Millisecond
	geminiMetadataBufferLimit         = 32
)

type openAIService struct {
	client     openai.Client
	model      openai.ChatModel
	toolServer *mcp.ToolServer
	// publicOpenAIModelContract enables endpoint-specific constraints from
	// OpenAI's public API catalog. OpenAI-compatible local models may use the
	// same model string with different capabilities, so their adapter leaves
	// this false.
	publicOpenAIModelContract bool
	// reasoningEffort is the admin-pinned shared reasoning_effort. Empty
	// means auto: interactive turns send no effort field and NextTurn keeps
	// its adaptive ladder. Grok services always leave it empty (the Grok
	// family rejects the field).
	reasoningEffort openai.ReasoningEffort
}

// NewOpenAIService builds a chat service against the OpenAI API, or against
// any OpenAI-compatible endpoint when baseURL is set (the admin-configured
// shared override). An empty baseURL deliberately passes no WithBaseURL so the
// SDK's own defaults stay in charge: api.openai.com in production, and the
// implicit OPENAI_BASE_URL env seam that tests and the lab stack point at
// fake upstreams. When baseURL is set it is applied after the SDK's env
// default, so the configured value wins over the env var. reasoningEffort is
// the admin-pinned effort for every turn (empty = auto). The endpoint counts
// as internet-bound and rides the admin's outbound proxy; NewLocalOpenAIService
// is the twin that defaults to direct.
func NewOpenAIService(apiKey, model, baseURL, reasoningEffort string, toolServer *mcp.ToolServer) *openAIService {
	if strings.TrimSpace(model) == "" {
		model = "gpt-4.1-mini"
	}
	publicModelContract := usesOpenAIAPICatalogSemantics(baseURL)
	if publicModelContract && openAIChatToolsRequireNoReasoning(openai.ChatModel(model)) {
		// Keep any profile-level pin in storage, but do not send it to these
		// models because Chat Completions tool calling requires `none`.
		reasoningEffort = string(openai.ReasoningEffortNone)
	}
	if publicModelContract && openAIBaseModelName(openai.ChatModel(model)) == "gpt-6-astra" && (reasoningEffort == "none" || reasoningEffort == "minimal") {
		reasoningEffort = string(openai.ReasoningEffortLow)
	}
	// GPT-4.1 is a supported low-cost chat model, but does not accept
	// reasoning_effort. Keep any saved pin intact in settings and omit it from
	// this model's requests; users can switch to a reasoning-capable model to
	// apply the pin again.
	if publicModelContract && openAIModelReasoningCapability(openai.ChatModel(model)) == openAIReasoningUnsupported {
		reasoningEffort = ""
	}
	service := newOpenAIService(apiKey, model, baseURL, reasoningEffort, toolServer, newHostedProviderHTTPClient(httpProviderStreamTimeout))
	service.publicOpenAIModelContract = publicModelContract
	return service
}

func usesOpenAIAPICatalogSemantics(baseURL string) bool {
	endpoint := strings.TrimSpace(baseURL)
	if endpoint == "" {
		return true // The public provider uses api.openai.com; SDK env overrides are test seams.
	}
	parsed, err := url.Parse(endpoint)
	return err == nil && strings.EqualFold(parsed.Scheme, "https") && strings.EqualFold(parsed.Hostname(), "api.openai.com")
}

// NewLocalOpenAIService is NewOpenAIService for the Local (OpenAI-compatible)
// provider: a missing key becomes the placeholder bearer most local servers
// ignore (localOpenAICredential), and the endpoint is dialed directly unless
// useProxy says the admin has declared it an internet host.
func NewLocalOpenAIService(apiKey, model, baseURL, reasoningEffort string, useProxy bool, toolServer *mcp.ToolServer) *openAIService {
	return newOpenAIService(localOpenAICredential(apiKey), model, baseURL, reasoningEffort, toolServer, newLocalProviderHTTPClient(httpProviderStreamTimeout, useProxy))
}

func newOpenAIService(apiKey, model, baseURL, reasoningEffort string, toolServer *mcp.ToolServer, client *http.Client) *openAIService {
	if model == "" {
		model = "gpt-5.5"
	}
	options := []openaioption.RequestOption{
		openaioption.WithAPIKey(apiKey),
		openaioption.WithHTTPClient(client),
		openaioption.WithRequestTimeout(httpProviderStreamTimeout),
	}
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		options = append(options, openaioption.WithBaseURL(baseURL))
	}
	return &openAIService{
		client:          openai.NewClient(options...),
		model:           openai.ChatModel(model),
		toolServer:      toolServer,
		reasoningEffort: openai.ReasoningEffort(strings.TrimSpace(reasoningEffort)),
	}
}

// localOpenAICredential substitutes the fixed placeholder bearer when the
// optional local-provider key is unset: most local OpenAI-compatible servers
// ignore auth, but the SDK always sends an Authorization header and some
// proxies reject an empty one.
func localOpenAICredential(key string) string {
	if strings.TrimSpace(key) == "" {
		return "cantinarr-local"
	}
	return key
}

// NewGrokService builds a chat service against xAI's OpenAI-compatible API.
// credential is a console.x.ai API key. Subscription OAuth uses the separate
// Grok Build Responses adapter. The base URL is pinned to api.x.ai;
// XAI_BASE_URL exists for tests, mirroring the other providers' seams.
func NewGrokService(credential, model string, toolServer *mcp.ToolServer) *openAIService {
	if model == "" {
		model = "grok-4.7"
	}
	baseURL := strings.TrimSpace(os.Getenv("XAI_BASE_URL"))
	if baseURL == "" {
		baseURL = "https://api.x.ai/v1"
	}
	return &openAIService{
		client: openai.NewClient(
			openaioption.WithAPIKey(credential),
			openaioption.WithBaseURL(baseURL),
			openaioption.WithHTTPClient(newHostedProviderHTTPClient(httpProviderStreamTimeout)),
			openaioption.WithRequestTimeout(httpProviderStreamTimeout),
		),
		model:      openai.ChatModel(model),
		toolServer: toolServer,
	}
}

func (s *openAIService) SendMessage(ctx context.Context, history transcript, chatCtx ChatContext, cb StreamCallbacks) (transcript, error) {
	if s.publicOpenAIModelContract && openAIResponsesToolsRequired(s.model) {
		return s.responsesAdapter().SendMessage(ctx, history, chatCtx, cb)
	}
	canReport := s.toolServer.CanReportProblems(chatCtx.Role)
	messages := []openai.ChatCompletionMessageParamUnion{
		openai.SystemMessage(systemPrompt(chatCtx.Role, canReport) + "\n\n" + dynamicContext(chatCtx)),
	}
	messages = append(messages, toOpenAIMessages(history)...)
	tools := toOpenAITools(s.toolServer.GetToolsForRole(chatCtx.Role))
	finalHistory := cloneTranscript(history)
	effort := s.reasoningEffort
	watch := newCarouselWatch(chatCtx.Role, canReport)

	for iteration := 0; iteration < maxToolIterations; iteration++ {
		params := openAIInteractiveParams(s.model, messages, tools, iteration == maxToolIterations-1, effort)

		message, finishReason, err := s.chatStream(ctx, params, cb)
		if err != nil && effort != "" && classifyOpenAIReasoningRejection(err) != openAIReasoningNotRejected {
			// The endpoint rejected the pinned reasoning_effort (a
			// non-reasoning model, or a proxy without the control). Drop the
			// field for the rest of this turn instead of failing the chat.
			effort = ""
			params = openAIInteractiveParams(s.model, messages, tools, iteration == maxToolIterations-1, effort)
			message, finishReason, err = s.chatStream(ctx, params, cb)
		}
		if err != nil {
			return finalHistory, err
		}
		if len(message.ToolCalls) == 0 {
			if finishReason == "tool_calls" {
				return finalHistory, fmt.Errorf("model requested tool use but sent no complete tool calls")
			}
			if finishReason == "length" && cb.OnText != nil {
				cb.OnText("\n\n_(Reply truncated at the length limit - ask me to continue.)_")
			}
			if message.Content != "" {
				finalHistory = append(finalHistory, openAIMessageToTranscript(message))
			}
			// The turn consumed media results and answered with titles but no
			// carousel: remind the model once, silently. Post-nudge text is
			// never streamed — the user already has the complete answer, only
			// the display_media call (whose media_results frame flows through
			// OnToolResult) is still owed.
			if iteration < maxToolIterations-2 && watch.shouldNudge(message.Content) {
				messages = append(messages, openAIMessageToParam(message))
				nudge := watch.markNudged(message.Content, &cb)
				messages = append(messages, openai.UserMessage(nudge))
				finalHistory = append(finalHistory, textTranscriptMessage(agentRoleUser, nudge))
				continue
			}
			return finalHistory, nil
		}

		messages = append(messages, openAIMessageToParam(message))
		finalHistory = append(finalHistory, openAIMessageToTranscript(message))
		var toolResultBlocks []transcriptBlock
		for _, toolCall := range message.ToolCalls {
			result, transcriptBlock, toolErr := s.runOpenAITool(ctx, toolCall, chatCtx, cb, watch)
			if toolErr != nil {
				return finalHistory, toolErr
			}
			messages = append(messages, result)
			toolResultBlocks = append(toolResultBlocks, transcriptBlock)
		}
		if len(toolResultBlocks) == 0 {
			return finalHistory, fmt.Errorf("model requested tool use but sent no tool calls")
		}
		finalHistory = append(finalHistory, transcriptMessage{Role: agentRoleUser, Content: toolResultBlocks})
	}

	return finalHistory, fmt.Errorf("agent loop exceeded %d iterations", maxToolIterations)
}

func openAIInteractiveParams(
	model openai.ChatModel,
	messages []openai.ChatCompletionMessageParamUnion,
	tools []openai.ChatCompletionToolUnionParam,
	forceText bool,
	effort openai.ReasoningEffort,
) openai.ChatCompletionNewParams {
	params := openai.ChatCompletionNewParams{
		Model:               model,
		Messages:            messages,
		MaxCompletionTokens: openai.Int(httpProviderMaxOutputTokens),
		Tools:               tools,
	}
	// Auto (empty) sends no field at all, so hosted models keep their own
	// defaults and OpenAI-compatible servers keep their native behavior.
	if effort != "" {
		params.ReasoningEffort = effort
	}
	if forceText && len(tools) > 0 {
		params.ToolChoice.OfAuto = openai.String(string(openai.ChatCompletionToolChoiceOptionAutoNone))
	}
	return params
}

func (s *openAIService) chatStream(ctx context.Context, params openai.ChatCompletionNewParams, cb StreamCallbacks) (openAIMessage, string, error) {
	stream := s.client.Chat.Completions.NewStreaming(ctx, params)
	defer stream.Close()

	acc := openai.ChatCompletionAccumulator{}
	for stream.Next() {
		chunk := stream.Current()
		if !acc.AddChunk(chunk) {
			return openAIMessage{}, "", fmt.Errorf("accumulate openai stream chunk")
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" && cb.OnText != nil {
				cb.OnText(choice.Delta.Content)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return openAIMessage{}, "", fmt.Errorf("openai chat stream: %w", err)
	}
	if len(acc.Choices) == 0 {
		return openAIMessage{}, "", fmt.Errorf("openai chat stream: response had no choices")
	}

	choice := acc.Choices[0]
	message := openAIMessageFromSDK(choice.Message)
	if strings.TrimSpace(message.Refusal) != "" {
		return openAIMessage{}, "", fmt.Errorf("openai chat stream: model refused the response")
	}
	if strings.TrimSpace(message.Content) == "" && len(message.ToolCalls) == 0 {
		return openAIMessage{}, "", fmt.Errorf("openai chat stream: response contained no text or tool calls")
	}
	return message, string(choice.FinishReason), nil
}

func (s *openAIService) runOpenAITool(ctx context.Context, toolCall openAIToolCall, chatCtx ChatContext, cb StreamCallbacks, watch *carouselWatch) (openai.ChatCompletionMessageParamUnion, transcriptBlock, error) {
	name := toolCall.Function.Name
	if cb.OnToolStart != nil {
		cb.OnToolStart(name, toolLabel(name))
	}

	input := json.RawMessage(toolCall.Function.Arguments)
	if len(input) == 0 || string(input) == "null" {
		input = json.RawMessage("{}")
	}

	result, err := s.toolServer.ExecuteTool(ctx, name, input, mcp.CallContext{
		UserID:            chatCtx.UserID,
		DeviceID:          chatCtx.DeviceID,
		Role:              chatCtx.Role,
		RequireSharedAI:   chatCtx.RequireSharedAI,
		Reauthorize:       true,
		Origin:            mcp.OriginInteractiveChat,
		TrustedUserText:   chatCtx.TrustedUserText,
		InteractiveTurnID: chatCtx.InteractiveTurnID,
	})
	if err != nil {
		if cb.OnToolEnd != nil {
			cb.OnToolEnd(name, false)
		}
		if errors.Is(err, mcp.ErrToolAuthorization) {
			return openai.ChatCompletionMessageParamUnion{}, transcriptBlock{}, mcp.ErrToolAuthorization
		}
		content := "Error: " + err.Error()
		return openai.ToolMessage(content, toolCall.ID), transcriptBlock{
			Type:      blockTypeToolResult,
			ToolUseID: toolCall.ID,
			Name:      name,
			Content:   content,
			IsError:   true,
		}, nil
	}
	watch.observe(name, result.StructuredData)
	if result.StructuredData != nil && mcp.ToolsWithStructuredResults[name] && cb.OnToolResult != nil {
		cb.OnToolResult(name, result.StructuredData)
	}
	if cb.OnToolEnd != nil {
		cb.OnToolEnd(name, true)
	}
	return openai.ToolMessage(result.Text, toolCall.ID), transcriptBlock{
		Type:      blockTypeToolResult,
		ToolUseID: toolCall.ID,
		Name:      name,
		Content:   result.Text,
	}, nil
}

type openAIMessage struct {
	Role            string
	Content         string
	Refusal         string
	ToolCalls       []openAIToolCall
	ToolCallID      string
	ResponsesOutput json.RawMessage
}

type openAIToolCall struct {
	ID       string
	Type     string
	Function openAIFunctionCall
}

type openAIFunctionCall struct {
	Name      string
	Arguments string
}

func toOpenAIMessages(messages transcript) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case agentRoleAssistant:
			if len(out) == 0 {
				continue
			}
			message := openAIMessage{Role: "assistant"}
			for _, block := range m.Content {
				switch block.Type {
				case blockTypeText:
					message.Content += block.Text
				case blockTypeToolUse:
					message.ToolCalls = append(message.ToolCalls, openAIToolCall{
						ID:   block.ID,
						Type: "function",
						Function: openAIFunctionCall{
							Name:      block.Name,
							Arguments: rawJSONString(block.Input),
						},
					})
				}
			}
			if message.Content != "" || len(message.ToolCalls) > 0 {
				out = append(out, openAIMessageToParam(message))
			}
		default:
			var userText strings.Builder
			for _, block := range m.Content {
				switch block.Type {
				case blockTypeText:
					userText.WriteString(block.Text)
				case blockTypeToolResult:
					out = append(out, openai.ToolMessage(block.Content, block.ToolUseID))
				}
			}
			if userText.Len() > 0 {
				out = append(out, openai.UserMessage(userText.String()))
			}
		}
	}
	return out
}

func openAIMessageToParam(message openAIMessage) openai.ChatCompletionMessageParamUnion {
	assistant := openai.ChatCompletionAssistantMessageParam{}
	if message.Content != "" {
		assistant.Content.OfString = openai.String(message.Content)
	}
	for _, call := range message.ToolCalls {
		if call.Function.Name == "" {
			continue
		}
		assistant.ToolCalls = append(assistant.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
			OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
				ID: call.ID,
				Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
					Name:      call.Function.Name,
					Arguments: call.Function.Arguments,
				},
			},
		})
	}
	return openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant}
}

func openAIMessageFromSDK(message openai.ChatCompletionMessage) openAIMessage {
	out := openAIMessage{
		Role:    string(message.Role),
		Content: message.Content,
		Refusal: message.Refusal,
	}
	if out.Role == "" {
		out.Role = "assistant"
	}
	for _, call := range message.ToolCalls {
		if call.Function.Name == "" {
			continue
		}
		callType := string(call.Type)
		if callType == "" {
			callType = "function"
		}
		out.ToolCalls = append(out.ToolCalls, openAIToolCall{
			ID:   call.ID,
			Type: callType,
			Function: openAIFunctionCall{
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			},
		})
	}
	return out
}

func openAIMessageToTranscript(message openAIMessage) transcriptMessage {
	out := transcriptMessage{Role: agentRoleAssistant}
	if len(message.ResponsesOutput) > 0 {
		out.Content = append(out.Content, transcriptBlock{Type: blockTypeOpenAIResponsesOutput, Data: string(message.ResponsesOutput)})
	}
	if message.Content != "" {
		out.Content = append(out.Content, transcriptBlock{Type: blockTypeText, Text: message.Content})
	}
	for _, call := range message.ToolCalls {
		input := json.RawMessage(call.Function.Arguments)
		if len(input) == 0 || string(input) == "null" {
			input = json.RawMessage("{}")
		}
		out.Content = append(out.Content, transcriptBlock{
			Type:  blockTypeToolUse,
			ID:    call.ID,
			Name:  call.Function.Name,
			Input: input,
		})
	}
	return out
}

func toOpenAITools(tools []mcp.Tool) []openai.ChatCompletionToolUnionParam {
	out := make([]openai.ChatCompletionToolUnionParam, 0, len(tools))
	for _, t := range tools {
		parameters := make(openai.FunctionParameters, len(t.InputSchema))
		for key, value := range t.InputSchema {
			parameters[key] = value
		}
		for _, key := range unsupportedToolRootKeywords {
			delete(parameters, key)
		}
		fn := openai.FunctionDefinitionParam{
			Name:       t.Name,
			Parameters: parameters,
		}
		if t.Description != "" {
			fn.Description = openai.String(t.Description)
		}
		out = append(out, openai.ChatCompletionFunctionTool(fn))
	}
	return out
}

type geminiService struct {
	client     *genai.Client
	clientErr  error
	model      string
	toolServer *mcp.ToolServer
}

func NewGeminiService(apiKey, model string, toolServer *mcp.ToolServer) *geminiService {
	if model == "" {
		model = "gemini-3.8-flash"
	}
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:     apiKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: newHostedProviderHTTPClient(httpProviderStreamTimeout),
		HTTPOptions: genai.HTTPOptions{
			Timeout: genai.Ptr(httpProviderStreamTimeout),
		},
	})
	return &geminiService{
		client:     client,
		clientErr:  err,
		model:      strings.TrimPrefix(model, "models/"),
		toolServer: toolServer,
	}
}

func (s *geminiService) SendMessage(ctx context.Context, history transcript, chatCtx ChatContext, cb StreamCallbacks) (transcript, error) {
	finalHistory := cloneTranscript(history)
	if s.clientErr != nil {
		return finalHistory, fmt.Errorf("gemini client: %w", s.clientErr)
	}

	canReport := s.toolServer.CanReportProblems(chatCtx.Role)
	contents := toGeminiContents(history)
	tools := toGeminiTools(s.toolServer.GetToolsForRole(chatCtx.Role))
	system := &genai.Content{Parts: []*genai.Part{genai.NewPartFromText(systemPrompt(chatCtx.Role, canReport) + "\n\n" + dynamicContext(chatCtx))}}
	watch := newCarouselWatch(chatCtx.Role, canReport)

	for iteration := 0; iteration < maxToolIterations; iteration++ {
		useTools := iteration != maxToolIterations-1
		resp, err := s.streamGenerate(ctx, contents, &genai.GenerateContentConfig{
			SystemInstruction: system,
			Tools:             enabledGeminiTools(tools, useTools),
			MaxOutputTokens:   int32(httpProviderMaxOutputTokens),
		}, cb)
		if err != nil {
			return finalHistory, err
		}
		if len(resp.Candidates) == 0 || resp.Candidates[0] == nil {
			return finalHistory, fmt.Errorf("gemini: response had no candidates")
		}

		content := resp.Candidates[0].Content
		if content == nil {
			content = genai.NewContentFromParts(nil, genai.RoleModel)
		}
		if content.Role == "" {
			content.Role = string(genai.RoleModel)
		}
		functionCalls := geminiFunctionCalls(content)
		if len(functionCalls) == 0 {
			if resp.Candidates[0].FinishReason == genai.FinishReasonMaxTokens && cb.OnText != nil {
				cb.OnText("\n\n_(Reply truncated at the length limit - ask me to continue.)_")
			}
			if len(content.Parts) > 0 {
				finalHistory = append(finalHistory, geminiContentToTranscript(content))
			}
			// Owed carousel: remind once, silently (see the openAI loop).
			if iteration < maxToolIterations-2 && watch.shouldNudge(geminiContentText(content)) {
				contents = append(contents, content)
				nudge := watch.markNudged(geminiContentText(content), &cb)
				contents = append(contents, genai.NewContentFromParts([]*genai.Part{genai.NewPartFromText(nudge)}, genai.RoleUser))
				finalHistory = append(finalHistory, textTranscriptMessage(agentRoleUser, nudge))
				continue
			}
			return finalHistory, nil
		}

		contents = append(contents, content)
		finalHistory = append(finalHistory, geminiContentToTranscript(content))
		resultParts := make([]*genai.Part, 0, len(functionCalls))
		toolResultBlocks := make([]transcriptBlock, 0, len(functionCalls))
		for _, call := range functionCalls {
			result, transcriptBlock, toolErr := s.runGeminiTool(ctx, call, chatCtx, cb, watch)
			if toolErr != nil {
				return finalHistory, toolErr
			}
			resultParts = append(resultParts, result)
			toolResultBlocks = append(toolResultBlocks, transcriptBlock)
		}
		contents = append(contents, genai.NewContentFromParts(resultParts, genai.RoleUser))
		finalHistory = append(finalHistory, transcriptMessage{Role: agentRoleUser, Content: toolResultBlocks})
	}

	return finalHistory, fmt.Errorf("agent loop exceeded %d iterations", maxToolIterations)
}

func (s *geminiService) streamGenerate(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig, cb StreamCallbacks) (*genai.GenerateContentResponse, error) {
	for attempt := 0; attempt < geminiSemanticMaxAttempts; attempt++ {
		response, emittedText, err := s.streamGenerateOnce(ctx, contents, config, cb)
		if err == nil {
			return response, nil
		}
		if errors.Is(err, errGeminiIncompleteStream) && (emittedText || attempt == geminiSemanticMaxAttempts-1) {
			// Text already delivered cannot be replayed, and a second clean EOF is
			// enough evidence to accept the fully parsed response as an implicit stop.
			return response, nil
		}
		retryable := errors.Is(err, errGeminiIncompleteStream) || isRetryableGeminiError(err)
		if emittedText || !retryable || attempt == geminiSemanticMaxAttempts-1 {
			return nil, err
		}
		if waitErr := waitForGeminiSemanticRetry(ctx, attempt); waitErr != nil {
			return nil, fmt.Errorf("gemini semantic retry: %w", waitErr)
		}
	}
	return nil, errGeminiIncompleteStream
}

// streamGenerateOnce owns fresh aggregation state. An incomplete stream may be
// replayed only before text has reached a callback; function calls remain local
// until this method returns, so retrying them cannot duplicate tool effects.
func (s *geminiService) streamGenerateOnce(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig, cb StreamCallbacks) (*genai.GenerateContentResponse, bool, error) {
	aggregated := &genai.GenerateContentResponse{}
	content := genai.NewContentFromParts(nil, genai.RoleModel)
	var finishReason genai.FinishReason
	var finishMessage string
	sawCandidate := false
	emittedText := false

	err := s.forEachGeminiStream(ctx, contents, config, func(chunk *genai.GenerateContentResponse) {
		if chunk == nil {
			return
		}
		if chunk.PromptFeedback != nil {
			aggregated.PromptFeedback = chunk.PromptFeedback
		}
		if chunk.UsageMetadata != nil {
			aggregated.UsageMetadata = chunk.UsageMetadata
		}
		if len(chunk.Candidates) == 0 || chunk.Candidates[0] == nil {
			return
		}

		sawCandidate = true
		candidate := chunk.Candidates[0]
		if candidate.FinishReason != "" {
			finishReason = candidate.FinishReason
		}
		if candidate.FinishMessage != "" {
			finishMessage = candidate.FinishMessage
		}
		if candidate.Content == nil {
			return
		}
		if candidate.Content.Role != "" {
			content.Role = candidate.Content.Role
		}
		for _, part := range candidate.Content.Parts {
			if part == nil {
				continue
			}
			content.Parts = append(content.Parts, part)
			if part.Text != "" && !part.Thought && cb.OnText != nil {
				emittedText = true
				cb.OnText(part.Text)
			}
		}
	})
	if err != nil {
		return nil, emittedText, fmt.Errorf("gemini stream generate: %w", err)
	}
	if reason := geminiPromptBlockReason(aggregated.PromptFeedback); reason != "" {
		return nil, emittedText, fmt.Errorf("gemini: prompt blocked (%s)", reason)
	}
	if !sawCandidate {
		return nil, emittedText, fmt.Errorf("gemini: response had no candidates")
	}
	if (finishReason == "" || finishReason == genai.FinishReasonUnspecified) && geminiContentHasUsableOutput(content) {
		aggregated.Candidates = []*genai.Candidate{{
			Content: content,
		}}
		return aggregated, emittedText, errGeminiIncompleteStream
	}
	if err := validateGeminiFinishReason(finishReason); err != nil {
		return nil, emittedText, err
	}
	if !geminiContentHasUsableOutput(content) {
		return nil, emittedText, fmt.Errorf("gemini: response contained no text or tool calls")
	}

	aggregated.Candidates = []*genai.Candidate{{
		Content:       content,
		FinishReason:  finishReason,
		FinishMessage: finishMessage,
	}}
	return aggregated, emittedText, nil
}

func (s *geminiService) forEachGeminiStream(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig, consume func(*genai.GenerateContentResponse)) error {
	for attempt := 0; attempt < geminiStreamMaxAttempts; attempt++ {
		sawOutput := false
		pendingMetadata := make([]*genai.GenerateContentResponse, 0, 4)
		var streamErr error
		for chunk, err := range s.client.Models.GenerateContentStream(ctx, s.model, contents, config) {
			if err != nil {
				streamErr = err
				break
			}
			if !sawOutput && !geminiChunkHasOutput(chunk) && len(pendingMetadata) < geminiMetadataBufferLimit {
				pendingMetadata = append(pendingMetadata, chunk)
				continue
			}
			if !sawOutput {
				sawOutput = true
				for _, pending := range pendingMetadata {
					consume(pending)
				}
				pendingMetadata = nil
			}
			consume(chunk)
		}
		if streamErr == nil {
			for _, pending := range pendingMetadata {
				consume(pending)
			}
			return nil
		}
		if sawOutput || attempt == geminiStreamMaxAttempts-1 || !isRetryableGeminiError(streamErr) {
			return streamErr
		}
		timer := time.NewTimer(geminiRetryBaseDelay << attempt)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func geminiChunkHasOutput(chunk *genai.GenerateContentResponse) bool {
	if chunk == nil {
		return false
	}
	for _, candidate := range chunk.Candidates {
		if candidate == nil {
			continue
		}
		if candidate.Content == nil {
			continue
		}
		for _, part := range candidate.Content.Parts {
			if part != nil && (part.Text != "" || len(part.ThoughtSignature) > 0 || part.FunctionCall != nil) {
				return true
			}
		}
	}
	return false
}

func isRetryableGeminiError(err error) bool {
	var apiErr genai.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == http.StatusRequestTimeout ||
		apiErr.Code == http.StatusConflict ||
		apiErr.Code == http.StatusTooManyRequests ||
		apiErr.Code >= http.StatusInternalServerError
}

func geminiPromptBlockReason(feedback *genai.GenerateContentResponsePromptFeedback) string {
	if feedback == nil || feedback.BlockReason == "" || feedback.BlockReason == genai.BlockedReasonUnspecified {
		return ""
	}
	return string(feedback.BlockReason)
}

func validateGeminiFinishReason(reason genai.FinishReason) error {
	switch reason {
	case genai.FinishReasonStop, genai.FinishReasonMaxTokens:
		return nil
	case "", genai.FinishReasonUnspecified:
		return fmt.Errorf("gemini: stream ended without a terminal finish reason")
	default:
		return fmt.Errorf("gemini: generation stopped (%s)", reason)
	}
}

func geminiContentHasUsableOutput(content *genai.Content) bool {
	if content == nil {
		return false
	}
	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		if (!part.Thought && strings.TrimSpace(part.Text) != "") || part.FunctionCall != nil {
			return true
		}
	}
	return false
}

func (s *geminiService) runGeminiTool(ctx context.Context, call *genai.FunctionCall, chatCtx ChatContext, cb StreamCallbacks, watch *carouselWatch) (*genai.Part, transcriptBlock, error) {
	if cb.OnToolStart != nil {
		cb.OnToolStart(call.Name, toolLabel(call.Name))
	}

	input, err := json.Marshal(call.Args)
	if err != nil || len(input) == 0 || string(input) == "null" {
		input = []byte("{}")
	}

	result, err := s.toolServer.ExecuteTool(ctx, call.Name, json.RawMessage(input), mcp.CallContext{
		UserID:            chatCtx.UserID,
		DeviceID:          chatCtx.DeviceID,
		Role:              chatCtx.Role,
		RequireSharedAI:   chatCtx.RequireSharedAI,
		Reauthorize:       true,
		Origin:            mcp.OriginInteractiveChat,
		TrustedUserText:   chatCtx.TrustedUserText,
		InteractiveTurnID: chatCtx.InteractiveTurnID,
	})
	if err != nil {
		if cb.OnToolEnd != nil {
			cb.OnToolEnd(call.Name, false)
		}
		if errors.Is(err, mcp.ErrToolAuthorization) {
			return nil, transcriptBlock{}, mcp.ErrToolAuthorization
		}
		content := "Error: " + err.Error()
		return &genai.Part{FunctionResponse: &genai.FunctionResponse{
				Name:     call.Name,
				ID:       call.ID,
				Response: map[string]any{"error": err.Error()},
			}}, transcriptBlock{
				Type:      blockTypeToolResult,
				ToolUseID: call.ID,
				Name:      call.Name,
				Content:   content,
				IsError:   true,
			}, nil
	}
	watch.observe(call.Name, result.StructuredData)
	if result.StructuredData != nil && mcp.ToolsWithStructuredResults[call.Name] && cb.OnToolResult != nil {
		cb.OnToolResult(call.Name, result.StructuredData)
	}
	if cb.OnToolEnd != nil {
		cb.OnToolEnd(call.Name, true)
	}
	return &genai.Part{FunctionResponse: &genai.FunctionResponse{
			Name:     call.Name,
			ID:       call.ID,
			Response: map[string]any{"response": result.Text},
		}}, transcriptBlock{
			Type:      blockTypeToolResult,
			ToolUseID: call.ID,
			Name:      call.Name,
			Content:   result.Text,
		}, nil
}

func toGeminiContents(messages transcript) []*genai.Content {
	out := make([]*genai.Content, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case agentRoleAssistant:
			if len(out) == 0 {
				continue
			}
			content := genai.NewContentFromParts(nil, genai.RoleModel)
			for _, block := range m.Content {
				switch block.Type {
				case blockTypeText:
					if block.Text != "" {
						content.Parts = append(content.Parts, &genai.Part{
							Text: block.Text, ThoughtSignature: append([]byte(nil), block.ThoughtSignature...),
						})
					}
				case blockTypeGeminiThought:
					content.Parts = append(content.Parts, &genai.Part{
						Text: block.Text, Thought: true, ThoughtSignature: append([]byte(nil), block.ThoughtSignature...),
					})
				case blockTypeToolUse:
					content.Parts = append(content.Parts, &genai.Part{
						FunctionCall: &genai.FunctionCall{
							Name: block.Name,
							Args: rawJSONMap(block.Input),
							ID:   block.ID,
						},
						ThoughtSignature: append([]byte(nil), block.ThoughtSignature...),
					})
				}
			}
			if len(content.Parts) > 0 {
				out = append(out, content)
			}
		default:
			content := genai.NewContentFromParts(nil, genai.RoleUser)
			for _, block := range m.Content {
				switch block.Type {
				case blockTypeText:
					if block.Text != "" {
						content.Parts = append(content.Parts, genai.NewPartFromText(block.Text))
					}
				case blockTypeToolResult:
					name := block.Name
					if name == "" {
						name = toolNameForResult(messages, block.ToolUseID)
					}
					content.Parts = append(content.Parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
						Name:     name,
						ID:       block.ToolUseID,
						Response: geminiToolResponse(block),
					}})
				}
			}
			if len(content.Parts) > 0 {
				out = append(out, content)
			}
		}
	}
	return out
}

// geminiContentText concatenates the plain text parts of one model content,
// for the carousel-nudge gate.
func geminiContentText(content *genai.Content) string {
	if content == nil {
		return ""
	}
	var sb strings.Builder
	for _, part := range content.Parts {
		if part != nil && !part.Thought {
			sb.WriteString(part.Text)
		}
	}
	return sb.String()
}

func geminiContentToTranscript(content *genai.Content) transcriptMessage {
	out := transcriptMessage{Role: agentRoleAssistant}
	if content == nil {
		return out
	}
	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		signature := append([]byte(nil), part.ThoughtSignature...)
		switch {
		case part.FunctionCall != nil:
			input, err := json.Marshal(part.FunctionCall.Args)
			if err != nil || len(input) == 0 || string(input) == "null" {
				input = []byte("{}")
			}
			out.Content = append(out.Content, transcriptBlock{
				Type:             blockTypeToolUse,
				ID:               part.FunctionCall.ID,
				Name:             part.FunctionCall.Name,
				Input:            json.RawMessage(input),
				ThoughtSignature: signature,
			})
		case part.Thought:
			out.Content = append(out.Content, transcriptBlock{
				Type: blockTypeGeminiThought, Text: part.Text, ThoughtSignature: signature,
			})
		case part.Text != "" || len(signature) > 0:
			out.Content = append(out.Content, transcriptBlock{
				Type: blockTypeText, Text: part.Text, ThoughtSignature: signature,
			})
		}
	}
	return out
}

func geminiToolResponse(block transcriptBlock) map[string]any {
	if block.IsError {
		return map[string]any{"error": strings.TrimPrefix(block.Content, "Error: ")}
	}
	return map[string]any{"response": block.Content}
}

func toolNameForResult(messages transcript, toolUseID string) string {
	for i := len(messages) - 1; i >= 0; i-- {
		for _, block := range messages[i].Content {
			if block.Type == blockTypeToolUse && block.ID == toolUseID {
				return block.Name
			}
		}
	}
	return ""
}

func toGeminiTools(tools []mcp.Tool) []*genai.Tool {
	declarations := make([]*genai.FunctionDeclaration, 0, len(tools))
	for _, t := range tools {
		declarations = append(declarations, &genai.FunctionDeclaration{
			Name:                 t.Name,
			Description:          t.Description,
			ParametersJsonSchema: t.InputSchema,
		})
	}
	if len(declarations) == 0 {
		return nil
	}
	return []*genai.Tool{{FunctionDeclarations: declarations}}
}

func enabledGeminiTools(tools []*genai.Tool, enabled bool) []*genai.Tool {
	if !enabled {
		return nil
	}
	return tools
}

func geminiFunctionCalls(content *genai.Content) []*genai.FunctionCall {
	var calls []*genai.FunctionCall
	if content == nil {
		return calls
	}
	for _, part := range content.Parts {
		if part != nil && part.FunctionCall != nil {
			calls = append(calls, part.FunctionCall)
		}
	}
	return calls
}

func rawJSONString(raw json.RawMessage) string {
	raw = normalizedRawJSON(raw)
	return string(raw)
}

func rawJSONMap(raw json.RawMessage) map[string]any {
	value := rawJSONValue(raw)
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func normalizedRawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" || !json.Valid(raw) {
		return json.RawMessage("{}")
	}
	return raw
}
