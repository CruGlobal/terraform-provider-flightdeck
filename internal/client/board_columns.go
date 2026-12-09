package client

import (
	"context"
	"strconv"
)

// A board can put several states in one column. A project and a teamspace
// each keep one column list: a project's columns name its states by id, a
// teamspace's name statuses by name, matched across the team's projects
// ignoring case and the space around them.
//
// The list has no id and no lock_version: it always exists, and without a
// stored list each state has a column of its own. GET reads it, and PATCH (or
// PUT, which is the same) replaces it whole. Flightdeck normalizes every list
// it is given against the states as they are now: a state no column lists gets
// a column of its own, an unknown state or one an earlier column already holds
// drops out, and a column left empty goes. `mode: "per_status"` clears the
// stored list, back to one column per state.
//
// A write that changes nothing moves nothing, so there is no If-Match. A read
// answers `base_columns`, a digest of the stored list, and a write that sends
// it back is refused with 409 stale_object if the list has changed since.
// Flightdeck checks whether a write would change the board before it checks
// base_columns, so a write that changes nothing always succeeds. A write is
// also refused as stale when the list changes while it is being saved, which
// a reset (no base_columns) can hit too.

// ProjectBoardColumn is one column of a project's board. Name is nil when the
// column shows its first state's name.
type ProjectBoardColumn struct {
	Name     *string `json:"name,omitempty"`
	StateIDs []int64 `json:"state_ids"`
}

// ProjectBoardColumns is a project's board as Flightdeck shows it: every
// state of the project, each in exactly one column.
type ProjectBoardColumns struct {
	// Custom is false when no list is stored, so each state has its own column.
	Custom  bool                 `json:"custom"`
	Columns []ProjectBoardColumn `json:"columns"`
	// BaseColumns is the stored list's digest, to send back with a write.
	BaseColumns string `json:"base_columns"`
}

// TeamspaceBoardColumn is one column of a teamspace's board. Name is nil when
// the column shows its first status's name.
type TeamspaceBoardColumn struct {
	Name       *string  `json:"name,omitempty"`
	StateNames []string `json:"state_names"`
}

// TeamspaceBoardColumns is a teamspace's board as the token's user sees it:
// the statuses of the team's projects they can read, each in exactly one
// column, named the way Flightdeck spells them. A status that only projects
// they can't read have is never shown, and a write keeps it where it was.
type TeamspaceBoardColumns struct {
	Custom      bool                   `json:"custom"`
	Columns     []TeamspaceBoardColumn `json:"columns"`
	BaseColumns string                 `json:"base_columns"`
}

// BoardColumnNameMaxLength is the longest column name Flightdeck accepts, in
// characters. A longer one is refused with 422 invalid_attribute.
const BoardColumnNameMaxLength = 100

const (
	boardColumnsRoot = "board_columns"
	// boardColumnsPerStatus is the mode that clears the stored list.
	boardColumnsPerStatus = "per_status"
)

func projectBoardColumnsPath(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/board-columns"
}

func teamspaceBoardColumnsPath(teamspaceID int64) string {
	return "/teamspaces/" + strconv.FormatInt(teamspaceID, 10) + "/board-columns"
}

// GetProjectBoardColumns reads a project's board. It needs the token's user
// to be able to read the project; a project it cannot see is a 404.
func (c *Client) GetProjectBoardColumns(ctx context.Context, projectID int64) (*ProjectBoardColumns, error) {
	var out ProjectBoardColumns
	if err := c.Get(ctx, projectBoardColumnsPath(projectID), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetProjectBoardColumns replaces a project's column list and returns the
// board after the write. base is the base_columns of the read the change is
// based on; an empty base sends none. A list that changed since base is a 409
// stale_object (IsStale), and nothing is written. Needs the right to manage
// the project's structure.
func (c *Client) SetProjectBoardColumns(ctx context.Context, projectID int64, columns []ProjectBoardColumn, base string) (*ProjectBoardColumns, error) {
	var out ProjectBoardColumns
	if err := c.writeBoardColumns(ctx, projectBoardColumnsPath(projectID), boardColumnsBody(columns, base), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResetProjectBoardColumns clears a project's column list, so each state has
// its own column again. It sends no base_columns: it resets whatever the list
// holds.
func (c *Client) ResetProjectBoardColumns(ctx context.Context, projectID int64) error {
	return c.writeBoardColumns(ctx, projectBoardColumnsPath(projectID), boardColumnsResetBody(), nil)
}

// GetTeamspaceBoardColumns reads a teamspace's board. Any workspace member
// can read it.
func (c *Client) GetTeamspaceBoardColumns(ctx context.Context, teamspaceID int64) (*TeamspaceBoardColumns, error) {
	var out TeamspaceBoardColumns
	if err := c.Get(ctx, teamspaceBoardColumnsPath(teamspaceID), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetTeamspaceBoardColumns replaces a teamspace's column list, like
// SetProjectBoardColumns. Only the team's lead and workspace owners and
// admins may, never a workspace guest: anyone else gets a 403 (IsForbidden).
func (c *Client) SetTeamspaceBoardColumns(ctx context.Context, teamspaceID int64, columns []TeamspaceBoardColumn, base string) (*TeamspaceBoardColumns, error) {
	var out TeamspaceBoardColumns
	if err := c.writeBoardColumns(ctx, teamspaceBoardColumnsPath(teamspaceID), boardColumnsBody(columns, base), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ResetTeamspaceBoardColumns clears a teamspace's column list, like
// ResetProjectBoardColumns, with the same rule for who may.
func (c *Client) ResetTeamspaceBoardColumns(ctx context.Context, teamspaceID int64) error {
	return c.writeBoardColumns(ctx, teamspaceBoardColumnsPath(teamspaceID), boardColumnsResetBody(), nil)
}

func boardColumnsBody[T any](columns []T, base string) map[string]any {
	fields := map[string]any{"columns": columns}
	if base != "" {
		fields["base_columns"] = base
	}
	return map[string]any{boardColumnsRoot: fields}
}

func boardColumnsResetBody() map[string]any {
	return map[string]any{boardColumnsRoot: map[string]any{"mode": boardColumnsPerStatus}}
}

// writeBoardColumns PATCHes a board's column list. It is retried after a
// dropped connection or a gateway 5xx like a GET: it replaces the whole list,
// and Flightdeck answers a repeat of a write that already landed as a write
// that changes nothing (it asks that before it checks base_columns), so that
// repeat neither fails nor writes again. A repeat that overlaps the first
// attempt, still being written, can be refused as stale (IsStale) even though
// the first attempt lands; the error then has EarlierSendUnanswered set.
func (c *Client) writeBoardColumns(ctx context.Context, path string, body map[string]any, out any) error {
	return c.Patch(ctx, path, body, out, safeToRepeat())
}
