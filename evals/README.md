# `feishu-eval` — Modular Evaluation Framework for `feishu-cli-next`

Standalone Go module (`evals/go.mod`) with **zero edits to upstream `lark-cli` files**. Designed to benchmark `upstream` vs `feishu-cli-next` across pluggable **targets**, **harnesses**, **models**, **backends**, and **scenarios**.

## Modular Axes

| Axis | Package | Built-in Implementations | How to Swap |
|---|---|---|---|
| **Target (CLI arm)** | `internal/spec` | Any binary + env flags (`upstream`, `next`, etc.) | Edit `targets:` in matrix YAML |
| **Harness** | `internal/harness` | `builtin-react`, `claude-code`, `codex`, `opencode`, `exec` (any custom script/CLI) | Edit `harnesses:` in matrix YAML or call `harness.Register(...)` |
| **Model** | `internal/model` | `openai` (OpenAI / OpenRouter / DeepSeek / Qwen / vLLM), `anthropic`, `gemini`, `external` | Edit `models:` in matrix YAML or call `model.Register(...)` |
| **Backend** | `internal/backend` | `live` (real test Feishu org via guard/recording proxy), `replay` (offline VCR cassettes) | Set `backend.type: live` or `replay` |
| **Scenarios & Checks** | `internal/scenarios`, `internal/grader` | 18 Core-5 scenarios (`docs`, `im`, `sheets`, `base`, `mail`) + custom YAML files | Add YAML under `scenarios.custom_files` |

Every external harness (`claude-code`, `codex`, `opencode`, `exec`) automatically runs with a `PATH` telemetry shim around `lark-cli` so exact CLI call count, latency, exit codes, and discovery/execution/retry classification are captured consistently.

## 1. Layer-1 Offline Baseline Benchmark ($0 LLM)

```bash
# Build upstream lark-cli from repo root
make build

# Run deterministic startup / discovery / dry-run / error benchmark
cd evals
go run ./cmd/feishu-eval bench --baseline ../lark-cli --iterations 5 --json-out reports/upstream-bench.json

# Later, A/B compare against your fork binary (and verify kill-switch parity)
go run ./cmd/feishu-eval bench --baseline ../lark-cli --candidate ../feishu-cli-next --check-parity
```

## 2. Live Test Feishu Org Setup (One-Time)

Use a dedicated sandbox Feishu organization with an isolated config directory so evals never touch personal/production data:

```bash
export LARKSUITE_CLI_CONFIG_DIR="$HOME/.lark-cli-eval"
./lark-cli config init --new
./lark-cli auth login --recommend

# Verify auth & scopes
cd evals
go run ./cmd/feishu-eval doctor --binary ../lark-cli --config-dir ~/.lark-cli-eval

# Seed immutable read-only fixtures once (static oncall chat, long arch doc, bugs base)
go run ./cmd/feishu-eval seed-static --binary ../lark-cli --config-dir ~/.lark-cli-eval --out fixtures.local.json
```

All live agent traffic routes through `internal/proxy` (`LARKSUITE_CLI_PROXY_ENABLE=1` + ephemeral `LARKSUITE_CLI_CA_PATH`):
- **Safety guard**: blocks `DELETE` (unless `allow_deletes: true`) and blocks any mutation targeting protected static fixture IDs.
- **Exact HTTP audit**: records method, path, latency, identity (`user` vs `bot`), and bodies for deterministic grading.
- **Guaranteed teardown**: cleans up both setup-created and agent-created resources; run `feishu-eval sweep` to clean any leftover `eval-*` resources after an interrupted run.
- **Auto cassette recording**: set `record_cassette: true` to save redacted real Feishu responses to `cassettes/` for fast $0 offline replay (`backend.type: replay`).

## 3. Run an Experiment Matrix

```bash
cd evals
export OPENAI_API_KEY=...        # or ANTHROPIC_API_KEY / GEMINI_API_KEY
go run ./cmd/feishu-eval run --config configs/example-matrix.yaml --scenarios S1,S2,L1,T2,T3,X1,X4

# Re-render A/B scorecard anytime from saved JSONL archive
go run ./cmd/feishu-eval report --baseline upstream reports/<run>/results.jsonl
```
