package integration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/grepr/terraform-provider-grepr/internal/client"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const mainKey = "mainKey"

// keyCredential declares one credential's key map: where the API serves it,
// and what its four attributes are called. Each vendor declares its own.
type keyCredential struct {
	// Route is the integration type and the map's path under it, such as "newrelic/license-keys".
	Route string
	// Keys, Generated and Values name the attributes holding the keys the
	// user gives, the names Grepr generates, and the values it generated.
	Keys, Generated, Values string
	// Names names the attribute holding the names in Keys. A plan hides the
	// sensitive Keys whole, so this is how it shows which names change.
	Names string
	// What names the keys in descriptions, such as "license keys".
	What string
	// DeprecatedAttributes are the single-key attributes that write the same
	// credential through its deprecated endpoint.
	DeprecatedAttributes []string
	// MainKeyOptional is set when the map may be empty, so its mainKey is
	// required only while it holds any key: Datadog's client tokens.
	MainKeyOptional bool
	// MainKeyMade is set when the integration makes mainKey when it is created,
	// so a map that doesn't mention it keeps it: OTLP's.
	MainKeyMade bool
}

// attributes are the credential's four attributes.
func (c keyCredential) attributes() map[string]schema.Attribute {
	mainKeyNote := "`" + c.Keys + "` must include `mainKey`, the key Grepr sends to the vendor with."
	if c.MainKeyOptional {
		mainKeyNote = "`" + c.Keys + "` must include `mainKey` when it holds any key."
	}
	if c.MainKeyMade {
		mainKeyNote = "Grepr makes `mainKey` when it creates the integration, and keeps it unless you give it in `" + c.Keys + "`, which replaces it; no pipeline sends it, and `ingestion_token` holds its value."
	}
	managed := "Setting `" + c.Keys + "` or `" + c.Generated + "` makes Terraform manage the " + c.What + ": it adds, changes and removes keys until the integration holds exactly the names in `" + c.Keys + "` and `" + c.Generated + "`. Names added outside Terraform are removed the next time you change `" + c.Keys + "` or `" + c.Generated + "`, and not before: a plan doesn't read the keys. " + mainKeyNote
	return map[string]schema.Attribute{
		c.Keys: schema.MapAttribute{
			Optional:    true,
			Sensitive:   true,
			ElementType: types.StringType,
			// No validator: one that reports on this attribute makes Terraform print its source
			// line, which holds the keys written as literals. validate checks it without a path.
			MarkdownDescription: "The " + c.What + " you provide, by name. " + managed + " The API never returns a value, so a value changed outside Terraform is not detected. To learn what to do when an apply fails partway, see [If an apply fails partway](" + keyManagementURL + "#tf-keys-failure).",
		},
		c.Names: schema.SetAttribute{
			Computed:            true,
			ElementType:         types.StringType,
			MarkdownDescription: "The names in `" + c.Keys + "`. A plan shows `" + c.Keys + "` only as `(sensitive value)`, and this attribute shows which names it adds and removes. A change to a value alone doesn't change it.",
		},
		c.Generated: schema.SetAttribute{
			Optional:            true,
			ElementType:         types.StringType,
			Validators:          []validator.Set{setvalidator.NoNullValues()},
			MarkdownDescription: "Names of " + c.What + " whose values Grepr generates, so Terraform never sends a value for them. A name that is new is generated once, and its value is in `" + c.Values + "`; a name the integration already holds is adopted as it is. To learn how to replace a generated key, see [Rotate a key that only your agents use](" + keyManagementURL + "#rotate-agent-key).",
		},
		c.Values: schema.MapAttribute{
			Computed:            true,
			Sensitive:           true,
			ElementType:         types.StringType,
			MarkdownDescription: "The values Grepr generated for `" + c.Generated + "`, by name. Grepr returns a generated value once, so a name that was adopted has none. It stays as it is until `" + c.Generated + "` changes, and is known after the apply that changes it.",
		},
	}
}

// deprecatedKey is a credential's single-key attribute, which `keys` replaces.
// It still writes the key through the deprecated endpoint, and conflicts with
// the map's attributes, which validate checks. It is deprecated in its
// description only, and has no validator: Terraform prints the source line of
// an attribute that a diagnostic points at, and Sensitive doesn't redact that,
// so a key written as a literal would be printed. A schema DeprecationMessage
// would print it in every plan and apply, a validator's error when it fails.
func (c keyCredential) deprecatedKey(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional:            true,
		Sensitive:           true,
		MarkdownDescription: description + " Deprecated: use `" + c.Keys + "`. Conflicts with `" + c.Keys + "` and `" + c.Generated + "`.",
	}
}

