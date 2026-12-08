// Package install adds and removes the hook in a Claude Code settings file, a Codex
// hooks.json or a Gemini CLI settings file.
package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// marker identifies an entry as ours; matching on the binary path would miss
	// one left behind by a moved or removed binary.
	marker  = "# managed by whatdies"
	matcher = "Bash|Monitor|PowerShell"
	timeout = 30
	// codexTimeout leaves room for the user's shell to start, which counts against it,
	// since a Codex hook that times out lets the command run.
	codexTimeout = 120
	// geminiTimeout is in milliseconds, Gemini CLI's own default and well above
	// hook.Deadline, since a Gemini CLI hook that times out lets the command run.
	geminiTimeout = 60000
)

const (
	preToolUse = "PreToolUse"
	beforeTool = "BeforeTool"
)

// HookCommand returns the Claude Code command to install. A hook that crashes or whose
// binary is gone would otherwise let the command run, so failure exits 2.
func HookCommand(binary string) string {
	return fmt.Sprintf(`%s hook || { echo 'whatdies hook failed. Reinstall it, or remove its PreToolUse entry from your Claude Code settings.' >&2; exit 2; } %s`,
		quote(binary), marker)
}

// CodexHookCommand returns the Codex command, run through /bin/sh whatever the user's
// shell: Codex blocks only on exit 2 with stderr, and fish reads \' inside single
// quotes as an escape, so the path may hold no quote, backslash, $ or backtick.
func CodexHookCommand(binary string) (string, error) {
	if strings.ContainsAny(binary, "'\"\\$`") {
		return "", fmt.Errorf("the path %q holds a quote, backslash, $ or backtick, which the Codex hook command cannot carry", binary)
	}
	// Exit 2 is whatdies blocking, but the line still goes out: Codex needs stderr.
	inner := fmt.Sprintf(`"%s" hook --codex || { if [ $? -eq 2 ]; then echo "whatdies: the command did not run." >&2; else echo "whatdies hook failed, so the command was blocked. Reinstall it, or remove its PreToolUse entry from your Codex hooks.json." >&2; fi; exit 2; }`, binary)
	return "/bin/sh -c '" + inner + "' " + marker, nil
}

// geminiFailure is the deny printed when whatdies gives no answer of its own, with its exit
// code for each %s. It is a printf format inside single quotes: no single quote or backslash.
const geminiFailure = `{"decision":"deny",` +
	`"reason":"Blocked by the whatdies safety hook. The command did not run, because the hook failed (exit %s) before it could check it. ` +
	`Do not retry it in another form. Tell the user to reinstall whatdies or remove its BeforeTool entry from the Gemini CLI settings.",` +
	`"systemMessage":"whatdies hook failed (exit %s), so the command was blocked. Reinstall it, or remove its BeforeTool entry from your Gemini CLI settings."}`

