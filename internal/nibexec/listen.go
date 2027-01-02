// Package nibexec implements the hidden r42 nib-executor gRPC plugin service.
package nibexec

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/nibexec/research"
	"github.com/lonegunmanb/r42/internal/nibexec/tools"
	internalplan "github.com/lonegunmanb/r42/internal/plan"
	"github.com/lonegunmanb/sofa/nib/grpcutf8"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/lonegunmanb/sofa/nib/worker/executor/grpccontrol"
	nibsecrets "github.com/lonegunmanb/sofa/nib/worker/secrets"
	"google.golang.org/grpc"
)

const (
	gracefulStopTimeout    = 3 * time.Second
	staleSocketDialTimeout = 200 * time.Millisecond
)

// Run parses the nib-executor flags, validates the listen endpoint, and serves
// the ExecutorPlugin gRPC service until ctx is canceled.
func Run(ctx context.Context, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("nib-executor", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", os.Getenv("NIB_EXECUTOR_ENDPOINT"), "gRPC listen endpoint (unix:///absolute/path.sock or tcp://loopback:port)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("nib-executor: unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	endpoint := strings.TrimSpace(*listen)
	if endpoint == "" {
		return errors.New("nib-executor: --listen or NIB_EXECUTOR_ENDPOINT is required")
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	listener, cleanup, err := listenEndpoint(ctx, endpoint)
	if err != nil {
		return err
	}
	defer cleanup()
	return serveGRPC(ctx, newGRPCServer(NewServerWithOptions(ServerOptions{
		SecretResolver: defaultSecretResolver(),
	})), listener)
}

// ServerOptions configures optional dependencies of the nib-executor server.
// A nil SecretResolver falls back to the host-backed resolver, which resolves
// only SecretRefs declared on the assignment from host environment variables
// authorized by the owner namespace policy.
type ServerOptions struct {
	SessionOpener  research.SessionOpener
	SecretResolver nibsecrets.SecretResolver
}

// NewServerWithOptions returns a Server with the default r42.research.v1
// executor registered. A nil SessionOpener falls back to the production
// container/AutoMTLS session opener.
func NewServerWithOptions(opts ServerOptions) *Server {
	server := NewServer()
	executor := newDefaultResearchExecutor(opts.SessionOpener, opts.SecretResolver)
	_ = server.RegisterExecutor(research.ExecutorResearchV1, executor)
	return server
}

func newDefaultResearchExecutor(opener research.SessionOpener, resolver nibsecrets.SecretResolver) *research.ResearchExecutor {
	if opener == nil {
		opener = research.NewContainerSessionOpener()
	}
	if resolver == nil {
		resolver = defaultSecretResolver()
	}
	executor := research.NewResearchExecutor(opener)
	executor.SecretResolver = resolver
	executor.ToolsFactory = func(
		_ modulespec.ResearchPlan,
		definitions map[string]internalplan.ToolSpec,
		resolvedSecrets *nibsecrets.ResolvedSecrets,
	) (research.PhaseToolRegistry, func() error) {
		return tools.NewTaskToolRegistryFromResolved(resolvedSecrets, tools.ToolDefinitionSet(definitions))
	}
	return executor
}

func defaultSecretResolver() nibsecrets.SecretResolver {
	return nibsecrets.NewHostResolver(nibsecrets.HostResolverOptions{})
}

func parseEndpoint(endpoint string) (string, string, error) {
	if endpoint == "" {
		return "", "", errors.New("nib-executor: listen endpoint is required")
	}
	scheme, address, found := strings.Cut(endpoint, "://")
	if !found {
		return "", "", fmt.Errorf("nib-executor: endpoint %q must use unix:// or tcp://", endpoint)
	}
	switch scheme {
	case "unix":
		if address == "" || !filepath.IsAbs(address) {
			return "", "", fmt.Errorf("nib-executor: unix endpoint %q must be an absolute path", endpoint)
		}
		return "unix", address, nil
	case "tcp":
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return "", "", fmt.Errorf("nib-executor: invalid tcp endpoint %q: %w", endpoint, err)
		}
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 0 || portNumber > 65535 {
			return "", "", fmt.Errorf("nib-executor: invalid tcp port in %q", endpoint)
		}
		loopback, err := numericLoopbackHost(host)
		if err != nil {
			return "", "", fmt.Errorf("nib-executor: tcp endpoint %q must bind a loopback address", endpoint)
		}
		return "tcp", net.JoinHostPort(loopback, port), nil
	default:
		return "", "", fmt.Errorf("nib-executor: unsupported endpoint scheme %q", scheme)
	}
}

func numericLoopbackHost(host string) (string, error) {
	if strings.EqualFold(host, "localhost") {
		return "127.0.0.1", nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("host %q is not a loopback address", host)
	}
	return ip.String(), nil
}

func listenEndpoint(_ context.Context, endpoint string) (net.Listener, func(), error) {
	network, address, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, nil, err
	}
	if network == "tcp" {
		listener, listenErr := net.Listen("tcp", address)
		if listenErr != nil {
			return nil, nil, fmt.Errorf("nib-executor: listen %s: %w", endpoint, listenErr)
		}
		var once sync.Once
		cleanup := func() {
			once.Do(func() { _ = listener.Close() })
		}
		return listener, cleanup, nil
	}
	dir := filepath.Dir(address)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("nib-executor: create socket directory %s: %w", dir, err)
	}
	if err := checkPrivateSocketDir(dir); err != nil {
		return nil, nil, err
	}
	if err := removeStaleSocket(address); err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("unix", address)
	if err != nil {
		return nil, nil, fmt.Errorf("nib-executor: listen %s: %w", endpoint, err)
	}
	unixListener, ok := listener.(*net.UnixListener)
	if !ok {
		_ = listener.Close()
		return nil, nil, fmt.Errorf("nib-executor: listen %s: unexpected listener type %T", endpoint, listener)
	}
	unixListener.SetUnlinkOnClose(false)
	socketInfo, err := os.Lstat(address)
	if err != nil || socketInfo.Mode()&os.ModeSocket == 0 {
		_ = unixListener.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("nib-executor: inspect socket %s: %w", address, err)
		}
		return nil, nil, fmt.Errorf("nib-executor: unexpected non-socket path %s after listen", address)
	}
	if err := os.Chmod(address, 0o600); err != nil {
		_ = unixListener.Close()
		removeOwnedSocket(address, socketInfo)
		return nil, nil, fmt.Errorf("nib-executor: chmod socket %s: %w", address, err)
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = unixListener.Close()
			removeOwnedSocket(address, socketInfo)
		})
	}
	return unixListener, cleanup, nil
}

