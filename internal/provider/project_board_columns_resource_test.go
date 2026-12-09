package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/CruGlobal/terraform-provider-flightdeck/internal/client"
	"github.com/CruGlobal/terraform-provider-flightdeck/internal/flightdecktest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const projectBoardRes = "flightdeck_project_board_columns.test"

// projectBoardStates is a project with two states of its own, Review and QA,
// both in the started group, beside the five every project starts with.
func projectBoardStates(env *testEnv, identifier string) string {
	return projectFixture(env, identifier) + `
resource "flightdeck_state" "review" {
  project_id = flightdeck_project.parent.id
  name       = "Review"
  group      = "started"
}

resource "flightdeck_state" "qa" {
  project_id = flightdeck_project.parent.id
  name       = "QA"
  group      = "started"
}
`
}

func projectBoardConfig(env *testEnv, identifier, columns string) string {
	return projectBoardStates(env, identifier) + fmt.Sprintf(`
resource "flightdeck_project_board_columns" "test" {
  project_id = flightdeck_project.parent.id
  columns = %s
}
`, columns)
}

// testClient is a client on the test's backend, for checking or changing
// something the way another Flightdeck user would.
func testClient(env *testEnv) (*client.Client, error) {
	return client.New(env.endpoint, env.token)
}

// checkProjectBoard checks a project's board on the server.
func checkProjectBoard(env *testEnv, projectID *string, check func(*client.ProjectBoardColumns) error) resource.TestCheckFunc {
	return func(*terraform.State) error {
		c, err := testClient(env)
		if err != nil {
			return err
		}
		board, err := c.GetProjectBoardColumns(context.Background(), mustInt(*projectID))
		if err != nil {
			return err
		}
		return check(board)
	}
}

// checkProjectBoardByName checks a project's whole board on the server, each
// column written as its states' names, after "<name>: " when it has a name of
// its own: "Review: Review, QA", or "Backlog".
func checkProjectBoardByName(env *testEnv, projectID *string, want ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		c, err := testClient(env)
		if err != nil {
			return err
		}
		ctx := context.Background()
		states, err := c.ListStates(ctx, mustInt(*projectID))
		if err != nil {
			return err
		}
		names := map[int64]string{}
		for _, st := range states {
			names[st.ID] = st.Name
		}
		board, err := c.GetProjectBoardColumns(ctx, mustInt(*projectID))
		if err != nil {
			return err
		}
		got := make([]string, len(board.Columns))
		for i, col := range board.Columns {
			members := make([]string, len(col.StateIDs))
			for j, id := range col.StateIDs {
				members[j] = names[id]
			}
			got[i] = strings.Join(members, ", ")
			if col.Name != nil {
				got[i] = *col.Name + ": " + got[i]
			}
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("board = %q, want %q", got, want)
		}
		return nil
	}
}

