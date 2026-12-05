package models

import (
	"net/url"
	"strconv"
	"strings"
)

// SDKVersion is the protocol generation this SDK speaks to FeatureHub Edge, sent as the sdk_version query parameter
// on every poll and streaming connection (the protocol's featurehub_edge.sdk_version). It is not the SDK's release:
// it changes only when the wire protocol to Edge changes. Generation 2 lets Edge hold a quiet streaming connection
// for a Last-Event-ID that is current, rather than send the features again. Applications can't change it.
const SDKVersion = 2

// sdkParameters are the query parameters the SDK sends itself. A host's own query string does not repeat them:
// each is sent once, in its place.
var sdkParameters = map[string]bool{"apiKey": true, "contextSha": true, "sdk_version": true, "xfeaturehub": true}

// EdgeHost is a FeatureHub Edge host split into its URL without a query string (Base, without a trailing "/") and
// the query parameters it carried (Query, encoded, in order, less any the SDK sends itself).
type EdgeHost struct {
	Base  string
	Query []string
}

// NewEdgeHost splits a host (the protocol's featurehub_edge.query_parameters.host_query).
func NewEdgeHost(host string) EdgeHost {
	base, rawQuery, _ := strings.Cut(host, "?")
	edgeHost := EdgeHost{Base: strings.TrimSuffix(base, "/")}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		name, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if !sdkParameters[name] {
			edgeHost.Query = append(edgeHost.Query, part)
		}
	}
	return edgeHost
}

// URL is the host's base followed by path, then its own query parameters and then params (name, value pairs,
// encoded here), in that order.
func (h EdgeHost) URL(path string, params ...string) string {
	query := append([]string(nil), h.Query...)
	for i := 0; i+1 < len(params); i += 2 {
		query = append(query, EncodeURIComponent(params[i])+"="+EncodeURIComponent(params[i+1]))
	}
	if len(query) == 0 {
		return h.Base + path
	}
	return h.Base + path + "?" + strings.Join(query, "&")
}

// EdgeParameters are the query parameters that follow the API keys of every request to Edge, in their order:
// contextSha (the hash of the x-featurehub header, or "0" for none), then sdk_version.
func EdgeParameters(contextSha string) []string {
	return []string{"contextSha", contextSha, "sdk_version", strconv.Itoa(SDKVersion)}
}

// componentReplacer undoes url.QueryEscape where JavaScript's encodeURIComponent differs: a space is %20, and
// ! ' ( ) * are left as they are.
var componentReplacer = strings.NewReplacer("+", "%20", "%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*")

// EncodeURIComponent encodes a query parameter's name or value as JavaScript's encodeURIComponent does (and Dart's
// Uri.encodeQueryComponent, but for a space), so every FeatureHub SDK sends the same URL: an API key
// default/env/key*abc is default%2Fenv%2Fkey*abc.
func EncodeURIComponent(value string) string {
	return componentReplacer.Replace(url.QueryEscape(value))
}

// ProtocolHeader reports whether name (in any case) is one of the SDK's own protocol headers, which an extra
// header from the application never replaces and is never sent as, whether or not the SDK sends its own on that
// request (the protocol's featurehub_edge.extra_headers.precedence): x-featurehub (the context), If-None-Match
// (polling) and Last-Event-ID (streaming). An application's If-None-Match could pin every poll to a stale ETag, and
// its Last-Event-ID could tell Edge a new context has nothing new.
func ProtocolHeader(name string) bool {
	return strings.EqualFold(name, "x-featurehub") || strings.EqualFold(name, "If-None-Match") ||
		strings.EqualFold(name, "Last-Event-ID")
}
