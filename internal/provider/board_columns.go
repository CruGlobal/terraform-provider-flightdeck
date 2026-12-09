package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/CruGlobal/terraform-provider-flightdeck/internal/client"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// A board's column list (a project's, or a teamspace's) is the one setting
// here that Flightdeck fills in by itself. A write names some columns, and
// Flightdeck gives every state the write leaves out a column of its own,
// placed after the last column holding a state of its group. States added
// later get one too. So the board never equals what a configuration lists,
// and a resource that read the whole board back into `columns` would plan a
// change on every run.
//
// The model, then:
//
//   - `columns` is what the configuration manages. A read keeps the board's
//     columns that hold at least one managed state, as they are on the board,
//     and leaves out the ones Flightdeck added. A change in the app to a
//     managed column (renamed, a state moved in or out, the managed columns
//     put in another order) still shows as drift, and the columns Flightdeck
//     adds never do. Neither does a managed column moved among those, since
//     the read drops them; the docs say so.
//   - The managed states are the ones the last create or update wrote, kept
//     in private state. Taking them from `columns` instead would let drift a
//     refresh saved there (a state moved into a managed column) make that
//     state managed for good. With nothing in private state (just imported,
//     or state an earlier build wrote), `columns` stands in, and a board just
//     imported is managed whole.
//   - `all_columns` is the whole board, read only, so nothing is hidden.
//   - A write sends `columns` alone, so the states it leaves out get
//     Flightdeck's own placement. Edits in the app to those columns are reset
//     by the next write; the docs say so.
//
// Requiring every state to be placed was the other choice. It would break
// every plan the moment someone added a state in the app (or, for a team,
// linked a project), and it can't be checked at plan time anyway: a state made
// in the same apply has no id yet, and a team's statuses come from every
// project it owns.
//
// There is no lock_version. A read answers `base_columns`, a digest of the
// stored list; an update sends back the one from the last refresh, so a 409
// means someone saved the board after Terraform last read it (or a retry of
// Terraform's own write overlapped the first attempt). Flightdeck asks whether
// a write changes anything before it checks the digest, so a write that
// changes nothing never fails. Destroy sends `mode: "per_status"`, which
// clears the list: one column per state again.

// boardColumn is one column in the provider's terms. K is a state id (a
// project's board) or a status name (a teamspace's). Name is nil when the
// column shows its first state's name.
type boardColumn[K comparable] struct {
	Name *string
	Keys []K
}

// boardRead is a board as Flightdeck answers it.
type boardRead[K comparable] struct {
	Columns []boardColumn[K]
	Base    string
}

// boardKind is what differs between a project's board and a teamspace's.
type boardKind[K comparable] struct {
	typeSuffix string // "_project_board_columns"
	ownerAttr  string // "project_id"
	ownerNoun  string // "project"
	keyAttr    string // "state_ids"
	keyNoun    string // "state", for messages
	keyType    attr.Type
	keyValue   func(K) attr.Value
	// keyFrom reads one key from a list element; false when it is null or unknown.
	keyFrom func(attr.Value) (K, bool)
	// match is how Flightdeck matches a key: two keys with the same match are
	// the same state.
	match func(K) string
	// show writes a key for a message.
	show   func(K) string
	schema func(k *boardKind[K]) schema.Schema

	get   func(ctx context.Context, c *client.Client, id int64) (*boardRead[K], error)
	set   func(ctx context.Context, c *client.Client, id int64, cols []boardColumn[K], base string) (*boardRead[K], error)
	reset func(ctx context.Context, c *client.Client, id int64) error
	// gone removes the resource from state after Flightdeck answered 404.
	gone func(ctx context.Context, c *client.Client, resp *resource.ReadResponse, id int64)
	// unknownKey explains a configured key the board doesn't hold.
	unknownKey func(id int64, key K) string
	// refused explains a 403 on a write or a reset.
	refused func(id int64) string
}

func (k *boardKind[K]) columnType() types.ObjectType {
	return types.ObjectType{AttrTypes: map[string]attr.Type{
		"name":    types.StringType,
		k.keyAttr: types.ListType{ElemType: k.keyType},
	}}
}

