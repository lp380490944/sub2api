package service

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// adaptThinkingToClaude55 (backported from upstream's composite-route fix,
// f42dad9b7) replaces a thinking mode that a Claude 5.5 model
// rejects with the nearest mode it accepts: enabled becomes adaptive, and on
// Sonnet 5.5 disabled becomes between_tools; budget_tokens, which neither
// target mode accepts, is dropped. Other modes are left for
// validateClaude55Request to judge.
func adaptThinkingToClaude55(body []byte, model string) []byte {
	if !isClaude55SignedThinkingModel(model) {
		return body
	}
	switch gjson.GetBytes(body, "thinking.type").String() {
	case "enabled":
		body, _ = sjson.SetBytes(body, "thinking.type", "adaptive")
		body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
	case "disabled":
		if claude.IsSonnet55(model) {
			body, _ = sjson.SetBytes(body, "thinking.type", "between_tools")
			body, _ = sjson.DeleteBytes(body, "thinking.budget_tokens")
		}
	}
	return body
}

// claude55ThinkingNeedsAdapt reports whether adaptThinkingToClaude55 would
// change the body, so callers can skip copying a large request for nothing.
func claude55ThinkingNeedsAdapt(body []byte, model string) bool {
	if !isClaude55SignedThinkingModel(model) {
		return false
	}
	switch gjson.GetBytes(body, "thinking.type").String() {
	case "enabled":
		return true
	case "disabled":
		return claude.IsSonnet55(model)
	}
	return false
}

// adaptParsedThinkingToClaude55 applies adaptThinkingToClaude55 to a native
// Messages request before validateClaude55Request judges it.
//
// fork: clients (and model mappings that land an Opus request on Sonnet 5.5)
// still send the pre-5.5 thinking modes. Rejecting them locally with 400 only
// pushes the fix onto clients the operator cannot change, so a mode that would
// be rejected anyway is replaced with the nearest accepted one. Requests the
// upstream accepts as sent are never touched. parsed is the per-attempt copy.
func adaptParsedThinkingToClaude55(parsed *ParsedRequest, model string) error {
	if parsed == nil || parsed.Body == nil {
		return nil
	}
	body := parsed.Body.Bytes()
	if !claude55ThinkingNeedsAdapt(body, model) {
		return nil
	}
	return parsed.ReplaceBody(adaptThinkingToClaude55(body, model))
}
