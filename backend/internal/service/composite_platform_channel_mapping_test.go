package service

import (
	"context"
	"testing"

	"github.com/tidwall/gjson"
)

func TestCompositeClientModel_ChannelMappingRestoresClientModel(t *testing.T) {
	ctx := WithGatewaySchedulingModel(context.Background(), "claude-opus-5-5")

	if got := compositeClientModel(ctx, ""); got != "claude-opus-5-5" {
		t.Fatalf("compositeClientModel = %q, want claude-opus-5-5", got)
	}
	body := restoreCompositeClientModel(ctx, []byte(`{"type":"message","model":"claude-sonnet-5-5","content":[]}`))
	if got := gjson.GetBytes(body, "model").String(); got != "claude-opus-5-5" {
		t.Fatalf("restored model = %q, want claude-opus-5-5", got)
	}
}

func TestCompositeClientModel_NoChannelMappingKeepsUpstreamModel(t *testing.T) {
	ctx := context.Background()

	if got := compositeClientModel(ctx, ""); got != "" {
		t.Fatalf("compositeClientModel = %q, want empty", got)
	}
	in := []byte(`{"type":"message","model":"claude-opus-5-5"}`)
	if got := string(restoreCompositeClientModel(ctx, in)); got != string(in) {
		t.Fatalf("body changed without mapping: %s", got)
	}
}
