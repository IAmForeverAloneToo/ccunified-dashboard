package prices

import (
	"math"
	"testing"
)

// Entries as the real lists have them (December 2026).
const rulesModelsDev = `{
  "openai": {"models": {
    "gpt-5.5": {"cost": {"input": 5, "output": 30, "cache_read": 0.5,
      "tiers": [{"input": 10, "output": 45, "cache_read": 1, "tier": {"type": "context", "size": 272000}}],
      "context_over_200k": {"input": 10, "output": 45, "cache_read": 1}}},
    "gpt-5": {"cost": {"input": 1.25, "output": 10, "cache_read": 0.125}}
  }},
  "anthropic": {"models": {
    "claude-haiku-5-5": {"cost": {"input": 0.1, "output": 0.5, "cache_read": 0.01, "cache_write": 0.125,
      "tiers": [{"input": 0.5, "output": 2.5, "cache_read": 0.05, "cache_write": 0.625, "tier": {"type": "context", "size": 100000}}]}},
    "claude-opus-5-5": {"cost": {"input": 4, "output": 20, "cache_read": 0.2, "cache_write": 5}},
    "claude-sonnet-4": {"cost": {"input": 3, "output": 15, "cache_read": 0.3, "cache_write": 3.75,
      "context_over_200k": {"input": 6, "output": 22.5, "cache_read": 0.6, "cache_write": 7.5}}}
  }}
}`

const rulesLiteLLM = `{
  "gpt-5.5": {"input_cost_per_token": 5e-06, "output_cost_per_token": 3e-05, "cache_read_input_token_cost": 5e-07,
    "input_cost_per_token_above_272k_tokens": 1e-05, "output_cost_per_token_above_272k_tokens": 4.5e-05,
    "input_cost_per_token_priority": 1.25e-05, "output_cost_per_token_priority": 7.5e-05, "cache_read_input_token_cost_priority": 1.25e-06},
  "gpt-5": {"input_cost_per_token": 1.25e-06, "output_cost_per_token": 1e-05, "cache_read_input_token_cost": 1.25e-07,
    "input_cost_per_token_priority": 2.5e-06, "output_cost_per_token_priority": 2e-05, "cache_read_input_token_cost_priority": 2.5e-07},
  "claude-opus-5-5": {"input_cost_per_token": 4e-06, "output_cost_per_token": 2e-05, "cache_creation_input_token_cost": 5e-06,
    "cache_creation_input_token_cost_above_1hr": 8e-06, "cache_read_input_token_cost": 2e-07,
    "provider_specific_entry": {"us": 1.1, "fast": 2}},
  "claude-haiku-5-5": {"input_cost_per_token": 1e-07, "output_cost_per_token": 5e-07, "cache_creation_input_token_cost": 1.25e-07,
    "cache_creation_input_token_cost_above_1hr": 2e-07, "cache_read_input_token_cost": 1e-08,
    "input_cost_per_token_above_100k_tokens": 5e-07, "output_cost_per_token_above_100k_tokens": 2.5e-06,
    "provider_specific_entry": {"us": 1.1}},
  "claude-opus-4-6": {"input_cost_per_token": 5e-06, "output_cost_per_token": 2.5e-05, "cache_creation_input_token_cost": 6.25e-06,
    "cache_read_input_token_cost": 5e-07, "provider_specific_entry": {"us": 1.1}},
  "claude-sonnet-4-5": {"input_cost_per_token": 3e-06, "output_cost_per_token": 1.5e-05, "cache_creation_input_token_cost": 3.75e-06,
    "cache_read_input_token_cost": 3e-07,
    "input_cost_per_token_above_200k_tokens": 6e-06, "output_cost_per_token_above_200k_tokens": 2.25e-05,
    "cache_creation_input_token_cost_above_200k_tokens": 7.5e-06, "cache_read_input_token_cost_above_200k_tokens": 6e-07}
}`

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func sameMultiples(a, b Multiples) bool {
	return near(a.Input, b.Input) && near(a.Output, b.Output) && near(a.CacheWrite, b.CacheWrite) && near(a.CacheRead, b.CacheRead)
}