func TestProjectBoardColumns_lifecycle(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	var projectID, reviewID, qaID string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				// Two states share a column and the project's other five are
				// left out: Flightdeck gives each its own column, In Progress
				// right after Review (same group), the rest at the end.
				Config: projectBoardConfig(env, identifier, `[
    { name = "Review", state_ids = [flightdeck_state.review.id, flightdeck_state.qa.id] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
					captureAttr("flightdeck_state.qa", "id", &qaID),
					resource.TestCheckResourceAttrPair(projectBoardRes, "project_id", "flightdeck_project.parent", "id"),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.0.name", "Review"),
					resource.TestCheckResourceAttrPair(projectBoardRes, "columns.0.state_ids.0", "flightdeck_state.review", "id"),
					resource.TestCheckResourceAttrPair(projectBoardRes, "columns.0.state_ids.1", "flightdeck_state.qa", "id"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.#", "6"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.0.name", "Review"),
					resource.TestCheckNoResourceAttr(projectBoardRes, "all_columns.1.name"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.1.state_ids.#", "1"),
					resource.TestMatchResourceAttr(projectBoardRes, "base_columns", regexMust(`^[0-9a-f]{64}$`)),
					checkProjectBoard(env, &projectID, func(b *client.ProjectBoardColumns) error {
						if !b.Custom || len(b.Columns) != 6 {
							return fmt.Errorf("board = %+v, want a custom list of 6 columns", b)
						}
						return nil
					}),
					checkProjectBoardByName(env, &projectID,
						"Review: Review, QA", "In Progress", "Backlog", "To Do", "Done", "Cancelled"),
				),
			},
			{
				// An import takes the whole board as managed.
				ResourceName:      projectBoardRes,
				ImportState:       true,
				ImportStateIdFunc: func(*terraform.State) (string, error) { return projectID, nil },
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("imported %d instances, want 1", len(states))
					}
					a := states[0].Attributes
					if a["project_id"] != projectID || a["columns.#"] != "6" || a["all_columns.#"] != "6" || a["columns.0.name"] != "Review" {
						return fmt.Errorf("imported %v, want the whole board of project %s in columns", a, projectID)
					}
					return nil
				},
			},
			{
				// Renamed, split and reordered.
				Config: projectBoardConfig(env, identifier, `[
    { name = "Checks", state_ids = [flightdeck_state.qa.id] },
    { state_ids = [flightdeck_state.review.id] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectBoardRes, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "2"),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.0.name", "Checks"),
					resource.TestCheckNoResourceAttr(projectBoardRes, "columns.1.name"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.#", "7"),
					checkProjectBoard(env, &projectID, func(b *client.ProjectBoardColumns) error {
						first := b.Columns[0]
						if first.Name == nil || *first.Name != "Checks" || len(first.StateIDs) != 1 || fmt.Sprint(first.StateIDs[0]) != qaID {
							return fmt.Errorf("first column = %+v, want Checks holding QA (%s)", first, qaID)
						}
						return nil
					}),
					// In Progress follows the last column holding a state of
					// its group, now Review's.
					checkProjectBoardByName(env, &projectID,
						"Checks: QA", "Review", "In Progress", "Backlog", "To Do", "Done", "Cancelled"),
				),
			},
			{
				// Destroying it puts the board back to one column per state.
				Config: projectBoardStates(env, identifier),
				Check: checkProjectBoard(env, &projectID, func(b *client.ProjectBoardColumns) error {
					if b.Custom || len(b.Columns) != 7 {
						return fmt.Errorf("board = %+v, want no custom list and 7 columns", b)
					}
					return nil
				}),
			},
		},
	})
}

// The columns Flightdeck adds for the states a configuration leaves out never
// show as a change, a state added later included, while a change someone
// makes to a managed column does, and applying puts it back.
func TestProjectBoardColumns_leftOutStatesShowNoChange(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	columns := `[
    { name = "Review", state_ids = [flightdeck_state.review.id] },
  ]`
	var projectID, reviewID string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardConfig(env, identifier, columns),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.#", "7"),
				),
			},
			{
				// A new state the columns don't list: the board gains a column
				// for it, and this resource plans nothing.
				Config: projectBoardConfig(env, identifier, columns) + `
resource "flightdeck_state" "triage" {
  project_id = flightdeck_project.parent.id
  name       = "Triage"
  group      = "backlog"
}
`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectBoardRes, plancheck.ResourceActionNoop)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				RefreshState: true,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(projectBoardRes, "all_columns.#", "8"),
				),
			},
			{
				// Someone renames the managed column in Flightdeck: the plan
				// shows it, and applying puts the configured name back.
				PreConfig: func() {
					c, err := testClient(env)
					if err != nil {
						t.Fatal(err)
					}
					renamed := "Renamed in the app"
					if _, err := c.SetProjectBoardColumns(context.Background(), mustInt(projectID),
						[]client.ProjectBoardColumn{{Name: &renamed, StateIDs: []int64{mustInt(reviewID)}}}, ""); err != nil {
						t.Fatal(err)
					}
				},
				Config: projectBoardConfig(env, identifier, columns) + `
resource "flightdeck_state" "triage" {
  project_id = flightdeck_project.parent.id
  name       = "Triage"
  group      = "backlog"
}
`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectBoardRes, plancheck.ResourceActionUpdate)},
				},
				Check: checkProjectBoard(env, &projectID, func(b *client.ProjectBoardColumns) error {
					for _, col := range b.Columns {
						if col.Name != nil && *col.Name == "Review" {
							return nil
						}
					}
					return fmt.Errorf("board = %+v, want the Review column back", b)
				}),
			},
		},
	})
}

