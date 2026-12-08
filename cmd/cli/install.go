package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/somaz94/whatdies/internal/install"
)

var (
	installClaude  bool
	installCodex   bool
	installGemini  bool
	installProject bool
)

// verifyCodex and verifyGemini are replaced in tests, whose binary is not whatdies.
var (
	verifyCodex  = install.VerifyCodex
	verifyGemini = install.VerifyGemini
)

// goos is replaced in tests to reach the Windows refusals.
var goos = runtime.GOOS

// target returns the agent the flags name and the file its hooks are kept in.
func target(adding bool) (agent, path string, err error) {
	named := 0
	for _, on := range []bool{installClaude, installCodex, installGemini} {
		if on {
			named++
		}
	}
	switch {
	case named != 1:
		return "", "", errors.New("name one agent: --claude, --codex or --gemini")
	case adding && installCodex && goos == "windows":
		return "", "", errors.New("on Windows, Codex runs hooks with PowerShell, where whatdies cannot make a failure block yet")
	case adding && installGemini && goos == "windows":
		return "", "", errors.New("on Windows, Gemini CLI runs hooks with PowerShell, where whatdies cannot make a failure block yet")
	}
	// configEnv replaces the agent's directory; GEMINI_CLI_HOME replaces the home above it.
	agent, dir, file, configEnv, homeEnv := "claude", ".claude", "settings.json", "CLAUDE_CONFIG_DIR", ""
	switch {
	case installCodex:
		agent, dir, file, configEnv = "codex", ".codex", "hooks.json", "CODEX_HOME"
	case installGemini:
		agent, dir, configEnv, homeEnv = "gemini", ".gemini", "", "GEMINI_CLI_HOME"
	}
	if installProject {
		return agent, filepath.Join(dir, file), nil
	}
	if d := os.Getenv(configEnv); configEnv != "" && d != "" {
		return agent, filepath.Join(d, file), nil
	}
	if h := os.Getenv(homeEnv); homeEnv != "" && h != "" {
		return agent, filepath.Join(h, dir, file), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	return agent, filepath.Join(home, dir, file), nil
}

var installCmd = &cobra.Command{
	Use:   "install --claude | --codex | --gemini",
	Short: "Add the hook to Claude Code's settings, Codex's hooks.json or Gemini CLI's settings",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		agent, path, err := target(true)
		if err != nil {
			return err
		}
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		add := install.Install
		switch agent {
		case "codex":
			if err := checkCodexShell(cmd.Context(), binary); err != nil {
				return err
			}
			add = install.InstallCodex
		case "gemini":
			if err := checkGeminiShell(cmd.Context(), binary); err != nil {
				return err
			}
			add = install.InstallGemini
		}
		if err := add(path, binary); err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Added the whatdies hook to %s\n", path)
		switch agent {
		case "codex":
			fmt.Fprintln(out, "Codex runs a new or changed hook only after you trust it: start Codex and review it in /hooks. Until then Codex skips it and warns at startup.")
		case "gemini":
			fmt.Fprintln(out, "Gemini CLI runs the hooks in its settings only in folders you trust, so in any other folder this hook does not run.")
		}
		fmt.Fprintf(out, "If this binary moves or is removed, every shell command is blocked until you reinstall or run: whatdies uninstall --%s\n", agent)
		return nil
	},
}

var uninstallCmd = &cobra.Command{
	Use:   "uninstall --claude | --codex | --gemini",
	Short: "Remove the hook from Claude Code's settings, Codex's hooks.json or Gemini CLI's settings",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		agent, path, err := target(false)
		if err != nil {
			return err
		}
		remove := install.Uninstall
		if agent == "gemini" {
			remove = install.UninstallGemini
		}
		removed, err := remove(path)
		if err != nil {
			return err
		}
		if removed {
			fmt.Fprintf(cmd.OutOrStdout(), "Removed the whatdies hook from %s\n", path)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "No whatdies hook in %s\n", path)
		}
		return nil
	},
}

// checkCodexShell refuses an install that the user's shell would turn into a hook
// that never blocks.
func checkCodexShell(ctx context.Context, binary string) error {
	command, err := install.CodexHookCommand(binary)
	if err != nil {
		return err
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := verifyCodex(ctx, command, shell); err != nil {
		return fmt.Errorf("not installed: %w. Check your shell's startup files", err)
	}
	return nil
}

// checkGeminiShell refuses an install that bash -c would turn into a hook that never blocks or answers every command.
func checkGeminiShell(ctx context.Context, binary string) error {
	command, err := install.GeminiHookCommand(binary)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := verifyGemini(ctx, command); err != nil {
		return fmt.Errorf("not installed: %w", err)
	}
	return nil
}

func init() {
	for _, c := range []*cobra.Command{installCmd, uninstallCmd} {
		c.Flags().BoolVar(&installClaude, "claude", false, "target Claude Code")
		c.Flags().BoolVar(&installCodex, "codex", false, "target Codex")
		c.Flags().BoolVar(&installGemini, "gemini", false, "target Gemini CLI")
		c.Flags().BoolVar(&installProject, "project", false, "edit ./.claude/settings.json, ./.codex/hooks.json or ./.gemini/settings.json instead of the user's")
		rootCmd.AddCommand(c)
	}
}
