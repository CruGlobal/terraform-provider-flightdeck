package flightdecktest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A board's column list, kept by a project (columns of state ids) and by a
// teamspace (columns of status names, matched across the team's projects).
// The rules are Flightdeck's (BoardColumns, Api::BoardColumnsAttributes,
// TeamspaceUnseenColumns):
//
//   - nil means one column per state. A stored list is never rewritten when a
//     state changes; every read normalizes it against the states as they are
//     now: an unknown state, or one an earlier column holds, drops out; a
//     column left empty goes; a state no column holds gets a column of its own,
//     right after the last column holding a state of its group, or at the end.
//   - A write stores the normalized list. One that would change nothing writes
//     nothing and succeeds, whatever base_columns says. Otherwise a
//     base_columns that is not the stored list's digest is a 409 stale_object.
//   - There is no lock_version, so no If-Match.
//   - A project's list is read with :react and written with manage_structure.
//     A teamspace's is read by anyone in the workspace and written only by its
//     lead or a workspace owner or admin, never a guest.
//   - A teamspace's statuses are those of the team's projects the token can
//     read. A save keeps a status only unreadable projects have where the
//     stored list had it.

// BoardColumn is one stored column. Name is nil when the column shows its
// first state's name. A project's column lists StateIDs, a teamspace's
// StateNames.
type BoardColumn struct {
	Name       *string  `json:"name,omitempty"`
	StateIDs   []int64  `json:"state_ids,omitempty"`
	StateNames []string `json:"state_names,omitempty"`
}

type boardColumnStore struct {
	// A missing entry is no stored list. A stored list is never nil.
	projects   map[int64][]BoardColumn
	teamspaces map[int64][]BoardColumn
}

const (
	boardColumnNameMaxLength = 100
	boardColumnsConflict     = "Someone changed these columns while you were editing. Cancel to load their change, then make yours again."
	boardColumnsUnreadable   = "Those columns couldn't be read."
	boardColumnsNotEditor    = "Only the teamspace's lead and workspace owners and admins can change its board columns."
	boardColumnsPerStatus    = "per_status"
)

// boardDigestKey stands in for Flightdeck's derived key. The digest is keyed
// there so a teamspace's digest can't be used to test guesses at the names of
// statuses the caller can't see.
var boardDigestKey = []byte("flightdecktest board_columns digest")

var hexDigest = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func init() {
	registerResource(func(s *Server, mux *http.ServeMux) {
		s.stores["board_columns"] = &boardColumnStore{projects: map[int64][]BoardColumn{}, teamspaces: map[int64][]BoardColumn{}}
		mux.HandleFunc("GET /api/v1/projects/{project_id}/board-columns", s.showProjectBoardColumns)
		mux.HandleFunc("PATCH /api/v1/projects/{project_id}/board-columns", s.updateProjectBoardColumns)
		mux.HandleFunc("PUT /api/v1/projects/{project_id}/board-columns", s.updateProjectBoardColumns)
		mux.HandleFunc("GET /api/v1/teamspaces/{id}/board-columns", s.showTeamspaceBoardColumns)
		mux.HandleFunc("PATCH /api/v1/teamspaces/{id}/board-columns", s.updateTeamspaceBoardColumns)
		mux.HandleFunc("PUT /api/v1/teamspaces/{id}/board-columns", s.updateTeamspaceBoardColumns)
	})
}

func (s *Server) boardColumns() *boardColumnStore {
	store, _ := s.stores["board_columns"].(*boardColumnStore)
	return store
}

// ProjectBoardColumns returns a project's stored column list, or nil when it
// has none (one column per state).
func (s *Server) ProjectBoardColumns(projectID int64) []BoardColumn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyBoard(s.boardColumns().projects[projectID])
}

// TeamspaceBoardColumns returns a teamspace's stored column list, or nil.
func (s *Server) TeamspaceBoardColumns(teamspaceID int64) []BoardColumn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyBoard(s.boardColumns().teamspaces[teamspaceID])
}

