package models

import (
	"bytes"
	"encoding/json"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
)

// DecodeFeature decodes one feature received from FeatureHub. Data that isn't a JSON object of a feature's shape is
// an error; one that can be read but lacks an id, key, version or type is not a valid feature, and is nil (the
// protocol's encoding.feature_state.required_fields: it is skipped). No error quotes the data.
func DecodeFeature(data []byte) (*FeatureState, error) {
	if data = bytes.TrimSpace(data); len(data) == 0 || data[0] != '{' {
		return nil, safe.New("not a feature: it is not a JSON object")
	}
	feature := &FeatureState{}
	if err := json.Unmarshal(data, feature); err != nil {
		return nil, safe.New("not a feature: " + safe.Error(err).Error())
	}
	// FeatureState's version is a number, 0 if there was none, so whether there was one is read separately
	var required struct {
		Version any `json:"version"`
	}
	if err := json.Unmarshal(data, &required); err != nil {
		return nil, safe.New("not a feature: " + safe.Error(err).Error())
	}
	if feature.ID == "" || feature.Key == "" || feature.Type == "" || required.Version == nil {
		return nil, nil
	}
	return feature, nil
}

// DecodeFeatures decodes a full set of features, a JSON list, leaving out null entries and those that are not valid
// features (see DecodeFeature). An entry that can't be read is an error for the set.
func DecodeFeatures(data []byte) ([]*FeatureState, error) {
	if data = bytes.TrimSpace(data); len(data) == 0 || data[0] != '[' {
		return nil, safe.New("not a list of features")
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, safe.New("not a list of features: " + safe.Error(err).Error())
	}
	features := make([]*FeatureState, 0, len(entries))
	for _, entry := range entries {
		if string(entry) == "null" {
			continue
		}
		feature, err := DecodeFeature(entry)
		if err != nil {
			return nil, err
		}
		if feature != nil {
			features = append(features, feature)
		}
	}
	return features, nil
}
