# CLAUDE.md

Go CLI that runs as a Claude Code or Codex `PreToolUse` hook, or a Gemini CLI `BeforeTool` hook, and decides ask or deny from what an infrastructure command would actually destroy. Public repository: nothing here may name real infrastructure.

<br/>

## Build & Test

```bash
make build           # Build binary to ./bin/whatdies
make test            # Unit tests with race detector and coverage
make cover           # Coverage report
make lint            # golangci-lint
make cover-check     # Fail below the coverage minimum
make demo            # End to end against a throwaway kind cluster
make e2e             # The demo, failing if the sequence of verdicts changes
```

Keep coverage at 90% or above, excluding `cmd/main.go`. `make cover-check` enforces it in CI.

<br/>

## Key Concepts

- **The verdict comes from state, not text.** That is the only reason this tool exists alongside text-matching guards. A rule that could be a regex over the command belongs in one of those, unless it is the static ask that covers what cannot be looked up
- **Never emit `allow`.** `verdict.Decision` has no such value on purpose: it would skip the permission prompt
- **A false "no decision" is the worst bug here.** `internal/engine/engine_test.go` `TestEverySpellingOfADestructiveCommandIsCaught` is the corpus. A new bypass goes there first. `TestOrdinaryCommandsAreLeftAlone` is its counterweight: a guard that prompts on `make test` gets uninstalled
- **Never run anything the agent has not been allowed to run.** So no `terraform plan` from the hook, no probe with a kubeconfig, server or binary the command chose (`noProbe`, `evaluateApply`), and `kubectl get` plus `config current-context` only. Helm releases are read the same way, from their Secrets, decoding only the manifest's kinds, names and resource policy, never the values (2026-11-06). Every name passed to a probe goes through `validName`, including names from the cluster: `kubectl delete pv/--kubeconfig=x` once loaded that config and ran its exec plugin before approval (found in review, 2026-11-05). Saved plans are decoded in process (`planfile.go`) for the same reason: `terraform show` started provider binaries from the directory the plan is applied from (replaced 2026-11-06)
- **Fail closed at every layer** (`docs/verdicts.md`, "When a check fails"). Verified against Claude Code by observing a marker file: a hook that timed out, crashed or was missing let the command run, until `onFailure: block` or `|| exit 2` was added (2026-11-05)
- **Codex fails open on everything but a deny or exit 2 with stderr** (openai/codex `codex-rs/hooks/src/events/pre_tool_use.rs` `parse_completed`), including ask and a timeout. So `hook --codex` turns ask into deny and sends a deny on stderr with exit 2, never stdout JSON, which a startup file that prints breaks; `CodexHookCommand` goes through `/bin/sh` with no quote or backslash, since fish reads `\'` inside single quotes as an escape; `install --codex` runs it under the user's shell with `-c` and `-lc` before writing. `internal/install/codex_shell_test.go` runs it under every installed shell with noisy startup files against those rules. Codex itself runs hooks with the passwd shell and `-c`, or `$SHELL -lc` without one (2026-11-06)
- **Gemini CLI blocks on a JSON deny whatever the exit code, or on other output with an exit code other than 0 and 1, and runs the command on no output, exit 2 included** (google-gemini/gemini-cli `packages/core/src/hooks/hookRunner.ts` `executeCommandHook`), and on a timeout. So `hook --gemini` prints one `{"decision":"deny"}` object on stdout and exits 2, which still blocks when a `$BASH_ENV` file printed first and broke the JSON; turns ask into deny, since Gemini asks only in an interactive session and older releases run the command; and answers every failure it can see, conflicting flags included, with that deny, since an error's exit 1 lets the command run. `GeminiHookCommand` captures whatdies' output under `bash -c` and prints a deny itself unless whatdies exited 0 silently or 2 with output, with `|| __whatdies_rc=$?` so a `set -e` cannot exit first. Gemini CLI expands `$NAME` in settings strings from its environment and `.env` files, so the wrapper uses only `__whatdies_` names: `rc=0` there made every command run (found in review, 2026-12-08); `install --gemini` runs it before writing and refuses a `$BASH_ENV` that exits or prints. `internal/install/gemini_shell_test.go` runs it under every bash found, with noisy and `set -e` startup files. A folder Gemini does not trust runs no settings hooks at all (2026-12-08)
- **Open messages by saying a safety hook stopped the command** (`verdict.Message`). Given only the reason, an agent took it for terraform's own odd output, re-ran the command and inspected the binary. With the opening sentence it followed the advice (2026-11-05)
- **A script's text comes from every write in the line and from the disk.** A write can be conditional (`[ -f x ] || echo ok > x`) or an append, so one that looks final must not hide the file (2026-11-05)
- **`TF_CLI_ARGS` from the user's environment is ignored, set by the command it is ask.** The first version treated both as ask and blocked every plan on a real shell that sets it (2026-11-05)
- **Advice must be something the tool can do.** `terraform plan -out=.terraform/x` fails when `.terraform/` does not exist, which is why `planPath` checks (2026-11-05)
- **`stateful.yaml` and `guards.yaml` are data.** A new resource type or guard attribute is a line there. A type missing from `stateful.yaml` still gets ask; a guard missing from `guards.yaml` is not seen, and is the only gap the file closes
- **Plan values are opened only for a type in `guards.yaml`, and only its guard keys are decoded** (`planvalues.go`). Every other value is stepped over by length, so a secret in the plan is never held as a string (2026-11-06)
- **A plan field, version, action or address the decoder does not know is ask.** Field numbers were observed in plans terraform wrote, not copied from its source, so a format change must surface as ask, never as no decision. That is also why `applyable` is not trusted: a plan with no changes has it false and still applies (2026-11-06)
- **Decode only the plan fields a verdict needs** (`planfile.go`, and `planvalues.go` for guard keys). Plans hold secrets in clear text, and what is never decoded cannot reach a message. `verdict.AskBecause` and `DenyBecause` clean every line, since text quoted from a plan, a cluster or the command reaches an agent. Calling `clean` at each quote missed some (2026-11-05)

<br/>

## Fixtures

Test data and the demo are synthetic. Do not copy a real plan, cluster name, address or account into them.

The saved plans in `internal/terraform/testdata/plans/` are written by real terraform through `generate.sh`, and `TestSavedPlansMatchTerraformShow` checks the decoder against the `terraform show -json` saved next to each. Regenerate them when a new Terraform release changes the format.

<br/>

## Local Runs

`examples/demo/demo.sh` must keep its own `KUBECONFIG`: `kind create cluster` otherwise switches the current context of the user's real kubeconfig.
