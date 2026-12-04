// Package mix reads Claude Code's and Codex's logs for what ccusage's daily
// report leaves out: how each day's tokens split by the way they are billed.
// Fast mode, prompts over a size, 1-hour cache writes and US-only inference
// cost more than a day's token counts at base prices say; with the split,
// the dashboard's own prices can include those surcharges.
//
// It finds the logs as ccusage does, and counts each request as ccusage does
// (Claude Code: one per message and request id, the largest copy; Codex: each
// token_count's last usage). The token counts themselves still come from
// ccusage: the split is only used as proportions of them.
package mix

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Options say what to read.
type Options struct {
	// Timezone groups requests into days (IANA name).
	Timezone string
	// Since skips days before it (YYYY-MM-DD); empty reads all history.
	Since string
	// Sizes are prompt sizes, smallest first: each request is classed by how
	// many of them its prompt was over (see Class.Size).
	Sizes []int64
	// Getenv finds the logs (HOME, CLAUDE_CONFIG_DIR, CODEX_HOME, …); os.Getenv if nil.
	Getenv func(string) string
}

// Class is the way a request was billed.
type Class struct {
	Fast bool `json:"fast,omitempty"`
	US   bool `json:"us,omitempty"`
	// Size is how many of Report.Sizes the prompt (input, cache reads and
	// cache writes) was larger than.
	Size int `json:"size,omitempty"`
}

// Tokens are a class's tokens, cache writes split by how long they last.
type Tokens struct {
	Input   int64 `json:"input"`
	Output  int64 `json:"output"`
	Write5m int64 `json:"write_5m"`
	Write1h int64 `json:"write_1h"`
	Read    int64 `json:"read"`
}

func (t *Tokens) add(o Tokens) {
	t.Input += o.Input
	t.Output += o.Output
	t.Write5m += o.Write5m
	t.Write1h += o.Write1h
	t.Read += o.Read
}

// Entry is one day's tokens of one model and tool, billed one way.
type Entry struct {
	Day    string `json:"day"`
	Source string `json:"source"`
	Model  string `json:"model"`
	Class
	Tokens
}

// Report is what Read found.
type Report struct {
	Sizes   []int64 `json:"sizes"`
	Entries []Entry `json:"entries"`
}

type key struct {
	day, source, model string
	class              Class
}

type reader struct {
	loc   *time.Location
	since string
	sizes []int64
	out   map[key]*Tokens
}

// Read reads the logs. A missing or unreadable log is skipped: the split
// is a refinement, and the token counts never depend on it.
func Read(opts Options) (*Report, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	loc, err := time.LoadLocation(opts.Timezone)
	if err != nil {
		return nil, err
	}
	sizes := append([]int64(nil), opts.Sizes...)
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] < sizes[j] })
	r := &reader{loc: loc, since: opts.Since, sizes: sizes, out: map[key]*Tokens{}}
	r.claude(claudeDirs(getenv))
	for _, dir := range codexDirs(getenv) {
		r.files(dir, r.codexFile)
	}
	report := &Report{Sizes: sizes, Entries: []Entry{}}
	for k, t := range r.out {
		report.Entries = append(report.Entries, Entry{Day: k.day, Source: k.source, Model: k.model, Class: k.class, Tokens: *t})
	}
	sort.Slice(report.Entries, func(i, j int) bool {
		a, b := report.Entries[i], report.Entries[j]
		if a.Day != b.Day || a.Source != b.Source || a.Model != b.Model {
			return a.Day+"\x00"+a.Source+"\x00"+a.Model < b.Day+"\x00"+b.Source+"\x00"+b.Model
		}
		return classOrder(a.Class) < classOrder(b.Class)
	})
	return report, nil
}

func classOrder(c Class) int {
	n := c.Size * 4
	if c.Fast {
		n += 2
	}
	if c.US {
		n++
	}
	return n
}

func (r *reader) add(day, source, model string, c Class, t Tokens) {
	if r.since != "" && day < r.since {
		return
	}
	k := key{day, source, model, c}
	if r.out[k] == nil {
		r.out[k] = &Tokens{}
	}
	r.out[k].add(t)
}

// size classes a prompt of n tokens.
func (r *reader) size(n int64) int {
	c := 0
	for _, s := range r.sizes {
		if n > s {
			c++
		}
	}
	return c
}

