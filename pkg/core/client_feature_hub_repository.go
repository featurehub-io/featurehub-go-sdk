package core

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/sirupsen/logrus"
)

// ClientFeatureHubRepository holds the local cache of features and its readiness state. Edge clients write to it
// (interfaces.InternalRepository); the provider reads from it.
type ClientFeatureHubRepository struct {
	// features is never changed once published: writers copy it, change the copy and publish that (taking turns
	// on featuresMutex), so feature reads and evaluation take no lock. See "Feature reads take no lock" in CLAUDE.md.
	features          atomic.Pointer[featureSet]
	featuresMutex     sync.Mutex // makes feature writes take turns; never taken by reads
	hasData           atomic.Bool
	logger            *logrus.Logger
	listener          atomic.Pointer[repositoryListener]                   // told when the repository is ready and when features change
	interceptorsMu    sync.Mutex                                           // makes AddValueInterceptor and Close take turns, and guards interceptorsDone
	valueInterceptors atomic.Pointer[[]interfaces.FeatureValueInterceptor] // replaced (never changed) when one is added, so reads take no lock
	interceptorsDone  chan struct{}                                        // made by the first Close and closed when it has finished; interceptors added afterwards are closed straight away
	connection        connectionEvents                                     // connection_failed and environment_stale, and their listeners

	// guarded by featuresMutex:
	connections int     // counts edge clients, so what a replaced one brings late is ignored (see connectionRepository)
	broughtBy   int     // the connection the last full set of features came from (0 if it is not known)
	received    bool    // a full set has been received, even an empty one
	active      *string // the active context (its x-featurehub header), for a source that is sent it (nil if it isn't)
	changes     int     // counts changes of the active context, so one back to an earlier context is seen as a change (see contextReceiver)
	awaiting    bool    // the active context has changed since the last full set, and its own has not arrived
}

// featureSet is the features, by key, and their SHA (models.ComputeSHA), published together so a snapshot's SHA
// is always that of its features. It is never changed once published.
type featureSet struct {
	features map[string]*models.FeatureState
	sha      string
	context  string // the x-featurehub header of the context the features were fetched for ("" for none)
	known    bool   // the context is known: the features came from ProcessFeaturesForContext
}

// repositoryListener is told when the repository first has features (ready), and which keys change after that
// (changed). Both are called without any lock held, on the goroutine that changed the features.
type repositoryListener struct {
	ready   func()
	changed func(keys []string)
	// contextFeatures (if set) is told when a full set of features has been published, and by which edge client's connection
	// (see newConnection; 0 if it isn't known)
	contextFeatures func(connection int)
}

func NewClientFeatureHubRepository(logger *logrus.Logger) *ClientFeatureHubRepository {
	r := &ClientFeatureHubRepository{
		logger: logger,
	}
	r.publish(map[string]*models.FeatureState{})
	return r
}

// publish makes features (which must not be changed afterwards) the current features, with their SHA, keeping the
// context they were fetched for. featuresMutex must be held, except when the repository is made:
func (r *ClientFeatureHubRepository) publish(features map[string]*models.FeatureState) {
	context, known := r.featuresContext()
	r.publishFor(context, known, features)
}

// publishFor publishes features fetched for a context (its x-featurehub header). featuresMutex must be held, except
// when the repository is made:
func (r *ClientFeatureHubRepository) publishFor(context string, known bool, features map[string]*models.FeatureState) {
	list := make([]*models.FeatureState, 0, len(features))
	for _, f := range features {
		list = append(list, f)
	}
	r.features.Store(&featureSet{features: features, sha: models.ComputeSHA(list), context: context, known: known})
}

// featuresContext is the x-featurehub header of the context the features were fetched for ("" for none), and
// whether it is known: features from ProcessFeatures (an edge client that doesn't say) are not known to belong to
// any context. It takes no lock.
func (r *ClientFeatureHubRepository) featuresContext() (string, bool) {
	if set := r.features.Load(); set != nil {
		return set.context, set.known
	}
	return "", false
}