// list is cols as a `columns` or `all_columns` value.
func (k *boardKind[K]) list(cols []boardColumn[K]) (types.List, diag.Diagnostics) {
	var diags diag.Diagnostics
	objType := k.columnType()
	elems := make([]attr.Value, 0, len(cols))
	for _, c := range cols {
		keys := make([]attr.Value, len(c.Keys))
		for i, key := range c.Keys {
			keys[i] = k.keyValue(key)
		}
		keyList, d := types.ListValue(k.keyType, keys)
		diags.Append(d...)
		obj, d := types.ObjectValue(objType.AttrTypes, map[string]attr.Value{
			"name":    types.StringPointerValue(c.Name),
			k.keyAttr: keyList,
		})
		diags.Append(d...)
		elems = append(elems, obj)
	}
	l, d := types.ListValue(objType, elems)
	diags.Append(d...)
	return l, diags
}

// fromList reads a `columns` value. It answers false when any part of it is
// null or unknown, which only a plan or a configuration can hold.
func (k *boardKind[K]) fromList(l types.List) ([]boardColumn[K], bool) {
	if l.IsNull() || l.IsUnknown() {
		return nil, false
	}
	out := make([]boardColumn[K], 0, len(l.Elements()))
	for _, e := range l.Elements() {
		obj, ok := e.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			return nil, false
		}
		attrs := obj.Attributes()
		name, ok := attrs["name"].(types.String)
		if !ok || name.IsUnknown() {
			return nil, false
		}
		keyList, ok := attrs[k.keyAttr].(types.List)
		if !ok || keyList.IsNull() || keyList.IsUnknown() {
			return nil, false
		}
		keys := make([]K, 0, len(keyList.Elements()))
		for _, kv := range keyList.Elements() {
			key, ok := k.keyFrom(kv)
			if !ok {
				return nil, false
			}
			keys = append(keys, key)
		}
		out = append(out, boardColumn[K]{Name: name.ValueStringPointer(), Keys: keys})
	}
	return out, true
}

// managed is the part of the board a configuration manages: the board's
// columns that hold at least one key `config` lists, in board order, each
// whole. A key that matches a configured one is written the configured way
// (a teamspace's status names match ignoring case and the space around them,
// and the board spells them its own way). The columns Flightdeck added for the
// states `config` leaves out hold none of its keys, so they are left out.
func (k *boardKind[K]) managed(board []boardColumn[K], config []boardColumn[K]) []boardColumn[K] {
	spelled := map[string]K{}
	for _, c := range config {
		for _, key := range c.Keys {
			spelled[k.match(key)] = key
		}
	}
	out := make([]boardColumn[K], 0, len(config))
	for _, c := range board {
		keep := false
		keys := make([]K, len(c.Keys))
		for i, key := range c.Keys {
			keys[i] = key
			if own, ok := spelled[k.match(key)]; ok {
				keys[i] = own
				keep = true
			}
		}
		if keep {
			out = append(out, boardColumn[K]{Name: c.Name, Keys: keys})
		}
	}
	return out
}

func sameBoardColumns[K comparable](a, b []boardColumn[K]) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if (a[i].Name == nil) != (b[i].Name == nil) || (a[i].Name != nil && *a[i].Name != *b[i].Name) {
			return false
		}
		if len(a[i].Keys) != len(b[i].Keys) {
			return false
		}
		for j := range a[i].Keys {
			if a[i].Keys[j] != b[i].Keys[j] {
				return false
			}
		}
	}
	return true
}

// format writes columns the way a configuration would, for a message.
func (k *boardKind[K]) format(cols []boardColumn[K]) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		keys := make([]string, len(c.Keys))
		for j, key := range c.Keys {
			keys[j] = k.show(key)
		}
		entry := fmt.Sprintf("%s = [%s]", k.keyAttr, strings.Join(keys, ", "))
		if c.Name != nil {
			entry = fmt.Sprintf("name = %q, %s", *c.Name, entry)
		}
		parts[i] = "{ " + entry + " }"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// --- the resource ------------------------------------------------------------------