// SetProjectBoardColumnsOutOfBand saves a project's columns the way the web's
// editor would: normalized against the project's states. nil clears them.
func (s *Server) SetProjectBoardColumnsOutOfBand(projectID int64, columns []BoardColumn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if columns == nil {
		delete(s.boardColumns().projects, projectID)
		return
	}
	set := s.projectColumnSet(projectID)
	s.boardColumns().projects[projectID] = set.serialize(set.normalize(columns))
}

// SetTeamspaceBoardColumnsOutOfBand saves a teamspace's columns the way the
// web's editor would for someone who can read every one of the team's
// projects. nil clears them.
func (s *Server) SetTeamspaceBoardColumnsOutOfBand(teamspaceID int64, columns []BoardColumn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if columns == nil {
		delete(s.boardColumns().teamspaces, teamspaceID)
		return
	}
	set := s.teamspaceColumnSet(teamspaceID, func(int64) bool { return true })
	s.boardColumns().teamspaces[teamspaceID] = set.serialize(set.normalize(columns))
}

func copyBoard(list []BoardColumn) []BoardColumn {
	if list == nil {
		return nil
	}
	out := make([]BoardColumn, len(list))
	for i, c := range list {
		out[i] = BoardColumn{
			Name:       c.Name,
			StateIDs:   append([]int64(nil), c.StateIDs...),
			StateNames: append([]string(nil), c.StateNames...),
		}
	}
	return out
}

// boardDigest is the stored list's digest, the base_columns a read answers:
// keyed, over the list exactly as stored, and the same for no list each time.
func boardDigest(stored []BoardColumn) string {
	raw, _ := json.Marshal(stored)
	mac := hmac.New(sha256.New, boardDigestKey)
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

// --- the statuses a board places ---------------------------------------------

// boardStatus is one thing a column can hold: a project's state, or a
// teamspace's merged status (every state of its projects with that name).
type boardStatus struct {
	key   string // what matches it: the id, or the normalized name
	id    int64  // a project's state id
	name  string // a teamspace's merged name, as the board shows it
	group string
}

// columnSet is BoardColumns: a board's statuses in board order.
type columnSet struct {
	teamspace bool
	statuses  []boardStatus
	byKey     map[string]int
}

func newColumnSet(teamspace bool, statuses []boardStatus) *columnSet {
	cs := &columnSet{teamspace: teamspace, statuses: statuses, byKey: map[string]int{}}
	for i, st := range statuses {
		cs.byKey[st.key] = i
	}
	return cs
}

func (cs *columnSet) field() string {
	if cs.teamspace {
		return "state_names"
	}
	return "state_ids"
}

// projectColumnSet is a project's states in board order (group, position,
// id). Called with s.mu held.
func (s *Server) projectColumnSet(projectID int64) *columnSet {
	var statuses []boardStatus
	for _, st := range s.projectStatesLocked(projectID) {
		statuses = append(statuses, boardStatus{key: strconv.FormatInt(st.ID, 10), id: st.ID, group: st.Group})
	}
	return newColumnSet(false, statuses)
}

// teamspaceColumnSet merges the states of the team's projects that readable
// allows by name, the way TeamspaceWorkItemQuery does: one status per name
// ignoring case and the space around it, taking its name and group from its
// lowest-position state (then lowest id), sorted by group, then position,
// then name. Called with s.mu held.
func (s *Server) teamspaceColumnSet(teamspaceID int64, readable func(int64) bool) *columnSet {
	byName := map[string][]*State{}
	for pid := range s.teamspaces().projects[teamspaceID] {
		if s.liveProject(pid) == nil || !readable(pid) {
			continue
		}
		for _, st := range s.projectStatesLocked(pid) {
			key := normalizeStateName(st.Name)
			byName[key] = append(byName[key], st)
		}
	}
	type merged struct {
		key string
		rep *State
	}
	all := make([]merged, 0, len(byName))
	for key, members := range byName {
		rep := members[0]
		for _, m := range members[1:] {
			if m.Position < rep.Position || (m.Position == rep.Position && m.ID < rep.ID) {
				rep = m
			}
		}
		all = append(all, merged{key: key, rep: rep})
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if groupRank(a.rep.Group) != groupRank(b.rep.Group) {
			return groupRank(a.rep.Group) < groupRank(b.rep.Group)
		}
		if a.rep.Position != b.rep.Position {
			return a.rep.Position < b.rep.Position
		}
		return a.key < b.key
	})
	statuses := make([]boardStatus, len(all))
	for i, m := range all {
		statuses[i] = boardStatus{key: m.key, name: m.rep.Name, group: m.rep.Group}
	}
	return newColumnSet(true, statuses)
}

