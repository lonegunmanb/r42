package research

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	pluginrunner "github.com/hashicorp/go-plugin/runner"
	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/sandbox"
	harnessinstaller "github.com/lonegunmanb/sofa/nib/harness/installer"
	sandboxruntime "github.com/lonegunmanb/sofa/nib/sandbox/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type blockingPluginRunner struct {
	startedOnce sync.Once
	started     chan struct{}
	killOnce    sync.Once
	killCh      chan struct{}

	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter

	mu    sync.Mutex
	kills int
}

func newBlockingPluginRunner() *blockingPluginRunner {
	stdoutR, stdoutW := io.Pipe()
	return &blockingPluginRunner{
		started: make(chan struct{}),
		killCh:  make(chan struct{}),
		stdoutR: stdoutR,
		stdoutW: stdoutW,
	}
}

func (r *blockingPluginRunner) Start(ctx context.Context) error {
	r.startedOnce.Do(func() { close(r.started) })
	select {
	case <-r.killCh:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *blockingPluginRunner) Diagnose(context.Context) string { return "blocking startup fixture" }

func (r *blockingPluginRunner) Stdout() io.ReadCloser { return r.stdoutR }

func (r *blockingPluginRunner) Stderr() io.ReadCloser {
	return io.NopCloser(strings.NewReader(""))
}

func (r *blockingPluginRunner) Name() string { return "blocking-plugin-runner" }

func (r *blockingPluginRunner) Wait(ctx context.Context) error {
	select {
	case <-r.killCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *blockingPluginRunner) Kill(context.Context) error {
	r.killOnce.Do(func() {
		r.mu.Lock()
		r.kills++
		r.mu.Unlock()
		close(r.killCh)
		_ = r.stdoutW.Close()
	})
	return nil
}

func (r *blockingPluginRunner) ID() string { return "blocking-plugin-runner" }

func (r *blockingPluginRunner) PluginToHost(pluginNet, pluginAddr string) (string, string, error) {
	return pluginNet, pluginAddr, nil
}

func (r *blockingPluginRunner) HostToPlugin(hostNet, hostAddr string) (string, string, error) {
	return hostNet, hostAddr, nil
}

func (r *blockingPluginRunner) killCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.kills
}

func TestContainerSessionMountLayoutPreservesBridgeAndHostBind(t *testing.T) {
	t.Parallel()

	hostWorkspace := t.TempDir()
	prepared := harnessinstaller.PreparedPlugin{
		Name:          "blocking",
		HostDir:       "/cache/plugin",
		HostPath:      "/cache/plugin/nib-harness-blocking",
		ContainerPath: "/.sofa/harness/nib-harness-blocking",
	}
	layout := containerSessionMountLayout(PhaseOpenRequest{
		Phase:        PhaseResearch,
		WorkspaceDir: hostWorkspace,
		Sandbox:      sandbox.Spec{Runtime: "container", Image: "research:latest", Network: "bridge"},
	}, prepared)

	assert.Equal(t, sandboxruntime.DefaultContainerWorkingDir, layout.WorkingDir)
	assert.Equal(t, hostWorkspace, layout.HostWorkspaceDir)
	assert.Equal(t, prepared.HostDir, layout.HarnessDir)
	assert.Equal(t, "bridge", layout.Sandbox.Network)
}

//nolint:paralleltest // Mutates package-level launcher seams; subtests run sequentially.
func TestContainerSessionOpener_StartupCancellation(t *testing.T) {
	origHostRunner := newHostSubprocessRunner
	origContainerRunner := newContainerRunnerFunc
	t.Cleanup(func() {
		newHostSubprocessRunner = origHostRunner
		newContainerRunnerFunc = origContainerRunner
	})

	//nolint:paralleltest // Subtests mutate shared package-level launcher seams.
	for _, runtimeName := range []string{"host", "container"} {
		t.Run(runtimeName, func(t *testing.T) {
			workspace := t.TempDir()
			pluginDir := filepath.Join(workspace, ".sofa", "plugins", "nib-harness-blocking")
			require.NoError(t, os.MkdirAll(pluginDir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(pluginDir, "nib-harness-blocking"), []byte("fixture"), 0o755))

			runner := newBlockingPluginRunner()
			newHostSubprocessRunner = func(hclog.Logger, *exec.Cmd) (pluginrunner.Runner, error) {
				return runner, nil
			}
			newContainerRunnerFunc = func(sandboxruntime.SessionMountLayout, string) func(hclog.Logger, *exec.Cmd, string) (pluginrunner.Runner, error) {
				return func(hclog.Logger, *exec.Cmd, string) (pluginrunner.Runner, error) {
					return runner, nil
				}
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opener := &ContainerSessionOpener{Installer: harnessinstaller.NewInstaller()}
			req := PhaseOpenRequest{
				Phase:        PhaseResearch,
				Harness:      harness.Spec{Name: "blocking"},
				Sandbox:      sandbox.Spec{Runtime: runtimeName, Image: "research:latest", Network: "bridge"},
				WorkspaceDir: workspace,
			}
			done := make(chan error, 1)
			go func() {
				_, cleanup, err := opener.OpenPhase(ctx, req)
				if cleanup != nil {
					_ = cleanup()
				}
				done <- err
			}()

			select {
			case <-runner.started:
			case <-time.After(5 * time.Second):
				t.Fatal("plugin startup did not reach the runner barrier")
			}
			cancelStart := time.Now()
			cancel()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
				assert.Less(t, time.Since(cancelStart), 2*time.Second, "cancellation must return promptly")
			case <-time.After(5 * time.Second):
				t.Fatal("OpenPhase did not return after task cancellation")
			}
			assert.Equal(t, 1, runner.killCount(), "partially started plugin must be shut down exactly once")
		})
	}
}
