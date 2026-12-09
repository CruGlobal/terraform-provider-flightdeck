package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/CruGlobal/terraform-provider-flightdeck/internal/client"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// NewTeamspaceBoardColumnsResource returns the flightdeck_teamspace_board_columns resource.
func NewTeamspaceBoardColumnsResource() resource.Resource {
	return &boardColumnsResource[string]{kind: teamspaceBoardKind}
}

// statusNameMatch is how Flightdeck matches a teamspace's status names, the
// way it merges the states of the team's projects into one status: ignoring
// case and any Unicode space at either end, with a CR LF or a lone CR read as
// a line feed. Ruby's downcase turns a dotted capital I (U+0130) into "i"
// plus a combining dot above (U+0307), where Go's ToLower gives a plain "i",
// so it is spelled out first: a name with a dotted capital I and the same
// name with a plain I are two statuses to Flightdeck.
func statusNameMatch(name string) string {
	trimmed := strings.TrimFunc(name, unicode.IsSpace)
	trimmed = strings.ReplaceAll(trimmed, "\r\n", "\n")
	trimmed = strings.ReplaceAll(trimmed, "\r", "\n")
	trimmed = strings.ReplaceAll(trimmed, "\u0130", "i\u0307")
	return strings.ToLower(trimmed)
}

var teamspaceBoardKind = &boardKind[string]{
	typeSuffix: "_teamspace_board_columns",
	ownerAttr:  "teamspace_id",
	ownerNoun:  "teamspace",
	keyAttr:    "state_names",
	keyNoun:    "status",
	keyType:    types.StringType,
	keyValue:   func(name string) attr.Value { return types.StringValue(name) },
	keyFrom: func(v attr.Value) (string, bool) {
		name, ok := v.(types.String)
		if !ok || name.IsNull() || name.IsUnknown() {
			return "", false
		}
		return name.ValueString(), true
	},
	match:  statusNameMatch,
	show:   strconv.Quote,
	schema: teamspaceBoardColumnsSchema,
	get: func(ctx context.Context, c *client.Client, id int64) (*boardRead[string], error) {
		got, err := c.GetTeamspaceBoardColumns(ctx, id)
		if err != nil {
			return nil, err
		}
		return teamspaceBoardRead(got), nil
	},
	set: func(ctx context.Context, c *client.Client, id int64, cols []boardColumn[string], base string) (*boardRead[string], error) {
		body := make([]client.TeamspaceBoardColumn, len(cols))
		for i, col := range cols {
			body[i] = client.TeamspaceBoardColumn{Name: col.Name, StateNames: col.Keys}
		}
		got, err := c.SetTeamspaceBoardColumns(ctx, id, body, base)
		if err != nil {
			return nil, err
		}
		return teamspaceBoardRead(got), nil
	},
	reset: func(ctx context.Context, c *client.Client, id int64) error {
		return c.ResetTeamspaceBoardColumns(ctx, id)
	},
	// The teamspace is gone. Teams are workspace-wide, so unlike a project a
	// 404 can't mean the token lost sight of it.
	gone: func(ctx context.Context, _ *client.Client, resp *resource.ReadResponse, _ int64) {
		resp.State.RemoveResource(ctx)
	},
	unknownKey: func(id int64, name string) string {
		return fmt.Sprintf("No project of teamspace %d that this token can read has a state named %q. Flightdeck would "+
			"drop it, so the board would never match this configuration, and nothing was written. Check the name. To "+
			"use a state this configuration creates, set the name from its resource, for example "+
			"`flightdeck_state.review.name`, so Terraform creates the state first. If this configuration also links "+
			"the state's project to the team, add `depends_on = [flightdeck_teamspace_project.<name>]` to this "+
			"resource, so the link is made first too.", id, name)
	},
	refused: func(id int64) string {
		return fmt.Sprintf("Only the lead of teamspace %d and workspace owners and admins can change its board columns, "+
			"and a workspace guest never can, even as the lead. Use a token whose user is one of them, or make this "+
			"token's user the team's lead (`lead_id` on `flightdeck_teamspace`).", id)
	},
}

func teamspaceBoardRead(b *client.TeamspaceBoardColumns) *boardRead[string] {
	cols := make([]boardColumn[string], len(b.Columns))
	for i, c := range b.Columns {
		cols[i] = boardColumn[string]{Name: c.Name, Keys: append([]string(nil), c.StateNames...)}
	}
	return &boardRead[string]{Columns: cols, Base: b.BaseColumns}
}