func groupRank(group string) int {
	for i, g := range stateGroups {
		if g == group {
			return i
		}
	}
	return len(stateGroups)
}

// normalizeStateName is how Flightdeck matches status names: ignoring case
// and any Unicode space at either end, with a CR LF or a lone CR read as LF.
// Ruby's downcase turns a dotted capital I (U+0130) into "i" plus a combining
// dot above (U+0307), where Go's ToLower gives a plain "i", so it is spelled
// out first.
func normalizeStateName(name string) string {
	trimmed := strings.TrimFunc(name, unicode.IsSpace)
	trimmed = strings.ReplaceAll(trimmed, "\r\n", "\n")
	trimmed = strings.ReplaceAll(trimmed, "\r", "\n")
	trimmed = strings.ReplaceAll(trimmed, "\u0130", "i\u0307")
	return strings.ToLower(trimmed)
}

// --- normalize, serialize -----------------------------------------------------

type placedColumn struct {
	name    *string
	members []int
}

// keysOf is a stored column's keys, as they match statuses.
func (cs *columnSet) keysOf(c BoardColumn) []string {
	var keys []string
	if cs.teamspace {
		for _, n := range c.StateNames {
			keys = append(keys, normalizeStateName(n))
		}
		return keys
	}
	for _, id := range c.StateIDs {
		keys = append(keys, strconv.FormatInt(id, 10))
	}
	return keys
}

// normalize is BoardColumns#normalize.
func (cs *columnSet) normalize(stored []BoardColumn) []placedColumn {
	placed := map[int]bool{}
	cols := []placedColumn{}
	for _, entry := range stored {
		name := readColumnName(entry.Name)
		var members []int
		inColumn := map[int]bool{}
		for _, key := range cs.keysOf(entry) {
			idx, ok := cs.byKey[key]
			if !ok || inColumn[idx] {
				continue
			}
			inColumn[idx] = true
			if !placed[idx] {
				members = append(members, idx)
			}
		}
		if len(members) == 0 {
			continue
		}
		for _, m := range members {
			placed[m] = true
		}
		cols = append(cols, placedColumn{name: name, members: members})
	}
	for i, st := range cs.statuses {
		if placed[i] {
			continue
		}
		at := len(cols)
		for j := len(cols) - 1; j >= 0; j-- {
			if cs.holdsGroup(cols[j], st.group) {
				at = j + 1
				break
			}
		}
		cols = append(cols, placedColumn{})
		copy(cols[at+1:], cols[at:])
		cols[at] = placedColumn{members: []int{i}}
		placed[i] = true
	}
	return cols
}

func (cs *columnSet) holdsGroup(c placedColumn, group string) bool {
	for _, m := range c.members {
		if cs.statuses[m].group == group {
			return true
		}
	}
	return false
}

// serialize is the stored shape: an unnamed column leaves its name out.
func (cs *columnSet) serialize(cols []placedColumn) []BoardColumn {
	out := make([]BoardColumn, 0, len(cols))
	for _, c := range cols {
		col := BoardColumn{Name: c.name}
		for _, m := range c.members {
			if cs.teamspace {
				col.StateNames = append(col.StateNames, cs.statuses[m].name)
			} else {
				col.StateIDs = append(col.StateIDs, cs.statuses[m].id)
			}
		}
		out = append(out, col)
	}
	return out
}

