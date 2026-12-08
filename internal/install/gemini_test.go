package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/somaz94/whatdies/internal/hook"
)

func geminiBlocks(code int, stdout, stderr string) bool {
	decision, _ := geminiReads(code, stdout, stderr)
	return decision == "deny" || decision == "block"
}

func TestGeminiReadsMirrorsGeminiRules(t *testing.T) {
	deny := `{"decision":"deny","reason":"x"}`
	for _, c := range []struct {
		code           int
		stdout, stderr string
		decision       string
		fromJSON       bool
		blocks         bool
	}{
		{0, "", "", "", false, false},
		{2, "", "", "", false, false},
		{2, " \n", "\n", "", false, false},
		{0, deny, "", "deny", true, true},
		{1, deny, "", "deny", true, true},
		{2, deny + "\n", "noise", "deny", true, true},
		{0, "", deny, "deny", true, true},
		{0, `{"decision":"block"}`, "", "block", true, true},
		{0, `{"decision":"ask"}`, "", "ask", true, false},
		{2, `{"decision":"DENY"}`, "", "DENY", true, false},
		{0, `"{\"decision\":\"deny\"}"`, "", "deny", true, true},
		{2, `"plain"`, "", "deny", false, true},
		{2, `[1]`, "", "", true, false},
		{2, `null`, "", "", true, false},
		{2, "Welcome\n" + deny, "", "deny", false, true},
		{0, "Welcome\n" + deny, "", "allow", false, false},
		{1, "", "bash: whatdies: command not found", "allow", false, false},
		{127, "", "bash: whatdies: command not found", "deny", false, true},
		{-1, "killed", "", "allow", false, false},
	} {
		decision, fromJSON := geminiReads(c.code, c.stdout, c.stderr)
		if decision != c.decision || fromJSON != c.fromJSON || geminiBlocks(c.code, c.stdout, c.stderr) != c.blocks {
			t.Errorf("%+v: decision=%q json=%v", c, decision, fromJSON)
		}
	}
}

func TestInstallGeminiCreatesAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".gemini", "settings.json")
	if err := InstallGemini(path, bin); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Name    string `json:"name"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(read(t, path)), &doc); err != nil {
		t.Fatal(err)
	}
	entries := doc.Hooks["BeforeTool"]
	if len(doc.Hooks) != 1 || len(entries) != 1 || len(entries[0].Hooks) != 1 {
		t.Fatalf("%+v", doc)
	}
	entry, h := entries[0], entries[0].Hooks[0]
	if entry.Matcher != "^run_shell_command$" || h.Type != "command" || h.Name != "whatdies" {
		t.Fatalf("%+v", entry)
	}
	if time.Duration(h.Timeout)*time.Millisecond < hook.Deadline+5*time.Second {
		t.Errorf("timeout %dms leaves whatdies no room to answer", h.Timeout)
	}
	if !strings.Contains(h.Command, "'"+bin+"' hook --gemini") || !strings.HasSuffix(h.Command, marker) {
		t.Fatalf("command = %q", h.Command)
	}
}

func TestInstallGeminiKeepsOtherSettingsAndReplacesItsOwn(t *testing.T) {
	path := settings(t, `{
  "general": {"vimMode": true},
  "hooksConfig": {"enabled": true, "disabled": ["other"]},
  "hooks": {
    "AfterTool": [{"hooks": [{"type": "command", "command": "log"}]}],
    "BeforeTool": [{"matcher": "write_file", "hooks": [{"type": "command", "command": "mine", "name": "mine"}]}]
  },
  "ui": {"theme": "<&>"}
}`)
	for _, b := range []string{bin, "/new/place/whatdies"} {
		if err := InstallGemini(path, b); err != nil {
			t.Fatal(err)
		}
	}
	got := read(t, path)
	order := []string{`"general"`, `"hooksConfig"`, `"hooks"`, `"AfterTool"`, `"BeforeTool"`, `"mine"`, "/new/place/whatdies", `"ui"`}
	for i := 1; i < len(order); i++ {
		if strings.Index(got, order[i-1]) > strings.Index(got, order[i]) {
			t.Errorf("%s should come before %s:\n%s", order[i-1], order[i], got)
		}
	}
	if strings.Count(got, marker) != 1 || strings.Contains(got, bin) || strings.Contains(got, "PreToolUse") || !strings.Contains(got, `"theme": "<&>"`) {
		t.Fatalf("got:\n%s", got)
	}
	removed, err := UninstallGemini(path)
	if err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	got = read(t, path)
	for _, want := range []string{`"mine"`, `"log"`, `"disabled": [`, `"vimMode": true`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, marker) {
		t.Fatalf("not removed:\n%s", got)
	}
	if removed, err := UninstallGemini(path); err != nil || removed || read(t, path) != got {
		t.Fatalf("second uninstall: removed=%v err=%v", removed, err)
	}
}

func TestEachAgentRemovesOnlyItsOwnEvent(t *testing.T) {
	path := settings(t, `{}`)
	if err := Install(path, bin); err != nil {
		t.Fatal(err)
	}
	if err := InstallGemini(path, bin); err != nil {
		t.Fatal(err)
	}
	if removed, err := UninstallGemini(path); err != nil || !removed {
		t.Fatalf("removed=%v err=%v", removed, err)
	}
	got := read(t, path)
	if !strings.Contains(got, "PreToolUse") || strings.Contains(got, "BeforeTool") || strings.Count(got, marker) != 1 {
		t.Fatalf("got:\n%s", got)
	}
}

// Gemini CLI reads its settings with comments allowed; a rewrite would drop them.
func TestGeminiSettingsWithCommentsAreRefusedAndUntouched(t *testing.T) {
	for _, text := range []string{
		"{\n  // keep me\n  \"general\": {}\n}\n",
		`{"hooks": {"BeforeTool": {}}}`,
		`{"hooks": {"BeforeTool": [1]}}`,
		`{"hooks": {"BeforeTool": [], "BeforeTool": []}}`,
	} {
		path := settings(t, text)
		if err := InstallGemini(path, bin); err == nil {
			t.Errorf("%s: want error", text)
		}
		if _, err := UninstallGemini(path); err == nil {
			t.Errorf("%s: uninstall wants error", text)
		}
		if read(t, path) != text {
			t.Errorf("%s: file changed", text)
		}
	}
}

func TestGeminiHookCommandQuotesThePathAndRefusesADollar(t *testing.T) {
	cmd, err := GeminiHookCommand("/home/o'neil/whatdies")
	if err != nil || !strings.Contains(cmd, `out=$('/home/o'\''neil/whatdies' hook --gemini)`) {
		t.Fatalf("cmd=%s err=%v", cmd, err)
	}
	for _, p := range []string{"/a/$GEMINI_CWD/whatdies", "/a/$x"} {
		if _, err := GeminiHookCommand(p); err == nil {
			t.Errorf("%q: accepted", p)
		}
		path := filepath.Join(t.TempDir(), "settings.json")
		if err := InstallGemini(path, p); err == nil {
			t.Errorf("%q: installed", p)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%q: settings written", p)
		}
	}
}

// Gemini CLI fills $NAME and ${NAME} in settings strings from its environment and .env
// files, so a wrapper variable named rc turns into whatever rc holds there.
func TestGeminiHookCommandUsesOnlyItsOwnVariables(t *testing.T) {
	cmd, err := GeminiHookCommand(bin)
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`\$(\w+|\{[^}]+\})`).FindAllString(cmd, -1)
	if len(names) == 0 {
		t.Fatalf("no variable found in %q", cmd)
	}
	for _, name := range names {
		if !strings.HasPrefix(name, "$__whatdies_") {
			t.Errorf("%s in %q", name, cmd)
		}
	}
}

func TestInstallGeminiRefusesSettingsThatTurnItOff(t *testing.T) {
	ours := `{"hooks": {"BeforeTool": [{"hooks": [{"type": "command", "command": "x # managed by whatdies"}]}]}, `
	for text, want := range map[string]string{
		ours + `"hooksConfig": {"enabled": false}}`:                  "hooksConfig.enabled is false",
		ours + `"hooksConfig": {"disabled": ["other", "whatdies"]}}`: "/hooks enable whatdies",
		`{"hooksConfig": {"disabled": "whatdies"}}`:                  "hooksConfig.disabled",
		`{"hooksConfig": []}`:                                        "hooksConfig",
		`{"hooksConfig": {"enabled": true, "enabled": false}}`:       "appears twice",
	} {
		path := settings(t, text)
		if err := InstallGemini(path, bin); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err=%v", text, err)
		}
		if read(t, path) != text {
			t.Errorf("%s: file changed", text)
		}
	}
	path := settings(t, ours+`"hooksConfig": {"enabled": false}}`)
	if removed, err := UninstallGemini(path); err != nil || !removed || strings.Contains(read(t, path), marker) {
		t.Fatalf("uninstall must not be refused: removed=%v err=%v", removed, err)
	}
}
