package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/grepr/terraform-provider-grepr/internal/client/generated"
)

// KeyMap is one credential's key map as the API returns it, after a read or a
// write. Values are never returned, except the ones a write generated.
type KeyMap struct {
	// Names are the keys' names, in stored order.
	Names []string
	// Generated holds the values a write generated, by name; the API returns each once.
	Generated map[string]string
	// Warnings are problems that did not stop the write.
	Warnings []string
	// ETag is the map's version tag, for the If-Match of the next write.
	ETag string
}

// keyWrite is what every write to a key map sends beside its body.
type keyWrite struct{ ifMatch *string }

// keyMapOperations are the generated calls for one credential's key map. The
// spec generates a set per credential, each with its own parameter types.
type keyMapOperations struct {
	get    func(*api, context.Context, string, ...generated.RequestEditorFn) (*http.Response, error)
	patch  func(*api, context.Context, string, keyWrite, map[string]string) (*http.Response, error)
	post   func(*api, context.Context, string, keyWrite, generated.KeyMapPostRequest) (*http.Response, error)
	delete func(*api, context.Context, string, keyWrite, *[]string, *bool) (*http.Response, error)
}

// keyMapRoutes are the credentials' key maps, by integration type and path under
// it, such as newrelic/license-keys.
var keyMapRoutes = map[string]keyMapOperations{
	"datadog/api-key-map": {
		get: (*api).GetDatadogApiKeyMap,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchDatadogApiKeyMap(ctx, id, &generated.PatchDatadogApiKeyMapParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostDatadogApiKeyMap(ctx, id, &generated.PostDatadogApiKeyMapParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteDatadogApiKeyMap(ctx, id, &generated.DeleteDatadogApiKeyMapParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
	"datadog/client-tokens": {
		get: (*api).GetDatadogClientTokens,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchDatadogClientTokens(ctx, id, &generated.PatchDatadogClientTokensParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostDatadogClientTokens(ctx, id, &generated.PostDatadogClientTokensParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteDatadogClientTokens(ctx, id, &generated.DeleteDatadogClientTokensParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
	"newrelic/license-keys": {
		get: (*api).GetNewRelicLicenseKeys,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchNewRelicLicenseKeys(ctx, id, &generated.PatchNewRelicLicenseKeysParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostNewRelicLicenseKeys(ctx, id, &generated.PostNewRelicLicenseKeysParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteNewRelicLicenseKeys(ctx, id, &generated.DeleteNewRelicLicenseKeysParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
	"otlp/tokens": {
		get: (*api).GetOtlpTokens,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchOtlpTokens(ctx, id, &generated.PatchOtlpTokensParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostOtlpTokens(ctx, id, &generated.PostOtlpTokensParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteOtlpTokens(ctx, id, &generated.DeleteOtlpTokensParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
	"splunk/auth-tokens": {
		get: (*api).GetSplunkAuthTokens,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchSplunkAuthTokens(ctx, id, &generated.PatchSplunkAuthTokensParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostSplunkAuthTokens(ctx, id, &generated.PostSplunkAuthTokensParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteSplunkAuthTokens(ctx, id, &generated.DeleteSplunkAuthTokensParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
	"sumo/endpoints": {
		get: (*api).GetSumoEndpoints,
		patch: func(a *api, ctx context.Context, id string, w keyWrite, keys map[string]string) (*http.Response, error) {
			return a.PatchSumoEndpoints(ctx, id, &generated.PatchSumoEndpointsParams{IfMatch: w.ifMatch}, keys)
		},
		post: func(a *api, ctx context.Context, id string, w keyWrite, body generated.KeyMapPostRequest) (*http.Response, error) {
			return a.PostSumoEndpoints(ctx, id, &generated.PostSumoEndpointsParams{IfMatch: w.ifMatch}, body)
		},
		delete: func(a *api, ctx context.Context, id string, w keyWrite, names *[]string, all *bool) (*http.Response, error) {
			return a.DeleteSumoEndpoints(ctx, id, &generated.DeleteSumoEndpointsParams{IfMatch: w.ifMatch, Name: names, DeleteAll: all})
		},
	},
}

func keyMapOperationsFor(credential string) (keyMapOperations, error) {
	ops, ok := keyMapRoutes[credential]
	if !ok {
		return ops, fmt.Errorf("unknown key map %q", credential)
	}
	return ops, nil
}

// errNoTag refuses a write that doesn't name the version of the keys it applies
// to: without If-Match the server applies it to whatever it finds, and a replay
// would apply twice. The server always returns the tag, so an empty one means
// something between stripped it.
var errNoTag = errors.New("the API returned no version tag for the keys, so a write to them can't be made safely")

// ifMatch is the If-Match of a write: the tag of the map it applies to.
func ifMatch(etag string) (keyWrite, error) {
	if etag == "" {
		return keyWrite{}, errNoTag
	}
	return keyWrite{ifMatch: &etag}, nil
}

// keyMapResult is what a read or a write of a key map returns.
func keyMapResult(result generated.KeyMapWriteResult, header http.Header) *KeyMap {
	keyMap := &KeyMap{Names: []string{}, ETag: header.Get("ETag")}
	if result.Keys != nil {
		for _, key := range *result.Keys {
			if key.Name != nil {
				keyMap.Names = append(keyMap.Names, *key.Name)
			}
		}
	}
	if result.Generated != nil {
		keyMap.Generated = *result.Generated
	}
	if result.Warnings != nil {
		keyMap.Warnings = *result.Warnings
	}
	return keyMap
}

// GetKeyMap reads a credential's key map, such as newrelic/license-keys, with its version tag.
func (c *Client) GetKeyMap(ctx context.Context, credential, id string) (*KeyMap, error) {
	ops, err := keyMapOperationsFor(credential)
	if err != nil {
		return nil, err
	}
	var result generated.KeyMapWriteResult
	header, err := c.exchange(true, mayHaveCompleted, func(a *api) (*http.Response, error) { return ops.get(a, ctx, id) }, &result)
	if err != nil {
		return nil, err
	}
	return keyMapResult(result, header), nil
}

// PatchKeyMap adds or changes keys, on the map whose version tag is etag. The
// values are redacted from error messages.
func (c *Client) PatchKeyMap(ctx context.Context, credential, id, etag string, keys map[string]string) (*KeyMap, error) {
	ops, err := keyMapOperationsFor(credential)
	if err != nil {
		return nil, err
	}
	secrets := make([]string, 0, len(keys))
	for _, value := range keys {
		secrets = append(secrets, value)
	}
	write, err := ifMatch(etag)
	if err != nil {
		return nil, err
	}
	return c.writeKeyMap(func(a *api) (*http.Response, error) { return ops.patch(a, ctx, id, write, keys) }, secrets)
}

// PostKeyMap generates keys for new names, on the map whose version tag is etag.
// The result holds each generated value once.
func (c *Client) PostKeyMap(ctx context.Context, credential, id, etag string, generate []string) (*KeyMap, error) {
	ops, err := keyMapOperationsFor(credential)
	if err != nil {
		return nil, err
	}
	write, err := ifMatch(etag)
	if err != nil {
		return nil, err
	}
	body := generated.KeyMapPostRequest{Generate: &generate}
	return c.writeKeyMap(func(a *api) (*http.Response, error) { return ops.post(a, ctx, id, write, body) }, nil)
}

// DeleteKeyMap removes the named keys, or, with all, every key the map lets you
// remove, on the map whose version tag is etag.
func (c *Client) DeleteKeyMap(ctx context.Context, credential, id, etag string, names []string, all bool) (*KeyMap, error) {
	ops, err := keyMapOperationsFor(credential)
	if err != nil {
		return nil, err
	}
	write, err := ifMatch(etag)
	if err != nil {
		return nil, err
	}
	// The API refuses names together with deleteAll, so only what is asked for is sent.
	var name *[]string
	if len(names) > 0 {
		name = &names
	}
	var deleteAll *bool
	if all {
		deleteAll = &all
	}
	return c.writeKeyMap(func(a *api) (*http.Response, error) { return ops.delete(a, ctx, id, write, name, deleteAll) }, nil)
}

func (c *Client) writeKeyMap(send func(*api) (*http.Response, error), secrets []string) (*KeyMap, error) {
	var result generated.KeyMapWriteResult
	header, err := c.exchange(false, keyMapMayHaveCompleted, send, &result, secrets...)
	if err != nil {
		return nil, err
	}
	return keyMapResult(result, header), nil
}
