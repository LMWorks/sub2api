package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestReasoningEffortUnsetMappingNormalization(t *testing.T) {
	got, err := NormalizeReasoningEffortMappings(PlatformOpenAI, []ReasoningEffortMapping{{From: " UNSET ", To: "low"}})
	require.NoError(t, err)
	require.Equal(t, []ReasoningEffortMapping{{From: ReasoningEffortMappingSourceUnset, To: "low"}}, got)

	_, err = NormalizeReasoningEffortMappings(PlatformComposite, []ReasoningEffortMapping{{From: "unset", To: "medium"}})
	require.NoError(t, err)

	_, err = NormalizeReasoningEffortMappings(PlatformAnthropic, []ReasoningEffortMapping{{From: "unset", To: "low"}})
	require.Error(t, err)

	_, err = NormalizeReasoningEffortMappings(PlatformOpenAI, []ReasoningEffortMapping{{From: "unset", To: "low"}, {From: "unset", To: "high"}})
	require.Error(t, err)
}

func TestApplyOpenAIReasoningEffortPolicyFillsUnsetEffort(t *testing.T) {
	mappings := []ReasoningEffortMapping{
		{From: "unset", To: "low"},
		{From: "unset", To: "medium", MatchType: domain.ReasoningEffortMatchSuffix, Model: "-sol"},
		{From: "high", To: "medium", MatchType: domain.ReasoningEffortMatchSuffix, Model: "-astra"},
	}

	t.Run("responses body", func(t *testing.T) {
		out, changed, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","input":"hi"}`), "", mappings, "")
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "low", gjson.GetBytes(out, "reasoning.effort").String())
	})

	t.Run("keeps other reasoning fields", func(t *testing.T) {
		out, changed, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","input":[],"reasoning":{"summary":"auto"}}`), "", mappings, "")
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "low", gjson.GetBytes(out, "reasoning.effort").String())
		require.Equal(t, "auto", gjson.GetBytes(out, "reasoning.summary").String())
	})

	t.Run("chat completions body", func(t *testing.T) {
		out, changed, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","messages":[]}`), "", mappings, "")
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "low", gjson.GetBytes(out, "reasoning_effort").String())
		require.False(t, gjson.GetBytes(out, "reasoning").Exists())
	})

	t.Run("model scoped rule wins", func(t *testing.T) {
		out, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-sol","input":"hi"}`), "", mappings, "")
		require.NoError(t, err)
		require.Equal(t, "medium", gjson.GetBytes(out, "reasoning.effort").String())
	})

	t.Run("websocket response.create frame", func(t *testing.T) {
		out, changed, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"type":"response.create","model":"gpt-6.2-astra","input":[]}`), "", mappings, "")
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "low", gjson.GetBytes(out, "reasoning.effort").String())
	})

	t.Run("ceiling lowers the default", func(t *testing.T) {
		out, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-sol","input":"hi"}`), "low", mappings, ReasoningEffortOverLimitDeny)
		require.NoError(t, err)
		require.Equal(t, "low", gjson.GetBytes(out, "reasoning.effort").String())
	})

	t.Run("deny target rejects", func(t *testing.T) {
		_, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","input":"hi"}`), "", []ReasoningEffortMapping{{From: "unset", To: "deny"}}, "")
		require.True(t, IsReasoningEffortPolicyDenied(err))
	})

	for name, body := range map[string]string{
		"explicit effort":            `{"model":"gpt-6.2-astra","input":"hi","reasoning":{"effort":"high"}}`,
		"chat explicit effort":       `{"model":"gpt-6.2-astra","messages":[],"reasoning_effort":"xhigh"}`,
		"model suffix effort":        `{"model":"gpt-6.2-astra-high","input":"hi"}`,
		"configuration update":       `{"model":"gpt-6.2-astra","input":[{"type":"configuration_update","reasoning":{"effort":"high"}}]}`,
		"other websocket event":      `{"type":"response.cancel","model":"gpt-6.2-astra","input":[]}`,
		"no model":                   `{"input":"hi"}`,
		"neither input nor messages": `{"model":"gpt-6.2-astra","prompt":"hi"}`,
	} {
		t.Run("untouched/"+name, func(t *testing.T) {
			out, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(body), "", []ReasoningEffortMapping{{From: "unset", To: "low"}}, "")
			require.NoError(t, err)
			require.NotEqual(t, "low", gjson.GetBytes(out, "reasoning.effort").String())
			require.NotEqual(t, "low", gjson.GetBytes(out, "reasoning_effort").String())
		})
	}

	t.Run("explicit effort still mapped", func(t *testing.T) {
		out, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","input":"hi","reasoning":{"effort":"high"}}`), "", mappings, "")
		require.NoError(t, err)
		require.Equal(t, "medium", gjson.GetBytes(out, "reasoning.effort").String())
	})

	t.Run("client value unset is not a rule match", func(t *testing.T) {
		out, _, err := ApplyOpenAIReasoningEffortPolicy([]byte(`{"model":"gpt-6.2-astra","input":"hi","reasoning":{"effort":"unset"}}`), "", mappings, "")
		require.NoError(t, err)
		require.Equal(t, "unset", gjson.GetBytes(out, "reasoning.effort").String())
	})
}
