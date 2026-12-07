package cmd

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/rancher/support-bundle-kit/pkg/manager"
)

var (
	sbm = &manager.SupportBundleManager{}
)

// managerCmd represents the manager command
var managerCmd = &cobra.Command{
	Use:   "manager",
	Short: "Support Bundle Kit manager",
	Long: `Support Bundle Kit manager

The manager collects following items:
- Cluster level bundle. Including resource manifests and pod logs.
- Any external bundles. e.g., Longhorn support bundle.

And it also waits for reports from support bundle agents. The reports contain:
- Logs of each node.`,
	Run: func(cmd *cobra.Command, args []string) {
		sbm.AccessTokenFromFlag = cmd.Flags().Changed("access-token")
		if err := sbm.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", err.Error())
			if errors.Is(err, manager.ErrInterrupted) {
				// only with --strict-exit
				os.Exit(manager.InterruptedExitCode)
			}
			os.Exit(1)
		}
	},
}

func getEnvStringSlice(key string) []string {
	value, ok := os.LookupEnv(key)
	if !ok {
		return []string{}
	}
	return strings.Split(value, ",")
}

func init() {
	rootCmd.AddCommand(managerCmd)
	managerCmd.PersistentFlags().StringSliceVar(&sbm.Namespaces, "namespaces", getEnvStringSlice("SUPPORT_BUNDLE_TARGET_NAMESPACES"), "List of namespaces delimited by ,")
	managerCmd.PersistentFlags().StringVar(&sbm.BundleName, "bundlename", os.Getenv("SUPPORT_BUNDLE_NAME"), "The support bundle name")
	managerCmd.PersistentFlags().StringVar(&sbm.CustomBundleFileName, "bundle-file-name", os.Getenv("SUPPORT_BUNDLE_FILE_NAME"), "The custom support bundle file name")
	managerCmd.PersistentFlags().StringVar(&sbm.OutputDir, "outdir", os.Getenv("SUPPORT_BUNDLE_OUTPUT_DIR"), "The directory to store the bundle")
	managerCmd.PersistentFlags().StringVar(&sbm.ManagerPodIP, "manager-pod-ip", os.Getenv("SUPPORT_BUNDLE_MANAGER_POD_IP"), "The support bundle manager's IP (pod runs this app)")
	managerCmd.PersistentFlags().StringVar(&sbm.ImageName, "image-name", os.Getenv("SUPPORT_BUNDLE_IMAGE"), "The support bundle image")
	managerCmd.PersistentFlags().StringVar(&sbm.ImagePullPolicy, "image-pull-policy", os.Getenv("SUPPORT_BUNDLE_IMAGE_PULL_POLICY"), "Pull policy of the support bundle image")
	managerCmd.PersistentFlags().StringVar(&sbm.NodeSelector, "node-selector", os.Getenv("SUPPORT_BUNDLE_NODE_SELECTOR"), "NodeSelector of agent DaemonSet. e.g., key1=value1,key2=value2")
	managerCmd.PersistentFlags().StringVar(&sbm.TaintToleration, "taint-toleration", os.Getenv("SUPPORT_BUNDLE_TAINT_TOLERATION"), "Toleration of agent DaemonSet. e.g., key1=value1:NoSchedule,key2=value2:NoSchedule")
	managerCmd.PersistentFlags().StringVar(&sbm.RegistrySecret, "registry-secret", os.Getenv("SUPPORT_BUNDLE_REGISTRY_SECRET"), "The registry secret for image pull")
	managerCmd.PersistentFlags().StringVar(&sbm.SpecifyCollector, "specify-collector", os.Getenv("SUPPORT_BUNDLE_COLLECTOR"), "Execute specify collector script. e.g., longhorn")
	managerCmd.PersistentFlags().StringSliceVar(&sbm.ExcludeResourceList, "exclude-resources", getEnvStringSlice("SUPPORT_BUNDLE_EXCLUDE_RESOURCES"), "List of resources to exclude. e.g., settings.harvesterhci.io,secrets")
	managerCmd.PersistentFlags().StringSliceVar(&sbm.BundleCollectors, "extra-collectors", getEnvStringSlice("SUPPORT_BUNDLE_EXTRA_COLLECTORS"), "Get extra resource for the specific components e.g., harvester")
	managerCmd.PersistentFlags().StringVar(&sbm.Description, "description", os.Getenv("SUPPORT_BUNDLE_DESCRIPTION"), "The support bundle description")
	managerCmd.PersistentFlags().StringVar(&sbm.IssueURL, "issue-url", os.Getenv("SUPPORT_BUNDLE_ISSUE_URL"), "The support bundle issue url")
	managerCmd.PersistentFlags().BoolVar(&sbm.NodeSupportconfig, "node-supportconfig", getEnvBool("SUPPORT_BUNDLE_NODE_SUPPORTCONFIG"), "Run SUSE supportconfig on non-Harvester nodes with --node-collectors=auto (heavy, writes temporarily to the host)")
	managerCmd.PersistentFlags().StringVar(&sbm.AccessToken, "access-token", os.Getenv(manager.AccessTokenEnv), "Optional per-run token required to read the status, download the bundle and upload node bundles (header X-Support-Bundle-Token or query parameter token). Prefer the environment variable: a flag value is visible in the process list")
	managerCmd.PersistentFlags().Int64Var(&sbm.NodeBundleMaxBytes, "node-bundle-max-bytes", getEnvInt64("SUPPORT_BUNDLE_NODE_BUNDLE_MAX_BYTES"), "Largest accepted node bundle upload in bytes (0: no limit)")
	managerCmd.PersistentFlags().Int64Var(&sbm.NodeUploadBudgetBytes, "node-upload-budget-bytes", getEnvInt64("SUPPORT_BUNDLE_NODE_UPLOAD_BUDGET_BYTES"), "Largest total of all accepted node bundle uploads in bytes (0: no limit)")
	managerCmd.PersistentFlags().DurationVar(&sbm.ListRequestTimeout, "list-request-timeout", parseDurationString(os.Getenv("SUPPORT_BUNDLE_LIST_REQUEST_TIMEOUT")), "Time limit for one list request (one page) of the cluster collection (0: no limit)")
	managerCmd.PersistentFlags().DurationVar(&sbm.ListResourceTimeout, "list-resource-timeout", parseDurationString(os.Getenv("SUPPORT_BUNDLE_LIST_RESOURCE_TIMEOUT")), "Time limit for all pages of one resource (0: no limit)")
	managerCmd.PersistentFlags().DurationVar(&sbm.PodLogTimeout, "pod-log-timeout", parseDurationString(os.Getenv("SUPPORT_BUNDLE_POD_LOG_TIMEOUT")), "Time limit for collecting all pod logs (0: no limit)")
	managerCmd.PersistentFlags().DurationVar(&sbm.PodLogStreamTimeout, "pod-log-stream-timeout", parseDurationString(os.Getenv("SUPPORT_BUNDLE_POD_LOG_STREAM_TIMEOUT")), "Time limit for one container log (0: no limit)")
	managerCmd.PersistentFlags().Int64Var(&sbm.PodLogLimitBytes, "pod-log-limit-bytes", getEnvInt64("SUPPORT_BUNDLE_POD_LOG_LIMIT_BYTES"), "Largest container log collected, in bytes (0: no limit)")
	managerCmd.PersistentFlags().Int64Var(&sbm.PodLogTailLines, "pod-log-tail-lines", getEnvInt64("SUPPORT_BUNDLE_POD_LOG_TAIL_LINES"), "Collect only the newest lines of a container log (0: all lines)")
	managerCmd.PersistentFlags().BoolVar(&sbm.SkipUnreadyNodePods, "skip-unready-node-pods", getEnvBool("SUPPORT_BUNDLE_SKIP_UNREADY_NODE_PODS"), "Do not collect the logs of pods on nodes that are not Ready")
	managerCmd.PersistentFlags().BoolVar(&sbm.InitContainerLogs, "init-container-logs", getEnvBool("SUPPORT_BUNDLE_INIT_CONTAINER_LOGS"), "Collect the logs of init containers too")
	managerCmd.PersistentFlags().BoolVar(&sbm.Redact, "redact", getEnvBool("SUPPORT_BUNDLE_REDACT"), "Mask credentials in collected objects and pod logs, and have the node agents mask host configs and logs")
	managerCmd.PersistentFlags().BoolVar(&sbm.SecretScan, "secret-scan", getEnvBool("SUPPORT_BUNDLE_SECRET_SCAN"), "Scan the bundle for credential-shaped strings before packaging and report them in secret-scan.txt")
	managerCmd.PersistentFlags().BoolVar(&sbm.ExcludeRancherCredentials, "exclude-rancher-credentials", getEnvBool("SUPPORT_BUNDLE_EXCLUDE_RANCHER_CREDENTIALS"), "Do not collect the Rancher and Fleet resource types that hold credentials (tokens, auth configs, ...)")
	managerCmd.PersistentFlags().StringVar(&sbm.NodeCollectors, "node-collectors", os.Getenv(manager.NodeCollectorsEnv), "Node collector selection: empty selects by the node's OS ID; auto runs collector-rke2 on any distribution plus collector-longhorn where Longhorn logs exist")
	managerCmd.PersistentFlags().StringVar(&sbm.CollectorMode, "collector-mode", os.Getenv(manager.CollectorModeEnv), "Node collection mode with --node-collectors=auto: harvester (full collection with supportconfig on Harvester nodes) or light (default)")
	managerCmd.PersistentFlags().BoolVar(&sbm.AgentHardened, "agent-hardened", getEnvBool("SUPPORT_BUNDLE_AGENT_HARDENED"), "Hardened agent pods: no API token, read-only host mount, SELinux type spc_t, memory and disk limits, bounded working directory")
	managerCmd.PersistentFlags().BoolVar(&sbm.NodeTargeting, "node-targeting", getEnvBool("SUPPORT_BUNDLE_NODE_TARGETING"), "Run agents only on Linux nodes that can run them (Ready, no disk or PID pressure, tolerated taints), give up nodes that fail while waiting, and always remove the agents")
	managerCmd.PersistentFlags().BoolVar(&sbm.SelfCleanup, "self-cleanup", getEnvBool("SUPPORT_BUNDLE_SELF_CLEANUP"), "When stopped, delete the run's namespace (only one labelled as created for this run) and the ClusterRole and ClusterRoleBinding named like the manager's ServiceAccount")
	managerCmd.PersistentFlags().BoolVar(&sbm.StrictExit, "strict-exit", getEnvBool("SUPPORT_BUNDLE_STRICT_EXIT"), "Exit 1 when the run cannot start and 143 when stopped before the bundle is ready, instead of waiting and exiting 0")
	managerCmd.PersistentFlags().DurationVar(&sbm.NodeTimeout, "node-timeout", parseDurationString(os.Getenv("SUPPORT_BUNDLE_NODE_TIMEOUT")), "The support bundle node collection time out")
}

func getEnvBool(key string) bool {
	v, err := strconv.ParseBool(os.Getenv(key))
	return err == nil && v
}

func getEnvInt64(key string) int64 {
	v, err := strconv.ParseInt(os.Getenv(key), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// parseDurationString could parse `1s` and `10m` duration string.
func parseDurationString(value string) time.Duration {
	if value == "" {
		return 0
	}

	d, err := time.ParseDuration(value)
	if err != nil {
		return 0
	}

	return d
}
