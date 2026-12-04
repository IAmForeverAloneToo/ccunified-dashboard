// Package payload defines the upload format sent to POST /agent/ingest.
//
// The format's source of truth is worker/src/ingest/schema.ts; it is published
// as schema/ingest.schema.json. The tests in this package check these types
// against that JSON Schema and the shared examples in schema/examples/.
package payload

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

// Upload formats. Format 3 adds each model's priced token counts (see
// Priced); format 2 carries usage from every tool ccusage reads; format 1
// carries Claude Code only and is all that dashboards from ccunified 0.1
// accept.
const (
	SchemaV1      = 1
	SchemaV2      = 2
	SchemaV3      = 3
	SchemaVersion = SchemaV3 // the newest format this agent produces
)

// Limits mirrored from the Worker. Larger backfills are split into several uploads.
const (
	MaxRangeDays = 100
	// MaxDaysPerUpload limits format 1 (one entry per day).
	MaxDaysPerUpload = 100
	// MaxEntriesPerUpload limits format 2 (one entry per tool and day).
	MaxEntriesPerUpload = 1000
	MaxSources          = 64
	MaxModelsPerDay     = 50
	maxTokens           = 1_000_000_000_000_000
	maxPriced           = maxTokens * 1000
	maxCostUSD          = 1_000_000_000
)

// SourceClaude identifies usage read from Claude Code's logs.
const SourceClaude = "claude"

// Payload is one upload from a machine.
type Payload struct {
	SchemaVersion int    `json:"schema_version"`
	Agent         Agent  `json:"agent"`
	Timezone      string `json:"timezone"`
	Range         Range  `json:"range"`
	// Sources lists the tools a format 2 upload covers: the server replaces
	// only their rows in Range. Format 1 has no sources (Claude Code only).
	Sources []string `json:"sources,omitempty"`
	Days    []Day    `json:"days"`
}

// Range is the inclusive span of dates an upload covers. The server replaces
// all of the machine's rows in this span, so days with no usage are cleared.
type Range struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Agent describes the uploading program and machine.
type Agent struct {
	Version             string `json:"version"`
	OS                  string `json:"os"`
	Arch                string `json:"arch"`
	CcusageVersion      string `json:"ccusage_version"`
	SyncIntervalMinutes int    `json:"sync_interval_minutes"`
}

// Day holds one day's usage for one source, split by model.
type Day struct {
	Date   string  `json:"date"`
	Source string  `json:"source"`
	Models []Model `json:"models"`
}

// Model holds token counts and estimated cost for one model on one day.
type Model struct {
	Model               string  `json:"model"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CostUSD             float64 `json:"cost_usd"`
	// Priced (format 3) are the token counts weighted by the vendor's
	// surcharges; nil when they equal the token counts.
	Priced *Priced `json:"priced,omitempty"`
}

// Priced are token counts weighted by what the vendor charges on top of its
// base prices (Fast mode, long prompts, 1-hour cache writes, US-only
// inference): a cost is these times the base price of each kind of token.
type Priced struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheWrite float64 `json:"cache_write"`
	CacheRead  float64 `json:"cache_read"`
}

var (
	versionRe = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,64}$`)
	modelRe   = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)
	sourceRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	dateRe    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// Validate applies the same rules as the Worker, so a bad payload is caught
