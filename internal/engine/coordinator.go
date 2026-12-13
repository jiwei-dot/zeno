package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/agui"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/store"
)

// Coordinator orchestrates multi-thread, multi-turn agent execution across engines,
// handling cross-engine context handoffs, ephemeral leases, and real-time event streaming.
type Coordinator struct {
	cfg      config.Config
	st       *store.Store
	leases   *lease.Store
	bus      *events.Bus
	adapters map[model.EngineKind]Adapter

	proxyURL string
	mcpURL   string

	mu      sync.Mutex
	cancels map[string]context.CancelFunc // threadID -> cancel
	running map[string]bool               // threadID -> active
	locks   map[string]*sync.Mutex        // threadID -> turn lock
}

func NewCoordinator(
	cfg config.Config,
	st *store.Store,
	leases *lease.Store,
	bus *events.Bus,
	proxyURL, mcpURL string,
	adapters ...Adapter,
) *Coordinator {
	am := make(map[model.EngineKind]Adapter, len(adapters))
	for _, a := range adapters {
		if a != nil {
			am[a.Kind()] = a
		}
	}
	return &Coordinator{
		cfg:      cfg,
		st:       st,
		leases:   leases,
		bus:      bus,
		adapters: am,
		proxyURL: proxyURL,
		mcpURL:   mcpURL,
		cancels:  make(map[string]context.CancelFunc),
		running:  make(map[string]bool),
		locks:    make(map[string]*sync.Mutex),
	}
}

func (c *Coordinator) Shutdown() {
	c.mu.Lock()
	for _, cancel := range c.cancels {
		if cancel != nil {
			cancel()
		}
	}
	c.mu.Unlock()
	for _, a := range c.adapters {
		if cl, ok := a.(Closer); ok {
			cl.Close()
		}
	}
}

func (c *Coordinator) AdapterAvailable(kind model.EngineKind) bool {
	a, ok := c.adapters[kind]
	return ok && a.Available()
}

func (c *Coordinator) IsRunning(threadID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[threadID]
}

func (c *Coordinator) threadLock(threadID string) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	lk, ok := c.locks[threadID]
	if !ok {
		lk = &sync.Mutex{}
		c.locks[threadID] = lk
	}
	return lk
}