type boardColumnsResource[K comparable] struct {
	client *client.Client
	kind   *boardKind[K]
}

var (
	_ resource.Resource                   = &boardColumnsResource[int64]{}
	_ resource.ResourceWithConfigure      = &boardColumnsResource[int64]{}
	_ resource.ResourceWithImportState    = &boardColumnsResource[int64]{}
	_ resource.ResourceWithValidateConfig = &boardColumnsResource[int64]{}
	_ resource.ResourceWithValidateConfig = &boardColumnsResource[string]{}
)

// attrGetter is a plan, a state or a configuration.
type attrGetter interface {
	GetAttribute(ctx context.Context, p path.Path, target interface{}) diag.Diagnostics
}

func (r *boardColumnsResource[K]) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + r.kind.typeSuffix
}

func (r *boardColumnsResource[K]) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *boardColumnsResource[K]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = r.kind.schema(r.kind)
}

func (r *boardColumnsResource[K]) ownerID(ctx context.Context, from attrGetter, diags *diag.Diagnostics) int64 {
	var id types.Int64
	diags.Append(from.GetAttribute(ctx, path.Root(r.kind.ownerAttr), &id)...)
	return id.ValueInt64()
}

func (r *boardColumnsResource[K]) listAt(ctx context.Context, from attrGetter, name string, diags *diag.Diagnostics) types.List {
	l := types.ListNull(r.kind.columnType())
	diags.Append(from.GetAttribute(ctx, path.Root(name), &l)...)
	return l
}

// setState records the board: the owner, the managed columns, the whole
// board and its digest.
func (r *boardColumnsResource[K]) setState(ctx context.Context, state *tfsdk.State, id int64, managed []boardColumn[K], board *boardRead[K]) diag.Diagnostics {
	var diags diag.Diagnostics
	columns, d := r.kind.list(managed)
	diags.Append(d...)
	all, d := r.kind.list(board.Columns)
	diags.Append(d...)
	if diags.HasError() {
		return diags
	}
	diags.Append(state.SetAttribute(ctx, path.Root(r.kind.ownerAttr), types.Int64Value(id))...)
	diags.Append(state.SetAttribute(ctx, path.Root("columns"), columns)...)
	diags.Append(state.SetAttribute(ctx, path.Root("all_columns"), all)...)
	diags.Append(state.SetAttribute(ctx, path.Root("base_columns"), types.StringValue(board.Base))...)
	return diags
}

// ValidateConfig refuses a state listed twice. Flightdeck keeps a state in
// the first column that lists it and drops it from the rest, so the board
// would never match the configuration.
func (r *boardColumnsResource[K]) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	cols := r.listAt(ctx, req.Config, "columns", &resp.Diagnostics)
	if resp.Diagnostics.HasError() || cols.IsNull() || cols.IsUnknown() {
		return
	}
	type firstSeen struct {
		column int
		key    K
	}
	seen := map[string]firstSeen{}
	for i, e := range cols.Elements() {
		obj, ok := e.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		keyList, ok := obj.Attributes()[r.kind.keyAttr].(types.List)
		if !ok || keyList.IsNull() || keyList.IsUnknown() {
			continue
		}
		for j, kv := range keyList.Elements() {
			key, ok := r.kind.keyFrom(kv)
			if !ok {
				continue
			}
			first, dup := seen[r.kind.match(key)]
			if !dup {
				seen[r.kind.match(key)] = firstSeen{column: i, key: key}
				continue
			}
			where := fmt.Sprintf("column %d (`columns[%d]`)", first.column+1, first.column)
			if first.column == i {
				where = "this column"
			}
			detail := fmt.Sprintf("%s is already in %s", r.kind.show(key), where)
			if r.kind.show(first.key) != r.kind.show(key) {
				detail += fmt.Sprintf(", written %s there", r.kind.show(first.key))
			}
			resp.Diagnostics.AddAttributeError(
				path.Root("columns").AtListIndex(i).AtName(r.kind.keyAttr).AtListIndex(j),
				fmt.Sprintf("A %s is listed twice", r.kind.keyNoun),
				detail+fmt.Sprintf(". Flightdeck keeps a %s in the first column that lists it and drops it from the rest, "+
					"so the board would never match this configuration. List each %s once.", r.kind.keyNoun, r.kind.keyNoun))
		}
	}
}

