package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// doubaoBackend drives Doubao's native non-interactive JSON protocol:
//
//	doubao -C <cwd> --resume <id> -p - --output-format stream-json
//
// The prompt travels on stdin (`-p -` reads the pipe as the whole prompt), so an
// arbitrarily large or quote-heavy prompt never has to survive argv. Doubao
// writes its diagnostics to stderr as `[cli-chat] {...}` lines and keeps stdout
// for protocol frames, which match the familiar four shapes:
//
//	{"type":"system","subtype":"init","session_id":"…"}
//	{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"…"}}}
//	{"type":"assistant","message":{"content":[{"type":"text","text":"…"}]}}
//	{"type":"result","subtype":"success","is_error":false,"result":{"type":"text","content":"…"}}
//
// The one deliberate difference from Claude Code's stream-json is the terminal
// frame: `result` is an object ({type,content}), not a bare string.
type doubaoBackend struct{ cfg Config }

const doubaoProviderLabel = "doubao"

// doubaoBlockedArgs are owned by Multica: the prompt, the working directory, the
// session pointer, the output mode and the permission mode are all decided by
// the daemon, so custom args must not restate them.
var doubaoBlockedArgs = map[string]blockedArgMode{
	"-p":                blockedWithValue,
	"-C":                blockedWithValue,
	"--resume":          blockedWithValue,
	"--output-format":   blockedWithValue,
	"--json":            blockedStandalone,
	"--model":           blockedWithValue,
	"--effort":          blockedWithValue,
	"--permission-mode": blockedWithValue,
	"--dangerously-bypass-approvals-and-sandbox": blockedStandalone,
	"--service-start": blockedStandalone,
	"--service-stop":  blockedStandalone,
}

// buildDoubaoArgs assembles the argv for one headless turn. Native options must
// precede the first business argument (`-p`), so ordering here is load-bearing:
// -C, then session/model, then the prompt placeholder, then output options.
func buildDoubaoArgs(opts ExecOptions) []string {
	args := make([]string, 0, 10)
	if opts.Cwd != "" {
		args = append(args, "-C", opts.Cwd)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--resume", opts.ResumeSessionID)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	args = append(args, "-p", "-", "--output-format", "stream-json")
	// A headless run cannot answer an approval prompt, so approval is
	// daemon-owned exactly as --yolo is for Qwen and
	// --dangerously-bypass-approvals-and-sandbox is for Claude.
	args = append(args, "--permission-mode", "always_allow")
	return args
}

func (b *doubaoBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	execName := b.cfg.ExecutablePath
	if execName == "" {
		execName = doubaoProviderLabel
	}
	lookedUp, err := exec.LookPath(execName)
	if err != nil {
		return nil, fmt.Errorf("doubao executable not found at %q: %w", execName, err)
	}

	runCtx, cancel := runContext(ctx, opts.Timeout)
	args := buildDoubaoArgs(opts)
	args = append(args, filterCustomArgs(opts.ExtraArgs, doubaoBlockedArgs, b.cfg.Logger)...)
	args = append(args, filterCustomArgs(opts.CustomArgs, doubaoBlockedArgs, b.cfg.Logger)...)

	cmd := b.cfg.commandAt(lookedUp).exec(runCtx, args...)
	hideAgentWindow(cmd)
	cmd.Env = buildEnv(b.cfg.Env)
	b.cfg.logAgentCommand(cmd, newAgentCommandLogArgs(args))
	cmd.WaitDelay = 10 * time.Second
	cmd.Dir = opts.Cwd

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("doubao stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("doubao stdin pipe: %w", err)
	}
	var closeStdinOnce sync.Once
	closeStdin := func() { closeStdinOnce.Do(func() { _ = stdin.Close() }) }
	stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[doubao:stderr] "), agentStderrTailBytes)
	cmd.Stderr = stderrBuf

	if err := startOwnedProcessTree(cmd, b.cfg.Logger); err != nil {
		closeStdin()
		cancel()
		return nil, fmt.Errorf("start doubao: %w", err)
	}
	b.cfg.Logger.Info("doubao started", "pid", cmd.Process.Pid, "cwd", opts.Cwd, "model", opts.Model)

	// Write the prompt from its own goroutine: a prompt larger than the pipe
	// buffer blocks until the child drains it, and the child cannot drain while
	// we are still here. Closing stdin is what ends the prompt — `-p -` reads to
	// EOF — so it is closed on every path.
	writeErrCh := make(chan error, 1)
	go func() {
		_, writeErr := io.WriteString(stdin, prompt)
		closeStdin()
		writeErrCh <- writeErr
	}()

	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)
	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)

		started := time.Now()
		state := doubaoStreamState{model: opts.Model, usage: make(map[string]TokenUsage)}
		go func() {
			<-runCtx.Done()
			closeStdin()
			_ = stdout.Close()
		}()

		scanner := newAgentStreamScanner(stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var event doubaoEvent
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				state.invalidEventCount++
				continue
			}
			state.eventCount++
			state.lastEventType = event.Type
			handleDoubaoEvent(event, msgCh, &state)
		}
		scanErr := scanner.Err()
		if scanErr != nil {
			_ = stdout.Close()
		}
		exitErr := cmd.Wait()
		releaseProcessGroup(cmd)
		duration := time.Since(started)

		writeErr := <-writeErrCh

		status, output, errMsg := finalizeStreamResult(doubaoProviderLabel, opts.Timeout, runCtx.Err(), writeErr, exitErr, state.sessionID, streamTerminalState{
			lastAssistantText: state.lastAssistantText,
			finalResultText:   state.finalResultText,
			sawResult:         state.sawResult,
			resultIsError:     state.resultIsError,
			scanErr:           scanErr,
		}, "")
		if errMsg != "" {
			errMsg = withAgentStderr(errMsg, doubaoProviderLabel, stderrBuf.Tail())
		}
		b.cfg.Logger.Info("doubao finished", "pid", cmd.Process.Pid, "status", status, "duration", duration.Round(time.Millisecond).String())
		resCh <- Result{
			Status: status, Output: output, Error: errMsg, DurationMs: duration.Milliseconds(),
			SessionID:      resolveSessionID(opts.ResumeSessionID, state.sessionID, status == "failed", errMsg),
			Usage:          state.usage,
			ResumeRejected: resumeWasRejected(opts.ResumeSessionID, state.sessionID, status == "failed", errMsg),
		}
	}()

	return &Session{Messages: msgCh, Result: resCh}, nil
}

type doubaoEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Message   *doubaoMessage  `json:"message,omitempty"`
	Event     *doubaoNested   `json:"event,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
}

type doubaoMessage struct {
	Content []doubaoBlock `json:"content"`
}

type doubaoBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// doubaoNested is the inner payload of a stream_event frame.
type doubaoNested struct {
	Type  string `json:"type"`
	Delta struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
}

type doubaoStreamState struct {
	sessionID, model, lastAssistantText, finalResultText, lastEventType string
	sawResult, resultIsError                                            bool
	streamedText                                                        bool
	usage                                                               map[string]TokenUsage
	eventCount, invalidEventCount                                       int
}

func handleDoubaoEvent(event doubaoEvent, ch chan<- Message, state *doubaoStreamState) {
	if event.SessionID != "" {
		state.sessionID = event.SessionID
	}
	switch event.Type {
	case "system":
		trySend(ch, Message{Type: MessageStatus, Status: "running", SessionID: state.sessionID})
	case "stream_event":
		if event.Event == nil || event.Event.Type != "content_block_delta" {
			return
		}
		if event.Event.Delta.Type != "text_delta" || event.Event.Delta.Text == "" {
			return
		}
		state.streamedText = true
		trySend(ch, Message{Type: MessageText, Content: event.Event.Delta.Text})
	case "assistant":
		text := doubaoMessageText(event.Message)
		if text != "" {
			state.lastAssistantText = text
		}
		// Emit only when no deltas arrived: with deltas the transcript is
		// already complete, and re-sending the whole message would duplicate it.
		if !state.streamedText && text != "" {
			trySend(ch, Message{Type: MessageText, Content: text})
		}
	case "result":
		state.sawResult = true
		state.resultIsError = event.IsError || (event.Subtype != "" && event.Subtype != "success")
		if text := doubaoResultText(event.Result); text != "" {
			state.finalResultText = text
		}
	}
}

func doubaoMessageText(msg *doubaoMessage) string {
	if msg == nil {
		return ""
	}
	var b strings.Builder
	for _, block := range msg.Content {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String()
}

// doubaoResultText reads the terminal frame's payload, which is normally
// {"type":"text","content":"…"} but is tolerated as a bare string so an older
// or newer CLI build degrades instead of losing the answer.
func doubaoResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var payload struct {
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &payload); err == nil {
		if payload.Content != "" && (payload.Type == "" || payload.Type == "text") {
			return payload.Content
		}
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return ""
}
