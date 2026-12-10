# Development

Guide for building, testing, and contributing to this project.

<br/>

## Prerequisites

- Go, at the version in `go.mod`
- Make
- For the demo: kind, kubectl, terraform and a container engine

<br/>

## Build

```bash
make build           # Build binary → ./bin/whatdies
make clean           # Remove build artifacts
make install         # Install to /usr/local/bin
```

<br/>

## Testing

```bash
make test            # Run unit tests (alias)
make test-unit       # go test ./... -v -race -cover
make cover           # Generate coverage report
make cover-html      # Open coverage report in browser
make cover-check     # Fail below the minimum set in the Makefile
```

Unit tests pass on defects that only a real agent run exposes (an injected probe argument, a message read as tool output, a plan path that cannot be written, an environment variable that blocks a verdict). After changing verdict logic, also run `make demo` and one real agent session in the default permission mode (Decided 2026-11-05).

<br/>

## Code Quality

```bash
make fmt             # Format code (go fmt)
make vet             # Run go vet
make lint            # Run golangci-lint
```

<br/>

## Demo

```bash
make demo            # Build, then run examples/demo/demo.sh
make e2e             # The same, and fail if the sequence of verdicts changes
```

The demo creates a kind cluster named `whatdies-demo` with its own kubeconfig, and deletes it on exit. `test-e2e.yml` runs `make e2e`. On a pull request from a fork it waits for the `ok-to-test` label.

The GIF in the README replays output saved from a real run, because the recording container has none of `kubectl`, `helm` and `terraform`. When a verdict or its wording changes, regenerate both. The capture needs kind, helm and terraform, and downloads the AWS provider for the bucket scene, which it plans offline with fake credentials:

```bash
make build && examples/demo/capture.sh
docker run --rm -v "$PWD:/vhs" ghcr.io/charmbracelet/vhs examples/demo/demo.tape
```

<br/>

## Workflow

```bash
make check-gh        # Verify gh CLI is installed and authenticated
make branch name=feature-name   # Create feature branch from main
make pr title="feat: add feature"   # Test → push → create PR (auto-generates body)
```

`make pr` automatically:
1. Runs `go test ./... -race -cover` and `go vet`
2. Pushes the branch to origin
3. Generates PR body from commit history (categorized by `feat:`, `fix:`, `test:`, `docs:`)
4. Detects changed test packages and builds a test plan checklist
5. Creates the PR via `gh pr create`

<br/>

## CI/CD Workflows

| Workflow | Trigger | Description |
|----------|---------|-------------|
| `ci.yml` | push (main), PR, dispatch | Lint → Unit tests → Coverage minimum → Build → Version verify |
| `test-e2e.yml` | push (main), PR, dispatch | The demo against a real kind cluster, comparing the verdicts |
| `release.yml` | tag push `v*` | GoReleaser (binaries + Homebrew + Scoop) |
| `changelog-generator.yml` | after release, PR merge | Auto-generate CHANGELOG.md |
| `contributors.yml` | after changelog | Auto-generate CONTRIBUTORS.md |
| `stale-issues.yml` | daily cron | Auto-close stale issues |
| `dependabot-auto-merge.yml` | PR (dependabot) | Auto-merge minor/patch updates |
| `issue-greeting.yml` | issue opened | Welcome message |

### Workflow Chain

```
tag push v* → Create release (GoReleaser)
                └→ Generate changelog
                      └→ Generate Contributors
```

<br/>

## Conventions

- **Commits**: Conventional Commits (`feat:`, `fix:`, `docs:`, `refactor:`, `test:`, `ci:`, `chore:`)
- **Secrets**: `PAT_TOKEN` (the release, including the Homebrew tap and Scoop bucket), `GITLAB_TOKEN` (the GitLab backup). `GITHUB_TOKEN` needs no setup
- **paths-ignore**: `.github/workflows/**`, `**/*.md`
