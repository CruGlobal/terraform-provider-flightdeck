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

const teamspaceBoardRes = "flightdeck_teamspace_board_columns.test"

// teamspaceBoardBase is a project with a Review state of its own, a team, and
// the link that puts the project's states on the team's board. extra is more
// configuration to add, such as another state.
func teamspaceBoardBase(env *testEnv, identifier, team, extra string) string {
	return projectFixture(env, identifier) + fmt.Sprintf(`
resource "flightdeck_state" "review" {
  project_id = flightdeck_project.parent.id
  name       = "Review"
  group      = "started"
}

resource "flightdeck_teamspace" "team" {
  name = %q
}

resource "flightdeck_teamspace_project" "link" {
  teamspace_id = flightdeck_teamspace.team.id
  project_id   = flightdeck_project.parent.id
}
%s`, team, extra)
}

func teamspaceBoardConfig(env *testEnv, identifier, team, extra, columns string) string {
	return teamspaceBoardBase(env, identifier, team, extra) + fmt.Sprintf(`
resource "flightdeck_teamspace_board_columns" "test" {
  teamspace_id = flightdeck_teamspace.team.id
  columns      = %s

  # The team's statuses come from its projects, so link the project first.
  depends_on = [flightdeck_teamspace_project.link]
}
`, columns)
}

// checkTeamspaceBoard checks a team's board on the server.
func checkTeamspaceBoard(env *testEnv, teamID *string, check func(*client.TeamspaceBoardColumns) error) resource.TestCheckFunc {
	return func(*terraform.State) error {
		c, err := testClient(env)
		if err != nil {
			return err
		}
		board, err := c.GetTeamspaceBoardColumns(context.Background(), mustInt(*teamID))
		if err != nil {
			return err
		}
		return check(board)
	}
}

