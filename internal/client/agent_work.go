package client

import (
	"context"
	"strconv"
)

// AgentWork is a project's agent work settings at GET/PATCH
// /api/v1/projects/:project_id/agent-work: whether Flightdeck's AI agents may
// take the project's labelled work items, which labels mark an item for them,
// the service account they work as, and how much they may spend and run.
//
// Unlike self-healing, the settings are their own row, so LockVersion is that
// row's, not the project's: a write here never conflicts with a project
// update, and does not bump the project's lock_version. A project whose
// settings were never saved reads the defaults at version 0 (UpdatedAt null),
// and the first write that changes something creates the row at version 1.
// A write that changes nothing creates nothing.
type AgentWork struct {
	ProjectID int64    `json:"project_id"`
	Enabled   bool     `json:"enabled"`
	Kinds     []string `json:"kinds"`
	// Models maps a kind of work (AgentWorkKinds) to the AI model a task of
	// that kind asks AutoPilot for, such as {"implement-work-item":
	// "opus-5-5"}. A kind not in it uses AutoPilot's default. A write
	// REPLACES the stored map, like kinds: a kind left out, or sent with a null
	// or blank model, goes back to the default, and {} clears them all. The
	// server names the models it offers, and that list may grow, so this
	// client never checks a model name. A Flightdeck that knows the setting
	// always reports an object, {} when no kind has a model, and one older
	// than it reads nil (no such key) and refuses any write naming it as an
	// unknown key.
	Models map[string]string `json:"models"`
	// AutoMerge asks AutoPilot to turn on GitHub auto-merge for each pull
	// request an agent opens for the project. A Flightdeck that knows the
	// setting always reports true or false. Nil on one older than the
	// setting: its reads have no such key, and it refuses any write naming it
	// as an unknown key.
	AutoMerge *bool `json:"auto_merge"`
	// SendCIFailures sends each item Flightdeck files for a failed CI run to
	// an agent without a person adding the agent label, for workflows on the
	// linked repository's CI workflows list. Like AutoMerge, a Flightdeck that
	// knows the setting always reports true or false, and one older than it
	// reads nil and refuses any write naming it as an unknown key.
	SendCIFailures *bool `json:"send_ci_failures"`
	// SendErrors sends each item one of Flightdeck's error alert rules files
	// to an agent, as fix-error, without a person adding the agent label, while
	// fix-error is one of the kinds. Only an item filed since the switch last
	// went on counts; the read reports when that was as send_errors_since,
	// which is read-only and which this client never sends. Like AutoMerge, a
	// Flightdeck that knows the setting always reports true or false, and one
	// older than it reads nil and refuses any write naming it as an unknown
	// key.
	SendErrors *bool `json:"send_errors"`
	// SendIncidents sends the work item self-healing files for an incident
	// to an agent, as an urgent fix-error, without a person adding the agent
	// label, while fix-error is one of the kinds. Only an item filed since the
	// switch last went on counts; the read reports when that was as
	// send_incidents_since, which is read-only and which this client never
	// sends. Like AutoMerge, a Flightdeck that knows the setting always
	// reports true or false, and one older than it reads nil and refuses any
	// write naming it as an unknown key.
	SendIncidents *bool `json:"send_incidents"`
	// WaitForChecks says whether an agent waits for its pull request's CI
	// checks, and fixes a failure itself, before it finishes. True by default:
	// false asks the agent pool not to wait for CI on each pull request task,
	// so the agent finishes once it has pushed and Flightdeck re-runs or
	// follows up on a failed run itself. Like AutoMerge, a Flightdeck that
	// knows the setting always reports true or false, and one older than it
	// reads nil and refuses any write naming it as an unknown key.
	WaitForChecks       *bool   `json:"wait_for_checks"`
	LabelID             *int64  `json:"label_id"`
	LabelChosenAt       *string `json:"label_chosen_at"`
	AcceptMachineLabels bool    `json:"accept_machine_labels"`
	// ResearchLabelID is the label that sends an item to an agent for research
	// first, and ResearchLabelChosenAt when it was last set to a label. Both
	// read null on a Flightdeck that predates the research label.
	ResearchLabelID       *int64  `json:"research_label_id"`
	ResearchLabelChosenAt *string `json:"research_label_chosen_at"`
	AgentAccountID        *int64  `json:"agent_account_id"`
	BaseRef               string  `json:"base_ref"`
	MaxInProgress         int64   `json:"max_in_progress"`
	DailyBudgetUSD        float64 `json:"daily_budget_usd"`
	TaskMaxUSD            float64 `json:"task_max_usd"`
	TaskMaxMinutes        int64   `json:"task_max_minutes"`
	QueueMinutes          int64   `json:"queue_minutes"`
	Runbook               string  `json:"runbook"`
	// Blockers lists what would stop Flightdeck sending this project's work
	// right now, empty when nothing would. It is worked out on every read and
	// changes as the project does (a label deleted, the day's budget spent),
	// so it is read-only and never stored.
	Blockers    []AgentWorkBlocker `json:"blockers"`
	LockVersion int64              `json:"lock_version"`
	UpdatedAt   *string            `json:"updated_at"`
}