// planGeneratedValues plans every credential's generated values: none while
// the credential generates nothing, the state's while its generated names are
// what state holds, and known after the apply when they change, since the apply
// generates the new ones. A rotation of another key leaves them as they are, so
// what reads them isn't planned again.
func planGeneratedValues(ctx context.Context, credentials []keyCredential, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	for _, c := range credentials {
		var generated, stateGenerated types.Set
		resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root(c.Generated), &generated)...)
		values := types.MapNull(types.StringType)
		if generated.IsUnknown() || len(generated.Elements()) > 0 {
			values = types.MapUnknown(types.StringType)
		}
		if !req.State.Raw.IsNull() {
			resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(c.Generated), &stateGenerated)...)
			if generated.Equal(stateGenerated) {
				resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root(c.Values), &values)...)
			}
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(c.Values), values)...)
	}
}

// attributeValues is a plan or a state, read and written by attribute.
type attributeValues interface {
	GetAttribute(ctx context.Context, p path.Path, target any) diag.Diagnostics
	SetAttribute(ctx context.Context, p path.Path, value any) diag.Diagnostics
}

// setKeyNames sets each credential's key names to the names in the keys that
// the plan or state holds. It returns only its own diagnostics, so it still
// sets them after a write that failed.
func setKeyNames(ctx context.Context, credentials []keyCredential, values attributeValues) diag.Diagnostics {
	var diags diag.Diagnostics
	for _, c := range credentials {
		var keys types.Map
		diags.Append(values.GetAttribute(ctx, path.Root(c.Keys), &keys)...)
		if diags.HasError() {
			return diags
		}
		diags.Append(values.SetAttribute(ctx, path.Root(c.Names), namesOf(keys))...)
	}
	return diags
}

// planKeyNames plans the key names that a plan leaves unknown, as Terraform does
// for a resource the plan changes. A plan that changes nothing keeps the state's
// names, so state written before they existed doesn't plan an update that only
// adds them; the next refresh fills them.
//
// Such state, which holds keys but no names, keeps them unknown even in a plan
// that changes the resource: the apply plans again, and when a value unknown to
// the first plan turns out unchanged, that plan changes nothing and keeps the
// missing names.
func planKeyNames(ctx context.Context, credentials []keyCredential, plan *tfsdk.Plan, state tfsdk.State) diag.Diagnostics {
	var planned []keyCredential
	for _, c := range credentials {
		var names, stateNames types.Set
		var stateKeys types.Map
		diags := plan.GetAttribute(ctx, path.Root(c.Names), &names)
		if !state.Raw.IsNull() {
			diags.Append(state.GetAttribute(ctx, path.Root(c.Names), &stateNames)...)
			diags.Append(state.GetAttribute(ctx, path.Root(c.Keys), &stateKeys)...)
		}
		if diags.HasError() {
			return diags
		}
		writtenBeforeNames := stateNames.IsNull() && !stateKeys.IsNull()
		if names.IsUnknown() && !writtenBeforeNames {
			planned = append(planned, c)
		}
	}
	return setKeyNames(ctx, planned, plan)
}

// namesOf is the names in keys: unknown while keys is, and null while it is.
func namesOf(keys types.Map) types.Set {
	switch {
	case keys.IsUnknown():
		return types.SetUnknown(types.StringType)
	case keys.IsNull():
		return types.SetNull(types.StringType)
	}
	return setOf(sortedKeys(keys.Elements()))
}

// named is the values of the given names.
func named(values map[string]string, names []string) map[string]string {
	result := map[string]string{}
	for name, value := range values {
		if slices.Contains(names, name) {
			result[name] = value
		}
	}
	return result
}

// setOf is a set of names, without repeats.
func setOf(names []string) types.Set {
	elements := []attr.Value{}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		elements = append(elements, types.StringValue(name))
	}
	return types.SetValueMust(types.StringType, elements)
}

// withoutNames is the keys but for the names in the set.
func withoutNames(keys, names map[string]string) map[string]string {
	rest := maps.Clone(keys)
	for name := range names {
		delete(rest, name)
	}
	return rest
}

// keyFields are the attributes of one credential in a model.
type keyFields struct {
	Keys      *types.Map
	Generated *types.Set
	Values    *types.Map
}

// keyModel is a model's fields for one credential.
type keyModel interface{ fields() keyFields }

