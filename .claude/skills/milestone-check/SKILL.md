---
name: milestone-check
description: Use when finishing an Arilbox milestone (M1, M2, …) or when asked "is the milestone done?". Runs every quality check, verifies the acceptance criteria from SPEC.md §19, updates CLAUDE.md status, and commits and tags the milestone.
---

# Closing a milestone

A milestone is done only when **all** checks pass **and** its acceptance criteria from
`SPEC.md` §19 are demonstrated, not just when the code compiles. Never mark a milestone done
with a failing or skipped check.

## Step 1: Know what "done" means

- Read the milestone's row in `SPEC.md` §19 (scope + acceptance criteria).
- List each criterion as a checkbox in your report. Anything in scope but not built = not done.
- Anything built that belongs to a **later** milestone: mention it; don't count it.

## Step 2: Run every check

Run these from the repo root, in order. Stop at the first failure, fix it, and start again.

```bash
test -z "$(gofmt -l .)"                 # formatting
go mod tidy && git diff --exit-code go.mod go.sum   # no stray / missing deps
go build ./...
go vet ./...
staticcheck ./...
go test -race -count=1 ./...
govulncheck ./...
```

If the web UI exists:

```bash
cd web && npm ci && npm run build && npm run check   # or the project's lint/type-check script
```

From **M2** on, the integration tests must also pass (they need root, real LXC and ZFS):

```bash
sudo -E env "PATH=$PATH" go test -tags lxc_integration -p 1 -count=1 ./...
```

If you cannot run `sudo` yourself, give the user this exact command, ask them to run it, and wait
for the output. Do not report the milestone as done until they confirm it passed.

## Step 3: Demonstrate the acceptance criteria

Show each criterion working for real, not only through tests. For example:

- **M1:** start `arilboxd` with `packaging/dev-config.toml` and run
  `curl -k https://localhost:8443/api/v1/host`; show the JSON.
- **M2:** create a container through the API, wait for the job, show it has an IP and can reach
  the internet; then delete it. Use an `arilbox-test-*` name.
- **M4:** snapshot → change a file → restore → the file is back to its old content.
- **M5:** install the Ollama app with GPU; `nvidia-smi` works inside; a forced failed update
  rolls back.

Include the commands and their (shortened) output in the report.

## Step 4: Check the docs and the tree

- [ ] `SPEC.md` matches what was built (API paths, config keys, behaviour). Update it if the
      design changed during the milestone.
- [ ] No `TODO`/`FIXME` without an issue or a note saying which milestone handles it.
- [ ] No secrets, local paths or machine-specific values committed (`git diff --stat` review).
- [ ] No generated files committed (`web/dist`, binaries, `*.db`).
- [ ] New dependencies were justified in commit messages, and `govulncheck` is clean.

## Step 5: Record it

1. Update the **Current status** section of `CLAUDE.md` to the next milestone
   (e.g. `M1 — Skeleton` → `M2 — Containers`).
2. Commit: `chore: close M1 (skeleton)`.
3. Tag: `git tag m1` (lowercase, milestone number), then `git push && git push --tags` if the
   user wants it pushed.
4. Remind the user to take a snapshot/backup of the dev machine before the next milestone if
   it's a VM.

## Report format

End with a short report:

```
Milestone M1 — Skeleton: DONE
Checks: gofmt ✓ tidy ✓ build ✓ vet ✓ staticcheck ✓ test -race ✓ govulncheck ✓
Acceptance:
  ✓ go test -race ./... green
  ✓ GET /api/v1/host returns host info (output below)
Docs: SPEC.md unchanged / updated §7 (…)
Next: M2 — Containers
```

If anything is not done, the first line says **NOT DONE** and lists what's missing.
