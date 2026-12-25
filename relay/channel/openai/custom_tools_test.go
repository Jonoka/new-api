package openai

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCustomToolBufferedTerminalRecovery(t *testing.T) {
	events := `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"msg","type":"message","role":"assistant","content":[{"type":"output_text","text":"ready"}]}}
data: {"type":"response.output_item.done","output_index":1,"item":{"id":"item","type":"custom_tool_call","name":"patch","call_id":"call","input":" x\n"}}
`
	for _, tc := range []struct {
		terminal string
		count    int
	}{
		{`{"status":"completed","output":[{"id":"msg","type":"message","content":[{"type":"output_text","text":"final"}]}]}`, 2},
		{`{"status":"incomplete","output":[{"id":"msg","type":"message"}]}`, 1},
		{`{"status":"completed","output":[{"id":"other","type":"message"}]}`, 1},
	} {
		body := []byte(events + `data: {"type":"response.completed","response":` + tc.terminal + "}\n")
		result, err := convertBufferedResponses(body, true)
		require.NoError(t, err)
		require.Len(t, gjson.GetBytes(result, "output").Array(), tc.count)
		if tc.count == 2 {
			require.Equal(t, "final", gjson.GetBytes(result, "output.0.content.0.text").String())
			require.Equal(t, " x\n", gjson.GetBytes(result, "output.1.input").String())
			require.Equal(t, "call", gjson.GetBytes(result, "output.1.call_id").String())
		}
		native, err := convertResponsesSSEToJSON(body)
		require.NoError(t, err)
		require.Len(t, gjson.GetBytes(native, "output").Array(), 1)
	}
}

func TestCustomToolResponsesToMappedChat(t *testing.T) {
	var req dto.OpenAIResponsesRequest
	require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-6.2-sol","max_output_tokens":64,"temperature":0,"input":[{"role":"system","content":"hello"},{"type":"custom_tool_call","call_id":"abc","name":"patch","input":" raw "},{"type":"custom_tool_call_output","call_id":"abc","output":"done"}],"tools":[{"type":"custom","name":"patch"}],"tool_choice":{"type":"custom","name":"patch"}}`, &req))
	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeOpenAI, UpstreamModelName: req.Model}}
	info.ChannelOtherSettings.ResponsesToChatEnabled = true
	out, err := (&Adaptor{}).ConvertOpenAIResponsesRequest(nil, info, req)
	require.NoError(t, err)
	chat := out.(*dto.GeneralOpenAIRequest)
	require.Nil(t, chat.Temperature)
	require.Equal(t, uint(64), *chat.MaxCompletionTokens)
	require.Equal(t, "developer", chat.Messages[0].Role)
	raw, err := common.Marshal(chat)
	require.NoError(t, err)
	require.Equal(t, " raw ", gjson.GetBytes(raw, "messages.1.tool_calls.0.custom.input").String())
	require.False(t, gjson.GetBytes(raw, "messages.1.tool_calls.0.function").Exists())
	require.Equal(t, "abc", gjson.GetBytes(raw, "messages.2.tool_call_id").String())
}
