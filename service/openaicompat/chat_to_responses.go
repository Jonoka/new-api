package openaicompat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/reasoning"
	"github.com/samber/lo"
)

func normalizeChatImageURLToString(v any) any {
	switch vv := v.(type) {
	case string:
		return vv
	case map[string]any:
		if url := common.Interface2String(vv["url"]); url != "" {
			return url
		}
		return v
	case dto.MessageImageUrl:
		if vv.Url != "" {
			return vv.Url
		}
		return v
	case *dto.MessageImageUrl:
		if vv != nil && vv.Url != "" {
			return vv.Url
		}
		return v
	default:
		return v
	}
}

func convertChatResponseFormatToResponsesText(reqFormat *dto.ResponseFormat) json.RawMessage {
	if reqFormat == nil || strings.TrimSpace(reqFormat.Type) == "" {
		return nil
	}

	format := map[string]any{
		"type": reqFormat.Type,
	}

	if reqFormat.Type == "json_schema" && len(reqFormat.JsonSchema) > 0 {
		var chatSchema map[string]any
		if err := common.Unmarshal(reqFormat.JsonSchema, &chatSchema); err == nil {
			for key, value := range chatSchema {
				if key == "type" {
					continue
				}
				format[key] = value
			}

			if nested, ok := format["json_schema"].(map[string]any); ok {
				for key, value := range nested {
					if _, exists := format[key]; !exists {
						format[key] = value
					}
				}
				delete(format, "json_schema")
			}
		} else {
			format["json_schema"] = reqFormat.JsonSchema
		}
	}

	textRaw, _ := common.Marshal(map[string]any{
		"format": format,
	})
	return textRaw
}

func hasCacheControlContentPart(msg dto.Message) bool {
	if msg.Content == nil || msg.IsStringContent() {
		return false
	}
	for _, part := range msg.ParseContent() {
		if len(part.CacheControl) > 0 {
			return true
		}
	}
	return false
}