// GeminiHookCommand returns the command Gemini CLI runs with bash -c. Gemini runs the
// tool on exit 2 with no output, so whatdies' answer passes through only as a block
// (exit 2 with output) or silence (exit 0), and anything else prints a deny.
func GeminiHookCommand(binary string) (string, error) {
	if strings.Contains(binary, "$") {
		return "", fmt.Errorf("the path %q holds a $, which Gemini CLI may replace in the hook command before bash reads it", binary)
	}
	// __whatdies_ names only: Gemini CLI fills other $NAMEs in settings from its environment and .env files.
	// || rather than ;, so that a set -e in $BASH_ENV cannot exit before the deny.
	return fmt.Sprintf(`__whatdies_rc=0; __whatdies_out=$(%s hook --gemini) || __whatdies_rc=$?; `+
		`if [ "$__whatdies_rc" -eq 0 ] && [ -z "$__whatdies_out" ]; then exit 0; fi; `+
		`if [ "$__whatdies_rc" -eq 2 ] && [ -n "$__whatdies_out" ]; then printf '%%s\n' "$__whatdies_out"; exit 2; fi; `+
		`printf '%s\n' "$__whatdies_rc" "$__whatdies_rc"; exit 2 %s`, quote(binary), geminiFailure, marker), nil
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// member is one key of a JSON object. Settings files are edited by people, so
// keys keep their order and a rewrite stays a small diff.
type member struct {
	key   string
	value json.RawMessage
}

type object []member

func parseObject(raw []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("expected a JSON object")
	}
	var out object
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name := key.(string)
		// The agents' JSON.parse keeps the last of two equal keys, while get and set edit the first.
		if seen[name] {
			return nil, fmt.Errorf("the key %q appears twice", name)
		}
		seen[name] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		out = append(out, member{name, value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	// Rewriting the file would silently drop whatever follows the object.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON object")
	}
	return out, nil
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := marshal(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (o object) get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

func (o object) set(key string, value json.RawMessage) object {
	for i, m := range o {
		if m.key == key {
			o[i].value = value
			return o
		}
	}
	return append(o, member{key, value})
}

func (o object) without(key string) object {
	out := make(object, 0, len(o))
	for _, m := range o {
		if m.key != key {
			out = append(out, m)
		}
	}
	return out
}

// marshal does not escape <, > and &, which appear in the hook command and
// would make it unreadable in the settings file.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// withoutOurs drops our hooks from an event's list, keeping anything else that
// shares an entry with them.
func withoutOurs(event string, entries []json.RawMessage) ([]json.RawMessage, bool, error) {
	out := make([]json.RawMessage, 0, len(entries))
	removed := false
	for _, raw := range entries {
		entry, err := parseObject(raw)
		if err != nil {
			return nil, false, fmt.Errorf("a %s entry is not an object: %w", event, err)
		}
		list, ok := entry.get("hooks")
		if !ok {
			out = append(out, raw)
			continue
		}
		var hooks []json.RawMessage
		if err := json.Unmarshal(list, &hooks); err != nil {
			return nil, false, fmt.Errorf("a %s entry has invalid hooks: %w", event, err)
		}
		kept := hooks[:0:0]
		for _, h := range hooks {
			if bytes.Contains(h, []byte(marker)) {
				removed = true
				continue
			}
			kept = append(kept, h)
		}
		switch {
		case len(kept) == len(hooks):
			out = append(out, raw)
		case len(kept) > 0:
			value, err := marshal(kept)
			if err != nil {
				return nil, false, err
			}
			rewritten, err := marshal(entry.set("hooks", value))
			if err != nil {
				return nil, false, err
			}
			out = append(out, rewritten)
		}
	}
	return out, removed, nil
}

func load(path, event string) (object, []json.RawMessage, object, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return object{}, nil, object{}, nil
	}
	top, err := parseObject(raw)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	hooks := object{}
	if value, ok := top.get("hooks"); ok {
		if hooks, err = parseObject(value); err != nil {
			return nil, nil, nil, fmt.Errorf("%s: hooks: %w", path, err)
		}
	}
	var entries []json.RawMessage
	if value, ok := hooks.get(event); ok {
		if err := json.Unmarshal(value, &entries); err != nil {
			return nil, nil, nil, fmt.Errorf("%s: hooks.%s: %w", path, event, err)
		}
	}
	return top, entries, hooks, nil
}

func save(path, event string, top, hooks object, entries []json.RawMessage) error {
	if len(entries) > 0 {
		value, err := marshal(entries)
		if err != nil {
			return err
		}
		hooks = hooks.set(event, value)
	} else {
		hooks = hooks.without(event)
	}
	if len(hooks) > 0 {
		value, err := marshal(hooks)
		if err != nil {
			return err
		}
		top = top.set("hooks", value)
	} else {
		top = top.without("hooks")
	}
	compact, err := marshal(top)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, compact, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	return writeAtomic(path, pretty.Bytes())
}

// writeAtomic follows a symlink first: settings kept in a dotfiles repository
// are usually linked, and a rename would replace the link with a plain file.
func writeAtomic(path string, data []byte) error {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
		if err := backup(path); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".whatdies-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// backup keeps the file as it was before whatdies first touched it.
func backup(path string) error {
	dst := path + ".whatdies.bak"
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, src); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Install adds the hook to the Claude Code settings file at path, replacing any earlier one.
func Install(path, binary string) error {
	return add(path, preToolUse, nil, map[string]any{
		"matcher": matcher,
		"hooks": []map[string]any{{
			"type":      "command",
			"command":   HookCommand(binary),
			"timeout":   timeout,
			"onFailure": "block",
		}},
	})
}

// InstallCodex adds the hook to the Codex hooks.json at path, replacing any earlier one.
// Codex has no onFailure setting: the command itself turns a failure into exit 2.
func InstallCodex(path, binary string) error {
	command, err := CodexHookCommand(binary)
	if err != nil {
		return err
	}
	return add(path, preToolUse, nil, map[string]any{
		"matcher": "^Bash$",
		"hooks": []map[string]any{{
			"type":          "command",
			"command":       command,
			"timeout":       codexTimeout,
			"statusMessage": "whatdies: checking what this command would destroy",
		}},
	})
}

// InstallGemini adds the hook to the Gemini CLI settings file at path, replacing any
// earlier one. Gemini CLI has no onFailure setting: the command itself turns a failure into a deny.
func InstallGemini(path, binary string) error {
	command, err := GeminiHookCommand(binary)
	if err != nil {
		return err
	}
	return add(path, beforeTool, geminiSkips, map[string]any{
		"matcher": "^run_shell_command$",
		"hooks": []map[string]any{{
			"type":    "command",
			"command": command,
			"name":    "whatdies",
			"timeout": geminiTimeout,
		}},
	})
}

// geminiSkips explains why Gemini CLI would never run the hook under these settings.
func geminiSkips(top object) error {
	raw, ok := top.get("hooksConfig")
	if !ok {
		return nil
	}
	config, err := parseObject(raw)
	if err != nil {
		return fmt.Errorf("hooksConfig: %w", err)
	}
	if enabled, ok := config.get("enabled"); ok && bytes.Equal(bytes.TrimSpace(enabled), []byte("false")) {
		return errors.New("hooksConfig.enabled is false, so Gemini CLI runs no hooks at all. Set it to true or remove it first")
	}
	if list, ok := config.get("disabled"); ok {
		var names []string
		if err := json.Unmarshal(list, &names); err != nil {
			return fmt.Errorf("hooksConfig.disabled: %w", err)
		}
		if slices.Contains(names, "whatdies") {
			return errors.New("hooksConfig.disabled lists whatdies, so Gemini CLI would never run this hook. " +
				"Remove it from that list first, or, if the hook is already installed, run /hooks enable whatdies in Gemini CLI")
		}
	}
	return nil
}

// add replaces our entry under event, after refuse, if given, has found nothing wrong with the file.
func add(path, event string, refuse func(object) error, ours map[string]any) error {
	top, entries, hooks, err := load(path, event)
	if err != nil {
		return err
	}
	if refuse != nil {
		if err := refuse(top); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	entries, _, err = withoutOurs(event, entries)
	if err != nil {
		return err
	}
	entry, err := marshal(ours)
	if err != nil {
		return err
	}
	return save(path, event, top, hooks, append(entries, entry))
}

// Uninstall removes the hook from a Claude Code or Codex file and reports whether one was present.
func Uninstall(path string) (bool, error) { return uninstall(path, preToolUse) }

// UninstallGemini removes the hook from a Gemini CLI settings file and reports whether one was present.
func UninstallGemini(path string) (bool, error) { return uninstall(path, beforeTool) }

func uninstall(path, event string) (bool, error) {
	top, entries, hooks, err := load(path, event)
	if err != nil {
		return false, err
	}
	entries, removed, err := withoutOurs(event, entries)
	if err != nil || !removed {
		return false, err
	}
	return true, save(path, event, top, hooks, entries)
}

// VerifyCodex runs command the way Codex may, with shell both plainly and as a login
// shell, on a command whatdies always denies. A startup file that exits, swaps the
// shell or breaks the exit code would make Codex run what the hook meant to stop.
func VerifyCodex(ctx context.Context, command, shell string) error {
	event, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]string{"command": "terraform destroy"},
		"cwd":             os.TempDir(),
	})
	if err != nil {
		return err
	}
	for _, flag := range []string{"-c", "-lc"} {
		cmd := exec.CommandContext(ctx, shell, flag, command)
		cmd.Stdin = bytes.NewReader(event)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = io.Discard, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || strings.TrimSpace(stderr.String()) == "" {
			return fmt.Errorf("under %s %s the hook did not block a command it denies, so Codex would run it", shell, flag)
		}
	}
	return nil
}

// verifyWaitDelay bounds how long VerifyGemini waits for the hook's output to close once
// bash has exited; tests shorten it.
var verifyWaitDelay = 5 * time.Second

// VerifyGemini runs command as Gemini CLI does, with bash -c from an empty directory, on
// a command whatdies always denies and on one it leaves alone. A $BASH_ENV file that
// exits or prints would make Gemini run what the hook meant to stop, or read its output
// as the hook's answer to every command.
func VerifyGemini(ctx context.Context, command string) error {
	dir, err := os.MkdirTemp("", "whatdies-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	hint := ""
	if file := os.Getenv("BASH_ENV"); file != "" {
		hint = fmt.Sprintf(". bash reads %s ($BASH_ENV) first", file)
	}
	// ls first: output from $BASH_ENV shows there, and would also spoil the deny check.
	for _, c := range []struct {
		command string
		deny    bool
	}{{"ls", false}, {"terraform destroy", true}} {
		event, err := json.Marshal(map[string]any{
			"hook_event_name": "BeforeTool",
			"tool_name":       "run_shell_command",
			"tool_input":      map[string]string{"command": c.command},
			"cwd":             dir,
		})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "bash", "-c", command)
		cmd.Dir, cmd.Stdin, cmd.WaitDelay = dir, bytes.NewReader(event), verifyWaitDelay
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		code := 0
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			switch {
			case errors.Is(err, exec.ErrWaitDelay):
				return fmt.Errorf("under bash -c a process the hook started kept its output open after it exited, so Gemini CLI would wait out the hook's timeout and run the command%s", hint)
			case errors.As(err, &exit):
				code = exit.ExitCode()
			default:
				return fmt.Errorf("bash, which Gemini CLI runs hooks with, did not start: %w", err)
			}
		}
		decision, fromJSON := geminiReads(code, stdout.String(), stderr.String())
		out := strings.TrimSpace(stdout.String() + stderr.String())
		switch {
		case !c.deny && (code != 0 || out != ""):
			return fmt.Errorf("under bash -c the hook exited %d and printed %.120q for %q, which it leaves alone, and Gemini CLI would take that as its answer to every command%s", code, out, c.command, hint)
		case c.deny && (code != 2 || !fromJSON || decision != "deny"):
			return fmt.Errorf("under bash -c the hook gave no deny Gemini CLI could read for %q, which it always denies (exit %d, output %.120q)%s", c.command, code, out, hint)
		}
	}
	return nil
}

// geminiReads returns the decision Gemini CLI takes from a hook's result and whether it came
// from JSON. It mirrors executeCommandHook in google-gemini/gemini-cli
// packages/core/src/hooks/hookRunner.ts as read on 2026-12-08: no output decides nothing, even
// on exit 2; a JSON object decides whatever the exit code; other text allows on exit 0 or 1
// and denies on any other code.
func geminiReads(code int, stdout, stderr string) (string, bool) {
	text := strings.TrimSpace(stdout)
	if text == "" {
		text = strings.TrimSpace(stderr)
	}
	if text == "" {
		return "", false
	}
	var parsed any
	err := json.Unmarshal([]byte(text), &parsed)
	if s, ok := parsed.(string); err == nil && ok {
		err = json.Unmarshal([]byte(s), &parsed)
	}
	if err != nil {
		// A process killed by a signal has no code, which Gemini reads as 0.
		if code == 0 || code == 1 || code == -1 {
			return "allow", false
		}
		return "deny", false
	}
	object, _ := parsed.(map[string]any)
	decision, _ := object["decision"].(string)
	return decision, true
}
