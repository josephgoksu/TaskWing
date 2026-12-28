package agent

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/josephgoksu/TaskWing/v2/internal/box"
)

// Usage aliases box.Usage so engine and agent share one accounting type.
type Usage = box.Usage

// Ledger parses normalized stream-json lines for a single agent run and tracks
// token/cost usage, context size, crisp board thoughts, liveness, and failures.
type Ledger struct {
	Agent         string
	SessionID     string
	Usage         box.Usage
	ContextTokens int
	Thought       string
	Final         string
	LastLineAt    time.Time
	Finished      bool
	TypedErr      error

	structured   bool
	toolNames    map[string]string
	seenMsgIDs   map[string]struct{}
	seenSteps    map[int]struct{}
	seenTools    map[int]struct{}
	seenCodexTot string
	rateReset    time.Time
	pendingText  strings.Builder
	pendingTools bool
	rawLines     strings.Builder
}

// NewLedger creates a Ledger for agentName (claude, codex, opencode,
// antigravity, gemini, or "" for custom/plain-text commands).
func NewLedger(agentName string) *Ledger {
	structured := false
	switch agentName {
	case "claude", "codex", "opencode", "antigravity", "gemini":
		structured = true
	}
	return &Ledger{
		Agent:      agentName,
		structured: structured,
		toolNames:  map[string]string{},
		seenMsgIDs: map[string]struct{}{},
		seenSteps:  map[int]struct{}{},
		seenTools:  map[int]struct{}{},
	}
}

// Feed processes one stdout/stderr line and always updates LastLineAt.
func (l *Ledger) Feed(line string, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	l.LastLineAt = now
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	if l.rawLines.Len() < 256<<10 {
		if l.rawLines.Len() > 0 {
			l.rawLines.WriteByte('\n')
		}
		l.rawLines.WriteString(trimmed)
	}
	if !l.structured || !strings.HasPrefix(trimmed, "{") {
		if t := box.MeaningfulLine(trimmed); t != "" && (!l.structured || l.Thought == "") {
			l.Thought = t
		}
		return
	}
	switch l.Agent {
	case "claude":
		l.feedClaude(trimmed, now)
	case "antigravity":
		l.feedAgy(trimmed, now)
	case "opencode":
		l.feedOpencode(trimmed, now)
	case "codex":
		l.feedCodex(trimmed, now)
	case "gemini":
		l.feedGemini(trimmed, now)
	}
}

// Finish finalizes the ledger when the process exits and detects silent exit-0
// truncation (missing terminal result/step_finish/turn.completed).
func (l *Ledger) Finish(exitCode int, runErr error, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	// opencode occasionally drops the final step_finish after writing the final
	// text-only answer (ref: agentic_factory opencode/harness.py).
	if l.Agent == "opencode" && !l.Finished && l.SessionID != "" && l.pendingText.Len() > 0 && !l.pendingTools {
		l.Final = strings.TrimSpace(l.pendingText.String())
		l.Finished = true
		l.Usage.UsageKnown = false
	}
	if l.Final == "" {
		if l.pendingText.Len() > 0 {
			l.Final = strings.TrimSpace(l.pendingText.String())
		} else {
			l.Final = strings.TrimSpace(l.rawLines.String())
		}
	}
	if l.TypedErr != nil {
		return l.TypedErr
	}
	if runErr != nil || exitCode != 0 {
		why := box.FailureLine(l.rawLines.String())
		if why == "" && runErr != nil {
			why = runErr.Error()
		}
		l.TypedErr = ClassifyOutputError(l.Agent, why, exitCode, now)
		return l.TypedErr
	}
	if l.structured && !l.Finished {
		l.TypedErr = &CoderCrashed{ExitCode: 0, Msg: l.Agent + " exited 0 without a terminal result event"}
		return l.TypedErr
	}
	return nil
}

