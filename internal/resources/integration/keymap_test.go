package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/grepr/terraform-provider-grepr/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const (
	licenseKeys = "newrelic/license-keys"
	otlpTokens_ = "otlp/tokens"
	nrAddress   = "grepr_newrelic_integration.test"
)

func TestDiffKeys(t *testing.T) {
	cases := []struct {
		name                          string
		server                        []string
		keys, written                 map[string]string
		generated                     []string
		mainKeyOptional, mainKeyStays bool
		want                          keyChanges
	}{
		{
			name: "first write to an empty map sets every key and generates the rest",
			keys: map[string]string{"mainKey": "a", "lambda": "b"}, generated: []string{"staging", "agents"},
			want: keyChanges{Set: map[string]string{"mainKey": "a", "lambda": "b"}, Generate: []string{"agents", "staging"}},
		},
		{
			name:   "nothing to do when the server holds the names and state the values",
			server: []string{"mainKey", "agents"}, keys: map[string]string{"mainKey": "a"}, written: map[string]string{"mainKey": "a"}, generated: []string{"agents"},
			want: keyChanges{Set: map[string]string{}},
		},
		{
			name:   "a rotated value is set",
			server: []string{"mainKey"}, keys: map[string]string{"mainKey": "b"}, written: map[string]string{"mainKey": "a"},
			want: keyChanges{Set: map[string]string{"mainKey": "b"}},
		},
		{
			name:   "a value state doesn't hold is sent again",
			server: []string{"mainKey"}, keys: map[string]string{"mainKey": "a"},
			want: keyChanges{Set: map[string]string{"mainKey": "a"}},
		},
		{
			name:   "a key the server lost is set again",
			server: []string{"mainKey"}, keys: map[string]string{"mainKey": "a", "lambda": "b"}, written: map[string]string{"mainKey": "a", "lambda": "b"},
			want: keyChanges{Set: map[string]string{"lambda": "b"}},
		},
		{
			name:   "names that aren't configured are removed, sorted",
			server: []string{"mainKey", "zed", "old", "previousMainKey"}, keys: map[string]string{"mainKey": "a"}, written: map[string]string{"mainKey": "a"},
			want: keyChanges{Set: map[string]string{}, Remove: []string{"old", "previousMainKey", "zed"}},
		},
		{
			name:   "a generated name the server holds is adopted, one it lost is generated again",
			server: []string{"mainKey", "adopted"}, keys: map[string]string{"mainKey": "a"}, written: map[string]string{"mainKey": "a"}, generated: []string{"adopted", "lost"},
			want: keyChanges{Set: map[string]string{}, Generate: []string{"lost"}},
		},
		{
			name:   "an optional map with nothing configured is emptied",
			server: []string{"mainKey", "other"}, mainKeyOptional: true,
			want: keyChanges{Set: map[string]string{}, RemoveAll: true},
		},
		{
			name:            "an empty optional map with nothing configured needs nothing",
			mainKeyOptional: true,
			want:            keyChanges{Set: map[string]string{}},
		},
		{
			name:   "a required map is never emptied by the diff",
			server: []string{"mainKey", "other"}, keys: map[string]string{"mainKey": "a"}, written: map[string]string{"mainKey": "a"},
			want: keyChanges{Set: map[string]string{}, Remove: []string{"other"}},
		},
		{
			name:   "a main key the integration made is kept when no attribute names it",
			server: []string{"mainKey", "other"}, keys: map[string]string{"extra": "x"}, mainKeyStays: true,
			want: keyChanges{Set: map[string]string{"extra": "x"}, Remove: []string{"other"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := diffKeys(tc.server, tc.keys, tc.written, tc.generated, tc.mainKeyOptional, tc.mainKeyStays)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("changes = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// reset forgets the calls so far.
func (a *fakeAPI) reset() { a.calls, a.keyWrites = nil, nil }

// keyCalls are the key map calls so far, without the credential.
func (a *fakeAPI) keyCalls() []string {
	var calls []string
	for _, call := range a.calls {
		if name, _, ok := strings.Cut(call, ":"); ok && strings.HasPrefix(name, "keys-") {
			calls = append(calls, strings.TrimPrefix(name, "keys-"))
		}
	}
	return calls
}

func (h *harness) expectKeyCalls(want ...string) {
	h.t.Helper()
	if got := h.api.keyCalls(); !slices.Equal(got, want) {
		h.t.Fatalf("key map calls = %v, want %v", got, want)
	}
}

func (h *harness) expectWrites(want ...fakeKeyWrite) {
	h.t.Helper()
	if !reflect.DeepEqual(h.api.keyWrites, want) {
		h.t.Fatalf("key map writes = %+v\nwant %+v", h.api.keyWrites, want)
	}
}

// attribute reads an attribute of the resource from the state.
func (h *harness) attribute(name string) any {
	h.t.Helper()
	out, code := h.exec("show", "-json")
	if code != 0 {
		h.t.Fatal(out)
	}
	var state struct {
		Values struct {
			RootModule struct {
				Resources []struct {
					Address string         `json:"address"`
					Values  map[string]any `json:"values"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal([]byte(out), &state); err != nil {
		h.t.Fatal(err)
	}
	for _, resource := range state.Values.RootModule.Resources {
		if resource.Address == h.resourceID {
			return resource.Values[name]
		}
	}
	h.t.Fatalf("%s is not in the state", h.resourceID)
	return nil
}

func (h *harness) expectNames(route string, want ...string) {
	h.t.Helper()
	if got := h.api.keyNames(route, h.only()); !slices.Equal(got, want) {
		h.t.Fatalf("%s holds %v, want %v", route, got, want)
	}
}

func (h *harness) planFails(message string) {
	h.t.Helper()
	if out, code := h.exec("plan", "-input=false"); code == 0 || !strings.Contains(out, message) {
		h.t.Fatalf("plan should fail with %q:\n%s", message, out)
	}
}

func nr(extra string) string {
	return "name = \"test\"\nsite = \"newrelic.com\"\n" + extra
}

func TestNewRelicKeyMapLifecycle(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
	h.apply()
	id := h.only()
	// The first write to an empty map carries its tag and sets mainKey; the
	// generated name follows, on the tag the write returned.
	h.expectWrites(
		fakeKeyWrite{Call: "patch", Route: licenseKeys, IfMatch: `"v0"`, Set: map[string]string{"mainKey": "nr-main", "lambda": "nr-lambda"}},
		fakeKeyWrite{Call: "post", Route: licenseKeys, IfMatch: `"v1"`, Generate: []string{"agents"}},
	)
	h.expectKeyCalls("get", "patch", "post")
	h.expectNames(licenseKeys, "agents", "lambda", "mainKey")
	generated := h.api.keyMap(licenseKeys, id).values["agents"]
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": generated}) {
		t.Fatalf("generated_key_values = %v, want agents = %s", got, generated)
	}
	h.api.reset()
	h.noChanges()
	h.expectKeyCalls()

	// Adding a key and rotating mainKey is one write, and leaves the generated key alone.
	h.config(nr(`keys = { mainKey = "nr-main-2", lambda = "nr-lambda", staging = "nr-staging" }
generated_keys = ["agents"]`))
	h.apply()
	h.expectWrites(fakeKeyWrite{Call: "patch", Route: licenseKeys, IfMatch: `"v2"`, Set: map[string]string{"mainKey": "nr-main-2", "staging": "nr-staging"}})
	h.expectNames(licenseKeys, "agents", "lambda", "mainKey", "staging")
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": generated}) {
		t.Fatalf("a write that generated nothing changed generated_key_values: %v", got)
	}
	h.noChanges()

	// Dropping names removes them, last, in one write.
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main-2", staging = "nr-staging" }`))
	h.apply()
	h.expectWrites(fakeKeyWrite{Call: "delete", Route: licenseKeys, IfMatch: `"v3"`, Remove: []string{"agents", "lambda"}})
	h.expectNames(licenseKeys, "mainKey", "staging")
	if got := h.attribute("generated_key_values"); got != nil {
		t.Fatalf("generated_key_values = %v after the generated name went", got)
	}
	h.noChanges()
	h.destroy()
}

func TestKeyMapWritesWhatTerraformDoesNotHoldWithAWarning(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	id := h.only()
	// A key added outside Terraform is removed with the next write, and the
	// apply says so.
	h.api.seedKey(licenseKeys, id, "outside", "added-elsewhere")
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	out, code := h.exec("apply", "-auto-approve", "-input=false")
	if code != 0 || !strings.Contains(out, "Removed license keys that Terraform did not manage") || !strings.Contains(out, "outside") {
		t.Fatalf("apply should warn that it removed outside (exit %d):\n%s", code, out)
	}
	h.expectNames(licenseKeys, "lambda", "mainKey")
	// A name Terraform did hold, removed from the configuration, is not a surprise.
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	out, _ = h.exec("apply", "-auto-approve", "-input=false")
	if strings.Contains(out, "did not manage") {
		t.Fatalf("no warning for a key Terraform held:\n%s", out)
	}
	h.destroy()
}

func TestKeyMapDriftIsCorrectedWithTheNextChangeToTheKeys(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
	h.apply()
	id := h.only()
	first := h.api.keyMap(licenseKeys, id).values["agents"]
	// Refresh doesn't read the keys, since the store can answer an older version
	// just after a save: drift shows only when the keys change.
	m := h.api.keyMap(licenseKeys, id)
	delete(m.values, "lambda")
	delete(m.values, "agents")
	m.names = []string{"mainKey"}
	m.version++
	h.api.reset()
	h.noChanges()
	h.expectKeyCalls()
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda", extra = "nr-extra" }
generated_keys = ["agents", "second"]`))
	h.apply()
	h.expectNames(licenseKeys, "agents", "extra", "lambda", "mainKey", "second")
	values := h.api.keyMap(licenseKeys, id).values
	if values["agents"] == first {
		t.Fatal("a generated name the server lost must be generated again when the generated names change")
	}
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": values["agents"], "second": values["second"]}) {
		t.Fatalf("generated_key_values = %v", got)
	}
	h.noChanges()
	h.destroy()
}

func TestRotatingAKeyLeavesTheGeneratedValuesAsTheyAre(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents"]`))
	h.apply()
	id := h.only()
	generated := h.api.keyMap(licenseKeys, id).values["agents"]
	// The plan keeps the value known, so what reads it isn't planned again.
	h.config(nr(`keys = { mainKey = "nr-main-2" }
generated_keys = ["agents"]`))
	out, _ := h.plan()
	if strings.Contains(out, "generated_key_values") {
		t.Fatalf("a rotation must not plan the generated values:\n%s", out)
	}
	// A generated name the server lost stays lost until the generated names change.
	delete(h.api.keyMap(licenseKeys, id).values, "agents")
	h.api.keyMap(licenseKeys, id).names = slices.DeleteFunc(h.api.keyMap(licenseKeys, id).names, func(name string) bool { return name == "agents" })
	h.api.reset()
	h.apply()
	h.expectKeyCalls("get", "patch")
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": generated}) {
		t.Fatalf("generated_key_values = %v, want the value from the first apply", got)
	}
	h.destroy()
}

func TestChangingAnIntegrationDoesNotTouchItsKeys(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents"]`))
	h.apply()
	id := h.only()
	h.api.seedKey(licenseKeys, id, "added-in-the-ui", "token")
	h.api.keyMap(licenseKeys, id).names = slices.DeleteFunc(h.api.keyMap(licenseKeys, id).names, func(n string) bool { return n == "agents" })
	delete(h.api.keyMap(licenseKeys, id).values, "agents")
	h.api.reset()
	h.config(strings.Replace(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents"]`), "test", "renamed", 1))
	h.apply()
	h.expectKeyCalls()
	h.expectNames(licenseKeys, "added-in-the-ui", "mainKey")
	h.noChanges()
	h.destroy()
}

func TestKeyMapAdoptsGeneratedNamesTheServerHolds(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	h.api.seedKey(licenseKeys, h.only(), "agents", "made-in-the-ui")
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents"]`))
	h.apply()
	h.expectKeyCalls("get")
	if got := h.attribute("generated_key_values"); got != nil {
		t.Fatalf("an adopted key has no value to show: %v", got)
	}
	h.expectNames(licenseKeys, "agents", "mainKey")
	h.noChanges()
	h.destroy()
}

func TestKeyNamesShowTheNamesAPlanAddsAndRemoves(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	h.apply()
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"lambda", "mainKey"}) {
		t.Fatalf("key_names = %v, want [lambda mainKey]", got)
	}

	h.config(nr(`keys = { mainKey = "nr-main", staging = "nr-staging" }`))
	out, changed := h.plan()
	if !changed || !strings.Contains(out, `- "lambda"`) || !strings.Contains(out, `+ "staging"`) {
		t.Fatalf("the plan should remove lambda and add staging:\n%s", out)
	}
	for _, value := range []string{"nr-main", "nr-lambda", "nr-staging"} {
		if strings.Contains(out, value) {
			t.Fatalf("the plan printed the value %q:\n%s", value, out)
		}
	}
	h.apply()
	h.noChanges()

	// A change to a value alone changes no name.
	h.config(nr(`keys = { mainKey = "nr-main-2", staging = "nr-staging" }`))
	if out, changed := h.plan(); !changed || strings.Contains(out, "key_names") {
		t.Fatalf("the plan should change keys and not key_names:\n%s", out)
	}
	h.apply()
	h.noChanges()
	h.destroy()
}

func TestKeyNamesOfKeysKnownOnlyAfterTheApply(t *testing.T) {
	h := newHarness(t, nrAddress)
	// keys comes from a resource the same apply creates, so the whole map is unknown.
	h.config(nr(`keys = terraform_data.keys.output
}
resource "terraform_data" "keys" {
  input = { mainKey = "nr-main" }`))
	out, _ := h.plan()
	if !regexp.MustCompile(`key_names += \(known after apply\)`).MatchString(out) {
		t.Fatalf("the plan should leave key_names unknown:\n%s", out)
	}
	h.apply()
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"mainKey"}) {
		t.Fatalf("key_names = %v, want [mainKey]", got)
	}
	h.noChanges()

	// Only a value is unknown, so the plan knows the names.
	h.config(nr(`keys = { mainKey = "nr-main", lambda = terraform_data.lambda.output }
}
resource "terraform_data" "lambda" {
  input = "nr-lambda"`))
	if out, _ := h.plan(); !strings.Contains(out, `+ "lambda"`) {
		t.Fatalf("the plan should add lambda:\n%s", out)
	}
	h.apply()
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"lambda", "mainKey"}) {
		t.Fatalf("key_names = %v, want [lambda mainKey]", got)
	}
	h.noChanges()
	h.destroy()
}

func TestDatadogKeyNamesFollowEachCredential(t *testing.T) {
	h := newHarness(t, "grepr_datadog_integration.test")
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "dd-main", lambda = "dd-lambda" }
generated_keys = ["agents"]
client_token_keys = { mainKey = "client-main", browser = "client-browser" }
generated_client_token_keys = ["web"]`)
	h.apply()
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"lambda", "mainKey"}) {
		t.Fatalf("key_names = %v, want [lambda mainKey]", got)
	}
	if got := h.attribute("client_token_key_names"); !reflect.DeepEqual(got, []any{"browser", "mainKey"}) {
		t.Fatalf("client_token_key_names = %v, want [browser mainKey]", got)
	}
	h.noChanges()
	h.destroy()
}

func TestStateWithoutKeyNamesPlansNoChange(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	// State written by a provider without key_names, such as 1.4.0, plans no
	// change: without a refresh it keeps the missing names, and a refresh fills them.
	h.removeFromState("key_names")
	if out, code := h.exec("plan", "-refresh=false", "-detailed-exitcode", "-input=false"); code != 0 {
		t.Fatalf("expected an empty plan without a refresh:\n%s", out)
	}
	h.noChanges()
	if out, code := h.exec("apply", "-refresh-only", "-auto-approve", "-input=false"); code != 0 {
		t.Fatalf("refresh failed:\n%s", out)
	}
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"mainKey"}) {
		t.Fatalf("key_names = %v after a refresh, want [mainKey]", got)
	}
	h.destroy()
}

func TestKeyNamesArePlannedWhenStateHoldsNoKeys(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`license_key = "nr-main"`))
	h.apply()
	// Moving from the single-key attribute to keys is the plan whose names matter most.
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	if out, _ := h.plan(); !strings.Contains(out, `+ "mainKey"`) {
		t.Fatalf("the plan should add mainKey:\n%s", out)
	}
	h.apply()
	h.noChanges()
	h.destroy()
}

func TestStateWithoutKeyNamesAppliesKeysKnownOnlyAtTheApply(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	h.removeFromState("key_names")
	// The plan can't know mainKey's value, so it plans a change; the apply's own
	// plan finds the value unchanged and keeps state's missing names.
	h.config(nr(`keys = { mainKey = terraform_data.key.output }
}
resource "terraform_data" "key" {
  input = "nr-main"`))
	if out, code := h.exec("apply", "-refresh=false", "-auto-approve", "-input=false"); code != 0 {
		t.Fatalf("apply failed:\n%s", out)
	}
	h.noChanges()
	h.destroy()
}

func TestKeyNamesAfterAFailedWriteAreTheNamesWritten(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()

	h.api.failKeyCall = "patch"
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	h.applyFails("refused")
	if got := h.attribute("key_names"); !reflect.DeepEqual(got, []any{"mainKey"}) {
		t.Fatalf("key_names = %v after a refused write, want [mainKey]", got)
	}

	h.api.failKeyCall = ""
	h.apply()
	h.noChanges()
	h.destroy()
}

// removeFromState deletes an attribute from every resource in the state file.
func (h *harness) removeFromState(attribute string) {
	h.t.Helper()
	file := filepath.Join(h.dir, "terraform.tfstate")
	raw, err := os.ReadFile(file)
	if err != nil {
		h.t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		h.t.Fatal(err)
	}
	for _, entry := range state["resources"].([]any) {
		for _, instance := range entry.(map[string]any)["instances"].([]any) {
			delete(instance.(map[string]any)["attributes"].(map[string]any), attribute)
		}
	}
	if raw, err = json.Marshal(state); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func TestKeyMapFailuresLeaveTheChangesToApplyAgain(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	id := h.only()

	// A refused write of mainKey changes nothing, and the next apply sends it again.
	h.api.failKeyCall = "patch"
	h.config(nr(`keys = { mainKey = "nr-main-2" }`))
	h.applyFails("refused")
	if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "nr-main" {
		t.Fatalf("mainKey = %q after a refused write", got)
	}
	h.api.failKeyCall = ""
	h.apply()
	h.noChanges()

	// A failed generate leaves state as it was, so the plan still has the
	// changes, and the retry sends the key again (the server ignores an
	// unchanged value) and generates.
	h.api.failKeyCall = "post"
	h.config(nr(`keys = { mainKey = "nr-main-2", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
	h.applyFails("refused")
	h.expectNames(licenseKeys, "lambda", "mainKey")
	if _, changed := h.plan(); !changed {
		t.Fatal("the plan after a failed apply must still have the changes")
	}
	h.api.failKeyCall = ""
	h.api.reset()
	h.apply()
	h.expectKeyCalls("get", "patch", "post")
	h.noChanges()
	h.destroy()
}

func TestGoingBackAfterAFailedApplyUndoesWhatItWrote(t *testing.T) {
	// A rotated key: the PATCH saves the new mainKey, and the removal after it fails.
	t.Run("a rotated key", func(t *testing.T) {
		h := newHarness(t, nrAddress)
		h.config(nr(`keys = { mainKey = "old", lambda = "nr-lambda" }`))
		h.apply()
		id := h.only()
		h.api.failKeyCall = "delete"
		h.config(nr(`keys = { mainKey = "new" }`))
		h.applyFails("refused")
		if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "new" {
			t.Fatalf("mainKey = %q: the write before the failed removal must have saved it", got)
		}
		// Going back to the earlier configuration sends the old key again.
		h.api.failKeyCall = ""
		h.config(nr(`keys = { mainKey = "old", lambda = "nr-lambda" }`))
		if _, changed := h.plan(); !changed {
			t.Fatal("the plan must have the change, since the server holds the new key")
		}
		h.apply()
		if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "old" {
			t.Fatalf("mainKey = %q, want the key the configuration went back to", got)
		}
		h.noChanges()
		h.destroy()
	})
	// A generated name: the POST makes it, and the removal after it fails.
	t.Run("a generated name", func(t *testing.T) {
		h := newHarness(t, nrAddress)
		h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
		h.apply()
		h.api.failKeyCall = "delete"
		h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents", "third"]`))
		h.applyFails("refused")
		h.expectNames(licenseKeys, "agents", "lambda", "mainKey", "third")
		h.api.failKeyCall = ""
		h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
		out, code := h.exec("apply", "-auto-approve", "-input=false")
		if code != 0 || strings.Contains(out, "did not manage") {
			t.Fatalf("going back must apply without a warning about names Terraform generated (exit %d):\n%s", code, out)
		}
		h.expectNames(licenseKeys, "agents", "lambda", "mainKey")
		if values, _ := h.attribute("generated_key_values").(map[string]any); len(values) != 1 || values["agents"] == nil {
			t.Fatalf("generated_key_values = %v", values)
		}
		h.noChanges()
		h.destroy()
	})
}

func TestGoingBackAfterASaveWhoseOutcomeIsUnknownUndoesIt(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "old" }`))
	h.apply()
	id := h.only()
	// The secrets store saves the new key and then answers 503.
	h.api.failAfterKeyCall = "patch"
	h.config(nr(`keys = { mainKey = "new" }`))
	h.applyFails("Service Unavailable")
	if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "new" {
		t.Fatalf("mainKey = %q: the save must have taken effect", got)
	}
	// Going back to the earlier configuration sends the old key again.
	h.api.failAfterKeyCall = ""
	h.config(nr(`keys = { mainKey = "old" }`))
	if _, changed := h.plan(); !changed {
		t.Fatal("the plan must have the change, since the server may hold the new key")
	}
	h.apply()
	if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "old" {
		t.Fatalf("mainKey = %q, want the key the configuration went back to", got)
	}
	h.noChanges()
	h.destroy()
}

func TestGoingBackAfterAFailedSwitchFromTheSingleKeyRestoresIt(t *testing.T) {
	h := rotatedSingleKey(t, "L0", "L")
	id := h.only()
	// The PATCH saves the new mainKey, and removing previousMainKey fails.
	h.api.failKeyCall = "delete"
	h.config(nr(`keys = { mainKey = "N" }`))
	h.applyFails("refused")
	if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "N" {
		t.Fatalf("mainKey = %q: the PATCH before the failed removal must have saved it", got)
	}
	// The single key no longer claims a value the keys' write replaced, so going back sends it.
	h.api.failKeyCall = ""
	h.config(nr(`license_key = "L"`))
	if _, changed := h.plan(); !changed {
		t.Fatal("the plan must have the change, since the server holds the new key")
	}
	h.apply()
	if got := h.api.keyMap(licenseKeys, id).values["mainKey"]; got != "L" {
		t.Fatalf("mainKey = %q, want the key the configuration went back to", got)
	}
	h.noChanges()
	h.destroy()
}

func TestAFailedWriteOfOTLPMainKeyReadsTheTokenAgain(t *testing.T) {
	h := newHarness(t, "grepr_otlp_integration.test")
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { other = "o" }`)
	h.apply()
	id := h.only()
	// The save of the new mainKey takes effect, and the apply fails.
	h.api.failAfterKeyCall = "patch"
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { mainKey = "X", other = "o" }`)
	h.applyFails("Service Unavailable")
	if got := h.api.keyMap(otlpTokens_, id).values["mainKey"]; got != "X" {
		t.Fatalf("mainKey = %q: the save must have taken effect", got)
	}
	// Going back doesn't mention mainKey, so it stays; state shows the token senders must use.
	h.api.failAfterKeyCall = ""
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { other = "o" }`)
	h.apply()
	if got := h.attribute("ingestion_token"); got != "X" {
		t.Fatalf("ingestion_token = %v, want the token the server holds", got)
	}
	h.noChanges()
	h.destroy()
}

