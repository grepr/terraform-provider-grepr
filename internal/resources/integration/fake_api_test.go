package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grepr/terraform-provider-grepr/internal/client"
	"github.com/grepr/terraform-provider-grepr/internal/client/generated"
)

// fakeAPI imitates the parts of the Grepr integrations API the resources rely
// on: server defaults, masked secret reads, read-only fields rejected on
// writes, null fields left out of reads, duration canonicalization,
// optimistic versions, and the OTLP token returned only by create.
type fakeAPI struct {
	integrations map[string]*client.Integration
	secrets      map[string]map[string]string // integration ID -> payload field -> value
	headers      map[string]map[string]string // integration ID -> header -> value
	keys         map[string][]fakeKey
	keyMaps      map[string]*fakeKeyMap // route|integration ID -> the credential's map
	keyWrites    []fakeKeyWrite
	sendKeys     map[string]string // integration ID -> send key ID
	nextID       int
	calls        []string
	// failSecret makes writes to this secret endpoint fail.
	failSecret string
	// failKeyCall makes this call (patch, post or delete) on a key map fail.
	failKeyCall string
	// failAfterKeyCall makes this call apply, and then answer 503, as a save that timed out can.
	failAfterKeyCall string
	// keyWarnings are returned by every key map write.
	keyWarnings []string
	// afterKeyGet runs after each read of a key map, to change it as a concurrent client would.
	afterKeyGet func()
	// tokenStatus, when set, is the error status of the token endpoint.
	tokenStatus int
	// staleSecretReads serves secrets the way a replica with an old cache does.
	staleSecretReads bool
}

type fakeKey struct{ id, value, label string }

func newFakeAPI() *fakeAPI {
	return &fakeAPI{integrations: map[string]*client.Integration{}, secrets: map[string]map[string]string{}, headers: map[string]map[string]string{}, keys: map[string][]fakeKey{}, keyMaps: map[string]*fakeKeyMap{}, sendKeys: map[string]string{}}
}

var fakeDefaults = map[string]map[string]any{
	"datadog":           {"filterQuery": "", "additionalTags": []any{}, "validateKeysOnSave": true},
	"splunk":            {"secure": true, "ingestPort": "8088", "restPort": "8089", "webPort": "443", "additionalTags": []any{}, "filterQuery": ""},
	"newrelic":          {"privateLink": false, "dashboardFreshnessWindow": "PT672H"},
	"otlp":              {"outputEncoding": "proto", "attributeHeaders": []any{}},
	"s3-data-warehouse": {"assumeRoleArn": "arn:aws:iam::123456789012:role/grepr", "region": "us-east-1", "prefix": ""},
	"aws":               {"regions": []any{}, "externalId": "grepr-external-id", "greprPrincipalArn": "arn:aws:iam::992382778380:root"},
}

var fakeReadOnly = map[string][]string{
	"datadog":  {"apiKey", "apiKeys", "appKey", "clientToken", "exceptions"},
	"splunk":   {"authToken", "restAuthToken", "exceptions"},
	"newrelic": {"licenseKey", "apiKey", "exceptions"},
	"sumo":     {"endpoint"},
	"otlp":     {"token", "plainTextToken", "secretHeaders"},
}

// fakeSecretFields maps secret endpoints to the payload field that masks them.
var fakeSecretFields = map[string]string{"api-key": "apiKey", "app-key": "appKey", "auth-token": "authToken", "rest-auth-token": "restAuthToken", "license-key": "licenseKey", "endpoint": "endpoint"}

func mask(value string) string {
	shown := min(2, len(value)/4)
	return "**********" + value[len(value)-shown:]
}

func badRequest(message string) error {
	return &client.APIError{StatusCode: http.StatusBadRequest, Message: message}
}

