package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/proxy"
)

// Receipt is the structured proof and cost summary saved to receipt.json at
// the end of every run (FEATURES P3).
type Receipt struct {
	RunID         string             `json:"run_id"`
	Task          string             `json:"task"`
	Repo          string             `json:"repo"`
	Base          string             `json:"base"`
	Branch        string             `json:"branch,omitempty"`
	PRURL         string             `json:"pr_url,omitempty"`
	Provider      string             `json:"provider"`
	StartedAt     time.Time          `json:"started_at"`
	DurationSec   float64            `json:"duration_seconds"`
	StageSec      map[string]float64 `json:"stage_seconds,omitempty"`
	InitialPassed int                `json:"initial_passed"`
	Passed        int                `json:"passed"`
	Total         int                `json:"total"`
	RepairRounds  int                `json:"repair_rounds,omitempty"`
	ResolvedConfl int                `json:"resolved_conflicts,omitempty"`
	Cards         []CardReceipt      `json:"cards"`
	InputTokens   int64              `json:"input_tokens,omitempty"`
	OutputTokens  int64              `json:"output_tokens,omitempty"`
	EstimatedUSD  float64            `json:"estimated_usd,omitempty"`
	SecretStatus  string             `json:"secret_status"`
	Review        *Review            `json:"review,omitempty"` // nil with --no-review
	Notes         []Note             `json:"notes,omitempty"`  // between the agents of a seam
	Screenshots   []Screenshot       `json:"screenshots,omitempty"`
	NoScreenshots string             `json:"no_screenshots,omitempty"` // why some or all are missing
}

// Screenshot is one picture of a page of the joined work, in the run's folder.
type Screenshot struct {
	URL     string `json:"url"`
	Size    string `json:"size"` // "phone" or "desktop"
	File    string `json:"file"` // "shots/1-phone.png"
	cropped bool   // it shows only the top of the page
}

