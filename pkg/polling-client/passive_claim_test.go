package pollingclient

import (
	"net/http"
	"testing"
	"time"

	"github.com/featurehub-io/featurehub-go-sdk/v2/pkg/core"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readAfterPoll is a polling service with a flag read (which polls, with passive polling) at the moment a request has
// finished, but the client has not yet heard of it:
type readAfterPoll struct {
	*PollingBase
	read func()
}

func (p *readAfterPoll) PollAfter(seen int) (bool, error) {
	made, err := p.PollingBase.PollAfter(seen)
	if made && p.read != nil {
		p.read()
	}
	return made, err
}

// With passive polling, a read just as a request finishes makes no other: neither when starting, nor when the plan changes
// with the interval passed.
func TestAReadAsAPassiveRequestFinishesMakesNoOther(t *testing.T) {
	for _, interval := range []time.Duration{0, 300 * time.Millisecond} {
		t.Run(interval.String(), func(t *testing.T) {
			var polling *readAfterPoll
			original := PollingServiceProvider
			t.Cleanup(func() { PollingServiceProvider = original })
			PollingServiceProvider = func(url string, frequency time.Duration, timeout time.Duration, callback FeaturesFunc, logger *logrus.Logger) PollingService {
				polling = &readAfterPoll{PollingBase: original(url, frequency, timeout, callback, logger).(*PollingBase)}
				return polling
			}
			server := &contextServer{}
			provider := providerFor(t, server.start(t).URL).PassiveRest(interval)
			client, err := NewPollingClient(provider, core.NewClientFeatureHubRepository(provider.Logger))
			require.NoError(t, err)
			t.Cleanup(client.Close)
			polling.read = func() {
				_ = client.Poll()
				time.Sleep(50 * time.Millisecond)
			}
			client.polling.AttributeHeader(freeHeader)
			client.Connect()
			time.Sleep(150 * time.Millisecond)
			assert.Len(t, server.seen(), 1, "starting")
			time.Sleep(interval)
			client.ContextChange(paidHeader)
			time.Sleep(150 * time.Millisecond)
			assert.Len(t, server.seen(), 2, "changing the plan")
		})
	}
}

// The first Connect after a read has already asked makes no request, so the features are no fresher for it: the next read once
// the interval has passed since that request still makes one.
func TestConnectingAfterAPassiveRequestDoesNotPutOffTheNext(t *testing.T) {
	answer := make(chan struct{})
	server := &contextServer{answer: func(n int, _ http.ResponseWriter, _ *http.Request) bool {
		if n == 1 {
			<-answer
		}
		return false
	}}
	provider := providerFor(t, server.start(t).URL).PassiveRest(time.Hour)
	client, err := NewPollingClient(provider, core.NewClientFeatureHubRepository(provider.Logger))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	expires := func() time.Time {
		client.mu.Lock()
		defer client.mu.Unlock()
		return client.whenPollingCacheExpires
	}
	require.NoError(t, client.Poll())
	claimed := expires()
	close(answer)
	// the last thing the request does is to set the expiry again
	require.Eventually(t, func() bool { return !expires().Equal(claimed) }, 2*time.Second, time.Millisecond)
	client.mu.Lock()
	client.whenPollingCacheExpires = time.Now().Add(-time.Millisecond) // the interval has passed
	client.mu.Unlock()
	client.Connect()
	require.Len(t, server.seen(), 1)
	require.NoError(t, client.Poll())
	assert.Eventually(t, func() bool { return len(server.seen()) == 2 }, 2*time.Second, 5*time.Millisecond)
}
