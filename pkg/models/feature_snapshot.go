package models

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
)

// FeatureSnapshot is a snapshot of the features a provider holds, with its sha: what a snapshot server serves and
// a snapshot client loads (see the feature snapshot protocol). Its JSON form is {"sha": "...", "features": [...]}.
// A decoded snapshot without a sha has none ("").
type FeatureSnapshot struct {
	SHA      string          `json:"sha,omitempty"`
	Features []*FeatureState `json:"features"`
	// ETag is the snapshot's entity tag, for the server to send (ETag of its sha); it is not part of the body.
	ETag string `json:"-"`
}

// featuresInput is the input of the features' SHA (the protocol's encoding.sha): the features sorted by id, each
// written "<id>:<version>", joined with "|" ("" for none).
func featuresInput(features []*FeatureState) string {
	sorted := slices.Clone(features)
	slices.SortFunc(sorted, func(a, b *FeatureState) int { return strings.Compare(a.ID, b.ID) })
	parts := make([]string, len(sorted))
	for i, f := range sorted {
		parts[i] = f.ID + ":" + strconv.FormatInt(f.Version, 10)
	}
	return strings.Join(parts, "|")
}

func sha256Hex(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

// ComputeSHA identifies a set of features by their ids and versions (not their values), as every FeatureHub SDK
// does (the protocol's encoding.sha): the SHA-256, in lowercase hex, of featuresInput. It is not a snapshot's sha
// (see SnapshotSHA).
func ComputeSHA(features []*FeatureState) string {
	return sha256Hex(featuresInput(features))
}

// SnapshotSHA is the sha of a snapshot of features (the feature snapshot protocol's encoding.snapshot_sha): the
// SHA-256 of featuresInput + "|sendContext=true" for one evaluated for a context (evaluated), or
// "|sendContext=false" for one served as delivered, strategies included; then, for an evaluated one whose context
// has a header (HeaderFromAttributes, the string contextSha hashes), "|" + header. So a snapshot for one context
// never has another's sha, and the two forms of the same features never share one.
func SnapshotSHA(features []*FeatureState, evaluated bool, header string) string {
	input := featuresInput(features)
	if evaluated {
		input += "|sendContext=true"
		if header != "" {
			input += "|" + header
		}
	} else {
		input += "|sendContext=false"
	}
	return sha256Hex(input)
}

// ETag is the entity tag for a SHA: the SHA in double quotes. A snapshot's ETag is ETag of its sha (the feature
// snapshot protocol's encoding.etag), for either form; clients treat it as opaque.
func ETag(sha string) string {
	return `"` + sha + `"`
}

// DecodeFeatureSnapshot reads a snapshot from JSON: an object with "features" (an array) and an optional "sha" (the
// snapshot has none if it is missing or not a string), or a bare array of features (no sha). A reader never
// computes a sha. Anything else, or a feature without an id, key, version or type, is an error (a missing or null
// version is never taken as 0).
func DecodeFeatureSnapshot(data []byte) (*FeatureSnapshot, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, safe.New("not a feature snapshot: no data")
	}

	var features []*FeatureState
	var list json.RawMessage
	sha := ""
	switch trimmed[0] {
	case '[':
		list = trimmed
		if err := json.Unmarshal(trimmed, &features); err != nil {
			return nil, safe.New("not a list of features: " + safe.Error(err).Error())
		}
	case '{':
		var object struct {
			SHA      any             `json:"sha"`
			Features json.RawMessage `json:"features"`
		}
		if err := json.Unmarshal(trimmed, &object); err != nil {
			return nil, safe.New("not a feature snapshot: " + safe.Error(err).Error())
		}
		if len(object.Features) == 0 || object.Features[0] != '[' {
			return nil, safe.New("a feature snapshot needs a list of features")
		}
		list = object.Features
		if err := json.Unmarshal(object.Features, &features); err != nil {
			return nil, safe.New("not a list of features: " + safe.Error(err).Error())
		}
		if s, ok := object.SHA.(string); ok {
			sha = s
		}
	default:
		return nil, safe.New("not a feature snapshot")
	}

	var versions []struct {
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(list, &versions); err != nil {
		return nil, safe.New("not a list of features: " + safe.Error(err).Error())
	}
	for i, f := range features {
		version := bytes.TrimSpace(versions[i].Version)
		if f == nil || f.ID == "" || f.Key == "" || !f.Type.valid() || len(version) == 0 || string(version) == "null" {
			return nil, safe.New(fmt.Sprintf("feature %d of the snapshot is not a feature (it needs an id, key, version and type)", i))
		}
	}
	return &FeatureSnapshot{SHA: sha, Features: features}, nil
}

func (t FeatureValueType) valid() bool {
	return t == TypeBoolean || t == TypeString || t == TypeNumber || t == TypeJSON
}