// current is the stored list as the editor shows it: nil for none, else
// normalized.
func (cs *columnSet) current(stored []BoardColumn) []BoardColumn {
	if stored == nil {
		return nil
	}
	return cs.serialize(cs.normalize(stored))
}

// readColumnName reads a stored name leniently: a line break is a space,
// blank is no name, and a long one is cut to the limit.
func readColumnName(name *string) *string {
	if name == nil {
		return nil
	}
	v := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(*name)
	if strings.Trim(v, apiBlank) == "" {
		return nil
	}
	if utf8.RuneCountInString(v) > boardColumnNameMaxLength {
		v = string([]rune(v)[:boardColumnNameMaxLength])
	}
	return &v
}

// --- reading a write ----------------------------------------------------------

// parse reads a write's columns the way Api::BoardColumnsAttributes and
// BoardColumns#parse(strict: true) do: an entry that isn't an object, has a
// key it doesn't know or a name that isn't text is refused, and so are a name
// over the limit and a key that isn't an id (a project) or text (a teamspace).
// A key that names no status here drops out. "" means it was read.
func (cs *columnSet) parse(columns []any) ([]BoardColumn, string) {
	field := cs.field()
	for i, raw := range columns {
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Sprintf("columns[%d] must be an object.", i)
		}
		var unknown []string
		for k := range entry {
			if k != "name" && k != field {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, fmt.Sprintf("columns[%d] has unknown keys: %s (settable: name, %s).", i, strings.Join(unknown, ", "), field)
		}
		if name, has := entry["name"]; has && name != nil {
			if _, isText := name.(string); !isText {
				return nil, fmt.Sprintf("columns[%d].name must be text.", i)
			}
		}
	}
	out := make([]BoardColumn, 0, len(columns))
	for _, raw := range columns {
		entry, _ := raw.(map[string]any)
		col := BoardColumn{}
		if name, isText := entry["name"].(string); isText {
			name = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(name)
			if strings.Trim(name, apiBlank) != "" {
				if utf8.RuneCountInString(name) > boardColumnNameMaxLength {
					return nil, fmt.Sprintf("Column names can be at most %d characters.", boardColumnNameMaxLength)
				}
				col.Name = &name
			}
		}
		list, isList := entry[field].([]any)
		if !isList {
			return nil, boardColumnsUnreadable
		}
		for _, rawKey := range list {
			key, ok := cs.readKey(rawKey)
			if !ok {
				return nil, boardColumnsUnreadable
			}
			if _, known := cs.byKey[key]; !known {
				continue
			}
			if cs.teamspace {
				col.StateNames = append(col.StateNames, key)
			} else {
				id, _ := strconv.ParseInt(key, 10, 64)
				col.StateIDs = append(col.StateIDs, id)
			}
		}
		out = append(out, col)
	}
	return out, ""
}

var digitString = regexp.MustCompile(`^\d{1,18}$`)

// readKey reads one key of a write: a whole number or a string of digits for
// a project's state id, text for a teamspace's status name.
func (cs *columnSet) readKey(raw any) (string, bool) {
	if cs.teamspace {
		name, ok := raw.(string)
		if !ok {
			return "", false
		}
		return normalizeStateName(name), true
	}
	switch v := raw.(type) {
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return "", false
		}
		// A whole number names a state or drops out, however big.
		return strings.TrimPrefix(v.String(), "+"), true
	case string:
		if !digitString.MatchString(v) {
			return "", false
		}
		id, _ := strconv.ParseInt(v, 10, 64)
		return strconv.FormatInt(id, 10), true
	}
	return "", false
}

// boardWrite is a write's outcome, for the handler to answer.
type boardWrite struct {
	status        int
	code, message string
	// store is the list to store, when the write changes something; clear
	// stores none.
	store []BoardColumn
	clear bool
	wrote bool
}

