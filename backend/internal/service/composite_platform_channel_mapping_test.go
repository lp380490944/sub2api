package service

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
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

func TestMaskChannelMappedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	msg := "claude-sonnet-5-5 requires adaptive thinking or thinking.type=between_tools"
	if got := maskChannelMappedModel(c, msg); got != msg {
		t.Fatalf("text changed without channel mapping: %q", got)
	}

	SetChannelModelAlias(c, "claude-opus-5-5", "claude-sonnet-5-5")
	want := "claude-opus-5-5 requires adaptive thinking or thinking.type=between_tools"
	if got := maskChannelMappedModel(c, msg); got != want {
		t.Fatalf("masked = %q, want %q", got, want)
	}

	rec := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec)
	SetChannelModelAlias(c2, "claude-opus-5-5", "claude-sonnet-5-5")
	writeGatewayErrorResponse(c2, 400, "invalid_request_error", msg)
	if body := rec.Body.String(); strings.Contains(body, "sonnet") || !strings.Contains(body, "claude-opus-5-5") {
		t.Fatalf("error body leaks mapped model: %s", body)
	}
}
