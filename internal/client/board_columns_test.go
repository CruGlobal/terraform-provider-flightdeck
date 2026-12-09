package client

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/CruGlobal/terraform-provider-flightdeck/internal/flightdecktest"
)

// The write's body is exactly what the API takes: columns and base_columns
// under board_columns, base_columns left out when there is none, and a reset
// that sends mode per_status and nothing else.
func TestBoardColumns_requestBodies(t *testing.T) {
	ctx := context.Background()
	fake := flightdecktest.New(t)
	c, err := New(fake.URL, fake.Token())
	if err != nil {
		t.Fatal(err)
	}
	p := fake.AddProject("Board", "BRD")
	board, err := c.GetProjectBoardColumns(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := board.Columns[0].StateIDs
	name := "First"
	if _, err := c.SetProjectBoardColumns(ctx, p.ID, []ProjectBoardColumn{{Name: &name, StateIDs: ids}}, board.BaseColumns); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetProjectBoardColumns(ctx, p.ID, []ProjectBoardColumn{{StateIDs: ids}}, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.ResetProjectBoardColumns(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/projects/%d/board-columns", p.ID)
	var bodies []string
	for _, r := range fake.RequestsMatching("PATCH", path) {
		bodies = append(bodies, string(r.Body))
	}
	want := []string{
		fmt.Sprintf(`{"board_columns":{"base_columns":%q,"columns":[{"name":"First","state_ids":[%d]}]}}`, board.BaseColumns, ids[0]),
		fmt.Sprintf(`{"board_columns":{"columns":[{"state_ids":[%d]}]}}`, ids[0]),
		`{"board_columns":{"mode":"per_status"}}`,
	}
	if len(bodies) != len(want) {
		t.Fatalf("PATCH bodies = %q, want %q", bodies, want)
	}
	for i := range want {
		if !sameJSON(t, bodies[i], want[i]) {
			t.Errorf("PATCH %d body = %s, want %s", i, bodies[i], want[i])
		}
	}
}

// The contract the provider leans on: base_columns changes only when someone
// saves; a write with an old base that changes something is a 409 the client
// reports as stale; one that changes nothing goes through even with an old
// base; and per_status puts the default board back.
func TestBoardColumns_baseColumnsContract(t *testing.T) {
	ctx := context.Background()
	fake := flightdecktest.New(t)
	c, err := New(fake.URL, fake.Token())
	if err != nil {
		t.Fatal(err)
	}
	teamID := fake.AddTeamspace("Board team")
	p := fake.AddProject("Board", "BRD")
	fake.SetTeamspaceProjectOutOfBand(teamID, p.ID, true)

	first, err := c.GetTeamspaceBoardColumns(ctx, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Custom || len(first.Columns) != 5 || len(first.BaseColumns) != 64 {
		t.Fatalf("default board = %+v, want 5 columns, not custom, and a 64-character base", first)
	}
	again, err := c.GetTeamspaceBoardColumns(ctx, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if again.BaseColumns != first.BaseColumns {
		t.Errorf("base changed between two reads with no save: %s, then %s", first.BaseColumns, again.BaseColumns)
	}

	doing := "Doing"
	mine := []TeamspaceBoardColumn{{Name: &doing, StateNames: []string{"in progress"}}}
	saved, err := c.SetTeamspaceBoardColumns(ctx, teamID, mine, first.BaseColumns)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Custom || saved.BaseColumns == first.BaseColumns {
		t.Fatalf("after a save: %+v, want a custom board and a new base", saved)
	}
	// The read spells the status the way Flightdeck does.
	if got := saved.Columns[0].StateNames; len(got) != 1 || got[0] != "In Progress" {
		t.Errorf("first column holds %q, want [In Progress]", got)
	}

	// The same list with the old base: nothing changes, so no 409.
	if _, err := c.SetTeamspaceBoardColumns(ctx, teamID, mine, first.BaseColumns); err != nil {
		t.Errorf("a write that changes nothing failed with an old base: %v", err)
	}

	// A change with the old base is refused, and the save stands.
	working := "Working"
	_, err = c.SetTeamspaceBoardColumns(ctx, teamID, []TeamspaceBoardColumn{{Name: &working, StateNames: []string{"In Progress"}}}, first.BaseColumns)
	if !IsStale(err) || !strings.Contains(err.Error(), "Someone changed these columns") {
		t.Fatalf("a change with an old base = %v, want a stale 409", err)
	}
	if got := fake.TeamspaceBoardColumns(teamID); len(got) == 0 || got[0].Name == nil || *got[0].Name != doing {
		t.Errorf("stored = %+v after the refused write, want the earlier save kept", got)
	}

	if err := c.ResetTeamspaceBoardColumns(ctx, teamID); err != nil {
		t.Fatal(err)
	}
	reset, err := c.GetTeamspaceBoardColumns(ctx, teamID)
	if err != nil {
		t.Fatal(err)
	}
	if reset.Custom || len(reset.Columns) != 5 {
		t.Errorf("after a reset: %+v, want the default board", reset)
	}
}

// A write whose answer is lost is sent again, and the repeat goes through: it
// changes nothing on the server, so the no-op rule answers it before the base
// is checked.
func TestBoardColumns_aLostAnswerIsRetried(t *testing.T) {
	ctx := context.Background()
	fake := flightdecktest.New(t)
	c, err := New(fake.URL, fake.Token())
	if err != nil {
		t.Fatal(err)
	}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	p := fake.AddProject("Board", "BRD")
	board, err := c.GetProjectBoardColumns(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	name := "First"
	fake.DropNextResponse("PATCH", "/board-columns")
	got, err := c.SetProjectBoardColumns(ctx, p.ID, []ProjectBoardColumn{{Name: &name, StateIDs: board.Columns[0].StateIDs}}, board.BaseColumns)
	if err != nil {
		t.Fatalf("write after a lost answer = %v, want it retried and accepted", err)
	}
	if got.Columns[0].Name == nil || *got.Columns[0].Name != name {
		t.Errorf("board = %+v, want the First column", got)
	}
	if n := len(fake.RequestsMatching("PATCH", fmt.Sprintf("/api/v1/projects/%d/board-columns", p.ID))); n != 2 {
		t.Errorf("sent the write %d times, want 2 (the lost one and the repeat)", n)
	}
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	xs, _ := json.Marshal(x)
	ys, _ := json.Marshal(y)
	return string(xs) == string(ys)
}