func TestAFailedWriteLeavesOTLPsTokenAloneWhenMainKeyIsUnchanged(t *testing.T) {
	h := newHarness(t, "grepr_otlp_integration.test")
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { mainKey = "X" }`)
	h.apply()
	// A later write that doesn't touch mainKey fails: the token is still the one senders use.
	h.api.failKeyCall = "post"
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { mainKey = "X" }
generated_keys = ["agents"]`)
	h.applyFails("refused")
	if got := h.attribute("ingestion_token"); got != "X" {
		t.Fatalf("ingestion_token = %v, want the unchanged token", got)
	}
	h.plan()
	if h.api.called("token") != 0 {
		t.Fatal("the token must not be read again, since mainKey didn't change")
	}
	h.api.failKeyCall = ""
	h.apply()
	h.noChanges()
	h.destroy()
}

func TestGoingBackAfterMovingAGeneratedNameIntoKeysAndFailing(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agent"]`))
	h.apply()
	id := h.only()
	// The name moves to keys with a value of the user's: the PATCH saves it and answers 503.
	h.api.failAfterKeyCall = "patch"
	h.config(nr(`keys = { mainKey = "nr-main", agent = "mine" }`))
	h.applyFails("Service Unavailable")
	if got := h.api.keyMap(licenseKeys, id).values["agent"]; got != "mine" {
		t.Fatalf("agent = %q: the save must have taken effect", got)
	}
	// State no longer claims the generated value, so going back differs, and adopts the name.
	h.api.failAfterKeyCall = ""
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agent"]`))
	if _, changed := h.plan(); !changed {
		t.Fatal("the plan must have the change: the name now holds the user's value")
	}
	h.apply()
	if got := h.attribute("generated_key_values"); got != nil {
		t.Fatalf("generated_key_values = %v: an adopted name has no value to show", got)
	}
	h.noChanges()
	h.destroy()
}