// writeBoardColumns is Api::BoardColumnsAttributes.write! against stored.
// keep is given the list to store and answers the one to write. Called with
// s.mu held.
func writeBoardColumns(cs *columnSet, stored []BoardColumn, attrs map[string]any, keep func([]BoardColumn) []BoardColumn) boardWrite {
	refuse := func(message string) boardWrite {
		return boardWrite{status: http.StatusUnprocessableEntity, code: "invalid_attribute", message: message}
	}
	var unknown []string
	for k := range attrs {
		if k != "columns" && k != "mode" && k != "base_columns" {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		plural := ""
		if len(unknown) > 1 {
			plural = "s"
		}
		return refuse(fmt.Sprintf("unknown key%s: %s (settable: columns, mode, base_columns)", plural, strings.Join(unknown, ", ")))
	}

	fresh := true
	if base := attrs["base_columns"]; !blankValue(base) {
		str, isText := base.(string)
		if !isText || !hexDigest.MatchString(str) {
			return refuse("base_columns: " + boardColumnsUnreadable)
		}
		fresh = str == boardDigest(stored)
	}

	mode := attrs["mode"]
	modeText, isText := mode.(string)
	if !blankValue(mode) && (!isText || (modeText != boardColumnsPerStatus && modeText != "custom")) {
		return refuse("mode must be one of per_status, custom.")
	}
	columns := attrs["columns"]
	var list []BoardColumn
	switch {
	case isText && modeText == boardColumnsPerStatus:
		if !blankValue(columns) {
			return refuse("columns can't be sent with mode per_status.")
		}
	case blankValue(columns):
		return refuse("Send columns, or mode per_status for one column per status.")
	default:
		raw, isList := columns.([]any)
		if !isList {
			return refuse("columns must be a list.")
		}
		parsed, refusal := cs.parse(raw)
		if refusal != "" {
			return refuse(refusal)
		}
		list = cs.serialize(cs.normalize(parsed))
	}

	if sameBoard(list, cs.current(stored)) {
		return boardWrite{status: http.StatusOK}
	}
	if !fresh {
		return boardWrite{status: http.StatusConflict, code: "stale_object", message: boardColumnsConflict}
	}
	if keep != nil {
		list = keep(list)
	}
	return boardWrite{status: http.StatusOK, store: list, clear: list == nil, wrote: true}
}

func sameBoard(a, b []BoardColumn) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
}

func readBoard(cs *columnSet, stored []BoardColumn) map[string]any {
	return map[string]any{
		"custom":       stored != nil,
		"columns":      cs.serialize(cs.normalize(stored)),
		"base_columns": boardDigest(stored),
	}
}

// --- a teamspace save keeps what its editor can't see -------------------------

// keepUnseen is TeamspaceUnseenColumns#merge: visible plus the names in the
// stored list that only projects the editor can't read have, each kept where
// the stored list had it. A name no team project has any more drops out.
// Called with s.mu held.
func (s *Server) keepUnseen(teamspaceID int64, cs *columnSet, visible []BoardColumn) []BoardColumn {
	if visible == nil {
		return nil
	}
	stored := s.boardColumns().teamspaces[teamspaceID]
	m := &unseenMerge{list: copyBoard(visible), origin: make([]int, len(visible))}
	for i := range m.origin {
		m.origin[i] = -1
	}
	if stored == nil {
		return m.list
	}
	seen := map[string]bool{}
	for _, st := range cs.statuses {
		seen[normalizeStateName(st.name)] = true
	}
	exists := map[string]bool{}
	for pid := range s.teamspaces().projects[teamspaceID] {
		if s.projects().byID[pid] == nil {
			continue
		}
		for _, st := range s.projectStatesLocked(pid) {
			exists[normalizeStateName(st.Name)] = true
		}
	}
	for at, entry := range stored {
		names := entry.StateNames
		var hidden []string
		for _, n := range names {
			if !seen[normalizeStateName(n)] && exists[normalizeStateName(n)] {
				hidden = append(hidden, n)
			}
		}
		if len(hidden) == 0 {
			continue
		}
		anchor := ""
		for _, n := range names {
			if seen[normalizeStateName(n)] {
				anchor = n
				break
			}
		}
		if home := m.holding(anchor); anchor != "" && home >= 0 {
			m.list[home].StateNames = placeHidden(m.list[home].StateNames, names, hidden, anchor)
			continue
		}
		m.insert(m.hiddenColumnAt(stored, at, seen), BoardColumn{Name: entry.Name, StateNames: hidden}, at)
	}
	return m.list
}

