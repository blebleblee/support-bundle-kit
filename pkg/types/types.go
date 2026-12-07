// shared types for support bundle controller and manager
package types

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type SupportBundleState string

const (
	SupportBundleStateNone       = SupportBundleState("")
	SupportBundleStateGenerating = SupportBundleState("generating")
	SupportBundleStateReady      = SupportBundleState("ready")
	SupportBundleStateError      = SupportBundleState("error")

	// labels
	SupportBundleLabelKey = "rancher/supportbundle"
	KubevirtDrainKey      = "kubevirt.io/drain"

	SupportBundleManager = "support-bundle-manager"
	SupportBundleAgent   = "support-bundle-agent"

	PodCreationTimeout      = 5 * time.Minute
	PodCreationWaitInterval = time.Second
)

type ManagerPhase string

const (
	ManagerPhaseInit             = ManagerPhase("init")
	ManagerPhaseClusterBundle    = ManagerPhase("cluster bundle")
	ManagerPhasePrometheusBundle = ManagerPhase("prometheus bundle")
	ManagerPhaseNodeBundle       = ManagerPhase("node bundle")
	ManagerPhasePackaging        = ManagerPhase("package")
	ManagerPhaseDone             = ManagerPhase("done")
)

type ManagerStatus struct {
	// BundleName lets a client verify it is talking to its own run.
	BundleName   string
	Phase        ManagerPhase
	Error        bool
	ErrorMessage string
	Progress     int
	FileName     string
	FileSize     int64
	// SecretScanFindings is the number of credential-shaped strings found
	// in the bundle before packaging with --secret-scan (see secret-scan.txt
	// in the bundle). Omitted when zero.
	SecretScanFindings int `json:",omitempty"`
	// NodeErrors are short messages about node data missing from the bundle
	// (agents not started, nodes timed out, uploads rejected); the full list
	// is in bundleGenerationError.log. Omitted when empty, so older clients
	// see the same JSON as before. At most MaxStatusNodeErrors entries.
	NodeErrors []string `json:",omitempty"`
}

// MaxStatusNodeErrors caps ManagerStatus.NodeErrors.
const MaxStatusNodeErrors = 20

type SupportBundle struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SupportBundleSpec   `json:"spec,omitempty"`
	Status SupportBundleStatus `json:"status,omitempty"`
}

type SupportBundleSpec struct {
	IssueURL    string `json:"issueURL"`
	Description string `json:"description"`
}

type SupportBundleStatus struct {
	State    SupportBundleState `json:"state,omitempty"`
	Progress int                `json:"progress,omitempty"`
	FileName string             `json:"fileName,omitempty"`
	FileSize int64              `json:"fileSize,omitempty"`
}