// refuseUnknownKeys stops a write that names a state the board doesn't hold.
// Flightdeck would drop it without a word, the write would succeed, and every
// plan after it would show the change again.
func (r *boardColumnsResource[K]) refuseUnknownKeys(diags *diag.Diagnostics, id int64, want []boardColumn[K], current *boardRead[K]) bool {
	known := map[string]bool{}
	for _, c := range current.Columns {
		for _, key := range c.Keys {
			known[r.kind.match(key)] = true
		}
	}
	refused := false
	for i, c := range want {
		for j, key := range c.Keys {
			if known[r.kind.match(key)] {
				continue
			}
			diags.AddAttributeError(path.Root("columns").AtListIndex(i).AtName(r.kind.keyAttr).AtListIndex(j),
				fmt.Sprintf("Unknown %s", r.kind.keyNoun), r.kind.unknownKey(id, key))
			refused = true
		}
	}
	return refused
}

// write reads the board, checks the configured states against it and sends
// the columns. base is the digest the write is based on; "" uses the one the
// read just answered (a create, which has no earlier read).
func (r *boardColumnsResource[K]) write(ctx context.Context, diags *diag.Diagnostics, id int64, want []boardColumn[K], base string) *boardRead[K] {
	current, err := r.kind.get(ctx, r.client, id)
	if err != nil {
		addAPIError(diags, fmt.Sprintf("Error reading the board columns of Flightdeck %s %d", r.kind.ownerNoun, id), err)
		return nil
	}
	if r.refuseUnknownKeys(diags, id, want, current) {
		return nil
	}
	sinceRefresh := base != ""
	if !sinceRefresh {
		base = current.Base
	}
	board, err := r.kind.set(ctx, r.client, id, want, base)
	if err != nil {
		r.addWriteError(diags, id, sinceRefresh, err)
		return nil
	}
	return board
}

func (r *boardColumnsResource[K]) addWriteError(diags *diag.Diagnostics, id int64, sinceRefresh bool, err error) {
	switch {
	case client.IsStale(err) && earlierSendUnanswered(err):
		// The first attempt got no answer and was sent again. A repeat of a
		// write that already landed changes nothing and goes through, but one
		// that overlaps the first attempt is refused as stale, so the first
		// attempt may well be what Flightdeck holds now.
		detail := fmt.Sprintf("An earlier attempt at this write to the board columns of %s %d got no answer (it timed "+
			"out, or the connection dropped), so it was sent again, and Flightdeck refused the retry as stale. That "+
			"happens when the retry overlaps the earlier attempt, so Flightdeck may already have this change. It also "+
			"happens when someone saves the board in between. Run `terraform plan` again: if it shows no changes, "+
			"Flightdeck has this change; otherwise it shows what is different.", r.kind.ownerNoun, id)
		if msg := apiMessage(err); msg != "" {
			detail += "\n\nThe API said: " + msg
		}
		diags.AddError(fmt.Sprintf("Board columns of %s %d may already have this change", r.kind.ownerNoun, id), detail)
	case client.IsStale(err):
		when := "while Terraform was writing them"
		if sinceRefresh {
			when = "after Terraform last read them"
		}
		detail := fmt.Sprintf("Someone saved the board columns of %s %d in Flightdeck %s, so Flightdeck refused this "+
			"write and nothing was overwritten. Run `terraform plan` again to see their change, then apply.",
			r.kind.ownerNoun, id, when)
		if msg := apiMessage(err); msg != "" {
			detail += "\n\nThe API said: " + msg
		}
		diags.AddError(fmt.Sprintf("Board columns of %s %d changed outside of Terraform", r.kind.ownerNoun, id), detail)
	case client.IsForbidden(err):
		diags.AddError(fmt.Sprintf("This token can't change the board columns of %s %d", r.kind.ownerNoun, id),
			r.kind.refused(id)+" Nothing was written.\n\nThe API said: "+apiMessage(err))
	default:
		addAPIError(diags, fmt.Sprintf("Error writing the board columns of Flightdeck %s %d", r.kind.ownerNoun, id), err)
	}
}

