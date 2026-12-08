package hook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/somaz94/whatdies/internal/verdict"
)

func event(tool, command string) string {
	b, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": tool, "cwd": "/w",
		"tool_input": map[string]any{"command": command, "description": "x", "timeout": 1000},
	})
	return string(b)
}

func run(t *testing.T, in string, eval Evaluator, deadline time.Duration) map[string]string {
	t.Helper()
	var out strings.Builder
	if err := Run(context.Background(), strings.NewReader(in), &out, io.Discard, eval, deadline, Claude); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return nil
	}
	var doc struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	return doc.HookSpecificOutput
}

func fixed(v verdict.Verdict) Evaluator {
	return func(context.Context, string, string) verdict.Verdict { return v }
}

func TestNoDecisionWritesNothing(t *testing.T) {
	if got := run(t, event("Bash", "ls"), fixed(verdict.Verdict{}), time.Second); got != nil {
		t.Fatalf("got %v", got)
	}
}

func TestDecisionsMatchTheProtocol(t *testing.T) {
	got := run(t, event("Bash", "x"), fixed(verdict.DenyBecause("stop", "because")), time.Second)
	if got["hookEventName"] != "PreToolUse" || got["permissionDecision"] != "deny" {
		t.Fatalf("got %v", got)
	}
	if !strings.Contains(got["permissionDecisionReason"], "because") || !strings.Contains(got["permissionDecisionReason"], "stop") {
		t.Fatalf("reason = %q", got["permissionDecisionReason"])
	}
	if got := run(t, event("Bash", "x"), fixed(verdict.AskBecause("r")), time.Second); got["permissionDecision"] != "ask" {
		t.Fatalf("got %v", got)
	}
}

func TestNeverEmitsAllow(t *testing.T) {
	for _, v := range []verdict.Verdict{{}, verdict.AskBecause("a"), verdict.DenyBecause("", "d")} {
		if got := run(t, event("Bash", "x"), fixed(v), time.Second); got["permissionDecision"] == "allow" {
			t.Fatal("emitted allow")
		}
	}
}

func TestCommandAndDirectoryReachTheEvaluator(t *testing.T) {
	var command, cwd string
	eval := func(_ context.Context, c, d string) verdict.Verdict {
		command, cwd = c, d
		return verdict.Verdict{}
	}
	run(t, event("Monitor", "tail x"), eval, time.Second)
	if command != "tail x" || cwd != "/w" {
		t.Fatalf("command=%q cwd=%q", command, cwd)
	}
}

func TestOtherToolsAreIgnored(t *testing.T) {
	called := false
	eval := func(context.Context, string, string) verdict.Verdict {
		called = true
		return verdict.Verdict{}
	}
	for _, in := range []string{event("Edit", "x"), event("Bash", "")} {
		if got := run(t, in, eval, time.Second); got != nil {
			t.Fatalf("got %v", got)
		}
	}
	if called {
		t.Fatal("evaluator should not run")
	}
}

