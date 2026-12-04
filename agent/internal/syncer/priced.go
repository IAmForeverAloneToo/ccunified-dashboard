package syncer

import (
	"context"
	"math"
	"slices"

	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/ccusage"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/mix"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/payload"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/prices"
)

// Mixer reads the logs for how each day's tokens were billed (ccusage's
// runner, or a fake in tests).
type Mixer interface {
	Mix(ctx context.Context, opts mix.Options) (*mix.Report, error)
}

// price works out each model's priced token counts (upload format 3): its
// token counts from ccusage, weighted by the surcharges its maker charges on
// requests billed differently (Fast mode, long prompts, 1-hour cache
// writes, US-only inference), in the proportions the logs show. When the
// logs can't be read, the upload goes without them.
func (s *Syncer) price(ctx context.Context, report *ccusage.Report, opts ccusage.Options) error {
	if s.Mixer == nil {
		return nil
	}
	lists := prices.Parse(nil, nil) // built-in rules only
	if s.PriceLists != nil {
		if l, err := s.PriceLists(ctx); err == nil {
			lists = l
		}
	}
	rules := map[string]prices.Rules{}
	var sizes []int64
	for _, d := range report.Days {
		for _, m := range d.Models {
			if _, ok := rules[m.Model]; !ok {
				r := lists.Rules(m.Model)
				rules[m.Model] = r
				if r.LongAbove > 0 && !slices.Contains(sizes, r.LongAbove) {
					sizes = append(sizes, r.LongAbove)
				}
			}
		}
	}
	slices.Sort(sizes)
	found, err := s.Mixer.Mix(ctx, mix.Options{Timezone: opts.Timezone, Since: opts.Since, Sizes: sizes})
	if err != nil {
		return err
	}
	type rowKey struct{ day, source, model string }
	classes := map[rowKey][]mix.Entry{}
	for _, e := range found.Entries {
		k := rowKey{e.Day, e.Source, ccusage.SanitizeModel(e.Model)}
		classes[k] = append(classes[k], e)
	}
	for i, d := range report.Days {
		for j, m := range d.Models {
			entries := classes[rowKey{d.Date, d.Source, m.Model}]
			if len(entries) == 0 {
				continue
			}
			report.Days[i].Models[j].Priced = weigh(m, entries, rules[m.Model], found.Sizes)
		}
	}
	return nil
}

// weigh scales a model's token counts by the average surcharge its
// requests carried, kind by kind; nil when there was none.
func weigh(m ccusage.ModelUsage, entries []mix.Entry, r prices.Rules, sizes []int64) *payload.Priced {
	// A request is long when its prompt was over LongAbove: when it was over
	// at least as many of sizes as there are up to and including LongAbove.
	long := 0
	for _, s := range sizes {
		if r.LongAbove > 0 && s <= r.LongAbove {
			long++
		}
	}
	var raw, weighted [4]float64
	for _, e := range entries {
		mult := func(kind func(prices.Multiples) float64) float64 {
			x := 1.0
			if long > 0 && e.Size >= long {
				x *= kind(r.Long)
			}
			if e.Fast {
				x *= kind(r.Fast)
			}
			if e.US {
				x *= r.US
			}
			return x
		}
		in := func(m prices.Multiples) float64 { return m.Input }
		out := func(m prices.Multiples) float64 { return m.Output }
		write := func(m prices.Multiples) float64 { return m.CacheWrite }
		read := func(m prices.Multiples) float64 { return m.CacheRead }
		raw[0] += float64(e.Input)
		weighted[0] += float64(e.Input) * mult(in)
		raw[1] += float64(e.Output)
		weighted[1] += float64(e.Output) * mult(out)
		raw[2] += float64(e.Write5m + e.Write1h)
		weighted[2] += (float64(e.Write5m) + float64(e.Write1h)*r.Write1h) * mult(write)
		raw[3] += float64(e.Read)
		weighted[3] += float64(e.Read) * mult(read)
	}
	tokens := [4]int64{m.InputTokens, m.OutputTokens, m.CacheCreationTokens, m.CacheReadTokens}
	var priced [4]float64
	surcharged := false
	for k := range priced {
		ratio := 1.0
		if raw[k] > 0 {
			ratio = weighted[k] / raw[k]
		}
		priced[k] = float64(tokens[k]) * ratio
		if math.Abs(ratio-1) > 1e-9 && tokens[k] > 0 {
			surcharged = true
		}
	}
	if !surcharged {
		return nil
	}
	return &payload.Priced{Input: priced[0], Output: priced[1], CacheWrite: priced[2], CacheRead: priced[3]}
}