func TestGoingBackAfterAFailedGenerateAndChangingTheKeysInTheSameEdit(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
	h.apply()
	// The generate succeeds and the removal fails, so state records the new name with its value.
	h.api.failKeyCall = "delete"
	h.config(nr(`keys = { mainKey = "nr-main" }
generated_keys = ["agents", "third"]`))
	h.applyFails("refused")
	// The user takes the generated name back out and changes the keys in the same edit.
	h.api.failKeyCall = ""
	h.config(nr(`keys = { mainKey = "nr-main", other = "nr-other" }
generated_keys = ["agents"]`))
	out, code := h.exec("apply", "-auto-approve", "-input=false")
	if code != 0 {
		t.Fatalf("the apply must agree with its plan:\n%s", out)
	}
	if strings.Contains(out, "did not manage") {
		t.Fatalf("names Terraform generated and recorded are not a surprise:\n%s", out)
	}
	h.expectNames(licenseKeys, "agents", "mainKey", "other")
	values, _ := h.attribute("generated_key_values").(map[string]any)
	if len(values) != 1 || values["agents"] == nil {
		t.Fatalf("generated_key_values = %v", values)
	}
	h.noChanges()
	h.destroy()
}

func TestKeyMapStaleTagIsReadAgainOnce(t *testing.T) {
	previous := staleTagWait
	staleTagWait = time.Millisecond
	t.Cleanup(func() { staleTagWait = previous })
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	id := h.only()
	// Someone else saves between Terraform's read and its write: nothing is
	// applied, and Terraform reads again and writes what the keys now need.
	h.api.afterKeyGet = func() {
		h.api.afterKeyGet = nil
		h.api.seedKey(licenseKeys, id, "concurrent", "someone-else")
	}
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	h.apply()
	h.expectKeyCalls("get", "patch", "get", "patch", "delete")
	h.expectNames(licenseKeys, "lambda", "mainKey")
	h.noChanges()
	h.destroy()
}

