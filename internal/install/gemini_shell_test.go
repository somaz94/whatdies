//go:build !windows

package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// bashes are the bash binaries Gemini CLI may start: the first on PATH, and
// /bin/bash, which is bash 3.2 on macOS.
func bashes(t *testing.T) []string {
	t.Helper()
	var found []string
	for _, name := range []string{"bash", "/bin/bash"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		if real, err := filepath.EvalSymlinks(path); err == nil && !slices.Contains(found, real) {
			found = append(found, real)
		}
	}
	if len(found) == 0 {
		t.Fatal("no bash found")
	}
	return found
}

func bashEnv(t *testing.T, body string) []string {
	t.Helper()
	home := t.TempDir()
	file := filepath.Join(home, "bash_env")
	if err := os.WriteFile(file, []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"HOME=" + home, "BASH_ENV=" + file, "PATH=/usr/bin:/bin"}
}

var geminiEnvVar = regexp.MustCompile(`\$(?:(\w+)|\{([^}]+?)(?::-([^}]*))?\})`)

// geminiExpand mirrors resolveEnvVarsInString in google-gemini/gemini-cli
// packages/cli/src/utils/envVarResolver.ts as read on 2026-12-08, which Gemini CLI runs
// over every settings string with its own environment.
func geminiExpand(s string, env []string) string {
	vars := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	return geminiEnvVar.ReplaceAllStringFunc(s, func(m string) string {
		i := geminiEnvVar.FindStringSubmatchIndex(m)
		var name string
		if i[2] >= 0 {
			name = m[i[2]:i[3]]
		} else {
			name = m[i[4]:i[5]]
		}
		v, set := vars[name]
		switch {
		case set && (v != "" || i[6] < 0):
			return v
		case i[6] >= 0:
			return m[i[6]:i[7]]
		}
		return m
	})
}

