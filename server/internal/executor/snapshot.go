// Package executor implements the controlled browser adapter with snapshot -> act-by-ref.
// Pages are accessed only through a local Chromium instance managed by rod/CDP.
package executor

import (
	"time"

	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// RawElement is the un-scrubbed DOM extraction returned by an adapter.
type RawElement struct {
	DOMPath     string          `json:"dom_path"`
	Role        string          `json:"role"`
	Name        string          `json:"name"`
	Tag         string          `json:"tag"`
	Value       string          `json:"value"`
	Interactive bool            `json:"interactive"`
	Checked     bool            `json:"checked"`
	Rect        *contract.Rect  `json:"rect,omitempty"`
}

// RawPage is the adapter-level extraction before contract normalization.
type RawPage struct {
	URL         string       `json:"url"`
	Title       string       `json:"title"`
	Elements    []RawElement `json:"elements"`
	VisibleText string       `json:"visible_text"`
}

// MaxElements bounds the snapshot size to keep model input tokens predictable.
const MaxElements = 120

// BuildSnapshot normalizes a RawPage into the shared contract:
// stable refs, PII scrubbing, viewport/element clipping and state hash.
func BuildSnapshot(raw RawPage, taskID, sessionID string) *contract.PageSnapshot {
	els := make([]contract.Element, 0, min(len(raw.Elements), MaxElements))
	for _, e := range raw.Elements {
		if len(els) >= MaxElements {
			break
		}
		role := contract.ScrubPII(e.Role)
		name := contract.ScrubPII(e.Name)
		value := contract.ScrubPII(e.Value)
		els = append(els, contract.Element{
			Ref:         contract.StableRef(e.DOMPath, role, name),
			Role:        role,
			Name:        name,
			Tag:         e.Tag,
			Value:       value,
			DOMPath:     e.DOMPath,
			Interactive: e.Interactive,
			Checked:     e.Checked,
			Rect:        e.Rect,
		})
	}
	snap := &contract.PageSnapshot{
		TaskID:      taskID,
		SessionID:   sessionID,
		URL:         raw.URL,
		Title:       contract.ScrubPII(raw.Title),
		Elements:    els,
		VisibleText: contract.ScrubPII(raw.VisibleText),
		Truncated:   len(raw.Elements) > MaxElements,
		PIIScrubbed: true,
		CapturedAt:  time.Now().UTC(),
	}
	snap.StateHash = contract.StateHash(snap)
	return snap
}

// FindByRef locates an element in the snapshot by its stable ref.
func FindByRef(snap *contract.PageSnapshot, ref string) (*contract.Element, bool) {
	if snap == nil {
		return nil, false
	}
	for i := range snap.Elements {
		if snap.Elements[i].Ref == ref {
			return &snap.Elements[i], true
		}
	}
	return nil, false
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
