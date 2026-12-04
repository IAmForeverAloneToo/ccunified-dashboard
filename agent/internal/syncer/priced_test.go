package syncer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/ccusage"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/config"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/mix"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/payload"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/prices"
)

// fixedUsage is a report as ccusage gives it, filtered like --since.
type fixedUsage struct{ days []ccusage.Day }

func (f *fixedUsage) Daily(_ context.Context, opts ccusage.Options) (*ccusage.Report, error) {
	r := &ccusage.Report{}
	for _, t := range ccusage.Tools {
		r.Sources = append(r.Sources, t.ID)
	}
	for _, d := range f.days {
		if opts.Since == "" || d.Date >= opts.Since {
			d.Models = append([]ccusage.ModelUsage(nil), d.Models...)
			r.Days = append(r.Days, d)
		}
	}
	return r, nil
}

// fakeMixer answers with the classes of tokens the logs would show.
type fakeMixer struct {
	entries []mix.Entry
	err     error
	calls   []mix.Options
}

func (f *fakeMixer) Mix(_ context.Context, opts mix.Options) (*mix.Report, error) {
	f.calls = append(f.calls, opts)
	if f.err != nil {
		return nil, f.err
	}
	return &mix.Report{Sizes: opts.Sizes, Entries: f.entries}, nil
}

// The lists' entries for the two models, as the real lists have them.
var testLists = func(context.Context) (*prices.Lists, error) {
	return prices.Parse([]byte(`{
  "openai": {"models": {"gpt-5.5": {"cost": {"input": 5, "output": 30, "cache_read": 0.5,
    "tiers": [{"input": 10, "output": 45, "cache_read": 1, "tier": {"type": "context", "size": 272000}}]}}}},
  "anthropic": {"models": {"claude-opus-5-5": {"cost": {"input": 4, "output": 20, "cache_read": 0.2, "cache_write": 5}}}}
}`), []byte(`{
  "gpt-5.5": {"input_cost_per_token": 5e-06, "output_cost_per_token": 3e-05, "cache_read_input_token_cost": 5e-07,
    "input_cost_per_token_priority": 1.25e-05, "output_cost_per_token_priority": 7.5e-05, "cache_read_input_token_cost_priority": 1.25e-06},
  "claude-opus-5-5": {"input_cost_per_token": 4e-06, "output_cost_per_token": 2e-05, "cache_creation_input_token_cost": 5e-06,
    "cache_creation_input_token_cost_above_1hr": 8e-06, "cache_read_input_token_cost": 2e-07,
    "provider_specific_entry": {"us": 1.1, "fast": 2}}
}`)), nil
}

const day = "2026-10-14"

func surchargedUsage() *fixedUsage {
	return &fixedUsage{days: []ccusage.Day{
		{Date: day, Source: "claude", Models: []ccusage.ModelUsage{
			{Model: "claude-opus-5-5", InputTokens: 10, OutputTokens: 100, CacheCreationTokens: 1000, CacheReadTokens: 10000, CostUSD: 1},
		}},
		{Date: day, Source: "codex", Models: []ccusage.ModelUsage{
			{Model: "gpt-5.5", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 1000, CostUSD: 1},
		}},
		{Date: day, Source: "gemini", Models: []ccusage.ModelUsage{
			{Model: "gemini-3-pro", InputTokens: 5, OutputTokens: 5, CostUSD: 1},
		}},
	}}
}

func surchargedLogs() *fakeMixer {
	return &fakeMixer{entries: []mix.Entry{
		{Day: day, Source: "claude", Model: "claude-opus-5-5",
			Tokens: mix.Tokens{Input: 6, Output: 60, Write5m: 300, Write1h: 300, Read: 6000}},
		{Day: day, Source: "claude", Model: "claude-opus-5-5", Class: mix.Class{Fast: true, US: true},
			Tokens: mix.Tokens{Input: 4, Output: 40, Write5m: 400, Read: 4000}},
		{Day: day, Source: "codex", Model: "gpt-5.5", Tokens: mix.Tokens{Input: 40, Output: 4, Read: 400}},
		{Day: day, Source: "codex", Model: "gpt-5.5", Class: mix.Class{Fast: true}, Tokens: mix.Tokens{Input: 40, Output: 4, Read: 400}},
		{Day: day, Source: "codex", Model: "gpt-5.5", Class: mix.Class{Size: 1}, Tokens: mix.Tokens{Input: 20, Output: 2, Read: 200}},
	}}
}

