//go:build !windows

package nibexec

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func dialUnixPlugin(t *testing.T, socket string) (*grpc.ClientConn, nibexecutorv1.ExecutorPluginClient) {
	t.Helper()
	conn, err := grpc.NewClient(
		"passthrough:///"+socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}),
	)
	require.NoError(t, err)
	return conn, nibexecutorv1.NewExecutorPluginClient(conn)
}

func handshakeUnix(t *testing.T, client nibexecutorv1.ExecutorPluginClient) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := client.Handshake(ctx, &nibexecutorv1.HandshakeRequest{ProtocolVersion: 2}, grpc.WaitForReady(true))
	require.NoError(t, err)
	assert.Equal(t, "r42-executor", resp.GetPluginName())
}

func TestRunServesUnixSocketAndCleansUp(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "run")
	socket := filepath.Join(dir, "executor.sock")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, []string{"--listen", "unix://" + socket}, io.Discard)
	}()

	require.Eventually(t, func() bool {
		info, err := os.Lstat(socket)
		return err == nil && info.Mode()&os.ModeSocket != 0
	}, 5*time.Second, 10*time.Millisecond)

	conn, client := dialUnixPlugin(t, socket)
	handshakeUnix(t, client)
	require.NoError(t, conn.Close())

	info, err := os.Lstat(socket)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not exit after context cancellation")
	}
	_, err = os.Lstat(socket)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestListenEndpointRequiresPrivateUnixDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	require.NoError(t, os.Mkdir(shared, 0o770))
	require.NoError(t, os.Chmod(shared, 0o770))
	sharedSocket := filepath.Join(shared, "executor.sock")
	_, _, err := listenEndpoint(t.Context(), "unix://"+sharedSocket)
	require.Error(t, err)
	require.ErrorContains(t, err, "0700")
	info, statErr := os.Stat(shared)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o770), info.Mode().Perm())
	_, socketErr := os.Lstat(sharedSocket)
	require.ErrorIs(t, socketErr, os.ErrNotExist)

	private := filepath.Join(root, "private")
	require.NoError(t, os.Mkdir(private, 0o700))
	require.NoError(t, os.Chmod(private, 0o700))
	listener, cleanup, err := listenEndpoint(t.Context(), "unix://"+filepath.Join(private, "executor.sock"))
	require.NoError(t, err)
	t.Cleanup(cleanup)
	assert.NotNil(t, listener)
}

func TestListenEndpointRefusesLiveUnixSocket(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "private")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))
	socket := filepath.Join(dir, "executor.sock")

	listener, cleanup, err := listenEndpoint(t.Context(), "unix://"+socket)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	originalInfo, err := os.Lstat(socket)
	require.NoError(t, err)

	serveCtx, cancelServe := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveGRPC(serveCtx, newGRPCServer(NewServer()), listener)
	}()
	var stopOnce sync.Once
	stopServe := func() {
		stopOnce.Do(func() {
			cancelServe()
			select {
			case err := <-serveDone:
				if err != nil {
					t.Errorf("serveGRPC: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("serveGRPC did not stop")
			}
		})
	}
	t.Cleanup(stopServe)

	conn, client := dialUnixPlugin(t, socket)
	handshakeUnix(t, client)

	_, _, secondErr := listenEndpoint(t.Context(), "unix://"+socket)
	require.Error(t, secondErr)
	require.ErrorContains(t, secondErr, "in use")

	stillThere, err := os.Lstat(socket)
	require.NoError(t, err)
	assert.True(t, os.SameFile(originalInfo, stillThere), "second listener must leave the live endpoint untouched")
	handshakeUnix(t, client)
	require.NoError(t, conn.Close())

	stopServe()
	cleanup()
	_, err = os.Lstat(socket)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestListenEndpointRemovesOnlyStaleOrOwnedSocket(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "private")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o700))

	t.Run("rebinds stale socket and cleans it up", func(t *testing.T) {
		t.Parallel()
		socket := filepath.Join(dir, "stale.sock")
		stale, err := net.Listen("unix", socket)
		require.NoError(t, err)
		unixListener, ok := stale.(*net.UnixListener)
		require.True(t, ok)
		unixListener.SetUnlinkOnClose(false)
		require.NoError(t, unixListener.Close())
		_, err = os.Lstat(socket)
		require.NoError(t, err)

		listener, cleanup, err := listenEndpoint(t.Context(), "unix://"+socket)
		require.NoError(t, err)
		require.NotNil(t, listener)
		cleanup()
		_, err = os.Lstat(socket)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("cleanup leaves a replacement socket untouched", func(t *testing.T) {
		t.Parallel()
		socket := filepath.Join(dir, "owned.sock")
		listener, cleanup, err := listenEndpoint(t.Context(), "unix://"+socket)
		require.NoError(t, err)
		require.NotNil(t, listener)

		require.NoError(t, os.Remove(socket))
		replacement, err := net.Listen("unix", socket)
		require.NoError(t, err)
		replacementListener, ok := replacement.(*net.UnixListener)
		require.True(t, ok)
		replacementListener.SetUnlinkOnClose(false)
		t.Cleanup(func() {
			_ = replacementListener.Close()
			_ = os.Remove(socket)
		})
		replacementInfo, err := os.Lstat(socket)
		require.NoError(t, err)

		cleanup()

		current, err := os.Lstat(socket)
		require.NoError(t, err)
		assert.True(t, os.SameFile(replacementInfo, current), "cleanup must not remove a replacement socket")
	})
}