func TestGeminiExpandMirrorsGeminiRules(t *testing.T) {
	env := []string{"A=1", "E=", "W=x"}
	for in, want := range map[string]string{
		"$A $E. ${A} ${B} $B":                "1 . 1 ${B} $B",
		"${E:-d} ${B:-d} ${A:-d} $W_x $? $(": "d d 1 $W_x $? $(",
	} {
		if got := geminiExpand(in, env); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// objects counts the JSON objects in s, or returns -1 when s holds anything else.
func objects(s string) int {
	dec := json.NewDecoder(strings.NewReader(s))
	n := 0
	for {
		var v map[string]any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return n
		}
		if err != nil {
			return -1
		}
		n++
	}
}

// Gemini CLI fills $NAMEs in the command from its environment, then runs it as `bash -c`,
// which reads $BASH_ENV first. It must block on everything but whatdies' silence, under
// noisy or strict startup files and with rc and out set too, and pass a block on as the
// one object whatdies printed.
func TestGeminiHookCommandFailsClosedUnderBash(t *testing.T) {
	dir := t.TempDir()
	fake := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	notExecutable := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const own = `{"decision":"deny","reason":"own","systemMessage":"m"}`
	cases := []struct {
		name        string
		binary      string
		blocks, own bool
	}{
		{"no decision", fake("none", "cat >/dev/null; exit 0"), false, false},
		{"deny", fake("deny", "cat >/dev/null; echo '"+own+"'; exit 2"), true, true},
		{"reads the event", fake("reads", "grep -q run_shell_command && { echo '"+own+"'; exit 2; }; exit 0"), true, true},
		{"path with brackets", fake("a(b)c", "cat >/dev/null; echo '"+own+"'; exit 2"), true, true},
		{"silent exit 2", fake("silent", "cat >/dev/null; exit 2"), true, false},
		{"error exit", fake("error", "echo 'whatdies: bad flag' >&2; exit 1"), true, false},
		{"output with exit 0", fake("chatty", `echo '{"decision":"allow"}'; exit 0`), true, false},
		{"crash", fake("crash", "kill -SEGV $$"), true, false},
		{"missing", filepath.Join(dir, "gone"), true, false},
		{"not executable", notExecutable, true, false},
		{"path with a quote and a space", fake("it's here", "exit 1"), true, false},
	}
	envs := []struct {
		name  string
		env   []string
		quiet bool
	}{
		{"clean", []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}, true},
		{"rc and out set", []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin", "rc=0", "out="}, true},
		{"noisy", bashEnv(t, "echo bash_env; echo bash_env >&2"), false},
		{"strict", bashEnv(t, "set -euo pipefail; echo strict >&2"), false},
	}
	event := `{"hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":"x"},"cwd":"/"}`
	for _, bash := range bashes(t) {
		for _, e := range envs {
			for _, c := range cases {
				line, err := GeminiHookCommand(c.binary)
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(bash, "-c", geminiExpand(line, e.env))
				cmd.Env = e.env
				cmd.Stdin = strings.NewReader(event)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				code := 0
				if err := cmd.Run(); err != nil {
					var ee *exec.ExitError
					if !errors.As(err, &ee) {
						t.Fatalf("%s %s %s: %v", bash, e.name, c.name, err)
					}
					code = ee.ExitCode()
				}
				where := bash + " " + e.name + " " + c.name
				if got := geminiBlocks(code, stdout.String(), stderr.String()); got != c.blocks || (c.blocks && code != 2) {
					t.Errorf("%s: blocks=%v exit %d, stdout %q, stderr %q", where, got, code, stdout.String(), stderr.String())
				}
				if !e.quiet {
					continue
				}
				switch {
				case !c.blocks && stdout.Len()+stderr.Len() != 0:
					t.Errorf("%s: a hook with no decision printed %q %q", where, stdout.String(), stderr.String())
				case c.blocks && objects(stdout.String()) != 1:
					t.Errorf("%s: want exactly one JSON object on stdout, got %q", where, stdout.String())
				case c.own && strings.TrimSpace(stdout.String()) != own:
					t.Errorf("%s: whatdies' own deny was not passed on as it was: %q", where, stdout.String())
				case c.blocks && !c.own && !strings.Contains(stdout.String(), "the hook failed (exit "):
					t.Errorf("%s: the deny does not say the hook failed: %q", where, stdout.String())
				}
			}
		}
	}
}

func TestVerifyGemini(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	command := func(binary string) string {
		c, err := GeminiHookCommand(binary)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	right := command(write("right", `case $(cat) in *terraform*) echo '{"decision":"deny","reason":"r"}'; exit 2;; esac; exit 0`))
	ctx := context.Background()
	t.Setenv("BASH_ENV", "")
	if err := VerifyGemini(ctx, right); err != nil {
		t.Fatalf("a hook that answers as whatdies does: %v", err)
	}
	for name, c := range map[string]struct{ body, want string }{
		"lets it run":       {"cat >/dev/null; exit 0", `no deny Gemini CLI could read for "terraform destroy"`},
		"denies everything": {`cat >/dev/null; echo '{"decision":"deny","reason":"r"}'; exit 2`, `for "ls", which it leaves alone`},
		"denies in text":    {`case $(cat) in *terraform*) echo 'no'; exit 2;; esac; exit 0`, `(exit 2, output "no")`},
	} {
		if err := VerifyGemini(ctx, command(write(name, c.body))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	env := filepath.Join(dir, "bash_env")
	for body, want := range map[string]string{"exit 0": "no deny", "echo hello": `printed "hello" for "ls"`} {
		if err := os.WriteFile(env, []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("BASH_ENV", env)
		if err := VerifyGemini(ctx, right); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), env) {
			t.Errorf("a $BASH_ENV that runs %q: %v", body, err)
		}
	}
	// A process left in the background holds the output open, and Gemini CLI waits for it until the timeout.
	defer func(d time.Duration) { verifyWaitDelay = d }(verifyWaitDelay)
	verifyWaitDelay = 200 * time.Millisecond
	if err := os.WriteFile(env, []byte("/bin/sleep 2 &\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyGemini(ctx, right); err == nil || !strings.Contains(err.Error(), "kept its output open") || !strings.Contains(err.Error(), env) {
		t.Errorf("a $BASH_ENV that leaves a process holding the output: %v", err)
	}
	t.Setenv("PATH", "")
	if err := VerifyGemini(ctx, right); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatalf("no bash: %v", err)
	}
}