func (a *fakeAPI) store(route string, payload map[string]any) (map[string]any, error) {
	for _, field := range fakeReadOnly[route] {
		if _, present := payload[field]; present {
			return nil, badRequest("payload." + field + " must be null")
		}
	}
	stored := maps.Clone(payload)
	for k, v := range fakeDefaults[route] {
		if stored[k] == nil {
			stored[k] = v
		}
	}
	// The server leaves null fields out of its responses.
	for k, v := range stored {
		if v == nil {
			delete(stored, k)
		}
	}
	if encoding, ok := stored["outputEncoding"].(string); ok {
		stored["outputEncoding"] = strings.ToLower(encoding)
	}
	// The server stores durations in its own form, such as P1D as PT24H.
	if window, ok := stored["dashboardFreshnessWindow"].(string); ok {
		if days, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(window, "P"), "D")); err == nil {
			stored["dashboardFreshnessWindow"] = fmt.Sprintf("PT%dH", days*24)
		}
	}
	// Simulate JSON round-tripping so values have the types the client decodes:
	// numbers stay exact, as the server and client keep them.
	raw, _ := json.Marshal(stored)
	var decoded map[string]any
	_ = decodeJSON(raw, &decoded)
	return decoded, nil
}

func (a *fakeAPI) CreateIntegration(_ context.Context, route string, body client.IntegrationWrite) (*client.Integration, error) {
	a.calls = append(a.calls, "create")
	payload, err := a.store(route, body.Payload)
	if err != nil {
		return nil, err
	}
	a.nextID++
	id := fmt.Sprintf("id-%d", a.nextID)
	createdAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a.integrations[id] = &client.Integration{Id: id, Name: body.Name, Type: generated.ReadDataWarehouseType(body.Type), Version: 1, Payload: payload, TeamIds: body.TeamIds, OrganizationId: "org", CreatedAt: &createdAt, UpdatedAt: &createdAt}
	created := *a.integrations[id]
	created.Payload = maps.Clone(payload)
	if route == "otlp" {
		a.seedKey("otlp/tokens", id, "mainKey", "generated-token")
		created.Payload["plainTextToken"] = "generated-token"
	}
	return &created, nil
}

func (a *fakeAPI) GetIntegration(_ context.Context, _ string, id string) (*client.Integration, error) {
	a.calls = append(a.calls, "read")
	stored, ok := a.integrations[id]
	if !ok {
		return nil, &client.APIError{StatusCode: http.StatusNotFound, Message: "Not Found"}
	}
	read := *stored
	read.Payload = maps.Clone(stored.Payload)
	for field, value := range a.secrets[id] {
		if a.staleSecretReads {
			value = "stale-value"
		}
		if field != "token" {
			read.Payload[field] = mask(value)
		}
	}
	if headers := a.headers[id]; len(headers) > 0 {
		masked := map[string]any{}
		for name, value := range headers {
			masked[name] = map[string]any{"secret": mask(value)}
		}
		read.Payload["secretHeaders"] = masked
	}
	if keys := a.keys[id]; len(keys) > 0 {
		views := []any{}
		for _, key := range keys {
			send := key.id == a.sendKeys[id]
			view := map[string]any{"keyId": key.id, "maskedValue": mask(key.value), "sendKey": send}
			if key.label != "" {
				view["label"] = key.label
			}
			if send {
				read.Payload["apiKey"] = mask(key.value)
			}
			views = append(views, view)
		}
		read.Payload["apiKeys"] = views
	}
	return &read, nil
}

func (a *fakeAPI) UpdateIntegration(_ context.Context, route, id string, body client.IntegrationWrite) (*client.Integration, error) {
	a.calls = append(a.calls, "update")
	stored := a.integrations[id]
	if body.Version != stored.Version+1 {
		return nil, &client.APIError{StatusCode: http.StatusConflict, Message: "Integration was modified or deleted concurrently."}
	}
	if route == "s3-data-warehouse" && body.Payload["bucketName"] != stored.Payload["bucketName"] {
		return nil, badRequest("payload.bucketName cannot be updated")
	}
	if route == "aws" && body.Payload["accountId"] != stored.Payload["accountId"] {
		return nil, badRequest("payload.accountId cannot be updated")
	}
	payload, err := a.store(route, body.Payload)
	if err != nil {
		return nil, err
	}
	stored.Name, stored.Payload, stored.TeamIds, stored.Version = body.Name, payload, body.TeamIds, body.Version
	updated := *stored
	return &updated, nil
}

func (a *fakeAPI) DeleteIntegration(_ context.Context, _ string, id string) error {
	a.calls = append(a.calls, "delete")
	delete(a.integrations, id)
	return nil
}

