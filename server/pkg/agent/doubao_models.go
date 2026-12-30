package agent

// Doubao model discovery. The Doubao CLI enumerates the signed-in account's
// catalog with `doubao model list --output-format json`, which prints a single
// stream-json `result` frame on stdout:
//
//	{"type":"result","subtype":"success","is_error":false,
//	 "result":{"type":"model_list","models":[
//	   {"id":"seed-2-2-preview","name":"豆包 2.2 Turbo","is_default":false,
//	    "efforts":["low","medium","high"],"default_effort":"high"}]}}
//
// It is the same protocol family the task path speaks (`-p - --output-format
// stream-json`), so the parser only has to pick the `result` frame out of the
// stream and ignore any `[cli-chat]` diagnostic noise. Each model's `efforts`
// list and `default_effort` become its thinking catalog, which makes the
// effort picker work for Doubao exactly as it does for Claude/Codex.
//
// There is no safe static fallback: model IDs are account-specific, so a
// failed discovery returns an error and the UI degrades to manual entry.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// doubaoModelListTimeout bounds `doubao model list`. The command needs the
// logged-in account (and may refresh its model registry over the network), so
// allow more than the purely local enumeration commands.
const doubaoModelListTimeout = 20 * time.Second

// doubaoEffortLabels maps the CLI's raw effort tokens to display labels.
var doubaoEffortLabels = map[string]string{
	"none":    "Off",
	"minimal": "Minimal",
	"low":     "Low",
	"medium":  "Medium",
	"high":    "High",
	"xhigh":   "Extra high",
	"max":     "Max",
}

// discoverDoubaoModels enumerates the models `doubao model list` reports for
// the signed-in account.
func discoverDoubaoModels(ctx context.Context, runtimeCmd Command) ([]Model, error) {
	if runtimeCmd.Path == "" {
		runtimeCmd.Path = doubaoProviderLabel
	}
	if _, err := exec.LookPath(runtimeCmd.Path); err != nil {
		return nil, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, doubaoModelListTimeout)
	defer cancel()
	cmd := runtimeCmd.exec(runCtx, "model", "list", "--output-format", "json")
	hideAgentWindow(cmd)
	out, err := outputOwned(cmd, runtimeCmd.logger)
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				return nil, fmt.Errorf("doubao model list: %s", msg)
			}
		}
		return nil, fmt.Errorf("doubao model list: %w", err)
	}
	return parseDoubaoModels(string(out))
}

// doubaoModelWire is one entry of the `result.models` array.
type doubaoModelWire struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	IsDefault     bool     `json:"is_default"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"default_effort"`
}

// doubaoResultFrame is the stream-json frame that carries the model list.
// Doubao's `result` is an object (unlike Claude Code's bare-string result), so
// the fields we need live under `result`.
type doubaoResultFrame struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  struct {
		Type    string            `json:"type"`
		Models  []doubaoModelWire `json:"models"`
		Message string            `json:"message"`
	} `json:"result"`
	Error string `json:"error"`
}

// parseDoubaoModels turns `doubao model list --output-format json` stdout into
// Model entries. Lines that are not JSON (diagnostic noise) or are not the
// terminal `result` frame are skipped. A failed or empty result is an error so
// the caller never caches an empty catalog as authoritative.
func parseDoubaoModels(output string) ([]Model, error) {
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	sawResult := false
	var models []Model
	seen := map[string]bool{}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var frame doubaoResultFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			continue
		}
		if frame.Type != "result" {
			continue
		}
		sawResult = true
		if frame.IsError || (frame.Subtype != "" && frame.Subtype != "success") {
			msg := strings.TrimSpace(frame.Error)
			if msg == "" {
				msg = strings.TrimSpace(frame.Result.Message)
			}
			if msg == "" {
				msg = "model list failed"
			}
			return nil, fmt.Errorf("doubao model list: %s", msg)
		}
		if frame.Result.Type != "" && frame.Result.Type != "model_list" {
			continue
		}
		for _, wire := range frame.Result.Models {
			id := strings.TrimSpace(wire.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			label := strings.TrimSpace(wire.Name)
			if label == "" {
				label = id
			}
			models = append(models, Model{
				ID:       id,
				Label:    label,
				Provider: doubaoProviderLabel,
				Default:  wire.IsDefault,
				Thinking: doubaoThinking(wire.Efforts, wire.DefaultEffort),
			})
		}
	}
	if !sawResult {
		return nil, errors.New("doubao model list: no result frame in output")
	}
	if len(models) == 0 {
		return nil, errors.New("doubao model list: catalog is empty")
	}
	return models, nil
}

// doubaoThinking converts a model's effort vocabulary into the thinking
// catalog. It returns nil when the CLI advertised no efforts, which hides the
// effort picker for that model.
func doubaoThinking(efforts []string, defaultEffort string) *ModelThinking {
	if len(efforts) == 0 {
		return nil
	}
	levels := make([]ThinkingLevel, 0, len(efforts))
	seen := map[string]bool{}
	for _, raw := range efforts {
		value := strings.ToLower(strings.TrimSpace(raw))
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		label := doubaoEffortLabels[value]
		if label == "" {
			label = value
		}
		levels = append(levels, ThinkingLevel{Value: value, Label: label})
	}
	if len(levels) == 0 {
		return nil
	}
	return &ModelThinking{
		SupportedLevels: levels,
		DefaultLevel:    strings.ToLower(strings.TrimSpace(defaultEffort)),
	}
}