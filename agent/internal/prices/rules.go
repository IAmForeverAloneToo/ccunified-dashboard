package prices

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Rules are what a model's maker charges on top of its base prices, as
// multiples of those prices. Costs worked out from a day's token counts and
// base prices (the dashboard's price lists or custom prices) miss them
// otherwise: see the syncer, which weighs each request's tokens by them.
type Rules struct {
	// Write1h is what a 1-hour cache write costs, in 5-minute writes
	// (Anthropic: 2 times input against 1.25 times, so 1.6).
	Write1h float64
	// LongAbove is the prompt size (input, cache reads and cache writes)
	// above which every token of a request is billed at the Long multiples;
	// 0 when the model has no such rates.
	LongAbove int64
	Long      Multiples
	// Fast are the multiples in Fast mode (OpenAI's priority processing).
	Fast Multiples
	// US is the multiple for US-only inference (Anthropic's inference_geo).
	US float64
}

// Multiples are multiples of the base price of each kind of token.
type Multiples struct {
	Input, Output, CacheWrite, CacheRead float64
}

// Plain are no surcharges at all.
var Plain = Rules{Write1h: 1, Long: same(1), Fast: same(1), US: 1}

func same(m float64) Multiples { return Multiples{m, m, m, m} }

// anthropicWrite1h is Anthropic's published rate for 1-hour cache writes,
// for Claude models whose list entries don't give it.
const anthropicWrite1h = 2.0 / 1.25

// fastMultiples are the Fast mode multiples ccusage itself knows, for models
// the lists give none for (ccusage's fast-multiplier-overrides.json, MIT).
var fastMultiples = map[string]float64{
	"gpt-5.6-sol": 2, "gpt-5.6-terra": 2, "gpt-5.6-luna": 2, "gpt-5.5": 2.5, "gpt-5.4": 2,
	"gpt-5.3-codex": 2, "gpt-6-astra": 2, "gpt-6-sol": 2, "gpt-6.1-sol": 2, "gpt-6-luna": 2,
}
var fastPrefixes = map[string]float64{"claude-opus-4-6": 6, "claude-opus-4-7": 6, "claude-opus-4-8": 2}

var (
	// longKey finds the size in LiteLLM keys such as input_cost_per_token_above_272k_tokens.
	longKey = regexp.MustCompile(`^(input_cost_per_token|output_cost_per_token|cache_creation_input_token_cost|cache_read_input_token_cost)_above_(\d+)k_tokens$`)
	// cloudID finds a model's own name in Bedrock and Vertex AI ids, such as
	// us.anthropic.claude-opus-4-5-20251101-v1:0 or claude-opus-4-1@20250805.
	cloudRegion = regexp.MustCompile(`^(?:[a-z]{2,6}(?:-[a-z]+)?\.)?(?:anthropic|openai)\.`)
	cloudSuffix = regexp.MustCompile(`(?:-v\d+(?::\d+)?|@[\w.-]+)$`)
)

// readLongRates picks out a LiteLLM entry's rates for long prompts: the
// smallest size any of its keys names.
func readLongRates(c *llCost, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	kinds := []string{"input_cost_per_token", "output_cost_per_token", "cache_creation_input_token_cost", "cache_read_input_token_cost"}
	for key, value := range fields {
		m := longKey.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		size, err := strconv.ParseInt(m[2], 10, 64)
		var rate float64
		if err != nil || json.Unmarshal(value, &rate) != nil || rate <= 0 {
			continue
		}
		size *= 1000
		if c.longAbove != 0 && size > c.longAbove {
			continue
		}
		if size < c.longAbove {
			c.long = [4]*float64{}
		}
		c.longAbove = size
		for i, kind := range kinds {
			if m[1] == kind {
				r := rate
				c.long[i] = &r
			}
		}
	}
}