// A board made outside Terraform is imported whole. The first plan shows the
// columns the configuration leaves out leaving `columns`, and applying it
// writes nothing: those columns are the ones Flightdeck would add anyway.
func TestProjectBoardColumns_importThenApplyChangesNothing(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	full := projectBoardConfig(env, identifier, `[
    { name = "Review", state_ids = [flightdeck_state.review.id, flightdeck_state.qa.id] },
  ]`)
	var projectID, reviewID, qaID, base string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardStates(env, identifier),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
					captureAttr("flightdeck_state.qa", "id", &qaID),
				),
			},
			{
				PreConfig: func() {
					c, err := testClient(env)
					if err != nil {
						t.Fatal(err)
					}
					name := "Review"
					if _, err := c.SetProjectBoardColumns(context.Background(), mustInt(projectID),
						[]client.ProjectBoardColumn{{Name: &name, StateIDs: []int64{mustInt(reviewID), mustInt(qaID)}}}, ""); err != nil {
						t.Fatal(err)
					}
				},
				Config:             full,
				ResourceName:       projectBoardRes,
				ImportState:        true,
				ImportStatePersist: true,
				ImportStateIdFunc:  func(*terraform.State) (string, error) { return projectID, nil },
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					board := importedBoard(states)
					if board == nil || board.Attributes["columns.#"] != "6" {
						return fmt.Errorf("imported %+v, want the whole board (6 columns) in columns", board)
					}
					base = board.Attributes["base_columns"]
					return nil
				},
			},
			{
				Config: full,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectBoardRes, plancheck.ResourceActionUpdate)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "1"),
					// The stored list didn't change, so neither did its digest.
					resource.TestCheckResourceAttrPtr(projectBoardRes, "base_columns", &base),
				),
			},
		},
	})
}

// Someone saves the board between the plan and the apply: the write carries
// the digest from the plan's refresh, Flightdeck refuses it, nothing is
// written over, and the next plan picks the change up.
func TestProjectBoardColumns_staleBaseColumnsIsRefused(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	identifier := randIdentifier()
	var projectID, reviewID string
	theirs := "Someone else's"
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardConfig(env, identifier, `[{ name = "Review", state_ids = [flightdeck_state.review.id] }]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
				),
			},
			{
				PreConfig: func() {
					env.fake.OnNextRequest("PATCH", "/api/v1/projects/"+projectID+"/board-columns", func() {
						env.fake.SetProjectBoardColumnsOutOfBand(mustInt(projectID),
							[]flightdecktest.BoardColumn{{Name: &theirs, StateIDs: []int64{mustInt(reviewID)}}})
					})
				},
				Config:      projectBoardConfig(env, identifier, `[{ name = "Under review", state_ids = [flightdeck_state.review.id] }]`),
				ExpectError: regexMust(`(?s)Board columns of project \d+ changed outside of Terraform.*after\s+Terraform\s+last\s+read\s+them.*nothing\s+was\s+overwritten.*Run\s+.terraform\s+plan.\s+again.*The API said: Someone\s+changed\s+these\s+columns`),
			},
			{
				PreConfig: func() {
					stored := env.fake.ProjectBoardColumns(mustInt(projectID))
					if len(stored) == 0 || stored[0].Name == nil || *stored[0].Name != theirs {
						t.Fatalf("stored = %+v, want their column kept after the refused write", stored)
					}
				},
				// A fresh plan reads their change, and the apply goes through.
				Config: projectBoardConfig(env, identifier, `[{ name = "Under review", state_ids = [flightdeck_state.review.id] }]`),
				Check:  resource.TestCheckResourceAttr(projectBoardRes, "columns.0.name", "Under review"),
			},
		},
	})
}

// A state the project doesn't have is refused before anything is written:
// Flightdeck would drop it without a word.
func TestProjectBoardColumns_unknownStateIsRefusedBeforeWriting(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardConfig(env, identifier, `[
    { name = "Review", state_ids = [flightdeck_state.review.id, 987654321] },
  ]`),
				ExpectError: regexMust(`(?s)Unknown state.*State\s+987654321\s+is\s+not\s+one\s+of\s+project\s+\d+'s\s+states.*nothing\s+was\s+written`),
			},
		},
	})
	if env.fake != nil {
		for _, r := range env.fake.RequestsMatching("PATCH", "/api/v1/projects/") {
			if strings.HasSuffix(r.Path, "/board-columns") {
				t.Errorf("the board was written (%s %s) despite the unknown state", r.Method, r.Path)
			}
		}
	}
}

