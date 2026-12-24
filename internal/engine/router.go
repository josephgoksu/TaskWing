package engine

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// Route picks the coding agent runtime, model and effort for one card or role.
// The engine only selects; it never calls a model itself (PRINCIPLES.md #1, #11).
type Route struct {
	Agent  string `json:"agent,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// String renders a Route as "agent:model" (with optional ":effort").
func (rt Route) String() string {
	s := rt.Agent
	if rt.Model != "" {
		s += ":" + rt.Model
		if rt.Effort != "" {
			s += ":" + rt.Effort
		}
	}
	return s
}

// Router maps cards to coding agent runtimes and models (FEATURES A5).
// It supports three forms (combinable):
//   - Tier rules: "low=opencode:qwen/qwen3-coder,high=claude:opus-5-5"
//   - Explicit card rules: "c1=claude:opus-5-5,c2=antigravity:gemini-4-neon:high"
//   - Fleet-mix slots: "2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high"
//     (assigns slots in order, wrapping round-robin if more cards exist)
type Router struct {
	Tiers map[string]Route `json:"tiers,omitempty"`
	Cards map[string]Route `json:"cards,omitempty"`
	Slots []Route          `json:"slots,omitempty"`
}

// ParseRoutes parses a comma-separated routing spec such as:
//
//	"low=opencode:qwen/qwen3-coder,high=claude:opus-5-5"
//	"2xclaude:opus-5-5,2xantigravity:gemini-4-neon:high"
//	"c1=claude:opus-5-5,c2=antigravity:gemini-4-neon:high"
func ParseRoutes(spec string) (Router, error) {
	r := Router{Tiers: map[string]Route{}, Cards: map[string]Route{}}
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return r, nil
	}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if lhs, rhs, ok := strings.Cut(item, "="); ok {
			key := strings.ToLower(strings.TrimSpace(lhs))
			rt, err := parseRouteTarget(rhs)
			if err != nil {
				return Router{}, fmt.Errorf("route %s: %w", key, err)
			}
			switch key {
			case "low", "medium", "high", "default":
				r.Tiers[key] = rt
			default:
				if !validCardID(key) {
					return Router{}, fmt.Errorf("unknown route key %q (use low, medium, high, default, a card id like c1, or Nx<agent>)", key)
				}
				r.Cards[key] = rt
			}
			continue
		}
		// Fleet-mix slot entry: "<N>x<target>" or plain "<target>" (count = 1).
		count := 1
		target := item
		if idx := strings.IndexAny(item, "xX"); idx > 0 {
			if n, err := strconv.Atoi(strings.TrimSpace(item[:idx])); err == nil && n > 0 {
				if n > 100 {
					return Router{}, fmt.Errorf("route %q: count %d is too large (max 100)", item, n)
				}
				count = n
				target = item[idx+1:]
			}
		}
		rt, err := parseRouteTarget(target)
		if err != nil {
			return Router{}, fmt.Errorf("invalid route %q: %w", item, err)
		}
		for range count {
			r.Slots = append(r.Slots, rt)
		}
	}
	return r, nil
}

func parseRouteTarget(target string) (Route, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Route{}, fmt.Errorf("empty target")
	}
	agentName, rest, hasRest := strings.Cut(target, ":")
	agentName = strings.ToLower(strings.TrimSpace(agentName))
	if !box.KnownAgent(agentName) {
		return Route{}, fmt.Errorf("unknown agent %q (use one of: %s)", agentName, strings.Join(box.Agents, ", "))
	}
	rt := Route{Agent: agentName}
	if !hasRest {
		return rt, nil
	}
	rest = strings.TrimSpace(rest)
	if idx := strings.LastIndexByte(rest, ':'); idx >= 0 {
		tail := strings.ToLower(strings.TrimSpace(rest[idx+1:]))
		switch tail {
		case "low", "medium", "high", "xhigh", "max":
			rt.Effort = tail
			rest = strings.TrimSpace(rest[:idx])
		}
	}
	rt.Model = rest
	return rt, nil
}

// For picks the route of card c at 0-based position idx: its own rule, then
// its complexity tier, then its fleet slot, then "default", then def (the
// run's own --agent, --model and --effort).
func (r Router) For(idx int, c Card, def Route) Route {
	rt, ok := r.Cards[strings.ToLower(c.ID)]
	if !ok {
		tier := strings.ToLower(strings.TrimSpace(c.Complexity))
		if tier == "" {
			tier = "medium"
		}
		rt, ok = r.Tiers[tier]
	}
	if !ok && len(r.Slots) > 0 {
		rt, ok = r.Slots[idx%len(r.Slots)], true
	}
	if !ok {
		rt, ok = r.Tiers["default"]
	}
	if !ok {
		return def
	}
	// The run's model belongs to the run's agent, not to another one.
	if rt.Agent == def.Agent {
		if rt.Model == "" {
			rt.Model = def.Model
		}
		if rt.Effort == "" {
			rt.Effort = def.Effort
		}
	}
	return rt
}

// Configured reports whether any routing rule is present.
func (r Router) Configured() bool {
	return len(r.Tiers) > 0 || len(r.Cards) > 0 || len(r.Slots) > 0
}

// Agents lists every agent a run may use, given its default agent.
func (r Router) Agents(def string) []string {
	var out []string
	if _, ok := r.Tiers["default"]; !ok && len(r.Slots) == 0 {
		out = append(out, def)
	}
	for _, rt := range r.Slots {
		out = append(out, rt.Agent)
	}
	for _, m := range []map[string]Route{r.Tiers, r.Cards} {
		for _, rt := range m {
			out = append(out, rt.Agent)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