// featuresFor reports whether the features held may be answered for a context (its x-featurehub header): they
// were fetched for it, or it isn't known what they were fetched for. It takes no lock.
func (r *ClientFeatureHubRepository) featuresFor(header string) bool {
	return r.setFor(header) != nil
}

// setFor is the features held if they may be answered for a context (see featuresFor), or nil. A resolution reads its
// feature from this set rather than looking again, as another context's features can replace it at any moment. It takes
// no lock.
func (r *ClientFeatureHubRepository) setFor(header string) *featureSet {
	if set := r.features.Load(); set != nil && (!set.known || set.context == header) {
		return set
	}
	return nil
}

// readyFor is setFor once the repository is ready, and nil before then. (Readiness is checked first, as the set could otherwise
// be the empty one from just before the first features arrived.)
func (r *ClientFeatureHubRepository) readyFor(header string) *featureSet {
	if !r.IsReady() {
		return nil
	}
	return r.setFor(header)
}

// sha is the SHA of the current features:
func (r *ClientFeatureHubRepository) sha() string {
	return r.features.Load().sha
}

// setListener sets the listener told about readiness and changes (the config's provider events):
func (r *ClientFeatureHubRepository) setListener(listener *repositoryListener) {
	r.listener.Store(listener)
}

// featureMap returns the current features, which must not be changed. A read uses one map throughout, and a
// feature may be updated while it is being evaluated: that is expected, so reads never lock.
func (r *ClientFeatureHubRepository) featureMap() map[string]*models.FeatureState {
	if set := r.features.Load(); set != nil {
		return set.features
	}
	return nil
}

// copyFeatures returns a copy of the current features for a writer to change and publish. featuresMutex must be
// held:
func (r *ClientFeatureHubRepository) copyFeatures() map[string]*models.FeatureState {
	current := r.featureMap()
	features := make(map[string]*models.FeatureState, len(current)+1)
	for k, v := range current {
		features[k] = v
	}
	return features
}

// IsReady reports whether the repository has received its first full set of features:
func (r *ClientFeatureHubRepository) IsReady() bool {
	return r.hasData.Load()
}

// updated tells the listener about a change to the features. The first full set makes the repository ready, which
// is reported as ready rather than as changed keys. The caller must NOT hold featuresMutex:
func (r *ClientFeatureHubRepository) updated(keys []string, fullSet bool) {
	listener := r.listener.Load()
	if !fullSet && !r.hasData.Load() {
		return // only a full set makes the repository ready, and nothing has read what it is to change
	}
	if r.hasData.CompareAndSwap(false, true) {
		if listener != nil && listener.ready != nil {
			listener.ready()
		}
		return
	}
	if len(keys) > 0 && listener != nil && listener.changed != nil {
		listener.changed(keys)
	}
}

// AddValueInterceptor adds an interceptor, which is checked on every feature read. Once the repository is closed,
// the interceptor is closed straight away instead, so it is never left open.
func (r *ClientFeatureHubRepository) AddValueInterceptor(valueInterceptor interfaces.FeatureValueInterceptor) {
	r.interceptorsMu.Lock()
	if r.interceptorsDone != nil {
		r.interceptorsMu.Unlock()
		if valueInterceptor.Close != nil {
			closeSafely(r.logger, "a value interceptor", valueInterceptor.Close)
		}
		return
	}
	defer r.interceptorsMu.Unlock()

	// the published slice is never changed, as reads may be using it
	current := r.interceptors()
	next := append(append(make([]interfaces.FeatureValueInterceptor, 0, len(current)+1), current...), valueInterceptor)
	r.valueInterceptors.Store(&next)
}

// interceptors returns the registered value interceptors, which must not be changed:
func (r *ClientFeatureHubRepository) interceptors() []interfaces.FeatureValueInterceptor {
	if list := r.valueInterceptors.Load(); list != nil {
		return *list
	}
	return nil
}

// Close is closeWithin(DefaultCloseTimeout).
func (r *ClientFeatureHubRepository) Close() {
	r.closeWithin(DefaultCloseTimeout)
}