// ReportsModels reports whether the Flightdeck that answered knows the models
// setting: a read from one that does always has the key, as an object, which
// decodes to a non-nil map even when it is empty.
func (aw *AgentWork) ReportsModels() bool { return aw.Models != nil }

// ReportsAutoMerge reports whether the Flightdeck that answered knows the
// auto_merge setting: a read from one that does always has the key.
func (aw *AgentWork) ReportsAutoMerge() bool { return aw.AutoMerge != nil }

// ReportsSendCIFailures reports whether the Flightdeck that answered knows
// the send_ci_failures setting: a read from one that does always has the key.
func (aw *AgentWork) ReportsSendCIFailures() bool { return aw.SendCIFailures != nil }

// ReportsWaitForChecks reports whether the Flightdeck that answered knows the
// wait_for_checks setting: a read from one that does always has the key.
func (aw *AgentWork) ReportsWaitForChecks() bool { return aw.WaitForChecks != nil }

// ReportsSendErrors reports whether the Flightdeck that answered knows the
// send_errors setting: a read from one that does always has the key.
func (aw *AgentWork) ReportsSendErrors() bool { return aw.SendErrors != nil }

// ReportsSendIncidents reports whether the Flightdeck that answered knows the
// send_incidents setting: a read from one that does always has the key.
func (aw *AgentWork) ReportsSendIncidents() bool { return aw.SendIncidents != nil }

// AgentWorkBlocker is one reason Flightdeck would not send a project's work
// right now. Code is a stable slug; Message says what is in the way.
type AgentWorkBlocker struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// AgentWorkKinds are the kinds of work the API accepts in `kinds`, in the
// API's order. Implement and fix-error reach an item through the agent label,
// research through the research label.
var AgentWorkKinds = []string{"implement-work-item", "fix-error", "research"}

// AgentWorkRunbooks are the runbooks the API accepts in `runbook`. The
// setting is implement-work-item's runbook only: fix-error and research each
// always use their own @1 runbook, which cannot be set.
var AgentWorkRunbooks = []string{"implement-work-item@1"}

// AgentWorkSettingKeys are the writable settings, in the order the API
// documents them. Every other key the read reports (project_id, blockers,
// label_chosen_at, research_label_chosen_at, send_errors_since,
// send_incidents_since, updated_at) is refused on a write with a 422.
//
// A key sent as null or a blank string is "no opinion" and leaves the stored
// value alone, EXCEPT label_id, research_label_id and agent_account_id, where
// a blank clears the choice. So a client must leave an unmanaged key out of
// the write rather than send it empty. Inside models, a kind whose model is
// null or blank is read as leaving that kind out, which puts it back on the
// default.
//
// models, auto_merge, send_ci_failures, send_errors, send_incidents and
// wait_for_checks are newer than the rest: a Flightdeck older than any of them
// refuses any write naming it as an unknown key, so none of them must ever be
// sent unless asked for.
var AgentWorkSettingKeys = []string{
	"enabled", "kinds", "models", "auto_merge", "send_ci_failures", "send_errors", "send_incidents", "wait_for_checks",
	"label_id", "accept_machine_labels", "research_label_id", "agent_account_id", "base_ref", "max_in_progress",
	"daily_budget_usd", "task_max_usd", "task_max_minutes", "queue_minutes", "runbook",
}

const agentWorkRoot = "agent_work"

func agentWorkPath(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/agent-work"
}

// GetAgentWork reads a project's agent work settings, or the defaults when
// none were ever saved (reading never creates anything). Workspace owners and
// admins only: other tokens get a 403. A Flightdeck without the endpoint 404s.
func (c *Client) GetAgentWork(ctx context.Context, projectID int64) (*AgentWork, error) {
	return GetResource[*AgentWork](ctx, c, agentWorkPath(projectID), agentWorkRoot)
}

// UpdateAgentWork PATCHes the given settings under an If-Match carrying the
// SETTINGS row's lock_version (0 for a project whose settings were never
// saved). Only the keys present change. A stale version is a 409
// stale_object; a value of the wrong JSON type, or an unknown kind or model in
// models, is a 422 invalid_attribute, and one that breaks a rule (a range, more than two decimal places on a
// money field, a task costing more than the day, a research label that is the
// agent label) a 422 validation_failed.
// Either way nothing is saved.
func (c *Client) UpdateAgentWork(ctx context.Context, projectID int64, settings Fields, lockVersion int64) (*AgentWork, error) {
	return PatchResource[*AgentWork](ctx, c, agentWorkPath(projectID), agentWorkRoot, settings, &lockVersion)
}
