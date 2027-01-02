package research

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"

	"github.com/lonegunmanb/r42/internal/harness"
	"github.com/lonegunmanb/r42/internal/provider"
	"github.com/lonegunmanb/r42/internal/sandbox"
	harnessinstaller "github.com/lonegunmanb/sofa/nib/harness/installer"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	sandboxruntime "github.com/lonegunmanb/sofa/nib/sandbox/runtime"
	sandboxspec "github.com/lonegunmanb/sofa/nib/sandbox/spec"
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
}

// NewContainerSessionOpener returns a production session opener backed by the
// sofa harness installer and container runtime.
func NewContainerSessionOpener() *ContainerSessionOpener {
	return &ContainerSessionOpener{Installer: harnessinstaller.NewInstaller()}
}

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
	prepared, err := installer.Prepare(ctx, harnessCfg, platform, harnessinstaller.ResolveOptions{WorkingDir: workspaceDir})
	if err != nil {
		return nil, nil, fmt.Errorf("research: prepare harness plugin for phase %q: %w", req.Phase, err)
	}
	if strings.EqualFold(strings.TrimSpace(req.Sandbox.Runtime), "host") {
		opener, openErr := runtime.NewLocalSubprocessOpener(prepared.HostPath)
		if openErr != nil {
			return nil, nil, fmt.Errorf("research: open host harness for phase %q: %w", req.Phase, openErr)
		}
		return opener, opener.Close, nil
	}
	layout := sandboxruntime.SessionMountLayout{
		Sandbox:          toSandboxRuntimeConfig(req.Sandbox),
		HostOS:           goruntime.GOOS,
		Entrypoint:       prepared.ContainerPath,
		WorkingDir:       sandboxruntime.DefaultContainerWorkingDir,
		HostWorkspaceDir: workspaceDir,
		HarnessDir:       prepared.HostDir,
	}
	opener, err := runtime.NewContainerOpener(layout, runtime.OpenerOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("research: open container harness for phase %q: %w", req.Phase, err)
	}
	return opener, opener.Close, nil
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
