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
}

// CardReceipt records runtime, model, timing and usage for one piece.
type CardReceipt struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Complexity   string  `json:"complexity,omitempty"`
	Agent        string  `json:"agent"`
	Model        string  `json:"model,omitempty"`
	State        string  `json:"state"`
	Joined       bool    `json:"joined"`
	Repaired     bool    `json:"repaired,omitempty"`
	Files        int     `json:"files"`
	DurationSec  float64 `json:"duration_seconds"`
	Requests     int     `json:"requests,omitempty"`
	InputTokens  int64   `json:"input_tokens,omitempty"`
	OutputTokens int64   `json:"output_tokens,omitempty"`
	EstimatedUSD float64 `json:"estimated_usd,omitempty"`
}

// CostEstimate is the pre-approval price tag shown before any worker starts (FEATURES P4).
type CostEstimate struct {
	MinUSD float64
	MaxUSD float64
	Models []string
}

// modelRate holds approximate USD per 1M input / output tokens for receipts
// and pre-approval estimates. Never used for billing; purely visibility.
type modelRate struct {
	inPerM  float64
	outPerM float64
}

func rateForModel(agent, model string) modelRate {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "opus"):
		return modelRate{inPerM: 15.0, outPerM: 75.0}
	case strings.Contains(m, "haiku"):
		return modelRate{inPerM: 0.80, outPerM: 4.0}
	case strings.Contains(m, "sonnet"):
		return modelRate{inPerM: 3.0, outPerM: 15.0}
	case strings.Contains(m, "flash"):
		return modelRate{inPerM: 0.15, outPerM: 0.60}
	case strings.Contains(m, "gemini"):
		return modelRate{inPerM: 1.25, outPerM: 10.0}
	case strings.Contains(m, "codex") || strings.Contains(m, "gpt"):
		return modelRate{inPerM: 2.50, outPerM: 10.0}
	case strings.Contains(m, "qwen") || strings.Contains(m, "deepseek") || strings.Contains(m, "llama") || strings.Contains(m, "kimi") || strings.Contains(m, "mistral"):
		return modelRate{inPerM: 0.30, outPerM: 1.20}
	}
	switch strings.ToLower(agent) {
	case "claude":
		return modelRate{inPerM: 3.0, outPerM: 15.0}
	case "codex":
		return modelRate{inPerM: 2.50, outPerM: 10.0}
	case "opencode", "kimi", "mistral":
		return modelRate{inPerM: 0.40, outPerM: 1.50}
	default:
		return modelRate{inPerM: 2.0, outPerM: 8.0}
	}
}

func costForTokens(agent, model string, inTok, outTok int64) float64 {
	if inTok == 0 && outTok == 0 {
		return 0
	}
	r := rateForModel(agent, model)
	return (float64(inTok)/1e6)*r.inPerM + (float64(outTok)/1e6)*r.outPerM
}

// EstimatePlanCost computes a pre-approval price tag based on card count,
// complexity tiers, and routed models (FEATURES P4).
func EstimatePlanCost(p *Plan, router Router, fallbackAgent, fallbackModel, fallbackEffort string) CostEstimate {
	if p == nil {
		return CostEstimate{}
	}
	seen := map[string]bool{}
	var est CostEstimate
	for i, c := range p.Cards {
		rt := router.ForCardAt(i, c, fallbackAgent, fallbackModel, fallbackEffort)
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
	models := strings.Join(e.Models, ", ")
	if models == "" {
		models = "claude"
	}
	return fmt.Sprintf("%d %s (%s) · est. $%.2f–$%.2f API (or included in subscription)", nCards, plural(nCards, "piece", "pieces"), models, e.MinUSD, e.MaxUSD)
}

func (r *runner) buildReceipt(plan *Plan, cards []*cardRun, res *Result, initialPassed int, usage map[string]proxy.CardUsage) *Receipt {
	rec := &Receipt{
		RunID:         r.id,
		Task:          r.o.Task,
		Repo:          r.root,
		Base:          r.base,
		Branch:        res.Branch,
		PRURL:         res.PRURL,
		Provider:      r.o.Provider.Name(),
		StartedAt:     r.start.UTC(),
		DurationSec:   time.Since(r.start).Round(100 * time.Millisecond).Seconds(),
		StageSec:      r.stageTimings(),
		InitialPassed: initialPassed,
		Passed:        res.Passed,
		Total:         res.Total,
		RepairRounds:  res.Repairs,
		ResolvedConfl: r.resolvedConflicts,
	}
	if plan != nil && plan.Task != "" {
		rec.Task = plan.Task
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
		ag, mod := cr.route.Agent, cr.route.Model
		if ag == "" {
			ag = r.agent()
		}
		took := 0.0
		if !cr.ended.IsZero() && !cr.started.IsZero() {
			took = cr.ended.Sub(cr.started).Round(100 * time.Millisecond).Seconds()
		}
		crec := CardReceipt{
			ID:          cr.card.ID,
			Title:       cr.card.Title,
			Complexity:  cr.card.Complexity,
			Agent:       ag,
			Model:       mod,
			State:       cr.state,
			Joined:      cr.joined,
			Repaired:    cr.repaired,
			Files:       len(cr.files),
			DurationSec: took,
		}
		cr.mu.Unlock()
		if u, ok := usage[cr.card.ID]; ok {
			crec.Requests = u.Requests
			crec.InputTokens = u.InputTokens
			crec.OutputTokens = u.OutputTokens
			if u.Model != "" {
				crec.Model = u.Model
			}
			crec.EstimatedUSD = costForTokens(crec.Agent, crec.Model, u.InputTokens, u.OutputTokens)
			rec.InputTokens += u.InputTokens
			rec.OutputTokens += u.OutputTokens
			rec.EstimatedUSD += crec.EstimatedUSD
		}
		rec.Cards = append(rec.Cards, crec)
	}
	return rec
}