func TestProjectBoardColumns_planTimeValidation(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	cases := []struct{ columns, want string }{
		// The states exist by now, so Terraform knows their ids at plan time
		// and the check sees through the references.
		{`[{ state_ids = [flightdeck_state.review.id] }, { state_ids = [flightdeck_state.qa.id, flightdeck_state.review.id] }]`,
			`(?s)A state is listed twice.*already\s+in\s+column\s+1.*List\s+each\s+state\s+once`},
		{`[{ state_ids = [5, 5] }]`, `(?s)A state is listed twice.*5\s+is\s+already\s+in\s+this\s+column`},
		{`[]`, `(?s)Attribute columns list must contain at least 1 elements`},
		{`[{ state_ids = [] }]`, `(?s)state_ids list must contain at least 1 elements`},
		{`[{ name = "  ", state_ids = [5] }]`, `(?s)Blank value.*leave\s+.name.\s+out`},
		{`[{ name = "\t\u000b\u000c ", state_ids = [5] }]`, `(?s)Blank value.*leave\s+.name.\s+out`},
		{`[{ name = "Two\nlines", state_ids = [5] }]`, `(?s)Line break in a column name`},
		{fmt.Sprintf(`[{ name = %q, state_ids = [5] }]`, strings.Repeat("x", 101)), `(?s)Value too long.*at\s+most\s+100`},
		{`[{ state_ids = [0] }]`, `(?s)must be at least 1`},
	}
	steps := []resource.TestStep{{Config: projectBoardStates(env, identifier)}}
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      projectBoardConfig(env, identifier, c.columns),
			PlanOnly:    true,
			ExpectError: regexMust(c.want),
		})
	}
	// The destroy at the end runs with the last step's configuration, so end
	// on a valid one.
	steps = append(steps, resource.TestStep{Config: projectBoardStates(env, identifier), PlanOnly: true})
	runTest(t, resource.TestCase{Steps: steps})
}

// Changing the columns needs manage_structure on the project.
func TestProjectBoardColumns_needsTheRightToManageStructure(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	identifier := randIdentifier()
	var projectID string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardStates(env, identifier),
				Check:  captureAttr("flightdeck_project.parent", "id", &projectID),
			},
			{
				PreConfig: func() { env.fake.SetProjectAccess(mustInt(projectID), flightdecktest.ProjectAccessReadOnly) },
				Config:    projectBoardConfig(env, identifier, `[{ state_ids = [flightdeck_state.review.id] }]`),
				ExpectError: regexMust(`(?s)This token can't change the board columns of project \d+.*right\s+to\s+manage\s+the\s+project's\s+structure.*` +
					`Nothing\s+was\s+written.*missing\s+capability:\s+manage_structure`),
			},
			{
				PreConfig: func() { env.fake.SetProjectAccess(mustInt(projectID), flightdecktest.ProjectAccessAdmin) },
				Config:    projectBoardStates(env, identifier),
			},
		},
	})
}

// importedBoard picks the board out of the states an import step hands its
// check: with ImportStatePersist that is every resource in the state.
func importedBoard(states []*terraform.InstanceState) *terraform.InstanceState {
	for _, st := range states {
		if _, ok := st.Attributes["base_columns"]; ok {
			return st
		}
	}
	return nil
}

