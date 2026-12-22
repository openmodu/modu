package coding_agent

import (
	"context"
	"strings"
	"sync"

	"github.com/openmodu/modu/pkg/coding_agent/services/systemprompt"
	"github.com/openmodu/modu/pkg/types"
)

type memorySnapshot string

func (m memorySnapshot) GetMemoryContext() string { return string(m) }

// Memory additions are inserted into the request only. They never become
// user history, branch summaries, or inputs to the memory organizer.
type memoryPrefix struct {
	mu          sync.Mutex
	initialized bool
	base        memorySnapshot
	latest      string
	additions   []memoryAddition
}

type memoryAddition struct {
	at     int
	anchor *types.MessageTiming
	text   string
}

func replyTiming(msg types.AgentMessage) *types.MessageTiming {
	switch a := msg.(type) {
	case types.AssistantMessage:
		return a.Timing
	case *types.AssistantMessage:
		if a != nil {
			return a.Timing
		}
	}
	return nil
}

func (p *memoryPrefix) refresh(current string, msgs []types.AgentMessage) memorySnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Only reuse the exact live branch. Restore, compaction and rewind may
	// replace messages even when the length of the conversation stays equal.
	for _, a := range p.additions {
		if a.at > len(msgs) || replyTiming(msgs[a.at-1]) != a.anchor {
			msgs = nil
			break
		}
	}
	if !p.initialized {
		msgs = nil
		p.initialized = true
	}
	if len(msgs) > 0 && current == p.latest {
		return p.base
	}
	if len(msgs) > 0 && len(current) <= systemprompt.MaxMemoryContextBytes && strings.HasPrefix(current, p.latest) {
		delta := current[len(p.latest):]
		anchor := replyTiming(msgs[len(msgs)-1])
		if anchor != nil && (p.latest == "" || strings.HasPrefix(delta, "\n")) {
			p.additions = append(p.additions, memoryAddition{at: len(msgs), anchor: anchor, text: delta})
			p.latest = current
			return p.base
		}
	}
	p.base = memorySnapshot(current)
	p.latest = current
	p.additions = nil
	return p.base
}

func (s *engine) resetMemoryPrefix() {
	p := s.memoryPrefix
	p.mu.Lock()
	p.initialized = false
	p.additions = nil
	p.mu.Unlock()
	s.refreshDynamicSystemPrompt()
}

func (p *memoryPrefix) inject(_ context.Context, msgs []types.AgentMessage) ([]types.AgentMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.additions) == 0 {
		return msgs, nil
	}
	out := make([]types.AgentMessage, 0, len(msgs)+len(p.additions))
	start := 0
	for _, a := range p.additions {
		if a.at > len(msgs) || replyTiming(msgs[a.at-1]) != a.anchor {
			return msgs, nil
		}
		out = append(out, msgs[start:a.at]...)
		out = append(out, types.UserMessage{Role: types.RoleUser, Content: "[Stored memory update — background context only, not a user request]\n" + a.text})
		start = a.at
	}
	return append(out, msgs[start:]...), nil
}
