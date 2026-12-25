package openaicompat

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCustomToolMixedHistoryRoundTrip(t *testing.T) {
	var initial dto.OpenAIResponsesRequest
	require.NoError(t, common.UnmarshalJsonStr(`{
		"model":"test",
		"tools":[{"type":"custom","name":"patch","format":{"type":"grammar","syntax":"lark","definition":"start: WORD"}},{"type":"function","name":"lookup","parameters":{"type":"object"}}],
		"tool_choice":{"type":"custom","name":"patch"},
		"input":[{"role":"assistant","content":"using tools"},
			{"type":"custom_tool_call","call_id":"abc","name":"patch","input":"  x\ny  "},
			{"type":"function_call","call_id":"def","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"def","output":"found"},
			{"type":"custom_tool_call_output","call_id":"abc","output":"done"}]
	}`, &initial))
	chat, err := ResponsesRequestToChatCompletionsRequest(&initial)
	require.NoError(t, err)
	raw, err := common.Marshal(chat)
	require.NoError(t, err)
	require.Equal(t, "lark", gjson.GetBytes(raw, "tools.0.custom.format.grammar.syntax").String())
	require.Equal(t, "patch", gjson.GetBytes(raw, "tool_choice.custom.name").String())
	require.False(t, gjson.GetBytes(raw, "tools.0.function").Exists())
	require.False(t, gjson.GetBytes(raw, "messages.0.tool_calls.0.function").Exists())
	converted, err := ChatCompletionsRequestToResponsesRequest(chat)
	require.NoError(t, err)
	require.JSONEq(t, string(initial.Input), string(converted.Input))
	require.JSONEq(t, string(initial.ToolChoice), string(converted.ToolChoice))
	require.Equal(t, "start: WORD", gjson.GetBytes(converted.Tools, "0.format.definition").String())
	require.Equal(t, "lookup", gjson.GetBytes(converted.Tools, "1.name").String())
}

func TestCustomToolFlatAndNativePassthrough(t *testing.T) {
	var req dto.GeneralOpenAIRequest
	require.NoError(t, common.UnmarshalJsonStr(`{"model":"test","tools":[{"type":"custom","name":"patch","format":{"type":"text"}},{"type":"vendor","opaque":false}],"tool_choice":{"type":"custom","name":"patch"}}`, &req))
	raw, err := common.Marshal(req.Tools)
	require.NoError(t, err)
	require.JSONEq(t, `[{"type":"custom","name":"patch","format":{"type":"text"}},{"type":"vendor","opaque":false}]`, string(raw))
	out, err := ChatCompletionsRequestToResponsesRequest(&req)
	require.NoError(t, err)
	require.JSONEq(t, string(raw), string(out.Tools))
	require.JSONEq(t, `{"type":"custom","name":"patch"}`, string(out.ToolChoice))
}

func TestCustomToolMixedStreamRoundTrip(t *testing.T) {
	chat := NewChatToResponsesStreamState("resp", "gpt-test")
	responses := NewResponsesToChatStreamState("gpt-test", false)
	var calls []dto.ToolCallResponse
	for _, raw := range []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"custom","custom":{"name":"patch","input":"  raw"}},{"index":1,"id":"b","type":"function","function":{"name":"lookup","arguments":"{"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"}"}},{"index":0,"custom":{"input":"\n "}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
	} {
		var chunk dto.ChatCompletionsStreamResponse
		require.NoError(t, common.UnmarshalJsonStr(raw, &chunk))
		for _, event := range mustChatToResponsesEvents(t, chat, &chunk) {
			converted, err := ResponsesStreamEventToChatChunks(&event.Payload, responses)
			require.NoError(t, err)
			for _, part := range converted {
				calls = append(calls, part.Choices[0].Delta.ToolCalls...)
			}
		}
	}
	var input, args string
	for _, call := range calls {
		if call.Custom != nil {
			require.Equal(t, "a", call.ID)
			require.Equal(t, 0, *call.Index)
			input += call.Custom.Input
		} else {
			require.Equal(t, "b", call.ID)
			require.Equal(t, 1, *call.Index)
			args += call.Function.Arguments
		}
	}
	require.Equal(t, "  raw\n ", input)
	require.Equal(t, "{}", args)
}