func formatThree() *config.State {
	return &config.State{BackfillTimezone: "UTC", BackfillFormat: 3, UploadFormat: 3}
}

func pricedOf(t *testing.T, p *payload.Payload, model string) *payload.Priced {
	t.Helper()
	for _, d := range p.Days {
		for _, m := range d.Models {
			if m.Model == model {
				return m.Priced
			}
		}
	}
	t.Fatalf("no %s in the upload", model)
	return nil
}

func samePriced(a *payload.Priced, b payload.Priced) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) < 1e-9 }
	return a != nil && near(a.Input, b.Input) && near(a.Output, b.Output) && near(a.CacheWrite, b.CacheWrite) && near(a.CacheRead, b.CacheRead)
}

func TestPricedCountsCarryTheSurcharges(t *testing.T) {
	dash := &fakeDashboard{timezone: "UTC", formats: []int{1, 2, 3}}
	logs := surchargedLogs()
	s, _ := newSyncer(nil, dash, formatThree())
	s.Usage, s.Mixer, s.PriceLists = surchargedUsage(), logs, testLists
	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Warning != "" || res.Format != 3 {
		t.Fatalf("result: %+v", res)
	}
	// Prompts are classed by the long-prompt sizes of the report's models,
	// over the days the report covers.
	if len(logs.calls) != 1 || fmt.Sprint(logs.calls[0].Sizes) != "[272000]" || logs.calls[0].Since != addDays(day, -6) || logs.calls[0].Timezone != "UTC" {
		t.Fatalf("logs read with %+v", logs.calls)
	}
	u := dash.uploads[0]
	// Opus 5.5: 40% of its tokens in Fast mode (2x) with US-only inference
	// (1.1x); half its cache writes in the other requests were 1-hour (1.6x).
	want := payload.Priced{Input: 10 * 1.48, Output: 100 * 1.48, CacheWrite: 1660, CacheRead: 10000 * 1.48}
	if got := pricedOf(t, u, "claude-opus-5-5"); !samePriced(got, want) {
		t.Errorf("claude-opus-5-5: got %+v, want %+v", got, want)
	}
	// GPT-5.5: 40% Fast (2.5x), 20% in prompts over 272K tokens (2x input and
	// cache reads, 1.5x output).
	want = payload.Priced{Input: 180, Output: 17, CacheWrite: 0, CacheRead: 1800}
	if got := pricedOf(t, u, "gpt-5.5"); !samePriced(got, want) {
		t.Errorf("gpt-5.5: got %+v, want %+v", got, want)
	}
	// Tools whose logs aren't read get no priced counts.
	if got := pricedOf(t, u, "gemini-3-pro"); got != nil {
		t.Errorf("gemini-3-pro: %+v", got)
	}
}

func TestRequestsWithoutSurchargesSendNoPricedCounts(t *testing.T) {
	dash := &fakeDashboard{timezone: "UTC", formats: []int{1, 2, 3}}
	s, _ := newSyncer(nil, dash, formatThree())
	s.Usage, s.PriceLists = surchargedUsage(), testLists
	s.Mixer = &fakeMixer{entries: []mix.Entry{
		{Day: day, Source: "codex", Model: "gpt-5.5", Tokens: mix.Tokens{Input: 1, Output: 1, Read: 1}},
	}}
	if _, err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := pricedOf(t, dash.uploads[0], "gpt-5.5"); got != nil {
		t.Errorf("gpt-5.5 at standard rates: %+v", got)
	}
}

