package models

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
)

// FeatureState is one feature, as FeatureHub delivers it (and as snapshots carry it). id, key, l, version and type
// are always written; value, v, fp, environmentId and strategies are left out when they are empty.
type FeatureState struct {
	ID            string            `json:"id"`                      // ID, this field cannot be empty or nil
	Key           string            `json:"key"`                     // Name of the feature, this field cannot be empty or nil
	Locked        bool              `json:"l"`                       // Locked in its environment
	Version       int64             `json:"version"`                 // Increases whenever the feature changes in FeatureHub
	Type          FeatureValueType  `json:"type"`                    // Data type, this field cannot be empty or nil
	Value         interface{}       `json:"value,omitempty"`         // the current value; nil is no value. A JSON feature's value is a string of JSON
	StrategyID    *string           `json:"v,omitempty"`             // the id of the rollout strategy that supplied Value (for server-evaluated or snapshot-evaluated features), nil if the default applies
	Properties    map[string]string `json:"fp,omitempty"`            // Properties from the server. Not supported in SaaS, but can be nil
	EnvironmentID string            `json:"environmentId,omitempty"` // Environment this feature is set client side application.
	Strategies    Strategies        `json:"strategies,omitempty"`    // Rollout strategies, in evaluation order: only for features evaluated locally
}

// UnmarshalJSON decodes a feature, accepting a version written as any JSON number (truncated to a whole number). A version
// that is anything else, "5" included, is an error (null, or none, is 0: see DecodeFeature for features from FeatureHub).
func (fs *FeatureState) UnmarshalJSON(data []byte) error {
	type plain FeatureState
	var decoded struct {
		plain
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*fs = FeatureState(decoded.plain)
	if len(decoded.Version) > 0 && string(decoded.Version) != "null" {
		version, ok := readVersion(decoded.Version)
		if !ok {
			return safe.New("a feature has a version that is not a number, or is out of range")
		}
		fs.Version = version
	}
	return nil
}

// readVersion reads a JSON value as a feature's version, a number, truncated to a whole one. It is false for any other
// value (none, null and text such as "5" included), and for a number too big to be one.
func readVersion(data json.RawMessage) (int64, bool) {
	if len(data) == 0 || (data[0] != '-' && (data[0] < '0' || data[0] > '9')) {
		return 0, false
	}
	version, err := strconv.ParseFloat(string(data), 64)
	if err != nil || version >= math.MaxInt64 || version <= math.MinInt64 {
		return 0, false
	}
	return int64(version), true
}

// AsBoolean returns a boolean value for this feature:
func (fs *FeatureState) AsBoolean() (bool, error) {

	// Make sure the feature is the correct type:
	if fs.Type != TypeBoolean {
		return false, errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	// Assert the value:
	defaultValue, ok := fs.Value.(bool)
	if !ok {
		return false, errors.NewErrInvalidType("Unable to assert value as a bool")
	}

	// Return the default value as a fall-back:
	return defaultValue, nil
}

// AsNumber returns a number value for this feature:
func (fs *FeatureState) AsNumber() (float64, error) {

	// Make sure the feature is the correct type:
	if fs.Type != TypeNumber {
		return 0, errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	// Assert the value:
	defaultValue, ok := fs.Value.(float64)
	if !ok {
		return 0, errors.NewErrInvalidType("Unable to assert value as a float64")
	}

	// Return the default value as a fall-back:
	return defaultValue, nil
}

// AsRawJSON returns a raw JSON value for this feature:
func (fs *FeatureState) AsRawJSON() (string, error) {

	// Make sure the feature is the correct type:
	if fs.Type != TypeJSON {
		return "{}", errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	// Assert the value:
	defaultValue, ok := fs.Value.(string)
	if !ok {
		return "{}", errors.NewErrInvalidType("Unable to assert value as a string")
	}

	// Return the default value as a fall-back:
	return defaultValue, nil
}

// AsString returns a string value for this feature:
func (fs *FeatureState) AsString() (string, error) {

	// Make sure the feature is the correct type:
	if fs.Type != TypeString {
		return "", errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	// Assert the value:
	defaultValue, ok := fs.Value.(string)
	if !ok {
		return "", errors.NewErrInvalidType("Unable to assert value as a string")
	}

	// Return the default value as a fall-back:
	return defaultValue, nil
}