// earlierSendUnanswered reports a request that was sent again after an
// earlier attempt got no answer (Error.EarlierSendUnanswered).
func earlierSendUnanswered(err error) bool {
	apiErr, ok := client.AsError(err)
	return ok && apiErr.EarlierSendUnanswered
}

// managedKeysPrivate is the private state key holding the keys the last
// create or update wrote, as a JSON list: state ids, or status names spelled
// the way the configuration spelled them.
const managedKeysPrivate = "managed_keys"

// privateGetter and privateSetter are a request's and a response's private
// state.
type privateGetter interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

type privateSetter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

// saveManagedKeys records the keys `want` lists, for Read to tell the managed
// columns by.
func (r *boardColumnsResource[K]) saveManagedKeys(ctx context.Context, private privateSetter, want []boardColumn[K]) diag.Diagnostics {
	var diags diag.Diagnostics
	keys := []K{}
	for _, c := range want {
		keys = append(keys, c.Keys...)
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		diags.AddError("Error recording the managed board columns", "This is a bug in the provider; please report it: "+err.Error())
		return diags
	}
	return private.SetKey(ctx, managedKeysPrivate, raw)
}

// managedKeys reads what saveManagedKeys recorded, as a configuration managed
// can take. It answers false when there is nothing usable: after an import,
// or in state an earlier build wrote.
func (r *boardColumnsResource[K]) managedKeys(ctx context.Context, private privateGetter, diags *diag.Diagnostics) ([]boardColumn[K], bool) {
	raw, d := private.GetKey(ctx, managedKeysPrivate)
	diags.Append(d...)
	if len(raw) == 0 {
		return nil, false
	}
	var keys []K
	if err := json.Unmarshal(raw, &keys); err != nil || len(keys) == 0 {
		return nil, false
	}
	return []boardColumn[K]{{Keys: keys}}, true
}

// finishWrite records a write's answer. The managed part of what Flightdeck
// stored has to be the configuration exactly; the plan-time checks and the
// check against the board before the write make sure of that, so a
// difference is reported rather than left for the next plan to find.
func (r *boardColumnsResource[K]) finishWrite(ctx context.Context, state *tfsdk.State, diags *diag.Diagnostics, id int64, want []boardColumn[K], board *boardRead[K]) {
	got := r.kind.managed(board.Columns, want)
	if !sameBoardColumns(got, want) {
		diags.AddError(fmt.Sprintf("Flightdeck stored different board columns for %s %d", r.kind.ownerNoun, id),
			fmt.Sprintf("Terraform sent these columns:\n\n%s\n\nbut the columns on the board that hold those %ss are:\n\n%s\n\n"+
				"This is a bug in the provider, or Flightdeck has changed how it reads columns; please report it.",
				r.kind.format(want), r.kind.keyNoun, r.kind.format(got)))
	}
	diags.Append(r.setState(ctx, state, id, got, board)...)
}

func (r *boardColumnsResource[K]) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	id := r.ownerID(ctx, req.Plan, &resp.Diagnostics)
	planned := r.listAt(ctx, req.Plan, "columns", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	want, ok := r.kind.fromList(planned)
	if !ok {
		resp.Diagnostics.AddError("Board columns are not known yet", "`columns` still holds an unknown value at apply time. This is a bug in the provider; please report it.")
		return
	}
	board := r.write(ctx, &resp.Diagnostics, id, want, "")
	if board == nil {
		return
	}
	resp.Diagnostics.Append(r.saveManagedKeys(ctx, resp.Private, want)...)
	r.finishWrite(ctx, &resp.State, &resp.Diagnostics, id, want, board)
}

