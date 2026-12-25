package dto

import (
	"strings"
	"time"

	"github.com/QuantumNous/new-api/setting/reasoning"
)

// Only known snapshots inherit a model's restrictions. In particular a
// provider alias beginning with "o" or "gpt-6" may be an unrelated model.
func isOpenAIModelSnapshot(model, base string) bool {
	if model == base {
		return true
	}
	date, ok := strings.CutPrefix(model, base+"-")
	if !ok {
		return false
	}
	_, err := time.Parse(time.DateOnly, date)
	return err == nil
}

type OpenAIChatCapabilities struct {
	UseMaxCompletionTokens bool
	UseDeveloperRole       bool
	SupportsTemperature    bool
	SupportsTopP           bool
	SupportsLogProbs       bool
}

func GetOpenAIChatCapabilities(model, effort string) OpenAIChatCapabilities {
	caps := OpenAIChatCapabilities{SupportsTemperature: true, SupportsTopP: true, SupportsLogProbs: true}
	suffix, model := reasoning.ParseOpenAIReasoningEffortFromModelSuffix(model)
	if suffix != "" {
		effort = suffix
	}
	effort = reasoning.NormalizeOpenAIReasoningEffort(effort)
	if strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4") {
		caps.UseMaxCompletionTokens = true
		caps.UseDeveloperRole = !strings.HasPrefix(model, "o1-mini") && !strings.HasPrefix(model, "o1-preview")
		caps.SupportsTemperature = false
		return caps
	}
	sampling := false
	switch {
	case isOpenAIModelSnapshot(model, "gpt-6-sol"), isOpenAIModelSnapshot(model, "gpt-6-luna"),
		isOpenAIModelSnapshot(model, "gpt-5.1"), isOpenAIModelSnapshot(model, "gpt-5.2"), isOpenAIModelSnapshot(model, "gpt-5.4"):
		sampling = effort == "" || effort == "none"
	case isOpenAIModelSnapshot(model, "gpt-6.1-terra"):
		// Terra defaults to medium.
		sampling = effort == "none"
	case isOpenAIModelSnapshot(model, "gpt-6-astra"), isOpenAIModelSnapshot(model, "gpt-6.1-sol"),
		isOpenAIModelSnapshot(model, "gpt-6.2-astra"), isOpenAIModelSnapshot(model, "gpt-6.2-sol"),
		isOpenAIModelSnapshot(model, "gpt-6.3-astra"),
		model == "gpt-5", strings.HasPrefix(model, "gpt-5-"), strings.HasPrefix(model, "gpt-5."):
	default:
		return caps
	}
	caps.UseMaxCompletionTokens = true
	caps.UseDeveloperRole = true
	caps.SupportsTemperature = sampling
	caps.SupportsTopP = sampling
	caps.SupportsLogProbs = sampling
	return caps
}

// ApplyOpenAIChatCapabilities operates on the per-attempt copy after model mapping.
func (r *GeneralOpenAIRequest) ApplyOpenAIChatCapabilities(model, effort string) bool {
	if r.ReasoningEffort != "" {
		effort = r.ReasoningEffort
	}
	caps := GetOpenAIChatCapabilities(model, effort)
	if !caps.UseMaxCompletionTokens {
		return false
	}
	suffix, base := reasoning.ParseOpenAIReasoningEffortFromModelSuffix(model)
	if suffix != "" {
		r.ReasoningEffort = suffix
	}
	r.Model = base
	r.ReasoningEffort = reasoning.NormalizeOpenAIReasoningEffort(r.ReasoningEffort)
	if r.MaxCompletionTokens == nil {
		r.MaxCompletionTokens = r.MaxTokens
	}
	r.MaxTokens = nil
	if !caps.SupportsTemperature {
		r.Temperature = nil
	}
	if !caps.SupportsTopP {
		r.TopP = nil
	}
	if !caps.SupportsLogProbs {
		r.LogProbs = nil
		r.TopLogProbs = nil
	}
	if caps.UseDeveloperRole && len(r.Messages) > 0 && r.Messages[0].Role == "system" {
		r.Messages[0].Role = "developer"
	}
	return true
}
