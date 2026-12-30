package models

import (
	"fmt"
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

// EdgeHost is a FeatureHub Edge host split into its URL without a query string (Base, without a trailing "/" or
// "/features") and the query parameters it carried (Query, as they were given, in order, less any the SDK sends itself).
type EdgeHost struct {
	Base  string
	Query []string
}

// NewEdgeHost splits a host by the steps of the protocol's featurehub_edge.request_url, which every FeatureHub SDK
// follows so that they all send the same URL and share a CDN's cache.
func NewEdgeHost(host string) EdgeHost {
	host, _, _ = strings.Cut(host, "#")
	base, rawQuery, _ := strings.Cut(host, "?")
	scheme := "" // kept apart, so that a server named features isn't taken for the path /features
	if i := strings.Index(base, "://"); i >= 0 {
		scheme, base = base[:i+len("://")], base[i+len("://"):]
	}
	base = strings.TrimRight(base, "/")
	if withoutFeatures, ok := strings.CutSuffix(base, "/features"); ok {
		base = strings.TrimRight(withoutFeatures, "/")
	}
	return EdgeHost{Base: scheme + base, Query: QueryWithout(rawQuery, func(name string) bool { return sdkParameters[name] })}
}

// QueryWithout splits a query string into its parameters, less the empty ones and those whose (decoded) name is
// replaced. The rest are as they were given (but see CleanQuery), and in the same order.
func QueryWithout(rawQuery string, replaced func(name string) bool) []string {
	var kept []string
	for _, part := range strings.Split(CleanQuery(rawQuery), "&") {
		if part == "" {
			continue
		}
		name, _, _ := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if !replaced(name) {
			kept = append(kept, part)
		}
	}
	return kept
}

// CleanQuery makes a query string from the application fit to send, as every FeatureHub SDK must so that they all send
// the same bytes (the protocol's featurehub_edge.request_url.invalid_characters): tabs and line breaks are removed, and
// every character a query can't have is encoded, a "%" that starts no escape included. The rest, escapes among it, is
// left as it is.
func CleanQuery(rawQuery string) string {
	rawQuery = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(rawQuery)
	var clean strings.Builder
	for i := 0; i < len(rawQuery); i++ {
		b := rawQuery[i]
		escape := b == '%' && i+2 < len(rawQuery) && isHex(rawQuery[i+1]) && isHex(rawQuery[i+2])
		if escape || isAlphanumeric(b) || strings.IndexByte("-._~!$()*+,;=:@/?&", b) >= 0 {
			clean.WriteByte(b)
		} else {
			fmt.Fprintf(&clean, "%%%02X", b)
		}
	}
	return clean.String()
}

func isHex(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f' || 'A' <= b && b <= 'F'
}

func isAlphanumeric(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// URL is the host's base followed by path, then its own query parameters and then params (name, value pairs,
// encoded here), in that order.
func (h EdgeHost) URL(path string, params ...string) string {
	query := append([]string(nil), h.Query...)
	for i := 0; i+1 < len(params); i += 2 {
		query = append(query, EncodeQueryComponent(params[i])+"="+EncodeQueryComponent(params[i+1]))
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

// EncodeURIComponent encodes a value as JavaScript's encodeURIComponent does, for the x-featurehub header and for a
// segment of a path. In a query string, use EncodeQueryComponent.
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

// EncodeQueryComponent encodes a query parameter's name or value: EncodeURIComponent, with ' as %27, which is how
// JavaScript's fetch always sends it (the protocol's featurehub_edge.request_url.query_encode). Every FeatureHub SDK does
// the same, so they all send the same URL: an API key default/env/key*abc is default%2Fenv%2Fkey*abc.
func EncodeQueryComponent(value string) string {
	return strings.ReplaceAll(EncodeURIComponent(value), "'", "%27")
}
