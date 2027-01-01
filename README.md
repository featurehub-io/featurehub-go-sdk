client-go
=========

A Go SDK for FeatureHub, as an [OpenFeature](https://openfeature.dev) provider. Register it with the
[OpenFeature Go SDK](https://github.com/open-feature/go-sdk) and read features through an OpenFeature client.

Features
--------
* An OpenFeature provider (`*core.Config`, made by `client.New`), connecting by streaming (SSE) or by REST polling
* Client-side evaluation of FeatureHub rollout strategies against the OpenFeature evaluation context, and
  server-evaluated SDK keys
* OpenFeature events for readiness, feature changes and fatal errors
* Feature properties as OpenFeature flag metadata
* Feature value interceptors (e.g. local YAML overrides)
* Levelled logging (you can choose how verbose to make this)

Capabilities
------------

| Capability                                       | Go v 1.x | Go v 2.x |
|--------------------------------------------------|:--------:|----------|
| Streaming API feature updates (SSE)              |    Y     | Y        |
| REST API by timer polling (GET feature updates)  |    N     | Y        |
| REST API on read/timeout (GET feature updates)   |    N     | Y        |
| REST API one-off GET requests support            |    N     | Y        |
| Test API (PUT requests to update feature values) |    N     | Y        |
| Rollout Strategies - Server Evaluated            |    N     | Y (1)    |
| Rollout Strategies - Client Evaluated            |    Y     | Y        |
| Background Start                                 |    Y     | Y        |
| Block until Start                                |    Y     | Y        |
| Readiness Listeners (OpenFeature events)         |    Y     | Y        |
| Feature Listeners (OpenFeature events)           |    Y     | Y        |
| Feature Listener Removal                         |    Y     | Y        |
| Usage Support                                    |    N     | N        |
| OpenTelemetry Usage Support                      |    N     | N        |
| Twilio Segment Usage Support                     |    N     | N        |
| Feature Overrides                                |    N     | Y        |
| Fastly Polling Support                           |    N     | Y        |
| Fastly SSE Support                               |    Y     | Y        |
| Catch & Release (not supported in the Go SDK)    |    N     | N        |
| Feature Interceptors                             |    N     | Y        |
| Feature Properties (OpenFeature flag metadata)   |    N     | Y        |
| OpenFeature Provider                             |    N     | Y        |

(1) Polling only: a server-evaluated SDK key can't be streamed by the Go SDK. It is for one user, one provider and one
context, never more (see [below](#the-evaluation-context-and-rollout-strategies)).

Catch and release (holding feature updates back until the application asks for them) is not supported in the
Go SDK: updates are applied as soon as they arrive.

Installing
----------

```bash
go get github.com/featurehub-io/featurehub-go-sdk/v2
```

### Moving from version 1

Version 2 is an OpenFeature provider, and has another import path, so nothing changes until you move:

* Import `github.com/featurehub-io/featurehub-go-sdk/v2` (and its packages, such as `.../v2/pkg/core`), and add the
  OpenFeature Go SDK.
* The SDK's own client, contexts, notifiers and readiness listener have gone. Register the provider with OpenFeature, and
  read features with an OpenFeature client, passing the user as an evaluation context (see [Usage](#usage)). Use OpenFeature's
  events in place of notifiers.
* `client.New(serverAddress, sdkKey)` makes the provider, and `WithWaitForData` takes how long to wait.
* The SDK never exits the process: a rejected key is an error from `SetProviderAndWait`, or an event.
* Rollout strategies are evaluated as every FeatureHub SDK now does, which differs from version 1 in places: see
  [below](#the-evaluation-context-and-rollout-strategies).

Usage
-----

### Connecting to FeatureHub

Make a provider with your server address and SDK key, set any options, and register it with OpenFeature.
`SetProviderAndWait` connects to FeatureHub and waits for the first features:

```go
import (
	client "github.com/featurehub-io/featurehub-go-sdk/v2"
	"github.com/open-feature/go-sdk/openfeature"
)

	provider := client.New(serverAddress, sdkKey)
	provider.WithLogLevel(logrus.WarnLevel).WithWaitForData(10 * time.Second)

	if err := openfeature.SetProviderAndWait(provider); err != nil {
		log.Fatalf("Error connecting to FeatureHub: %s", err)
	}
	defer openfeature.Shutdown() // closes the connection

	features := openfeature.NewDefaultClient()
```

`WithLogLevel` sets how much the SDK logs (`Info` by default), and `provider.Logger` is the `logrus` logger it logs to. No
log line, error or event has an SDK key in it, nor the query, user or password of a URL: errors from the network say what
went wrong, but not where. The one exception is a mistyped URL with no host name, `http://user:12345/path`: a password that
is only digits can't be told from a port there, and ports are logged.

The SDK can log while it holds a lock, so a `logrus` hook or writer of your own must not use the SDK, nor wait for another
goroutine that does: it could wait for ever.

This doesn't cover what your own code, or Go's, writes. An `http.Client` you give the SDK (for snapshots or updates), and
whatever you replace `http.DefaultTransport` with, see each request's whole URL, with the SDK key in it, and its headers,
with the evaluation context. What they log, and what a stack trace or an error reporter can reach through them, is your
responsibility: keep URLs and headers out of it. If a server sends more than its response should have, Go's `net/http`
writes the extra text to the standard `log` package's logger, and it could repeat the URL.

If `serverAddress` is empty, `client.New` reads it from the `FEATUREHUB_EDGE_URL` environment variable. If `sdkKey`
is empty, it reads `FEATUREHUB_CLIENT_API_KEY`, or else `FEATUREHUB_SERVER_API_KEY`. It is not an error for them
to be missing (`client.New("", "")` still returns a provider), but the provider fails to initialise without both,
unless you set `ServerAddress` and `SDKKey` on it first.

`client.New` streams features by default. Call `provider.ActiveRest(interval)` (poll on a timer) or
`provider.PassiveRest(interval)` (poll on read, see below) before registering it to poll instead, or set
`FEATUREHUB_CONNECT_TYPE` and `FEATUREHUB_CONNECT_INTERVAL` (see [Environment variables](#environment-variables)).
A mode set in code always wins over the environment.

There are two types of SDK key:

* A client-evaluated key (one with a `*`) evaluates the features in the SDK, for the context of each read. A server
  that handles requests for many users needs this type.
* A server-evaluated key (one without a `*`) gets features FeatureHub has already evaluated. It is for one user, one
  provider and one context, never more. The Go SDK can't stream it, so it must poll: with no mode in code or the
  environment, or with `Streaming()`, it is a configuration error.

The polling interval must be at least 5 seconds (`core.MinPollingInterval`), so no configuration polls a server
too often. A shorter one (or a negative one), set in code or with `FEATUREHUB_CONNECT_INTERVAL`, is an error:
`Validate` returns it, and the provider fails to initialise. This applies to the snapshot client too.

The exception is `0`, which polls once, when the provider is registered, and never again. The features then stay
as they were, and a failed request isn't retried: registering the provider then fails at once, rather than waiting for
features that nothing will ask for again. This is deliberate (for example, for short-lived jobs).

Every request to FeatureHub carries the `sdk_version=2` query parameter (the version of the protocol the SDK
speaks, not the SDK's release), after the API keys and `contextSha`, so that every FeatureHub SDK sends the same
URL and a CDN in front of FeatureHub caches one copy. A query string on the server address is kept, first.

FeatureHub can replace a non-zero interval with its own, sent with the features (`pollInterval`, in whole seconds).
One of less than 5 seconds is ignored, the smallest is used if there are several, and your interval applies again
when none is sent. The `Cache-Control` header is never read.

OpenFeature calls the provider's `Init` when it is registered and `Shutdown` when it is replaced or OpenFeature is
shut down. `Init` waits for the first features until its context is done (`SetProviderWithContextAndWait`), or for
at most `WithWaitForData` if it is set; both cover connecting, even to a server that never answers. If they haven't
arrived by then, it fails (the provider is in OpenFeature's `ERROR` state), but the provider keeps trying, and emits
`PROVIDER_READY` when they do: a server that is down when your application starts needs nothing from you. Without
`WithWaitForData`, `SetProviderAndWait` waits for as long as the server is down. `SetProvider` (without waiting)
initialises the provider in the background. A provider that has been shut down cannot be used again: create a new one.
With a polling interval of 0 a failed first request is not retried: register the provider again (or call `Init`) to ask again. That works for a running provider too, if its connection was replaced and the new one has brought no features yet; with a server-evaluated key it asks for the user's current context.

Calling `Streaming()`, `ActiveRest()` or `PassiveRest()` on a provider that is already connected closes its connection. Only
`Init` makes the new one, so call it (or register the provider again); reading a flag doesn't. Until then reads are answered
from the features already held.

### Requesting Features

Read features through the OpenFeature client, with an evaluation context for the user:

```go
	user := openfeature.NewEvaluationContext("lingling", map[string]any{
		"country": "thailand",
		"version": "1.0.5",
		"tier":    "gold", // a custom attribute
	})

	enabled, err := features.BooleanValue(ctx, "newCheckout", false, user)
	title, err := features.StringValue(ctx, "welcomeTitle", "Welcome", user)
	pageSize, err := features.IntValue(ctx, "pageSize", 20, user)
	discount, err := features.FloatValue(ctx, "discount", 0, user)
	config, err := features.ObjectValue(ctx, "checkoutConfig", nil, user) // a decoded JSON object
```

| FeatureHub type | OpenFeature read |
|---|---|
| BOOLEAN | `BooleanValue` |
| STRING | `StringValue` |
| NUMBER | `FloatValue`, or `IntValue` for a whole number (a fractional value is a `TYPE_MISMATCH`) |
| JSON | `ObjectValue`, decoded into a `map[string]any` (invalid JSON is a `PARSE_ERROR`; JSON that is not an object is a `TYPE_MISMATCH`) |

The default value is returned, with an error, if the feature can't be read: `FLAG_NOT_FOUND` for an unknown key,
`TYPE_MISMATCH` for the wrong type, `INVALID_CONTEXT` for an evaluation context FeatureHub can't represent (see
below), `PROVIDER_NOT_READY` before the first features have arrived, and `PROVIDER_FATAL` if FeatureHub rejected
the provider before it got any. A feature with no value set returns the default value without an error, with the
reason `DISABLED`. These rules are FeatureHub's OpenFeature resolution specification, which every FeatureHub
provider follows, so a flag resolves the same way in every language.

The `*ValueDetails` methods also give the resolution details:

| Reason | When |
|---|---|
| `TARGETING_MATCH` | a rollout strategy supplied the value: matched here, or by the server for a server-evaluated key (or a snapshot evaluated by its server); the variant is the strategy's id |
| `SPLIT` | a percentage rollout strategy matched here; the variant is the strategy's id |
| `STATIC` | no strategy supplied the value (the feature has none, or none matched), or a value interceptor did |
| `DISABLED` | the value is null (the feature, or the strategy that matched, has no value), so the default value is returned; the variant is the strategy's id, if one matched |

A feature's properties (key/value strings configured in the FeatureHub UI) are its flag metadata, with
`featureVersion` (its version, an `int64`) and `featureType` (`BOOLEAN`, `STRING`, `NUMBER` or `JSON`):

```go
	details, _ := features.BooleanValueDetails(ctx, "newCheckout", false, user)
	tier, _ := details.FlagMetadata.GetString("tier")
```

### The evaluation context and rollout strategies

FeatureHub's client-evaluated SDK keys (those containing a `*`) evaluate rollout strategies in the SDK, against
the evaluation context of each read (merged by OpenFeature from the global, client, transaction and invocation
contexts):

| Evaluation context | FeatureHub |
|---|---|
| targeting key (or a `targetingKey` or `userkey` attribute, in any case) | user key (used for percentage rollouts) |
| `session` | session (preferred to the user key for percentage rollouts) |
| `device` | device (`browser`, `mobile`, `desktop`, `server`, ...) |
| `platform` | platform (`linux`, `windows`, `macos`, `android`, `ios`) |
| `country` | country (e.g. `thailand`, `new_zealand`) |
| `version` | version |
| any other attribute | a custom attribute, its name unchanged, matched by name by custom rollout strategies |

The well-known names (`session`, `device`, `platform`, `country`, `version`) are recognised in any case.
Attributes with a nil value are skipped. Values must be strings, numbers, booleans, `time.Time`s, or lists of
those (see lists below), or of types made from them (`type Level int`, or a `time.Duration`, which is its number of
nanoseconds); anything else, such as a map, is an `INVALID_CONTEXT` error. If a well-known name is given in several cases, the
one written as in the table is used. Strategies compare values as
their type: a number given as a string (`"28"`) matches a number strategy. Numbers are strict: a string is a number only if it is exactly a decimal number (`"28"`,
`"-2.5"`), so `"28abc"`, `"1e3"` or `" 28"` never match a number strategy, whatever its condition.

Strategies are matched as every FeatureHub SDK matches them (the FeatureHub rollout strategies specification,
checked against its conformance suite):

* A condition with several values is true if the context's value satisfies it for **any** of them: `version
  GREATER 2.0.0, 3.0.0` matches `2.5.0`. `NOT_EQUALS` and `EXCLUDES` are the exception: they are true only if no value
  matches.
* A list in the context matches if **any** of its elements does, except that `NOT_EQUALS` and `EXCLUDES` need
  **every** element to: a user with the roles `admin` and `viewer` does not match `roles EXCLUDES admin`. An element
  that is not of the strategy's type (`"abc"` for a number) is ignored, and a list with none left never matches.
* Strings are compared as JavaScript compares them (by UTF-16 code unit, so `"B" < "a"`).
* Numbers support `EQUALS`, `NOT_EQUALS` and the greater and less conditions, compared as `float64`s. The string
  conditions (`INCLUDES`, `EXCLUDES`, `STARTS_WITH`, `ENDS_WITH` and `REGEX`) never match a number.
* Semantic versions are [SemVer 2.0.0](https://semver.org), with an optional leading `v`, and a missing minor or
  patch read as 0. `1.10.0` is greater than `1.9.0`, and a pre-release is lower than its release (`1.2.3-beta` < `1.2.3`).
  `INCLUDES` and `EXCLUDES` take ranges as npm's `semver` package reads them: `^1.2`, `~1.2.3`, `>=1.0.0 <2.0.0`,
  `1.x || >=3.0.0`, `1.2.3 - 2.3.4`. As there, a range includes a pre-release only if it names one of the same
  version. A context value that is not a version never matches.
* A boolean is `true`, `false`, or the string `"true"` or `"false"` in any case. Anything else, such as `"1"` or
  `"yes"`, is not a boolean and never matches.
* IP addresses are IPv4 only: a strategy's value is a block (`10.0.0.0/8`, `172.16.0.0/255.240.0.0`) or an address;
  the context's value may be an address or a block. An IPv6 address never matches.
* A context value that is absent never matches, whatever the condition (`NOT_EQUALS` included), except that a date
  or date-time strategy uses today, or now.
* Regular expressions are JavaScript's (lookahead, lookbehind, `\d` and `\b` included), searched rather than
  anchored unless the pattern anchors itself. An invalid pattern never matches, and nor does a match that takes
  longer than 100ms.

An HTTP server has many users, so it needs a client-evaluated key. Put the user into OpenFeature's transaction context
once per request (for example in a middleware), and every read during the request uses it:

```go
func featureContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := openfeature.NewEvaluationContext(userFromRequest(r), nil)
		next.ServeHTTP(w, r.WithContext(openfeature.WithTransactionContext(r.Context(), user)))
	})
}

func handler(w http.ResponseWriter, r *http.Request) {
	if enabled, _ := features.BooleanValue(r.Context(), "darkMode", false, openfeature.EvaluationContext{}); enabled {
		// render the dark theme
	}
}
```

Server-evaluated SDK keys (without a `*`) send one context to the server, which evaluates the features for it. The
Go SDK only supports them when polling (`ActiveRest` or `PassiveRest`): the streaming connection does not send the
context. The context is sent as the `x-featurehub` header: each attribute as `name=` and its values joined by `,`
(query-encoded), sorted and joined by `,`, e.g. `country=nz,userkey=fred`.

**A server-evaluated key is for one user, one provider and one context, never more.** The provider holds the values
FeatureHub worked out for that one user. It suits a process that acts for a single user, such as a batch job. A server
that handles requests for many users needs a client-evaluated key (one with a `*`), which evaluates each read for its
own context.

Set the user's context before registering the provider, and read without giving another one:

```go
	openfeature.SetEvaluationContext(openfeature.NewEvaluationContext("batch-worker", map[string]any{"country": "nz"}))

	provider := client.New(serverAddress, serverEvaluatedKey)
	provider.WithWaitForData(10 * time.Second)
	provider.ActiveRest(30 * time.Second)
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		log.Fatalf("Error connecting to FeatureHub: %s", err)
	}
```

The first user key the provider is given (`targetingKey`), when it is registered or else by the first read, is its user. Any
other is refused with `INVALID_CONTEXT`, nothing is requested for it, and the provider goes on serving its own user. No user
key at all is another user too, so if the user isn't in OpenFeature's global context, every read must give their key. A user
who signs in or out is a different user: close this provider (`openfeature.Shutdown()`), then set the new context and register
a new provider. Once the user is known, registering the same provider again after a failed `Init` needs their key too: with
none in OpenFeature's global context, `Init` fails with `INVALID_CONTEXT` and requests nothing.

Registering a provider that is already running for another domain needs no key, and requests nothing: it carries on as it is,
and if the user's attributes have changed, the next read with them fetches their features. The exception is after you change
how it connects, when `Init` makes the new connection, with the user's context, and waits for its features. If that fails,
`Init` returns an error, and the provider goes on serving the features it has. Attributes given with no user key are ignored
once the user is known.

That user's own attributes may change (their plan, say). The first read with the changed context fetches its features
and waits for them, for up to `WithWaitForData` (10 seconds if it isn't set). If they haven't arrived by then, the read
gets its default value with `PROVIDER_NOT_READY`, and the next one waits again. (With a polling interval of 0, a failed
request is not made again, so reads don't wait for it.) None is answered with the features of a context other than its own.

If the user's attributes change again meanwhile, each change takes its turn: it has one request, and a full
`WithWaitForData` for its features, which all reads with those attributes share. So a read that has to wait for an earlier
change first can take longer than `WithWaitForData`; give the read a Go context with a deadline to limit it. `Init` never
takes longer than `WithWaitForData` in all.

Once FeatureHub has stopped the provider for good (see
below), only the context of the features it holds is answered; any other is `PROVIDER_NOT_READY`.

### Events

The provider emits OpenFeature events, which you can handle with `openfeature.AddHandler` or `client.AddHandler`:

| Event | When |
|---|---|
| `PROVIDER_READY` | the first features have arrived (emitted by OpenFeature when `Init` succeeds, or by the provider if they arrive after `Init` gave up waiting), or those of a new connection made in place of one that had stopped for good |
| `PROVIDER_CONFIGURATION_CHANGED` | features have changed; `FlagChanges` has their keys (new, deleted, renamed - both keys - or with another version, value, lock, strategy or type). The values another evaluation context gets from the server are not a change |
| `PROVIDER_STALE` | the server asked the provider to stop (an `edge.stale` config event when streaming, a `236` status when polling), or the connection stopped for good after the first features arrived (see below): the features already received are still served, but will not be updated |
| `PROVIDER_ERROR` (code `PROVIDER_FATAL`) | FeatureHub rejected the provider before it got any features (see below); the provider is in OpenFeature's `FATAL` state |
| `PROVIDER_ERROR` (code `GENERAL`) | the connection of such a provider has been replaced by a new one, which has no features yet; the provider is in OpenFeature's `ERROR` state until they arrive (`PROVIDER_READY`) or FeatureHub rejects that one too |

```go
	onChange := func(details openfeature.EventDetails) {
		log.Printf("features changed: %v", details.FlagChanges)
	}
	openfeature.AddHandler(openfeature.ProviderConfigChange, &onChange)
```

A stale provider has features to use. So code that waits for the first features should go on when the provider is stale
(`PROVIDER_STALE`, or `client.State()` is `openfeature.StaleState`) as well as when it is ready.

### Stopping for good

The connection stops for good, and does not reconnect, when:

* the server tells it to stop: with an `edge.stale` config event when streaming, or a `236` status when polling.
  Features already received continue to be served. (A `236` whose features can't be read is an ordinary failure: they are
  asked for again.)
* the server rejects the request with any `4xx` status (`429` included): the SDK key is wrong, or the provider is
  pointed at the wrong server. Retrying cannot succeed. (A rejection of a context that has since changed is ignored.)
* the server sends a streaming `failure` event.
* a streaming connection runs out of reconnect attempts, or gets a status its reconnect policy doesn't retry (see
  [Streaming reconnects](#streaming-reconnects); by default there's no limit, and only a `4xx` isn't retried).

Anything else is temporary: a `5xx` response, a network error, a timeout or the stream ending, and (when streaming)
any other status that isn't a `4xx`, such as a `3xx`. Streaming reconnects (see below) and polling tries again at
the next poll. A streaming `error` event is ignored.

Losing the connection and reconnecting does not make the provider stale. Stopping for good does:

* a server's request to stop always makes the provider stale: a polling `236` response carries the features,
  which are loaded first, and the streaming `edge.stale` config event arrives after them. The provider emits `PROVIDER_STALE` and keeps serving the
  features, which will not be updated again. If this happens while the provider is being registered, `Init`
  succeeds, and the provider becomes stale straight after.
* after the first features have arrived, a rejection or a `failure` event also makes the
  provider stale
  (its metadata has the error).
* before then, a rejection or a `failure` event is fatal: the provider emits `PROVIDER_ERROR` with the
  code `PROVIDER_FATAL`, and reads return `PROVIDER_FATAL`.

The SDK never stops the host process. If it happens while `Init` is connecting (for example the first request is
rejected), `Init` fails with a `PROVIDER_FATAL` error (an ordinary one for a provider that was already running, as it has
features to serve), which unwraps to an `*errors.ErrEdgeStopped` whose cause
says why. Use `errors.Is` with the stop reasons in `pkg/errors` to tell them apart:

| Reason | Meaning |
|---|---|
| `errors.ErrClientClosed` | the provider was shut down |
| `errors.ErrServerRequestedStop` | an `edge.stale` config event (streaming) or a `236` status (polling) |
| `errors.ErrKeyRejected` | a `4xx` status |
| `errors.ErrServerError` | a streaming `failure` event |
| `errors.ErrReconnectGaveUp` | streaming ran out of reconnect attempts, or got a status its reconnect policy doesn't retry (other than a `4xx`) |
| `errors.ErrNoEnvironments` | polling returned no environments for the SDK keys |

```go
	err := openfeature.SetProviderAndWait(provider)
	if stderrors.Is(err, fherrors.ErrKeyRejected) {
		// the SDK key or server address is wrong
	}
```

### Streaming read timeout

The streaming (SSE) connection reconnects if it receives no data for a period, sending the `Last-Event-ID` so the
server can resume where it left off. When the provider is up to date, the server sends no features again: it
keeps the connection open, possibly sending nothing at all, for up to 5 minutes, then says `bye` and closes it.
That is normal, however many times in a row it happens: the provider keeps its features and stays ready. The read
timeout must be longer than that, so it defaults to 6 minutes, and a shorter one of 5 minutes or less is logged as
a warning. A dead connection (for example one dropped by a load balancer) is detected after this long.

```go
	provider := client.New(serverAddress, sdkKey)
	provider.WithSSEReadTimeout(10 * time.Minute)
```

It can also be set with the `FEATUREHUB_SSE_READ_TIMEOUT` environment variable (e.g. `10m`). A value of zero (or
less) means the 6 minute default is used; the timeout cannot be turned off. It must be set before the provider is
registered. A connection attempt waits up to 30 seconds for the server to answer (`WithSSEConnectTimeout`, or
`FEATUREHUB_SSE_CONNECT_TIMEOUT`).

### Streaming reconnects

When a streaming connection fails or drops, the provider waits before reconnecting (sending the `Last-Event-ID`).
The reconnect policy sets the wait. The defaults are the same in every FeatureHub SDK:

* 3 seconds after a network error, a timeout or the stream ending. If the server sent an SSE `retry:` value, that
  replaces the 3 seconds, but it is never less than 1 second.
* 30 seconds after a status that is retried (a `5xx`, `1xx` or `3xx`). A `200` response with another `Content-Type`
  than `text/event-stream`, such as a gateway's HTML page, counts as a network error (one with none is the stream).
* The wait doubles with each consecutive failure, up to 5 minutes. The count starts again once a connection
  delivers a FeatureHub event, `bye` included, as the server sends one when it closes a quiet connection (but not
  just when it opens, so a server that accepts and drops connections still backs off and uses up `MaxAttempts`).
* A connection that ends less than 10 seconds after it was requested is a failure, whatever it delivered: the
  server never ends one that soon, so something in front of it (typically a CDN or cache replaying a closed
  stream) is. Its features are still applied, but it backs off as any failure does, and three in a row are logged
  as a warning. Event streams must not be cached.
* Each wait is cut by a random amount of up to half, so many clients don't all reconnect at once after an outage.
* There's no limit on attempts. Every status but a `4xx` is retried; a `4xx` stops the connection for good (see
  above).

Every value can be changed. Start from `core.DefaultReconnectPolicy()`:

```go
	policy := core.DefaultReconnectPolicy()
	policy.StatusDelay = 10 * time.Second
	policy.Multiplier = 1.5
	policy.MaxDelay = 2 * time.Minute
	policy.MaxAttempts = 20 // then stop for good (errors.ErrReconnectGaveUp)
	policy.ShouldRetryStatus = func(status int) bool { return status >= 500 }
	provider.WithReconnectPolicy(policy)
```

Whatever the policy says, no wait is ever less than 100 milliseconds (`core.MinReconnectDelay`), so no setting
can make a tight reconnect loop. Running out of attempts, or getting a status the policy doesn't retry, stops the
connection for good, as a rejection does. The provider fails to initialise if that happens before the first features, and becomes stale
after them. `provider.WithSSEMaxRetryDelay(2 * time.Minute)` sets just the cap. It can also be set with the
`FEATUREHUB_SSE_MAX_RETRY_DELAY` environment variable (e.g. `2m`), and the first delay and the multiplier with
`FEATUREHUB_SSE_INITIAL_RETRY_DELAY` and `FEATUREHUB_SSE_BACKOFF_MULTIPLIER`. Like the read timeout, the policy
must be set before the provider is registered.

### Environment variables

When the code doesn't set something, it is read from the environment, with the same names and formats as every
other server-side FeatureHub SDK. Code always wins, setting by setting. A variable that is empty is the same as one
that isn't set.

| Variable | Meaning |
|---|---|
| `FEATUREHUB_EDGE_URL` | the FeatureHub Edge URL (`client.New`'s server address) |
| `FEATUREHUB_CLIENT_API_KEY` | a client-evaluated SDK key, which a server with many users needs |
| `FEATUREHUB_SERVER_API_KEY` | a server-evaluated SDK key (for one user, one provider and one context, never more), used if `FEATUREHUB_CLIENT_API_KEY` isn't set |
| `FEATUREHUB_CONNECT_TYPE` | `active`, `passive` or `streaming` (in any case): the mode, if none is set in code |
| `FEATUREHUB_CONNECT_INTERVAL` | the polling interval, for `active` and `passive`, which need one; set alone, it polls actively. Not used when streaming |
| `FEATUREHUB_POLLING_REQ_TIMEOUT` | how long a poll may take (default `8s`) |
| `FEATUREHUB_SSE_CONNECT_TIMEOUT` | how long opening a stream may take (default `30s`) |
| `FEATUREHUB_SSE_READ_TIMEOUT` | how long a stream may be silent before it reconnects (default `6m`) |
| `FEATUREHUB_SSE_INITIAL_RETRY_DELAY` | the first wait before reconnecting (default `3s`) |
| `FEATUREHUB_SSE_MAX_RETRY_DELAY` | the longest wait before reconnecting (default `5m`) |
| `FEATUREHUB_SSE_BACKOFF_MULTIPLIER` | how much the wait grows after each failure, a number of at least 1 (default `2`) |
| `FEATUREHUB_LOCAL_YAML` | the local YAML overrides file (see below) |

With neither `FEATUREHUB_CONNECT_TYPE` nor `FEATUREHUB_CONNECT_INTERVAL` set, the provider streams. A snapshot
provider (`client.NewSnapshot`) is never streamed: `FEATUREHUB_CONNECT_INTERVAL` polls it actively, with
`FEATUREHUB_CONNECT_TYPE=passive` to poll on read instead.

Durations are a number and a unit, `ms`, `s`, `m` or `h`, such as `30s`, `500ms`, `1.5m` or `1h`, or `0`. They are
not Go durations: the unit is required, and compound values such as `1m30s` aren't accepted. An invalid
`FEATUREHUB_CONNECT_TYPE` or `FEATUREHUB_CONNECT_INTERVAL` is a configuration error (unless the mode is set in
code); any other invalid value is logged as a warning, and the default is used. `FEATUREHUB_CONNECT_INTERVAL` is
`0` (poll once) or at least `5s`.

The older `FEATUREHUB_POLLING_INTERVAL` and `FEATUREHUB_POLLING_PASSIVE` are not read.

### Changing features (the feature updater)

Tests and test tools can change a feature's value or lock in an environment through FeatureHub Edge, with the
environment's SDK key. Its service account needs the permission to change values (and to lock or unlock, for a
lock change). The change is made by FeatureHub, and reaches every provider (this process's included) through its
usual streaming or polling: the updater changes nothing locally.

```go
	changes, err := client.NewFeatureUpdater(serverAddress, sdkKey) // empty: read from the environment
	if err != nil {
		log.Fatal(err)
	}

	result := changes.Update(ctx, "checkout-banner", updater.SetValue("Free delivery today")) // and unlock
	if !result.Success() {
		log.Printf("the update was refused: %s", result) // e.g. invalid (400), forbidden (403), notPossible (412)
	}
	changes.Update(ctx, "checkout-banner", updater.Lock(true))
	changes.Update(ctx, "checkout-banner", updater.Clear()) // no value (not possible for a flag)
```

`updater.WithTimeout` sets how long an update may take, and `updater.WithHTTPClient` the client used, which is never changed.

A JSON feature's value can be given as its JSON text or as a map, slice or struct, which is sent as its JSON text.
`Update` never returns an error for an HTTP status or a network error: its `Result` has the `Outcome` (`Applied`,
`Unchanged`, `Invalid`, `Forbidden`, `NotFound`, `NotPossible`, `Unavailable` with a `RetryAfter`, or `Failed`)
and the status. It is never retried: updates that race each other can be lost, so a caller that needs a change to
have been made should watch for it through a provider.

### Extra headers

Both streaming and polling can send extra headers to FeatureHub with every request: each poll, and each streaming
connection and reconnection. Use them for an API gateway or proxy in front of FeatureHub, extra authentication, or
tracing:

```go
	provider := client.New(serverAddress, sdkKey)
	provider.WithHeader("X-Api-Gateway-Key", "abc123").WithHeader("X-Request-Source", "billing-service")
```

The SDK's own headers win over an extra header of the same name: `x-featurehub` (the context, for a
server-evaluated key), `If-None-Match` and `Last-Event-ID`. A snapshot provider's headers are `SnapshotOptions.Headers` instead.

### Several environments

A polling provider can hold the features of several environments. Add their SDK keys with `provider.WithSDKKey(key)`: all
client-evaluated, or all server-evaluated. A stream has one environment, so more keys than one can't be streamed.

Passive REST and polling on read
--------------------------------

When using passive REST polling (`PassiveRest`), every read asks the provider to poll in the
background, including one of a feature it doesn't have, or made before any have arrived. The poll only goes to the server once the cache has expired, so the features are refreshed whenever
your application processes a request, without you managing polling.

```go
	provider := client.New(serverAddress, sdkKey)
	provider.PassiveRest(5 * time.Minute) // max cache age
	openfeature.SetProviderAndWait(provider)

	// Each read triggers a background poll if the cache has expired.
	features.BooleanValue(ctx, "myFlag", false, openfeature.EvaluationContext{})
```

Serving features to your own clients (snapshots)
------------------------------------------------

Your server can pass the features it holds on to its own clients - for example browsers or apps using a
FeatureHub JavaScript SDK - so they get them from you rather than connecting to FeatureHub. This is FeatureHub's
feature snapshot protocol, which every FeatureHub SDK implements, so a client in any language can read a Go
server's snapshots.

### The snapshot server

`snapshot.NewHandler` is an `http.Handler` serving the provider's features. Connect the provider to FeatureHub with
a client-evaluated SDK key (one with a `*`), so it holds every rollout strategy:

```go
import "github.com/featurehub-io/featurehub-go-sdk/v2/pkg/snapshot"

	provider := client.New(serverAddress, sdkKey) // a client-evaluated key
	openfeature.SetProviderAndWait(provider)

	http.Handle("/features", snapshot.NewHandler(provider, snapshot.WithCORS("*")))
```

`GET /features?targetingKey=fred&country=nz&tags=a&tags=b` returns the features evaluated for that context (the
query parameters; a repeated one is a list), as FeatureHub evaluates them for a server-evaluated key: each has its
value for the context, `v` the id of the strategy that matched, and no strategies. No query is an empty context,
unless the handler serves the strategies without one (below).

```json
{"sha": "90efe21f...", "features": [{"id": "f1", "key": "FEATURE_STRING", "l": false, "version": 2, "type": "STRING", "value": "green", "v": "nz"}]}
```

* The `ETag` is the features' SHA (of their ids and versions), and a request with a matching `If-None-Match` gets
  `304 Not Modified`, so polling clients only download the features when they change. Responses are
  `Cache-Control: no-cache`.
* An invalid context is `400`, and a provider without features yet (or shut down) is `503`.
* Value interceptors are not applied: local overrides stay local.
* `snapshot.WithCORS(origin)` answers browsers' preflight requests and exposes the `ETag` to scripts.
* `snapshot.WithStrategiesWithoutContext()` answers a request with no query parameters with the features as
  FeatureHub delivered them, strategies included, for clients that evaluate them themselves (a request with
  parameters is still evaluated for them). It exposes every strategy and its values, so only serve it to trusted
  clients.

`provider.FeatureSnapshot(context, includeStrategies)` and `provider.FeaturesSHA()` give the same snapshot and SHA
for your own endpoints. A context is always evaluated for. With no (or an empty) context, `includeStrategies` chooses:
`false` evaluates for an empty context, and `true` gives the features with their strategies. A client that
evaluates the features itself sends no context, so it needs the strategies. Evaluated for an empty context, it
would get every feature's default value, whatever its own context.

A snapshot server must use a client-evaluated key. With a server-evaluated key the provider holds one context's
evaluated features, so every client would get that context's values; the handler refuses to serve them, and
answers every request with `500`. (The same applies to a provider fed by another snapshot server with
`SendContext`.)

### The snapshot client

`client.NewSnapshot` is a provider that gets its features from a snapshot server instead of FeatureHub. It polls
(`ActiveRest`) or refreshes when features are read and the last response is older than the interval
(`PassiveRest`); it can't stream:

```go
	provider := client.NewSnapshot(core.SnapshotOptions{
		URL:     "https://my.app/features",
		Headers: map[string]string{"Authorization": "Bearer ..."},
	}).ActiveRest(30 * time.Second)
	openfeature.SetProviderAndWait(provider)
```

* Without `SendContext` no context is sent: serve the features with `snapshot.WithStrategiesWithoutContext()`, and the provider
  evaluates the strategies for each read's context, as for a client-evaluated key.
* With `SendContext`, the evaluation context given to `Init` (OpenFeature's global context when the provider is
  registered) is sent as query parameters, added to any in the URL, and the server evaluates the features for it,
  as for a server-evaluated key. As with one, the provider is then for one user and one context, never more: without
  `SendContext`, it can serve many.
* The `ETag` of each response is sent back as `If-None-Match` for the same URL, until the context changes.
  Each poll starts the full interval after the previous one finished, whether it succeeded or failed.
* A `4xx` response (other than `429`, as your server may rate-limit) stops the provider for good: it is stale if it already had
  features, otherwise a `PROVIDER_FATAL` error. Other errors are logged, and the next poll (or read, in passive
  mode) retries.
* `RequestTimeout` limits each request (no limit by default), and `HTTPClient` sets the client used (e.g. one with
  a proxy). An `If-None-Match` in `Headers` is never sent, as it could pin the provider to an old snapshot; don't add one in
  the client's transport.

Feature Value Interceptors
--------------------------

A `FeatureValueInterceptor` lets you override the value returned for a feature key without modifying the server-side configuration. This is useful for local development overrides, test environments, or feature flag mocking.

An interceptor is a function with the signature:

```go
type FeatureValueInterceptor func(ctx context.Context, key string, repo interfaces.FeatureRepository, feature *models.FeatureState) (value interface{}, matched bool)
```

Return `(value, true)` to supply an override, or `(nil, false)` to pass through to the normal evaluation. Note: value is the first return, matched bool is second. Interceptors are checked first, before rollout strategies are applied.

Register an interceptor on the provider before registering it with OpenFeature:

```go
provider := client.New(serverAddress, apiKey)
provider.AddValueInterceptor(interfaces.NewInterceptor(func(_ context.Context, key string, _ interfaces.FeatureRepository, _ *models.FeatureState) (interface{}, bool) {
    if key == "myFlag" {
        return true, true // always return true for this flag
    }
    return nil, false
}))
openfeature.SetProviderAndWait(provider)
```

An overridden value is resolved with the reason `STATIC`, converted to the flag's type (interceptors may supply
strings: `"true"`, `"7"`). Interceptors only change the values of features that exist: a key FeatureHub doesn't
have is still `FLAG_NOT_FOUND`, and nothing resolves before the first features have arrived
(`PROVIDER_NOT_READY`). They also override locked features.

Multiple interceptors can be registered; they are evaluated in registration order and the first match wins.

### Local YAML overrides

The `pkg/interceptors` package provides `NewLocalYamlValueInterceptor`, which reads overrides from a YAML file at initialisation time. This is convenient for local development where you want to force specific feature values without touching the server.

The file path is resolved in order:
1. An explicit path passed as the second argument to `NewLocalYamlValueInterceptor`
2. The `FEATUREHUB_LOCAL_YAML` environment variable
3. `featurehub-features.yaml` in the working directory

**YAML file format** — a single `flagValues` map of feature key to value. Types are inferred automatically:

| Value in YAML | Inferred type |
|---------------|---------------|
| `true` / `false` | BOOLEAN |
| integer or float | NUMBER (`float64`) |
| string | STRING |
| map or sequence | JSON (serialised to a JSON string) |
| date or time | STRING, as it is written |
| `null`, or nothing | no value: the feature resolves to the default |

```yaml
flagValues:
  darkMode: true
  maxRetries: 5
  welcomeMessage: "Hello, world!"
  config:
    timeout: 30
    retries: 3
```

**Registering the interceptor:**

```go
import (
    "github.com/featurehub-io/featurehub-go-sdk/v2/pkg/interceptors"
)

provider := client.New(serverAddress, apiKey)
provider.AddValueInterceptor(interceptors.NewLocalYamlValueInterceptor(logger))
openfeature.SetProviderAndWait(provider)
```

Or, passing an explicit file path:

```go
provider.AddValueInterceptor(interceptors.NewLocalYamlValueInterceptor(logger, "/etc/myapp/feature-overrides.yaml"))
```

### Writing your own interceptor

Any function matching the `FeatureValueInterceptor` signature can be used. The `feature` argument is the current `FeatureState` from the repository (may be `nil` if the key is unknown). The returned `value` must be of the correct Go type for the feature (`bool`, `float64`, or `string`).

```go
func myInterceptor(_ context.Context, key string, _ interfaces.FeatureRepository, fs *models.FeatureState) (interface{}, bool) {
    overrides := map[string]interface{}{
        "darkMode":    true,
        "maxPageSize": float64(50),
    }
    if v, ok := overrides[key]; ok {
        return v, true
    }
    return nil, false
}

provider.AddValueInterceptor(interfaces.NewInterceptor(myInterceptor))
```

Testing
-------

Code that reads features through OpenFeature can be tested without FeatureHub, using OpenFeature's in-memory
provider (`github.com/open-feature/go-sdk/openfeature/memprovider`) or its test provider
(`github.com/open-feature/go-sdk/openfeature/testing`), which gives each test its own flags.

Setup using docker
----------------
We have dockerfile which builds and runs the todo-server example, use below commands to setup
```
1. docker build -t featurehub-go-sdk:v1 .
2. docker run -p 8099:8099 -e FEATUREHUB_EDGE_URL -e FEATUREHUB_CLIENT_API_KEY featurehub-go-sdk:v1
```
It is primarily used in our e2e testing (`.github/workflows/e2e-tests.yaml`), which runs on each pull request once a
core committer approves it.

Further examples
----------------

Further examples can be found in the [examples directory](examples)