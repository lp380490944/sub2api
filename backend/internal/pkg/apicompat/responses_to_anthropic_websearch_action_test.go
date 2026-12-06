package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func webSearchDoneEvent(t *testing.T, action string) *ResponsesStreamEvent {
	t.Helper()
	var item ResponsesOutput
	require.NoError(t, json.Unmarshal([]byte(`{"type":"web_search_call","id":"ws_1","status":"completed","action":`+action+`}`), &item))
	return &ResponsesStreamEvent{Type: "response.output_item.done", Item: &item}
}

func TestResponsesToAnthropic_WebSearchActions(t *testing.T) {
	cases := []struct {
		name      string
		action    string
		wantQuery string
	}{
		{"search", `{"type":"search","query":"go generics"}`, "go generics"},
		{"search with queries only", `{"type":"search","queries":["", "rust traits"]}`, "rust traits"},
		{"open_page", `{"type":"open_page","url":"https://example.com/a"}`, ""},
		{"find_in_page", `{"type":"find_in_page","url":"https://example.com/a","pattern":"x"}`, ""},
		{"search without query", `{"type":"search"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			evt := webSearchDoneEvent(t, tc.action)

			resp := &ResponsesResponse{ID: "resp_1", Model: "gpt-6-luna", Status: "completed", Output: []ResponsesOutput{
				*evt.Item,
				{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "done"}}},
			}}
			out := ResponsesToAnthropic(resp, "gpt-6-luna")

			state := NewResponsesEventToAnthropicState()
			state.MessageStartSent = true
			events := ResponsesEventToAnthropicEvents(evt, state)

			if tc.wantQuery == "" {
				require.Len(t, out.Content, 1)
				require.Equal(t, "text", out.Content[0].Type)
				require.Empty(t, events)
				require.Zero(t, state.ContentBlockIndex)
				return
			}

			require.Len(t, out.Content, 3)
			require.Equal(t, "server_tool_use", out.Content[0].Type)
			require.JSONEq(t, `{"query":"`+tc.wantQuery+`"}`, string(out.Content[0].Input))
			require.Equal(t, "web_search_tool_result", out.Content[1].Type)

			require.Len(t, events, 4)
			require.Equal(t, "server_tool_use", events[0].ContentBlock.Type)
			require.JSONEq(t, `{"query":"`+tc.wantQuery+`"}`, string(events[0].ContentBlock.Input))
			require.Equal(t, "web_search_tool_result", events[2].ContentBlock.Type)
			require.Equal(t, 2, state.ContentBlockIndex)
		})
	}
}

func TestResponsesToAnthropic_OpenPageClosesOpenBlock(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	state.MessageStartSent = true
	state.ContentBlockOpen = true
	state.CurrentBlockType = "text"

	events := ResponsesEventToAnthropicEvents(webSearchDoneEvent(t, `{"type":"open_page","url":"https://example.com"}`), state)

	require.Len(t, events, 1)
	require.Equal(t, "content_block_stop", events[0].Type)
	require.False(t, state.ContentBlockOpen)
}
