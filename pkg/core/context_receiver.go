package core

import (
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interfaces"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
)

// contextReceiver is where features come from: an edge client (connection), and, for one made by ReceiverFor, a request it
// made for a context. The repository ignores what comes from one that is no longer current. It implements
// interfaces.ContextReceiver.
type contextReceiver struct {
	repository *ClientFeatureHubRepository
	connection int    // the edge client's connection (see newConnection), or 0 if it isn't known
	forContext bool   // the features are for a context: the two below
	header     string // its x-featurehub header
	changes    int    // how many times the context had changed when the request was made
}

// isCurrent reports whether the edge client has not been replaced or closed, and the context is the receiver's still.
// featuresMutex must be held. (No receiver, nil, is always current.)
func (c *contextReceiver) isCurrent() bool {
	if c == nil {
		return true
	}
	r := c.repository
	if c.connection != 0 && c.connection != r.connections {
		return false
	}
	return !c.forContext || r.changes == c.changes && (r.active == nil || *r.active == c.header)
}

func (c *contextReceiver) Current() bool {
	c.repository.featuresMutex.Lock()
	defer c.repository.featuresMutex.Unlock()
	return c.isCurrent()
}

func (c *contextReceiver) ProcessFeatures(features []*models.FeatureState) bool {
	return c.repository.processFeatures(c.header, c.forContext, c, features)
}

func (c *contextReceiver) ProcessFeature(feature *models.FeatureState) bool {
	changed, current := c.repository.storeFeature(feature, c)
	c.repository.updated(changed, false)
	return current
}

func (c *contextReceiver) ProcessDeleteFeature(feature *models.FeatureState) bool {
	deleted, current := c.repository.deleteFeature(feature, c)
	if deleted != "" {
		c.repository.updated([]string{deleted}, false)
	}
	return current
}

// ReceiverFor makes a receiver for a request made with a context (interfaces.ReceiverFor). One for a context that is not
// the active one was superseded before it was made.
func (r *ClientFeatureHubRepository) ReceiverFor(header string) interfaces.ContextReceiver {
	return r.receiverFor(header, 0)
}

func (r *ClientFeatureHubRepository) receiverFor(header string, connection int) *contextReceiver {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()
	return &contextReceiver{repository: r, connection: connection, forContext: true, header: header, changes: r.changes}
}

// newConnection ends the connection of the last edge client, so that anything it still brings is ignored, however late, and
// returns the next one's:
func (r *ClientFeatureHubRepository) newConnection() int {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()
	r.connections++
	return r.connections
}

// isConnection reports whether connection is the last edge client's, which has not been replaced or closed:
func (r *ClientFeatureHubRepository) isConnection(connection int) bool {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()
	return r.connections == connection
}

// featuresBroughtBy is the connection the last full set of features came from, or 0 if it isn't known:
func (r *ClientFeatureHubRepository) featuresBroughtBy() int {
	r.featuresMutex.Lock()
	defer r.featuresMutex.Unlock()
	return r.broughtBy
}

// connectionRepository is the repository as one edge client is given it: once the edge client has been replaced, or
// closed by the config, it ignores whatever comes. (An edge client can't check that it is closed and apply its features in
// one step.)
type connectionRepository struct {
	*ClientFeatureHubRepository
	connection int
}

func (r *connectionRepository) from() *contextReceiver {
	return &contextReceiver{repository: r.ClientFeatureHubRepository, connection: r.connection}
}

func (r *connectionRepository) ProcessFeatures(features []*models.FeatureState) {
	r.from().ProcessFeatures(features)
}

func (r *connectionRepository) ProcessFeaturesForContext(header string, features []*models.FeatureState) {
	r.processFeatures(header, true, r.from(), features)
}

func (r *connectionRepository) ProcessFeature(feature *models.FeatureState) {
	r.from().ProcessFeature(feature)
}

func (r *connectionRepository) ProcessDeleteFeature(feature *models.FeatureState) {
	r.from().ProcessDeleteFeature(feature)
}

func (r *connectionRepository) ReceiverFor(header string) interfaces.ContextReceiver {
	return r.receiverFor(header, r.connection)
}
