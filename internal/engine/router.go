package engine

import (
	"fmt"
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

// String renders a Route as "agent:model" (or just "agent" when model is empty).
func (rt Route) String() string {
	a := rt.Agent
	if a == "" {
		a = box.DefaultAgent
	}
	if rt.Model != "" {
		return a + ":" + rt.Model
	}
	return a
}

// Router maps card complexity tiers ("low", "medium", "high") and "default"
// to specific agent runtimes and models (FEATURES A5).
type Router struct {
	Tiers map[string]Route `json:"tiers,omitempty"`
}

// ParseRoutes parses a comma-separated routing spec such as:
//
//	"low=opencode:qwen/qwen3-coder,medium=claude:sonnet,high=claude:opus-5-5"
//
// Each entry has the form "<tier>=<agent>[:<model>[:<effort>]]" where tier is
// one of "low", "medium", "high", or "default".
func ParseRoutes(spec string) (Router, error) {
	r := Router{Tiers: map[string]Route{}}
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return r, nil
	}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		tier, target, ok := strings.Cut(item, "=")
		if !ok {
			return Router{}, fmt.Errorf("invalid route %q: expected tier=agent[:model[:effort]]", item)
		}
		tier = strings.ToLower(strings.TrimSpace(tier))
		switch tier {
		case "low", "medium", "high", "default":
		default:
			return Router{}, fmt.Errorf("unknown route tier %q (use low, medium, high, or default)", tier)
		}
		rt, err := parseRouteTarget(target)
		if err != nil {
			return Router{}, fmt.Errorf("route %s: %w", tier, err)
		}
		r.Tiers[tier] = rt
	}
	return r, nil
}

func parseRouteTarget(target string) (Route, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Route{}, fmt.Errorf("empty target")
	}
	// Agent name is before the first ':'. Model names (like OpenRouter's
	// "qwen/qwen3-coder:free" or Ollama's "qwen3:32b") may contain ':', so we
	// peel off a trailing effort only if the final segment is a known effort.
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

// ForCard returns the resolved Route for card c, falling back to default tier
// and then to the run's provider defaults.
func (r Router) ForCard(c Card, fallbackAgent, fallbackModel, fallbackEffort string) Route {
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
	return len(r.Tiers) > 0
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