// unseenMerge is the list a teamspace save builds. origin[i] is the index of
// the stored column a column of hidden names only was made from, or -1 for
// one the editor sent: Flightdeck tells those apart by identity.
type unseenMerge struct {
	list   []BoardColumn
	origin []int
}

func (m *unseenMerge) insert(at int, col BoardColumn, from int) {
	m.list = append(m.list, BoardColumn{})
	copy(m.list[at+1:], m.list[at:])
	m.list[at] = col
	m.origin = append(m.origin, 0)
	copy(m.origin[at+1:], m.origin[at:])
	m.origin[at] = from
}

// holding is the index of the first column holding name, or -1.
func (m *unseenMerge) holding(name string) int {
	for i := range m.list {
		if indexOfName(m.list[i].StateNames, name) >= 0 {
			return i
		}
	}
	return -1
}

// hiddenColumnAt is where a stored column of hidden names only (the one at
// at) goes: right after the column holding the last visible name before it in
// the stored list, or after a column of hidden names only placed before it,
// else first.
func (m *unseenMerge) hiddenColumnAt(stored []BoardColumn, at int, seen map[string]bool) int {
	for before := at - 1; before >= 0; before-- {
		for i, from := range m.origin {
			if from == before {
				return i + 1
			}
		}
		names := stored[before].StateNames
		for j := len(names) - 1; j >= 0; j-- {
			if !seen[normalizeStateName(names[j])] {
				continue
			}
			if i := m.holding(names[j]); i >= 0 {
				return i + 1
			}
		}
	}
	return 0
}

func indexOfName(names []string, name string) int {
	for i, other := range names {
		if normalizeStateName(other) == normalizeStateName(name) {
			return i
		}
	}
	return -1
}