// Every path below would let the command run if it exited without a decision.
func TestFailuresBecomeAsk(t *testing.T) {
	panics := func(context.Context, string, string) verdict.Verdict { panic("boom") }
	hangs := func(ctx context.Context, _, _ string) verdict.Verdict {
		<-time.After(5 * time.Second)
		return verdict.Verdict{}
	}
	cases := []struct {
		name string
		in   string
		eval Evaluator
		want string
	}{
		{"bad json", "nope", fixed(verdict.Verdict{}), "decode"},
		{"empty", "", fixed(verdict.Verdict{}), "decode"},
		{"too large", strings.Repeat("x", maxInput+1), fixed(verdict.Verdict{}), "too large"},
		{"panic", event("Bash", "x"), panics, "internal error"},
		{"deadline", event("Bash", "x"), hangs, "did not finish"},
	}
	for _, c := range cases {
		got := run(t, c.in, c.eval, 20*time.Millisecond)
		if got["permissionDecision"] != "ask" || !strings.Contains(got["permissionDecisionReason"], c.want) {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

func TestUnreadableStdinIsAsk(t *testing.T) {
	var out strings.Builder
	if err := Run(context.Background(), failingReader{}, &out, io.Discard, fixed(verdict.Verdict{}), time.Second, Claude); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"ask"`) {
		t.Fatalf("out = %s", out.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

func TestWriteFailureIsReturned(t *testing.T) {
	err := Run(context.Background(), strings.NewReader(event("Bash", "x")), failingWriter{}, io.Discard, fixed(verdict.AskBecause("a")), time.Second, Claude)
	if err == nil {
		t.Fatal("want error, so the installed command exits 2")
	}
}

func TestCodexGetsADenyOnStderrOrNothing(t *testing.T) {
	cases := map[string]struct {
		in      string
		eval    Evaluator
		blocked bool
		want    string
	}{
		"none":       {event("Bash", "ls"), fixed(verdict.Verdict{}), false, ""},
		"ask":        {event("Bash", "x"), fixed(verdict.AskBecause("why")), true, "a Codex hook cannot ask"},
		"deny":       {event("Bash", "x"), fixed(verdict.DenyBecause("advice", "why")), true, "advice"},
		"bad event":  {"nope", fixed(verdict.Verdict{}), true, "could not decode"},
		"panic":      {event("Bash", "x"), func(context.Context, string, string) verdict.Verdict { panic("boom") }, true, "internal error"},
		"other tool": {event("apply_patch", "x"), fixed(verdict.DenyBecause("a", "b")), false, ""},
	}
	for name, c := range cases {
		var stdout, stderr strings.Builder
		err := Run(context.Background(), strings.NewReader(c.in), &stdout, &stderr, c.eval, time.Second, Codex)
		if stdout.Len() != 0 {
			t.Errorf("%s: wrote to stdout: %q", name, stdout.String())
		}
		if blocked := errors.Is(err, ErrBlocked); blocked != c.blocked || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%s: err=%v stderr=%q", name, err, stderr.String())
		}
		if c.blocked && !strings.HasPrefix(stderr.String(), "Blocked by the whatdies safety hook") {
			t.Errorf("%s: stderr does not open with the block: %q", name, stderr.String())
		}
	}
	err := Run(context.Background(), strings.NewReader(event("Bash", "x")), io.Discard, failingWriter{}, fixed(verdict.AskBecause("a")), time.Second, Codex)
	if err == nil || errors.Is(err, ErrBlocked) {
		t.Fatalf("a failed write must be an error, not a block: %v", err)
	}
}

func geminiEvent(tool, command, cwd, dirPath string) string {
	toolInput := map[string]any{"command": command, "description": "x"}
	if dirPath != "" {
		toolInput["dir_path"] = dirPath
	}
	b, _ := json.Marshal(map[string]any{
		"session_id": "s", "transcript_path": "", "hook_event_name": "BeforeTool", "timestamp": "2026-12-08T00:00:00.000Z",
		"tool_name": tool, "cwd": cwd, "tool_input": toolInput,
	})
	return string(b)
}

// Gemini CLI runs the command on exit 2 with no output, and on exit 0 or 1 with text
// that is not JSON, so a block is one deny object on stdout and ErrBlocked.
func TestGeminiGetsOneJSONDenyOrNothing(t *testing.T) {
	panics := func(context.Context, string, string) verdict.Verdict { panic("boom") }
	hangs := func(ctx context.Context, _, _ string) verdict.Verdict {
		<-time.After(5 * time.Second)
		return verdict.Verdict{}
	}
	shell := geminiEvent("run_shell_command", "x", "/w", "")
	deny := fixed(verdict.DenyBecause("advice", "why"))
	cases := map[string]struct {
		in           string
		eval         Evaluator
		blocked      bool
		reason, note string
	}{
		"none":         {geminiEvent("run_shell_command", "ls", "/w", ""), fixed(verdict.Verdict{}), false, "", ""},
		"deny":         {shell, deny, true, "advice", "whatdies blocked this command: why."},
		"ask":          {shell, fixed(verdict.AskBecause("why.")), true, "a Gemini CLI hook cannot be relied on to ask", "because it needs your approval: why. Run it in your own terminal"},
		"no reasons":   {shell, fixed(verdict.DenyBecause("advice")), true, "advice", "whatdies blocked this command."},
		"bad event":    {"nope", fixed(verdict.Verdict{}), true, "could not decode", "could not decode"},
		"empty":        {"", fixed(verdict.Verdict{}), true, "could not decode", "needs your approval"},
		"too large":    {strings.Repeat("x", maxInput+1), fixed(verdict.Verdict{}), true, "too large", "too large"},
		"panic":        {shell, panics, true, "internal error", "internal error"},
		"deadline":     {shell, hangs, true, "did not finish", "did not finish"},
		"other tool":   {geminiEvent("write_file", "x", "/w", ""), deny, false, "", ""},
		"claude's":     {geminiEvent("Bash", "x", "/w", ""), deny, false, "", ""},
		"no command":   {geminiEvent("run_shell_command", "", "/w", ""), deny, false, "", ""},
		"bad dir_path": {`{"tool_name":"run_shell_command","tool_input":{"command":"x","dir_path":1}}`, fixed(verdict.Verdict{}), true, "could not decode", ""},
	}
	for name, c := range cases {
		var stdout, stderr strings.Builder
		err := Run(context.Background(), strings.NewReader(c.in), &stdout, &stderr, c.eval, 20*time.Millisecond, Gemini)
		if stderr.Len() != 0 {
			t.Errorf("%s: wrote to stderr: %q", name, stderr.String())
		}
		if !c.blocked {
			if err != nil || stdout.Len() != 0 {
				t.Errorf("%s: err=%v stdout=%q", name, err, stdout.String())
			}
			continue
		}
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: err=%v, want ErrBlocked so the hook exits 2", name, err)
		}
		dec := json.NewDecoder(strings.NewReader(stdout.String()))
		var got map[string]string
		if err := dec.Decode(&got); err != nil || dec.More() {
			t.Errorf("%s: want one JSON object: %v %q", name, err, stdout.String())
			continue
		}
		if len(got) != 3 || got["decision"] != "deny" || !strings.HasPrefix(got["reason"], "Blocked by the whatdies safety hook") || !strings.Contains(got["reason"], c.reason) {
			t.Errorf("%s: %v", name, got)
		}
		if !strings.HasPrefix(got["systemMessage"], "whatdies blocked this command") || !strings.Contains(got["systemMessage"], c.note) || strings.Contains(got["systemMessage"], "\n") {
			t.Errorf("%s: systemMessage = %q", name, got["systemMessage"])
		}
	}
}

func TestGeminiRunsTheCommandWhereDirPathPoints(t *testing.T) {
	for _, c := range []struct{ cwd, dirPath, want string }{
		{"/w", "", "/w"},
		{"/w", "sub", "/w/sub"},
		{"/w", "sub/../other/", "/w/other"},
		{"/w", "..", "/"},
		{"/w", "/abs/x", "/abs/x"},
		{"/w", "/abs/../y/", "/y"},
		{"", "/abs", "/abs"},
		{"", "rel", ""},
	} {
		got := "unset"
		eval := func(_ context.Context, _, dir string) verdict.Verdict {
			got = dir
			return verdict.Verdict{}
		}
		in := geminiEvent("run_shell_command", "ls", c.cwd, c.dirPath)
		if err := Run(context.Background(), strings.NewReader(in), io.Discard, io.Discard, eval, time.Second, Gemini); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("cwd=%q dir_path=%q: evaluated in %q, want %q", c.cwd, c.dirPath, got, c.want)
		}
	}
	got := ""
	eval := func(_ context.Context, _, dir string) verdict.Verdict {
		got = dir
		return verdict.Verdict{}
	}
	in := `{"tool_name":"Bash","cwd":"/w","tool_input":{"command":"ls","dir_path":"sub"}}`
	if err := Run(context.Background(), strings.NewReader(in), io.Discard, io.Discard, eval, time.Second, Claude); err != nil || got != "/w" {
		t.Fatalf("dir_path is Gemini's alone: err=%v dir=%q", err, got)
	}
}

func TestGeminiNeverEmitsAllow(t *testing.T) {
	for _, v := range []verdict.Verdict{{}, verdict.AskBecause("a"), verdict.DenyBecause("", "d")} {
		var out strings.Builder
		_ = Run(context.Background(), strings.NewReader(geminiEvent("run_shell_command", "x", "/w", "")), &out, io.Discard, fixed(v), time.Second, Gemini)
		if strings.Contains(out.String(), "allow") || strings.Contains(out.String(), `"ask"`) {
			t.Fatalf("%v: %s", v.Decision, out.String())
		}
	}
}

func TestGeminiWriteFailureFallsBackToStderr(t *testing.T) {
	in := geminiEvent("run_shell_command", "x", "/w", "")
	var stderr strings.Builder
	err := Run(context.Background(), strings.NewReader(in), failingWriter{}, &stderr, fixed(verdict.AskBecause("a")), time.Second, Gemini)
	if !errors.Is(err, ErrBlocked) || !strings.Contains(stderr.String(), `"decision":"deny"`) {
		t.Fatalf("err=%v stderr=%q", err, stderr.String())
	}
	err = Run(context.Background(), strings.NewReader(in), failingWriter{}, failingWriter{}, fixed(verdict.AskBecause("a")), time.Second, Gemini)
	if err == nil || errors.Is(err, ErrBlocked) {
		t.Fatalf("nothing could be written, so it is an error, not a block: %v", err)
	}
}

// A Claude Code entry that `gemini hooks migrate` copied runs hook without --gemini.
func TestABeforeToolEventGetsGeminisAnswerWhateverTheFlag(t *testing.T) {
	for _, agent := range []Agent{Claude, Codex} {
		var stdout, stderr strings.Builder
		in := geminiEvent("run_shell_command", "x", "/w", "")
		err := Run(context.Background(), strings.NewReader(in), &stdout, &stderr, fixed(verdict.DenyBecause("advice", "why")), time.Second, agent)
		dec := json.NewDecoder(strings.NewReader(stdout.String()))
		var got map[string]string
		if !errors.Is(err, ErrBlocked) || dec.Decode(&got) != nil || dec.More() || got["decision"] != "deny" || stderr.Len() != 0 {
			t.Errorf("agent %d: err=%v stdout=%q stderr=%q", agent, err, stdout.String(), stderr.String())
		}
	}
}

func TestRefuseAnswersInEachProtocol(t *testing.T) {
	var stdout, stderr strings.Builder
	if err := Refuse(&stdout, &stderr, Gemini, "bad flags"); !errors.Is(err, ErrBlocked) || !strings.Contains(stdout.String(), `"decision":"deny"`) || !strings.Contains(stdout.String(), "bad flags") {
		t.Fatalf("gemini: err=%v stdout=%q", err, stdout.String())
	}
	stdout.Reset()
	if err := Refuse(&stdout, &stderr, Codex, "bad flags"); !errors.Is(err, ErrBlocked) || stdout.Len() != 0 || !strings.Contains(stderr.String(), "bad flags") {
		t.Fatalf("codex: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	if err := Refuse(&stdout, io.Discard, Claude, "bad flags"); err != nil || !strings.Contains(stdout.String(), `"permissionDecision":"ask"`) {
		t.Fatalf("claude: err=%v stdout=%q", err, stdout.String())
	}
}
