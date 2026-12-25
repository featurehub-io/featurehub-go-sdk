// Package snapshot implements the FeatureHub feature snapshot protocol: a server (NewHandler) that re-serves the
// features a provider holds to its own clients (such as browsers running a FeatureHub JavaScript SDK), and a client
// (NewClient, used by client.NewSnapshot) that gets a provider's features from such a server rather than from
// FeatureHub.
package snapshot

import (
	"encoding/json"
	goerrors "errors"
	"net/http"
	"strings"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
)

// Source is what a snapshot server serves from: a *core.Config (the FeatureHub provider), connected to FeatureHub
// with a client-evaluated SDK key, so it holds every rollout strategy (or fed by another snapshot server without
// SendContext, which keeps them).
type Source interface {
	// ClientEvaluated reports whether the features keep their strategies. A source whose features were evaluated
	// for one context (a server-evaluated key, or a snapshot with SendContext) is refused: every client would get
	// that one context's values.
	ClientEvaluated() bool
	// FeatureSnapshot is the features evaluated for context, or, for no (an empty) context and
	// includeStrategies, as delivered with their strategies, with the snapshot's sha and ETag (see
	// core.Config.FeatureSnapshot).
	FeatureSnapshot(context map[string]any, includeStrategies bool) (*models.FeatureSnapshot, error)
	// SnapshotETag is the ETag FeatureSnapshot would give, without evaluating anything.
	SnapshotETag(context map[string]any, includeStrategies bool) (string, error)
}

// Option configures a snapshot handler.
type Option func(*handler)

// WithStrategiesWithoutContext serves a request without query parameters the features as FeatureHub delivered
// them, rollout strategies included, rather than evaluated for an empty context (the default): for clients that
// evaluate the features themselves (such as a provider made by client.NewSnapshot without SendContext, which sends
// no query). Without it, such clients get every feature's default value, whatever their own context. A request
// with query parameters is still evaluated for them. It exposes every strategy and its values, so only serve it to
// trusted clients.
func WithStrategiesWithoutContext() Option {
	return func(h *handler) { h.strategiesWithoutContext = true }
}

// WithCORS lets browsers on other origins read the features: allowOrigin is the Access-Control-Allow-Origin
// ("*", or an origin). Preflight (OPTIONS) requests are answered, and the ETag is exposed to scripts.
func WithCORS(allowOrigin string) Option {
	return func(h *handler) { h.allowOrigin = allowOrigin }
}

type handler struct {
	source                   Source
	strategiesWithoutContext bool
	allowOrigin              string
}

// NewHandler serves source's features as a feature snapshot, {"sha": "...", "features": [...]}, to GET requests.
// The query parameters are the evaluation context the features are evaluated for (a parameter given more than
// once is a list; targetingKey or userkey is the user key), as FeatureHub would evaluate them for a
// server-evaluated key. No parameters is an empty context, unless WithStrategiesWithoutContext is given. Value
// interceptors are not applied.
//
// The ETag is the snapshot's sha in quotes (covering the features, the form and the context), and a request whose If-None-Match matches it gets 304 Not Modified. An invalid
// context (see the protocol) is 400, and a provider without features yet (or shut down) is 503. A source whose
// features are server-evaluated is refused: every request is 500 (see Source.ClientEvaluated).
func NewHandler(source Source, options ...Option) http.Handler {
	h := &handler{source: source}
	for _, option := range options {
		option(h)
	}
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.allowOrigin != "" {
		w.Header().Set("Access-Control-Allow-Origin", h.allowOrigin)
		w.Header().Set("Access-Control-Expose-Headers", "ETag")
		if h.allowOrigin != "*" {
			w.Header().Add("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			// If-None-Match (and any custom headers) are not CORS-safelisted, so browsers ask first
			allowHeaders := r.Header.Get("Access-Control-Request-Headers")
			if allowHeaders == "" {
				allowHeaders = "*"
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "only GET is supported", http.StatusMethodNotAllowed)
		return
	}

	if !h.source.ClientEvaluated() {
		http.Error(w, "this server's features are evaluated for a single context (a server-evaluated SDK key): "+
			"it must use a client-evaluated key to serve them to other clients", http.StatusInternalServerError)
		return
	}

	// the protocol's server.evaluation.selection: a query is always evaluated; with none, the server chooses
	context := QueryContext(r)
	etag, err := h.source.SnapshotETag(context, h.strategiesWithoutContext)
	if failed := snapshotError(w, err); failed {
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	// the ETag covers the features, the form and the context, so it validates every response, whatever URL the
	// context was in
	if IfNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	snapshot, err := h.source.FeatureSnapshot(context, h.strategiesWithoutContext)
	if failed := snapshotError(w, err); failed {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("ETag", snapshot.ETag)
	if r.Method == http.MethodHead {
		return
	}
	json.NewEncoder(w).Encode(snapshot) //nolint:errcheck // the client has gone
}

// snapshotError answers a request whose snapshot (or ETag) could not be made: 400 for an invalid context, 503 for
// no features yet. It reports whether it answered.
func snapshotError(w http.ResponseWriter, err error) bool {
	var invalid *errors.ErrInvalidContext
	switch {
	case err == nil:
		return false
	case goerrors.As(err, &invalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	}
	return true
}

// QueryContext is the evaluation context in a request's query parameters: each name is an attribute, a string if
// it is given once and a list of strings if it is repeated. ("+" and "%20" are both a space.)
func QueryContext(r *http.Request) map[string]any {
	context := make(map[string]any)
	for name, values := range r.URL.Query() {
		if len(values) == 1 {
			context[name] = values[0]
		} else {
			context[name] = values
		}
	}
	return context
}

// IfNoneMatch reports whether an If-None-Match header matches etag (a quoted entity tag): it is "*", or one of its
// comma-separated tags is etag, compared weakly (a "W/" prefix is ignored).
func IfNoneMatch(header string, etag string) bool {
	if header == "" {
		return false
	}
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == etag {
			return true
		}
	}
	return false
}