func TestTeamspaceBoardColumns_lifecycle(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	identifier := randIdentifier()
	team := randName("Board")
	var teamID string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				// "in progress" names the project's In Progress state in
				// another case, and the Review state comes from its resource.
				// The project's other four states are left out, so each gets
				// its own column.
				Config: teamspaceBoardConfig(env, identifier, team, "", `[
    { name = "Doing", state_names = ["in progress", flightdeck_state.review.name] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr("flightdeck_teamspace.team", "id", &teamID),
					resource.TestCheckResourceAttrPair(teamspaceBoardRes, "teamspace_id", "flightdeck_teamspace.team", "id"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.name", "Doing"),
					// The configuration's spelling is kept, so there is no diff.
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.state_names.0", "in progress"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.state_names.1", "Review"),
					// all_columns shows Flightdeck's spelling and the whole board.
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.#", "5"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.name", "Doing"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.0", "In Progress"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.1", "Review"),
					resource.TestCheckNoResourceAttr(teamspaceBoardRes, "all_columns.1.name"),
					resource.TestMatchResourceAttr(teamspaceBoardRes, "base_columns", regexMust(`^[0-9a-f]{64}$`)),
					checkTeamspaceBoard(env, &teamID, func(b *client.TeamspaceBoardColumns) error {
						if !b.Custom || len(b.Columns) != 5 {
							return fmt.Errorf("board = %+v, want a custom list of 5 columns", b)
						}
						return nil
					}),
				),
			},
			{
				// A new state on the project is a new status on the team's
				// board. The configuration leaves it out, so nothing changes.
				Config: teamspaceBoardConfig(env, identifier, team, `
resource "flightdeck_state" "triage" {
  project_id = flightdeck_project.parent.id
  name       = "Triage"
  group      = "unstarted"
}
`, `[
    { name = "Doing", state_names = ["in progress", flightdeck_state.review.name] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(teamspaceBoardRes, plancheck.ResourceActionNoop)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// The refresh shows the new status on the board.
				RefreshState: true,
				Check:        resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.#", "6"),
			},
			{
				// An import takes the whole board as managed.
				ResourceName:      teamspaceBoardRes,
				ImportState:       true,
				ImportStateIdFunc: func(*terraform.State) (string, error) { return teamID, nil },
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("imported %d instances, want 1", len(states))
					}
					a := states[0].Attributes
					if a["teamspace_id"] != teamID || a["columns.#"] != "6" || a["columns.0.state_names.0"] != "In Progress" {
						return fmt.Errorf("imported %v, want the whole board of teamspace %s in columns", a, teamID)
					}
					return nil
				},
			},
			{
				// Split and renamed.
				Config: teamspaceBoardConfig(env, identifier, team, "", `[
    { name = "Checks", state_names = [flightdeck_state.review.name] },
    { state_names = ["In Progress"] },
  ]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(teamspaceBoardRes, plancheck.ResourceActionUpdate)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.#", "2"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.name", "Checks"),
					resource.TestCheckNoResourceAttr(teamspaceBoardRes, "columns.1.name"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.#", "6"),
					checkTeamspaceBoard(env, &teamID, func(b *client.TeamspaceBoardColumns) error {
						if len(b.Columns) < 2 || b.Columns[0].Name == nil || *b.Columns[0].Name != "Checks" ||
							!slices.Equal(b.Columns[0].StateNames, []string{"Review"}) {
							return fmt.Errorf("board = %+v, want Checks first, holding Review", b)
						}
						return nil
					}),
				),
			},
			{
				// Removing the resource puts the board back to one column per
				// status, and leaves the team and its projects alone.
				Config: teamspaceBoardBase(env, identifier, team, ""),
				Check: checkTeamspaceBoard(env, &teamID, func(b *client.TeamspaceBoardColumns) error {
					if b.Custom || len(b.Columns) != 6 {
						return fmt.Errorf("board = %+v, want the default board of 6 columns", b)
					}
					return nil
				}),
			},
		},
	})
}

// fakeTeamBoard is a team on the fake with one linked project, for tests that
// set who the token's user is.
func fakeTeamBoard(t *testing.T, env *testEnv) (teamID int64, config func(columns string) string) {
	t.Helper()
	p := env.fake.AddProject("Board project", randIdentifier())
	teamID = env.fake.AddTeamspace(randName("Board"))
	env.fake.SetTeamspaceProjectOutOfBand(teamID, p.ID, true)
	return teamID, func(columns string) string {
		return env.providerConfig() + fmt.Sprintf(`
resource "flightdeck_teamspace_board_columns" "test" {
  teamspace_id = %d
  columns      = %s
}
`, teamID, columns)
	}
}

// A member who isn't the team's lead or a workspace admin can read the board
// but not change it, and is told who can.
func TestTeamspaceBoardColumns_nonLeadMemberIsRefused(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	teamID, config := fakeTeamBoard(t, env)
	env.fake.SetWorkspaceAdmin(false)
	t.Cleanup(func() { env.fake.SetWorkspaceAdmin(true) })
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: config(`[{ name = "Doing", state_names = ["In Progress"] }]`),
				ExpectError: regexMust(`(?s)This token can't change the board columns of teamspace \d+.*` +
					`Only\s+the\s+lead\s+of\s+teamspace\s+\d+\s+and\s+workspace\s+owners\s+and\s+admins.*` +
					`lead_id.*Nothing\s+was\s+written.*The\s+API\s+said:\s+Only\s+the\s+teamspace's\s+lead`),
			},
		},
	})
	if got := env.fake.TeamspaceBoardColumns(teamID); got != nil {
		t.Errorf("stored columns = %+v after a refused write, want none", got)
	}
}

