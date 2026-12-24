# Kite

AI-driven end-to-end tests for Android and iOS. You write a test in plain language. Kite plans it into
steps, drives an emulator or simulator through [agent-device](https://github.com/callstack/agent-device),
checks every step, checks the backend, and writes a report with screenshots and video.

This version covers **local runs** only: tests run on your machine, on one device or on several emulators at once.

## Quick start

```bash
# 1. Build (Go 1.27+). The result is one file with nothing else to install.
make build
alias kite="$PWD/build/kite"

# 2. Try the pipeline without a device or API key (built-in fake app, offline models)
kite run --config examples/demo/kite.yaml
open examples/demo/kite-results/*/index.html

# 3. Run against a real emulator/simulator
npm install -g agent-device          # Node.js 22.12+
agent-device doctor                  # checks Android SDK / Xcode setup
export ANTHROPIC_API_KEY=...
cp kite.example.yaml kite.yaml       # then edit app id, build path, device, hooks
kite run --label smoke
```

Commands:

| Command | What it does |
|---|---|
| `kite run [keys...] [--label L] [--platform android\|ios] [--device NAME]` | Run tests |
| `kite run --parallel 3` | Run on 3 Android emulators at once (see Parallel runs) |
| `kite run --driver fake --models heuristic` | Dry run with no device and no API calls |
| `kite run --replan` | Ignore saved plans and plan again |
| `kite plan <key> [--force]` | Create or refresh a plan without running it, to review it first |
| `kite list [--label L]` | List tests |

Exit codes: `0` all passed, `1` a test failed, `2` infrastructure or usage error (device, hook, model or config problem).
A broken emulator is never reported as a failed test.

## Writing a test

Tests use the Autosana format plus optional fields, so existing files work as they are.

```yaml
key: business-cashout
name: Business Cashout
labels: [android, ios, smoke]      # platforms + suites
priority: high                      # optional: high runs first
timeout: 5m                         # optional
setup_hooks:
  - generate-phone-number           # outputs {{phone_number}}
  - create-business-user
  - topup-balance:
      amount: 500
teardown_hooks:                     # optional: runs even when the test fails
  - delete-business-user
instructions: |-
  Enter {{phone_number}} and tap Continue.
  Tap Cash out.
  Enter "200" and tap Cash out now.
  Check that the screen shows AED 200.
checks:                             # optional: backend state decides the result
  - hook: get-cashout
    expect: { status: PENDING, amount: 200 }
```

The first run saves `business-cashout.plan.yaml` next to the test. Commit it and review it like code.
Kite plans again only when the instructions change (or with `--replan`).

### Hooks

A hook is any command registered under `hooks:` in `kite.yaml`. Kite runs it with `/bin/sh -c` and passes:

- `KITE_PARAMS` (JSON) and `KITE_PARAM_<NAME>` for the hook's parameters
- `KITE_VARS` (JSON) and `KITE_VAR_<NAME>` for variables set by earlier hooks

The hook prints one JSON object. Setup hooks' top-level values become `{{variables}}`. Check hooks' output is
compared with `expect` (dot paths like `transfer.status` work). A setup hook that fails stops the test as an
infra error. Teardown always runs.

## How it works

```
kite (cli)
 └─ runner                     one test's lifecycle; teardown and cleanup always run
     ├─ spec                   test files, plans, variables, kite.yaml
     ├─ hooks   (setup)        ─► your backend
     ├─ planner                ─► models (LLM)      → <key>.plan.yaml, cached
     ├─ executor (per step)
     │   ├─ driver             ─► agent-device → XCTest / ADB → emulator or simulator
     │   ├─ models             LLM picks an action, Jev scores the outcome (LLM on escalation)
     │   ├─ recorder           screenshots, actions.jsonl, video
     │   └─ verdict  (step)    pass ≥ 0.95, fail ≤ 0.2, between → escalate
     ├─ hooks   (checks)       ─► your backend
     ├─ verdict (test)         infra error, then backend checks, then step scores
     ├─ hooks   (teardown)
     └─ reporter               report.html / report.json, plus an LLM explanation for failures
```

| Package | Responsibility |
|---|---|
| `cmd/kite` | The `kite` command |
| `internal/spec` | Test format, plan files, `{{variables}}`, `kite.yaml` |
| `internal/driver` | Kite's own `Screen`, `Element`, `Action` types and the `Driver` / `Session` interfaces. No tool's own types. |
| `internal/driver/agentdevice` | Runs `agent-device <cmd> --session <id> --json` |
| `internal/driver/fake` | In-memory demo app for tests and dry runs |
| `internal/models` | Planning, actions, scores and explanations: LLM (Anthropic, Gemini), Jev and offline versions; the router and the per-test call budget. Prompts are in `prompts/`. |
| `internal/hooks` | Setup, check and teardown hooks |
| `internal/planner` | Plans tests and caches plans next to the test files |
| `internal/executor` | The step loop: read screen, decide, act, score; stuck and timeout detection |
| `internal/verdict` | Step and test verdicts. A failed backend check always fails the test. |
| `internal/recorder` | Screenshots before and after each step, element lists, `actions.jsonl` (by stable element key, for replay), video |
| `internal/reporter` | Per-test and summary reports |
| `internal/runner` | Runs tests end to end, on one device or several |

`make test` runs the tests. `make dist VERSION=0.2.0` builds one zip per platform for a release.

### Swapping the device framework

Everything outside `internal/driver/*` uses only the types in `internal/driver`. To add Maestro, Appium or another
tool, write a `Driver` that translates its screens and actions, register it in `cmd/kite/main.go`, and set `driver:` in
`kite.yaml`. Plans and replay logs store an element's test id or role+text, never a framework ref, so they keep
working after a swap.

### Models

`models.decision` picks who does what on each step:

- `jev` (default): a cheap LLM picks each action and Jev scores whether the step reached its expected
  outcome. The LLM also plans, explains failures, and scores when Jev is unsure or unavailable.
  Jev is called through TypeSafe's System One API (`JEV_API_KEY`); it sees the screen's text, not the screenshot.
- `llm`: the LLM plans, decides, scores and explains.
- `heuristic`: word matching with no network. Only for dry runs and tests.

Every prompt that expects JSON carries strict output rules. A reply that still is not valid JSON is sent back to the
model once with the parser's complaint; a second bad reply is a model error (infra error, never a failed test). A rate
limit (HTTP 429) is waited out for up to 70 seconds, since parallel devices share one key.

The LLM provider follows the model name in `models.llm`: `claude-*` calls Anthropic (`ANTHROPIC_API_KEY`),
`gemini-*` calls Google's Gemini API (`GEMINI_API_KEY`). With a Gemini `model` and no `planner_model`, the
planner uses the same model, so one key is enough.

### Retries

`retries: N` in `kite.yaml` reruns a test that failed or hit an infra error, up to N more times, each from a clean
start (setup hooks, reinstall, teardown). The test passes if any attempt passes; the summary says how many tests
passed only after a retry, and every attempt keeps its own report (`<key>-<platform>-attempt2`, ...). The default is 0.

### Parallel runs

`parallel: N` in `kite.yaml`, or `kite run --parallel N`, runs tests on N Android emulators at once. Kite starts N
read-only copies of the emulator named in `device:`, gives each one tests from a shared queue until none are left,
and stops the copies at the end (also on Ctrl-C). A copy drops its changes when it stops, so every run starts clean.
Between tests on one copy the app is reinstalled, as in a normal run. Console lines start with the copy's id, such as
`[emulator-5556]`, and the reports name the device.

- A copy that crashes or freezes is replaced with a fresh one and its test runs again (at most one replacement per
  starting device). If no replacement boots, the other copies finish the run.
- An emulator that dies mid-test can stay claimed by agent-device under its old id. Kite skips claimed ids when it
  starts copies. To clear old claims: `agent-device daemon stop`, boot an emulator on that id, then
  `agent-device device release --stale`.
- Close the emulator's own window first: an open normal instance blocks read-only copies.
- Each copy needs about 4 GB of memory. The copies have no window when the `CI` variable is set.
- Android only for now. Kite never starts more copies than there are tests.
- With `--serial <id>`, that running emulator is one of the N and Kite starts N-1 copies. It must run with
  `-read-only` too, or it blocks the copies. This is how CI puts several devices on one machine.

### Several machines (GitHub Actions)

`kite run --queue github` shares the selected tests with the other runners of the same workflow run. Every runner
has the same test list; a runner takes a test by creating a git ref named after it, which GitHub allows only once, so
each test runs on exactly one runner and a free runner always takes the next one. A runner whose device fails gives
its test back and stops. The job needs `GITHUB_TOKEN` with `contents: write`.

`kite report merge --out <dir> --label <label> <results-dir> ...` joins the runners' result folders into one report
and one exit code. A test that no runner finished is an infra error, never missing.

`kite run --serial emulator-5554` uses a device that is already running. `make dist` builds the zips a
runner installs. Any repository can run its tests on GitHub Actions with the reusable workflow `.github/workflows/e2e-android.yml`.

Make screens testable: Kite reads the accessibility tree, so give interactive elements a Compose `testTag`
(with `testTagsAsResourceId`) on Android and an `accessibilityIdentifier` on iOS.

## Reports

Each run writes `kite-results/<timestamp>/`:

- `index.html`, `summary.json`: all tests
- `<key>-<platform>/report.html`: steps, actions, scores, screenshots, links into the video, checks, hooks,
  and for failures an AI explanation (advice only, never changes the result)
- `<key>-<platform>/actions.jsonl`: every action with its element key, model, confidence and video offset
- `<key>-<platform>/screens/*.txt`: the element lists the models saw

## Not in this version

- Cloud runs, sharding across machines and the job queue
- Parallel runs on iOS
- `kite replay` from `actions.jsonl`
- Uploading evidence to S3
