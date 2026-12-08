package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/somaz94/whatdies/internal/install"
)

func execute(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := executeTo(&out, &out, stdin, args...)
	return out.String(), err
}

// executeTo runs the root command with every flag reset, since they are package variables.
func executeTo(stdout, stderr *bytes.Buffer, stdin string, args ...string) error {
	rootCmd.SetOut(stdout)
	rootCmd.SetErr(stderr)
	rootCmd.SetIn(strings.NewReader(stdin))
	rootCmd.SetArgs(args)
	checkJSON, checkStateful, checkDir, checkColor, checkWidth = false, nil, "", "auto", 0
	installClaude, installCodex, installGemini, installProject, hookCodex, hookGemini = false, false, false, false, false, false
	return rootCmd.Execute()
}

func code(err error) int {
	var e exitError
	if errors.As(err, &e) {
		return e.code
	}
	return 0
}

func TestCheckExitCodes(t *testing.T) {
	cases := []struct {
		cmd  string
		code int
		text string
	}{
		{"ls", 0, "NO DECISION"},
		{"helm uninstall x", exitAsk, "ASK"},
		{"terraform destroy", exitDeny, "DENY"},
	}
	for _, c := range cases {
		out, err := execute(t, "", "check", c.cmd)
		if code(err) != c.code || !strings.Contains(out, c.text) {
			t.Errorf("%s: code=%d out=%q", c.cmd, code(err), out)
		}
	}
}

func TestCheckPrintsReasonsAndAdvice(t *testing.T) {
	out, _ := execute(t, "", "check", "terraform destroy")
	if !strings.Contains(out, "without a saved plan") || !strings.Contains(out, "-> Run") {
		t.Fatalf("out = %s", out)
	}
}

func TestCheckJSON(t *testing.T) {
	out, err := execute(t, "", "check", "--json", "terraform destroy")
	if code(err) != exitDeny || !strings.Contains(out, `"decision":"deny"`) {
		t.Fatalf("code=%d out=%s", code(err), out)
	}
}

func TestCheckStatefulIsLabelled(t *testing.T) {
	out, _ := execute(t, "", "check", "--stateful", "terraform_data", "ls")
	if !strings.Contains(out, "treating terraform_data as stateful") {
		t.Fatalf("out = %s", out)
	}
}

func TestCheckDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.sh"), []byte("terraform destroy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := execute(t, "", "check", "--dir", dir, "./x.sh")
	if code(err) != exitAsk {
		t.Fatalf("code = %d", code(err))
	}
}

func TestHookCommand(t *testing.T) {
	in := `{"tool_name":"Bash","cwd":"/w","tool_input":{"command":"terraform destroy"}}`
	out, err := execute(t, in, "hook")
	if err != nil || !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("err=%v out=%s", err, out)
	}
	out, err = execute(t, `{"tool_name":"Bash","cwd":"/w","tool_input":{"command":"ls"}}`, "hook")
	if err != nil || out != "" {
		t.Fatalf("err=%v out=%q", err, out)
	}
}

