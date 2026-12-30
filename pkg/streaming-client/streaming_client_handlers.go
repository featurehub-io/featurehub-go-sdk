package streamingclient

import (
	"encoding/json"
	goerrors "errors"
	"fmt"
	"strings"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/internal/safe"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/errors"
	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/models"
	"github.com/launchdarkly/eventsource"
	"github.com/sirupsen/logrus"
)

// handleStreamError is called by the eventsource library for connection errors: a connection (the first too) that
// failed (with the response's status, as a SubscriptionError), a read timeout, or the stream ending. It applies the
// reconnect policy (core.ReconnectPolicy; the protocol's featurehub_edge.streaming.connection_errors):
//   - a status the policy does not retry (by default a 4xx, 429 included: the SDK key or environment is rejected)
//     stops the client for good;
//   - anything else (by default a 5xx, 1xx, 3xx or a 2xx other than 200, a network error, a timeout or the stream
//     ending) is temporary: it waits the policy's delay here, then the library reconnects with the Last-Event-ID;
//   - a stream that ends after a FeatureHub event (bye included: Edge sends it when it closes a quiet connection)
//     reconnects after the first-attempt delay, as the event reset the count of failures, unless the connection
//     was short (see connectionTracker), when it is backed off as any failure;
//   - once the policy's MaxAttempts consecutive attempts have failed, the client stops for good.
//
// (The server tells a streaming client to stop with an edge.stale config event, not a 236 status, which only
// polling gets.)
//
// What is logged or reported never has the URL (the API key is in it) or the server's answer (see safeError).
func (c *StreamingClient) handleStreamError(err error) eventsource.StreamErrorHandlerResult {
	closeNow := eventsource.StreamErrorHandlerResult{CloseNow: true}

	if c.stopped.Load() {
		return closeNow
	}

	// a connection that ended within the short-connection threshold is a failure whatever it delivered (its bye
	// included): the reset its events earned has been dropped
	if c.tracker != nil && c.tracker.connectionEnded() {
		c.logger.WithError(safeError(err)).Debug("The streaming connection ended within the short-connection threshold of its request")
	}

	subscriptionErr, stop := c.stopStatus(err)
	if stop {
		c.stopForStatus(subscriptionErr)
		return closeNow
	}

	attempt := int(c.attempts.Add(1))
	if c.policy.MaxAttempts > 0 && attempt > c.policy.MaxAttempts {
		c.stopGivingUp(err, attempt-1)
		return closeNow
	}

	afterStatus := subscriptionErr.Code != 0
	serverRetry := time.Duration(c.serverRetry.Load())
	delay := c.policy.Jittered(c.policy.Delay(attempt, afterStatus, serverRetry))
	level := logrus.DebugLevel
	if attempt == 1 && c.repository != nil && !c.repository.IsReady() {
		level = logrus.WarnLevel // the application has no features meanwhile
	}
	c.logger.WithError(safeError(err)).WithField("attempt", attempt).WithField("delay", delay).Log(level, "Error from SSE stream, reconnecting")

	// the library then waits its own delay, which is the server's retry: delay if it sent one (else zero)
	wait := time.NewTimer(max(delay-serverRetry, 0))
	defer wait.Stop()
	select {
	case <-wait.C:
		return eventsource.StreamErrorHandlerResult{}
	case <-c.done:
		return closeNow // closed while waiting
	}
}

// stopStatus reports whether err is an HTTP response with a status the reconnect policy does not retry (by default
// a 4xx), which means the client must stop for good. Errors without a status (network errors, timeouts) are
// temporary.
func (c *StreamingClient) stopStatus(err error) (eventsource.SubscriptionError, bool) {
	var subscriptionErr eventsource.SubscriptionError
	if !goerrors.As(err, &subscriptionErr) {
		return eventsource.SubscriptionError{}, false
	}
	return subscriptionErr, !c.policy.RetriesStatus(subscriptionErr.Code)
}

// stopForStatus stops the client for good after a stopStatus response, and reports it: a 4xx as a rejected SDK key
// or server address, any other status as one the reconnect policy gave up on.
func (c *StreamingClient) stopForStatus(subscriptionErr eventsource.SubscriptionError) {
	reasonType, message := errors.ErrKeyRejected, "The FeatureHub server rejected the SDK key or server address, stopping"
	if subscriptionErr.Code < 400 || subscriptionErr.Code >= 500 {
		reasonType, message = errors.ErrReconnectGaveUp, "The FeatureHub server sent a status the reconnect policy does not retry, stopping"
	}
	reason := errors.NewStopReason(reasonType, safe.Status(subscriptionErr.Code))
	if !c.stop(reason) {
		return // already stopped (e.g. closed while this error was being handled), so this did not stop it
	}
	details := map[string]interface{}{"status": subscriptionErr.Code, "message": safe.Status(subscriptionErr.Code)}
	c.reportFatalError(reason, message, details)
}

// stopGivingUp stops the client for good once the reconnect policy's attempts have all failed, and reports it:
// nothing will reconnect, so it is a permanent failure, not a lost connection.
func (c *StreamingClient) stopGivingUp(err error, attempts int) {
	last := safeError(err).Error()
	reason := errors.NewStopReason(errors.ErrReconnectGaveUp, fmt.Sprintf("%d attempts failed, the last: %s", attempts, last))
	if !c.stop(reason) {
		return
	}
	c.reportFatalError(reason, "Could not reconnect to the FeatureHub server, stopping", map[string]interface{}{"attempts": attempts, "error": last})
}

// retrySetter is an event that may carry an SSE retry: field (in milliseconds; the library's events do):
type retrySetter interface {
	Retry() int64
}

