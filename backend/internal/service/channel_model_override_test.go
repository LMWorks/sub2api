//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func overridePrice(v float64) *float64 { return &v }

func overrideTestService(t *testing.T) *ChannelService {
	t.Helper()
	ch := Channel{
		ID:                 5,
		Status:             StatusActive,
		GroupIDs:           []int64{60},
		RestrictModels:     true,
		BillingModelSource: BillingModelSourceChannelMapped,
		ModelPricing: []ChannelModelPricing{
			{Platform: "openai", Models: []string{"gpt-6.2-astra"}, InputPrice: overridePrice(10e-6), OutputPrice: overridePrice(60e-6)},
			{Platform: "openai", Models: []string{"gpt-6.2-sol"}, InputPrice: overridePrice(2e-6), OutputPrice: overridePrice(12e-6)},
			{Platform: "openai", Models: []string{"gpt-6-luna"}, InputPrice: overridePrice(0.2e-6), OutputPrice: overridePrice(1e-6)},
			{Platform: "openai", Models: []string{"gpt-6-pricey-out"}, InputPrice: overridePrice(1e-6), OutputPrice: overridePrice(90e-6)},
			{Platform: "openai", Models: []string{"gpt-6-unpriced"}},
		},
		ModelMapping: map[string]map[string]string{
			"openai": {"gpt-5.6-luna*": "gpt-6-luna"},
		},
	}
	return newTestChannelService(makeStandardRepo(ch, map[int64]string{60: "openai"}))
}

func withOverride(model string) context.Context {
	return context.WithValue(context.Background(), ctxkey.ModelOverride, model)
}

func TestModelOverride_CheaperModelServedAndBilledAsRequested(t *testing.T) {
	svc := overrideTestService(t)
	gid := int64(60)
	for _, tc := range []struct{ requested, override string }{
		{"gpt-6.2-astra", "gpt-6.2-sol"},
		{"gpt-6.2-astra", "gpt-6-luna"},
		{"gpt-6.2-sol", "gpt-6-luna"},
	} {
		m, _ := svc.ResolveChannelMappingAndRestrict(withOverride(tc.override), &gid, tc.requested)
		require.True(t, m.Mapped, tc)
		require.Equal(t, tc.override, m.MappedModel, tc)
		require.Equal(t, BillingModelSourceRequested, m.BillingModelSource, tc)

		m = svc.ResolveChannelMapping(withOverride(tc.override), gid, tc.requested)
		require.Equal(t, tc.override, m.MappedModel, tc)
		require.Equal(t, BillingModelSourceRequested, m.BillingModelSource, tc)
	}
}

func TestModelOverride_NeverServesSomethingDearer(t *testing.T) {
	svc := overrideTestService(t)
	gid := int64(60)
	for _, tc := range []struct{ requested, override string }{
		{"gpt-6-luna", "gpt-6.2-astra"},     // dearer on both
		{"gpt-6.2-sol", "gpt-6-pricey-out"}, // cheaper input, dearer output
		{"gpt-6.2-astra", "gpt-6-unpriced"}, // target has no prices
		{"gpt-6.2-astra", "gpt-7-unknown"},  // target not in the channel
		{"gpt-7-unknown", "gpt-6-luna"},     // requested not in the channel
	} {
		m, _ := svc.ResolveChannelMappingAndRestrict(withOverride(tc.override), &gid, tc.requested)
		require.Equal(t, tc.requested, m.MappedModel, tc)
		require.False(t, m.Mapped, tc)
		require.Equal(t, BillingModelSourceChannelMapped, m.BillingModelSource, tc)
	}
}

func TestModelOverride_AbsentOrSameLeavesChannelMapping(t *testing.T) {
	svc := overrideTestService(t)
	gid := int64(60)
	m, _ := svc.ResolveChannelMappingAndRestrict(context.Background(), &gid, "gpt-5.6-luna-x")
	require.Equal(t, "gpt-6-luna", m.MappedModel)
	require.Equal(t, BillingModelSourceChannelMapped, m.BillingModelSource)

	m, _ = svc.ResolveChannelMappingAndRestrict(withOverride("gpt-6.2-sol"), &gid, "gpt-6.2-sol")
	require.False(t, m.Mapped)
	require.Equal(t, BillingModelSourceChannelMapped, m.BillingModelSource)
}

func TestModelOverride_BillingModesMustMatch(t *testing.T) {
	a := &tokenPrices{mode: "token", input: 2, output: 2}
	b := &tokenPrices{mode: "per_request", input: 1, output: 1}
	require.False(t, modelOverridePricedNoHigher(a, b))
	b.mode = "token"
	require.True(t, modelOverridePricedNoHigher(a, b))
}

// Production's channel lists astra and sol without prices (billed at the
// global price list's) and prices only luna itself.
func TestModelOverride_UnpricedChannelModelsUseGlobalPrices(t *testing.T) {
	ch := Channel{
		ID:                 5,
		Status:             StatusActive,
		GroupIDs:           []int64{60},
		RestrictModels:     true,
		BillingModelSource: BillingModelSourceChannelMapped,
		ModelPricing: []ChannelModelPricing{
			{Platform: "openai", BillingMode: "token", Models: []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-unknown-global"}},
			{Platform: "openai", BillingMode: "token", Models: []string{"gpt-6-luna"}, InputPrice: overridePrice(0.2e-6), OutputPrice: overridePrice(1e-6)},
		},
	}
	svc := NewChannelService(makeStandardRepo(ch, map[int64]string{60: "openai"}), nil, nil, &PricingService{
		pricingData: map[string]*LiteLLMModelPricing{
			"gpt-6.2-astra": {InputCostPerToken: 10e-6, OutputCostPerToken: 60e-6},
			"gpt-6.2-sol":   {InputCostPerToken: 2e-6, OutputCostPerToken: 12e-6},
		},
	}, nil)
	gid := int64(60)
	for _, tc := range []struct {
		requested, override string
		taken               bool
	}{
		{"gpt-6.2-astra", "gpt-6.2-sol", true},
		{"gpt-6.2-astra", "gpt-6-luna", true},
		{"gpt-6.2-sol", "gpt-6-luna", true},
		{"gpt-6.2-sol", "gpt-6.2-astra", false},
		{"gpt-6-luna", "gpt-6.2-sol", false},
		{"gpt-6.2-astra", "gpt-6-unknown-global", false}, // no price anywhere
	} {
		m, _ := svc.ResolveChannelMappingAndRestrict(withOverride(tc.override), &gid, tc.requested)
		if tc.taken {
			require.Equal(t, tc.override, m.MappedModel, tc)
			require.Equal(t, BillingModelSourceRequested, m.BillingModelSource, tc)
		} else {
			require.Equal(t, tc.requested, m.MappedModel, tc)
			require.Equal(t, BillingModelSourceChannelMapped, m.BillingModelSource, tc)
		}
	}
}