// The team's lead can change the board without being a workspace admin, but
// not while a workspace guest, even as the lead.
func TestTeamspaceBoardColumns_leadCanWriteButNotAsAGuest(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	teamID, config := fakeTeamBoard(t, env)
	me := env.fake.Members()[0].ID
	env.fake.EditTeamspaceOutOfBand(teamID, func(ts *flightdecktest.Teamspace) { ts.LeadID = &me })
	env.fake.SetWorkspaceAdmin(false)
	t.Cleanup(func() {
		env.fake.SetWorkspaceAdmin(true)
		env.fake.SetWorkspaceGuest(false)
	})
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: config(`[{ name = "Doing", state_names = ["In Progress"] }]`),
				Check:  resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.name", "Doing"),
			},
			{
				PreConfig:   func() { env.fake.SetWorkspaceGuest(true) },
				Config:      config(`[{ name = "Working", state_names = ["In Progress"] }]`),
				ExpectError: regexMust(`(?s)This token can't change the board columns of teamspace \d+.*a\s+workspace\s+guest\s+never\s+can`),
			},
			{
				// Back to a member, the lead can write again, and the destroy
				// at the end can reset the board.
				PreConfig: func() { env.fake.SetWorkspaceGuest(false) },
				Config:    config(`[{ name = "Working", state_names = ["In Progress"] }]`),
				Check:     resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.name", "Working"),
			},
		},
	})
	if got := env.fake.TeamspaceBoardColumns(teamID); got != nil {
		t.Errorf("stored columns = %+v after destroy, want the board reset", got)
	}
}

// Someone saves the team's board between the plan and the apply: the write is
// refused and says so, and nothing they saved is lost.
func TestTeamspaceBoardColumns_staleBaseColumnsIsRefused(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	teamID, config := fakeTeamBoard(t, env)
	theirs := "Someone else's"
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config(`[{ name = "Doing", state_names = ["In Progress"] }]`)},
			{
				PreConfig: func() {
					env.fake.OnNextRequest("PATCH", fmt.Sprintf("/api/v1/teamspaces/%d/board-columns", teamID), func() {
						env.fake.SetTeamspaceBoardColumnsOutOfBand(teamID,
							[]flightdecktest.BoardColumn{{Name: &theirs, StateNames: []string{"In Progress"}}})
					})
				},
				Config: config(`[{ name = "Working", state_names = ["In Progress"] }]`),
				ExpectError: regexMust(`(?s)Board columns of teamspace \d+ changed outside of Terraform.*` +
					`after\s+Terraform\s+last\s+read\s+them.*nothing\s+was\s+overwritten.*Run\s+.terraform\s+plan.\s+again.*` +
					`The API said: Someone\s+changed\s+these\s+columns`),
			},
			{
				PreConfig: func() {
					stored := env.fake.TeamspaceBoardColumns(teamID)
					if len(stored) == 0 || stored[0].Name == nil || *stored[0].Name != theirs {
						t.Fatalf("stored = %+v, want their column kept after the refused write", stored)
					}
				},
				Config: config(`[{ name = "Working", state_names = ["In Progress"] }]`),
				Check:  resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.name", "Working"),
			},
		},
	})
}

// A status none of the team's projects has is refused before anything is
// written: Flightdeck would drop it without a word.
func TestTeamspaceBoardColumns_unknownStatusIsRefusedBeforeWriting(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	teamID, config := fakeTeamBoard(t, env)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: config(`[{ state_names = ["In Progress", "No such status"] }]`),
				ExpectError: regexMust(`(?s)Unknown status.*No\s+project\s+of\s+teamspace\s+\d+\s+that\s+this\s+token\s+can\s+read\s+` +
					`has\s+a\s+state\s+named\s+"No\s+such\s+status".*nothing\s+was\s+written.*depends_on`),
			},
		},
	})
	for _, r := range env.fake.RequestsMatching("PATCH", "/api/v1/teamspaces/") {
		if strings.HasSuffix(r.Path, "/board-columns") {
			t.Errorf("the board was written (%s %s) despite the unknown status", r.Method, r.Path)
		}
	}
	if got := env.fake.TeamspaceBoardColumns(teamID); got != nil {
		t.Errorf("stored columns = %+v, want none", got)
	}
}