func TestKeyMapStaleTagThatStaysIsAnErrorAndWritesNothing(t *testing.T) {
	previous := staleTagWait
	staleTagWait = time.Millisecond
	t.Cleanup(func() { staleTagWait = previous })
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	id := h.only()
	h.api.afterKeyGet = func() { h.api.seedKey(licenseKeys, id, "concurrent", "someone-else") }
	h.api.reset()
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	h.applyFails("The keys changed since the version in If-Match")
	h.expectKeyCalls("get", "patch", "get", "patch")
	h.expectNames(licenseKeys, "concurrent", "mainKey")
	h.api.afterKeyGet = nil
	h.apply()
	h.expectNames(licenseKeys, "lambda", "mainKey")
	h.destroy()
}

func TestAStaleTagDuringCreateDoesNotTaintTheIntegration(t *testing.T) {
	previous := staleTagWait
	staleTagWait = time.Millisecond
	t.Cleanup(func() { staleTagWait = previous })
	h := newHarness(t, nrAddress)
	h.api.afterKeyGet = func() {
		h.api.afterKeyGet = nil
		h.api.seedKey(licenseKeys, "id-1", "lagging", "saved-a-moment-ago")
	}
	h.config(nr(`keys = { mainKey = "nr-main" }`))
	h.apply()
	h.expectNames(licenseKeys, "mainKey")
	h.noChanges()
	h.destroy()
}