func (l *Ledger) feedClaude(line string, now time.Time) {
	var ev struct {
		Type          string       `json:"type"`
		Subtype       string       `json:"subtype"`
		SessionID     string       `json:"session_id"`
		IsError       bool         `json:"is_error"`
		Result        string       `json:"result"`
		TotalCostUSD  float64      `json:"total_cost_usd"`
		Usage         *claudeUsage `json:"usage"`
		RateLimitInfo *struct {
			Status   string  `json:"status"`
			ResetsAt float64 `json:"resetsAt"`
		} `json:"rate_limit_info"`
		Message *struct {
			ID      string          `json:"id"`
			Content json.RawMessage `json:"content"`
			Usage   *claudeUsage    `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if ev.SessionID != "" && l.SessionID == "" {
		l.SessionID = ev.SessionID
	}
	switch ev.Type {
	case "assistant":
		if ev.Message == nil {
			return
		}
		if ev.Message.Usage != nil {
			if ev.Message.ID == "" {
				l.addClaudeUsage(ev.Message.Usage)
			} else if _, seen := l.seenMsgIDs[ev.Message.ID]; !seen {
				l.seenMsgIDs[ev.Message.ID] = struct{}{}
				l.addClaudeUsage(ev.Message.Usage)
			}
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) == nil {
			var names []string
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						l.Final = strings.TrimSpace(b.Text)
					}
				case "tool_use":
					if b.ID != "" {
						l.toolNames[b.ID] = b.Name
					}
					if b.Name != "" {
						names = append(names, b.Name)
						l.Usage.ToolCalls++
					}
				}
			}
			if len(names) > 0 {
				l.Thought = "ai -> " + strings.Join(names, ", ")
			}
		}
	case "user":
		if ev.Message == nil {
			return
		}
		var blocks []struct {
			Type      string `json:"type"`
			ToolUseID string `json:"tool_use_id"`
			IsError   bool   `json:"is_error"`
		}
		if json.Unmarshal(ev.Message.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type != "tool_result" {
					continue
				}
				name := l.toolNames[b.ToolUseID]
				if b.IsError {
					l.Usage.ToolFailures++
					l.Thought = toolThought(name, true)
				} else {
					l.Thought = toolThought(name, false)
				}
			}
		}
	case "rate_limit_event":
		if ev.RateLimitInfo != nil && ev.RateLimitInfo.Status == "rejected" {
			l.TypedErr = &RateLimited{ResetsAt: ResetFromEpoch(ev.RateLimitInfo.ResetsAt)}
		}
	case "result":
		if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
			l.TypedErr = ClassifyOutputError("claude", ev.Result, 1, now)
			return
		}
		l.Finished = true
		if ev.Usage != nil {
			l.Usage.Input = ev.Usage.InputTokens
			l.Usage.Output = ev.Usage.OutputTokens
			l.Usage.CacheRead = ev.Usage.CacheReadInputTokens
			l.Usage.CacheWrite = ev.Usage.CacheCreationInputTokens
			l.Usage.UsageKnown = true
		}
		if ev.TotalCostUSD > 0 {
			l.Usage.CostUSD = ev.TotalCostUSD
		}
		if ev.Result != "" {
			l.Final = strings.TrimSpace(ev.Result)
		}
	}
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

func (l *Ledger) addClaudeUsage(u *claudeUsage) {
	l.Usage.Input += u.InputTokens
	l.Usage.Output += u.OutputTokens
	l.Usage.CacheRead += u.CacheReadInputTokens
	l.Usage.CacheWrite += u.CacheCreationInputTokens
	l.Usage.UsageKnown = true
	l.Usage.Turns++
	l.ContextTokens = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
}

func (l *Ledger) feedAgy(line string, now time.Time) {
	var ev struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		StepUpdate     *struct {
			ConversationID string `json:"conversation_id"`
			StepIndex      int    `json:"step_index"`
			State          string `json:"state"`
			StepType       string `json:"step_type"`
			TextDelta      string `json:"text_delta"`
			ToolName       string `json:"tool_name"`
			Usage          *struct {
				InputTokens     int `json:"input_tokens"`
				OutputTokens    int `json:"output_tokens"`
				CacheReadTokens int `json:"cache_read_tokens"`
			} `json:"usage"`
		} `json:"step_update"`
		Result *struct {
			ConversationID string `json:"conversation_id"`
			Status         string `json:"status"`
			Response       string `json:"response"`
			Error          string `json:"error"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if ev.ConversationID != "" && l.SessionID == "" {
		l.SessionID = ev.ConversationID
	}
	switch ev.Event {
	case "step_update":
		st := ev.StepUpdate
		if st == nil {
			return
		}
		if st.ConversationID != "" && l.SessionID == "" {
			l.SessionID = st.ConversationID
		}
		if st.ToolName != "" {
			switch st.State {
			case "ACTIVE":
				if _, seen := l.seenTools[st.StepIndex]; !seen {
					l.seenTools[st.StepIndex] = struct{}{}
					l.Usage.ToolCalls++
				}
				l.Thought = "ai -> " + st.ToolName
			case "DONE":
				if _, seen := l.seenTools[st.StepIndex]; !seen {
					l.seenTools[st.StepIndex] = struct{}{}
					l.Usage.ToolCalls++
				}
				l.Thought = toolThought(st.ToolName, false)
			case "ERROR":
				if _, seen := l.seenTools[st.StepIndex]; !seen {
					l.seenTools[st.StepIndex] = struct{}{}
					l.Usage.ToolCalls++
				}
				l.Usage.ToolFailures++
				l.Thought = toolThought(st.ToolName, true)
			}
			return
		}
		switch st.StepType {
		case "agent_response":
			if st.TextDelta != "" {
				l.pendingText.WriteString(st.TextDelta)
			}
			// Sum step deltas (never result.usage, which spans earlier resumed tries).
			if st.Usage != nil {
				if _, seen := l.seenSteps[st.StepIndex]; !seen {
					l.seenSteps[st.StepIndex] = struct{}{}
					l.Usage.Input += st.Usage.InputTokens
					l.Usage.Output += st.Usage.OutputTokens
					l.Usage.CacheRead += st.Usage.CacheReadTokens
					l.Usage.UsageKnown = true
					l.Usage.Turns++
					l.ContextTokens = st.Usage.InputTokens + st.Usage.CacheReadTokens
				}
			}
		case "checkpoint":
			if st.Usage != nil {
				if _, seen := l.seenSteps[st.StepIndex]; !seen {
					l.seenSteps[st.StepIndex] = struct{}{}
					l.Usage.Input += st.Usage.InputTokens
					l.Usage.Output += st.Usage.OutputTokens
					l.Usage.CacheRead += st.Usage.CacheReadTokens
					l.Usage.UsageKnown = true
				}
			}
			l.Thought = "compacting context"
		}
	case "result":
		if ev.Result == nil {
			return
		}
		if ev.Result.ConversationID != "" && l.SessionID == "" {
			l.SessionID = ev.Result.ConversationID
		}
		if ev.Result.Status != "SUCCESS" {
			l.TypedErr = ClassifyOutputError("antigravity", ev.Result.Error, 1, now)
			return
		}
		l.Finished = true
		if ev.Result.Response != "" {
			l.Final = strings.TrimSpace(ev.Result.Response)
		}
	}
}

func (l *Ledger) feedOpencode(line string, now time.Time) {
	var ev struct {
		Type      string          `json:"type"`
		SessionID string          `json:"sessionID"`
		Error     json.RawMessage `json:"error"`
		Part      struct {
			Tool   string  `json:"tool"`
			Text   string  `json:"text"`
			Reason string  `json:"reason"`
			Cost   float64 `json:"cost"`
			State  struct {
				Status string `json:"status"`
			} `json:"state"`
			Tokens struct {
				Input  int `json:"input"`
				Output int `json:"output"`
				Cache  struct {
					Read  int `json:"read"`
					Write int `json:"write"`
				} `json:"cache"`
			} `json:"tokens"`
		} `json:"part"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if ev.SessionID != "" && l.SessionID == "" {
		l.SessionID = ev.SessionID
	}
	switch ev.Type {
	case "text":
		l.pendingText.WriteString(ev.Part.Text)
	case "tool_use":
		switch ev.Part.State.Status {
		case "completed":
			l.Usage.ToolCalls++
			l.pendingTools = true
			l.Thought = toolThought(ev.Part.Tool, false)
		case "error":
			l.Usage.ToolCalls++
			l.Usage.ToolFailures++
			l.pendingTools = true
			l.Thought = toolThought(ev.Part.Tool, true)
		}
	case "step_finish":
		t := ev.Part.Tokens
		l.Usage.Input += t.Input
		l.Usage.Output += t.Output
		l.Usage.CacheRead += t.Cache.Read
		l.Usage.CacheWrite += t.Cache.Write
		l.Usage.CostUSD += ev.Part.Cost
		l.Usage.UsageKnown = true
		l.Usage.Turns++
		l.ContextTokens = t.Input + t.Cache.Read + t.Cache.Write
		if ev.Part.Reason == "length" {
			l.TypedErr = &ContextPressure{Tokens: l.ContextTokens, Msg: "opencode stopped: output or context length reached"}
			return
		}
		if l.pendingText.Len() > 0 {
			l.Final = strings.TrimSpace(l.pendingText.String())
		}
		l.pendingText.Reset()
		l.pendingTools = false
		if ev.Part.Reason == "stop" {
			l.Finished = true
		}
	case "error":
		l.TypedErr = ClassifyOutputError("opencode", string(ev.Error), 1, now)
	}
}

func (l *Ledger) feedCodex(line string, now time.Time) {
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(line), &raw) != nil {
		return
	}
	// Handle both `codex exec --json` ("type") and App Server JSON-RPC ("method").
	var typ, method string
	_ = json.Unmarshal(raw["type"], &typ)
	_ = json.Unmarshal(raw["method"], &method)
	if method != "" {
		l.feedCodexRPC(method, raw["params"], now)
		return
	}
	switch typ {
	case "thread.started":
		var id string
		_ = json.Unmarshal(raw["thread_id"], &id)
		if id != "" && l.SessionID == "" {
			l.SessionID = id
		}
	case "item.completed":
		var item struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Tool     string `json:"tool"`
			Status   string `json:"status"`
			ExitCode int    `json:"exit_code"`
		}
		if json.Unmarshal(raw["item"], &item) != nil {
			return
		}
		switch item.Type {
		case "agent_message":
			if item.Text != "" {
				l.Final = strings.TrimSpace(item.Text)
			}
		case "command_execution":
			l.Usage.ToolCalls++
			failed := item.Status == "failed" || item.ExitCode != 0
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought("exec", failed)
		case "file_change":
			l.Usage.ToolCalls++
			failed := item.Status == "failed"
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought("apply_patch", failed)
		case "mcp_tool_call":
			l.Usage.ToolCalls++
			failed := item.Status == "failed"
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought(item.Tool, failed)
		}
	case "turn.completed":
		var u struct {
			InputTokens       int `json:"input_tokens"`
			CachedInputTokens int `json:"cached_input_tokens"`
			OutputTokens      int `json:"output_tokens"`
		}
		if json.Unmarshal(raw["usage"], &u) == nil && (u.InputTokens > 0 || u.OutputTokens > 0) {
			l.Usage.Input += max(u.InputTokens-u.CachedInputTokens, 0)
			l.Usage.CacheRead += u.CachedInputTokens
			l.Usage.Output += u.OutputTokens
			l.Usage.UsageKnown = true
			l.Usage.Turns++
			l.ContextTokens = u.InputTokens
		}
		l.Finished = true
	case "turn.failed", "error":
		var msg string
		_ = json.Unmarshal(raw["message"], &msg)
		if msg == "" {
			msg = string(raw["error"])
		}
		l.TypedErr = ClassifyOutputError("codex", msg, 1, now)
	}
}

func (l *Ledger) feedCodexRPC(method string, paramsRaw json.RawMessage, now time.Time) {
	switch method {
	case "thread/started", "thread/resumed":
		var p struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if json.Unmarshal(paramsRaw, &p) == nil && p.Thread.ID != "" && l.SessionID == "" {
			l.SessionID = p.Thread.ID
		}
	case "account/rateLimits/updated":
		var p struct {
			RateLimits struct {
				Primary struct {
					ResetsAt float64 `json:"resetsAt"`
				} `json:"primary"`
				Secondary struct {
					ResetsAt float64 `json:"resetsAt"`
				} `json:"secondary"`
			} `json:"rateLimits"`
		}
		if json.Unmarshal(paramsRaw, &p) == nil {
			if p.RateLimits.Primary.ResetsAt > 0 {
				l.rateReset = ResetFromEpoch(p.RateLimits.Primary.ResetsAt)
			} else if p.RateLimits.Secondary.ResetsAt > 0 {
				l.rateReset = ResetFromEpoch(p.RateLimits.Secondary.ResetsAt)
			}
		}
	case "thread/tokenUsage/updated":
		var p struct {
			TokenUsage struct {
				Last struct {
					InputTokens           int `json:"inputTokens"`
					CachedInputTokens     int `json:"cachedInputTokens"`
					CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
					OutputTokens          int `json:"outputTokens"`
				} `json:"last"`
				Total json.RawMessage `json:"total"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(paramsRaw, &p) == nil {
			key := string(p.TokenUsage.Total)
			if key != "" && key == l.seenCodexTot {
				return
			}
			l.seenCodexTot = key
			u := p.TokenUsage.Last
			l.Usage.Input += max(u.InputTokens-u.CachedInputTokens-u.CacheWriteInputTokens, 0)
			l.Usage.CacheRead += u.CachedInputTokens
			l.Usage.CacheWrite += u.CacheWriteInputTokens
			l.Usage.Output += u.OutputTokens
			l.Usage.UsageKnown = true
			l.Usage.Turns++
			l.ContextTokens = u.InputTokens
		}
	case "item/completed":
		var p struct {
			Item struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Tool     string `json:"tool"`
				Status   string `json:"status"`
				ExitCode int    `json:"exitCode"`
			} `json:"item"`
		}
		if json.Unmarshal(paramsRaw, &p) != nil {
			return
		}
		switch p.Item.Type {
		case "agentMessage":
			if p.Item.Text != "" {
				l.Final = strings.TrimSpace(p.Item.Text)
			}
		case "commandExecution":
			l.Usage.ToolCalls++
			failed := p.Item.Status != "completed" || p.Item.ExitCode != 0
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought("exec", failed)
		case "fileChange":
			l.Usage.ToolCalls++
			failed := p.Item.Status != "completed"
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought("apply_patch", failed)
		case "mcpToolCall", "dynamicToolCall":
			l.Usage.ToolCalls++
			failed := p.Item.Status == "failed"
			if failed {
				l.Usage.ToolFailures++
			}
			l.Thought = toolThought(p.Item.Tool, failed)
		}
	case "turn/completed":
		var p struct {
			Turn struct {
				Status string `json:"status"`
				Error  struct {
					Message        string `json:"message"`
					CodexErrorInfo string `json:"codexErrorInfo"`
				} `json:"error"`
			} `json:"turn"`
		}
		if json.Unmarshal(paramsRaw, &p) != nil {
			return
		}
		if p.Turn.Status == "completed" {
			l.Finished = true
		} else if p.Turn.Status == "failed" || p.Turn.Status == "interrupted" {
			l.TypedErr = l.codexErr(p.Turn.Error.CodexErrorInfo, p.Turn.Error.Message, now)
		}
	case "error":
		var p struct {
			WillRetry bool `json:"willRetry"`
			Error     struct {
				Message        string `json:"message"`
				CodexErrorInfo string `json:"codexErrorInfo"`
			} `json:"error"`
		}
		if json.Unmarshal(paramsRaw, &p) == nil && !p.WillRetry {
			l.TypedErr = l.codexErr(p.Error.CodexErrorInfo, p.Error.Message, now)
		}
	}
}

func (l *Ledger) codexErr(info, msg string, now time.Time) error {
	switch info {
	case "contextWindowExceeded":
		return &ContextPressure{Tokens: l.ContextTokens, Msg: clipMsg(msg)}
	case "usageLimitExceeded":
		return &RateLimited{ResetsAt: l.rateReset, Msg: clipMsg(msg)}
	case "unauthorized":
		return &AuthExpired{Msg: clipMsg(msg)}
	default:
		return ClassifyOutputError("codex", msg, 1, now)
	}
}

func (l *Ledger) feedGemini(line string, now time.Time) {
	var ev struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
		Role      string `json:"role"`
		Content   string `json:"content"`
		ToolName  string `json:"tool_name"`
		Status    string `json:"status"`
		Error     string `json:"error"`
		Stats     *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
			Cached       int `json:"cached"`
		} `json:"stats"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return
	}
	if ev.SessionID != "" && l.SessionID == "" {
		l.SessionID = ev.SessionID
	}
	switch ev.Type {
	case "message":
		if ev.Role == "assistant" && ev.Content != "" {
			l.pendingText.WriteString(ev.Content)
		}
	case "tool_use":
		if ev.ToolName != "" {
			l.Usage.ToolCalls++
			l.Thought = "ai -> " + ev.ToolName
		}
	case "tool_result":
		failed := ev.Status == "error"
		if failed {
			l.Usage.ToolFailures++
		}
		l.Thought = toolThought(ev.ToolName, failed)
	case "result":
		if ev.Stats != nil {
			l.Usage.Input += ev.Stats.InputTokens
			l.Usage.Output += ev.Stats.OutputTokens
			l.Usage.CacheRead += ev.Stats.Cached
			l.Usage.UsageKnown = true
			l.Usage.Turns++
			l.ContextTokens = ev.Stats.InputTokens + ev.Stats.Cached
		}
		if ev.Status == "error" {
			l.TypedErr = ClassifyOutputError("gemini", ev.Error, 1, now)
			return
		}
		l.Finished = true
		if l.pendingText.Len() > 0 {
			l.Final = strings.TrimSpace(l.pendingText.String())
		}
	}
}

func toolThought(name string, failed bool) string {
	if name == "" {
		if failed {
			return "tool failed"
		}
		return "tool done"
	}
	if failed {
		return "tool " + name + " failed"
	}
	return "tool " + name
}
