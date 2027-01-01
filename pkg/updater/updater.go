// Package updater changes features' values and locks in a FeatureHub environment through FeatureHub Edge, with
// the environment's API key (the protocol's featurehub_edge.feature_updates): for tests, test tools and end-to-end
// suites, not for reading features.
//
// The API key's service account needs CHANGE_VALUE to change a value, and LOCK or UNLOCK to change the lock. Edge
// accepts an update and publishes it: the change reaches every client later (this process's included), through its
// polling or streaming. An updater changes nothing locally, and never retries: whether to try again (after an
// Unavailable outcome's RetryAfter, or when a change raced another and was lost) is the caller's choice.
package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
)

// DefaultTimeout is how long an update may take, by default, before it fails.
const DefaultTimeout = 3 * time.Second

// Update is a change to a feature: its value, its lock, or both (Edge's FeatureStateUpdate). Make one with
// SetValue, Clear or Lock.
type Update struct {
	// Value is the new value, if not nil: a bool for a flag, a number for a NUMBER, a string for a STRING, and for
	// a JSON feature its JSON text, or a map, slice or struct, which is sent as its JSON text.
	Value any
	// UpdateValue with a nil Value makes the feature not set (not possible for a flag). A non-nil Value implies it.
	UpdateValue bool
	// Lock, if not nil, locks (true) or unlocks (false) the feature. Unlocking in the same update is how a locked
	// feature's value is changed.
	Lock *bool
}

// SetValue sets a feature's value (nil makes it not set), and unlocks it, which changing a locked feature's value
// needs. Change Lock to leave the lock as it is.
func SetValue(value any) Update {
	unlocked := false
	return Update{Value: value, UpdateValue: true, Lock: &unlocked}
}

// Clear makes a feature not set (not possible for a flag), and unlocks it.
func Clear() Update {
	return SetValue(nil)
}

// Lock locks (true) or unlocks (false) a feature, leaving its value.
func Lock(locked bool) Update {
	return Update{Lock: &locked}
}

// body is the FeatureStateUpdate sent: the value (a JSON feature's map or list as its JSON text), updateValue only
// to clear the value, and the lock.
func (u Update) body() ([]byte, error) {
	body := map[string]any{}
	if u.Value != nil {
		value := u.Value
		switch reflect.ValueOf(value).Kind() {
		case reflect.Map, reflect.Slice, reflect.Array, reflect.Struct:
			text, err := json.Marshal(value)
			if err != nil {
				return nil, fmt.Errorf("the value is not JSON: %w", err)
			}
			value = string(text)
		}
		body["value"] = value
	} else if u.UpdateValue {
		body["updateValue"] = true
	}
	if u.Lock != nil {
		body["lock"] = *u.Lock
	}
	return json.Marshal(body)
}

// Outcome is what Edge answered to an update.
type Outcome string

const (
	// Applied (200 or 201): accepted and published; it reaches the clients later.
	Applied Outcome = "applied"
	// Unchanged (202): neither the value nor the lock would change.
	Unchanged Outcome = "unchanged"
	// Invalid (400): nothing to do, or a value that is not valid for the feature's type.
	Invalid Outcome = "invalid"
	// Forbidden (403): the API key's service account lacks the permission the change needs.
	Forbidden Outcome = "forbidden"
	// NotFound (404): the API key, the environment or the feature does not exist.
	NotFound Outcome = "notFound"
	// NotPossible (412): a locked feature's value changed without unlocking it, or a flag's value cleared.
	NotPossible Outcome = "notPossible"
	// Unavailable (503): updates are blocked for now (FeatureHub is in maintenance); see Result.RetryAfter.
	Unavailable Outcome = "unavailable"
	// Failed: any other status, a network error or a timeout.
	Failed Outcome = "failed"
)

// Result is the outcome of an update.
type Result struct {
	Outcome Outcome
	// Status is the HTTP status, or 0 for a network error or timeout.
	Status int
	// RetryAfter is, for Unavailable, when to try again, if Edge said (its Retry-After); zero otherwise.
	RetryAfter time.Duration
	// Err is the error for a Failed update without a status (or an update that could not be sent). It never has the URL,
	// or the API key, in it.
	Err error
}

// Success reports whether Edge accepted the update: Applied or Unchanged.
func (r Result) Success() bool {
	return r.Outcome == Applied || r.Outcome == Unchanged
}

func (r Result) String() string {
	text := string(r.Outcome)
	if r.Status != 0 {
		text += fmt.Sprintf(" (%d)", r.Status)
	}
	if r.RetryAfter > 0 {
		text += fmt.Sprintf(", retry after %s", r.RetryAfter)
	}
	if r.Err != nil {
		text += ": " + r.Err.Error()
	}
	return text
}