func (c *Coordinator) Abort(userID, threadID string) error {
	if _, err := c.st.GetThread(userID, threadID); err != nil {
		return err
	}
	c.mu.Lock()
	cancel := c.cancels[threadID]
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// StartTurn persists the user message immediately and launches the selected engine adapter in the background.
func (c *Coordinator) StartTurn(
	user model.User,
	threadID string,
	message string,
	overrideProfileID string,
	attachments []model.Attachment,
) (turnID string, userItem model.ThreadItem, err error) {
	message = strings.TrimSpace(message)
	if message == "" && len(attachments) == 0 {
		return "", model.ThreadItem{}, fmt.Errorf("message required")
	}

	th, err := c.st.GetThread(user.ID, threadID)
	if err != nil {
		return "", model.ThreadItem{}, err
	}

	profileID := overrideProfileID
	if profileID == "" {
		profileID = th.ProfileID
	}
	prof, err := c.resolveEnabledProfile(profileID)
	if err != nil {
		return "", model.ThreadItem{}, err
	}
	adapter, ok := c.adapters[prof.Engine]
	if !ok || !adapter.Available() {
		return "", model.ThreadItem{}, fmt.Errorf("engine %s is not available on this server", prof.Engine)
	}

	if c.IsRunning(threadID) {
		return "", model.ThreadItem{}, fmt.Errorf("a turn is already running in this thread")
	}

	// Update thread title on first message if still default, and sync selected profile.
	title := th.Title
	if title == "" || title == "New Thread" {
		title = deriveTitle(message, attachments)
	}
	if err := c.st.UpdateThread(user.ID, th.ID, title, prof.ID, prof.Engine, prof.ModelID); err != nil {
		return "", model.ThreadItem{}, err
	}
	th.Title = title
	th.ProfileID = prof.ID
	th.Engine = prof.Engine
	th.ModelID = prof.ModelID
	c.publish(events.Event{Type: "thread_updated", UserID: user.ID, ThreadID: th.ID, Payload: th})

	now := time.Now().UTC()
	turnID = uuid.NewString()
	userItem = model.ThreadItem{
		ID:          uuid.NewString(),
		ThreadID:    th.ID,
		TurnID:      turnID,
		Role:        "user",
		Text:        message,
		Attachments: attachments,
		Status:      "completed",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := c.st.UpsertThreadItem(userItem); err != nil {
		return "", model.ThreadItem{}, err
	}

	go c.executeTurn(user, th, prof, adapter, turnID, userItem)
	return turnID, userItem, nil
}

func (c *Coordinator) executeTurn(
	user model.User,
	th model.Thread,
	prof model.EngineProfile,
	adapter Adapter,
	turnID string,
	userItem model.ThreadItem,
) {
	lk := c.threadLock(th.ID)
	lk.Lock()
	defer lk.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.cancels[th.ID] = cancel
	c.running[th.ID] = true
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		delete(c.cancels, th.ID)
		delete(c.running, th.ID)
		c.mu.Unlock()
	}()

	now := time.Now().UTC()
	assistant := model.ThreadItem{
		ID:        uuid.NewString(),
		ThreadID:  th.ID,
		TurnID:    turnID,
		Role:      "assistant",
		Engine:    prof.Engine,
		ModelID:   prof.ModelID,
		Status:    "running",
		Phase:     "starting",
		CreatedAt: now,
		UpdatedAt: now,
	}
	_ = c.st.UpsertThreadItem(assistant)
	c.publish(events.Event{
		Type:     "turn_started",
		UserID:   user.ID,
		ThreadID: th.ID,
		TurnID:   turnID,
		Payload:  assistant,
	})
	stream := agui.NewRun(th.ID, turnID, assistant.ID)
	c.publishAgui(user.ID, th.ID, turnID, stream.Start())

	tok, err := c.leases.Issue(lease.Identity{
		UserID:    user.ID,
		ThreadID:  th.ID,
		ProfileID: prof.ID,
	})
	if err != nil {
		c.publishAgui(user.ID, th.ID, turnID, stream.Finish("failed", err.Error()))
		c.finishError(user.ID, &assistant, err)
		return
	}
	defer c.leases.Revoke(tok)

	providerThreadID, lastSyncedID, _ := c.st.GetProviderSession(th.ID, prof.Engine)
	prompt := c.buildPrompt(th.ID, prof.Engine, providerThreadID, lastSyncedID, userItem)

	var textBuf strings.Builder
	var thinkBuf strings.Builder
	steps := make([]model.ToolStep, 0)
	stepIdx := make(map[string]int)
	phase := "starting"
	var timeline []model.TimelineBlock
	stepStart := map[string]time.Time{}

	setPhase := func(next string) {
		if next == "" || next == phase {
			return
		}
		phase = next
		assistant.Phase = phase
		c.publishAgui(user.ID, th.ID, turnID, stream.OnPhase(phase))
	}
	persistPartial := func() {
		snap := assistant
		snap.Text = textBuf.String()
		snap.Thinking = thinkBuf.String()
		if len(steps) == 0 {
			snap.Steps = nil
		} else {
			snap.Steps = append([]model.ToolStep(nil), steps...)
		}
		snap.Timeline = cloneTimeline(timeline)
		snap.Phase = phase
		snap.Status = "running"
		snap.UpdatedAt = time.Now().UTC()
		assistant.Text = snap.Text
		assistant.Thinking = snap.Thinking
		assistant.Steps = snap.Steps
		assistant.Timeline = snap.Timeline
		assistant.Phase = snap.Phase
		assistant.UpdatedAt = snap.UpdatedAt
		_ = c.st.UpsertThreadItem(snap)
	}

	req := TurnRequest{
		User:             user,
		Thread:           th,
		Profile:          prof,
		TurnID:           turnID,
		Prompt:           prompt,
		ProviderThreadID: providerThreadID,
		ProxyURL:         c.proxyURL,
		MCPURL:           c.mcpURL,
		LeaseToken:       tok,
		Emit: func(ev StreamEvent) {
			switch ev.Kind {
			case EventPhase:
				setPhase(ev.Text)
			case EventThinkingDelta:
				clean := redact.Text(ev.Text)
				if clean != "" {
					thinkBuf.WriteString(clean)
					timeline = appendTimelineText(timeline, "thinking", clean)
				}
				setPhase("thinking")
				c.publishAgui(user.ID, th.ID, turnID, stream.OnThinking(clean))
			case EventTextDelta:
				clean := redact.Text(ev.Text)
				if clean != "" {
					textBuf.WriteString(clean)
					timeline = appendTimelineText(timeline, "text", clean)
				}
				setPhase("responding")
				c.publishAgui(user.ID, th.ID, turnID, stream.OnText(clean))
			case EventToolStart:
				step := ev.Step
				step.Args = redact.Value(step.Args)
				step.Output = redact.Text(step.Output)
				if idx, exists := stepIdx[step.ID]; exists {
					prev := steps[idx]
					if step.Name == "" {
						step.Name = prev.Name
					}
					if step.Args == nil {
						step.Args = prev.Args
					}
					if step.StartedAt == 0 {
						step.StartedAt = prev.StartedAt
					}
					if step.Output == "" {
						step.Output = prev.Output
					}
					if !step.Done {
						step.Done = prev.Done
					}
					if !step.IsError {
						step.IsError = prev.IsError
					}
					if step.DurationMs == 0 {
						step.DurationMs = prev.DurationMs
					}
				}
				if _, ok := stepStart[step.ID]; !ok {
					if step.StartedAt > 0 {
						stepStart[step.ID] = time.UnixMilli(step.StartedAt)
					} else {
						nowTS := time.Now()
						step.StartedAt = nowTS.UnixMilli()
						stepStart[step.ID] = nowTS
					}
				} else if step.StartedAt == 0 {
					step.StartedAt = stepStart[step.ID].UnixMilli()
				}
				if idx, exists := stepIdx[step.ID]; exists {
					steps[idx] = step
				} else {
					stepIdx[step.ID] = len(steps)
					steps = append(steps, step)
				}
				timeline = appendTimelineTool(timeline, step.ID)
				setPhase("tool")
				c.publishAgui(user.ID, th.ID, turnID, stream.OnToolStart(step.ID, step.Name, step.Args))
			case EventToolEnd:
				step := ev.Step
				step.Done = true
				step.Args = redact.Value(step.Args)
				step.Output = redact.Text(step.Output)
				if idx, exists := stepIdx[step.ID]; exists {
					prev := steps[idx]
					if step.Name == "" {
						step.Name = prev.Name
					}
					if step.Args == nil {
						step.Args = prev.Args
					}
					if step.StartedAt == 0 {
						step.StartedAt = prev.StartedAt
					}
				}
				if step.DurationMs == 0 {
					if t0, ok := stepStart[step.ID]; ok {
						step.DurationMs = time.Since(t0).Milliseconds()
					} else if step.StartedAt > 0 {
						elapsed := time.Now().UnixMilli() - step.StartedAt
						if elapsed < 0 {
							elapsed = 0
						}
						step.DurationMs = elapsed
					}
				}
				if idx, exists := stepIdx[step.ID]; exists {
					steps[idx] = step
				} else {
					if step.StartedAt == 0 {
						nowTS := time.Now()
						step.StartedAt = nowTS.UnixMilli()
						stepStart[step.ID] = nowTS
					}
					stepIdx[step.ID] = len(steps)
					steps = append(steps, step)
					timeline = appendTimelineTool(timeline, step.ID)
				}
				c.publishAgui(user.ID, th.ID, turnID, stream.OnToolEnd(step.ID, step.Name, step.Args, step.Output, step.IsError))
				persistPartial()
			}
		},
	}

	res, runErr := adapter.RunTurn(ctx, req)

	// Reconcile any fields returned in final TurnResult that weren't streamed incrementally.
	if textBuf.Len() == 0 && res.Text != "" {
		clean := redact.Text(res.Text)
		textBuf.WriteString(clean)
		timeline = appendTimelineText(timeline, "text", clean)
		setPhase("responding")
		c.publishAgui(user.ID, th.ID, turnID, stream.OnText(clean))
	}
	if thinkBuf.Len() == 0 && res.Thinking != "" {
		clean := redact.Text(res.Thinking)
		thinkBuf.WriteString(clean)
		timeline = appendTimelineText(timeline, "thinking", clean)
		setPhase("thinking")
		c.publishAgui(user.ID, th.ID, turnID, stream.OnThinking(clean))
	}
	if len(steps) == 0 && len(res.Steps) > 0 {
		for _, st := range res.Steps {
			st.Args = redact.Value(st.Args)
			st.Output = redact.Text(st.Output)
			st.Done = true
			if st.StartedAt == 0 {
				nowTS := time.Now()
				st.StartedAt = nowTS.UnixMilli()
				stepStart[st.ID] = nowTS
			}
			if st.DurationMs == 0 {
				if t0, ok := stepStart[st.ID]; ok {
					st.DurationMs = time.Since(t0).Milliseconds()
				}
			}
			steps = append(steps, st)
			timeline = appendTimelineTool(timeline, st.ID)
			c.publishAgui(user.ID, th.ID, turnID, stream.OnToolEnd(st.ID, st.Name, st.Args, st.Output, st.IsError))
		}
	}

	assistant.Text = textBuf.String()
	assistant.Thinking = thinkBuf.String()
	assistant.Steps = steps
	assistant.Timeline = cloneTimeline(timeline)
	assistant.Phase = ""
	assistant.UpdatedAt = time.Now().UTC()

	if res.ProviderThreadID != "" {
		_ = c.st.SetProviderSession(th.ID, prof.Engine, res.ProviderThreadID, assistant.ID)
	}

	switch {
	case ctx.Err() != nil:
		assistant.Status = "stopped"
	case runErr != nil:
		assistant.Status = "failed"
		assistant.Error = redact.Text(runErr.Error())
	default:
		assistant.Status = "completed"
	}

	_ = c.st.UpsertThreadItem(assistant)
	c.publishAgui(user.ID, th.ID, turnID, stream.Finish(assistant.Status, assistant.Error))
	c.publish(events.Event{
		Type:     "turn_done",
		UserID:   user.ID,
		ThreadID: th.ID,
		TurnID:   turnID,
		Payload:  assistant,
	})
}

func (c *Coordinator) finishError(userID string, assistant *model.ThreadItem, err error) {
	assistant.Status = "failed"
	assistant.Phase = ""
	assistant.Error = redact.Text(err.Error())
	assistant.UpdatedAt = time.Now().UTC()
	_ = c.st.UpsertThreadItem(*assistant)
	c.publish(events.Event{
		Type:     "turn_done",
		UserID:   userID,
		ThreadID: assistant.ThreadID,
		TurnID:   assistant.TurnID,
		Payload:  *assistant,
	})
}

func (c *Coordinator) buildPrompt(threadID string, engine model.EngineKind, providerThreadID, lastSyncedID string, userItem model.ThreadItem) string {
	var b strings.Builder

	// Include prior conversation delta when starting on a new engine or after turns on other engines.
	var missed []model.ThreadItem
	if providerThreadID == "" || lastSyncedID != "" {
		items, err := c.st.ListItemsSince(threadID, lastSyncedID)
		if err == nil {
			for _, it := range items {
				if it.ID == userItem.ID || it.Status == "running" {
					continue
				}
				if it.Text == "" && len(it.Steps) == 0 {
					continue
				}
				missed = append(missed, it)
			}
		}
	}

	if len(missed) > 0 {
		b.WriteString("<context_handoff>\n")
		b.WriteString("Previous conversation in this thread (possibly handled by another engine):\n")
		for _, it := range missed {
			role := it.Role
			if it.Engine != "" {
				role = fmt.Sprintf("%s (%s/%s)", it.Role, it.Engine, it.ModelID)
			}
			b.WriteString(fmt.Sprintf("[%s]: %s\n", role, truncateString(it.Text, 1500)))
		}
		b.WriteString("</context_handoff>\n\n")
	}

	if len(userItem.Attachments) > 0 {
		b.WriteString("Attached files available inside the user's cloud computer:\n")
		for _, att := range userItem.Attachments {
			b.WriteString(fmt.Sprintf("- %s (%s)\n", att.WorkspacePath, att.Name))
		}
		b.WriteString("\n")
	}

	b.WriteString(userItem.Text)
	return b.String()
}

func (c *Coordinator) resolveEnabledProfile(id string) (model.EngineProfile, error) {
	if id != "" {
		p, err := c.st.GetProfile(id)
		if err == nil && p.Enabled {
			return p, nil
		}
	}
	list, err := c.st.ListProfiles(true)
	if err != nil {
		return model.EngineProfile{}, err
	}
	if len(list) == 0 {
		return model.EngineProfile{}, fmt.Errorf("no enabled engine profiles configured")
	}
	return list[0], nil
}

func (c *Coordinator) publish(ev events.Event) {
	if c.bus != nil {
		c.bus.Publish(ev)
	}
}

func (c *Coordinator) publishAgui(userID, threadID, turnID string, evs []agui.Event) {
	for _, ev := range evs {
		c.publish(events.Event{
			Type:     "agui",
			UserID:   userID,
			ThreadID: threadID,
			TurnID:   turnID,
			Payload:  ev,
		})
	}
}

func deriveTitle(msg string, atts []model.Attachment) string {
	s := strings.TrimSpace(msg)
	if s == "" && len(atts) > 0 {
		s = atts[0].Name
	}
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > 36 {
		return string(runes[:36]) + "…"
	}
	if len(runes) == 0 {
		return "New Thread"
	}
	return s
}

func truncateString(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func cloneTimeline(in []model.TimelineBlock) []model.TimelineBlock {
	if len(in) == 0 {
		return nil
	}
	out := make([]model.TimelineBlock, len(in))
	copy(out, in)
	return out
}

func appendTimelineText(timeline []model.TimelineBlock, kind, text string) []model.TimelineBlock {
	if text == "" || (kind != "thinking" && kind != "text") {
		return timeline
	}
	if n := len(timeline); n > 0 && timeline[n-1].Kind == kind {
		timeline[n-1].Text += text
		return timeline
	}
	return append(timeline, model.TimelineBlock{Kind: kind, Text: text})
}

func appendTimelineTool(timeline []model.TimelineBlock, stepID string) []model.TimelineBlock {
	if stepID == "" {
		return timeline
	}
	for _, block := range timeline {
		if block.Kind == "tool" && block.StepID == stepID {
			return timeline
		}
	}
	return append(timeline, model.TimelineBlock{Kind: "tool", StepID: stepID})
}