// closeWithin removes every registered value interceptor, so feature reads no longer call them, and then calls
// their Close, releasing their resources. It waits up to timeout for them to finish (logged when it runs out; they carry
// on). Idempotent: a Close while another is running waits, up to its own timeout, for that one's.
func (r *ClientFeatureHubRepository) closeWithin(timeout time.Duration) {
	r.interceptorsMu.Lock()
	done := r.interceptorsDone
	if done == nil {
		done = make(chan struct{})
		r.interceptorsDone = done
		interceptors := r.interceptors()
		r.valueInterceptors.Store(nil)
		go func() {
			defer close(done)
			for _, interceptor := range interceptors {
				if interceptor.Close != nil {
					closeSafely(r.logger, "a value interceptor", interceptor.Close)
				}
			}
		}()
	}
	r.interceptorsMu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		r.logger.WithField("timeout", timeout).Warn("value interceptors were still closing when the timeout ran out")
	}
}

// GetFeature searches for a feature by key. It takes no lock: the feature may be updated while it is being
// evaluated, which is expected, so interceptors run without any lock held and may read features themselves.
func (r *ClientFeatureHubRepository) GetFeature(context context.Context, key string) (feature *models.FeatureState, matched bool, value interface{}, err error) {
	return r.getFeatureFrom(r.featureMap(), context, key)
}

// getFeatureFrom is GetFeature, from features already read:
func (r *ClientFeatureHubRepository) getFeatureFrom(features map[string]*models.FeatureState, context context.Context, key string) (feature *models.FeatureState, matched bool, value interface{}, err error) {
	feature, ok := features[key]

	// regardless of whether we found it or not, we need to walk the interceptors passing what we found
	if interceptors := r.interceptors(); interceptors != nil {
		for _, valueInterceptor := range interceptors {
			if value, matched := valueInterceptor.Intercept(context, key, r, feature); matched {
				r.logger.WithField("key", safe.Key(key)).Trace("Found matching interceptor")
				return feature, matched, value, nil
			}
		}
	}

	if ok {
		r.logger.WithField("key", safe.Key(key)).Trace("Found feature")
		return feature, false, feature.Value, nil
	}

	r.logger.WithField("key", safe.Key(key)).Trace("Feature not found")
	return nil, false, nil, errors.NewErrFeatureNotFound(key)
}

