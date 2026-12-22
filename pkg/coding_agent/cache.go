package coding_agent

import (
	"iter"

	"github.com/openmodu/modu/pkg/coding_agent/services/session"
	"github.com/openmodu/modu/pkg/types"
)

// CacheRequest describes one retained assistant reply with reported input usage.
// Changes are observations relative to the preceding request, not miss causes.
type CacheRequest struct {
	Read, Uncached, Writes                                 int
	PrefixKnown, SystemChanged, ToolsChanged, ModelChanged bool
}

// CacheReport uses the same active messages as the footer. Compactions are
// counted separately on the persisted branch, including compacted history.
type CacheReport struct {
	Requests    []CacheRequest
	Compactions int
}

func sumCacheUsage(msgs []types.AgentMessage) (read, fresh int) {
	for m := range cacheMessages(msgs) {
		read += m.Usage.CacheRead
		fresh += m.Usage.Input + m.Usage.CacheWrite
	}
	return
}

func cacheMessages(msgs []types.AgentMessage) iter.Seq[types.AssistantMessage] {
	return func(yield func(types.AssistantMessage) bool) {
		for _, msg := range msgs {
			var m types.AssistantMessage
			switch v := msg.(type) {
			case types.AssistantMessage:
				m = v
			case *types.AssistantMessage:
				if v == nil {
					continue
				}
				m = *v
			default:
				continue
			}
			if m.Usage.CacheRead+m.Usage.Input+m.Usage.CacheWrite > 0 && !yield(m) {
				return
			}
		}
	}
}

func (s *CodingSession) GetCacheReport() CacheReport {
	var report CacheReport
	var prev types.AssistantMessage
	for m := range cacheMessages(s.agent.GetState().Messages) {
		u := m.Usage
		row := CacheRequest{Read: u.CacheRead, Uncached: u.Input + u.CacheWrite, Writes: u.CacheWrite}
		if len(report.Requests) > 0 {
			row.ModelChanged = (prev.Model != "" && m.Model != "" && prev.Model != m.Model) ||
				(prev.ProviderID != "" && m.ProviderID != "" && prev.ProviderID != m.ProviderID)
			if prev.CachePrefix != nil && m.CachePrefix != nil {
				row.PrefixKnown = true
				row.SystemChanged = prev.CachePrefix.System != m.CachePrefix.System
				row.ToolsChanged = prev.CachePrefix.Tools != m.CachePrefix.Tools
			}
		}
		report.Requests = append(report.Requests, row)
		prev = m
	}
	if s.sessionManager != nil {
		// Walk parents directly without materializing the whole branch.
		seen := make(map[string]bool)
		for id := s.sessionManager.LastID(); id != "" && !seen[id]; {
			seen[id] = true
			e, ok := s.sessionManager.GetEntry(id)
			if !ok {
				break
			}
			id = e.ParentID
			if e.Type == session.EntryTypeCompaction {
				report.Compactions++
			}
		}
	}
	return report
}