// KeyMapModel holds a credential's attributes, for a type with one credential
// or a type's first.
type KeyMapModel struct {
	Keys               types.Map `tfsdk:"keys"`
	KeyNames           types.Set `tfsdk:"key_names"`
	GeneratedKeys      types.Set `tfsdk:"generated_keys"`
	GeneratedKeyValues types.Map `tfsdk:"generated_key_values"`
}

func (m *KeyMapModel) fields() keyFields {
	return keyFields{&m.Keys, &m.GeneratedKeys, &m.GeneratedKeyValues}
}

// keyChanges is what writing a credential changes.
type keyChanges struct {
	// Set is the keys to add or change, by name.
	Set map[string]string
	// Generate are the names to generate values for.
	Generate []string
	// Remove are the names to remove.
	Remove []string
	// RemoveAll empties the map, which only an optional map allows.
	RemoveAll bool
}

// diffKeys is the difference between the names on the server and the ones
// configured: keys with the values written before, and generated names.
func diffKeys(server []string, keys, written map[string]string, generated []string, mainKeyOptional, mainKeyStays bool) keyChanges {
	held := map[string]bool{}
	for _, name := range server {
		held[name] = true
	}
	changes := keyChanges{Set: map[string]string{}}
	desired := map[string]bool{}
	if mainKeyStays {
		desired[mainKey] = true
	}
	for name, value := range keys {
		desired[name] = true
		if previous, ok := written[name]; !held[name] || !ok || previous != value {
			changes.Set[name] = value
		}
	}
	for _, name := range generated {
		desired[name] = true
		if !held[name] {
			changes.Generate = append(changes.Generate, name)
		}
	}
	slices.Sort(changes.Generate)
	for _, name := range server {
		if !desired[name] {
			changes.Remove = append(changes.Remove, name)
		}
	}
	slices.Sort(changes.Remove)
	if mainKeyOptional && len(desired) == 0 && len(changes.Remove) > 0 {
		changes.Remove, changes.RemoveAll = nil, true
	}
	return changes
}

func stringMap(value types.Map) map[string]string {
	result := map[string]string{}
	for name, element := range value.Elements() {
		result[name] = element.(types.String).ValueString()
	}
	return result
}

func stringSet(value types.Set) []string {
	var result []string
	for _, element := range value.Elements() {
		result = append(result, element.(types.String).ValueString())
	}
	slices.Sort(result)
	return result
}

// mapOf is a map of strings, null when empty.
func mapOf(values map[string]string) types.Map {
	if len(values) == 0 {
		return types.MapNull(types.StringType)
	}
	elements := map[string]attr.Value{}
	for name, value := range values {
		elements[name] = types.StringValue(value)
	}
	return types.MapValueMust(types.StringType, elements)
}

// staleTagWait is how long a write waits after a 412 before it reads the keys
// again and tries once more.
var staleTagWait = 2 * time.Second

// keyStepError is a failed call, with what it was doing.
type keyStepError struct {
	action string
	err    error
}

func (e *keyStepError) Error() string { return e.err.Error() }
func (e *keyStepError) Unwrap() error { return e.err }

func isStaleTag(err error) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusPreconditionFailed
}

// keyMap makes the credential's key map hold the names the plan gives, when
// the plan changes them. A credential the plan doesn't set is relinquished, and
// left as it is; one whose attributes didn't change isn't touched, so changing
// an integration's name never changes its keys.
//
// A failure leaves state describing the keys: the names a PATCH saved are
// forgotten, since state can't stand behind them until the apply ends, and the
// names a POST generated are recorded with their values, which the API returns
// once. The next plan then differs from state, and applying again, or going back
// to the earlier configuration, writes what is needed.
func (w *secretWriter) keyMap(c keyCredential, plan, next keyModel) {
	if w.diags.HasError() {
		return
	}
	p, n := plan.fields(), next.fields()
	if p.Keys.IsNull() && p.Generated.IsNull() {
		*n.Keys, *n.Generated, *n.Values = *p.Keys, *p.Generated, types.MapNull(types.StringType)
		return
	}
	generate := !p.Generated.Equal(*n.Generated)
	if !generate && p.Keys.Equal(*n.Keys) {
		return
	}
	err := w.writeKeys(c, p, n, generate)
	// A 412 means the failing step wasn't applied: the keys changed since they
	// were read, or the store answered an older version just after a save. Read
	// again, and write what the keys now need: a name the steps before it
	// generated is adopted, with the value recorded in next.
	if isStaleTag(err) {
		time.Sleep(staleTagWait)
		err = w.writeKeys(c, p, n, generate)
	}
	var step *keyStepError
	if errors.As(err, &step) {
		w.diags.AddError("Unable to "+step.action+" the "+c.What, err.Error())
	}
}