// Two spellings of one status in the configuration are one status, the way
// Flightdeck matches them, so the check catches it before any write.
func TestTeamspaceBoardColumns_sameStatusTwiceIsRefused(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	_, config := fakeTeamBoard(t, env)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:      config(`[{ state_names = ["In Progress"] }, { state_names = [" in progress "] }]`),
				PlanOnly:    true,
				ExpectError: regexMust(`(?s)A status is listed twice.*already\s+in\s+column\s+1`),
			},
		},
	})
}

// statusNameMatch matches status names the way Flightdeck's
// TeamspaceWorkItemQuery.normalize_state_name does in Ruby.
func TestStatusNameMatch(t *testing.T) {
	same := [][]string{
		{"In Progress", "in progress", " IN PROGRESS\u00a0", "\u3000in progress\t"},
		// A CR LF or a lone CR is a line feed.
		{"Two\nlines", "two\r\nlines", "TWO\rLINES"},
		// Ruby's downcase gives "i" plus U+0307 for a dotted capital I.
		{"\u0130z", "i\u0307z", "I\u0307Z"},
	}
	for _, names := range same {
		for _, n := range names[1:] {
			if statusNameMatch(n) != statusNameMatch(names[0]) {
				t.Errorf("statusNameMatch(%q) = %q, want it to match %q (%q)", n, statusNameMatch(n), names[0], statusNameMatch(names[0]))
			}
		}
	}
	different := [][2]string{
		{"\u0130z", "iz"},
		{"\u0130z", "Iz"},
		{"Two\nlines", "Two lines"},
	}
	for _, pair := range different {
		if statusNameMatch(pair[0]) == statusNameMatch(pair[1]) {
			t.Errorf("statusNameMatch(%q) and statusNameMatch(%q) are both %q; Flightdeck tells them apart", pair[0], pair[1], statusNameMatch(pair[0]))
		}
	}
}

// A dotted capital I is not a plain one to Flightdeck: a board holding "Iz"
// and "\u0130z" keeps the second out of the columns "iz" manages.
func TestTeamspaceBoardColumns_dottedCapitalIIsAnotherStatus(t *testing.T) {
	k := teamspaceBoardKind
	config := []boardColumn[string]{{Keys: []string{"iz"}}}
	board := []boardColumn[string]{{Keys: []string{"Iz"}}, {Keys: []string{"\u0130z"}}}
	if got := k.managed(board, config); !sameBoardColumns(got, config) {
		t.Errorf("managed = %s, want %s", k.format(got), k.format(config))
	}
}

// The same against the fake: two projects, one with a state named "Iz" and
// one with the same name but a dotted capital I, give the team two statuses,
// and a configuration naming "iz" manages only the first.
func TestTeamspaceBoardColumns_dottedCapitalIOnTheBoard(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	p1 := env.fake.AddProject("Plain", randIdentifier())
	p2 := env.fake.AddProject("Dotted", randIdentifier())
	env.fake.AddState(p1.ID, "Iz", "started")
	env.fake.AddState(p2.ID, "\u0130z", "started")
	teamID := env.fake.AddTeamspace(randName("Board"))
	env.fake.SetTeamspaceProjectOutOfBand(teamID, p1.ID, true)
	env.fake.SetTeamspaceProjectOutOfBand(teamID, p2.ID, true)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: env.providerConfig() + fmt.Sprintf(`
resource "flightdeck_teamspace_board_columns" "test" {
  teamspace_id = %d
  columns      = [{ name = "Plain", state_names = ["iz"] }]
}
`, teamID),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.#", "1"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.state_names.#", "1"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.name", "Plain"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.0", "Iz"),
					// The dotted one is a status of its own, in a column of
					// its own right after Plain, the last column holding a
					// status of its group.
					resource.TestCheckNoResourceAttr(teamspaceBoardRes, "all_columns.1.name"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.1.state_names.#", "1"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.1.state_names.0", "\u0130z"),
				),
			},
		},
	})
}