func (r *boardColumnsResource[K]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	id := r.ownerID(ctx, req.State, &resp.Diagnostics)
	prior := r.listAt(ctx, req.State, "columns", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	board, err := r.kind.get(ctx, r.client, id)
	if err != nil {
		if client.IsNotFound(err) {
			r.kind.gone(ctx, r.client, resp, id)
			return
		}
		addAPIError(&resp.Diagnostics, fmt.Sprintf("Error reading the board columns of Flightdeck %s %d", r.kind.ownerNoun, id), err)
		return
	}
	// The managed states are the ones the last create or update wrote. With
	// none recorded, the states in `columns` stand in, and until a
	// configuration has been applied nothing says which columns are managed,
	// so a board just imported is managed whole.
	managed := board.Columns
	if config, ok := r.managedKeys(ctx, req.Private, &resp.Diagnostics); ok {
		managed = r.kind.managed(board.Columns, config)
	} else if config, ok := r.kind.fromList(prior); ok {
		managed = r.kind.managed(board.Columns, config)
	}
	resp.Diagnostics.Append(r.setState(ctx, &resp.State, id, managed, board)...)
}

func (r *boardColumnsResource[K]) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	id := r.ownerID(ctx, req.State, &resp.Diagnostics)
	planned := r.listAt(ctx, req.Plan, "columns", &resp.Diagnostics)
	var base types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("base_columns"), &base)...)
	if resp.Diagnostics.HasError() {
		return
	}
	want, ok := r.kind.fromList(planned)
	if !ok {
		resp.Diagnostics.AddError("Board columns are not known yet", "`columns` still holds an unknown value at apply time. This is a bug in the provider; please report it.")
		return
	}
	board := r.write(ctx, &resp.Diagnostics, id, want, base.ValueString())
	if board == nil {
		return
	}
	resp.Diagnostics.Append(r.saveManagedKeys(ctx, resp.Private, want)...)
	r.finishWrite(ctx, &resp.State, &resp.Diagnostics, id, want, board)
}

// Delete puts the board back to one column per state. It sends no
// base_columns: a reset is not an overwrite of anything in particular, the
// way a delete elsewhere re-reads a stale lock_version and deletes anyway.
// Flightdeck can still refuse it as stale, when someone saves the board while
// the reset is being written.
func (r *boardColumnsResource[K]) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	id := r.ownerID(ctx, req.State, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.kind.reset(ctx, r.client, id)
	switch {
	case err == nil, client.IsNotFound(err):
	case client.IsStale(err) && earlierSendUnanswered(err):
		// As with a write: the retry overlapped the first attempt, which may
		// have reset the board already.
		resp.Diagnostics.AddError(fmt.Sprintf("Board columns of %s %d may already be reset", r.kind.ownerNoun, id),
			fmt.Sprintf("An earlier attempt at resetting the board columns of %s %d got no answer (it timed out, or the "+
				"connection dropped), so it was sent again, and Flightdeck refused the retry as stale. That happens when "+
				"the retry overlaps the earlier attempt, which may have reset the board already, or when someone saves "+
				"the board in between. Run the destroy again (`terraform destroy`, or the apply that removes this "+
				"resource).\n\nThe API said: %s", r.kind.ownerNoun, id, apiMessage(err)))
	case client.IsStale(err):
		resp.Diagnostics.AddError(fmt.Sprintf("Board columns of %s %d changed while Terraform was resetting them", r.kind.ownerNoun, id),
			fmt.Sprintf("Someone saved the board columns of %s %d in Flightdeck while Terraform was resetting them, so "+
				"Flightdeck refused the reset and nothing was reset. Run the destroy again (`terraform destroy`, or the "+
				"apply that removes this resource).\n\nThe API said: %s", r.kind.ownerNoun, id, apiMessage(err)))
	case client.IsForbidden(err):
		resp.Diagnostics.AddError(fmt.Sprintf("This token can't reset the board columns of %s %d", r.kind.ownerNoun, id),
			r.kind.refused(id)+" Nothing was changed, and the board keeps its columns. Destroy it with a token that may, "+
				"or remove it from state with a `removed` block to leave the columns as they are.\n\nThe API said: "+apiMessage(err))
	default:
		addAPIError(&resp.Diagnostics, fmt.Sprintf("Error resetting the board columns of Flightdeck %s %d", r.kind.ownerNoun, id), err)
	}
}