// before it is sent.
func (p *Payload) Validate() error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	v1 := p.SchemaVersion == SchemaV1
	if p.SchemaVersion < SchemaV1 || p.SchemaVersion > SchemaVersion {
		fail("schema_version: got %d, want %d to %d", p.SchemaVersion, SchemaV1, SchemaVersion)
	}
	if !versionRe.MatchString(p.Agent.Version) {
		fail("agent.version: invalid %q", p.Agent.Version)
	}
	if !versionRe.MatchString(p.Agent.CcusageVersion) {
		fail("agent.ccusage_version: invalid %q", p.Agent.CcusageVersion)
	}
	switch p.Agent.OS {
	case "windows", "linux", "darwin":
	default:
		fail("agent.os: unsupported %q", p.Agent.OS)
	}
	switch p.Agent.Arch {
	case "amd64", "arm64":
	default:
		fail("agent.arch: unsupported %q", p.Agent.Arch)
	}
	switch p.Agent.SyncIntervalMinutes {
	case 15, 30, 60:
	default:
		fail("agent.sync_interval_minutes: must be 15, 30 or 60, got %d", p.Agent.SyncIntervalMinutes)
	}
	if p.Timezone == "" || len(p.Timezone) > 64 {
		fail("timezone: must be 1-64 characters")
	}
	from, fromErr := parseDate(p.Range.From)
	to, toErr := parseDate(p.Range.To)
	switch {
	case fromErr != nil || toErr != nil:
		fail("range: invalid dates %q..%q", p.Range.From, p.Range.To)
	case to.Before(from):
		fail("range: from %s is after to %s", p.Range.From, p.Range.To)
	case int(to.Sub(from).Hours()/24)+1 > MaxRangeDays:
		fail("range: covers more than %d days", MaxRangeDays)
	}
	if p.Days == nil {
		fail("days: must be a list, not null")
	}
	sources := map[string]bool{}
	if v1 {
		if p.Sources != nil {
			fail("sources: not part of format 1")
		}
		if len(p.Days) > MaxDaysPerUpload {
			fail("days: %d entries, at most %d per upload", len(p.Days), MaxDaysPerUpload)
		}
		sources[SourceClaude] = true
	} else {
		if len(p.Sources) == 0 || len(p.Sources) > MaxSources {
			fail("sources: %d entries, must be 1-%d", len(p.Sources), MaxSources)
		}
		for i, src := range p.Sources {
			if !sourceRe.MatchString(src) {
				fail("sources[%d]: invalid %q", i, src)
			}
			if sources[src] {
				fail("sources[%d]: duplicate %q", i, src)
			}
			sources[src] = true
		}
		if len(p.Days) > MaxEntriesPerUpload {
			fail("days: %d entries, at most %d per upload", len(p.Days), MaxEntriesPerUpload)
		}
	}

	seenDays := make(map[string]bool, len(p.Days))
	for i, d := range p.Days {
		if _, err := parseDate(d.Date); err != nil {
			fail("days[%d].date: invalid %q", i, d.Date)
		} else if fromErr == nil && toErr == nil && (d.Date < p.Range.From || d.Date > p.Range.To) {
			fail("days[%d].date: %s is outside range %s..%s", i, d.Date, p.Range.From, p.Range.To)
		}
		if !sources[d.Source] {
			fail("days[%d].source: %q is not one of the upload's sources", i, d.Source)
		}
		key := d.Source + "/" + d.Date
		if seenDays[key] {
			fail("days[%d]: duplicate %s", i, key)
		}
		seenDays[key] = true

		if d.Models == nil {
			fail("days[%d].models: must be a list, not null", i)
		}
		if len(d.Models) > MaxModelsPerDay {
			fail("days[%d].models: %d entries, at most %d", i, len(d.Models), MaxModelsPerDay)
		}
		seenModels := make(map[string]bool, len(d.Models))
		for j, m := range d.Models {
			at := fmt.Sprintf("days[%d].models[%d]", i, j)
			if !modelRe.MatchString(m.Model) {
				fail("%s.model: invalid %q", at, m.Model)
			}
			if seenModels[m.Model] {
				fail("%s.model: duplicate %q", at, m.Model)
			}
			seenModels[m.Model] = true
			for name, v := range map[string]int64{
				"input_tokens":          m.InputTokens,
				"output_tokens":         m.OutputTokens,
				"cache_creation_tokens": m.CacheCreationTokens,
				"cache_read_tokens":     m.CacheReadTokens,
			} {
				if v < 0 || v > maxTokens {
					fail("%s.%s: out of range (%d)", at, name, v)
				}
			}
			if math.IsNaN(m.CostUSD) || m.CostUSD < 0 || m.CostUSD > maxCostUSD {
				fail("%s.cost_usd: out of range (%v)", at, m.CostUSD)
			}
			if m.Priced != nil {
				if p.SchemaVersion < SchemaV3 {
					fail("%s.priced: not part of format %d", at, p.SchemaVersion)
				}
				for name, v := range map[string]float64{
					"input": m.Priced.Input, "output": m.Priced.Output,
					"cache_write": m.Priced.CacheWrite, "cache_read": m.Priced.CacheRead,
				} {
					if math.IsNaN(v) || v < 0 || v > maxPriced {
						fail("%s.priced.%s: out of range (%v)", at, name, v)
					}
				}
			}
		}
	}
	return errors.Join(errs...)
}

// parseDate accepts exactly YYYY-MM-DD with a real calendar date.
func parseDate(s string) (time.Time, error) {
	if !dateRe.MatchString(s) {
		return time.Time{}, fmt.Errorf("not YYYY-MM-DD: %q", s)
	}
	return time.Parse(time.DateOnly, s)
}