func TestKeyMapSwapAtTheLimitIsRefusedByTheServer(t *testing.T) {
	h := newHarness(t, nrAddress)
	names := func(last string) string {
		config := "keys = { mainKey = \"v\""
		for i := 1; i < fakeKeyLimit-1; i++ {
			config += ", k" + string(rune('a'+i)) + " = \"v\""
		}
		return nr(config + ", " + last + " = \"v\" }")
	}
	h.config(names("old"))
	h.apply()
	h.config(names("new"))
	h.applyFails("key map is limited to 10 keys")
	if slices.Contains(h.api.keyNames(licenseKeys, h.only()), "new") {
		t.Fatal("the refused write changed the keys")
	}
	// Removing in one apply and adding in the next works.
	h.config(nr(`keys = { mainKey = "v" }`))
	h.apply()
	h.config(names("new"))
	h.apply()
	h.noChanges()
	h.destroy()
}

func TestLegacyConfigurationMakesNoKeyMapCalls(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`license_key = "license"`))
	out, code := h.exec("apply", "-auto-approve", "-input=false")
	if code != 0 {
		t.Fatalf("apply should work (exit %d):\n%s", code, out)
	}
	if h.api.secrets[h.only()]["licenseKey"] != "license" {
		t.Fatal("the deprecated attribute must still write the key")
	}
	h.config(nr(`license_key = "license-2"`))
	h.apply()
	h.noChanges()
	h.destroy()
	h.expectKeyCalls()
}

// rotatedSingleKey is a New Relic integration whose license_key was rotated, which keeps the old key as previousMainKey.
func rotatedSingleKey(t *testing.T, older, current string) *harness {
	t.Helper()
	h := newHarness(t, nrAddress)
	h.config(nr(`license_key = "` + older + `"`))
	h.apply()
	h.config(nr(`license_key = "` + current + `"`))
	h.apply()
	h.expectNames(licenseKeys, "mainKey", "previousMainKey")
	h.api.reset()
	return h
}

func TestSwitchingFromTheSingleKeyWarnsInThePlanAndRemovesThePreviousKey(t *testing.T) {
	h := rotatedSingleKey(t, "license", "license-2")
	h.config(nr(`keys = { mainKey = "license-2" }`))
	out, changed := h.plan()
	if !changed || !strings.Contains(out, "Terraform will manage the license keys") || !strings.Contains(out, "previousMainKey") {
		t.Fatalf("the plan should warn (changed %v):\n%s", changed, out)
	}
	out, _ = h.exec("apply", "-auto-approve", "-input=false")
	if !strings.Contains(out, "Removed license keys that Terraform did not manage") || !strings.Contains(out, "previousMainKey") {
		t.Fatalf("the apply should name what it removed:\n%s", out)
	}
	h.expectNames(licenseKeys, "mainKey")
	h.noChanges()
	h.destroy()
}

func TestASwitchWhoseRemovalFailsIsAppliedAgain(t *testing.T) {
	h := rotatedSingleKey(t, "license", "license-2")
	// The unchanged mainKey is saved, and removing previousMainKey fails.
	h.api.failKeyCall = "delete"
	h.config(nr(`keys = { mainKey = "license-2" }`))
	h.applyFails("refused")
	h.expectNames(licenseKeys, "mainKey", "previousMainKey")
	if _, changed := h.plan(); !changed {
		t.Fatal("the old key is still accepted, so the plan must still have the change")
	}
	h.api.failKeyCall = ""
	h.apply()
	h.expectNames(licenseKeys, "mainKey")
	h.noChanges()
	h.destroy()
}

func TestAFailedRemovalAfterRegeneratingKeepsAConsistentState(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }
generated_keys = ["agents"]`))
	h.apply()
	id := h.only()
	m := h.api.keyMap(licenseKeys, id)
	delete(m.values, "agents")
	m.names = slices.DeleteFunc(m.names, func(name string) bool { return name == "agents" })
	m.version++
	// The generated name is lost and generated again, and the removal after it fails.
	h.api.failKeyCall = "delete"
	h.config(nr(`keys = { mainKey = "nr-main", extra = "nr-extra" }
generated_keys = ["agents", "second"]`))
	h.applyFails("refused")
	if got := h.attribute("generated_keys"); !reflect.DeepEqual(got, []any{"agents", "second"}) {
		t.Fatalf("generated_keys = %v: the names the POST generated are recorded", got)
	}
	values := h.api.keyMap(licenseKeys, id).values
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": values["agents"], "second": values["second"]}) {
		t.Fatalf("generated_key_values = %v", got)
	}
	h.api.failKeyCall = ""
	h.apply()
	h.expectNames(licenseKeys, "agents", "extra", "mainKey", "second")
	h.noChanges()
	h.destroy()
}

func TestAnImportedIntegrationIsManagedFromItsFirstApply(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "nr-main", lambda = "nr-lambda" }`))
	h.apply()
	h.reimport()
	h.api.reset()
	out, changed := h.plan()
	if !changed || !strings.Contains(out, "Terraform will manage the license keys") {
		t.Fatalf("the plan after an import should warn (changed %v):\n%s", changed, out)
	}
	h.apply()
	// The values are written again, since import can't read them; the server holds them already.
	h.expectWrites(fakeKeyWrite{Call: "patch", Route: licenseKeys, IfMatch: `"v1"`, Set: map[string]string{"mainKey": "nr-main", "lambda": "nr-lambda"}})
	h.noChanges()
	h.destroy()
}

