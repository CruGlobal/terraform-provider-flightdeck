package provider

import (
	"context"
	"fmt"
	"strconv"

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

// NewProjectBoardColumnsResource returns the flightdeck_project_board_columns resource.
func NewProjectBoardColumnsResource() resource.Resource {
	return &boardColumnsResource[int64]{kind: projectBoardKind}
}

var projectBoardKind = &boardKind[int64]{
	typeSuffix: "_project_board_columns",
	ownerAttr:  "project_id",
	ownerNoun:  "project",
	keyAttr:    "state_ids",
	keyNoun:    "state",
	keyType:    types.Int64Type,
	keyValue:   func(id int64) attr.Value { return types.Int64Value(id) },
	keyFrom: func(v attr.Value) (int64, bool) {
		id, ok := v.(types.Int64)
		if !ok || id.IsNull() || id.IsUnknown() {
			return 0, false
		}
		return id.ValueInt64(), true
	},
	match:  func(id int64) string { return strconv.FormatInt(id, 10) },
	show:   func(id int64) string { return strconv.FormatInt(id, 10) },
	schema: projectBoardColumnsSchema,
	get: func(ctx context.Context, c *client.Client, id int64) (*boardRead[int64], error) {
		got, err := c.GetProjectBoardColumns(ctx, id)
		if err != nil {
			return nil, err
		}
		return projectBoardRead(got), nil
	},
	set: func(ctx context.Context, c *client.Client, id int64, cols []boardColumn[int64], base string) (*boardRead[int64], error) {
		body := make([]client.ProjectBoardColumn, len(cols))
		for i, col := range cols {
			body[i] = client.ProjectBoardColumn{Name: col.Name, StateIDs: col.Keys}
		}
		got, err := c.SetProjectBoardColumns(ctx, id, body, base)
		if err != nil {
			return nil, err
		}
		return projectBoardRead(got), nil
	},
	reset: func(ctx context.Context, c *client.Client, id int64) error {
		return c.ResetProjectBoardColumns(ctx, id)
	},
	gone: func(ctx context.Context, c *client.Client, resp *resource.ReadResponse, id int64) {
		removeGone(ctx, c, resp, id, fmt.Sprintf("the board columns of project %d", id), strconv.FormatInt(id, 10))
	},
	unknownKey: func(id, state int64) string {
		return fmt.Sprintf("State %d is not one of project %d's states. Flightdeck would drop it, so the board would never "+
			"match this configuration, and nothing was written. Check the id. To use a state this configuration creates, "+
			"set the id from its resource, for example `flightdeck_state.review.id`, so Terraform creates the state first.",
			state, id)
	},
	refused: func(id int64) string {
		return fmt.Sprintf("Changing the board columns of project %d needs the right to manage the project's structure, "+
			"the same right adding a state needs, and this token's user doesn't have it there.", id)
	},
}

func projectBoardRead(b *client.ProjectBoardColumns) *boardRead[int64] {
	cols := make([]boardColumn[int64], len(b.Columns))
	for i, c := range b.Columns {
		cols[i] = boardColumn[int64]{Name: c.Name, Keys: append([]int64(nil), c.StateIDs...)}
	}
	return &boardRead[int64]{Columns: cols, Base: b.BaseColumns}
}

func projectBoardColumnsSchema(k *boardKind[int64]) schema.Schema {
	return schema.Schema{
		MarkdownDescription: "Manages the columns of a Flightdeck project's board. A board can put several states in one " +
			"column, and give a column a name of its own. A project has one column list, so the project is this " +
			"resource's identity: declare it once per project.\n\n" +
			"## Which columns Terraform manages\n\n" +
			"`columns` lists the columns you manage, in board order. You don't have to place every state. Flightdeck " +
			"gives each state that no column lists a column of its own, right after the last column holding a state of " +
			"the same group, or at the end if there is none. That goes for states added later in Flightdeck too. Those " +
			"columns aren't in `columns`, so they never show up as a change in a plan; `all_columns` shows the whole " +
			"board, theirs included.\n\n" +
			"A change made in Flightdeck to a column you manage shows up in the next plan, and applying puts your " +
			"columns back: renaming it, moving a state into or out of it, or changing the order of your columns " +
			"relative to each other. Moving one of your columns among the columns Flightdeck added doesn't show up, " +
			"since `columns` leaves those out. A change to a column Flightdeck added doesn't show up either.\n\n" +
			"Any write of this board's columns (a create, an update, or the apply after an import) sends `columns` " +
			"alone, so it replaces every column made in Flightdeck out of states `columns` leaves out with the " +
			"columns Flightdeck adds: one per state, placed as above. To keep a column the way you want it, list it " +
			"in `columns`.\n\n" +
			"List each state once. Before it writes, the provider reads the board and stops, writing nothing, if " +
			"`columns` names a state the project doesn't have: Flightdeck would drop it, and every plan after would " +
			"show the change again. To use a state the same configuration creates, set its id from the resource " +
			"(`flightdeck_state.review.id`), so Terraform creates the state first.\n\n" +
			"## Changes made at the same time\n\n" +
			"Board columns have no `lock_version`. Each read records `base_columns`, a digest of the stored list, and " +
			"each change sends it back. If someone saved this board's columns in Flightdeck after Terraform last read " +
			"them, Flightdeck refuses the change and nothing is written over. Run `terraform plan` again to see their " +
			"change, then apply. A change that leaves the board as it is never fails this way. A change whose answer " +
			"is lost (a timeout, a dropped connection) is sent again: a repeat of one that already landed changes " +
			"nothing, but a repeat that overlaps the first attempt can be refused this way, and the error then says " +
			"Flightdeck may already have the change.\n\n" +
			"## Permissions\n\n" +
			"Reading the columns needs the right to read the project. Changing them, and destroying this resource, " +
			"needs the right to manage the project's structure, the same right adding a state needs. Board columns " +
			"are a display setting: changing them doesn't move the project's `lock_version`, and works the same on a " +
			"project marked `terraform_managed`.\n\n" +
			"## Destroying\n\n" +
			"Destroying this resource puts the board back to one column per state. If someone saves the board's " +
			"columns at that moment, Flightdeck refuses the reset and nothing is reset; run the destroy again.\n\n" +
			"## Importing\n\n" +
			"Import by project id: `terraform import flightdeck_project_board_columns.app 42`. An import takes every " +
			"column on the board as managed, so if your configuration lists fewer, the first plan shows the rest " +
			"leaving `columns`. Applying it changes nothing on the board only when the columns your configuration " +
			"leaves out are the ones Flightdeck would add anyway; otherwise it replaces them with those.",
		Attributes: boardColumnsAttributes(k,
			schema.Int64Attribute{
				MarkdownDescription: "Id of the project whose board this is. Changing it replaces the resource: the old " +
					"project's board goes back to one column per state.",
				Required:      true,
				Validators:    []validator.Int64{int64validator.AtLeast(1)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			schema.ListAttribute{
				MarkdownDescription: "Ids of the states in the column, in order. A card dropped on the column lands in " +
					"the first. Each must be one of the project's states, and each state may be in only one column.",
				ElementType: types.Int64Type,
				Required:    true,
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.ValueInt64sAre(int64validator.AtLeast(1)),
				},
			},
			schema.ListAttribute{
				MarkdownDescription: "Ids of the states in the column, in order.",
				ElementType:         types.Int64Type,
				Computed:            true,
			},
			"The columns you manage, in board order. A state no column lists gets a column of its own, which isn't "+
				"part of this list. See above for what that means for plans.",
			"The whole board as Flightdeck shows it, in order: your columns, and a column for each state they leave "+
				"out. Every state of the project is in exactly one column."),
	}
}
