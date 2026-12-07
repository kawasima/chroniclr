// Package claudecode adapts Claude Code hook events to Chroniclr.
//
// Every handler fails open: whatever goes wrong, the hook exits 0 and the
// agent's work continues. Hooks only ever add context or ask the agent to
// read a decision first; they never approve a tool call.
package claudecode

import (
	"encoding/json"
	"fmt"
)

// Input is the subset of the hook input Chroniclr reads. Unknown fields are ignored.
type Input struct {
	SessionID      string          `json:"session_id"`
	Cwd            string          `json:"cwd"`
	HookEventName  string          `json:"hook_event_name"`
	Source         string          `json:"source"`
	AgentID        string          `json:"agent_id"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	ToolResponse   json.RawMessage `json:"tool_response"`
	StopHookActive bool            `json:"stop_hook_active"`
}

type fileToolInput struct {
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
}

// filePath returns the file of a tool that edits or reads one. An input it
// cannot read is an error, not a tool without a file.
func (in *Input) filePath() (string, error) {
	var t fileToolInput
	if err := json.Unmarshal(in.ToolInput, &t); err != nil {
		return "", fmt.Errorf("read the input of %s: %w", in.ToolName, err)
	}
	if t.FilePath != "" {
		return t.FilePath, nil
	}
	return t.NotebookPath, nil
}

type bashInput struct {
	Command string `json:"command"`
}

func (in *Input) bashCommand() (string, error) {
	var b bashInput
	if err := json.Unmarshal(in.ToolInput, &b); err != nil {
		return "", fmt.Errorf("read the input of %s: %w", in.ToolName, err)
	}
	return b.Command, nil
}

type bashResponse struct {
	Stdout      string `json:"stdout"`
	Interrupted bool   `json:"interrupted"`
}

func (in *Input) bashStdout() string {
	var r bashResponse
	if json.Unmarshal(in.ToolResponse, &r) != nil || r.Interrupted {
		return ""
	}
	return r.Stdout
}

// output is the JSON a hook prints on stdout.
type output struct {
	HookSpecificOutput *specificOutput `json:"hookSpecificOutput,omitempty"`
	Decision           string          `json:"decision,omitempty"`
	Reason             string          `json:"reason,omitempty"`
	SystemMessage      string          `json:"systemMessage,omitempty"`
}

type specificOutput struct {
	HookEventName            string `json:"hookEventName"`
	AdditionalContext        string `json:"additionalContext,omitempty"`
	PermissionDecision       string `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
}

func addContext(event, text string) *output {
	return &output{HookSpecificOutput: &specificOutput{HookEventName: event, AdditionalContext: text}}
}

func deny(reason string) *output {
	return &output{HookSpecificOutput: &specificOutput{
		HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: reason,
	}}
}