func TestKeyMapValidation(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "a", agents = "b" }
generated_keys = ["agents"]`))
	h.planFails(`"agents" is in ` + "`keys`" + ` and in ` + "`generated_keys`")
	h.config(nr(`keys = { lambda = "b" }`))
	h.planFails("The license keys must include `mainKey` in `keys`")
	h.config(nr(`generated_keys = ["mainKey"]`))
	h.planFails("mainKey can't be generated")
	h.config(nr(`license_key = "a"
keys = { mainKey = "a" }`))
	h.planFails("Invalid Attribute Combination")
	h.config(nr(`license_key = "a"
generated_keys = []`))
	h.planFails("Invalid Attribute Combination")
	if h.api.called("create") != 0 {
		t.Fatal("a refused plan must not create anything")
	}
	// Datadog's deprecated API keys and single key conflict with the new attributes too.
	d := newHarness(t, "grepr_datadog_integration.test")
	d.config(`name = "test"
site = "datadoghq.com"
api_keys = { primary = { value = "p", send_key = true } }
keys = { mainKey = "p" }`)
	d.planFails("Invalid Attribute Combination")
	d.config(`name = "test"
site = "datadoghq.com"
api_key = "p"
generated_keys = ["agents"]`)
	d.planFails("Invalid Attribute Combination")
}

func TestDatadogKeyMapsWriteBeforeTheApplicationKey(t *testing.T) {
	h := newHarness(t, "grepr_datadog_integration.test")
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "dd-main" }
generated_keys = ["agents"]
client_token_keys = { mainKey = "client-main" }
generated_client_token_keys = ["browser"]
app_key = "app-secret"`)
	h.apply()
	id := h.only()
	var order []string
	for _, call := range h.api.calls {
		if call != "read" {
			order = append(order, call)
		}
	}
	want := []string{"create", "keys-get:datadog/api-key-map", "keys-patch:datadog/api-key-map", "keys-post:datadog/api-key-map", "keys-get:datadog/client-tokens", "keys-patch:datadog/client-tokens", "keys-post:datadog/client-tokens", "app-key"}
	if !slices.Equal(order, want) {
		t.Fatalf("calls = %v\nwant    %v", order, want)
	}
	h.expectNames("datadog/api-key-map", "agents", "mainKey")
	h.expectNames("datadog/client-tokens", "browser", "mainKey")
	apiValue := h.api.keyMap("datadog/api-key-map", id).values["agents"]
	tokenValue := h.api.keyMap("datadog/client-tokens", id).values["browser"]
	if got := h.attribute("generated_key_values"); !reflect.DeepEqual(got, map[string]any{"agents": apiValue}) {
		t.Fatalf("generated_key_values = %v", got)
	}
	if got := h.attribute("generated_client_token_key_values"); !reflect.DeepEqual(got, map[string]any{"browser": tokenValue}) {
		t.Fatalf("generated_client_token_key_values = %v", got)
	}
	h.noChanges()

	// An optional map with nothing configured is emptied, mainKey too.
	h.api.reset()
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "dd-main" }
generated_keys = ["agents"]
client_token_keys = {}
app_key = "app-secret"`)
	h.apply()
	h.expectWrites(fakeKeyWrite{Call: "delete", Route: "datadog/client-tokens", IfMatch: `"v2"`, All: true})
	h.expectNames("datadog/client-tokens")
	h.noChanges()
	h.destroy()
}

func TestSplunkAndSumoKeyMaps(t *testing.T) {
	splunk := newHarness(t, "grepr_splunk_integration.test")
	splunk.config(`splunk_host = "splunk.example.com"
name = "test"
keys = { mainKey = "hec-1" }
generated_keys = ["agents"]`)
	splunk.apply()
	splunk.expectNames("splunk/auth-tokens", "agents", "mainKey")
	splunk.config(`splunk_host = "splunk.example.com"
name = "test"
keys = { mainKey = "hec-2" }
generated_keys = ["agents"]`)
	splunk.apply()
	splunk.noChanges()
	splunk.destroy()

	sumo := newHarness(t, "grepr_sumo_integration.test")
	sumo.config(`name = "test"
keys = { mainKey = "https://collectors.sumologic.com/receiver/v1/http/one" }`)
	sumo.apply()
	sumo.config(`name = "test"
keys = { mainKey = "https://collectors.sumologic.com/receiver/v1/http/two" }`)
	sumo.apply()
	sumo.expectNames("sumo/endpoints", "mainKey")
	sumo.noChanges()
	sumo.destroy()
}

func TestOTLPMainKeyIsKeptOrGiven(t *testing.T) {
	h := newHarness(t, "grepr_otlp_integration.test")
	// The integration makes mainKey, and its token stays as the create response gave it.
	h.config(`name = "test"
endpoint = "https://collector.example.com"
generated_keys = ["agents"]`)
	h.apply()
	id := h.only()
	h.expectWrites(fakeKeyWrite{Call: "post", Route: otlpTokens_, IfMatch: `"v1"`, Generate: []string{"agents"}})
	if h.api.called("token") != 0 {
		t.Fatal("the token must come from the create response")
	}
	h.expectNames(otlpTokens_, "agents", "mainKey")
	if got := h.attribute("ingestion_token"); got != "generated-token" {
		t.Fatalf("ingestion_token = %v", got)
	}
	h.noChanges()

	// Giving mainKey replaces the token, and ingestion_token follows it.
	h.api.reset()
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { mainKey = "my-token" }
generated_keys = ["agents"]`)
	h.apply()
	h.expectWrites(fakeKeyWrite{Call: "patch", Route: otlpTokens_, IfMatch: `"v2"`, Set: map[string]string{"mainKey": "my-token"}})
	if got := h.attribute("ingestion_token"); got != "my-token" {
		t.Fatalf("ingestion_token = %v", got)
	}
	h.noChanges()

	// Keys that don't mention mainKey leave it, and it is not removed.
	h.config(`name = "test"
endpoint = "https://collector.example.com"
keys = { other = "other-token" }`)
	h.apply()
	h.expectNames(otlpTokens_, "mainKey", "other")
	h.noChanges()
	if h.api.keyMap(otlpTokens_, id).values["mainKey"] != "my-token" {
		t.Fatal("mainKey was changed")
	}
	if got := h.attribute("ingestion_token"); got != "my-token" {
		t.Fatalf("ingestion_token = %v", got)
	}
	h.destroy()
}

func TestOTLPWithoutKeysIsNotManaged(t *testing.T) {
	h := newHarness(t, "grepr_otlp_integration.test")
	h.config(`name = "test"
endpoint = "https://collector.example.com"`)
	h.apply()
	h.api.seedKey(otlpTokens_, h.only(), "added-in-the-ui", "token")
	h.api.reset()
	h.config(`name = "test"
endpoint = "https://collector.example.com"
output_encoding = "json"`)
	h.apply()
	h.expectKeyCalls()
	h.expectNames(otlpTokens_, "added-in-the-ui", "mainKey")
	h.destroy()
}

