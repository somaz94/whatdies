package cli

import (
	"context"
	"errors"

	"github.com/spf13/cobra"

	"github.com/somaz94/whatdies/internal/engine"
	"github.com/somaz94/whatdies/internal/hook"
	"github.com/somaz94/whatdies/internal/verdict"
)

var hookCodex, hookGemini bool

var hookCmd = &cobra.Command{
	Use:   "hook [--codex | --gemini]",
	Short: "Read a pre-tool hook event on stdin and write the decision (run by the agent)",
	// Checked in RunE instead, so that a mistake under Gemini CLI still answers with a deny.
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		agent := hook.Claude
		switch {
		case hookGemini:
			agent = hook.Gemini
		case hookCodex:
			agent = hook.Codex
		}
		stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()
		var err error
		switch argsErr := cobra.NoArgs(cmd, args); {
		case hookCodex && hookGemini:
			err = hook.Refuse(stdout, stderr, agent, "the hook command names both --codex and --gemini, which cannot be used together. Reinstall it with whatdies install")
		case argsErr != nil && agent == hook.Gemini:
			err = hook.Refuse(stdout, stderr, agent, argsErr.Error())
		case argsErr != nil:
			return argsErr
		default:
			deps := engine.Default()
			eval := func(ctx context.Context, command, cwd string) verdict.Verdict {
				return engine.Evaluate(ctx, command, cwd, deps)
			}
			err = hook.Run(cmd.Context(), cmd.InOrStdin(), stdout, stderr, eval, hook.Deadline, agent)
		}
		// Gemini CLI runs the command on exit 1, the code any other error would get.
		if errors.Is(err, hook.ErrBlocked) || (err != nil && agent == hook.Gemini) {
			return exitError{2}
		}
		return err
	},
}

func init() {
	hookCmd.Flags().BoolVar(&hookCodex, "codex", false, "speak Codex's protocol, where ask becomes deny")
	hookCmd.Flags().BoolVar(&hookGemini, "gemini", false, "speak Gemini CLI's protocol, where ask becomes deny")
	rootCmd.AddCommand(hookCmd)
}