func TestUnreadableLogsLeaveThePricedCountsOut(t *testing.T) {
	dash := &fakeDashboard{timezone: "UTC", formats: []int{1, 2, 3}}
	s, _ := newSyncer(nil, dash, formatThree())
	s.Usage, s.PriceLists = surchargedUsage(), testLists
	s.Mixer = &fakeMixer{err: errors.New("permission denied")}
	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Warning, "surcharges") || !strings.Contains(res.Warning, "permission denied") {
		t.Errorf("warning: %q", res.Warning)
	}
	if got := pricedOf(t, dash.uploads[0], "gpt-5.5"); got != nil {
		t.Errorf("gpt-5.5: %+v", got)
	}
}

func TestOlderDashboardsGetNoPricedCounts(t *testing.T) {
	dash := &fakeDashboard{timezone: "UTC"} // accepts formats 1 and 2
	logs := surchargedLogs()
	s, _ := newSyncer(nil, dash, synced())
	s.Usage, s.Mixer, s.PriceLists = surchargedUsage(), logs, testLists
	if _, err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(logs.calls) != 0 || dash.uploads[0].SchemaVersion != 2 || pricedOf(t, dash.uploads[0], "gpt-5.5") != nil {
		t.Fatalf("logs read %d times; upload %+v", len(logs.calls), dash.uploads[0])
	}
}

func TestUpdatedDashboardGetsTheHistoryWithPricedCounts(t *testing.T) {
	usage := surchargedUsage()
	usage.days = append([]ccusage.Day{{Date: "2026-03-01", Source: "codex", Models: []ccusage.ModelUsage{
		{Model: "gpt-5.5", InputTokens: 1, OutputTokens: 1, CostUSD: 1},
	}}}, usage.days...)
	dash := &fakeDashboard{timezone: "UTC", formats: []int{1, 2, 3}}
	logs := surchargedLogs()
	state := synced() // the whole history went up in format 2
	s, _ := newSyncer(nil, dash, state)
	s.Usage, s.Mixer, s.PriceLists = usage, logs, testLists
	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The format 2 upload's answer says format 3 is accepted: the whole
	// history goes up again in format 3, with the logs read in full.
	var full []*payload.Payload
	for _, u := range dash.uploads {
		if u.SchemaVersion == 3 {
			full = append(full, u)
		}
	}
	if !res.Full || res.Format != 3 || dash.uploads[0].SchemaVersion != 2 || len(full) == 0 || full[0].Range.From != "2026-03-01" {
		t.Fatalf("result %+v, uploads %d, format 3: %d", res, len(dash.uploads), len(full))
	}
	if len(logs.calls) != 1 || logs.calls[0].Since != "" || state.BackfillFormat != 3 {
		t.Fatalf("logs read with %+v; state %+v", logs.calls, state)
	}
	if pricedOf(t, full[len(full)-1], "gpt-5.5") == nil {
		t.Fatal("the full upload has no priced counts")
	}
}

func TestAddedUpModelsAddUpTheirPricedCounts(t *testing.T) {
	d := ccusage.Day{Date: day, Source: "claude"}
	for i := 0; i < payload.MaxModelsPerDay+1; i++ {
		m := ccusage.ModelUsage{Model: fmt.Sprintf("m-%02d", i), InputTokens: 10, OutputTokens: 10, CostUSD: float64(100 - i)}
		if i == payload.MaxModelsPerDay-1 {
			// Of the two smallest, added up, one has priced counts.
			m.Priced = &payload.Priced{Input: 20, Output: 30}
		}
		d.Models = append(d.Models, m)
	}
	days := []ccusage.Day{d}
	foldModels(days)
	for _, m := range days[0].Models {
		if m.Model == OtherModels {
			if !samePriced(m.Priced, payload.Priced{Input: 20 + 10, Output: 30 + 10}) {
				t.Fatalf("other-models: %+v", m.Priced)
			}
			return
		}
	}
	t.Fatal("nothing was added up")
}