func TestMainKeyCannotBeGeneratedByAnyVendor(t *testing.T) {
	h := newHarness(t, "grepr_otlp_integration.test")
	h.config(`name = "test"
endpoint = "https://collector.example.com"
generated_keys = ["mainKey"]`)
	h.planFails("mainKey can't be generated")
}

func TestDatadogMigratesFromAPIKeysByTheNamesTheServerGaveThem(t *testing.T) {
	h := newHarness(t, "grepr_datadog_integration.test")
	h.config(`name = "test"
site = "datadoghq.com"
api_keys = {
  primary = { value = "primary-key", send_key = true }
  backup  = { value = "backup-key", label = "backup" }
  extra   = { value = "extra-key" }
}`)
	h.apply()
	id := h.only()
	// The send key is mainKey, a label names its key, and a key with none is named by its id.
	var extraID string
	for _, key := range h.api.keys[id] {
		if key.value == "extra-key" {
			extraID = key.id
		}
	}
	h.expectNames("datadog/api-key-map", "backup", extraID, "mainKey")

	// Keeping the names keeps every key; changing one removes the old name, with a warning.
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "primary-key", backup = "backup-key", "` + extraID + `" = "extra-key" }`)
	h.apply()
	h.expectNames("datadog/api-key-map", "backup", extraID, "mainKey")
	h.noChanges()
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "primary-key", agents = "backup-key" }`)
	out, _ := h.exec("apply", "-auto-approve", "-input=false")
	h.expectNames("datadog/api-key-map", "agents", "mainKey")
	if strings.Contains(out, "did not manage") {
		t.Fatalf("keys Terraform held are not a surprise:\n%s", out)
	}
	h.destroy()
}

func TestPlanGeneratedValues(t *testing.T) {
	ctx := context.Background()
	var schemaResponse resource.SchemaResponse
	NewNewRelicResource().Schema(ctx, resource.SchemaRequest{}, &schemaResponse)
	objectType := schemaResponse.Schema.Type().TerraformType(ctx).(tftypes.Object)
	setType := tftypes.Set{ElementType: tftypes.String}
	mapType := tftypes.Map{ElementType: tftypes.String}
	names := func(names ...string) tftypes.Value {
		values := []tftypes.Value{}
		for _, name := range names {
			values = append(values, tftypes.NewValue(tftypes.String, name))
		}
		return tftypes.NewValue(setType, values)
	}
	values := func(pairs map[string]string) tftypes.Value {
		elements := map[string]tftypes.Value{}
		for name, value := range pairs {
			elements[name] = tftypes.NewValue(tftypes.String, value)
		}
		return tftypes.NewValue(mapType, elements)
	}
	object := func(generated, generatedValues tftypes.Value) tftypes.Value {
		attributes := map[string]tftypes.Value{}
		for name, attributeType := range objectType.AttributeTypes {
			attributes[name] = tftypes.NewValue(attributeType, nil)
		}
		attributes["generated_keys"], attributes["generated_key_values"] = generated, generatedValues
		return tftypes.NewValue(objectType, attributes)
	}
	unknownSet := tftypes.NewValue(setType, tftypes.UnknownValue)
	unknownMap := tftypes.NewValue(mapType, tftypes.UnknownValue)
	nullSet, nullMap := tftypes.NewValue(setType, nil), tftypes.NewValue(mapType, nil)
	created := tftypes.NewValue(objectType, nil)
	cases := []struct {
		name   string
		plan   tftypes.Value
		state  tftypes.Value
		wanted tftypes.Value
	}{
		{"a create that generates nothing has no values", object(nullSet, unknownMap), created, nullMap},
		{"a create that generates names has values after the apply", object(names("a"), unknownMap), created, unknownMap},
		{"a create whose generated names are unknown has values after the apply", object(unknownSet, unknownMap), created, unknownMap},
		{"unchanged generated names keep the state's values", object(names("a"), unknownMap), object(names("a"), values(map[string]string{"a": "v"})), values(map[string]string{"a": "v"})},
		{"new generated names have values after the apply", object(names("a", "b"), unknownMap), object(names("a"), values(map[string]string{"a": "v"})), unknownMap},
		{"unknown generated names have values after the apply", object(unknownSet, unknownMap), object(names("a"), values(map[string]string{"a": "v"})), unknownMap},
		{"a credential that stops generating has no values", object(nullSet, unknownMap), object(names("a"), values(map[string]string{"a": "v"})), nullMap},
		{"adopted names have no values and keep none", object(names("a"), unknownMap), object(names("a"), nullMap), nullMap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := resource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: schemaResponse.Schema, Raw: tc.plan},
				State: tfsdk.State{Schema: schemaResponse.Schema, Raw: tc.state},
			}
			resp := &resource.ModifyPlanResponse{Plan: req.Plan}
			planGeneratedValues(ctx, []keyCredential{newRelicLicenseKeys}, req, resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			var planned tftypes.Value
			got, err := resp.Plan.Raw.ApplyTerraform5AttributePathStep(tftypes.AttributeName("generated_key_values"))
			if err != nil {
				t.Fatal(err)
			}
			planned = got.(tftypes.Value)
			if !planned.Equal(tc.wanted) {
				t.Fatalf("generated_key_values = %v, want %v", planned, tc.wanted)
			}
		})
	}
}

func TestDatadogUpdateAfterTheKeysWritesTheVersionTheyBumped(t *testing.T) {
	h := newHarness(t, "grepr_datadog_integration.test")
	h.config(`name = "test"
site = "datadoghq.com"
keys = { mainKey = "dd-main" }`)
	h.apply()
	h.noChanges()
	// The first write of mainKey bumped the integration's version. Without a refresh
	// the update uses the version the apply recorded, which must be the new one, or
	// it is refused with 409.
	h.config(`name = "renamed"
site = "datadoghq.com"
keys = { mainKey = "dd-main" }`)
	if out, code := h.exec("apply", "-auto-approve", "-input=false", "-refresh=false"); code != 0 {
		t.Fatalf("an update after the keys' write must use the version it left:\n%s", out)
	}
	h.noChanges()
	h.destroy()
}

func TestANullGeneratedNameIsReportedOnceByItsOwnValidator(t *testing.T) {
	h := newHarness(t, nrAddress)
	h.config(nr(`keys = { mainKey = "a", "" = "b" }
generated_keys = [null]`))
	out, code := h.exec("plan", "-input=false")
	if code == 0 || strings.Contains(out, "is in `keys` and in `generated_keys`") {
		t.Fatalf("a null must not look like a name in both attributes (exit %d):\n%s", code, out)
	}
}

func TestEveryVendorsKeyMapRouteIsInTheClientsTable(t *testing.T) {
	// An unknown route is refused before anything is sent, so the host never matters.
	c := client.NewClient(client.Config{Host: "http://127.0.0.1:1", Auth0Domain: "127.0.0.1:1", ClientID: "route-test"})
	for _, credential := range []keyCredential{newRelicLicenseKeys, splunkTokens, sumoCollectorURLs, otlpTokens, datadogAPIKeys, datadogClientTokens} {
		if _, err := c.GetKeyMap(context.Background(), credential.Route, "id"); err != nil && strings.Contains(err.Error(), "unknown key map") {
			t.Errorf("%s: %v", credential.Route, err)
		}
	}
}