// The first attempt at an update lands but its answer is lost, and the retry
// is refused as stale, the way a retry that overlaps the first attempt is.
// The error says Flightdeck may already have the change instead of blaming
// someone else, and the next plan shows it does.
func TestProjectBoardColumns_retryRefusedAfterItsOwnFirstAttemptLanded(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	identifier := randIdentifier()
	var projectID string
	updated := projectBoardConfig(env, identifier, `[{ name = "Under review", state_ids = [flightdeck_state.review.id] }]`)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardConfig(env, identifier, `[{ name = "Review", state_ids = [flightdeck_state.review.id] }]`),
				Check:  captureAttr("flightdeck_project.parent", "id", &projectID),
			},
			{
				PreConfig: func() {
					path := "/api/v1/projects/" + projectID + "/board-columns"
					// The first PATCH is served and its answer dropped; the
					// retry is refused as stale.
					env.fake.DropNextResponse("PATCH", "/board-columns")
					env.fake.OnNextRequest("PATCH", path, func() {})
					env.fake.OnNextRequest("PATCH", path, func() {
						env.fake.RefuseNext("PATCH", "/board-columns", 409, "stale_object",
							"Someone changed these columns while you were editing. Cancel to load their change, then make yours again.")
					})
				},
				Config: updated,
				ExpectError: regexMust(`(?s)Board columns of project \d+ may already have this change.*` +
					`An\s+earlier\s+attempt\s+at\s+this\s+write.*got\s+no\s+answer.*refused\s+the\s+retry\s+as\s+stale.*` +
					`Flightdeck\s+may\s+already\s+have\s+this\s+change.*Run\s+.terraform\s+plan.\s+again.*The\s+API\s+said:`),
			},
			{
				PreConfig: func() {
					stored := env.fake.ProjectBoardColumns(mustInt(projectID))
					if len(stored) == 0 || stored[0].Name == nil || *stored[0].Name != "Under review" {
						t.Fatalf("stored = %+v, want the first attempt's Under review column", stored)
					}
					if n := len(env.fake.RequestsMatching("PATCH", "/api/v1/projects/"+projectID+"/board-columns")); n != 3 {
						t.Fatalf("sent %d PATCHes, want 3: the create, the update's first attempt and one retry", n)
					}
				},
				// The plan the error points to (which refreshes first) shows
				// nothing left to do.
				RefreshState: true,
				Check:        resource.TestCheckResourceAttr(projectBoardRes, "columns.0.name", "Under review"),
			},
		},
	})
}

// A state someone moves into a managed column shows as drift, and a refresh
// saves it into `columns`. Once they move it back out, nothing is left to do:
// the managed states are the ones the last apply wrote, not whatever
// `columns` held after a refresh.
func TestProjectBoardColumns_driftSavedByARefreshDoesNotBecomeManaged(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	config := projectBoardConfig(env, identifier, `[{ name = "Review", state_ids = [flightdeck_state.review.id] }]`)
	var projectID, reviewID, qaID string
	save := func(columns ...client.ProjectBoardColumn) {
		c, err := testClient(env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.SetProjectBoardColumns(context.Background(), mustInt(projectID), columns, ""); err != nil {
			t.Fatal(err)
		}
	}
	name := "Review"
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
					captureAttr("flightdeck_state.qa", "id", &qaID),
				),
			},
			{
				// QA moved into the Review column: drift, and the refresh
				// saves it.
				PreConfig: func() {
					save(client.ProjectBoardColumn{Name: &name, StateIDs: []int64{mustInt(reviewID), mustInt(qaID)}})
				},
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check:              resource.TestCheckResourceAttr(projectBoardRes, "columns.0.state_ids.#", "2"),
			},
			{
				// QA moved back out, to a column Flightdeck places for it.
				PreConfig: func() {
					save(client.ProjectBoardColumn{Name: &name, StateIDs: []int64{mustInt(reviewID)}})
				},
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectBoardRes, plancheck.ResourceActionNoop)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.0.state_ids.#", "1"),
				),
			},
		},
	})
}

