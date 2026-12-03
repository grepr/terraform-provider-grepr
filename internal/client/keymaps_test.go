package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const (
	keyMapID    = "integration-1"
	keyMapETag  = `"tag-1"`
	nextETag    = `"tag-2"`
	secretValue = `sensitive"value`
)

// keyMapCredentials are every credential's route and the API path it mounts at.
var keyMapCredentials = map[string]string{
	"datadog/api-key-map":   "/api/v1/integrations/datadog/integration-1/api-key-map",
	"datadog/client-tokens": "/api/v1/integrations/datadog/integration-1/client-tokens",
	"newrelic/license-keys": "/api/v1/integrations/newrelic/integration-1/license-keys",
	"otlp/tokens":           "/api/v1/integrations/otlp/integration-1/tokens",
	"splunk/auth-tokens":    "/api/v1/integrations/splunk/integration-1/auth-tokens",
	"sumo/endpoints":        "/api/v1/integrations/sumo/integration-1/endpoints",
}

// sentRequest is what the server saw of one call.
type sentRequest struct {
	Method  string
	Path    string
	Query   map[string][]string
	IfMatch string
	Body    string
}

// keyMapServer answers every call with the same body and ETag, and records the calls.
func keyMapServer(t *testing.T, response string) (*Client, *[]sentRequest) {
	t.Helper()
	var requests []sentRequest
	server, c := setupTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body := new(strings.Builder)
		if r.Body != nil {
			buffer := make([]byte, 4096)
			for {
				n, err := r.Body.Read(buffer)
				body.Write(buffer[:n])
				if err != nil {
					break
				}
			}
		}
		requests = append(requests, sentRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), IfMatch: r.Header.Get("If-Match"), Body: body.String()})
		w.Header().Set("ETag", nextETag)
		_, _ = w.Write([]byte(response))
	})
	t.Cleanup(server.Close)
	return c, &requests
}

func TestKeyMapCallsGoToEachCredentialsPath(t *testing.T) {
	for credential, path := range keyMapCredentials {
		t.Run(credential, func(t *testing.T) {
			c, requests := keyMapServer(t, `{"keys":[{"name":"mainKey","maskedValue":"**ab"}]}`)
			ctx := context.Background()
			if _, err := c.GetKeyMap(ctx, credential, keyMapID); err != nil {
				t.Fatal(err)
			}
			if _, err := c.PatchKeyMap(ctx, credential, keyMapID, keyMapETag, map[string]string{"mainKey": "v1", "extra": "v2"}); err != nil {
				t.Fatal(err)
			}
			if _, err := c.PostKeyMap(ctx, credential, keyMapID, keyMapETag, []string{"agents", "staging"}); err != nil {
				t.Fatal(err)
			}
			if _, err := c.DeleteKeyMap(ctx, credential, keyMapID, keyMapETag, []string{"old", "older"}, false); err != nil {
				t.Fatal(err)
			}
			if _, err := c.DeleteKeyMap(ctx, credential, keyMapID, keyMapETag, nil, true); err != nil {
				t.Fatal(err)
			}
			want := []sentRequest{
				{Method: "GET", Path: path, Query: map[string][]string{}},
				{Method: "PATCH", Path: path, Query: map[string][]string{}, IfMatch: keyMapETag, Body: `{"extra":"v2","mainKey":"v1"}`},
				{Method: "POST", Path: path, Query: map[string][]string{}, IfMatch: keyMapETag, Body: `{"generate":["agents","staging"]}`},
				{Method: "DELETE", Path: path, Query: map[string][]string{"name": {"old", "older"}}, IfMatch: keyMapETag},
				{Method: "DELETE", Path: path, Query: map[string][]string{"deleteAll": {"true"}}, IfMatch: keyMapETag},
			}
			if !reflect.DeepEqual(*requests, want) {
				t.Fatalf("requests = %+v\nwant      %+v", *requests, want)
			}
		})
	}
}

func TestKeyMapResultCarriesNamesGeneratedValuesWarningsAndTag(t *testing.T) {
	c, _ := keyMapServer(t, `{"keys":[{"name":"mainKey","maskedValue":"**ab"},{"name":"agents","maskedValue":"**cd"}],"generated":{"agents":"generated-value"},"warnings":["mirror save failed"]}`)
	got, err := c.PostKeyMap(context.Background(), "newrelic/license-keys", keyMapID, keyMapETag, []string{"agents"})
	if err != nil {
		t.Fatal(err)
	}
	want := &KeyMap{Names: []string{"mainKey", "agents"}, Generated: map[string]string{"agents": "generated-value"}, Warnings: []string{"mirror save failed"}, ETag: nextETag}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestEmptyKeyMapHasNoNames(t *testing.T) {
	c, _ := keyMapServer(t, `{}`)
	got, err := c.GetKeyMap(context.Background(), "newrelic/license-keys", keyMapID)
	if err != nil {
		t.Fatal(err)
	}
	want := &KeyMap{Names: []string{}, ETag: nextETag}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestUnknownKeyMapIsRefusedBeforeSending(t *testing.T) {
	c, requests := keyMapServer(t, `{}`)
	ctx := context.Background()
	_, getErr := c.GetKeyMap(ctx, "sumo/tokens", keyMapID)
	_, patchErr := c.PatchKeyMap(ctx, "sumo/tokens", keyMapID, "", map[string]string{"mainKey": secretValue})
	_, postErr := c.PostKeyMap(ctx, "sumo/tokens", keyMapID, "", []string{"a"})
	_, deleteErr := c.DeleteKeyMap(ctx, "sumo/tokens", keyMapID, "", nil, true)
	for _, err := range []error{getErr, patchErr, postErr, deleteErr} {
		if err == nil || err.Error() != `unknown key map "sumo/tokens"` {
			t.Fatalf("error = %v", err)
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("sent %+v", *requests)
	}
}

func TestKeyMapWriteErrorsKeepTheStatusAndHideTheValues(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusConflict, http.StatusPreconditionFailed} {
		calls := 0
		server, c := setupTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"message":"refused sensitive\"value"}`))
		})
		_, err := c.PatchKeyMap(context.Background(), "newrelic/license-keys", keyMapID, keyMapETag, map[string]string{"mainKey": secretValue})
		server.Close()
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
			t.Fatalf("status %d lost: %v", status, err)
		}
		if strings.Contains(err.Error(), "sensitive") || !strings.Contains(err.Error(), "refused [redacted]") {
			t.Fatalf("error must keep the message and hide the value: %v", err)
		}
		if calls != 1 {
			t.Fatalf("status %d: write sent %d times", status, calls)
		}
	}
}

func TestRedactionHidesALongerValueWhenAnotherIsPartOfIt(t *testing.T) {
	server, c := setupTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"refused abcdef and abc"}`))
	})
	defer server.Close()
	// Map order is random, so repeat until a short value would have been replaced first.
	for range 20 {
		_, err := c.PatchKeyMap(context.Background(), "newrelic/license-keys", keyMapID, keyMapETag, map[string]string{"mainKey": "abc", "other": "abcdef"})
		if err == nil || strings.Contains(err.Error(), "def") || !strings.Contains(err.Error(), "refused [redacted] and [redacted]") {
			t.Fatalf("both values must be hidden whole: %v", err)
		}
	}
}

