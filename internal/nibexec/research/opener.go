package research

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	pluginrunner "github.com/hashicorp/go-plugin/runner"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/provider"
	"github.com/lonegunmanb/r42/internal/sandbox"
	nibharness "github.com/lonegunmanb/sofa/nib/harness"
	harnessinstaller "github.com/lonegunmanb/sofa/nib/harness/installer"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	sandboxruntime "github.com/lonegunmanb/sofa/nib/sandbox/runtime"
	sandboxspec "github.com/lonegunmanb/sofa/nib/sandbox/spec"
	sdk "github.com/lonegunmanb/sofa/nib/sdk/go"
	harnessv2 "github.com/lonegunmanb/sofa/nib/sdk/go/harnessv2"
)

// PhaseOpenRequest describes the phase-specific harness, provider, model, and
// sandbox configuration needed to open one research session.
type PhaseOpenRequest struct {
	Phase        string
	Harness      harness.Spec
	Provider     *provider.Config
	Model        string
	Sandbox      sandbox.Spec
	WorkspaceDir string
	PluginLock   nibharness.PluginLockFile
}

// SessionOpener opens a phase-scoped runtime opener and returns a cleanup
// handle that must be invoked when the phase exits or the context is canceled.
type SessionOpener interface {
	OpenPhase(ctx context.Context, req PhaseOpenRequest) (runtime.Opener, func() error, error)
}

// ContainerSessionOpener prepares external nib.harness.v2 plugins and opens
// AutoMTLS container sessions for each research phase.
type ContainerSessionOpener struct {
	Installer *harnessinstaller.Installer
	// CacheRoot optionally overrides the installer cache root for tests or
	// callers with a custom cache location.
	CacheRoot string
	// ReleaseFetcher optionally overrides the installer release fetcher.
	ReleaseFetcher nibharness.ReleaseFetcher
	// Launcher overrides plugin launch after installer.Prepare. Nil uses the
	// production AutoMTLS launcher.
	Launcher func(ctx context.Context, prepared harnessinstaller.PreparedPlugin, req PhaseOpenRequest) (runtime.Opener, func() error, error)
}

// NewContainerSessionOpener returns a production session opener backed by the
// sofa harness installer and container runtime.
func NewContainerSessionOpener() *ContainerSessionOpener {
	return &ContainerSessionOpener{Installer: harnessinstaller.NewInstaller()}
}

var (
	newContainerRunnerFunc  = runtime.NewContainerRunnerFunc
	newHostSubprocessRunner = func(logger hclog.Logger, cmd *exec.Cmd) (pluginrunner.Runner, error) {
		return runtime.NewHostSubprocessRunner(logger, cmd)
	}
)

