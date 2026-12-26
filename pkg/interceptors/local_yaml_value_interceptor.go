package interceptors

import (
	"context"
	"encoding/json"
	"os"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

const (
	localYamlEnvVar      = "FEATUREHUB_LOCAL_YAML"
	defaultLocalYamlFile = "featurehub-features.yaml"
)

// localYamlFile is the top-level structure expected in the YAML file.
type localYamlFile struct {
	FlagValues map[string]yaml.Node `yaml:"flagValues"`
}

// NewLocalYamlValueInterceptor returns a FeatureValueInterceptor backed by a YAML file.
// An explicit file path may be supplied; if omitted, the path is taken from the
// FEATUREHUB_LOCAL_YAML environment variable, defaulting to "featurehub-features.yaml".
//
// The YAML file must contain a single top-level "flagValues" map. Types are inferred
// from the value:
//   - bool          → BOOLEAN
//   - integer/float → NUMBER (float64)
//   - string        → STRING
//   - map or slice  → JSON (serialised to a JSON string)
//   - date or time  → STRING, as it is written in the file (inside a map or slice too)
//   - null or empty → no value: the feature is not set, and resolves to the default
//
// Example:
//
//	flagValues:
//	  darkMode: true
//	  maxRetries: 5
//	  greeting: "Hello, world!"
//	  config:
//	    timeout: 30
//	    retries: 3
func NewLocalYamlValueInterceptor(logger *logrus.Logger, path ...string) interfaces.FeatureValueInterceptor {
	overrides := loadLocalYaml(logger, path...)
	return interfaces.NewInterceptor(func(_ context.Context, key string, _ interfaces.FeatureRepository, _ *models.FeatureState) (interface{}, bool) {
		if value, ok := overrides[key]; ok {
			return value, true
		}
		return nil, false
	})
}

func loadLocalYaml(logger *logrus.Logger, paths ...string) map[string]interface{} {
	filePath := ""
	if len(paths) > 0 && paths[0] != "" {
		filePath = paths[0]
	} else {
		filePath = os.Getenv(localYamlEnvVar)
		if filePath == "" {
			filePath = defaultLocalYamlFile
		}
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.WithError(err).WithField("file", filePath).Error("Failed to read local YAML feature file")
		}
		return map[string]interface{}{}
	}

	var contents localYamlFile
	if err := yaml.Unmarshal(data, &contents); err != nil {
		// (the error isn't logged, as it can quote the file's values)
		logger.WithField("file", filePath).Error("Failed to parse local YAML feature file: it needs a flagValues map")
		return map[string]interface{}{}
	}

	if contents.FlagValues == nil {
		return map[string]interface{}{}
	}

	overrides := make(map[string]interface{}, len(contents.FlagValues))
	for key, node := range contents.FlagValues {
		datesAsText(&node, map[*yaml.Node]bool{})
		var raw interface{}
		err := node.Decode(&raw)
		var converted interface{}
		if err == nil {
			converted, err = convertLocalValue(raw)
		}
		if err != nil {
			logger.WithField("key", safe.Key(key)).Error("Failed to convert local YAML value, skipping entry")
			continue
		}
		overrides[key] = converted
	}

	return overrides
}

// datesAsText makes the dates and times in a value, which YAML would read as times, the text they are written as. Each node
// is only visited once, as an alias can be inside its own anchor (which Decode then reports as an error):
func datesAsText(node *yaml.Node, visited map[*yaml.Node]bool) {
	if node == nil || visited[node] {
		return
	}
	visited[node] = true
	if node.ShortTag() == "!!timestamp" {
		node.Tag = "!!str"
	}
	datesAsText(node.Alias, visited)
	for _, child := range node.Content {
		datesAsText(child, visited)
	}
}

// convertLocalValue maps a raw YAML value to a Go type suitable for feature evaluation.
// No value stays none (nil), booleans stay bool, numbers become float64, strings stay string, and complex
// structures (maps, slices) are serialised to a JSON string.
func convertLocalValue(raw interface{}) (interface{}, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case bool:
		return v, nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case float64:
		return v, nil
	case string:
		return v, nil
	default:
		jsonBytes, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return string(jsonBytes), nil
	}
}