func TestInstallAndUninstall(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path := filepath.Join(dir, "settings.json")

	if _, err := execute(t, "", "install"); err == nil {
		t.Fatal("install without --claude must fail")
	}
	if _, err := execute(t, "", "uninstall"); err == nil {
		t.Fatal("uninstall without --claude must fail")
	}
	out, err := execute(t, "", "install", "--claude")
	if err != nil || !strings.Contains(out, path) {
		t.Fatalf("err=%v out=%s", err, out)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "managed by whatdies") {
		t.Fatalf("settings = %s", data)
	}
	out, err = execute(t, "", "uninstall", "--claude")
	if err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	out, err = execute(t, "", "uninstall", "--claude")
	if err != nil || !strings.Contains(out, "No whatdies hook") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestSettingsPaths(t *testing.T) {
	for _, env := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "GEMINI_CLI_HOME"} {
		t.Setenv(env, "")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	set := func(claude, codex, gemini, project bool) {
		installClaude, installCodex, installGemini, installProject = claude, codex, gemini, project
	}
	defer set(false, false, false, false)
	cases := []struct {
		claude, codex, gemini, project bool
		agent, want                    string
	}{
		{true, false, false, false, "claude", filepath.Join(home, ".claude", "settings.json")},
		{true, false, false, true, "claude", filepath.Join(".claude", "settings.json")},
		{false, true, false, false, "codex", filepath.Join(home, ".codex", "hooks.json")},
		{false, true, false, true, "codex", filepath.Join(".codex", "hooks.json")},
		{false, false, true, false, "gemini", filepath.Join(home, ".gemini", "settings.json")},
		{false, false, true, true, "gemini", filepath.Join(".gemini", "settings.json")},
	}
	for _, c := range cases {
		set(c.claude, c.codex, c.gemini, c.project)
		agent, got, err := target(true)
		if err != nil || got != c.want || agent != c.agent {
			t.Errorf("%+v: got=%q agent=%q err=%v", c, got, agent, err)
		}
	}
	t.Setenv("CODEX_HOME", "/elsewhere")
	t.Setenv("CLAUDE_CONFIG_DIR", "/claude-config")
	set(false, true, false, false)
	if _, got, _ := target(true); got != filepath.Join("/elsewhere", "hooks.json") {
		t.Errorf("CODEX_HOME: %q", got)
	}
	// GEMINI_CLI_HOME stands in for the home directory, so .gemini stays in the path.
	t.Setenv("GEMINI_CLI_HOME", "/gemini-home")
	set(false, false, true, false)
	if _, got, _ := target(true); got != filepath.Join("/gemini-home", ".gemini", "settings.json") {
		t.Errorf("GEMINI_CLI_HOME: %q", got)
	}
	set(false, false, true, true)
	if _, got, _ := target(true); got != filepath.Join(".gemini", "settings.json") {
		t.Errorf("GEMINI_CLI_HOME with --project: %q", got)
	}
	for _, named := range [][3]bool{{false, false, false}, {true, true, false}, {false, true, true}, {true, false, true}, {true, true, true}} {
		set(named[0], named[1], named[2], false)
		if _, _, err := target(true); err == nil || !strings.Contains(err.Error(), "--claude, --codex or --gemini") {
			t.Errorf("%v: err=%v", named, err)
		}
	}
}

func TestWindowsRefusesOnlyTheShellHooks(t *testing.T) {
	goos = "windows"
	defer func() {
		goos = runtime.GOOS
		installClaude, installCodex, installGemini = false, false, false
	}()
	for _, c := range []struct {
		claude, codex, gemini bool
		refused               string
	}{
		{true, false, false, ""},
		{false, true, false, "Codex runs hooks with PowerShell"},
		{false, false, true, "Gemini CLI runs hooks with PowerShell"},
	} {
		installClaude, installCodex, installGemini = c.claude, c.codex, c.gemini
		_, _, err := target(true)
		if (c.refused == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.refused)) {
			t.Errorf("%+v: err=%v", c, err)
		}
		if _, _, err := target(false); err != nil {
			t.Errorf("%+v: uninstall must stay possible: %v", c, err)
		}
	}
}

func TestInstallAndUninstallCodex(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	var checked string
	verifyCodex = func(_ context.Context, command, shell string) error {
		checked = command
		return nil
	}
	defer func() { verifyCodex = install.VerifyCodex }()
	out, err := execute(t, "", "install", "--codex")
	if !strings.Contains(checked, "hook --codex") {
		t.Fatalf("the shell check did not run: %q", checked)
	}
	if err != nil || !strings.Contains(out, "/hooks") || !strings.Contains(out, "uninstall --codex") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "hooks.json"))
	if err != nil || !strings.Contains(string(data), "hook --codex") || !strings.Contains(string(data), `"^Bash$"`) {
		t.Fatalf("hooks.json = %s %v", data, err)
	}
	if out, err = execute(t, "", "uninstall", "--codex"); err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestInstallCodexRefusesAShellThatWouldNotBlock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	verifyCodex = func(context.Context, string, string) error { return errors.New("under fish -lc it did not block") }
	defer func() { verifyCodex = install.VerifyCodex }()
	if _, err := execute(t, "", "install", "--codex"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hooks.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hooks.json was written: %v", err)
	}
}