func ChatCompletionsRequestToResponsesRequest(req *dto.GeneralOpenAIRequest) (*dto.OpenAIResponsesRequest, error) {
	if req == nil {
		return nil, errors.New("request is nil")
	}
	if req.Model == "" {
		return nil, errors.New("model is required")
	}
	if lo.FromPtrOr(req.N, 1) > 1 {
		return nil, fmt.Errorf("n>1 is not supported in responses compatibility mode")
	}

	customCallIDs := make(map[string]bool)
	var instructionsParts []string
	inputItems := make([]map[string]any, 0, len(req.Messages))

	for _, msg := range req.Messages {
		role := strings.TrimSpace(msg.Role)
		if role == "" {
			continue
		}

		if role == "tool" || role == "function" {
			callID := strings.TrimSpace(msg.ToolCallId)

			var output any
			if msg.Content == nil {
				output = ""
			} else if msg.IsStringContent() {
				output = msg.StringContent()
			} else {
				if b, err := common.Marshal(msg.Content); err == nil {
					output = string(b)
				} else {
					output = fmt.Sprintf("%v", msg.Content)
				}
			}

			if callID == "" {
				inputItems = append(inputItems, map[string]any{
					"role":    "user",
					"content": fmt.Sprintf("[tool_output_missing_call_id] %v", output),
				})
				continue
			}

			outputType := responsesInputTypeFunctionCallOutput
			if customCallIDs[callID] {
				outputType = responsesInputTypeCustomToolOutput
			}
			inputItems = append(inputItems, map[string]any{
				"type":    outputType,
				"call_id": callID,
				"output":  output,
			})
			continue
		}

		// Prefer mapping system/developer messages into `instructions`.
		if (role == "system" || role == "developer") && !hasCacheControlContentPart(msg) {
			if msg.Content == nil {
				continue
			}
			if msg.IsStringContent() {
				if s := strings.TrimSpace(msg.StringContent()); s != "" {
					instructionsParts = append(instructionsParts, s)
				}
				continue
			}
			parts := msg.ParseContent()
			var sb strings.Builder
			for _, part := range parts {
				if part.Type == dto.ContentTypeText && strings.TrimSpace(part.Text) != "" {
					if sb.Len() > 0 {
						sb.WriteString("\n")
					}
					sb.WriteString(part.Text)
				}
			}
			if s := strings.TrimSpace(sb.String()); s != "" {
				instructionsParts = append(instructionsParts, s)
			}
			continue
		}

		item := map[string]any{
			"role": role,
		}

		switch {
		case msg.Content == nil:
			item["content"] = ""
		case msg.IsStringContent():
			item["content"] = msg.StringContent()
		default:
			parts := msg.ParseContent()
			contentParts := make([]map[string]any, 0, len(parts))
			for _, part := range parts {
				switch part.Type {
				case dto.ContentTypeText:
					textType := "input_text"
					if role == "assistant" {
						textType = "output_text"
					}
					contentPart := map[string]any{
						"type": textType,
						"text": part.Text,
					}
					contentParts = append(contentParts, contentPart)
				case dto.ContentTypeImageURL:
					contentParts = append(contentParts, map[string]any{
						"type":      "input_image",
						"image_url": normalizeChatImageURLToString(part.ImageUrl),
					})
				case dto.ContentTypeInputAudio:
					contentParts = append(contentParts, map[string]any{
						"type":        "input_audio",
						"input_audio": part.InputAudio,
					})
				case dto.ContentTypeFile:
					contentParts = append(contentParts, map[string]any{
						"type": "input_file",
						"file": part.File,
					})
				case dto.ContentTypeVideoUrl:
					contentParts = append(contentParts, map[string]any{
						"type":      "input_video",
						"video_url": part.VideoUrl,
					})
				default:
					contentParts = append(contentParts, map[string]any{
						"type": part.Type,
					})
				}
			}
			item["content"] = contentParts
		}
		inputItems = append(inputItems, item)

		if role == "assistant" {
			for _, tc := range msg.ParseToolCalls() {
				callID := strings.TrimSpace(tc.ID)
				if callID == "" {
					continue
				}
				if tc.Type == dto.CustomType {
					call, err := chatToolCallToResponsesOutput(tc, "", 0, "")
					if err != nil {
						return nil, err
					}
					if call.Name == "" {
						return nil, errors.New("custom call requires name")
					}
					customCallIDs[callID] = true
					inputItems = append(inputItems, map[string]any{
						"type": responsesInputTypeCustomToolCall, "call_id": callID,
						"name": call.Name, "input": call.Input,
					})
					continue
				}
				if tc.Type != "" && tc.Type != "function" {
					continue
				}
				name := strings.TrimSpace(tc.Function.Name)
				if name == "" {
					continue
				}
				inputItems = append(inputItems, map[string]any{
					"type":      "function_call",
					"call_id":   callID,
					"name":      name,
					"arguments": tc.Function.Arguments,
				})
			}
		}
	}

	inputRaw, err := common.Marshal(inputItems)
	if err != nil {
		return nil, err
	}

	var instructionsRaw json.RawMessage
	if len(instructionsParts) > 0 {
		instructions := strings.Join(instructionsParts, "\n\n")
		instructionsRaw, _ = common.Marshal(instructions)
	}

	var toolsRaw json.RawMessage
	if req.Tools != nil {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			switch tool.Type {
			case "function":
				tools = append(tools, map[string]any{
					"type":        "function",
					"name":        tool.Function.Name,
					"description": tool.Function.Description,
					"parameters":  tool.Function.Parameters,
				})
			case dto.CustomType:
				var custom map[string]any
				if len(tool.Custom) == 0 {
					raw, err := common.Marshal(tool)
					if err != nil {
						return nil, err
					}
					tool.Custom = raw
				}
				if err := common.Unmarshal(tool.Custom, &custom); err != nil {
					return nil, err
				}
				if strings.TrimSpace(common.Interface2String(custom["name"])) == "" {
					return nil, errors.New("custom tool requires name")
				}
				if format, ok := custom["format"].(map[string]any); ok && format["type"] == "grammar" {
					if grammar, ok := format["grammar"].(map[string]any); ok {
						grammar["type"] = "grammar"
						custom["format"] = grammar
					}
				}
				custom["type"] = dto.CustomType
				tools = append(tools, custom)
			default:
				// Best-effort: keep original tool shape for unknown types.
				var m map[string]any
				if b, err := common.Marshal(tool); err == nil {
					_ = common.Unmarshal(b, &m)
				}
				if len(m) == 0 {
					m = map[string]any{"type": tool.Type}
				}
				tools = append(tools, m)
			}
		}
		toolsRaw, _ = common.Marshal(tools)
	}

	var toolChoiceRaw json.RawMessage
	if req.ToolChoice != nil {
		switch v := req.ToolChoice.(type) {
		case string:
			toolChoiceRaw, _ = common.Marshal(v)
		default:
			var m map[string]any
			if b, err := common.Marshal(v); err == nil {
				_ = common.Unmarshal(b, &m)
			}
			if m == nil {
				toolChoiceRaw, _ = common.Marshal(v)
			} else if t, _ := m["type"].(string); t == "function" || t == dto.CustomType {
				name, _ := m["name"].(string)
				if inner, ok := m[t].(map[string]any); ok && name == "" {
					name, _ = inner["name"].(string)
				}
				if name == "" {
					toolChoiceRaw, _ = common.Marshal(v)
				} else {
					toolChoiceRaw, _ = common.Marshal(map[string]any{"type": t, "name": name})
				}
			} else {
				toolChoiceRaw, _ = common.Marshal(v)
			}
		}
	}

	var parallelToolCallsRaw json.RawMessage
	if req.ParallelTooCalls != nil {
		parallelToolCallsRaw, _ = common.Marshal(*req.ParallelTooCalls)
	}

	textRaw := convertChatResponseFormatToResponsesText(req.ResponseFormat)

	maxOutputTokens := lo.FromPtrOr(req.MaxTokens, uint(0))
	maxCompletionTokens := lo.FromPtrOr(req.MaxCompletionTokens, uint(0))
	if maxCompletionTokens > maxOutputTokens {
		maxOutputTokens = maxCompletionTokens
	}
	// OpenAI Responses API rejects max_output_tokens < 16 when explicitly provided.
	//if maxOutputTokens > 0 && maxOutputTokens < 16 {
	//	maxOutputTokens = 16
	//}

	var topP *float64
	if req.TopP != nil {
		topP = common.GetPointer(lo.FromPtr(req.TopP))
	}
	var promptCacheKey json.RawMessage
	if strings.TrimSpace(req.PromptCacheKey) != "" {
		promptCacheKey, _ = common.Marshal(req.PromptCacheKey)
	}

	out := &dto.OpenAIResponsesRequest{
		Model:                req.Model,
		Input:                inputRaw,
		Instructions:         instructionsRaw,
		Stream:               req.Stream,
		Temperature:          req.Temperature,
		Text:                 textRaw,
		ToolChoice:           toolChoiceRaw,
		Tools:                toolsRaw,
		TopP:                 topP,
		User:                 req.User,
		ParallelToolCalls:    parallelToolCallsRaw,
		Store:                req.Store,
		Metadata:             req.Metadata,
		PromptCacheKey:       promptCacheKey,
		PromptCacheRetention: req.PromptCacheRetention,
	}
	if req.MaxTokens != nil || req.MaxCompletionTokens != nil {
		out.MaxOutputTokens = lo.ToPtr(maxOutputTokens)
	}

	if req.ReasoningEffort != "" {
		out.Reasoning = &dto.Reasoning{
			Effort:  reasoning.NormalizeOpenAIReasoningEffort(req.ReasoningEffort),
			Summary: "detailed",
		}
	}

	return out, nil
}
