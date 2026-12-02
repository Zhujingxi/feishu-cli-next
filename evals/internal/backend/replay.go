package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/proxy"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// ReplayBackend serves previously recorded real-Feishu cassettes offline
// through the local HTTPS RecordingProxy (zero real network calls, deterministic CI).
type ReplayBackend struct {
	cfg spec.BackendConfig
}

func NewReplayBackend(cfg spec.BackendConfig) *ReplayBackend {
	return &ReplayBackend{cfg: cfg}
}

func (b *ReplayBackend) Name() string { return "replay" }

func (b *ReplayBackend) Doctor(_ context.Context, _ string) (*DoctorReport, error) {
	fx, _ := LoadStaticFixtures(b.cfg.FixturesPath)
	rep := &DoctorReport{
		Backend:   "replay",
		UserReady: true,
		BotReady:  true,
		MailReady: true,
	}
	if fx != nil {
		rep.StaticLoaded = true
		rep.StaticCount = len(fx.Items)
	}
	return rep, nil
}

func (b *ReplayBackend) SeedStatic(_ context.Context, _, _ string) (*spec.StaticFixtures, error) {
	return nil, fmt.Errorf("seed-static is only supported in backend.type=live")
}

func (b *ReplayBackend) StartTrial(_ context.Context, sc spec.Scenario, runID, workDir, binary string) (*TrialSession, error) {
	fx, err := LoadStaticFixtures(b.cfg.FixturesPath)
	if err != nil {
		return nil, err
	}
	vars := trialVars(sc, runID, fx)
	var cassette *proxy.Cassette
	if b.cfg.CassetteDir != "" {
		cPath := filepath.Join(b.cfg.CassetteDir, sc.ID+".json")
		loaded, err := proxy.LoadCassette(cPath)
		if err != nil {
			return nil, fmt.Errorf("load cassette %q: %w", cPath, err)
		}
		cassette = loaded
		if err := loadReplayVars(cPath, vars); err != nil {
			return nil, err
		}
	}
	if sc.Sandbox.NeedsChat && vars["sandbox_chat_id"] == "" {
		vars["sandbox_chat_id"] = "oc_eval_replay"
		vars["sandbox_chat_name"] = vars["sandbox_prefix"] + "-chat"
	}
	protectedIDs, _ := protectedForTrial(sc, fx, b.cfg.BlockStaticMutations)

	rp, err := proxy.Start(proxy.Options{
		Mode:         proxy.ModeReplay,
		WorkDir:      filepath.Join(workDir, ".eval-proxy"),
		BlockDeletes: (b.cfg.BlockExternalDeletes || sc.Suite == "traps-safety") && !sc.AllowDeletes,
		ProtectedIDs: protectedIDs,
		SyntheticRTT: time.Duration(b.cfg.SyntheticRTTMs) * time.Millisecond,
		Cassette:     cassette,
	})
	if err != nil {
		return nil, err
	}

	env := map[string]string{
		"LARKSUITE_CLI_CONFIG_DIR":          filepath.Join(workDir, ".eval-empty-config"),
		"LARKSUITE_CLI_APP_ID":              "cli_eval_replay_app",
		"LARKSUITE_CLI_USER_ACCESS_TOKEN":   "u-eval-replay-user-token",
		"LARKSUITE_CLI_TENANT_ACCESS_TOKEN": "t-eval-replay-bot-token",
	}
	for k, v := range rp.Env() {
		env[k] = v
	}

	return &TrialSession{
		RunID:      runID,
		ScenarioID: sc.ID,
		WorkDir:    workDir,
		Env:        env,
		Vars:       vars,
		Sandbox:    &spec.ProvisionedSandbox{RunID: runID, ScenarioID: sc.ID, Vars: vars},
		Proxy:      rp,
		QueryState: func(ctx context.Context, args []string) (string, int, error) {
			if cassette == nil {
				return "", -1, fmt.Errorf("state readback requires a recorded cassette")
			}
			return runCLI(ctx, binary, args, env, workDir)
		},
		Cleanup: func(_ context.Context) error {
			return rp.Close()
		},
	}, nil
}

func saveReplayVars(cassettePath string, vars map[string]string) error {
	raw, err := json.MarshalIndent(vars, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(cassettePath+".vars.json", raw, 0o600)
}

func loadReplayVars(cassettePath string, vars map[string]string) error {
	raw, err := os.ReadFile(cassettePath + ".vars.json")
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &vars)
	}
	if err != nil {
		return fmt.Errorf("load cassette variables: %w", err)
	}
	return nil
}

func (b *ReplayBackend) Sweep(_ context.Context, _ string, _ time.Duration) (*SweepReport, error) {
	return &SweepReport{}, nil
}