// ImportState imports by the owner's id: there is one board per project or
// teamspace. Every column on the board is taken as managed.
func (r *boardColumnsResource[K]) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, ok := parseImportID(req.ID, r.kind.ownerNoun, &resp.Diagnostics)
	if !ok {
		return
	}
	board, err := r.kind.get(ctx, r.client, id)
	if err != nil {
		addAPIError(&resp.Diagnostics, fmt.Sprintf("Error importing the board columns of Flightdeck %s %d", r.kind.ownerNoun, id), err)
		return
	}
	resp.Diagnostics.Append(r.setState(ctx, &resp.State, id, board.Columns, board)...)
}

// --- schema ------------------------------------------------------------------------

// boardColumnsAttributes are the attributes both boards share, around the
// owner attribute and the key list each defines.
func boardColumnsAttributes[K comparable](k *boardKind[K], owner schema.Attribute, configKeys, readKeys schema.Attribute, columnsDesc, allDesc string) map[string]schema.Attribute {
	return map[string]schema.Attribute{
		k.ownerAttr: owner,
		"columns": schema.ListNestedAttribute{
			MarkdownDescription: columnsDesc,
			Required:            true,
			Validators:          []validator.List{listvalidator.SizeAtLeast(1)},
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"name": schema.StringAttribute{
					MarkdownDescription: fmt.Sprintf("The column's name, at most %d characters and on one line. Leave it out "+
						"and the column shows the name of its first %s, which follows a rename.", client.BoardColumnNameMaxLength, k.keyNoun),
					Optional: true,
					Validators: []validator.String{
						notStripBlank(fmt.Sprintf("leave `name` out to show the first %s's name", k.keyNoun)),
						plainText{oneLine: true},
						charLengthAtMost(client.BoardColumnNameMaxLength),
					},
				},
				k.keyAttr: configKeys,
			}},
		},
		"all_columns": schema.ListNestedAttribute{
			MarkdownDescription: allDesc,
			Computed:            true,
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"name": schema.StringAttribute{
					MarkdownDescription: fmt.Sprintf("The column's own name, or null when it shows its first %s's name.", k.keyNoun),
					Computed:            true,
				},
				k.keyAttr: readKeys,
			}},
		},
		"base_columns": schema.StringAttribute{
			MarkdownDescription: "A digest of the board's stored column list when Terraform last read it. Each change sends " +
				"it back, so a change someone saved in Flightdeck since is refused instead of written over. It changes only " +
				"when someone saves the columns, not when a state is added, renamed or deleted.",
			Computed: true,
		},
	}
}

// notStripBlank refuses a column name that Ruby's String#strip leaves empty:
// nothing but ASCII white space and NUL (apiBlank). Flightdeck reads such a
// name as no name, so it would never read back as written. Unlike notBlank it
// lets through a name of other blank space (a no-break space, U+3000):
// Flightdeck keeps that as the column's name and reads it back unchanged. The
// string is what to do instead, for the message.
type notStripBlank string

func (v notStripBlank) Description(context.Context) string { return "must not be blank" }

func (v notStripBlank) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v notStripBlank) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if strings.Trim(req.ConfigValue.ValueString(), apiBlank) == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Blank value", "This value must not be blank; "+string(v)+".")
	}
}

// plainText refuses a NUL, which Flightdeck refuses anywhere in a request,
// and with oneLine a line break too: Flightdeck stores a column name's line
// break as a space, so the name would never read back the way it was written.
type plainText struct{ oneLine bool }

func (v plainText) Description(context.Context) string {
	if v.oneLine {
		return "must be on one line, with no NUL character"
	}
	return "must not hold a NUL character"
}

func (v plainText) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v plainText) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	value := req.ConfigValue.ValueString()
	switch {
	case strings.ContainsRune(value, 0):
		resp.Diagnostics.AddAttributeError(req.Path, "NUL character", "This value holds a NUL character, which Flightdeck refuses.")
	case v.oneLine && strings.ContainsAny(value, "\r\n"):
		resp.Diagnostics.AddAttributeError(req.Path, "Line break in a column name",
			"A column name must be on one line. Flightdeck stores a line break in it as a space, so the name would never "+
				"read back the way it was written, and every plan would show a change.")
	}
}
