package manager

import (
	"fmt"
	"sync"

	"github.com/rancher/support-bundle-kit/pkg/types"
)

type ManagerStatus struct {
	sync.RWMutex
	types.ManagerStatus
	moreNodeErrors int
}

func (s *ManagerStatus) SetPhase(phase types.ManagerPhase) {
	s.Lock()
	defer s.Unlock()
	s.Phase = phase
}

func (s *ManagerStatus) SetError(message string) {
	s.Lock()
	defer s.Unlock()
	s.Error = true
	s.ErrorMessage = message
}

func (s *ManagerStatus) SetProgress(progress int) {
	s.Lock()
	defer s.Unlock()
	s.Progress = progress
}

func (s *ManagerStatus) SetSecretScanFindings(n int) {
	s.Lock()
	defer s.Unlock()
	s.SecretScanFindings = n
}

// AddNodeError records a short node collection problem for /status. Past
// the cap the last entry says how many more there are.
func (s *ManagerStatus) AddNodeError(message string) {
	s.Lock()
	defer s.Unlock()
	n := len(s.NodeErrors)
	if n < types.MaxStatusNodeErrors {
		s.NodeErrors = append(s.NodeErrors, message)
		return
	}
	if s.moreNodeErrors == 0 {
		s.moreNodeErrors = 1 // the entry replaced below
	}
	s.moreNodeErrors++
	s.NodeErrors[n-1] = fmt.Sprintf("... and %d more, see bundleGenerationError.log", s.moreNodeErrors)
}

func (s *ManagerStatus) SetFileinfo(filename string, filesize int64) {
	s.Lock()
	defer s.Unlock()
	s.FileName = filename
	s.FileSize = filesize
}