// OpenPhase prepares the phase harness plugin and opens a runtime opener.
func (o *ContainerSessionOpener) OpenPhase(ctx context.Context, req PhaseOpenRequest) (runtime.Opener, func() error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	workspaceDir := strings.TrimSpace(req.WorkspaceDir)
	if workspaceDir == "" {
		return nil, nil, errors.New("research: workspace directory is required")
	}
	harnessCfg, err := harness.ToNibHarnessConfig(req.Harness)
	if err != nil {
		return nil, nil, fmt.Errorf("research: prepare harness config for phase %q: %w", req.Phase, err)
	}
	installer := o.Installer
	if installer == nil {
		installer = harnessinstaller.NewInstaller()
	}
	platform := harnessinstaller.Platform{OS: goruntime.GOOS, Arch: goruntime.GOARCH}
	prepared, err := installer.Prepare(ctx, harnessCfg, platform, harnessinstaller.ResolveOptions{
		WorkingDir:     workspaceDir,
		CacheRoot:      strings.TrimSpace(o.CacheRoot),
		LockFile:       req.PluginLock,
		ReleaseFetcher: o.ReleaseFetcher,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("research: prepare harness plugin for phase %q: %w", req.Phase, err)
	}
	if o.Launcher != nil {
		return o.Launcher(ctx, prepared, req)
	}
	return launchPreparedPlugin(ctx, prepared, req)
}

// launchPreparedPlugin starts a verified plugin with a caller-owned context so
// cancellation during cold start kills the host subprocess or container and
// releases its resources deterministically.
func launchPreparedPlugin(ctx context.Context, prepared harnessinstaller.PreparedPlugin, req PhaseOpenRequest) (runtime.Opener, func() error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	workspaceDir := strings.TrimSpace(req.WorkspaceDir)
	cfg := runtime.NewClientConfig(runtime.OpenerOptions{})
	if strings.EqualFold(strings.TrimSpace(req.Sandbox.Runtime), "host") {
		hostCmd := exec.CommandContext(ctx, prepared.HostPath) //nolint:gosec // G204: prepared.HostPath is the installer-verified harness plugin
		if workspaceDir != "" {
			hostCmd.Dir = workspaceDir
		}
		hostCmd.Env = runtime.SanitizeHostBaseEnv(os.Environ())
		cfg.RunnerFunc = func(logger hclog.Logger, cmd *exec.Cmd, _ string) (pluginrunner.Runner, error) {
			if cmd != nil {
				hostCmd.Env = append(hostCmd.Env, cmd.Env...)
				if cmd.Stdin != nil {
					hostCmd.Stdin = cmd.Stdin
				}
			}
			return newHostSubprocessRunner(logger, hostCmd)
		}
		return launchClientConfig(ctx, cfg)
	}
	layout := containerSessionMountLayout(req, prepared)
	cfg.RunnerFunc = newContainerRunnerFunc(layout, "")
	return launchClientConfig(ctx, cfg)
}

func containerSessionMountLayout(req PhaseOpenRequest, prepared harnessinstaller.PreparedPlugin) sandboxruntime.SessionMountLayout {
	return sandboxruntime.SessionMountLayout{
		Sandbox:          toSandboxRuntimeConfig(req.Sandbox),
		HostOS:           goruntime.GOOS,
		Entrypoint:       prepared.ContainerPath,
		WorkingDir:       sandboxruntime.DefaultContainerWorkingDir,
		HostWorkspaceDir: strings.TrimSpace(req.WorkspaceDir),
		HarnessDir:       prepared.HostDir,
	}
}

type launchResult struct {
	rpc harnessv2.AgentHarnessClient
	err error
}

func launchClientConfig(ctx context.Context, cfg *plugin.ClientConfig) (runtime.Opener, func() error, error) {
	if cfg == nil || cfg.RunnerFunc == nil {
		return nil, nil, errors.New("research: plugin client config requires a runner")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	originalRunner := cfg.RunnerFunc
	var (
		runnerMu    sync.Mutex
		runner      pluginrunner.Runner
		stopped     bool
		shutdownErr error
	)
	stopRunner := func(current pluginrunner.Runner) error {
		if current == nil {
			return nil
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return current.Kill(stopCtx)
	}
	shutdown := func() {
		runnerMu.Lock()
		if stopped {
			runnerMu.Unlock()
			return
		}
		stopped = true
		current := runner
		runnerMu.Unlock()
		if err := stopRunner(current); err != nil {
			runnerMu.Lock()
			shutdownErr = err
			runnerMu.Unlock()
		}
	}
	cfg.RunnerFunc = func(logger hclog.Logger, cmd *exec.Cmd, tmpDir string) (pluginrunner.Runner, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		started, err := originalRunner(logger, cmd, tmpDir)
		if err != nil {
			return nil, err
		}
		owned := &onceKillRunner{Runner: started}
		runnerMu.Lock()
		if stopped {
			runnerMu.Unlock()
			_ = stopRunner(owned)
			return nil, context.Canceled
		}
		runner = owned
		runnerMu.Unlock()
		if err := ctx.Err(); err != nil {
			shutdown()
			return nil, err
		}
		return &ctxCheckedRunner{Runner: owned, ctx: ctx}, nil
	}
	client := plugin.NewClient(cfg)
	resultCh := make(chan launchResult, 1)
	go func() {
		if _, err := client.Start(); err != nil {
			resultCh <- launchResult{err: err}
			return
		}
		proto, err := client.Client()
		if err != nil {
			resultCh <- launchResult{err: err}
			return
		}
		raw, err := proto.Dispense(sdk.PluginName)
		if err != nil {
			resultCh <- launchResult{err: fmt.Errorf("dispense %q plugin: %w", sdk.PluginName, err)}
			return
		}
		rpc, ok := raw.(harnessv2.AgentHarnessClient)
		if !ok {
			resultCh <- launchResult{err: fmt.Errorf("dispensed plugin %T does not implement v2 AgentHarnessClient", raw)}
			return
		}
		resultCh <- launchResult{rpc: rpc}
	}()
	select {
	case <-ctx.Done():
		shutdown()
		select {
		case <-resultCh:
			client.Kill()
		case <-time.After(5 * time.Second):
		}
		return nil, nil, ctx.Err()
	case res := <-resultCh:
		if res.err != nil {
			shutdown()
			client.Kill()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, nil, ctxErr
			}
			return nil, nil, res.err
		}
		opener := runtime.NewGRPCClientOpener(res.rpc)
		var cleanupOnce sync.Once
		cleanup := func() error {
			cleanupOnce.Do(func() {
				shutdown()
				client.Kill()
			})
			runnerMu.Lock()
			defer runnerMu.Unlock()
			return shutdownErr
		}
		return opener, cleanup, nil
	}
}

// ctxCheckedRunner prevents a plugin process from starting after the caller's
// context has already been canceled.
type ctxCheckedRunner struct {
	pluginrunner.Runner
	ctx context.Context
}

func (r *ctxCheckedRunner) Start(ctx context.Context) error {
	if r == nil || r.Runner == nil {
		return errors.New("research: plugin runner is required")
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = r.ctx
	}
	return r.Runner.Start(ctx)
}

// onceKillRunner makes shutdown idempotent across the cancellation path and
// go-plugin's own failure cleanup so a partially started plugin is stopped once.
type onceKillRunner struct {
	pluginrunner.Runner
	once sync.Once
	err  error
}

func (r *onceKillRunner) Kill(ctx context.Context) error {
	r.once.Do(func() {
		r.err = r.Runner.Kill(ctx)
	})
	return r.err
}

func (r *onceKillRunner) ForceStop(ctx context.Context) error {
	return r.Kill(ctx)
}

// toSandboxRuntimeConfig maps the r42 sandbox spec onto the sofa sandbox runtime
// config, preserving the configured network verbatim.
func toSandboxRuntimeConfig(spec sandbox.Spec) sandboxspec.SandboxConfig {
	mounts := make([]sandboxspec.MountSpec, 0, len(spec.Mounts))
	for _, mount := range spec.Mounts {
		mounts = append(mounts, sandboxspec.MountSpec{
			Source:   mount.Source,
			Target:   mount.Target,
			ReadOnly: mount.ReadOnly,
		})
	}
	var resources *sandboxspec.ResourcesSpec
	if spec.Resources != nil {
		devices := make([]sandboxspec.DeviceSpec, 0, len(spec.Resources.Device))
		for _, device := range spec.Resources.Device {
			devices = append(devices, sandboxspec.DeviceSpec{Name: device, Count: 1})
		}
		resources = &sandboxspec.ResourcesSpec{
			CPUs:    spec.Resources.CPUs,
			Memory:  spec.Resources.Memory,
			Devices: devices,
		}
	}
	constraints := make([]sandboxspec.ConstraintSpec, 0, len(spec.Constraints))
	for _, constraint := range spec.Constraints {
		for _, value := range constraint.Values {
			constraints = append(constraints, sandboxspec.ConstraintSpec{
				Attribute: constraint.Key,
				Operator:  constraint.Op,
				Value:     value,
			})
		}
	}
	affinities := make([]sandboxspec.AffinitySpec, 0, len(spec.Affinities))
	for _, affinity := range spec.Affinities {
		for _, value := range affinity.Values {
			affinities = append(affinities, sandboxspec.AffinitySpec{
				Attribute: affinity.Key,
				Operator:  affinity.Op,
				Value:     value,
				Weight:    affinity.Weight,
			})
		}
	}
	return sandboxspec.SandboxConfig{
		Runtime:     spec.Runtime,
		Image:       spec.Image,
		Network:     spec.Network,
		Mounts:      mounts,
		Resources:   resources,
		Constraints: constraints,
		Affinities:  affinities,
	}
}