func teamspaceBoardColumnsSchema(k *boardKind[string]) schema.Schema {
	return schema.Schema{
		MarkdownDescription: "Manages the columns of a Flightdeck teamspace's board, the board that shows the work of " +
			"every project the team owns. A board can put several statuses in one column, and give a column a name of " +
			"its own. A teamspace has one column list, so the teamspace is this resource's identity: declare it once " +
			"per team.\n\n" +
			"## Statuses are names\n\n" +
			"A teamspace's columns name statuses, not states. A status is every state with that name in the team's " +
			"projects, matched ignoring case and the space around it, so `\"in progress\"` and `\"In Progress\"` are " +
			"the same status. `columns` keeps your spelling, and `all_columns` shows Flightdeck's.\n\n" +
			"The board holds the statuses of the team's projects this token can read. A status only projects it can't " +
			"read have is never shown, and a change keeps it where it was for the people who can see it.\n\n" +
			"## Which columns Terraform manages\n\n" +
			"`columns` lists the columns you manage, in board order. You don't have to place every status. Flightdeck " +
			"gives each status that no column lists a column of its own, right after the last column holding a status " +
			"of the same group, or at the end if there is none. That goes for statuses that come later too, from a new " +
			"state or a project the team takes on. Those columns aren't in `columns`, so they never show up as a change " +
			"in a plan; `all_columns` shows the whole board, theirs included.\n\n" +
			"A change made in Flightdeck to a column you manage shows up in the next plan, and applying puts your " +
			"columns back: renaming it, moving a status into or out of it, or changing the order of your columns " +
			"relative to each other. Moving one of your columns among the columns Flightdeck added doesn't show up, " +
			"since `columns` leaves those out. A change to a column Flightdeck added doesn't show up either.\n\n" +
			"Any write of this board's columns (a create, an update, or the apply after an import) sends `columns` " +
			"alone, so it replaces every column made in Flightdeck out of statuses `columns` leaves out with the " +
			"columns Flightdeck adds: one per status, placed as above. To keep a column the way you want it, list it " +
			"in `columns`.\n\n" +
			"List each status once. Before it writes, the provider reads the board and stops, writing nothing, if " +
			"`columns` names a status no project of the team has (that this token can read): Flightdeck would drop it, " +
			"and every plan after would show the change again.\n\n" +
			"## States and links made in the same configuration\n\n" +
			"Set a status from the state's resource (`flightdeck_state.review.name`), so Terraform creates the state " +
			"before it writes the columns. If the configuration also links the state's project to the team, add " +
			"`depends_on = [flightdeck_teamspace_project.<name>]`, so the link is made first too.\n\n" +
			"## Changes made at the same time\n\n" +
			"Board columns have no `lock_version`. Each read records `base_columns`, a digest of the stored list, and " +
			"each change sends it back. If someone saved this board's columns in Flightdeck after Terraform last read " +
			"them, Flightdeck refuses the change and nothing is written over. Run `terraform plan` again to see their " +
			"change, then apply. A change that leaves the board as it is never fails this way. A change whose answer " +
			"is lost (a timeout, a dropped connection) is sent again: a repeat of one that already landed changes " +
			"nothing, but a repeat that overlaps the first attempt can be refused this way, and the error then says " +
			"Flightdeck may already have the change.\n\n" +
			"## Permissions\n\n" +
			"Anyone in the workspace can read a teamspace's columns. Only the team's lead and workspace owners and " +
			"admins can change them, and destroy this resource; a workspace guest never can, even as the lead. " +
			"Changing them doesn't move the teamspace's `lock_version`.\n\n" +
			"## Destroying\n\n" +
			"Destroying this resource puts the board back to one column per status. It clears the team's whole " +
			"column list, statuses this token can't see included, so everyone's board goes back to one column per " +
			"status. Replacing the resource (changing `teamspace_id`) does the same to the old team's board. If " +
			"someone saves the board's columns at that moment, Flightdeck refuses the reset and nothing is reset; run " +
			"the destroy again.\n\n" +
			"## Importing\n\n" +
			"Import by teamspace id: `terraform import flightdeck_teamspace_board_columns.platform 12`. An import " +
			"takes every column on the board as managed, so if your configuration lists fewer, the first plan shows " +
			"the rest leaving `columns`. Applying it changes nothing on the board only when the columns your " +
			"configuration leaves out are the ones Flightdeck would add anyway; otherwise it replaces them with those.",
		Attributes: boardColumnsAttributes(k,
			schema.Int64Attribute{
				MarkdownDescription: "Id of the teamspace whose board this is. Changing it replaces the resource: the old " +
					"team's board goes back to one column per status, for everyone.",
				Required:      true,
				Validators:    []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			schema.ListAttribute{
				MarkdownDescription: "Names of the statuses in the column, in order, matched ignoring case and the space " +
					"around them. A card dropped on the column lands in the first one its project has. Each must name a " +
					"state in one of the team's projects, and each status may be in only one column.",
				ElementType: types.StringType,
				Required:    true,
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.ValueStringsAre(notBlank("name a status"), plainText{}),
				},
			},
			schema.ListAttribute{
				MarkdownDescription: "Names of the statuses in the column, in order, spelled the way Flightdeck shows them.",
				ElementType:         types.StringType,
				Computed:            true,
			},
			"The columns you manage, in board order. A status no column lists gets a column of its own, which isn't "+
				"part of this list. See above for what that means for plans.",
			"The whole board as Flightdeck shows it to this token, in order: your columns, and a column for each status "+
				"they leave out. Every status of the team's projects the token can read is in exactly one column."),
	}
}