func TestHookSpeaksCodexWhenAsked(t *testing.T) {
	event := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"helm uninstall x --kubeconfig k"},"cwd":"/w"}`
	out, err := execute(t, event, "hook", "--codex")
	if code(err) != 2 || !strings.Contains(out, "a Codex hook cannot ask") || strings.Contains(out, "permissionDecision") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	out, err = execute(t, event, "hook")
	if err != nil || !strings.Contains(out, `"permissionDecision":"ask"`) {
		t.Fatalf("claude: err=%v out=%s", err, out)
	}
}

func TestExecuteReturnsExitCodes(t *testing.T) {
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	checkJSON, checkStateful, checkDir = false, nil, ""
	rootCmd.SetArgs([]string{"check", "terraform destroy"})
	if got := Execute(); got != exitDeny {
		t.Fatalf("got %d", got)
	}
	rootCmd.SetArgs([]string{"version"})
	if got := Execute(); got != 0 {
		t.Fatalf("got %d", got)
	}
	rootCmd.SetArgs([]string{"no-such-command"})
	if got := Execute(); got != 1 {
		t.Fatalf("got %d", got)
	}
	if !strings.Contains(exitError{3}.Error(), "3") {
		t.Fatal("exitError message")
	}
}

func TestCheckColoursAndWrapsOnlyWhenAsked(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	out, err := execute(t, "", "check", "terraform apply -auto-approve")
	if code(err) != exitDeny || strings.Contains(out, "\x1b[") || strings.Count(out, "\n") != 3 {
		t.Fatalf("plain output to a pipe: %q", out)
	}
	out, _ = execute(t, "", "check", "--color", "always", "--width", "60", "terraform apply -auto-approve")
	if !strings.HasPrefix(out, red+"DENY"+reset) {
		t.Fatalf("colour: %q", out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n")[1:] {
		if len(line) > 60 && !strings.Contains(strings.TrimSpace(line), " ") {
			continue
		}
		if len(line) > 60 {
			t.Errorf("line over the width: %q", line)
		}
		if !strings.HasPrefix(line, "  ") {
			t.Errorf("continuation lost its indent: %q", line)
		}
	}
	out, _ = execute(t, "", "check", "--color", "always", "helm uninstall x --kubeconfig k")
	if !strings.HasPrefix(out, yellow+"ASK"+reset) {
		t.Fatalf("ask colour: %q", out)
	}
	t.Setenv("NO_COLOR", "1")
	if out, _ = execute(t, "", "check", "--color", "never", "terraform destroy"); strings.Contains(out, "\x1b[") {
		t.Fatalf("never: %q", out)
	}
	for _, args := range [][]string{{"--color", "rainbow"}, {"--width", "-1"}} {
		if _, err := execute(t, "", append(append([]string{"check"}, args...), "terraform destroy")...); err == nil || code(err) != 0 {
			t.Errorf("%v: err=%v", args, err)
		}
	}
}

func TestWrapKeepsLongWordsAndShortWidthsWhole(t *testing.T) {
	s := style{width: 30}
	if got := s.wrap("  ", "    ", "a "+strings.Repeat("x", 40)+" b"); got != "  a\n    "+strings.Repeat("x", 40)+"\n    b" {
		t.Fatalf("got %q", got)
	}
	if got := (style{width: 10}).wrap("  -> ", "     ", "too narrow to wrap at all"); got != "  -> too narrow to wrap at all" {
		t.Fatalf("narrow: %q", got)
	}
	if got := (style{}).paint(red, "x"); got != "x" {
		t.Fatalf("paint without colour: %q", got)
	}
}

func TestInstallAndUninstallGemini(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	var checked string
	verifyGemini = func(_ context.Context, command string) error {
		checked = command
		return nil
	}
	defer func() { verifyGemini = install.VerifyGemini }()
	out, err := execute(t, "", "install", "--gemini")
	if !strings.Contains(checked, "hook --gemini") {
		t.Fatalf("the bash check did not run: %q", checked)
	}
	if err != nil || !strings.Contains(out, "folders you trust") || !strings.Contains(out, "uninstall --gemini") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	path := filepath.Join(home, ".gemini", "settings.json")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "hook --gemini") || !strings.Contains(string(data), `"^run_shell_command$"`) || !strings.Contains(string(data), `"BeforeTool"`) {
		t.Fatalf("settings.json = %s %v", data, err)
	}
	if out, err = execute(t, "", "uninstall", "--gemini"); err != nil || !strings.Contains(out, "Removed") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if out, err = execute(t, "", "uninstall", "--gemini"); err != nil || !strings.Contains(out, "No whatdies hook") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestInstallGeminiRefusesAHookThatWouldNotBlock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	verifyGemini = func(context.Context, string) error { return errors.New("under bash -c the hook did not deny") }
	defer func() { verifyGemini = install.VerifyGemini }()
	if _, err := execute(t, "", "install", "--gemini"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("settings.json was written: %v", err)
	}
}

// Under Gemini CLI every outcome but no decision is one deny object on stdout and
// exit 2, mistakes in the hook command included, since Gemini runs the command on exit 1.
func TestHookSpeaksGeminiWhenAsked(t *testing.T) {
	gemini := func(command string) string {
		return `{"hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":` + jsonString(command) + `},"cwd":"/w"}`
	}
	cases := []struct {
		name, in string
		args     []string
		want     string
	}{
		{"deny", gemini("terraform destroy"), nil, "without a saved plan"},
		{"ask", gemini("helm uninstall x --kubeconfig k"), nil, "a Gemini CLI hook cannot be relied on to ask"},
		{"bad event", "nope", nil, "could not decode"},
		{"both agents", gemini("ls"), []string{"--codex"}, "both --codex and --gemini"},
		{"an argument", gemini("ls"), []string{"extra"}, "unknown command"},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		err := executeTo(&stdout, &stderr, c.in, append([]string{"hook", "--gemini"}, c.args...)...)
		var got map[string]string
		if code(err) != 2 || stderr.Len() != 0 || json.Unmarshal(stdout.Bytes(), &got) != nil {
			t.Errorf("%s: code=%d stdout=%q stderr=%q", c.name, code(err), stdout.String(), stderr.String())
			continue
		}
		if got["decision"] != "deny" || !strings.Contains(got["reason"], c.want) || got["systemMessage"] == "" {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	for _, in := range []string{gemini("ls"), `{"tool_name":"Bash","cwd":"/w","tool_input":{"command":"terraform destroy"}}`} {
		var stdout, stderr bytes.Buffer
		if err := executeTo(&stdout, &stderr, in, "hook", "--gemini"); err != nil || stdout.Len()+stderr.Len() != 0 {
			t.Errorf("%s: err=%v stdout=%q stderr=%q", in, err, stdout.String(), stderr.String())
		}
	}
	// A Claude Code entry that `gemini hooks migrate` copied runs hook without --gemini.
	var stdout, stderr bytes.Buffer
	var got map[string]string
	if err := executeTo(&stdout, &stderr, gemini("terraform destroy"), "hook"); code(err) != 2 || json.Unmarshal(stdout.Bytes(), &got) != nil || got["decision"] != "deny" {
		t.Errorf("migrated entry: code=%d stdout=%q stderr=%q", code(err), stdout.String(), stderr.String())
	}
	// Claude Code and Codex keep cobra's error, which their installed commands turn into a block.
	for _, args := range [][]string{{"hook", "extra"}, {"hook", "--codex", "extra"}} {
		if _, err := execute(t, gemini("ls"), args...); err == nil || code(err) != 0 || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("%v: err=%v", args, err)
		}
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