// ruleNames are the names to find a model's rules by: as for its prices,
// and also its own name inside a Bedrock or Vertex AI id. A cloud's prices
// differ from the maker's, but its surcharges are the same multiples.
func ruleNames(model string) []string {
	out := names(model)
	bare := strings.ToLower(model)
	if cut := cloudSuffix.ReplaceAllString(cloudRegion.ReplaceAllString(bare, ""), ""); cut != bare {
		out = append(out, names(cut)...)
	}
	return out
}

// Rules finds a model's surcharges in its maker's list entries; Plain where
// the lists have nothing. Claude models' 1-hour cache writes and the Fast
// mode multiples ccusage knows apply without a list entry too.
func (l *Lists) Rules(model string) Rules {
	r := Plain
	found := false
	for _, name := range ruleNames(model) {
		m := makerOf(name)
		if m == nil {
			continue
		}
		if strings.HasPrefix(name, "claude-") {
			r.Write1h = anthropicWrite1h
		}
		if f, ok := fastMultiples[name]; ok {
			r.Fast = same(f)
		}
		for prefix, f := range fastPrefixes {
			if strings.HasPrefix(name, prefix) {
				r.Fast = same(f)
			}
		}
		if found {
			continue
		}
		for _, provider := range m.modelsDev {
			if c, ok := l.modelsDev[provider][name]; ok && value(c.Input) > 0 {
				found = true
				r.applyModelsDev(c)
				break
			}
		}
		for _, prefix := range m.liteLLM {
			if c, ok := l.liteLLM[prefix+name]; ok && value(c.Input) > 0 {
				found = true
				r.applyLiteLLM(c)
				break
			}
		}
	}
	return r
}

// ratio is rate/base, or fallback when either is missing.
func ratio(rate, base *float64, fallback float64) float64 {
	if rate == nil || base == nil || *rate <= 0 || *base <= 0 {
		return fallback
	}
	return *rate / *base
}

func (r *Rules) applyModelsDev(c mdCost) {
	if r.LongAbove != 0 {
		return
	}
	for _, t := range c.Tiers {
		if t.Tier.Type != "context" || t.Tier.Size <= 0 || (r.LongAbove != 0 && t.Tier.Size > r.LongAbove) {
			continue
		}
		in := ratio(t.Input, c.Input, 1)
		r.LongAbove = t.Tier.Size
		r.Long = Multiples{in, ratio(t.Output, c.Output, in), ratio(t.CacheWrite, c.CacheWrite, in), ratio(t.CacheRead, c.CacheRead, in)}
	}
	if o := c.ContextOver200k; r.LongAbove == 0 && o != nil {
		in := ratio(o.Input, c.Input, 1)
		r.LongAbove = 200_000
		r.Long = Multiples{in, ratio(o.Output, c.Output, in), ratio(o.CacheWrite, c.CacheWrite, in), ratio(o.CacheRead, c.CacheRead, in)}
	}
}

func (r *Rules) applyLiteLLM(c llCost) {
	if c.CacheWrite1h != nil {
		r.Write1h = ratio(c.CacheWrite1h, c.CacheWrite, r.Write1h)
	}
	if r.LongAbove == 0 && c.longAbove > 0 {
		in := ratio(c.long[0], c.Input, 1)
		r.LongAbove = c.longAbove
		r.Long = Multiples{in, ratio(c.long[1], c.Output, in), ratio(c.long[2], c.CacheWrite, in), ratio(c.long[3], c.CacheRead, in)}
	}
	if c.InputPriority != nil || c.OutputPriority != nil {
		in := ratio(c.InputPriority, c.Input, 1)
		r.Fast = Multiples{in, ratio(c.OutputPriority, c.Output, in), in, ratio(c.ReadPriority, c.CacheRead, in)}
	} else if f := c.ProviderSpecific.Fast; f != nil && *f > 0 {
		r.Fast = same(*f)
	}
	if u := c.ProviderSpecific.US; u != nil && *u > 0 {
		r.US = *u
	}
}