// CardReceipt records runtime, model, timing and usage for one piece.
type CardReceipt struct {
	ID               string  `json:"id"`
	Title            string  `json:"title"`
	Complexity       string  `json:"complexity,omitempty"`
	Agent            string  `json:"agent"`
	Model            string  `json:"model,omitempty"`
	State            string  `json:"state"`
	Joined           bool    `json:"joined"`
	Repaired         bool    `json:"repaired,omitempty"`
	Browser          bool    `json:"browser,omitempty"` // it had a working browser
	Files            int     `json:"files"`
	DurationSec      float64 `json:"duration_seconds"`
	Requests         int     `json:"requests,omitempty"`
	InputTokens      int64   `json:"input_tokens,omitempty"`
	OutputTokens     int64   `json:"output_tokens,omitempty"`
	CacheReadTokens  int64   `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64   `json:"cache_write_tokens,omitempty"`
	Turns            int     `json:"turns,omitempty"`
	ToolCalls        int     `json:"tool_calls,omitempty"`
	ToolFailures     int     `json:"tool_failures,omitempty"`
	UsageKnown       bool    `json:"usage_known,omitempty"`
	EstimatedUSD     float64 `json:"estimated_usd,omitempty"`
}

// CostEstimate is the pre-approval price tag shown before any worker starts (FEATURES P4).
type CostEstimate struct {
	MinUSD float64
	MaxUSD float64
	Models []string
}

// modelRates are API prices in USD per million input and output tokens, as
// published in December 2026. The first name found in "model agent" wins. For
// estimates only: nothing is billed from here.
var modelRates = []struct {
	name    string
	in, out float64
}{
	{"fable", 8, 40}, {"opus", 4, 20}, {"sonnet", 2, 10}, {"haiku", 0.5, 2.5},
	{"flash", 0.15, 0.6}, {"gemini", 1.25, 10}, {"codex", 2.5, 10}, {"gpt", 2.5, 10},
	{"qwen", 0.3, 1.2}, {"deepseek", 0.3, 1.2}, {"llama", 0.3, 1.2}, {"kimi", 0.3, 1.2}, {"mistral", 0.3, 1.2},
	{"claude", 2, 10}, {"opencode", 0.4, 1.5}, {"", 2, 8},
}

// costForTokens estimates what a card's tokens cost at API prices.
func costForTokens(agent, model string, inTok, outTok int64) float64 {
	name := strings.ToLower(model + " " + agent)
	for _, r := range modelRates {
		if strings.Contains(name, r.name) {
			return (float64(inTok)*r.in + float64(outTok)*r.out) / 1e6
		}
	}
	return 0
}

// EstimatePlanCost computes a pre-approval price tag based on card count,
// complexity tiers, and routed models (FEATURES P4).
func EstimatePlanCost(p *Plan, router Router, def Route) CostEstimate {
	seen := map[string]bool{}
	var est CostEstimate
	for i, c := range p.Cards {
		rt := router.For(i, c, def)
		label := rt.String()
		if !seen[label] {
			seen[label] = true
			est.Models = append(est.Models, label)
		}
		// Typical single-card token budgets by complexity tier.
		var minIn, minOut, maxIn, maxOut int64
		switch strings.ToLower(c.Complexity) {
		case "low":
			minIn, minOut, maxIn, maxOut = 15_000, 2_000, 45_000, 6_000
		case "high":
			minIn, minOut, maxIn, maxOut = 45_000, 6_000, 150_000, 20_000
		default: // medium
			minIn, minOut, maxIn, maxOut = 25_000, 3_500, 85_000, 12_000
		}
		est.MinUSD += costForTokens(rt.Agent, rt.Model, minIn, minOut)
		est.MaxUSD += costForTokens(rt.Agent, rt.Model, maxIn, maxOut)
	}
	return est
}

// Format returns a short one-line price tag for the approval screen.
func (e CostEstimate) Format(nCards int) string {
	return fmt.Sprintf("%d %s (%s) · est. $%.2f–$%.2f API (or included in subscription)", nCards, plural(nCards, "piece", "pieces"), strings.Join(e.Models, ", "), e.MinUSD, e.MaxUSD)
}

func (r *runner) buildReceipt(plan *Plan, cards []*cardRun, res *Result, initialPassed int, usage map[string]proxy.CardUsage) *Receipt {
	rec := &Receipt{
		RunID:         r.id,
		Task:          plan.Task,
		Repo:          r.root,
		Base:          r.base,
		Branch:        res.Branch,
		PRURL:         res.PRURL,
		Provider:      r.o.Provider.Name(),
		StartedAt:     r.start.UTC(),
		DurationSec:   time.Since(r.start).Round(100 * time.Millisecond).Seconds(),
		StageSec:      r.stages, // shared: the pull request's time still comes
		InitialPassed: initialPassed,
		Passed:        res.Passed,
		Total:         res.Total,
		RepairRounds:  res.Repairs,
		ResolvedConfl: r.resolvedConflicts,
		Review:        res.Review,
		Notes:         r.notes.list(),
		Screenshots:   res.Screenshots,
		NoScreenshots: res.NoScreenshots,
	}
	switch {
	case !res.Scanned:
		rec.SecretStatus = "skipped (local)"
	case len(res.Secrets) > 0:
		rec.SecretStatus = fmt.Sprintf("leaks (%d)", len(res.Secrets))
	case len(res.ScanWarnings) > 0:
		rec.SecretStatus = fmt.Sprintf("incomplete (%d unscanned)", len(res.ScanWarnings))
	default:
		rec.SecretStatus = "clean"
	}
	for _, cr := range cards {
		cr.mu.Lock()
		took := 0.0
		if !cr.ended.IsZero() && !cr.started.IsZero() {
			took = cr.ended.Sub(cr.started).Round(100 * time.Millisecond).Seconds()
		}
		crec := CardReceipt{
			ID:          cr.card.ID,
			Title:       cr.card.Title,
			Complexity:  cr.card.Complexity,
			Agent:       cr.route.Agent,
			Model:       cr.route.Model,
			State:       cr.state,
			Joined:      cr.joined,
			Repaired:    cr.repaired,
			Browser:     cr.browser,
			Files:       len(cr.files),
			DurationSec: took,
		}
		au := cr.usage
		cr.mu.Unlock()
		if u, ok := usage[cr.card.ID]; ok {
			crec.Requests = u.Requests
			crec.InputTokens = u.InputTokens
			crec.OutputTokens = u.OutputTokens
			crec.UsageKnown = true
			if u.Model != "" {
				crec.Model = u.Model
			}
			// Cached input costs a tenth of fresh input, or less.
			crec.EstimatedUSD = costForTokens(crec.Agent, crec.Model, u.InputTokens-u.CachedTokens+u.CachedTokens/10, u.OutputTokens)
			if au.UsageKnown {
				crec.Turns = au.Turns
				crec.ToolCalls = au.ToolCalls
				crec.ToolFailures = au.ToolFailures
			}
			rec.InputTokens += u.InputTokens
			rec.OutputTokens += u.OutputTokens
			rec.EstimatedUSD += crec.EstimatedUSD
		} else if au.UsageKnown {
			crec.InputTokens = int64(au.Input)
			crec.OutputTokens = int64(au.Output)
			crec.CacheReadTokens = int64(au.CacheRead)
			crec.CacheWriteTokens = int64(au.CacheWrite)
			crec.Turns = au.Turns
			crec.ToolCalls = au.ToolCalls
			crec.ToolFailures = au.ToolFailures
			crec.UsageKnown = true
			if au.CostUSD > 0 {
				crec.EstimatedUSD = au.CostUSD
			} else {
				crec.EstimatedUSD = costForTokens(crec.Agent, crec.Model, crec.InputTokens+crec.CacheReadTokens/10+crec.CacheWriteTokens, crec.OutputTokens)
			}
			rec.InputTokens += crec.InputTokens
			rec.OutputTokens += crec.OutputTokens
			rec.EstimatedUSD += crec.EstimatedUSD
		}
		rec.Cards = append(rec.Cards, crec)
	}
	return rec
}
