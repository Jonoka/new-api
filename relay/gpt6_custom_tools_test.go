package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPT6MappedChat(t *testing.T) {
	for _, tc := range []struct {
		model, effort, resolved string
		sampling                bool
	}{
		{"gpt-6-astra", "none", "none", false},
		{"gpt-6-luna", "", "", true},
		{"gpt-6-sol", "none", "none", true},
		{"gpt-6-sol-high", "none", "high", false},
		{"gpt-6.1-sol", "", "", false},
		{"gpt-6.1-terra", "", "", false},
		{"gpt-6.1-terra-none", "high", "none", true},
		{"gpt-6.2-astra", "none", "none", false},
		{"gpt-6.2-sol", "high", "high", false},
		{"gpt-6.3-astra-2026-12-12", "none", "none", false},
		{"gpt-5.4", "none", "none", true},
		{"gpt-5.4-pro", "", "", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Set("model_mapping", `{"public":"intermediate","intermediate":"`+tc.model+`"}`)
			info := &relaycommon.RelayInfo{OriginModelName: "public", ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI}}
			req := &dto.GeneralOpenAIRequest{Model: "public", ReasoningEffort: tc.effort,
				MaxTokens: common.GetPointer(uint(23)), Temperature: common.GetPointer(0.0), TopP: common.GetPointer(0.0),
				LogProbs: common.GetPointer(false), TopLogProbs: common.GetPointer(0),
				Messages: []dto.Message{{Role: "system", Content: "context"}}}
			require.NoError(t, helper.ModelMappedHelper(c, info, req))
			_, err := (&openai.Adaptor{}).ConvertOpenAIRequest(c, info, req)
			require.NoError(t, err)
			require.Equal(t, "public", info.OriginModelName)
			require.Equal(t, strings.TrimSuffix(strings.TrimSuffix(tc.model, "-high"), "-none"), info.UpstreamModelName)
			require.Equal(t, info.UpstreamModelName, req.Model)
			require.Equal(t, tc.resolved, req.ReasoningEffort)
			require.Equal(t, "developer", req.Messages[0].Role)
			require.Equal(t, "developer", req.GetSystemRoleName())
			raw, err := common.Marshal(req)
			require.NoError(t, err)
			require.False(t, gjson.GetBytes(raw, "max_tokens").Exists())
			require.Equal(t, int64(23), gjson.GetBytes(raw, "max_completion_tokens").Int())
			for _, key := range []string{"temperature", "top_p", "logprobs", "top_logprobs"} {
				require.Equal(t, tc.sampling, gjson.GetBytes(raw, key).Exists(), key)
			}
		})
	}
	for _, name := range []string{"other", "openai/gpt-6-astra", "gpt-6.3-astra-preview", "gpt-6.2-sol-2026-02-31", "gpt-60", "gpt-4o"} {
		req := &dto.GeneralOpenAIRequest{Model: name, MaxTokens: common.GetPointer(uint(32)), Temperature: common.GetPointer(0.0)}
		info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: name, ChannelType: constant.ChannelTypeOpenAI}}
		_, err := (&openai.Adaptor{}).ConvertOpenAIRequest(nil, info, req)
		require.NoError(t, err)
		require.NotNil(t, req.MaxTokens)
		require.NotNil(t, req.Temperature)
		require.Equal(t, "system", req.GetSystemRoleName())
	}
}

func TestCodexCustomToolGateway(t *testing.T) {
	service.InitHttpClient()
	for _, stream := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(common.RequestIdKey, "test-tools")
		captured := make(chan []byte, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/backend-api/codex/responses" || r.Header.Get("originator") != "codex_cli_rs" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			captured <- body
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"item","call_id":"call_2","type":"custom_tool_call","name":"patch","input":""}}

data: {"type":"response.custom_tool_call_input.delta","output_index":0,"item_id":"item","delta":"  raw "}

data: {"type":"response.custom_tool_call_input.done","output_index":0,"item_id":"item","input":"  raw patch"}

data: {"type":"response.completed","response":{"id":"resp_2","status":"completed","model":"gpt-6.3-astra","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}

data: [DONE]

`)
		}))
		t.Cleanup(server.Close)
		info := &relaycommon.RelayInfo{OriginModelName: "public", RelayMode: relayconstant.RelayModeChatCompletions,
			RelayFormat: types.RelayFormatOpenAI, IsStream: stream, RequestId: "test-tools",
			ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 77, ChannelType: constant.ChannelTypeCodex, ApiType: constant.APITypeCodex,
				ApiKey: `{"access_token":"synthetic","account_id":"fixture"}`, ChannelBaseUrl: server.URL, UpstreamModelName: "gpt-6.3-astra"}}
		var req dto.GeneralOpenAIRequest
		require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-6.3-astra","messages":[{"role":"assistant","tool_calls":[{"type":"custom","id":"call_1","custom":{"name":"patch","input":" raw "}}]},{"role":"tool","tool_call_id":"call_1","content":"done"}],"tools":[{"type":"custom","custom":{"name":"patch","format":{"type":"grammar","grammar":{"syntax":"lark","definition":"start: WORD"}}}}],"tool_choice":{"type":"custom","custom":{"name":"patch"}}}`, &req))
		usage, apiErr := chatCompletionsViaResponses(c, info, GetAdaptor(info.ApiType), &req)
		require.Nil(t, apiErr)
		require.Equal(t, 5, usage.TotalTokens)
		body := <-captured
		require.Equal(t, stream, gjson.GetBytes(body, "stream").Bool())
		require.Equal(t, "patch", gjson.GetBytes(body, "tool_choice.name").String())
		require.Equal(t, "start: WORD", gjson.GetBytes(body, "tools.0.format.definition").String())
		require.Equal(t, " raw ", gjson.GetBytes(body, "input.1.input").String())
		require.Equal(t, "custom_tool_call_output", gjson.GetBytes(body, "input.2.type").String())
		require.Equal(t, "call_1", gjson.GetBytes(body, "input.2.call_id").String())
		require.Contains(t, recorder.Body.String(), "call_2")
		require.Contains(t, recorder.Body.String(), `"custom"`)
		require.NotContains(t, recorder.Body.String(), `"function":`)
		if stream {
			require.Contains(t, recorder.Body.String(), `"input":"patch"`)
		} else {
			require.Equal(t, "  raw patch", gjson.Get(recorder.Body.String(), "choices.0.message.tool_calls.0.custom.input").String())
		}
	}
}
