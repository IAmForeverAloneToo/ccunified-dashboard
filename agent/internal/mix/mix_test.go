package mix

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path string, lines ...any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		data, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// assistant is a Claude Code transcript line with usage, as Claude Code writes it.
func assistant(ts, id, req, model string, usage map[string]any) map[string]any {
	return map[string]any{
		"type": "assistant", "timestamp": ts, "requestId": req, "sessionId": "s1", "version": "2.1.300",
		"message": map[string]any{"id": id, "model": model, "role": "assistant", "usage": usage},
	}
}

func usage(in, out, write5m, write1h, read int64, extra map[string]any) map[string]any {
	u := map[string]any{
		"input_tokens": in, "output_tokens": out, "cache_read_input_tokens": read,
		"cache_creation_input_tokens": write5m + write1h,
		"cache_creation":              map[string]any{"ephemeral_5m_input_tokens": write5m, "ephemeral_1h_input_tokens": write1h},
		"service_tier":                "standard", "speed": "standard", "inference_geo": "global",
	}
	for k, v := range extra {
		u[k] = v
	}
	return u
}

func TestClaudeCode(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, ".claude", "projects", "-work")
	write(t, filepath.Join(project, "s1.jsonl"),
		map[string]any{"type": "user", "timestamp": "2026-12-03T10:00:00Z", "message": map[string]any{"role": "user", "content": "hi"}},
		// Streamed: the same response three times, growing; the largest counts once.
		assistant("2026-12-03T10:00:01Z", "msg_1", "req_1", "claude-opus-5-5", usage(3, 1, 1000, 4000, 50000, nil)),
		assistant("2026-12-03T10:00:02Z", "msg_1", "req_1", "claude-opus-5-5", usage(3, 40, 1000, 4000, 50000, nil)),
		assistant("2026-12-03T10:00:03Z", "msg_1", "req_1", "claude-opus-5-5", usage(3, 400, 1000, 4000, 50000, nil)),
		// Fast mode and US-only inference.
		assistant("2026-12-03T11:00:00Z", "msg_2", "req_2", "claude-opus-5-5", usage(5, 100, 2000, 0, 60000, map[string]any{"speed": "fast", "inference_geo": "us"})),
		// A prompt over 200K tokens (cache reads count).
		assistant("2026-12-03T12:00:00Z", "msg_3", "req_3", "claude-opus-5-5", usage(10, 200, 0, 1000, 250000, nil)),
		// Claude Code's own entries without tokens or model are skipped.
		assistant("2026-12-03T12:00:01Z", "msg_4", "req_4", "<synthetic>", usage(0, 0, 0, 0, 0, nil)),
		// Before Since (in the time zone: 2026-12-02 in Toronto).
		assistant("2026-12-03T03:00:00Z", "msg_5", "req_5", "claude-opus-5-5", usage(1, 1, 0, 0, 0, nil)),
		"not json",
	)
	// A subagent's transcript, and an older log without the cache-write split.
	write(t, filepath.Join(project, "s1", "subagents", "agent-a.jsonl"),
		assistant("2026-12-03T13:00:00Z", "msg_6", "req_6", "claude-haiku-5-5", map[string]any{
			"input_tokens": 7, "output_tokens": 70, "cache_creation_input_tokens": 700, "cache_read_input_tokens": 7000,
		}),
	)
	got, err := Read(Options{Timezone: "America/Toronto", Since: "2026-12-03", Sizes: []int64{100_000, 200_000}, Getenv: env(map[string]string{"HOME": home})})
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Day: "2026-12-03", Source: "claude", Model: "claude-haiku-5-5", Tokens: Tokens{Input: 7, Output: 70, Write5m: 700, Read: 7000}},
		{Day: "2026-12-03", Source: "claude", Model: "claude-opus-5-5", Tokens: Tokens{Input: 3, Output: 400, Write5m: 1000, Write1h: 4000, Read: 50000}},
		{Day: "2026-12-03", Source: "claude", Model: "claude-opus-5-5", Class: Class{Fast: true, US: true}, Tokens: Tokens{Input: 5, Output: 100, Write5m: 2000, Read: 60000}},
		{Day: "2026-12-03", Source: "claude", Model: "claude-opus-5-5", Class: Class{Size: 2}, Tokens: Tokens{Input: 10, Output: 200, Write1h: 1000, Read: 250000}},
	}
	if !reflect.DeepEqual(got.Entries, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got.Entries, want)
	}
	if !reflect.DeepEqual(got.Sizes, []int64{100_000, 200_000}) {
		t.Errorf("sizes: %v", got.Sizes)
	}
}