// A create writes against the board it just read, so a save someone makes
// between that read and the write is kept: the create is refused instead of
// writing over it.
func TestProjectBoardColumns_createSendsTheBoardItRead(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	identifier := randIdentifier()
	var projectID, reviewID string
	theirs := "Someone else's"
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardStates(env, identifier),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					captureAttr("flightdeck_state.review", "id", &reviewID),
				),
			},
			{
				PreConfig: func() {
					env.fake.OnNextRequest("PATCH", "/api/v1/projects/"+projectID+"/board-columns", func() {
						env.fake.SetProjectBoardColumnsOutOfBand(mustInt(projectID),
							[]flightdecktest.BoardColumn{{Name: &theirs, StateIDs: []int64{mustInt(reviewID)}}})
					})
				},
				Config: projectBoardConfig(env, identifier, `[{ name = "Review", state_ids = [flightdeck_state.review.id] }]`),
				ExpectError: regexMust(`(?s)Board columns of project \d+ changed outside of Terraform.*` +
					`while\s+Terraform\s+was\s+writing\s+them.*nothing\s+was\s+overwritten`),
			},
			{
				PreConfig: func() {
					stored := env.fake.ProjectBoardColumns(mustInt(projectID))
					if len(stored) == 0 || stored[0].Name == nil || *stored[0].Name != theirs {
						t.Fatalf("stored = %+v, want their column kept after the refused create", stored)
					}
				},
				Config: projectBoardStates(env, identifier),
			},
		},
	})
}

// fakeProjectBoard is a project on the fake with a Review state, and a
// configuration naming both by id, for tests that change the project behind
// Terraform's back.
func fakeProjectBoard(t *testing.T, env *testEnv) (projectID int64, config string) {
	t.Helper()
	p := env.fake.AddProject("Board project", randIdentifier())
	review := env.fake.AddState(p.ID, "Review", "started")
	return p.ID, env.providerConfig() + fmt.Sprintf(`
resource "flightdeck_project_board_columns" "test" {
  project_id = %d
  columns    = [{ name = "Review", state_ids = [%d] }]
}
`, p.ID, review)
}

// A project the token can no longer reach (deleted, or hidden from it) takes
// its board columns out of state, and the next plan offers to create them.
func TestProjectBoardColumns_goneProjectLeavesState(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	projectID, config := fakeProjectBoard(t, env)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig:          func() { env.fake.DeleteProjectOutOfBand(projectID) },
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check: func(s *terraform.State) error {
					if _, ok := s.RootModule().Resources[projectBoardRes]; ok {
						return fmt.Errorf("%s is still in state after Flightdeck answered 404", projectBoardRes)
					}
					return nil
				},
			},
		},
	})
}

// A board that is gone by the time it is reset is already as good as reset:
// a 404 on destroy counts as done.
func TestProjectBoardColumns_resetOfAGoneBoardSucceeds(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	projectID, config := fakeProjectBoard(t, env)
	path := fmt.Sprintf("/api/v1/projects/%d/board-columns", projectID)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() { env.fake.RefuseNext("PATCH", path, 404, "not_found", "Not found") },
				Config:    env.providerConfig(),
				Check: func(s *terraform.State) error {
					if _, ok := s.RootModule().Resources[projectBoardRes]; ok {
						return fmt.Errorf("%s is still in state after its destroy", projectBoardRes)
					}
					reqs := env.fake.RequestsMatching("PATCH", path)
					if len(reqs) == 0 || reqs[len(reqs)-1].Status != 404 {
						return fmt.Errorf("the reset was not answered 404 (%d PATCHes)", len(reqs))
					}
					return nil
				},
			},
		},
	})
}