// writeKeys reads the keys, and writes the difference from the plan: new names
// are generated only when the generated names changed.
//
// Additions go first and removals last, so a value that moves between names is
// never refused in between. Each write names the version of the keys it applies
// to, which is the last response's.
func (w *secretWriter) writeKeys(c keyCredential, p, n keyFields, generate bool) error {
	server, err := w.api.GetKeyMap(w.ctx, c.Route, w.id)
	if err != nil {
		return &keyStepError{"read", err}
	}
	generated := stringSet(*p.Generated)
	written, held := stringMap(*n.Keys), stringMap(*n.Values)
	changes := diffKeys(server.Names, stringMap(*p.Keys), written, generated, c.MainKeyOptional, c.MainKeyMade)
	if !generate {
		changes.Generate = nil
	}
	etag := server.ETag
	step := func(action string, send func() (*client.KeyMap, error)) error {
		w.attempted = true
		result, err := send()
		if err != nil {
			return &keyStepError{action, err}
		}
		etag = result.ETag
		for _, warning := range result.Warnings {
			w.diags.AddWarning("Grepr reports a problem with the "+c.What, warning)
		}
		maps.Copy(held, result.Generated)
		return nil
	}
	if len(changes.Set) > 0 {
		// Forgotten before the call, since a save that timed out can still take effect.
		// A generated name the keys now give is the user's value from then on.
		*n.Keys = mapOf(withoutNames(written, changes.Set))
		owned := stringSet(*n.Generated)
		if rest := slices.DeleteFunc(slices.Clone(owned), func(name string) bool { _, sent := changes.Set[name]; return sent }); len(rest) != len(owned) {
			*n.Generated, *n.Values = setOf(rest), mapOf(withoutNames(stringMap(*n.Values), changes.Set))
		}
		if err := step("save", func() (*client.KeyMap, error) { return w.api.PatchKeyMap(w.ctx, c.Route, w.id, etag, changes.Set) }); err != nil {
			return err
		}
	}
	if len(changes.Generate) > 0 {
		if err := step("generate", func() (*client.KeyMap, error) { return w.api.PostKeyMap(w.ctx, c.Route, w.id, etag, changes.Generate) }); err != nil {
			return err
		}
		*n.Generated, *n.Values = setOf(append(stringSet(*n.Generated), changes.Generate...)), mapOf(held)
	}
	if len(changes.Remove) > 0 || changes.RemoveAll {
		if err := step("remove keys from", func() (*client.KeyMap, error) {
			return w.api.DeleteKeyMap(w.ctx, c.Route, w.id, etag, changes.Remove, changes.RemoveAll)
		}); err != nil {
			return err
		}
		removed := changes.Remove
		if changes.RemoveAll {
			removed = server.Names
		}
		w.warnUnmanaged(c, removed, written, append(stringSet(*n.Generated), sortedKeys(held)...))
	}
	*n.Keys, *n.Generated, *n.Values = *p.Keys, *p.Generated, mapOf(named(held, generated))
	return nil
}

// warnUnmanaged lists the names removed that Terraform didn't hold before:
// keys added outside it, or an integration's keys before they were adopted.
func (w *secretWriter) warnUnmanaged(c keyCredential, removed []string, written map[string]string, generated []string) {
	var unmanaged []string
	for _, name := range removed {
		if _, ours := written[name]; !ours && !slices.Contains(generated, name) {
			unmanaged = append(unmanaged, name)
		}
	}
	if len(unmanaged) > 0 {
		w.diags.AddWarning("Removed "+c.What+" that Terraform did not manage", "These were in the integration but not in `"+c.Keys+"` or `"+c.Generated+"`: "+strings.Join(unmanaged, ", ")+".")
	}
}

