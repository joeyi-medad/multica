package agent

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDoubaoScript impersonates `doubao -p - --output-format stream-json`.
// It drains stdin first (the prompt arrives there), then replays the four frame
// shapes a real doubao 2.37.2 run produced, including the `[cli-chat]` stderr
// noise that must never be mistaken for protocol output.
func fakeDoubaoScript() string {
	return `#!/bin/sh
cat > /dev/null
echo '[cli-chat] {"level":"info","eventName":"cli_task_started"}' >&2
printf '%s\n' '{"type":"system","subtype":"init","session_id":"ses_doubao_1"}'
printf '%s\n' '[cli-chat] not json on stdout'
printf '%s\n' '{"type":"stream_event","session_id":"ses_doubao_1","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}}'
printf '%s\n' '{"type":"assistant","session_id":"ses_doubao_1","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"OK"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"ses_doubao_1","result":{"type":"text","content":"OK"},"tool_calls_truncated":false}'
`
}

func TestDoubaoExecuteStreamsTextAndResult(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "doubao")
	writeTestExecutable(t, fakePath, []byte(fakeDoubaoScript()))

	backend, err := New("doubao", Config{ExecutablePath: fakePath, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("new doubao backend: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	session, err := backend.Execute(ctx, "say OK", ExecOptions{Timeout: 30 * time.Second, Cwd: t.TempDir()})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}

	var streamed strings.Builder
	for msg := range session.Messages {
		if msg.Type == MessageText {
			streamed.WriteString(msg.Content)
		}
	}
	result := <-session.Result

	if result.Status != "completed" {
		t.Fatalf("status = %q, error = %q", result.Status, result.Error)
	}
	if result.Output != "OK" {
		t.Errorf("output = %q, want %q", result.Output, "OK")
	}
	if result.SessionID != "ses_doubao_1" {
		t.Errorf("session id = %q, want ses_doubao_1", result.SessionID)
	}
	// Deltas carry the text, so the assistant frame must not repeat it.
	if streamed.String() != "OK" {
		t.Errorf("streamed text = %q, want exactly one %q", streamed.String(), "OK")
	}
}

func TestDoubaoResultText(t *testing.T) {
	cases := map[string]string{
		`{"type":"text","content":"hello"}`: "hello",
		`"plain string"`:                    "plain string",
		`{"type":"text"}`:                   "",
		`{}`:                                "",
		``:                                  "",
		`{"type":"tool_use"}`:               "",
	}
	for raw, want := range cases {
		if got := doubaoResultText([]byte(raw)); got != want {
			t.Errorf("doubaoResultText(%s) = %q, want %q", raw, got, want)
		}
	}
}

func TestDoubaoBuildArgsPutsNativeOptionsFirst(t *testing.T) {
	args := buildDoubaoArgs(ExecOptions{Cwd: "/work", Model: "Doubao-Seed-2.1-Pro", ResumeSessionID: "ses_1"})

	joined := strings.Join(args, " ")
	for _, want := range []string{"-C /work", "--resume ses_1", "--model Doubao-Seed-2.1-Pro", "-p -", "--output-format stream-json", "--permission-mode always_allow"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
	// The prompt placeholder must come after every native option.
	if strings.Index(joined, "-p -") < strings.Index(joined, "--resume") {
		t.Errorf("prompt placeholder precedes --resume in %q", joined)
	}
}