// outcomeOf is the outcome of a response with status:
func outcomeOf(status int) Outcome {
	switch status {
	case http.StatusOK, http.StatusCreated:
		return Applied
	case http.StatusAccepted:
		return Unchanged
	case http.StatusBadRequest:
		return Invalid
	case http.StatusForbidden:
		return Forbidden
	case http.StatusNotFound:
		return NotFound
	case http.StatusPreconditionFailed:
		return NotPossible
	case http.StatusServiceUnavailable:
		return Unavailable
	}
	return Failed
}

// FeatureUpdater changes features in one environment, through Edge. Make one with New.
type FeatureUpdater struct {
	host    models.EdgeHost
	apiKey  string
	headers map[string]string
	client  *http.Client
	timeout *time.Duration // set with WithTimeout
}

// Option configures a FeatureUpdater.
type Option func(*FeatureUpdater)

// WithHeader adds a header sent with every update (for example for a gateway or proxy in front of Edge).
func WithHeader(name, value string) Option {
	return func(u *FeatureUpdater) { u.headers[name] = value }
}

// WithHeaders adds headers sent with every update.
func WithHeaders(headers map[string]string) Option {
	return func(u *FeatureUpdater) {
		for name, value := range headers {
			u.headers[name] = value
		}
	}
}

// WithTimeout sets how long an update may take before it fails (DefaultTimeout by default). It is the updater's own: a
// client given with WithHTTPClient is not changed.
func WithTimeout(timeout time.Duration) Option {
	return func(u *FeatureUpdater) { u.timeout = &timeout }
}

// WithHTTPClient makes the requests with client (nil for the default). Its Timeout is then the update timeout, unless
// WithTimeout is used too.
func WithHTTPClient(client *http.Client) Option {
	return func(u *FeatureUpdater) {
		if client != nil {
			u.client = client
		}
	}
}

// New makes an updater for the environment of apiKey (client- or server-evaluated), on the Edge at host. A query
// string the host carries is kept, after the path.
func New(host, apiKey string, options ...Option) (*FeatureUpdater, error) {
	if host == "" {
		return nil, errors.New("the FeatureHub Edge URL is required")
	}
	if safe.EscapedHost(host) {
		return nil, errors.New("the FeatureHub Edge URL is not a valid URL")
	}
	if apiKey == "" {
		return nil, errors.New("the API key is required")
	}
	u := &FeatureUpdater{
		host:    models.NewEdgeHost(host),
		apiKey:  apiKey,
		headers: map[string]string{},
		client:  &http.Client{Timeout: DefaultTimeout},
	}
	for _, option := range options {
		option(u)
	}
	if u.timeout != nil {
		own := *u.client // a copy, as the application's client may be used for other things
		own.Timeout = *u.timeout
		u.client = &own
	}
	return u, nil
}

// URL is where an update of featureKey is sent: <host>/features/<apiKey>/<featureKey>, the API key as it is (its
// "/" separators are path separators) and the feature key encoded as one path segment.
func (u *FeatureUpdater) URL(featureKey string) string {
	return u.host.URL("/features/" + u.apiKey + "/" + models.EncodeURIComponent(featureKey))
}

// Update sends a change to featureKey, and returns what Edge answered. It never returns an error for an HTTP status
// or a network error: they are its Result's Outcome. It is not retried.
func (u *FeatureUpdater) Update(ctx context.Context, featureKey string, update Update) Result {
	body, err := update.body()
	if err != nil {
		return Result{Outcome: Failed, Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.URL(featureKey), bytes.NewReader(body))
	if err != nil {
		return Result{Outcome: Failed, Err: safe.Error(err)}
	}
	for name, value := range u.headers {
		if !models.ProtocolHeader(name) {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := u.client.Do(req)
	if err != nil {
		return Result{Outcome: Failed, Err: safe.Error(err)} // (an HTTP client's error quotes the URL, API key included)
	}
	defer resp.Body.Close()

	result := Result{Outcome: outcomeOf(resp.StatusCode), Status: resp.StatusCode}
	if result.Outcome == Unavailable {
		result.RetryAfter = retryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return result
}

// retryAfter reads a Retry-After header: a number of seconds, or an HTTP date. Zero if there is none.
func retryAfter(header string, now time.Time) time.Duration {
	if header == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(header); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(header); err == nil && when.After(now) {
		return when.Sub(now)
	}
	return 0
}