func (a *fakeAPI) SetIntegrationSecret(_ context.Context, route string, id, endpoint, value string) error {
	a.calls = append(a.calls, endpoint)
	if endpoint == a.failSecret {
		return badRequest("rejected")
	}
	if keyMap, ok := fakeSingleKeyMaps[route+"/"+endpoint]; ok {
		a.saveMainKey(keyMap, id, value)
	}
	if a.secrets[id] == nil {
		a.secrets[id] = map[string]string{}
	}
	a.secrets[id][fakeSecretFields[endpoint]] = value
	a.integrations[id].Version++
	return nil
}

func (a *fakeAPI) SetSecretHeader(_ context.Context, id, name, value string) error {
	a.calls = append(a.calls, "set-header:"+name)
	if a.headers[id] == nil {
		a.headers[id] = map[string]string{}
	}
	a.headers[id][name] = value
	return nil
}

func (a *fakeAPI) DeleteSecretHeader(_ context.Context, id, name string) error {
	a.calls = append(a.calls, "delete-header:"+name)
	delete(a.headers[id], name)
	return nil
}

func (a *fakeAPI) GetIngestionToken(_ context.Context, id string) (string, error) {
	a.calls = append(a.calls, "token")
	if a.tokenStatus != 0 {
		return "", &client.APIError{StatusCode: a.tokenStatus, Message: "Forbidden"}
	}
	return a.keyMap("otlp/tokens", id).values["mainKey"], nil
}

// SetDatadogAPIKeys replaces the key set, keeping request order.
func (a *fakeAPI) SetDatadogAPIKeys(ctx context.Context, id string, request generated.SetApiKeysRequest) (*client.Integration, error) {
	a.calls = append(a.calls, "api-keys")
	existing := map[string]fakeKey{}
	for _, key := range a.keys[id] {
		existing[key.id] = key
	}
	var keys []fakeKey
	sendKey := ""
	for _, request := range request.Keys {
		key := fakeKey{}
		if request.KeyId != nil {
			key.id = *request.KeyId
		}
		if key.id == "" {
			a.nextID++
			key.id = fmt.Sprintf("key-%d", a.nextID)
		} else if _, ok := existing[key.id]; !ok {
			return nil, &client.APIError{StatusCode: http.StatusNotFound, Message: "API keys not found: [" + key.id + "]"}
		} else {
			key.value = existing[key.id].value
		}
		if request.Value != nil {
			key.value = *request.Value
		}
		if request.Label != nil {
			key.label = *request.Label
		}
		if request.SendKey != nil && *request.SendKey && sendKey == "" {
			sendKey = key.id
		}
		keys = append(keys, key)
	}
	if sendKey == "" {
		sendKey = keys[0].id
	}
	a.keys[id], a.sendKeys[id] = keys, sendKey
	a.saveKeyMapOfAPIKeys(id, keys, sendKey)
	a.integrations[id].Version++
	return a.GetIntegration(ctx, "datadog", id)
}

func (a *fakeAPI) called(name string) int {
	count := 0
	for _, call := range a.calls {
		if call == name || strings.HasPrefix(call, name+":") {
			count++
		}
	}
	return count
}

// fakeKeyMap is one credential's key map: names in stored order, with their values.
type fakeKeyMap struct {
	names   []string
	values  map[string]string
	version int
}

// fakeKeyWrite is one write to a key map, as the fake saw it.
type fakeKeyWrite struct {
	Call     string
	Route    string
	IfMatch  string
	Set      map[string]string
	Generate []string
	Remove   []string
	All      bool
}

// fakeKeyLimit is the most keys a fake map holds, as the server's per-map limit.
const fakeKeyLimit = 10

func (a *fakeAPI) keyMap(route, id string) *fakeKeyMap {
	key := route + "|" + id
	if a.keyMaps[key] == nil {
		a.keyMaps[key] = &fakeKeyMap{values: map[string]string{}}
	}
	return a.keyMaps[key]
}

func (m *fakeKeyMap) etag() string { return fmt.Sprintf("\"v%d\"", m.version) }

func (m *fakeKeyMap) result() *client.KeyMap {
	return &client.KeyMap{Names: append([]string{}, m.names...), ETag: m.etag()}
}

// seedKey adds a key as if it were saved outside Terraform.
func (a *fakeAPI) seedKey(route, id, name, value string) {
	m := a.keyMap(route, id)
	if _, ok := m.values[name]; !ok {
		m.names = append(m.names, name)
	}
	m.values[name] = value
	m.version++
}