func removeStaleSocket(address string) error {
	info, err := os.Lstat(address)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("nib-executor: inspect socket path %s: %w", address, err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("nib-executor: refusing to remove non-socket path %s", address)
	}
	conn, dialErr := net.DialTimeout("unix", address, staleSocketDialTimeout)
	if dialErr == nil {
		_ = conn.Close()
		return fmt.Errorf("nib-executor: unix endpoint %s is already in use", address)
	}
	if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, syscall.ENOENT) {
		return fmt.Errorf("nib-executor: cannot confirm socket %s is stale: %w", address, dialErr)
	}
	current, err := os.Lstat(address)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("nib-executor: inspect socket path %s: %w", address, err)
	}
	if current.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("nib-executor: refusing to remove non-socket path %s", address)
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("nib-executor: socket %s changed while checking staleness", address)
	}
	if err := os.Remove(address); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("nib-executor: remove stale socket %s: %w", address, err)
	}
	return nil
}

func removeOwnedSocket(address string, owned os.FileInfo) {
	current, err := os.Lstat(address)
	if err != nil {
		return
	}
	if current.Mode()&os.ModeSocket == 0 || !os.SameFile(owned, current) {
		return
	}
	_ = os.Remove(address)
}

func newGRPCServer(plugin nibexecutorv1.ExecutorPluginServer) *grpc.Server {
	server := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			grpcutf8.UnaryServerInterceptor(),
			grpccontrol.UnaryServerInterceptor(),
		),
		grpc.ChainStreamInterceptor(
			grpcutf8.StreamServerInterceptor(),
			grpccontrol.StreamServerInterceptor(),
		),
	)
	nibexecutorv1.RegisterExecutorPluginServer(server, plugin)
	return server
}

func serveGRPC(ctx context.Context, server *grpc.Server, listener net.Listener) error {
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()
	select {
	case err := <-serveErr:
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return fmt.Errorf("nib-executor: serve: %w", err)
	case <-ctx.Done():
		graceful := make(chan struct{})
		go func() {
			server.GracefulStop()
			close(graceful)
		}()
		timer := time.NewTimer(gracefulStopTimeout)
		defer timer.Stop()
		select {
		case <-graceful:
		case <-timer.C:
			server.Stop()
		}
		err := <-serveErr
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return fmt.Errorf("nib-executor: serve: %w", err)
	}
}