// Someone saves the board while Terraform is resetting it: the reset is
// refused, nothing is reset, the error says to run the destroy again, and
// running it again works.
func TestProjectBoardColumns_resetRefusedAsStaleSaysRunItAgain(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	projectID, config := fakeProjectBoard(t, env)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					env.fake.RefuseNext("PATCH", fmt.Sprintf("/api/v1/projects/%d/board-columns", projectID), 409, "stale_object",
						"Someone changed these columns while you were editing. Cancel to load their change, then make yours again.")
				},
				Config: env.providerConfig(),
				ExpectError: regexMust(`(?s)Board columns of project \d+ changed while Terraform was resetting them.*` +
					`Someone\s+saved.*while\s+Terraform\s+was\s+resetting\s+them.*nothing\s+was\s+reset.*` +
					`Run\s+the\s+destroy\s+again.*The\s+API\s+said:\s+Someone\s+changed`),
			},
			{
				PreConfig: func() {
					if env.fake.ProjectBoardColumns(projectID) == nil {
						t.Fatal("the board was reset despite the refusal")
					}
				},
				Config: env.providerConfig(),
				Check: func(*terraform.State) error {
					if got := env.fake.ProjectBoardColumns(projectID); got != nil {
						return fmt.Errorf("stored = %+v after the second destroy, want the board reset", got)
					}
					return nil
				},
			},
		},
	})
}

// A reset whose answer is lost is sent again, and the retry is refused as
// stale, the way a retry that overlaps the first attempt is. The error says
// the board may already be reset, not that someone else saved it, and
// running the destroy again finishes it.
func TestProjectBoardColumns_resetRetryRefusedAfterItsOwnFirstAttempt(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	projectID, config := fakeProjectBoard(t, env)
	path := fmt.Sprintf("/api/v1/projects/%d/board-columns", projectID)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config},
			{
				PreConfig: func() {
					env.fake.DropNextResponse("PATCH", "/board-columns")
					env.fake.OnNextRequest("PATCH", path, func() {})
					env.fake.OnNextRequest("PATCH", path, func() {
						env.fake.RefuseNext("PATCH", "/board-columns", 409, "stale_object",
							"Someone changed these columns while you were editing. Cancel to load their change, then make yours again.")
					})
				},
				Config: env.providerConfig(),
				ExpectError: regexMust(`(?s)Board columns of project \d+ may already be reset.*` +
					`An\s+earlier\s+attempt\s+at\s+resetting.*got\s+no\s+answer.*refused\s+the\s+retry\s+as\s+stale.*` +
					`may\s+have\s+reset\s+the\s+board\s+already.*Run\s+the\s+destroy\s+again`),
			},
			{
				PreConfig: func() {
					if got := env.fake.ProjectBoardColumns(projectID); got != nil {
						t.Fatalf("stored = %+v, want the first attempt's reset to have landed", got)
					}
				},
				Config: env.providerConfig(),
				Check: func(s *terraform.State) error {
					if _, ok := s.RootModule().Resources[projectBoardRes]; ok {
						return fmt.Errorf("%s is still in state after the second destroy", projectBoardRes)
					}
					return nil
				},
			},
		},
	})
}

// Flightdeck strips only ASCII white space and NUL from a column name before
// asking whether it is blank, the way Ruby's strip does. A name of other blank
// space (a no-break space, U+3000, NEL) is a name: it is written, read back
// as written, and plans nothing more.
func TestProjectBoardColumns_nameOfOtherBlankSpaceIsKept(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	var projectID string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: projectBoardConfig(env, identifier, `[
    { name = "\u00a0", state_ids = [flightdeck_state.review.id] },
    { name = "\u3000\u0085", state_ids = [flightdeck_state.qa.id] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_project.parent", "id", &projectID),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.0.name", "\u00a0"),
					resource.TestCheckResourceAttr(projectBoardRes, "columns.1.name", "\u3000\u0085"),
					checkProjectBoard(env, &projectID, func(b *client.ProjectBoardColumns) error {
						if b.Columns[0].Name == nil || *b.Columns[0].Name != "\u00a0" ||
							b.Columns[1].Name == nil || *b.Columns[1].Name != "\u3000\u0085" {
							return fmt.Errorf("board = %+v, want both names stored as written", b.Columns[:2])
						}
						return nil
					}),
				),
			},
		},
	})
}