// keyNames are a credential's names, sorted.
func (a *fakeAPI) keyNames(route, id string) []string {
	return sortedKeys(a.keyMap(route, id).values)
}

var fakeKeyName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// fakeValidName is KeyMapRules.requireValidName: a name's form, and no new name starting with previous.
func fakeValidName(m *fakeKeyMap, name string) error {
	if !fakeKeyName.MatchString(name) {
		return badRequest("Key names are 1 to 64 letters, digits, '.', '_' or '-': " + name)
	}
	if _, ok := m.values[name]; !ok && strings.HasPrefix(name, "previous") {
		return badRequest("Names starting with 'previous' are reserved: " + name)
	}
	return nil
}

// fakeKeyEdit applies one write under the server's rules, after checking the
// If-Match tag against the map's current one. A refused write changes nothing.
func (a *fakeAPI) fakeKeyEdit(write fakeKeyWrite, id string, edit func(m *fakeKeyMap) error) (*client.KeyMap, error) {
	a.calls = append(a.calls, "keys-"+write.Call+":"+write.Route)
	a.keyWrites = append(a.keyWrites, write)
	if a.failKeyCall == write.Call {
		return nil, badRequest("refused")
	}
	stored := a.keyMap(write.Route, id)
	if write.IfMatch != stored.etag() {
		return nil, &client.APIError{StatusCode: http.StatusPreconditionFailed, Message: "The keys changed since the version in If-Match; read them again."}
	}
	m := &fakeKeyMap{names: slices.Clone(stored.names), values: maps.Clone(stored.values), version: stored.version}
	if err := edit(m); err != nil {
		return nil, err
	}
	if len(m.names) > 0 && m.values["mainKey"] == "" {
		return nil, badRequest("The map must have mainKey: set it first.")
	}
	// The limit counts every key but previousMainKey, and only a write that adds a name is checked.
	counted := len(m.names)
	if _, ok := m.values["previousMainKey"]; ok {
		counted--
	}
	if counted > fakeKeyLimit && len(m.names) > len(stored.names) {
		return nil, &client.APIError{StatusCode: http.StatusConflict, Message: fmt.Sprintf("An integration's key map is limited to %d keys.", fakeKeyLimit)}
	}
	// A write that changes nothing keeps the tag it was sent.
	if !slices.Equal(m.names, stored.names) || !maps.Equal(m.values, stored.values) {
		m.version++
	}
	a.keyMaps[write.Route+"|"+id] = m
	// The first write of Datadog's mainKey points the integration's sendKeyId at its entry, and bumps its version.
	if _, hadMainKey := stored.values["mainKey"]; write.Route == "datadog/api-key-map" && !hadMainKey {
		a.integrations[id].Version++
	}
	if a.failAfterKeyCall == write.Call {
		return nil, &client.APIError{StatusCode: http.StatusServiceUnavailable, Message: "Service Unavailable"}
	}
	result := m.result()
	result.Warnings = a.keyWarnings
	return result, nil
}

func (a *fakeAPI) GetKeyMap(_ context.Context, route, id string) (*client.KeyMap, error) {
	a.calls = append(a.calls, "keys-get:"+route)
	result := a.keyMap(route, id).result()
	if a.afterKeyGet != nil {
		a.afterKeyGet()
	}
	return result, nil
}

func (a *fakeAPI) PatchKeyMap(_ context.Context, route, id, etag string, keys map[string]string) (*client.KeyMap, error) {
	return a.fakeKeyEdit(fakeKeyWrite{Call: "patch", Route: route, IfMatch: etag, Set: maps.Clone(keys)}, id, func(m *fakeKeyMap) error {
		for _, name := range sortedKeys(keys) {
			if err := fakeValidName(m, name); err != nil {
				return err
			}
			if value := keys[name]; strings.TrimSpace(value) == "" || strings.HasPrefix(value, "{") {
				return badRequest("Each key needs a value, which can't start with '{'.")
			}
			if previous, ok := m.values[name]; !ok {
				m.names = append(m.names, name)
			} else if name == "previousMainKey" && keys[name] != previous {
				return badRequest("previousMainKey can only be kept at its stored value or removed.")
			}
			m.values[name] = keys[name]
		}
		return nil
	})
}