// A status name holding a line break matches whether the configuration
// writes it with a CR LF or a lone CR, as Flightdeck reads both as a line
// feed.
func TestTeamspaceBoardColumns_lineBreaksInStatusNamesMatch(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	p := env.fake.AddProject("Board project", randIdentifier())
	env.fake.AddState(p.ID, "Two\nlines", "started")
	env.fake.AddState(p.ID, "Another\nOne", "started")
	teamID := env.fake.AddTeamspace(randName("Board"))
	env.fake.SetTeamspaceProjectOutOfBand(teamID, p.ID, true)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: env.providerConfig() + fmt.Sprintf(`
resource "flightdeck_teamspace_board_columns" "test" {
  teamspace_id = %d
  columns      = [
    { name = "Checks", state_names = ["two\r\nlines", "ANOTHER\rONE"] },
  ]
}
`, teamID),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.state_names.0", "two\r\nlines"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "columns.0.state_names.1", "ANOTHER\rONE"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.0", "Two\nlines"),
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.1", "Another\nOne"),
				),
			},
		},
	})
}

// A write by a token that can't read one of the team's projects keeps that
// project's status where the stored list had it, first in its column, and
// the plan settles: the token's board never shows it.
func TestTeamspaceBoardColumns_writeKeepsHiddenStatusInPlace(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	seen := env.fake.AddProject("Seen", randIdentifier())
	unseen := env.fake.AddProject("Unseen", randIdentifier())
	env.fake.AddState(unseen.ID, "Secret", "started")
	teamID := env.fake.AddTeamspace(randName("Board"))
	env.fake.SetTeamspaceProjectOutOfBand(teamID, seen.ID, true)
	env.fake.SetTeamspaceProjectOutOfBand(teamID, unseen.ID, true)
	doing := "Doing"
	env.fake.SetTeamspaceBoardColumnsOutOfBand(teamID,
		[]flightdecktest.BoardColumn{{Name: &doing, StateNames: []string{"Secret", "In Progress"}}})
	env.fake.SetProjectAccess(unseen.ID, flightdecktest.ProjectAccessHidden)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: env.providerConfig() + fmt.Sprintf(`
resource "flightdeck_teamspace_board_columns" "test" {
  teamspace_id = %d
  columns      = [{ name = "Doing", state_names = ["in progress", "to do"] }]
}
`, teamID),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(teamspaceBoardRes, "all_columns.0.state_names.#", "2"),
					func(*terraform.State) error {
						stored := env.fake.TeamspaceBoardColumns(teamID)
						want := []string{"Secret", "In Progress", "To Do"}
						if len(stored) == 0 || !slices.Equal(stored[0].StateNames, want) {
							return fmt.Errorf("stored = %+v, want the first column to hold %q", stored, want)
						}
						return nil
					},
				),
			},
		},
	})
}

// A teamspace deleted in Flightdeck takes its board columns out of state, and
// the next plan offers to create them.
func TestTeamspaceBoardColumns_goneTeamspaceLeavesState(t *testing.T) {
	env := newTestEnv(t, "board_columns")
	env.requireFake(t)
	teamID, config := fakeTeamBoard(t, env)
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config(`[{ name = "Doing", state_names = ["In Progress"] }]`)},
			{
				PreConfig:          func() { env.fake.DeleteTeamspaceOutOfBand(teamID) },
				RefreshState:       true,
				ExpectNonEmptyPlan: true,
				Check: func(s *terraform.State) error {
					if _, ok := s.RootModule().Resources[teamspaceBoardRes]; ok {
						return fmt.Errorf("%s is still in state after Flightdeck answered 404", teamspaceBoardRes)
					}
					return nil
				},
			},
		},
	})
}
