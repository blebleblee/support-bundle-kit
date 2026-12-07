package objects

import (
	"archive/zip"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// maxContainerNameLen is the DNS-1123 label limit for container names.
const maxContainerNameLen = 63

var invalidContainerNameChars = regexp.MustCompile(`[^a-z0-9-]+`)

// NodeLogMapping maps simulator container names to log files in a node zip.
type NodeLogMapping struct {
	// Names lists the container names in a stable order.
	Names []string
	// Files maps a container name to the zip entry holding its log.
	Files map[string]*zip.File
}

// NodeLogContainerNames derives a valid, unique container name for every log
// file of a node zip (any file below a "logs" directory). The mapping is
// deterministic, so the pod generator and the virtual kubelet agree on it
// without storing extra state, and names that were already valid in older
// bundles ("kubelet.log" -> "kubelet") resolve exactly as before.
func NodeLogContainerNames(files []*zip.File) NodeLogMapping {
	var logs []*zip.File
	for _, f := range files {
		if f.FileInfo().IsDir() || !hasDirSegment(f.Name, "logs") {
			continue
		}
		logs = append(logs, f)
	}
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].Name < logs[j].Name })

	m := NodeLogMapping{Files: map[string]*zip.File{}}
	for _, f := range logs {
		base := containerNameFromLogFile(path.Base(f.Name))
		name := base
		for i := 2; ; i++ {
			if _, taken := m.Files[name]; !taken {
				break
			}
			suffix := "-" + strconv.Itoa(i)
			name = truncateName(base, maxContainerNameLen-len(suffix)) + suffix
		}
		m.Names = append(m.Names, name)
		m.Files[name] = f
	}
	return m
}

// containerNameFromLogFile turns a log file name into a DNS-1123 label:
// "kernel.log.1" -> "kernel-1", "NetworkManager.log" -> "networkmanager",
// "syslog.1" -> "syslog-1".
func containerNameFromLogFile(file string) string {
	name := strings.ToLower(file)
	if i := strings.Index(name, ".log"); i >= 0 {
		name = name[:i] + name[i+len(".log"):]
	}
	name = invalidContainerNameChars.ReplaceAllString(name, "-")
	name = strings.Trim(name, "-")
	name = truncateName(name, maxContainerNameLen)
	if name == "" {
		name = "log"
	}
	return name
}

func truncateName(name string, max int) string {
	if len(name) > max {
		name = name[:max]
	}
	return strings.TrimRight(name, "-")
}

// hasDirSegment reports whether a zip entry lives below the top-level
// directory segment of a node bundle: "<node>/<segment>/..." (the layout the
// agent produces) or "<segment>/..." (zips without the node prefix). Deeper
// matches such as "<node>/configs/etc/logs/x" do not count.
func hasDirSegment(name, segment string) bool {
	parts := strings.Split(strings.Trim(name, "/"), "/")
	dirs := parts[:len(parts)-1]
	if len(dirs) > 0 && dirs[0] == segment {
		return true
	}
	return len(dirs) > 1 && dirs[1] == segment
}