func TestKeyMapWritesAreNotRetriedAndReadsAre(t *testing.T) {
	calls := map[string]int{}
	server, c := setupTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls[r.Method]++
		if r.Method == http.MethodGet && calls[r.Method] < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"keys":[{"name":"mainKey"}]}`))
	})
	defer server.Close()
	ctx := context.Background()
	if got, err := c.GetKeyMap(ctx, "newrelic/license-keys", keyMapID); err != nil || len(got.Names) != 1 {
		t.Fatalf("read = %+v, %v", got, err)
	}
	_, patchErr := c.PatchKeyMap(ctx, "newrelic/license-keys", keyMapID, keyMapETag, map[string]string{"mainKey": "v"})
	_, postErr := c.PostKeyMap(ctx, "newrelic/license-keys", keyMapID, keyMapETag, []string{"a"})
	_, deleteErr := c.DeleteKeyMap(ctx, "newrelic/license-keys", keyMapID, keyMapETag, []string{"a"}, false)
	for _, err := range []error{patchErr, postErr, deleteErr} {
		if err == nil || !strings.Contains(err.Error(), "may have been applied") {
			t.Fatalf("a failed write should say its outcome is unknown: %v", err)
		}
		if strings.Contains(err.Error(), "import") || !strings.Contains(err.Error(), "apply again") {
			t.Fatalf("a failed key map write should say to apply again, not to import: %v", err)
		}
	}
	want := map[string]int{"GET": 3, "PATCH": 1, "POST": 1, "DELETE": 1}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestTheTagOfACompressedReadIsSentBackAsReturned(t *testing.T) {
	// Jetty's GzipHandler suffixes the ETag of a compressed response with --gzip and strips the suffix from If-Match, so the
	// client returns the tag exactly as it came.
	const compressed = `"tag-1--gzip"`
	var ifMatch string
	server, c := setupTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("ETag", compressed)
		} else {
			ifMatch = r.Header.Get("If-Match")
		}
		_, _ = w.Write([]byte(`{"keys":[{"name":"mainKey"}]}`))
	})
	defer server.Close()
	ctx := context.Background()
	got, err := c.GetKeyMap(ctx, "newrelic/license-keys", keyMapID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.PatchKeyMap(ctx, "newrelic/license-keys", keyMapID, got.ETag, map[string]string{"mainKey": "v"}); err != nil {
		t.Fatal(err)
	}
	if got.ETag != compressed || ifMatch != compressed {
		t.Fatalf("read tag %q, If-Match %q, want %q for both", got.ETag, ifMatch, compressed)
	}
}

func TestKeyMapWritesNeedTheVersionTag(t *testing.T) {
	c, requests := keyMapServer(t, `{}`)
	ctx := context.Background()
	_, patchErr := c.PatchKeyMap(ctx, "newrelic/license-keys", keyMapID, "", map[string]string{"mainKey": "v"})
	_, postErr := c.PostKeyMap(ctx, "newrelic/license-keys", keyMapID, "", []string{"a"})
	_, deleteErr := c.DeleteKeyMap(ctx, "newrelic/license-keys", keyMapID, "", nil, true)
	for _, err := range []error{patchErr, postErr, deleteErr} {
		if !errors.Is(err, errNoTag) {
			t.Fatalf("a write without a tag must be refused: %v", err)
		}
	}
	if len(*requests) != 0 {
		t.Fatalf("sent %+v", *requests)
	}
}

func TestKeyMapBodyIsAJSONObjectOfNamesToValues(t *testing.T) {
	c, requests := keyMapServer(t, `{}`)
	if _, err := c.PatchKeyMap(context.Background(), "otlp/tokens", keyMapID, keyMapETag, map[string]string{"mainKey": "a b", "x": ""}); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte((*requests)[0].Body), &body); err != nil || !reflect.DeepEqual(body, map[string]string{"mainKey": "a b", "x": ""}) {
		t.Fatalf("body = %q, %v", (*requests)[0].Body, err)
	}
}
