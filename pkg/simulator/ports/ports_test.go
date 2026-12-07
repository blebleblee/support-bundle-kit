package ports

import (
	"net"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hold(t *testing.T, port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Skipf("cannot hold port %d: %v", port, err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

func TestResolveFreePortsAreDistinctAndSaved(t *testing.T) {
	home := t.TempDir()
	p, err := Resolve(Ports{}, home)
	require.NoError(t, err)
	seen := map[int]bool{}
	for _, v := range []int{p.APIServer, p.Etcd, p.EtcdPeer, p.Kubelet} {
		assert.Greater(t, v, 0)
		assert.False(t, seen[v], "ports must not collide")
		seen[v] = true
	}
	saved, err := Load(home)
	require.NoError(t, err)
	assert.Equal(t, p, saved)
}

func TestResolveAutoReusesSavedPorts(t *testing.T) {
	home := t.TempDir()
	first, err := Resolve(Ports{}, home)
	require.NoError(t, err)
	again, err := Resolve(Ports{APIServer: Auto, Etcd: Auto, EtcdPeer: Auto, Kubelet: Auto}, home)
	require.NoError(t, err)
	assert.Equal(t, first, again, "a restarted simulator keeps its ports")
}

func TestResolveAutoAvoidsATakenPort(t *testing.T) {
	home := t.TempDir()
	busy, err := FreePort()
	require.NoError(t, err)
	require.NoError(t, Save(home, Ports{APIServer: busy}))
	hold(t, busy) // e.g. Rancher Desktop took it since the last run
	p, err := Resolve(Ports{APIServer: Auto, Etcd: Free, EtcdPeer: Free, Kubelet: Free}, home)
	require.NoError(t, err)
	assert.NotEqual(t, busy, p.APIServer)
	assert.Greater(t, p.APIServer, 0)
}

func TestResolveExplicitPortsAreKept(t *testing.T) {
	p, err := Resolve(Ports{APIServer: 16443, Etcd: 12379, EtcdPeer: 12380, Kubelet: 20250}, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, Ports{APIServer: 16443, Etcd: 12379, EtcdPeer: 12380, Kubelet: 20250}, p)
	_, err = Resolve(Ports{APIServer: -5}, t.TempDir())
	assert.Error(t, err)
}

func TestAvailableSeesAWildcardListener(t *testing.T) {
	// like Rancher Desktop's port forward on *:6443
	l, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	assert.False(t, Available(l.Addr().(*net.TCPAddr).Port))
}
