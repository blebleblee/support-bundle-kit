// Package ports chooses the simulator's listening ports. The well-known ports
// (6443, 2379, 2380, 10250) are often taken on a support engineer's laptop by
// Rancher Desktop, k3d or another local cluster, so each port can be fixed,
// chosen freely, or picked automatically, and the choice is remembered in
// sim-home so a restarted simulator keeps the same ports (etcd stores its
// peer URL in its data directory).
package ports

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// Auto keeps the port saved in sim-home, else the default port if it is
	// free, else any free port.
	Auto = -1
	// Free always picks a free port.
	Free = 0

	DefaultAPIServer = 6443
	DefaultEtcd      = 2379
	DefaultEtcdPeer  = 2380
	DefaultKubelet   = 10250

	fileName = "ports.json"
)

// Ports are the simulator's listening ports.
type Ports struct {
	APIServer int `json:"apiserver"`
	Etcd      int `json:"etcd"`
	EtcdPeer  int `json:"etcdPeer"`
	Kubelet   int `json:"kubelet"`
}

// Defaults are the well-known ports.
func Defaults() Ports {
	return Ports{APIServer: DefaultAPIServer, Etcd: DefaultEtcd, EtcdPeer: DefaultEtcdPeer, Kubelet: DefaultKubelet}
}

// Resolve turns the requested ports (Auto, Free or a number) into concrete
// ones and saves them in simHome. Ports chosen in one call never collide.
func Resolve(requested Ports, simHome string) (Ports, error) {
	saved, _ := Load(simHome)
	def := Defaults()
	taken := map[int]bool{}
	pick := func(req, savedPort, defPort int) (int, error) {
		switch {
		case req > 0:
			taken[req] = true
			return req, nil
		case req == Auto && savedPort > 0 && !taken[savedPort] && Available(savedPort):
			taken[savedPort] = true
			return savedPort, nil
		case req == Auto && !taken[defPort] && Available(defPort):
			taken[defPort] = true
			return defPort, nil
		case req == Auto || req == Free:
			for i := 0; i < 20; i++ {
				p, err := FreePort()
				if err != nil {
					return 0, err
				}
				if !taken[p] {
					taken[p] = true
					return p, nil
				}
			}
			return 0, fmt.Errorf("no free port found")
		default:
			return 0, fmt.Errorf("invalid port %d", req)
		}
	}
	var out Ports
	var err error
	if out.APIServer, err = pick(requested.APIServer, saved.APIServer, def.APIServer); err != nil {
		return out, err
	}
	if out.Etcd, err = pick(requested.Etcd, saved.Etcd, def.Etcd); err != nil {
		return out, err
	}
	if out.EtcdPeer, err = pick(requested.EtcdPeer, saved.EtcdPeer, def.EtcdPeer); err != nil {
		return out, err
	}
	if out.Kubelet, err = pick(requested.Kubelet, saved.Kubelet, def.Kubelet); err != nil {
		return out, err
	}
	return out, Save(simHome, out)
}

// Available reports whether port is free. Binding alone is not proof: Go
// sets SO_REUSEADDR, and on macOS a specific address can then be bound while
// another process listens on the wildcard (Rancher Desktop's port forward on
// *:6443). So nothing may accept a connection on it, and both the wildcard
// and localhost must be bindable (the apiserver listens on 0.0.0.0).
func Available(port int) bool {
	p := strconv.Itoa(port)
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", p), 300*time.Millisecond); err == nil {
		_ = c.Close()
		return false
	}
	for _, host := range []string{"", "127.0.0.1"} {
		l, err := net.Listen("tcp", net.JoinHostPort(host, p))
		if err != nil {
			return false
		}
		_ = l.Close()
	}
	return true
}

// FreePort returns a port that was free a moment ago.
func FreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// Load reads the ports saved in simHome.
func Load(simHome string) (Ports, error) {
	var p Ports
	b, err := os.ReadFile(filepath.Join(simHome, fileName))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// Save writes the ports to simHome.
func Save(simHome string, p Ports) error {
	if err := os.MkdirAll(simHome, 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(simHome, fileName), append(b, '\n'), 0644)
}