// noteServerRetry keeps an event's SSE retry: delay (capped as the library caps it), which the library waits itself,
// and which replaces the reconnect policy's network-error delay (raised to at least core.MinServerRetryDelay):
func (c *StreamingClient) noteServerRetry(event eventsource.Event) {
	if r, ok := event.(retrySetter); ok && r.Retry() > 0 {
		retry := min(time.Duration(r.Retry())*time.Millisecond, eventsource.MaxServerDirectedRetryDelay)
		c.serverRetry.Store(int64(retry))
	}
}

// handleEvents deals with incoming server-side events:
func (c *StreamingClient) handleEvents() {

	// Run until the stream is closed (blocks on receiving events from the client channel):
	for event := range c.events {

		// We may have been shut down by some external process:
		if !c.isRunning.Load() {
			c.logger.Info("No longer handling SSE events")
			break
		}

		c.noteServerRetry(event)
		c.handleEvent(event)
	}
}

// handleEvent deals with one server-side event, and then notes its id. An event whose features can't be read has not
// been received, so it loses the Last-Event-ID (see eventID); the features held are kept.
func (c *StreamingClient) handleEvent(event eventsource.Event) {
	c.eventID.starting()
	readable := c.applyEvent(event)
	if !readable {
		c.logger.WithField("event", event.Event()).Warn("Features could not be read: the next connection will ask for all of them again")
	}
	c.eventID.handled(event.Id(), readable, models.Event(event.Event()) == models.FHFeatures)
}

// applyEvent applies one event, and reports whether it could be read (an event that carries no features always is):
func (c *StreamingClient) applyEvent(event eventsource.Event) bool {
	// Handle the different types of events that can be received on this channel:
	switch models.Event(event.Event()) {

	// Control messages:
	case models.SSEAck, models.SSEBye:
		c.logger.WithField("event", event.Event()).Trace("Received SSE control event")

	// An error event is ignored, as the protocol says: failures to connect are told apart by their status in
	// handleStreamError, and the server stops the client with a failure event:
	case models.SSEError:
		c.logger.WithField("event", event.Event()).Debug("Ignored an SSE error event")

	// FeatureHub configuration events:
	case models.FHConfig:
		c.handleFHConfigEvent(event)

	// Delete a feature from our list:
	case models.FHDeleteFeature:
		// only its id and key are needed, so nothing else can make it unreadable
		var deleted struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}
		// (null would decode to nothing, without an error)
		if err := json.Unmarshal([]byte(event.Data()), &deleted); err != nil || strings.TrimSpace(event.Data()) == "null" {
			c.logger.WithError(safe.Error(err)).WithField("event", event.Event()).Error("Error unmarshaling SSE payload")
			return false
		}

		c.repository.ProcessDeleteFeature(&models.FeatureState{ID: deleted.ID, Key: deleted.Key, EnvironmentID: c.config.EnvironmentID()})

	// Failures (from the FeatureHub server):
	case models.FHFailure:
		c.stopForEvent(event, "Failure from FeatureHub server, stopping")

	// One specific feature (replaces the previous version):
	case models.FHFeature:
		feature, err := models.DecodeFeature([]byte(event.Data()))
		if err != nil {
			c.logger.WithError(safe.Error(err)).WithField("event", event.Event()).Error("Error unmarshaling SSE payload")
			return false
		}
		if feature == nil {
			c.logger.WithField("event", event.Event()).Warn("Skipped a feature without an id, key, type or version that is a number")
			return true
		}

		feature.EnvironmentID = c.config.EnvironmentID()

		c.repository.ProcessFeature(feature)

	// An entire feature set (replaces what we currently have):
	case models.FHFeatures:
		features, err := models.DecodeFeatures([]byte(event.Data()))
		if err != nil {
			c.logger.WithError(safe.Error(err)).WithField("event", event.Event()).Error("Error unmarshaling SSE payload")
			return false
		}

		for _, feature := range features {
			feature.EnvironmentID = c.config.EnvironmentID()
		}

		c.repository.ProcessFeatures(features)

	// Everything else just gets logged:
	default:
		c.logger.WithField("event", safe.Key(event.Event())).Trace("Received SSE event")
	}
	return true
}

// stopForEvent stops the client for good after a failure event from the server - it disconnects and
// never reconnects - and reports it as a fatal error (without the event's data, which can be anything):
func (c *StreamingClient) stopForEvent(event eventsource.Event, message string) {
	reason := errors.NewStopReason(errors.ErrServerError, event.Event()+" event")
	if !c.stop(reason) {
		return // already stopped (e.g. closed, or by an earlier event), so this did not stop it
	}

	details := map[string]interface{}{
		"event": event.Event(),
	}
	c.reportFatalError(reason, message, details)
}

func (c *StreamingClient) handleFHConfigEvent(event eventsource.Event) {

	// Unmarshal the event payload:
	configEvent := new(models.ConfigEvent)
	if err := json.Unmarshal([]byte(event.Data()), configEvent); err != nil {
		c.logger.WithError(safe.Error(err)).WithField("event", "config").Error("Error unmarshaling SSE payload")
	}

	// Handle "edge.stale" config:
	if configEvent.EdgeStale {

		// Close the client for good - it will not reconnect, and cannot be connected again. The warning is only
		// logged if this stopped it (not if it was already closed):
		reason := errors.NewStopReason(errors.ErrServerRequestedStop, "edge.stale")
		if c.stop(reason) {
			c.reportServerStop(reason, "The FeatureHub server has requested that we close our connection (edge.stale)", nil)
		}
	}
}
