// Package hook speaks the pre-tool hook protocols of Claude Code, Codex and Gemini CLI.
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/somaz94/whatdies/internal/verdict"
)

// Deadline stays well under the installed hook timeout, so a slow check ends in a
// decision. Reaching that timeout lets the command run, unless Claude Code's entry has onFailure: block.
const Deadline = 20 * time.Second

const maxInput = 8 << 20

// watched are the tools whose input is a shell command.
var watched = map[string]bool{"Bash": true, "Monitor": true, "PowerShell": true}

// geminiShell is Gemini CLI's shell tool, its only one.
const geminiShell = "run_shell_command"

type input struct {
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
	Cwd           string `json:"cwd"`
	ToolInput     struct {
		Command string `json:"command"`
		DirPath string `json:"dir_path"`
	} `json:"tool_input"`
}

type output struct {
	HookSpecificOutput decision `json:"hookSpecificOutput"`
}

type decision struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// geminiOutput is a BeforeTool answer: Gemini CLI gives reason to the agent and
// shows systemMessage to the user.
type geminiOutput struct {
	Decision      string `json:"decision"`
	Reason        string `json:"reason"`
	SystemMessage string `json:"systemMessage"`
}

// Evaluator judges a command line.
type Evaluator func(ctx context.Context, command, cwd string) verdict.Verdict

// Agent is the coding agent whose hook protocol is spoken.
type Agent int

// Agents whatdies can be installed into.
const (
	Claude Agent = iota
	Codex
	Gemini
)

// codexAskAdvice replaces ask, which Codex treats as a failed hook and runs the command.
const codexAskAdvice = "This needs the user's approval, and a Codex hook cannot ask for it, so it was blocked instead. " +
	"Do not retry it in another form. Show the user what is listed above and ask them to run it in their own terminal if they want it."

// geminiAskAdvice replaces ask, which Gemini CLI turns into a prompt only in an
// interactive session: releases before v0.36.0 run the command, and a headless run may wait.
const geminiAskAdvice = "This needs the user's approval, and a Gemini CLI hook cannot be relied on to ask for it, so it was blocked instead. " +
	"Do not retry it in another form. Show the user what is listed above and ask them to run it in their own terminal if they want it."

// ErrBlocked follows a deny that must end in exit 2, which the caller does: Codex's on
// stderr, and Gemini CLI's on stdout, where a shell startup file that prints first
// breaks the JSON and only the exit code still blocks.
var ErrBlocked = errors.New("blocked")

// Run reads one hook event and writes the decision. Any failure to reach a verdict
// becomes ask (deny under Codex and Gemini CLI), because a clean exit without a decision lets the command run.
func Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, eval Evaluator, deadline time.Duration, agent Agent) error {
	agent, v := decide(ctx, stdin, eval, deadline, agent)
	return answer(stdout, stderr, v, agent)
}

// Refuse answers a failure found before the event is read, such as conflicting
// flags, the way Run answers a check that failed.
func Refuse(stdout, stderr io.Writer, agent Agent, problem string) error {
	return answer(stdout, stderr, verdict.AskBecause(problem), agent)
}

func answer(stdout, stderr io.Writer, v verdict.Verdict, agent Agent) error {
	switch agent {
	case Codex:
		return writeCodex(stderr, v)
	case Gemini:
		return writeGemini(stdout, stderr, v)
	}
	return write(stdout, v)
}

// decide also returns the agent to answer, which the event can override.
func decide(ctx context.Context, stdin io.Reader, eval Evaluator, deadline time.Duration, agent Agent) (Agent, verdict.Verdict) {
	in, problem := readEvent(stdin)
	// Only Gemini CLI sends BeforeTool, and `gemini hooks migrate` copies a Claude Code entry without --gemini.
	if in.HookEventName == "BeforeTool" {
		agent = Gemini
	}
	if problem != "" {
		return agent, verdict.AskBecause(problem)
	}
	shellTool, dir := watched[in.ToolName], in.Cwd
	if agent == Gemini {
		shellTool, dir = in.ToolName == geminiShell, geminiDir(in.Cwd, in.ToolInput.DirPath)
	}
	if !shellTool || in.ToolInput.Command == "" {
		return agent, verdict.Verdict{}
	}
	return agent, guarded(ctx, deadline, func(ctx context.Context) verdict.Verdict {
		return eval(ctx, in.ToolInput.Command, dir)
	})
}

// geminiDir is where Gemini CLI runs the command, path.resolve(cwd, dir_path). A
// relative dir_path with no cwd is left unknown rather than guessed.
func geminiDir(cwd, dirPath string) string {
	switch {
	case dirPath == "":
		return cwd
	case filepath.IsAbs(dirPath):
		return filepath.Clean(dirPath)
	case cwd == "":
		return ""
	}
	return filepath.Join(cwd, dirPath)
}

func readEvent(stdin io.Reader) (input, string) {
	var in input
	data, err := io.ReadAll(io.LimitReader(stdin, maxInput+1))
	if err != nil {
		return in, fmt.Sprintf("could not read the hook event: %v", err)
	}
	if len(data) > maxInput {
		return in, "the command is too large to read"
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return in, fmt.Sprintf("could not decode the hook event: %v", err)
	}
	return in, ""
}

// guarded turns a panic or a missed deadline into ask.
func guarded(ctx context.Context, deadline time.Duration, check func(context.Context) verdict.Verdict) verdict.Verdict {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	done := make(chan verdict.Verdict, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- verdict.AskBecause(fmt.Sprintf("internal error while checking this command: %v", r))
			}
		}()
		done <- check(ctx)
	}()
	select {
	case v := <-done:
		return v
	case <-ctx.Done():
		return verdict.AskBecause("the check did not finish in time, so what this command destroys is unknown")
	}
}

func write(w io.Writer, v verdict.Verdict) error {
	if v.Decision == verdict.None {
		return nil
	}
	return json.NewEncoder(w).Encode(output{decision{
		HookEventName:            "PreToolUse",
		PermissionDecision:       v.Decision.String(),
		PermissionDecisionReason: v.Message(),
	}})
}

func writeCodex(stderr io.Writer, v verdict.Verdict) error {
	switch v.Decision {
	case verdict.None:
		return nil
	case verdict.Ask:
		v = verdict.DenyBecause(codexAskAdvice, v.Reasons...)
	}
	if _, err := io.WriteString(stderr, v.Message()+"\n"); err != nil {
		return err
	}
	return ErrBlocked
}

// writeGemini falls back to stderr when stdout fails, since Gemini CLI reads stderr
// when stdout is empty.
func writeGemini(stdout, stderr io.Writer, v verdict.Verdict) error {
	if v.Decision == verdict.None {
		return nil
	}
	ask := v.Decision == verdict.Ask
	note := "whatdies blocked this command"
	if ask {
		v = verdict.DenyBecause(geminiAskAdvice, v.Reasons...)
		note += " because it needs your approval"
	}
	if len(v.Reasons) > 0 {
		note += ": " + strings.TrimRight(v.Reasons[0], ".")
	}
	note += "."
	if ask {
		note += " Run it in your own terminal if you want it."
	}
	out := geminiOutput{Decision: "deny", Reason: v.Message(), SystemMessage: note}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		if err2 := json.NewEncoder(stderr).Encode(out); err2 != nil {
			return errors.Join(err, err2)
		}
	}
	return ErrBlocked
}