func sameRules(a, b Rules) bool {
	return near(a.Write1h, b.Write1h) && a.LongAbove == b.LongAbove && sameMultiples(a.Long, b.Long) &&
		sameMultiples(a.Fast, b.Fast) && near(a.US, b.US)
}

func TestRulesFromTheLists(t *testing.T) {
	l := Parse([]byte(rulesModelsDev), []byte(rulesLiteLLM))
	cases := []struct {
		model string
		want  Rules
	}{
		// GPT-5.5: 2x input and 1.5x output above 272K tokens; Fast is 2.5x.
		{"gpt-5.5", Rules{Write1h: 1, LongAbove: 272_000, Long: Multiples{2, 1.5, 2, 2}, Fast: same(2.5), US: 1}},
		// GPT-5: no long-prompt rates; priority (Fast) is 2x, which ccusage misses.
		{"gpt-5", Rules{Write1h: 1, Long: same(1), Fast: same(2), US: 1}},
		// Opus 5.5: 1-hour writes cost 1.6 5-minute writes; Fast 2x; US-only 1.1x.
		{"claude-opus-5-5", Rules{Write1h: 1.6, Long: same(1), Fast: same(2), US: 1.1}},
		// Haiku 5.5: 5x every kind of token above 100K tokens (models.dev's tier).
		{"claude-haiku-5-5", Rules{Write1h: 1.6, LongAbove: 100_000, Long: same(5), Fast: same(1), US: 1.1}},
		// Opus 4.6: Fast is 6x, from ccusage's own table; no 1-hour rate listed, Anthropic's applies.
		{"claude-opus-4-6", Rules{Write1h: 1.6, Long: same(1), Fast: same(6), US: 1.1}},
		// Sonnet 4.5's long-prompt rates come only from LiteLLM's above_200k keys.
		{"claude-sonnet-4-5", Rules{Write1h: 1.6, LongAbove: 200_000, Long: Multiples{2, 1.5, 2, 2}, Fast: same(1), US: 1}},
		// models.dev's older context_over_200k field.
		{"claude-sonnet-4", Rules{Write1h: 1.6, LongAbove: 200_000, Long: Multiples{2, 1.5, 2, 2}, Fast: same(1), US: 1}},
		// Dated names, and Bedrock and Vertex AI ids, get their model's rules.
		{"claude-opus-5-5-20261001", Rules{Write1h: 1.6, Long: same(1), Fast: same(2), US: 1.1}},
		{"us.anthropic.claude-haiku-5-5-20261001-v1:0", Rules{Write1h: 1.6, LongAbove: 100_000, Long: same(5), Fast: same(1), US: 1.1}},
		{"global.anthropic.claude-opus-5-5-v1", Rules{Write1h: 1.6, Long: same(1), Fast: same(2), US: 1.1}},
		{"claude-opus-5-5@20261001", Rules{Write1h: 1.6, Long: same(1), Fast: same(2), US: 1.1}},
		// A Claude model the lists don't have still gets Anthropic's 1-hour rate.
		{"claude-fable-9", Rules{Write1h: 1.6, Long: same(1), Fast: same(1), US: 1}},
		// Models nobody knows: no surcharges.
		{"mystery-model", Plain},
		{"gemini-3-pro", Plain},
	}
	for _, c := range cases {
		if got := l.Rules(c.model); !sameRules(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.model, got, c.want)
		}
	}
}

func TestRulesWithoutLists(t *testing.T) {
	l := Parse(nil, nil)
	if got := l.Rules("gpt-5.5"); !sameRules(got, Rules{Write1h: 1, Long: same(1), Fast: same(2.5), US: 1}) {
		t.Errorf("gpt-5.5 without lists: %+v", got)
	}
	if got := l.Rules("claude-opus-5-5"); !sameRules(got, Rules{Write1h: 1.6, Long: same(1), Fast: same(1), US: 1}) {
		t.Errorf("claude-opus-5-5 without lists: %+v", got)
	}
}