func TestClaudeConfigDir(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, ".claude", "projects", "p", "a.jsonl"),
		assistant("2026-12-03T10:00:00Z", "msg_1", "req_1", "claude-opus-5-5", usage(1, 1, 0, 0, 0, nil)))
	write(t, filepath.Join(other, "projects", "p", "b.jsonl"),
		assistant("2026-12-03T10:00:00Z", "msg_2", "req_2", "claude-sonnet-5-5", usage(2, 2, 0, 0, 0, nil)))
	// CLAUDE_CONFIG_DIR replaces the default folders, as in ccusage.
	got, err := Read(Options{Timezone: "UTC", Getenv: env(map[string]string{"HOME": home, "CLAUDE_CONFIG_DIR": other})})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].Model != "claude-sonnet-5-5" {
		t.Errorf("got %+v", got.Entries)
	}
}

func codexEvent(ts, kind string, payload map[string]any) map[string]any {
	payload["type"] = kind
	return map[string]any{"timestamp": ts, "type": "event_msg", "payload": payload}
}

func tokenCount(ts string, total, last map[string]any) map[string]any {
	info := map[string]any{"model_context_window": 400000}
	if total != nil {
		info["total_token_usage"] = total
	}
	if last != nil {
		info["last_token_usage"] = last
	}
	return codexEvent(ts, "token_count", map[string]any{"info": info})
}

func cu(in, cached, out int64) map[string]any {
	return map[string]any{"input_tokens": in, "cached_input_tokens": cached, "output_tokens": out, "reasoning_output_tokens": out / 2, "total_tokens": in + out}
}

func TestCodex(t *testing.T) {
	home := t.TempDir()
	codex := filepath.Join(home, "codex")
	write(t, filepath.Join(codex, "sessions", "2026", "12", "03", "rollout-a.jsonl"),
		map[string]any{"timestamp": "2026-12-03T10:00:00Z", "type": "session_meta", "payload": map[string]any{"id": "a"}},
		map[string]any{"timestamp": "2026-12-03T10:00:00Z", "type": "turn_context", "payload": map[string]any{"model": "gpt-5.5"}},
		tokenCount("2026-12-03T10:01:00Z", cu(1000, 800, 50), cu(1000, 800, 50)),
		// The same totals again: a repeat, not counted.
		tokenCount("2026-12-03T10:01:01Z", cu(1000, 800, 50), cu(1000, 800, 50)),
		// Fast mode from here on.
		codexEvent("2026-12-03T10:02:00Z", "thread_settings_applied", map[string]any{"thread_settings": map[string]any{"service_tier": "priority"}}),
		tokenCount("2026-12-03T10:03:00Z", cu(3000, 2400, 150), cu(2000, 1600, 100)),
		codexEvent("2026-12-03T10:04:00Z", "thread_settings_applied", map[string]any{"thread_settings": map[string]any{"service_tier": "default"}}),
		// Over 272K tokens; with no last usage, the difference in the totals counts.
		tokenCount("2026-12-03T10:05:00Z", cu(303000, 252400, 4150), nil),
		// Rate-limit-only snapshots carry no usage.
		codexEvent("2026-12-03T10:06:00Z", "token_count", map[string]any{"info": nil}),
	)
	// An archived session whose turns name no model: ccusage calls them gpt-5.
	write(t, filepath.Join(codex, "archived_sessions", "rollout-b.jsonl"),
		tokenCount("2026-12-03T11:00:00Z", cu(500, 0, 5), cu(500, 0, 5)),
	)
	got, err := Read(Options{Timezone: "UTC", Sizes: []int64{272_000}, Getenv: env(map[string]string{"HOME": home, "CODEX_HOME": codex})})
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Day: "2026-12-03", Source: "codex", Model: "gpt-5", Tokens: Tokens{Input: 500, Output: 5}},
		{Day: "2026-12-03", Source: "codex", Model: "gpt-5.5", Tokens: Tokens{Input: 200, Output: 50, Read: 800}},
		{Day: "2026-12-03", Source: "codex", Model: "gpt-5.5", Class: Class{Fast: true}, Tokens: Tokens{Input: 400, Output: 100, Read: 1600}},
		{Day: "2026-12-03", Source: "codex", Model: "gpt-5.5", Class: Class{Size: 1}, Tokens: Tokens{Input: 50000, Output: 4000, Read: 250000}},
	}
	if !reflect.DeepEqual(got.Entries, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got.Entries, want)
	}
}

func TestOldFilesAreSkippedWithSince(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".claude", "projects", "p", "old.jsonl")
	write(t, path, assistant("2026-12-03T10:00:00Z", "msg_1", "req_1", "claude-opus-5-5", usage(1, 1, 0, 0, 0, nil)))
	old := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	got, err := Read(Options{Timezone: "UTC", Since: "2026-12-01", Getenv: env(map[string]string{"HOME": home})})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 0 {
		t.Errorf("a file last written before Since was read: %+v", got.Entries)
	}
}

func TestNoLogs(t *testing.T) {
	got, err := Read(Options{Timezone: "UTC", Getenv: env(map[string]string{"HOME": t.TempDir()})})
	if err != nil || got.Entries == nil || len(got.Entries) != 0 {
		t.Errorf("got %+v, %v", got, err)
	}
}
