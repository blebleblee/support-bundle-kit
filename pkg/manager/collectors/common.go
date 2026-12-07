package collectors

import (
	"io"
	"strings"

	"github.com/Jeffail/gabs/v2"
	"github.com/sirupsen/logrus"

	"github.com/rancher/support-bundle-kit/pkg/manager/client"
)

type encodeToYAMLFile func(obj interface{}, path string, errLog io.Writer)

type moduleCollector interface {
	generateYAMLs()
	toObj(b []byte, groupVersion, kind string, resources ...string) (interface{}, error)
}

// InitModuleCollector returns the collector module moduleName. With redact,
// credentials in the collected objects are masked (see redactObject).
func InitModuleCollector(moduleName string, yamlDir string, nameSpaces []string, discovery *client.DiscoveryClient, exclude client.ExcludeFilter, encodeFunc encodeToYAMLFile, errLog io.Writer, redact bool) interface{} {
	common := NewCommonModule(discovery, encodeFunc, exclude, yamlDir, errLog)
	common.redact = redact
	switch strings.ToLower(moduleName) {
	case "cluster":
		return NewClusterModule(common, "Cluster")
	case "default":
		return NewDefaultModule(common, "Default", nameSpaces)
	case "harvester":
		return NewHarvesterModule(common, "Harvester")
	default:
		return nil
	}
}

func GetAllSupportBundleYAMLs(modules []interface{}) {
	logrus.Infof("Prepare to get all support bundle yamls!")
	for _, raw_module := range modules {
		module := raw_module.(moduleCollector)
		module.generateYAMLs()
	}
}

type common struct {
	discovery  *client.DiscoveryClient
	encodeFunc encodeToYAMLFile
	exclude    client.ExcludeFilter
	yamlsDir   string
	errorLog   io.Writer
	// redact masks credentials in the collected objects.
	redact bool
}

func NewCommonModule(discovery *client.DiscoveryClient, encodeFunc encodeToYAMLFile, exclude client.ExcludeFilter, YamlsDir string, ErrorLog io.Writer) *common {
	return &common{
		discovery:  discovery,
		encodeFunc: encodeFunc,
		exclude:    exclude,
		yamlsDir:   YamlsDir,
		errorLog:   ErrorLog,
	}
}

func (c common) toObjCommon(b []byte, groupVersion, kind string) (*gabs.Container, error) {
	data, err := decodeAndNormalize(b, keepsEmptyStrings(groupVersion))
	if err != nil {
		logrus.Errorf("Unable to parse json: %s, %s", groupVersion, kind)
		return nil, err
	}
	jsonParsed := gabs.Wrap(data)

	// the yaml contains a list of resources
	if _, err = jsonParsed.SetP("List", "kind"); err != nil {
		logrus.Error("Unable to set kind for list.")
		return nil, err
	}

	if _, err = jsonParsed.SetP("v1", "apiVersion"); err != nil {
		logrus.Error("Unable to set apiVersion for list.")
		return nil, err
	}

	// When there is no instance of the given GVK, return nil
	if len(jsonParsed.S("items").Children()) == 0 {
		return nil, nil
	}

	for _, child := range jsonParsed.S("items").Children() {
		if _, err = child.SetP(groupVersion, "apiVersion"); err != nil {
			logrus.Error("Unable to set apiVersion field.")
			return nil, err
		}

		if _, err = child.SetP(kind, "kind"); err != nil {
			logrus.Error("Unable to set kind field.")
			return nil, err
		}

		if item, ok := child.Data().(map[string]interface{}); ok && c.redact {
			redactObject(item, groupVersion, kind)
		}
	}

	if kind == "Secret" {
		secretsTargetData := getSecretsTargetData()
		for _, child := range jsonParsed.S("items").Children() {
			if exists := child.Exists("data"); exists {
				currentDataItems, ok := child.S("data").Data().(map[string]interface{})
				if !ok {
					continue
				}
				newItems := make(map[string]interface{})
				for key, item := range currentDataItems {
					if _, exists := secretsTargetData[key]; !exists {
						continue
					}
					newItems[key] = item
				}
				_, err := child.SetP(newItems, "data")
				if err != nil {
					logrus.Error("Unable to clear data section")
				}
			}
		}
	}
	return jsonParsed, nil
}

func getSecretsTargetData() map[string]bool {
	dataKeys := map[string]bool{
		"applied-checksum":        true,
		"applied-output":          true,
		"applied-periodic-output": true,
		"failed-checksum":         true,
		"failed-output":           true,
		"failure-count":           true,
		"failure-threshold":       true,
		"last-apply-time":         true,
		"max-failures":            true,
		"probe-statuses":          true,
		"success-count":           true,
	}
	return dataKeys
}