func (a *fakeAPI) PostKeyMap(_ context.Context, route, id, etag string, generate []string) (*client.KeyMap, error) {
	var generated map[string]string
	result, err := a.fakeKeyEdit(fakeKeyWrite{Call: "post", Route: route, IfMatch: etag, Generate: slices.Clone(generate)}, id, func(m *fakeKeyMap) error {
		generated = map[string]string{}
		for _, name := range generate {
			if err := fakeValidName(m, name); err != nil {
				return err
			}
			if _, ok := m.values[name]; ok {
				return badRequest("generate takes only new names, and " + name + " exists.")
			}
			a.nextID++
			generated[name] = fmt.Sprintf("generated-%d", a.nextID)
			m.names = append(m.names, name)
			m.values[name] = generated[name]
		}
		return nil
	})
	if result != nil {
		result.Generated = generated
	}
	return result, err
}

func (a *fakeAPI) DeleteKeyMap(_ context.Context, route, id, etag string, names []string, all bool) (*client.KeyMap, error) {
	return a.fakeKeyEdit(fakeKeyWrite{Call: "delete", Route: route, IfMatch: etag, Remove: slices.Clone(names), All: all}, id, func(m *fakeKeyMap) error {
		if (len(names) > 0) == all {
			return badRequest("Name the keys to delete, or pass deleteAll=true; not both.")
		}
		remove := names
		if all {
			remove = nil
			for _, name := range m.names {
				if name != "mainKey" || route == "datadog/client-tokens" {
					remove = append(remove, name)
				}
			}
		}
		for _, name := range remove {
			if _, ok := m.values[name]; !ok {
				return &client.APIError{StatusCode: http.StatusNotFound, Message: "Keys not found: [" + name + "]"}
			}
			if name == "mainKey" && !all {
				return badRequest("mainKey can't be deleted.")
			}
			delete(m.values, name)
			m.names = slices.DeleteFunc(m.names, func(n string) bool { return n == name })
		}
		return nil
	})
}

// fakeSingleKeyMaps are the key maps the deprecated single-key saves write.
var fakeSingleKeyMaps = map[string]string{
	"newrelic/license-key": "newrelic/license-keys",
	"splunk/auth-token":    "splunk/auth-tokens",
	"sumo/endpoint":        "sumo/endpoints",
	"datadog/api-key":      "datadog/api-key-map",
}

// saveMainKey is a deprecated single-key save, as KeyMapEdit.saveMainKey makes
// it: the value becomes mainKey and the old one previousMainKey, and saving the
// same value again drops previousMainKey.
func (a *fakeAPI) saveMainKey(route, id, value string) {
	old, had := a.keyMap(route, id).values["mainKey"]
	if had && old == value {
		m := a.keyMap(route, id)
		delete(m.values, "previousMainKey")
		m.names = slices.DeleteFunc(m.names, func(name string) bool { return name == "previousMainKey" })
		m.version++
		return
	}
	a.seedKey(route, id, "mainKey", value)
	if had {
		a.seedKey(route, id, "previousMainKey", old)
	}
}

// saveKeyMapOfAPIKeys is what the array endpoint writes into the key map: the
// send key is mainKey, and each other key is named by its label, or by its key
// id when the label is missing, reserved, shared or invalid (LegacyKeyNames).
func (a *fakeAPI) saveKeyMapOfAPIKeys(id string, keys []fakeKey, sendKey string) {
	m := a.keyMap("datadog/api-key-map", id)
	m.names, m.values = nil, map[string]string{}
	used := map[string]bool{"mainKey": true}
	for _, key := range keys {
		name := "mainKey"
		if key.id != sendKey {
			name = key.id
			if fakeKeyName.MatchString(key.label) && !strings.HasPrefix(key.label, "previous") && !used[key.label] {
				name = key.label
			}
			used[name] = true
		}
		m.names = append(m.names, name)
		m.values[name] = key.value
	}
	slices.SortStableFunc(m.names, func(x, y string) int {
		switch {
		case x == "mainKey" && y != "mainKey":
			return -1
		case y == "mainKey" && x != "mainKey":
			return 1
		}
		return 0
	})
	m.version++
}
