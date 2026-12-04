package cli

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/ccusage"
	"github.com/IAmForeverAloneToo/ccunified-dashboard/agent/internal/mix"
)

// internal-mix reads this account's logs for how its tokens were billed and
// prints them as JSON. A system-wide sync runs it as each account, so it
// reads only what the account may read (see ccusage.Runner.Mix).
func init() {
	register(&Command{
		Name:    ccusage.MixCommand,
		Summary: "Read this account's logs for how its tokens were billed (used by sync)",
		Usage:   "ccunified " + ccusage.MixCommand + " --timezone ZONE [--since YYYY-MM-DD] [--sizes N,N]",
		Hidden:  true,
		Run:     runMix,
	})
}

func runMix(_ context.Context, env *Env, args []string) error {
	fs := newFlags(ccusage.MixCommand, env)
	tz := fs.String("timezone", "", "IANA time zone the days are in")
	since := fs.String("since", "", "first day to read (YYYY-MM-DD)")
	sizesFlag := fs.String("sizes", "", "prompt sizes to class requests by, comma-separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *tz == "" || fs.NArg() > 0 {
		return &UsageError{Msg: "needs --timezone and no other arguments"}
	}
	var sizes []int64
	for _, s := range strings.Split(*sizesFlag, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			return &UsageError{Msg: "--sizes must be positive whole numbers"}
		}
		sizes = append(sizes, n)
	}
	report, err := mix.Read(mix.Options{Timezone: *tz, Since: *since, Sizes: sizes})
	if err != nil {
		return err
	}
	return json.NewEncoder(env.Stdout).Encode(report)
}