// warnWhenManaged warns, in the plan that starts managing a credential that
// exists, that the apply removes every name the configuration doesn't list.
func (c keyCredential) warnWhenManaged(ctx context.Context, state tfsdk.State, plan tfsdk.Plan, diags *diag.Diagnostics) {
	var stateKeys, planKeys types.Map
	var stateGenerated, planGenerated types.Set
	diags.Append(state.GetAttribute(ctx, path.Root(c.Keys), &stateKeys)...)
	diags.Append(state.GetAttribute(ctx, path.Root(c.Generated), &stateGenerated)...)
	diags.Append(plan.GetAttribute(ctx, path.Root(c.Keys), &planKeys)...)
	diags.Append(plan.GetAttribute(ctx, path.Root(c.Generated), &planGenerated)...)
	if diags.HasError() || !stateKeys.IsNull() || !stateGenerated.IsNull() || (planKeys.IsNull() && planGenerated.IsNull()) {
		return
	}
	diags.AddWarning("Terraform will manage the "+c.What, "The apply removes every name that isn't in `"+c.Keys+"` or `"+c.Generated+"`, `previousMainKey` included, so a sender still using the previous key is refused within about 5 minutes. To keep a key, list it in `"+c.Keys+"` under a name of its own.")
}

// configured reports whether a root attribute is set in the configuration, and
// whether its value is known.
func configured(config tfsdk.Config, name string) (set, known bool) {
	step, err := config.Raw.ApplyTerraform5AttributePathStep(tftypes.AttributeName(name))
	if err != nil {
		return false, true
	}
	value, ok := step.(tftypes.Value)
	if !ok {
		return false, true
	}
	return !value.IsNull(), value.IsKnown()
}

// validateConflicts reports a single-key attribute that is set together with
// another of the credential's attributes, or with another single-key
// attribute. The errors name both attributes and point at none: Terraform
// prints the source line of an attribute a diagnostic points at, which holds a
// secret written as a literal, and Sensitive doesn't redact it.
func (c keyCredential) validateConflicts(config tfsdk.Config, diags *diag.Diagnostics) {
	for i, deprecated := range c.DeprecatedAttributes {
		others := append(slices.Clone(c.DeprecatedAttributes[i+1:]), c.Keys, c.Generated)
		for _, other := range others {
			deprecatedSet, deprecatedKnown := configured(config, deprecated)
			otherSet, otherKnown := configured(config, other)
			if deprecatedSet && deprecatedKnown && otherSet && otherKnown {
				diags.AddError("Invalid Attribute Combination", fmt.Sprintf("`%s` cannot be set together with `%s`. `%s` is deprecated: use `%s`.", deprecated, other, deprecated, c.Keys))
			}
		}
	}
}

// validate checks what the schema can't: the attributes together, the names
// together, and mainKey. Its errors point at no attribute, because Terraform
// prints the source line of one that a diagnostic points at, and a key written
// as a literal would be printed with it.
func (c keyCredential) validate(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) {
	c.validateConflicts(config, diags)
	var keys types.Map
	var generated types.Set
	diags.Append(config.GetAttribute(ctx, path.Root(c.Keys), &keys)...)
	diags.Append(config.GetAttribute(ctx, path.Root(c.Generated), &generated)...)
	if diags.HasError() || keys.IsUnknown() || generated.IsUnknown() || (keys.IsNull() && generated.IsNull()) {
		return
	}
	names := keys.Elements()
	for _, name := range sortedKeys(names) {
		if names[name].IsNull() {
			diags.AddError("A key is null", fmt.Sprintf("The value of `%s` in `%s` is null.", name, c.Keys))
		}
	}
	generating := map[string]bool{}
	for _, element := range generated.Elements() {
		// A null is the attribute validator's to report.
		if element.IsUnknown() || element.IsNull() {
			return
		}
		generating[element.(types.String).ValueString()] = true
	}
	for _, name := range sortedKeys(names) {
		if generating[name] {
			diags.AddAttributeError(path.Root(c.Generated), "Key in both attributes", fmt.Sprintf("%q is in `%s` and in `%s`: give its value or have Grepr generate it, not both.", name, c.Keys, c.Generated))
		}
	}
	_, given := names[mainKey]
	switch {
	case generating[mainKey]:
		detail := "Give `mainKey` in `" + c.Keys + "`: a generated value is no key the vendor accepts, and the provider never skips that check."
		if c.MainKeyMade {
			detail = "Grepr makes this integration's `mainKey` when it creates it, and `ingestion_token` holds its value. To replace it, give `mainKey` in `" + c.Keys + "`."
		}
		diags.AddAttributeError(path.Root(c.Generated), "mainKey can't be generated", detail)
	case !c.MainKeyMade && !given && (!c.MainKeyOptional || len(names)+len(generating) > 0):
		diags.AddError("mainKey is missing", "The "+c.What+" must include `mainKey` in `"+c.Keys+"`.")
	}
}