func (r *ClientFeatureHubRepository) GetInternalBoolean(context context.Context, key string) (feature *models.FeatureState, matched bool, value bool, err error) {
	fs, matched, valueRaw, err := r.GetFeature(context, key)

	if err != nil {
		return fs, matched, false, err
	}
	if fs != nil && fs.Type != models.TypeBoolean {
		return fs, matched, false, errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	if value, ok := valueRaw.(bool); ok {
		return fs, matched, value, nil
	}

	if valueStr, okStr := valueRaw.(string); okStr {
		p, e := strconv.ParseBool(valueStr)
		if e != nil {
			e = safe.New("the value is not a boolean", strconv.ErrSyntax)
		}
		return fs, matched, p, e
	}

	return fs, matched, false, errors.NewErrInvalidType(key)
}

func (r *ClientFeatureHubRepository) GetInternalNumber(context context.Context, key string) (feature *models.FeatureState, matched bool, value *float64, err error) {
	fs, matched, valueRaw, err := r.GetFeature(context, key)

	if err != nil {
		return fs, matched, nil, err
	}

	if fs != nil && fs.Type != models.TypeNumber {
		return fs, matched, nil, errors.NewErrInvalidType(safe.FeatureType(string(fs.Type)))
	}

	if valueRaw == nil {
		return fs, matched, nil, nil
	}

	if value, ok := valueRaw.(float64); ok {
		return fs, matched, &value, nil
	}

	if valueStr, okStr := valueRaw.(string); okStr {
		float, ferr := strconv.ParseFloat(valueStr, 64)
		if ferr != nil {
			ferr = safe.New("the value is not a number", strconv.ErrSyntax)
		}
		return fs, matched, &float, ferr
	}

	return fs, matched, nil, errors.NewErrInvalidType(key)
}

func (r *ClientFeatureHubRepository) GetInternalString(context context.Context, key string, expectedType models.FeatureValueType) (feature *models.FeatureState, matched bool, value *string, err error) {
	fs, matched, valueRaw, err := r.GetFeature(context, key)

	if err != nil {
		return fs, matched, nil, err
	}

	if fs != nil && fs.Type != expectedType {
		return fs, matched, nil, errors.NewErrInvalidType(string(expectedType))
	}

	if valueRaw == nil {
		return fs, matched, nil, nil
	}

	if valueStr, okStr := valueRaw.(string); okStr {
		return fs, matched, &valueStr, nil
	}

	// its invalid because it is not nil and is not a string
	return fs, matched, nil, errors.NewErrInvalidType(key)
}

// ProcessFeature updates a single feature from an SSE event payload (version-aware):
func (r *ClientFeatureHubRepository) ProcessFeature(feature *models.FeatureState) {
	changed, _ := r.storeFeature(feature, nil)

	// the listener may read features, so it is called without the lock held:
	r.updated(changed, false)
}

// storeFeature applies a single feature update under featuresMutex. Features are matched by ID, so a feature
// whose key has changed replaces the one under its old key (unless that one is newer, or its new key holds another
// feature that this one doesn't replace: then nothing changes). It returns the keys that changed (the new key, and the old
// one if the key has changed; none if it was not applied) and, for one from a receiver, whether that is current:
func (r *ClientFeatureHubRepository) storeFeature(feature *models.FeatureState, from *contextReceiver) ([]string, bool) {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()

	if !from.isCurrent() {
		r.logger.Debug("Ignored a feature update for an evaluation context that has since changed, or from an edge client that has been replaced")
		return nil, false
	}
	if r.awaiting {
		// what is held is still the previous context's, and the new one's full set will have this change
		r.logger.Debug("Ignored a feature update, as the features for the new evaluation context have not arrived")
		return nil, true
	}

	log := r.logger.WithField("key", safe.Key(feature.Key))
	held := r.featureMap()
	renamed := findByID(held, feature.ID)
	if renamed != nil && renamed.Key == feature.Key {
		renamed = nil
	}
	if renamed != nil && renamed.Version > feature.Version {
		log.Debug("Received an old feature from server with a changed key")
		return nil, true
	}
	if !replaces(held[feature.Key], feature) {
		log.Debug("Received an old feature from server")
		return nil, true
	}

	log.Debug("Received a new feature from server")
	features := r.copyFeatures()
	var changed []string
	if renamed != nil {
		delete(features, renamed.Key)
		changed = append(changed, renamed.Key)
	}
	features[feature.Key] = feature
	r.publish(features)
	return append(changed, feature.Key), true
}

// findByID is the feature held with an ID, whatever its key, or nil (always for a feature with no ID):
func findByID(features map[string]*models.FeatureState, id string) *models.FeatureState {
	if id == "" {
		return nil
	}
	for _, feature := range features {
		if feature.ID == id {
			return feature
		}
	}
	return nil
}

// replaces reports whether incoming replaces held (the feature with its key, or nil): unless held has a higher
// version, or the same version and the same value, lock, v, id, type and strategies. A feature at the same version can
// still differ, as a server-evaluated feature's value and v change without a new version when the context changes, or when
// a date strategy starts to match.
func replaces(held, incoming *models.FeatureState) bool {
	if held == nil {
		return true
	}
	if held.Version > incoming.Version {
		return false
	}
	return held.Version != incoming.Version ||
		!reflect.DeepEqual(held.Value, incoming.Value) ||
		held.Locked != incoming.Locked ||
		!sameStrategyID(held.StrategyID, incoming.StrategyID) ||
		held.ID != incoming.ID ||
		held.Type != incoming.Type ||
		!held.Strategies.Equal(incoming.Strategies)
}

func sameStrategyID(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// changedVersion reports whether replacing held (or nil) with incoming is a change to report when incoming is for
// another context: a new feature (one with another id included), or a new version. Another value at the same version is
// only the new context's.
func changedVersion(held, incoming *models.FeatureState) bool {
	return held == nil || held.ID != incoming.ID || held.Version != incoming.Version
}

// ProcessFeatures replaces the entire feature set from an SSE event payload (or a poll, or a snapshot): each
// feature replaces the one with its key by the update rule (see replaces), and features not in the set are
// removed. Two kinds replace the one held whatever the versions: one with a held feature's key and another id, which is
// another feature (the held one was deleted, and its key used again, from a low version); and one whose id is held under
// another key, which has been renamed. (Not so for a single feature, which may be a late update: ProcessFeature.) The
// keys that changed are those of the features that were replaced, are new, or are no longer there.
//
// The first set after a change of context replaces everything held, whatever the versions, as what is held is
// evaluated for the previous context. A feature replaced at the same version is then not a change to report (see
// changedVersion).
//
// The features are not known to belong to any context, so they are taken to be the active one's: an edge client that
// sends the context gives its features to ProcessFeaturesForContext instead.
func (r *ClientFeatureHubRepository) ProcessFeatures(features []*models.FeatureState) {
	r.processFeatures("", false, nil, features)
}

// ProcessFeaturesForContext is ProcessFeatures for features fetched for a context (header is its x-featurehub
// header, "" for none), which is recorded with them (interfaces.ContextRepository): a provider that sends the
// context only answers a resolution from the features of its context. Features for an earlier context than the active
// one are ignored.
func (r *ClientFeatureHubRepository) ProcessFeaturesForContext(header string, features []*models.FeatureState) {
	r.processFeatures(header, true, nil, features)
}

// processFeatures returns whether the features were for the active context, as far as is known (from is the receiver they
// came to, if any) and from the current edge client. If not they are ignored:
func (r *ClientFeatureHubRepository) processFeatures(context string, forContext bool, from *contextReceiver, features []*models.FeatureState) bool {
	r.featuresMutex.Lock()
	if forContext && r.active != nil && *r.active != context || !from.isCurrent() {
		r.featuresMutex.Unlock()
		r.logger.Debug("Ignored the features for an evaluation context that has since changed, or from an edge client that has been replaced")
		return false
	}
	heldContext, heldKnown := r.featuresContext()
	contextChanged := r.awaiting || forContext && heldKnown && heldContext != context
	oldFeatures := r.featureMap()
	newFeatures := make(map[string]*models.FeatureState, len(features))
	changed := make([]string, 0)
	for _, f := range onePerKey(features) {
		held := oldFeatures[f.Key]
		another := held != nil && held.ID != f.ID && held.ID != "" && f.ID != ""
		if !contextChanged && !another && !replaces(held, f) {
			newFeatures[f.Key] = held
			continue
		}
		newFeatures[f.Key] = f
		if !contextChanged || changedVersion(held, f) {
			changed = append(changed, f.Key)
		}
	}
	for key := range oldFeatures {
		if _, ok := newFeatures[key]; !ok {
			changed = append(changed, key)
		}
	}
	r.publishFor(context, forContext, newFeatures)
	r.received, r.awaiting = true, false
	connection := 0
	if from != nil {
		connection = from.connection
	}
	r.broughtBy = connection
	r.featuresMutex.Unlock()

	first := !r.hasData.Load()
	r.updated(changed, true)
	if listener := r.listener.Load(); listener != nil && listener.contextFeatures != nil {
		listener.contextFeatures(connection)
	}
	// (last, so that a slow logger holds up nothing that waits for the features)
	r.logger.Debugf("Received %d features from server", len(features))
	if first {
		r.logger.Trace("Repository is ready")
	}
	return true
}

// contextChanged is told of the active context (its x-featurehub header) of a source that is sent it, before the
// source is. From then until its own full set arrives, what is held is the previous context's: single updates change
// nothing, and sets for an earlier context are ignored.
func (r *ClientFeatureHubRepository) contextChanged(header string) {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()
	previous := r.active
	if previous != nil && *previous == header {
		return
	}
	r.active = &header
	if previous != nil {
		r.changes++
	}
	if !r.received {
		return
	}
	if previous == nil {
		// the first context: whatever is held is its own, unless it is known to be for another
		held, known := r.featuresContext()
		r.awaiting = known && held != header
		return
	}
	r.awaiting = true
	if _, known := r.featuresContext(); !known {
		// features whose edge client doesn't say what they are for were the previous context's, not this one's
		r.publishFor(*previous, true, r.featureMap())
	}
}

// onePerKey takes one feature for each key of a full set: the highest version, and the last of those with the same
// one. Several environments (API keys) can each have a feature with the same key, and as each would replace the
// other, the value would otherwise depend on what is held.
func onePerKey(features []*models.FeatureState) map[string]*models.FeatureState {
	chosen := make(map[string]*models.FeatureState, len(features))
	for _, f := range features {
		if other := chosen[f.Key]; other == nil || f.Version >= other.Version {
			chosen[f.Key] = f
		}
	}
	return chosen
}

// ProcessDeleteFeature removes a feature from the cache from an SSE event payload:
func (r *ClientFeatureHubRepository) ProcessDeleteFeature(feature *models.FeatureState) {
	if deleted, _ := r.deleteFeature(feature, nil); deleted != "" {
		r.updated([]string{deleted}, false)
	}
}

// deleteFeature removes a feature under featuresMutex, and returns the key it was stored under, or "" if there was
// none. It is the feature with the same ID (whatever its key), so a late delete never removes another made since with the
// same key; only if either has no ID is it the one with the same key. It also returns, for a delete from a receiver, whether
// that is current:
func (r *ClientFeatureHubRepository) deleteFeature(feature *models.FeatureState, from *contextReceiver) (string, bool) {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()

	if !from.isCurrent() {
		r.logger.Debug("Ignored a delete for an evaluation context that has since changed, or from an edge client that has been replaced")
		return "", false
	}
	if r.awaiting {
		r.logger.Debug("Ignored a delete, as the features for the new evaluation context have not arrived")
		return "", true
	}
	found := findByID(r.featureMap(), feature.ID)
	if found == nil {
		if sameKey := r.featureMap()[feature.Key]; sameKey != nil && (sameKey.ID == "" || feature.ID == "") {
			found = sameKey
		}
	}
	if found == nil {
		r.logger.WithField("key", safe.Key(feature.Key)).Debug("Asked to delete a feature that isn't there")
		return "", true
	}
	r.logger.WithField("key", safe.Key(found.Key)).Debug("Deleted a feature")
	features := r.copyFeatures()
	delete(features, found.Key)
	r.publish(features)
	return found.Key, true
}

// featureSnapshot is a set's features, sorted by key. With no context they are copies as delivered (rollout
// strategies included); with one, each feature with strategies is evaluated for it: its value for the
// context, v the id of the strategy that matched (nil if none did), and no strategies. Features without strategies
// are copied as delivered (keeping v). Value interceptors are not applied.
func featureSnapshot(set *featureSet, context *models.Context) []*models.FeatureState {
	keys := make([]string, 0, len(set.features))
	for key := range set.features {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	features := make([]*models.FeatureState, 0, len(keys))
	for _, key := range keys {
		feature := set.features[key]
		if context == nil || len(feature.Strategies) == 0 {
			features = append(features, copyFeature(feature))
			continue
		}
		evaluated := copyFeature(feature)
		evaluated.Strategies = nil
		evaluated.StrategyID = nil
		if strategy := feature.Strategies.Match(context, feature.ID); strategy != nil {
			evaluated.Value = strategy.Value
			evaluated.StrategyID = new(strategy.ID)
		}
		features = append(features, evaluated)
	}
	return features
}

// copyFeature copies a feature, so changing the copy doesn't change the repository's (its strategies are shared,
// as the copy is only encoded):
func copyFeature(feature *models.FeatureState) *models.FeatureState {
	copied := *feature
	copied.Properties = maps.Clone(feature.Properties)
	copied.Strategies = slices.Clone(feature.Strategies)
	if feature.StrategyID != nil {
		copied.StrategyID = new(*feature.StrategyID)
	}
	return &copied
}