// Terraform prints the source line of an attribute that has a deprecation message, and Sensitive
// does not redact it, so a deprecated secret written as a literal in the configuration would be
// printed in every plan and apply, and end up in the user's CI logs. The single-key attributes
// are deprecated in their descriptions only, for that reason.
func TestADeprecatedSecretWrittenAsALiteralIsNeverPrinted(t *testing.T) {
	const secret = "literal-secret-value"
	cases := []struct{ name, address, config string }{
		{"Datadog api_key", "grepr_datadog_integration.test", "name = \"test\"\nsite = \"datadoghq.com\"\napi_key = \"" + secret + "\""},
		{"Datadog api_keys", "grepr_datadog_integration.test", "name = \"test\"\nsite = \"datadoghq.com\"\napi_keys = { primary = { value = \"" + secret + "\", send_key = true } }"},
		{"New Relic license_key", nrAddress, nr("license_key = \"" + secret + "\"")},
		{"Splunk auth_token", "grepr_splunk_integration.test", "name = \"test\"\nsplunk_host = \"splunk.example.com\"\nauth_token = \"" + secret + "\""},
		{"Sumo Logic endpoint", "grepr_sumo_integration.test", "name = \"test\"\nendpoint = \"https://endpoint1.collection.us2.sumologic.com/receiver/v1/http/" + secret + "\""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.address)
			h.config(c.config)
			// destroy validates the configuration again, so the warning printed there too.
			for _, command := range [][]string{{"validate"}, {"plan", "-input=false"}, {"apply", "-auto-approve", "-input=false"}, {"destroy", "-auto-approve", "-input=false"}} {
				out, code := h.exec(command...)
				if code != 0 {
					t.Fatalf("terraform %s exited with %d, so it did not read the attribute:\n%s", command[0], code, out)
				}
				if strings.Contains(out, secret) {
					t.Errorf("terraform %s printed the secret:\n%s", command[0], out)
				}
			}
			if len(h.api.integrations) != 0 {
				t.Fatal("integration not deleted")
			}
		})
	}
}

// The same holds when Terraform refuses the configuration. A diagnostic that points at an attribute
// makes Terraform print that attribute's source line, so a refusal of a key written as a literal
// would print it too. The provider reports these without an attribute path and names the
// attributes in the message.
func TestARefusedConfigurationNeverPrintsASecretWrittenAsALiteral(t *testing.T) {
	const secret, other = "literal-secret-value", "second-literal-secret"
	datadog := func(extra string) string { return "name = \"test\"\nsite = \"datadoghq.com\"\n" + extra }
	cases := []struct{ name, address, config, message string }{
		{"New Relic license_key and keys", nrAddress, nr("license_key = \"" + secret + "\"\nkeys = { mainKey = \"" + other + "\" }"), "Invalid Attribute Combination"},
		{"New Relic license_key and generated_keys", nrAddress, nr("license_key = \"" + secret + "\"\ngenerated_keys = [\"agents\"]"), "Invalid Attribute Combination"},
		{"New Relic keys without mainKey", nrAddress, nr("keys = { lambda = \"" + secret + "\", other = \"" + other + "\" }"), "mainKey is missing"},
		{"New Relic keys with a null", nrAddress, nr("keys = { mainKey = \"" + secret + "\", lambda = null }"), "A key is null"},
		{"Splunk auth_token and keys", "grepr_splunk_integration.test", "name = \"test\"\nsplunk_host = \"splunk.example.com\"\nauth_token = \"" + secret + "\"\nkeys = { mainKey = \"" + other + "\" }", "Invalid Attribute Combination"},
		{"Sumo Logic endpoint and keys", "grepr_sumo_integration.test", "name = \"test\"\nendpoint = \"https://endpoint1.collection.us2.sumologic.com/receiver/v1/http/" + secret + "\"\nkeys = { mainKey = \"https://endpoint1.collection.us2.sumologic.com/receiver/v1/http/" + other + "\" }", "Invalid Attribute Combination"},
		{"Datadog api_key and keys", "grepr_datadog_integration.test", datadog("api_key = \"" + secret + "\"\nkeys = { mainKey = \"" + other + "\" }"), "Invalid Attribute Combination"},
		{"Datadog api_key and api_keys", "grepr_datadog_integration.test", datadog("api_key = \"" + secret + "\"\napi_keys = { primary = { value = \"" + other + "\", send_key = true } }"), "Invalid Attribute Combination"},
		{"Datadog api_keys and generated_keys", "grepr_datadog_integration.test", datadog("api_keys = { primary = { value = \"" + secret + "\", send_key = true } }\ngenerated_keys = [\"agents\"]"), "Invalid Attribute Combination"},
		{"Datadog api_keys with two send keys", "grepr_datadog_integration.test", datadog("api_keys = { primary = { value = \"" + secret + "\", send_key = true }, backup = { value = \"" + other + "\", send_key = true } }"), "Invalid send key"},
		{"Datadog api_keys with no send key", "grepr_datadog_integration.test", datadog("api_keys = { primary = { value = \"" + secret + "\" }, backup = { value = \"" + other + "\" } }"), "Invalid send key"},
		{"Datadog api_keys with a null entry on one line", "grepr_datadog_integration.test", datadog("api_keys = { gone = null, primary = { value = \"" + secret + "\", send_key = true }, backup = { value = \"" + other + "\" } }"), "A key is null"},
		{"Datadog api_keys with an empty key_id", "grepr_datadog_integration.test", datadog("api_keys = { primary = { key_id = \"\", value = \"" + secret + "\", send_key = true }, backup = { value = \"" + other + "\" } }"), "Invalid Attribute Value Length"},
		{"OTLP secret_headers with a null on one line", "grepr_otlp_integration.test", "name = \"test\"\nendpoint = \"https://otlp.example.com\"\nsecret_headers = { Gone = null, Authorization = \"" + secret + "\", Other = \"" + other + "\" }", "A header is null"},
		{"Datadog client tokens without mainKey", "grepr_datadog_integration.test", datadog("client_token_keys = { browser = \"" + secret + "\", other = \"" + other + "\" }"), "mainKey is missing"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.address)
			h.config(c.config)
			for _, command := range [][]string{{"validate"}, {"plan", "-input=false"}} {
				out, code := h.exec(command...)
				if code == 0 {
					t.Fatalf("terraform %s accepted a configuration that must be refused:\n%s", command[0], out)
				}
				if !strings.Contains(out, c.message) {
					t.Errorf("terraform %s: no %q in:\n%s", command[0], c.message, out)
				}
				if strings.Contains(out, secret) || strings.Contains(out, other) {
					t.Errorf("terraform %s printed a secret:\n%s", command[0], out)
				}
			}
		})
	}
}