func (r *reader) day(timestamp string) (string, bool) {
	t, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return "", false
	}
	return t.In(r.loc).Format(time.DateOnly), true
}

// files calls read for each regular *.jsonl file under dir that may hold
// days from Since on (links are not followed, as ccusage doesn't).
func (r *reader) files(dir string, read func(path string, f io.Reader)) {
	var since time.Time
	if r.since != "" {
		if t, err := time.ParseInLocation(time.DateOnly, r.since, r.loc); err == nil {
			since = t.AddDate(0, 0, -1)
		}
	}
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		if !since.IsZero() {
			if info, err := d.Info(); err != nil || info.ModTime().Before(since) {
				return nil
			}
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		read(path, f)
		return nil
	})
}

// lines calls each for every line of f, however long.
func lines(f io.Reader, each func(line []byte)) {
	br := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			each(line)
		}
		if err != nil {
			return
		}
	}
}

func home(getenv func(string) string) string {
	if h := getenv("HOME"); h != "" {
		return h
	}
	return getenv("USERPROFILE")
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// splitList splits a comma-separated list of folders, as ccusage does.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---- Claude Code ----

// claudeDirs are the projects folders ccusage reads: CLAUDE_CONFIG_DIR's
// (config folders or projects folders themselves), or else
// $XDG_CONFIG_HOME/claude (~/.config/claude) and ~/.claude.
func claudeDirs(getenv func(string) string) []string {
	var out []string
	if v := getenv("CLAUDE_CONFIG_DIR"); strings.TrimSpace(v) != "" {
		for _, p := range splitList(v) {
			if isDir(filepath.Join(p, "projects")) {
				out = append(out, filepath.Join(p, "projects"))
			} else if filepath.Base(p) == "projects" && isDir(p) {
				out = append(out, p)
			}
		}
		return out
	}
	h := home(getenv)
	xdg := getenv("XDG_CONFIG_HOME")
	if xdg == "" && h != "" {
		xdg = filepath.Join(h, ".config")
	}
	for _, base := range []string{filepath.Join(xdg, "claude"), filepath.Join(h, ".claude")} {
		if (xdg != "" || h != "") && isDir(filepath.Join(base, "projects")) {
			out = append(out, filepath.Join(base, "projects"))
		}
	}
	return out
}

type claudeLine struct {
	Timestamp string `json:"timestamp"`
	RequestID string `json:"requestId"`
	SessionID string `json:"sessionId"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			Split         *struct {
				Write5m int64 `json:"ephemeral_5m_input_tokens"`
				Write1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			Speed string `json:"speed"`
			Geo   string `json:"inference_geo"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeRequest struct {
	day, model string
	class      Class
	tokens     Tokens
}

func (t Tokens) total() int64 { return t.Input + t.Output + t.Write5m + t.Write1h + t.Read }

// claude reads Claude Code's transcripts, subagents' included. A response
// is written several times while it streams; like ccusage, the largest copy
// of each (message id, request id) counts.
func (r *reader) claude(dirs []string) {
	requests := map[[2]string]claudeRequest{}
	var anonymous []claudeRequest
	marker := []byte(`"usage"`)
	for _, dir := range dirs {
		r.files(dir, func(path string, f io.Reader) {
			lines(f, func(line []byte) {
				if !bytes.Contains(line, marker) {
					return
				}
				var l claudeLine
				if json.Unmarshal(line, &l) != nil || l.Message.Usage == nil {
					return
				}
				u := l.Message.Usage
				model := strings.TrimSpace(l.Message.Model)
				day, ok := r.day(l.Timestamp)
				if !ok || model == "" || model == "<synthetic>" {
					return
				}
				t := Tokens{Input: u.Input, Output: u.Output, Write5m: u.CacheCreation, Read: u.CacheRead}
				if u.Split != nil {
					t.Write5m, t.Write1h = u.Split.Write5m, u.Split.Write1h
				}
				if t.Input < 0 || t.Output < 0 || t.Write5m < 0 || t.Write1h < 0 || t.Read < 0 {
					return
				}
				req := claudeRequest{day: day, model: model, tokens: t, class: Class{
					Fast: u.Speed == "fast",
					US:   u.Geo == "us",
					Size: r.size(t.Input + t.Write5m + t.Write1h + t.Read),
				}}
				if l.Message.ID == "" {
					anonymous = append(anonymous, req)
					return
				}
				id := [2]string{l.Message.ID, l.RequestID}
				if l.RequestID == "" {
					id[1] = "session:" + l.SessionID
				}
				if old, seen := requests[id]; !seen || t.total() > old.tokens.total() {
					requests[id] = req
				}
			})
		})
	}
	for _, req := range requests {
		r.add(req.day, "claude", req.model, req.class, req.tokens)
	}
	for _, req := range anonymous {
		r.add(req.day, "claude", req.model, req.class, req.tokens)
	}
}

// ---- Codex ----

// codexDirs are the folders ccusage reads Codex's sessions from: each of
// CODEX_HOME's (or ~/.codex) sessions and archived_sessions, or the folder
// itself when it has neither.
func codexDirs(getenv func(string) string) []string {
	homes := splitList(getenv("CODEX_HOME"))
	if len(homes) == 0 {
		if h := home(getenv); h != "" {
			homes = []string{filepath.Join(h, ".codex")}
		}
	}
	var out []string
	for _, h := range homes {
		var found []string
		for _, sub := range []string{"sessions", "archived_sessions"} {
			if isDir(filepath.Join(h, sub)) {
				found = append(found, filepath.Join(h, sub))
			}
		}
		if len(found) == 0 && isDir(h) {
			found = []string{h}
		}
		out = append(out, found...)
	}
	return out
}

type codexUsage struct {
	Input         int64 `json:"input_tokens"`
	Cached        int64 `json:"cached_input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheWrite    int64 `json:"cache_write_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	Output        int64 `json:"output_tokens"`
	Total         int64 `json:"total_tokens"`
}

type codexLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type      string `json:"type"`
		Model     string `json:"model"`
		ModelName string `json:"model_name"`
		Settings  struct {
			ServiceTier *string `json:"service_tier"`
		} `json:"thread_settings"`
		Info *struct {
			Model string      `json:"model"`
			Total *codexUsage `json:"total_token_usage"`
			Last  *codexUsage `json:"last_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

// codexFallbackModel is the model ccusage gives turns that name none.
const codexFallbackModel = "gpt-5"

// codexFile reads one Codex session: its model and service tier as they
// change, and each token_count's last usage. A token_count whose running
// total didn't move repeats the one before and isn't counted again.
func (r *reader) codexFile(_ string, f io.Reader) {
	model, fast := "", false
	var prev *codexUsage
	lines(f, func(line []byte) {
		var l codexLine
		if json.Unmarshal(line, &l) != nil {
			return
		}
		p := l.Payload
		switch {
		case l.Type == "turn_context":
			if m := cmpOr(p.Model, p.ModelName); m != "" {
				model = m
			}
		case l.Type == "event_msg" && p.Type == "thread_settings_applied" && p.Settings.ServiceTier != nil:
			tier := strings.ToLower(*p.Settings.ServiceTier)
			fast = tier == "fast" || tier == "priority"
		case l.Type == "event_msg" && p.Type == "token_count" && p.Info != nil:
			info := p.Info
			if info.Model != "" {
				model = info.Model
			}
			if info.Total != nil && prev != nil && *info.Total == *prev {
				return
			}
			u := info.Last
			if u == nil && info.Total != nil {
				d := *info.Total
				if prev != nil {
					d = codexUsage{
						Input: d.Input - prev.Input, Cached: d.Cached - prev.Cached, CacheRead: d.CacheRead - prev.CacheRead,
						CacheWrite: d.CacheWrite - prev.CacheWrite, CacheCreation: d.CacheCreation - prev.CacheCreation,
						Output: d.Output - prev.Output,
					}
				}
				u = &d
			}
			if info.Total != nil {
				total := *info.Total
				prev = &total
			}
			day, ok := r.day(l.Timestamp)
			if u == nil || !ok {
				return
			}
			cached := max(u.Cached, u.CacheRead)
			write := max(u.CacheWrite, u.CacheCreation)
			t := Tokens{
				Input:   max(u.Input-cached-write, 0),
				Output:  max(u.Output, 0),
				Write5m: max(write, 0),
				Read:    max(min(cached, u.Input), 0),
			}
			if t.total() == 0 {
				return
			}
			m := model
			if m == "" {
				m = codexFallbackModel
			}
			r.add(day, "codex", m, Class{Fast: fast, Size: r.size(max(u.Input, 0))}, t)
		}
	})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
