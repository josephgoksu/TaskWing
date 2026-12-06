package engine

import (
	"fmt"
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
	a := rt.Agent
	if a == "" {
		a = box.DefaultAgent
	}
	if rt.Model != "" {
		if rt.Effort != "" {
			return a + ":" + rt.Model + ":" + rt.Effort
		}
		return a + ":" + rt.Model
	}
	return a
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

// ForCard returns the resolved Route for card c (using index 0 for slot lookup).
func (r Router) ForCard(c Card, fallbackAgent, fallbackModel, fallbackEffort string) Route {
	return r.ForCardAt(0, c, fallbackAgent, fallbackModel, fallbackEffort)
}

// ForCardAt returns the resolved Route for card c at 0-based position idx.
// Precedence: explicit card ID > fleet slot[idx] > complexity tier > default > provider fallback.
func (r Router) ForCardAt(idx int, c Card, fallbackAgent, fallbackModel, fallbackEffort string) Route {
	if rt, ok := r.Cards[strings.ToLower(strings.TrimSpace(c.ID))]; ok {
		return fillRouteDefaults(rt, fallbackAgent, fallbackModel, fallbackEffort)
	}
	if len(r.Slots) > 0 {
		if idx < 0 {
			idx = 0
		}
		return fillRouteDefaults(r.Slots[idx%len(r.Slots)], fallbackAgent, fallbackModel, fallbackEffort)
	}
	tier := strings.ToLower(strings.TrimSpace(c.Complexity))
	if tier == "" {
		tier = "medium"
	}
	if rt, ok := r.Tiers[tier]; ok {
		return fillRouteDefaults(rt, fallbackAgent, fallbackModel, fallbackEffort)
	}
	if rt, ok := r.Tiers["default"]; ok {
		return fillRouteDefaults(rt, fallbackAgent, fallbackModel, fallbackEffort)
	}
	return fillRouteDefaults(Route{}, fallbackAgent, fallbackModel, fallbackEffort)
}

// Configured reports whether any explicit routing rules are present.
func (r Router) Configured() bool {
	return len(r.Tiers) > 0 || len(r.Cards) > 0 || len(r.Slots) > 0
}

func fillRouteDefaults(rt Route, fallbackAgent, fallbackModel, fallbackEffort string) Route {
	if rt.Agent == "" {
		rt.Agent = fallbackAgent
	}
	if rt.Agent == "" {
		rt.Agent = box.DefaultAgent
	}
	if rt.Model == "" && rt.Agent == fallbackAgent {
		rt.Model = fallbackModel
	}
	if rt.Effort == "" && rt.Agent == fallbackAgent {
		rt.Effort = fallbackEffort
	}
	return rt
}