func containsExact(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// placeHidden inserts each hidden name into home where it sat in storedNames.
// A hidden name stays first only if it was ahead of every visible name and
// the column still starts with the visible name that followed it; any other
// goes right after its nearest stored predecessor in the column, or, with
// none, just before firstVisible, so it never becomes first.
func placeHidden(home, storedNames, hidden []string, firstVisible string) []string {
	stillLeads := indexOfName(home, firstVisible) == 0
	for i, name := range storedNames {
		if !containsExact(hidden, name) {
			continue
		}
		leading := true
		for _, other := range storedNames[:i] {
			if !containsExact(hidden, other) {
				leading = false
				break
			}
		}
		preceding := ""
		for j := i - 1; j >= 0; j-- {
			if indexOfName(home, storedNames[j]) >= 0 {
				preceding = storedNames[j]
				break
			}
		}
		var at int
		if (leading && stillLeads) || preceding == "" {
			at = indexOfName(home, firstVisible)
			if at < 0 {
				at = len(home)
			}
		} else {
			at = indexOfName(home, preceding) + 1
		}
		home = append(home, "")
		copy(home[at+1:], home[at:])
		home[at] = name
	}
	return home
}

// --- handlers -------------------------------------------------------------------

// canManageStructure is the manage_structure capability, as far as the fake
// models project roles (SetProjectAccess): a read-only role lacks it.
func (a ProjectAccess) canManageStructure() bool {
	return a == ProjectAccessAdmin || a == ProjectAccessAdminNoRead
}

func (s *Server) showProjectBoardColumns(w http.ResponseWriter, r *http.Request) {
	pid, ok := pathID(w, r, "project_id")
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.visibleProject(pid) == nil {
		notFound(w)
		return
	}
	if !s.projectAccess(pid).readable() {
		writeError(w, http.StatusForbidden, "forbidden", fmt.Sprintf(capabilityRefusal, "react"))
		return
	}
	writeJSON(w, http.StatusOK, readBoard(s.projectColumnSet(pid), s.boardColumns().projects[pid]))
}

// updateProjectBoardColumns: the 404 for a project the token can't see, the
// manage_structure 403, then the body.
func (s *Server) updateProjectBoardColumns(w http.ResponseWriter, r *http.Request) {
	pid, ok := pathID(w, r, "project_id")
	if !ok {
		return
	}
	s.mu.Lock()
	refused := s.refuseProjectBoardWrite(w, pid)
	s.mu.Unlock()
	if refused {
		return
	}
	attrs, ok := decodeBody(w, r, "board_columns")
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuseProjectBoardWrite(w, pid) {
		return
	}
	cs := s.projectColumnSet(pid)
	store := s.boardColumns()
	out := writeBoardColumns(cs, store.projects[pid], attrs, nil)
	if out.status != http.StatusOK {
		writeError(w, out.status, out.code, out.message)
		return
	}
	if out.wrote {
		if out.clear {
			delete(store.projects, pid)
		} else {
			store.projects[pid] = out.store
		}
	}
	writeJSON(w, http.StatusOK, readBoard(cs, store.projects[pid]))
}

// refuseProjectBoardWrite answers the 404 or 403 a write to a project's board
// gets, if any. Called with s.mu held.
func (s *Server) refuseProjectBoardWrite(w http.ResponseWriter, pid int64) bool {
	if s.visibleProject(pid) == nil {
		notFound(w)
		return true
	}
	if !s.projectAccess(pid).canManageStructure() {
		writeError(w, http.StatusForbidden, "forbidden", fmt.Sprintf(capabilityRefusal, "manage_structure"))
		return true
	}
	return false
}

func (s *Server) readableTeamProject(pid int64) bool { return s.projectAccess(pid).readable() }

func (s *Server) showTeamspaceBoardColumns(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.teamspaceFromPath(w, r)
	if t == nil {
		return
	}
	writeJSON(w, http.StatusOK, readBoard(s.teamspaceColumnSet(t.ID, s.readableTeamProject), s.boardColumns().teamspaces[t.ID]))
}

// updateTeamspaceBoardColumns: the 404 for the team, then the editor rule
// (the lead or a workspace owner or admin, never a guest), then the body.
func (s *Server) updateTeamspaceBoardColumns(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	t := s.teamspaceFromPath(w, r)
	refused := t == nil || s.refuseTeamspaceBoardWrite(w, t)
	s.mu.Unlock()
	if refused {
		return
	}
	attrs, ok := decodeBody(w, r, "board_columns")
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t = s.teamspaces().byID[t.ID]
	if t == nil {
		notFound(w)
		return
	}
	cs := s.teamspaceColumnSet(t.ID, s.readableTeamProject)
	store := s.boardColumns()
	out := writeBoardColumns(cs, store.teamspaces[t.ID], attrs, func(visible []BoardColumn) []BoardColumn {
		return s.keepUnseen(t.ID, cs, visible)
	})
	if out.status != http.StatusOK {
		writeError(w, out.status, out.code, out.message)
		return
	}
	if out.wrote {
		if out.clear {
			delete(store.teamspaces, t.ID)
		} else {
			store.teamspaces[t.ID] = out.store
		}
	}
	writeJSON(w, http.StatusOK, readBoard(s.teamspaceColumnSet(t.ID, s.readableTeamProject), store.teamspaces[t.ID]))
}

// refuseTeamspaceBoardWrite is Teamspace#board_columns_editable_by?: a
// workspace admin or owner, or the team's lead, and never a workspace guest,
// the lead included. Called with s.mu held.
func (s *Server) refuseTeamspaceBoardWrite(w http.ResponseWriter, t *Teamspace) bool {
	me := s.members[0].ID
	editor := !s.teamspaces().guest && (s.workspaceAdmin || (t.LeadID != nil && *t.LeadID == me))
	if !editor {
		writeError(w, http.StatusForbidden, "forbidden", boardColumnsNotEditor)
		return true
	}
	return false
}
