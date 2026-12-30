package agent

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// doubaoModelListOutput mirrors what doubao 2.37.2 prints for
// `doubao model list --output-format json`: diagnostic noise on stderr (never
// captured here) and one result frame whose `result` is a model_list object.
const doubaoModelListOutput = `{"type":"result","subtype":"success","is_error":false,"result":{"type":"model_list","models":[{"id":"9","name":"Auto","is_default":false,"efforts":["low","medium","high"],"default_effort":"medium"},{"id":"person-deepseek-v4-1-flash-261017","name":"DeepSeek V4.1 Flash","is_default":true,"efforts":["low","medium","high","xhigh","max"],"default_effort":"high"}]}}`

func TestParseDoubaoModels(t *testing.T) {
	t.Parallel()

	output := strings.Join([]string{
		"[cli-chat] not json noise",
		`{"type":"system","subtype":"init","session_id":"ses_1"}`,
		doubaoModelListOutput,
	}, "\n")

	got, err := parseDoubaoModels(output)
	if err != nil {
		t.Fatalf("parseDoubaoModels error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("parseDoubaoModels len = %d, want 2 (%+v)", len(got), got)
	}
	wantFirst := Model{
		ID:       "9",
		Label:    "Auto",
		Provider: "doubao",
		Thinking: &ModelThinking{
			SupportedLevels: []ThinkingLevel{
				{Value: "low", Label: "Low"},
				{Value: "medium", Label: "Medium"},
				{Value: "high", Label: "High"},
			},
			DefaultLevel: "medium",
		},
	}
	if !reflect.DeepEqual(got[0], wantFirst) {
		t.Errorf("model[0] = %+v, want %+v", got[0], wantFirst)
	}
	if !got[1].Default {
		t.Errorf("model[1].Default = false, want true (is_default)")
	}
	if got[1].Label != "DeepSeek V4.1 Flash" {
		t.Errorf("model[1].Label = %q", got[1].Label)
	}
	if got[1].Thinking == nil || got[1].Thinking.DefaultLevel != "high" || len(got[1].Thinking.SupportedLevels) != 5 {
		t.Errorf("model[1].Thinking = %+v, want 5 levels defaulting to high", got[1].Thinking)
	}
	if got[1].Thinking.SupportedLevels[3].Label != "Extra high" {
		t.Errorf("xhigh label = %q, want Extra high", got[1].Thinking.SupportedLevels[3].Label)
	}
}

func TestParseDoubaoModelsErrors(t *testing.T) {
	t.Parallel()

	if _, err := parseDoubaoModels(""); err == nil {
		t.Error("empty output: want error, got nil")
	}
	if _, err := parseDoubaoModels(`{"type":"system","subtype":"init"}`); err == nil {
		t.Error("no result frame: want error, got nil")
	}
	if _, err := parseDoubaoModels(`{"type":"result","subtype":"success","is_error":false,"result":{"type":"model_list","models":[]}}`); err == nil {
		t.Error("empty catalog: want error, got nil")
	}
	errFrame := `{"type":"result","subtype":"error","is_error":true,"error":"auth_unavailable: run doubao login"}`
	_, err := parseDoubaoModels(errFrame)
	if err == nil || !strings.Contains(err.Error(), "auth_unavailable") {
		t.Errorf("error frame: err = %v, want auth_unavailable", err)
	}
}

func TestDiscoverDoubaoModelsRunsModelList(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "doubao")
	// Record argv so the test also pins the invocation shape: `model list
	// --output-format json` (the CLI rejects --output-format before the
	// business argument, so the order matters).
	script := `#!/bin/sh
printf '%s\n' "$*" > "$(dirname "$0")/argv.txt"
printf '%s\n' '` + doubaoModelListOutput + `'
`
	writeTestExecutable(t, fakePath, []byte(script))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	catalog, err := ListModels(ctx, "doubao", Command{Path: fakePath})
	if err != nil {
		t.Fatalf("ListModels(doubao) error = %v", err)
	}
	if len(catalog.Models) != 2 || catalog.Models[0].ID != "9" || catalog.Models[0].Label != "Auto" {
		t.Fatalf("ListModels(doubao) = %+v, want 2 models starting with 9/Auto", catalog.Models)
	}
}