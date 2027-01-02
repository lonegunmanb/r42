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

	"github.com/lonegunmanb/sofa/nib/grpcutf8"
	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/lonegunmanb/sofa/nib/worker/executor/grpccontrol"
	"google.golang.org/grpc"
)

const gracefulStopTimeout = 3 * time.Second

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
	return serveGRPC(ctx, newGRPCServer(NewServer()), listener)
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
		if !isLoopbackHost(host) {
			return "", "", fmt.Errorf("nib-executor: tcp endpoint %q must bind a loopback address", endpoint)
		}
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 0 || portNumber > 65535 {
			return "", "", fmt.Errorf("nib-executor: invalid tcp port in %q", endpoint)
		}
		return "tcp", address, nil
	default:
		return "", "", fmt.Errorf("nib-executor: unsupported endpoint scheme %q", scheme)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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
	if info, statErr := os.Lstat(address); statErr == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, nil, fmt.Errorf("nib-executor: refusing to remove non-socket path %s", address)
		}
		if err := os.Remove(address); err != nil {
			return nil, nil, fmt.Errorf("nib-executor: remove stale socket %s: %w", address, err)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("nib-executor: inspect socket path %s: %w", address, statErr)
	}
	listener, err := net.Listen("unix", address)
	if err != nil {
		return nil, nil, fmt.Errorf("nib-executor: listen %s: %w", endpoint, err)
	}
	if err := os.Chmod(address, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(address)
		return nil, nil, fmt.Errorf("nib-executor: chmod socket %s: %w", address, err)
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			_ = listener.Close()
			_ = os.Remove(address)
		})
	}
	return listener, cleanup, nil
}

func newGRPCServer(plugin *Server) *grpc.Server {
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
			<-graceful
		}
		err := <-serveErr
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return fmt.Errorf("nib-executor: serve: %w", err)
	}
}
