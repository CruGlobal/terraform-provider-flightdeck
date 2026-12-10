package provider

import (
	"fmt"
	"strings"
	"testing"

	"github.com/CruGlobal/terraform-provider-flightdeck/internal/client"
	"github.com/CruGlobal/terraform-provider-flightdeck/internal/flightdecktest"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// None of these tests turns agent work on or ticks fix-error, so
// send_incidents never has an item to send, live or not.

// sendIncidentsConfig is the project with the given agent_work settings.
func sendIncidentsConfig(env *testEnv, identifier, settings string) string {
	return projectConfig(env, identifier, `
  name = "Send incidents"
  agent_work = {
`+settings+`
  }`)
}

// send_incidents is set, imported, turned off and dropped from the
// configuration like any other agent work setting, and the data source
// reports it. Only send_incidents is ever sent, never the read's
// send_incidents_since. This one runs live too: it creates and destroys its
// own project.
func TestProjectAgentWork_sendIncidentsRoundTrip(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	identifier := randIdentifier()
	lookup := `
data "flightdeck_project" "lookup" {
  id = flightdeck_project.test.id
}
`
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: sendIncidentsConfig(env, identifier, `    send_incidents = true`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					// send_incidents alone does not turn agent work on, and
					// leaves the other switches alone, send_errors included.
					resource.TestCheckResourceAttr(projectRes, "agent_work.enabled", "false"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.auto_merge", "false"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_ci_failures", "false"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_errors", "false"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.wait_for_checks", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.lock_version", "1"),
				),
			},
			{
				ResourceName:            projectRes,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"features"},
			},
			{
				Config: sendIncidentsConfig(env, identifier, `    send_incidents = false`) + lookup,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.lock_version", "2"),
				),
			},
			{
				// Back on, and the data source reads it on the next step's plan.
				Config: sendIncidentsConfig(env, identifier, `    send_incidents = true`) + lookup,
				Check:  resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
			},
			{
				// Dropping it from the configuration keeps the stored value and
				// plans nothing.
				Config: sendIncidentsConfig(env, identifier, `    max_in_progress = 1`) + lookup,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					resource.TestCheckResourceAttr("data.flightdeck_project.lookup", "agent_work.send_incidents", "true"),
				),
			},
			{
				// Off again before the destroy.
				Config: sendIncidentsConfig(env, identifier, `    send_incidents = false`),
				Check:  resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false"),
			},
		},
	})
	if env.live() {
		return
	}
	writes := agentWorkRequests(env.fake.RequestsMatching("PATCH", "/api/v1/projects/"))
	if len(writes) != 4 {
		t.Fatalf("expected four agent-work PATCHes, got %d", len(writes))
	}
	for i, want := range []any{true, false, true, false} {
		if body := agentWorkBody(t, writes[i]); len(body) != 1 || body["send_incidents"] != want {
			t.Errorf("write %d must send send_incidents = %v only, got %v", i+1, want, body)
		}
	}
}

// Unset, send_incidents is never sent: state reads whatever the server holds,
// including a value changed on the settings page, and plans nothing for it.
func TestProjectAgentWork_sendIncidentsUnsetIsNeverSent(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	identifier := randIdentifier()
	var id string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: sendIncidentsConfig(env, identifier, `    max_in_progress = 2`),
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr(projectRes, "id", &id),
					// The server's default.
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false"),
				),
			},
			{
				// Turned on on the settings page: adopted, nothing planned.
				PreConfig: func() {
					env.fake.SetAgentWorkOutOfBand(mustInt64(t, id), func(row *flightdecktest.AgentWorkSetting) { row.SendIncidents = true })
				},
				Config: sendIncidentsConfig(env, identifier, `    max_in_progress = 2`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
			},
			{
				// Another setting changes; send_incidents stays as the page left
				// it, and so does the time the page turned it on.
				Config: sendIncidentsConfig(env, identifier, `    max_in_progress = 3`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.max_in_progress", "3"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					func(*terraform.State) error {
						if row := env.fake.AgentWorkOf(mustInt64(t, id)); row == nil || !row.SendIncidents || row.SendIncidentsSince == nil {
							return fmt.Errorf("the write changed the stored send_incidents: %+v", row)
						}
						return nil
					},
				),
			},
		},
	})
	writes := agentWorkRequests(env.fake.RequestsMatching("PATCH", "/api/v1/projects/"))
	if len(writes) != 2 {
		t.Fatalf("expected two agent-work PATCHes, got %d", len(writes))
	}
	for i, r := range writes {
		if body := agentWorkBody(t, r); len(body) != 1 || body["max_in_progress"] == nil {
			t.Errorf("write %d must send max_in_progress only, never send_incidents: %v", i+1, body)
		}
	}
}

// Configured, a value changed on the settings page shows in the next plan and
// is set back, whichever way it was changed.
func TestProjectAgentWork_sendIncidentsDrift(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	identifier := randIdentifier()
	var id string
	outOfBand := func(on bool) func() {
		return func() {
			env.fake.SetAgentWorkOutOfBand(mustInt64(t, id), func(row *flightdecktest.AgentWorkSetting) { row.SendIncidents = on })
		}
	}
	update := resource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate)},
	}
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: sendIncidentsConfig(env, identifier, `    send_incidents = true`),
				Check:  captureAttr(projectRes, "id", &id),
			},
			{
				PreConfig:        outOfBand(false),
				Config:           sendIncidentsConfig(env, identifier, `    send_incidents = true`),
				ConfigPlanChecks: update,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					// Created at 1, moved by the page to 2, written back at 3.
					resource.TestCheckResourceAttr(projectRes, "agent_work.lock_version", "3"),
				),
			},
			{Config: sendIncidentsConfig(env, identifier, `    send_incidents = false`)},
			{
				PreConfig:        outOfBand(true),
				Config:           sendIncidentsConfig(env, identifier, `    send_incidents = false`),
				ConfigPlanChecks: update,
				Check:            resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false"),
			},
			{Config: sendIncidentsConfig(env, identifier, `    send_incidents = false`), PlanOnly: true},
		},
	})
}

// A Flightdeck older than send_incidents (but with the other five newer
// settings, the release before it): a project whose configuration leaves it
// unset works as before (it reads null and is never sent). Setting it fails
// on the attribute, saying the server is too old, saves nothing, and applies
// once Flightdeck is upgraded.
func TestProjectAgentWork_sendIncidentsOnAnOlderFlightdeck(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	env.fake.SetAgentWorkSendIncidentsSupported(false)
	identifier := randIdentifier()
	var id string
	withSendIncidents := sendIncidentsConfig(env, identifier,
		"    max_in_progress = 3\n    send_errors     = true\n    send_incidents  = true")
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: sendIncidentsConfig(env, identifier, `    max_in_progress = 2`) + `
data "flightdeck_project" "lookup" {
  id = flightdeck_project.test.id
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					captureAttr(projectRes, "id", &id),
					resource.TestCheckResourceAttr(projectRes, "agent_work.max_in_progress", "2"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_errors", "false"),
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_incidents"),
					resource.TestCheckNoResourceAttr("data.flightdeck_project.lookup", "agent_work.send_incidents"),
				),
				// The release before send_incidents has models, so it reads {}.
				ConfigStateChecks: []statecheck.StateCheck{modelsAre(projectRes, map[string]string{})},
			},
			{
				// The error names send_incidents, not send_errors, which this
				// Flightdeck knows.
				Config: withSendIncidents,
				ExpectError: regexMust(`(?s)This Flightdeck does not support agent_work\.send_incidents yet.*` +
					`older\s+than\s+the\s+release\s+that\s+added\s+sending\s+incidents\s+to\s+agents.*` +
					`Upgrade\s+Flightdeck\s+first.*unknown key: send_incidents`),
			},
			{
				// Nothing was saved, max_in_progress and send_errors included.
				PreConfig: func() {
					if row := env.fake.AgentWorkOf(mustInt64(t, id)); row == nil || row.MaxInProgress != 2 || row.SendErrors || row.SendIncidents {
						t.Errorf("a refused write must save nothing, but the settings are %+v", row)
					}
				},
				Config:             withSendIncidents,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Flightdeck is upgraded; the same configuration applies.
				PreConfig: func() { env.fake.SetAgentWorkSendIncidentsSupported(true) },
				Config:    withSendIncidents,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_errors", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.max_in_progress", "3"),
				),
			},
			{Config: withSendIncidents, PlanOnly: true},
		},
	})
	writes := agentWorkRequests(env.fake.RequestsMatching("PATCH", "/api/v1/projects/"))
	if len(writes) == 0 {
		t.Fatal("no agent-work PATCH was recorded")
	}
	if _, sent := agentWorkBody(t, writes[0])["send_incidents"]; sent {
		t.Errorf("an unset send_incidents must not be sent to an older Flightdeck: %v", agentWorkBody(t, writes[0]))
	}
}

// On the apply that creates a project, an older Flightdeck's refusal of
// send_incidents is a warning on the attribute, like any refusal of the
// block's settings there: an error would taint the new project. The next
// apply is an update of the same project.
func TestProjectAgentWork_sendIncidentsOnAnOlderFlightdeckAtCreateWarns(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	env.fake.SetAgentWorkSendIncidentsSupported(false)
	identifier := randIdentifier()
	config := sendIncidentsConfig(env, identifier, "    max_in_progress = 2\n    send_incidents  = true")
	var id string
	recorded := runTestRecordingApplyDiagnostics(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config:             config,
				ExpectNonEmptyPlan: true,
				Check:              captureAttr(projectRes, "id", &id),
			},
			{
				PreConfig: func() {
					if row := env.fake.AgentWorkOf(mustInt64(t, id)); row != nil {
						t.Errorf("a refused write must save nothing, but the settings were stored: %+v", row)
					}
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// An update, not a replace: the create did not taint the project.
				PreConfig: func() { env.fake.SetAgentWorkSendIncidentsSupported(true) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr(projectRes, "id", &id),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.max_in_progress", "2"),
				),
			},
			{Config: config, PlanOnly: true},
		},
	})
	if errs := recorded.bySeverity(tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Errorf("no apply may fail, got %d error(s): %s", len(errs), errs[0].Summary)
	}
	warnings := recorded.bySeverity(tfprotov6.DiagnosticSeverityWarning)
	at := tftypes.NewAttributePath().WithAttributeName("agent_work").WithAttributeName("send_incidents")
	if !diagnosticAt(warnings, "This Flightdeck does not support agent_work.send_incidents yet", at,
		"The project was created", "unknown key: send_incidents") {
		t.Fatalf("no create-time warning on agent_work.send_incidents; apply warnings: %s", describeWithPaths(warnings))
	}
	for _, w := range warnings {
		for _, key := range []string{"auto_merge", "send_ci_failures", "send_errors", "wait_for_checks", "models"} {
			if strings.Contains(w.Summary, key) {
				t.Errorf("only send_incidents was sent, so nothing may warn about %s: %s", key, w.Summary)
			}
		}
	}
}

// How writeAgentWork reports a refused update that sent send_incidents, alone
// or with the other newer settings. The read after the refusal, not the API's
// wording, decides which settings the server is too old for, and each is
// reported on its own attribute, in the API's order. When the read fails, the
// refusal is reported as it came, with a note for each newer setting it names
// as unknown; a Flightdeck that knows send_incidents and refuses something
// else gets no upgrade hint.
func TestWriteAgentWork_sendIncidentsRefusals(t *testing.T) {
	sendPath := path.Root("agent_work").AtName("send_incidents")
	blockPath := path.Root("agent_work")
	newProject := func(t *testing.T, env *testEnv) (*client.Client, int64) {
		t.Helper()
		c, err := client.New(env.fake.URL, env.fake.Token())
		if err != nil {
			t.Fatal(err)
		}
		fields := client.Fields{"name": "Send incidents refusal", "identifier": randIdentifier()}
		p, err := c.CreateProject(t.Context(), fields, client.PayloadKey("project", "", fields))
		if err != nil {
			t.Fatal(err)
		}
		return c, p.ID
	}
	// readFailsAfterRefusal makes the read that follows the next agent-work
	// PATCH fail, as if the endpoint went away in between.
	readFailsAfterRefusal := func(env *testEnv, id int64) {
		route := fmt.Sprintf("/api/v1/projects/%d/agent-work", id)
		env.fake.OnNextRequest("PATCH", route, func() {
			env.fake.OnNextRequest("GET", route, func() { env.fake.SetAgentWorkEndpoint(false) })
		})
	}
	at := func(d diag.Diagnostic) path.Path {
		if withPath, ok := d.(diag.DiagnosticWithPath); ok {
			return withPath.Path()
		}
		return path.Empty()
	}
	noModels := types.MapValueMust(types.StringType, map[string]attr.Value{})
	write := func(t *testing.T, c *client.Client, projectID int64, m agentWorkModel) diag.Diagnostics {
		t.Helper()
		var diags diag.Diagnostics
		block := agentWorkObj(t, &m)
		writeAgentWork(t.Context(), c, projectID, "SIN", block, types.ObjectNull(agentWorkAttrTypes),
			types.ObjectUnknown(agentWorkAttrTypes), agentWorkOnUpdate, &diags)
		return diags
	}
	wantUnsupported := func(t *testing.T, d diag.Diagnostic, key, added string) {
		t.Helper()
		if got := d.Summary(); got != "This Flightdeck does not support agent_work."+key+" yet" {
			t.Errorf("summary = %q", got)
		}
		if got, want := at(d), path.Root("agent_work").AtName(key); !got.Equal(want) {
			t.Errorf("reported at %s, want %s", got, want)
		}
		for _, want := range []string{"older than the release that added " + added, "Upgrade Flightdeck first",
			"leave `" + key + "` out", "unknown key"} {
			if !strings.Contains(d.Detail(), want) {
				t.Errorf("detail does not carry %q:\n%s", want, d.Detail())
			}
		}
	}

	// A Flightdeck with the other five newer settings refuses the write for
	// send_incidents alone; send_errors is not blamed.
	t.Run("older Flightdeck, sent with send_errors", func(t *testing.T) {
		env := newTestEnv(t, "agent_work")
		env.requireFake(t)
		env.fake.SetAgentWorkSendIncidentsSupported(false)
		c, id := newProject(t, env)
		diags := write(t, c, id, agentWorkModel{SendIncidents: types.BoolValue(true), SendErrors: types.BoolValue(true)})
		errs := diags.Errors()
		if len(errs) != 1 {
			t.Fatalf("expected exactly one error, got %v", diags)
		}
		wantUnsupported(t, errs[0], "send_incidents", "sending incidents to agents")
		if !strings.Contains(errs[0].Detail(), "unknown key: send_incidents") {
			t.Errorf("detail does not carry the API's refusal:\n%s", errs[0].Detail())
		}
		if row := env.fake.AgentWorkOf(id); row != nil {
			t.Errorf("a refused write must save nothing, send_errors included, got %+v", row)
		}
	})

	// A Flightdeck older than all six refuses all six, and each is reported on
	// its own attribute, in the API's order, which puts send_incidents after
	// send_errors and before wait_for_checks although it came last.
	t.Run("Flightdeck older than all six, all sent", func(t *testing.T) {
		env := newTestEnv(t, "agent_work")
		env.requireFake(t)
		env.fake.SetAgentWorkRelease(flightdecktest.AgentWorkBeforeAutoMerge)
		c, id := newProject(t, env)
		diags := write(t, c, id, agentWorkModel{Models: noModels, AutoMerge: types.BoolValue(false), SendCIFailures: types.BoolValue(false),
			SendErrors: types.BoolValue(false), SendIncidents: types.BoolValue(false), WaitForChecks: types.BoolValue(true)})
		errs := diags.Errors()
		if len(errs) != 6 {
			t.Fatalf("expected exactly six errors, got %v", diags)
		}
		wantUnsupported(t, errs[0], "models", "the choice of AI model for each kind of work")
		wantUnsupported(t, errs[1], "auto_merge", "auto-merge for agent pull requests")
		wantUnsupported(t, errs[2], "send_ci_failures", "sending CI failures to agents")
		wantUnsupported(t, errs[3], "send_errors", "sending errors to agents")
		wantUnsupported(t, errs[4], "send_incidents", "sending incidents to agents")
		wantUnsupported(t, errs[5], "wait_for_checks", "the choice of whether agents wait for CI")
		for _, e := range errs {
			if !strings.Contains(e.Detail(), "unknown keys: auto_merge, models, send_ci_failures, send_errors, send_incidents, wait_for_checks") {
				t.Errorf("detail does not carry the API's refusal:\n%s", e.Detail())
			}
		}
	})

	// A Flightdeck that has send_errors but neither models nor send_incidents,
	// sent both: two errors, one on each, in the API's order.
	t.Run("Flightdeck older than both of the last two, both sent", func(t *testing.T) {
		env := newTestEnv(t, "agent_work")
		env.requireFake(t)
		env.fake.SetAgentWorkRelease(flightdecktest.AgentWorkWithSendErrors)
		c, id := newProject(t, env)
		errs := write(t, c, id, agentWorkModel{SendIncidents: types.BoolValue(true), Models: noModels,
			SendErrors: types.BoolValue(true)}).Errors()
		if len(errs) != 2 {
			t.Fatalf("expected exactly two errors, got %v", errs)
		}
		wantUnsupported(t, errs[0], "models", "the choice of AI model for each kind of work")
		wantUnsupported(t, errs[1], "send_incidents", "sending incidents to agents")
	})

	t.Run("older Flightdeck, the read fails", func(t *testing.T) {
		env := newTestEnv(t, "agent_work")
		env.requireFake(t)
		env.fake.SetAgentWorkSendIncidentsSupported(false)
		c, id := newProject(t, env)
		readFailsAfterRefusal(env, id)
		diags := write(t, c, id, agentWorkModel{SendIncidents: types.BoolValue(true)})
		errs := diags.Errors()
		if len(errs) != 1 {
			t.Fatalf("expected exactly one error, got %v", diags)
		}
		if got := errs[0].Summary(); got != "Flightdeck refused the agent work settings" {
			t.Errorf("summary = %q", got)
		}
		if got := at(errs[0]); !got.Equal(blockPath) {
			t.Errorf("reported at %s, want %s", got, blockPath)
		}
		detail := errs[0].Detail()
		for _, want := range []string{"unknown key: send_incidents", agentWorkSendIncidentsUnknownNote} {
			if !strings.Contains(detail, want) {
				t.Errorf("detail does not carry %q:\n%s", want, detail)
			}
		}
		// The other five are in the settable list, not refused.
		for _, note := range []string{agentWorkModelsUnknownNote, agentWorkAutoMergeUnknownNote, agentWorkSendCIFailuresUnknownNote,
			agentWorkSendErrorsUnknownNote, agentWorkWaitForChecksUnknownNote} {
			if strings.Contains(detail, note) {
				t.Errorf("a refusal that lists a setting as settable must not carry its note:\n%s", detail)
			}
		}
	})

	t.Run("a Flightdeck with send_incidents refuses something else", func(t *testing.T) {
		env := newTestEnv(t, "agent_work")
		env.requireFake(t)
		c, id := newProject(t, env)
		// More than the stored daily budget (10), which Flightdeck refuses.
		diags := write(t, c, id, agentWorkModel{SendIncidents: types.BoolValue(true), TaskMaxUSD: types.Float64Value(20)})
		errs := diags.Errors()
		if len(errs) != 1 {
			t.Fatalf("expected exactly one error, got %v", diags)
		}
		if got := errs[0].Summary(); got != "Flightdeck refused the agent work settings" {
			t.Errorf("summary = %q", got)
		}
		detail := errs[0].Detail()
		if !strings.Contains(detail, "can't be more than the daily budget") {
			t.Errorf("detail does not carry the API's refusal:\n%s", detail)
		}
		if strings.Contains(detail, "older than the release") || strings.Contains(strings.ToLower(detail), "upgrade") {
			t.Errorf("a Flightdeck that knows send_incidents must not be told to upgrade:\n%s", detail)
		}
		if got := at(errs[0]); got.Equal(sendPath) {
			t.Errorf("a refusal of another setting must not land on send_incidents")
		}
		if row := env.fake.AgentWorkOf(id); row != nil {
			t.Errorf("a refused write must save nothing, got %+v", row)
		}
	})
}

// refusesAsUnknown and agentWorkUnknownNotes read the keys an unknown-key
// refusal names, in Flightdeck's words, and never the settable list after
// them. send_incidents is a prefix of send_incidents_since, so a refusal of
// the read-only key alone is not a refusal of the setting.
func TestRefusesAsUnknown_sendIncidents(t *testing.T) {
	refusal := func(code, msg string) error {
		return &client.Error{Method: "PATCH", Path: "/projects/4/agent-work", Status: 422, Code: code, Message: msg}
	}
	settable := " (settable: enabled, kinds, models, auto_merge, send_ci_failures, send_errors, send_incidents, wait_for_checks, label_id)"
	cases := []struct {
		name string
		err  error
		// incidents is whether the refusal names send_incidents.
		incidents bool
		want      string
	}{
		{"one key", refusal(client.CodeInvalidAttribute, "unknown key: send_incidents"+settable), true,
			"\n\n" + agentWorkSendIncidentsUnknownNote},
		{"all six keys", refusal(client.CodeInvalidAttribute,
			"unknown keys: auto_merge, models, send_ci_failures, send_errors, send_incidents, wait_for_checks"+settable), true,
			"\n\n" + agentWorkModelsUnknownNote + "\n\n" + agentWorkAutoMergeUnknownNote + "\n\n" + agentWorkSendCIFailuresUnknownNote +
				"\n\n" + agentWorkSendErrorsUnknownNote + "\n\n" + agentWorkSendIncidentsUnknownNote + "\n\n" + agentWorkWaitForChecksUnknownNote},
		{"the last two", refusal(client.CodeInvalidAttribute, "unknown keys: models, send_incidents"+settable), true,
			"\n\n" + agentWorkModelsUnknownNote + "\n\n" + agentWorkSendIncidentsUnknownNote},
		{"several, some left out", refusal(client.CodeInvalidAttribute, "unknown keys: alpha, send_incidents and 4 more"+settable), true,
			"\n\n" + agentWorkSendIncidentsUnknownNote},
		{"only the read-only time", refusal(client.CodeInvalidAttribute, "unknown key: send_incidents_since"+settable), false, ""},
		{"another key, all settable", refusal(client.CodeInvalidAttribute, "unknown key: zebra"+settable), false, ""},
		{"a type error", refusal(client.CodeInvalidAttribute, `send_incidents must be true or false, got "true"`), false, ""},
		{"a rule", refusal(client.CodeValidationFailed, "unknown key: send_incidents"), false, ""},
		{"not a 422", &client.Error{Status: 409, Code: client.CodeStaleObject, Message: "unknown key: send_incidents"}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := refusesAsUnknown(tc.err, "send_incidents"); got != tc.incidents {
				t.Errorf("refusesAsUnknown(send_incidents) = %t, want %t", got, tc.incidents)
			}
			if got := agentWorkUnknownNotes(tc.err); got != tc.want {
				t.Errorf("agentWorkUnknownNotes = %q, want %q", got, tc.want)
			}
		})
	}
}

// Flightdeck is upgraded to send_incidents, or rolled back below it, between
// the plan and the apply, as a saved plan applied later can see. An unset
// send_incidents is never sent, so the apply keeps the value the plan promised
// rather than fail with "Provider produced inconsistent result", and the next
// refresh adopts the server's value without planning anything.
func TestProjectAgentWork_sendIncidentsUnsetSurvivesAServerChangeDuringApply(t *testing.T) {
	cases := []struct {
		name string
		// before is whether Flightdeck has send_incidents at plan time.
		before bool
		// block is whether the configuration has an agent_work block (one
		// that leaves send_incidents unset) or none at all.
		block bool
	}{
		{name: "upgraded, block without send_incidents", before: false, block: true},
		{name: "rolled back, block without send_incidents", before: true, block: true},
		{name: "upgraded, no block", before: false, block: false},
		{name: "rolled back, no block", before: true, block: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, "agent_work")
			env.requireFake(t)
			env.fake.SetAgentWorkSendIncidentsSupported(tc.before)
			identifier := randIdentifier()
			var id string
			config := func(name string, n int) string {
				body := fmt.Sprintf("  name = %q", name)
				if tc.block {
					body += fmt.Sprintf("\n  agent_work = {\n    max_in_progress = %d\n  }", n)
				}
				return projectConfig(env, identifier, body)
			}
			// The value state holds before the change, and the one Flightdeck
			// reports after it.
			check := func(supported bool) resource.TestCheckFunc {
				if supported {
					return resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false")
				}
				return resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_incidents")
			}
			runTest(t, resource.TestCase{
				Steps: []resource.TestStep{
					{Config: config("Server change", 2), Check: resource.ComposeAggregateTestCheckFunc(captureAttr(projectRes, "id", &id), check(tc.before))},
					{
						// The change lands after the plan, just before the write
						// that touches the project: its agent-work PATCH, or with
						// no block, the project PATCH ahead of the agent-work read.
						PreConfig: func() {
							route := fmt.Sprintf("/api/v1/projects/%s", id)
							if tc.block {
								route += "/agent-work"
							}
							env.fake.OnNextRequest("PATCH", route, func() { env.fake.SetAgentWorkSendIncidentsSupported(!tc.before) })
						},
						Config: config("Server change renamed", 3),
						// The plan's value, kept.
						Check: check(tc.before),
					},
					{
						// The refresh adopts what Flightdeck now reports, and
						// plans nothing for it.
						Config: config("Server change renamed", 3),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
						Check: check(!tc.before),
					},
				},
			})
		})
	}
}

// A configured send_incidents gets no such allowance: a Flightdeck rolled
// back below the setting between the plan and the apply refuses the write,
// and the apply fails saying so.
func TestProjectAgentWork_sendIncidentsConfiguredMeetsARollbackDuringApply(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	identifier := randIdentifier()
	var id string
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: sendIncidentsConfig(env, identifier, `    send_incidents = false`), Check: captureAttr(projectRes, "id", &id)},
			{
				PreConfig: func() {
					env.fake.OnNextRequest("PATCH", fmt.Sprintf("/api/v1/projects/%s/agent-work", id), func() {
						env.fake.SetAgentWorkSendIncidentsSupported(false)
					})
				},
				Config:      sendIncidentsConfig(env, identifier, `    send_incidents = true`),
				ExpectError: regexMust(`This Flightdeck does not support agent_work\.send_incidents yet`),
			},
		},
	})
}

// keepUnsetAsPlanned changes send_incidents in the result only when the
// configuration leaves it unset and the plan knew its value, and never
// touches the other newer settings.
func TestKeepUnsetSendIncidentsAsPlanned(t *testing.T) {
	ctx := t.Context()
	on, off := types.BoolValue(true), types.BoolValue(false)
	obj := func(v types.Bool) types.Object {
		return agentWorkObj(t, &agentWorkModel{SendIncidents: v, SendErrors: on, AutoMerge: on, SendCIFailures: on, WaitForChecks: off,
			MaxInProgress: types.Int64Value(3)})
	}
	cases := []struct {
		name                   string
		config, planned, after types.Object
		want                   types.Bool
	}{
		{"unset, the plan had null, the server says false", obj(types.BoolNull()), obj(types.BoolNull()), obj(off), types.BoolNull()},
		{"unset, the plan had false, the server says null", obj(types.BoolNull()), obj(off), obj(types.BoolNull()), off},
		{"no block, the plan had null", types.ObjectNull(agentWorkAttrTypes), obj(types.BoolNull()), obj(off), types.BoolNull()},
		{"unset, the plan did not know", obj(types.BoolNull()), obj(types.BoolUnknown()), obj(off), off},
		{"configured true, the server says false", obj(on), obj(on), obj(off), off},
		{"configured false, the server says null", obj(off), obj(off), obj(types.BoolNull()), types.BoolNull()},
		{"configured but not known until apply", obj(types.BoolUnknown()), obj(types.BoolUnknown()), obj(on), on},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var diags diag.Diagnostics
			out := keepUnsetAsPlanned("send_incidents", tc.config, tc.planned, tc.after, &diags)
			if diags.HasError() {
				t.Fatalf("errors: %v", diags.Errors())
			}
			var got agentWorkModel
			diags.Append(out.As(ctx, &got, objectAsOptions)...)
			if !got.SendIncidents.Equal(tc.want) {
				t.Errorf("send_incidents = %v, want %v", got.SendIncidents, tc.want)
			}
			if got.MaxInProgress.ValueInt64() != 3 || !got.SendErrors.Equal(on) || !got.AutoMerge.Equal(on) || !got.SendCIFailures.Equal(on) ||
				!got.WaitForChecks.Equal(off) {
				t.Errorf("the rest of the block changed: %+v", got)
			}
		})
	}
	// Each newer setting is corrected on its own: an unset send_incidents the
	// server changed is kept as planned while a configured send_errors is
	// left as the server reports it.
	var diags diag.Diagnostics
	config := agentWorkObj(t, &agentWorkModel{SendErrors: on, SendIncidents: types.BoolNull(), MaxInProgress: types.Int64Value(3)})
	planned := agentWorkObj(t, &agentWorkModel{SendErrors: on, SendIncidents: types.BoolNull(), MaxInProgress: types.Int64Value(3)})
	after := agentWorkObj(t, &agentWorkModel{SendErrors: off, SendIncidents: off, MaxInProgress: types.Int64Value(3)})
	out := after
	for _, setting := range agentWorkNewerSettings {
		out = keepUnsetAsPlanned(setting.key, config, planned, out, &diags)
	}
	var got agentWorkModel
	diags.Append(out.As(ctx, &got, objectAsOptions)...)
	if diags.HasError() {
		t.Fatalf("errors: %v", diags.Errors())
	}
	if !got.SendIncidents.IsNull() || !got.SendErrors.Equal(off) {
		t.Errorf("want send_incidents kept as planned (null) and send_errors as reported (false), got %v and %v",
			got.SendIncidents, got.SendErrors)
	}
}

// A change elsewhere in the project plans an unset send_incidents as the
// value in state, not "known after apply", and so leaves the settings'
// lock_version known too. On an older Flightdeck that value is null.
func TestProjectAgentWork_sendIncidentsUnsetStaysKnownOnARename(t *testing.T) {
	for _, supported := range []bool{true, false} {
		t.Run(fmt.Sprintf("Flightdeck has send_incidents: %t", supported), func(t *testing.T) {
			env := newTestEnv(t, "agent_work")
			env.requireFake(t)
			env.fake.SetAgentWorkSendIncidentsSupported(supported)
			identifier := randIdentifier()
			config := func(name string) string {
				return projectConfig(env, identifier, fmt.Sprintf(`
  name = %q
  agent_work = {
    max_in_progress = 2
  }`, name))
			}
			var want knownvalue.Check = knownvalue.Null()
			if supported {
				want = knownvalue.Bool(false)
			}
			runTest(t, resource.TestCase{
				Steps: []resource.TestStep{
					{Config: config("Known")},
					{
						Config: config("Known renamed"),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate),
								plancheck.ExpectKnownValue(projectRes, tfjsonpath.New("agent_work").AtMapKey("send_incidents"), want),
								plancheck.ExpectKnownValue(projectRes, tfjsonpath.New("agent_work").AtMapKey("lock_version"), knownvalue.Int64Exact(1)),
							},
						},
					},
				},
			})
		})
	}
}

// agentWorkSettingRefused decides from the read after a refusal, never from
// the API's wording: only a 422 to a write that sent send_incidents, from a
// Flightdeck whose read has no send_incidents, is the server being too old
// for it. agentWorkRefusedSettings lists every newer setting that holds for,
// in the API's order.
func TestAgentWorkSendIncidentsRefused(t *testing.T) {
	on := true
	knowsAll := &client.AgentWork{Models: map[string]string{}, AutoMerge: &on, SendCIFailures: &on, WaitForChecks: &on, SendErrors: &on,
		SendIncidents: &on}
	knowsFive := &client.AgentWork{Models: map[string]string{}, AutoMerge: &on, SendCIFailures: &on, WaitForChecks: &on, SendErrors: &on}
	olderThanAll := &client.AgentWork{}
	unknownKey := &client.Error{Method: "PATCH", Path: "/projects/4/agent-work", Status: 422, Code: client.CodeInvalidAttribute,
		Message: "unknown key: send_incidents (settable: enabled, kinds, models, auto_merge, send_ci_failures, send_errors, " +
			"wait_for_checks, label_id, accept_machine_labels, research_label_id, agent_account_id, base_ref, max_in_progress, " +
			"daily_budget_usd, task_max_usd, task_max_minutes, queue_minutes, runbook)"}
	stale := &client.Error{Status: 409, Code: client.CodeStaleObject, Message: "send_incidents changed"}
	sent := client.Fields{"send_incidents": true}
	all := client.Fields{"send_incidents": true, "send_errors": true, "wait_for_checks": false, "send_ci_failures": true,
		"auto_merge": false, "models": map[string]string{}}
	cases := []struct {
		name    string
		current *client.AgentWork
		sent    client.Fields
		err     error
		want    bool
		refused []string
	}{
		{"older Flightdeck, sent", knowsFive, sent, unknownKey, true, []string{"send_incidents"}},
		{"older Flightdeck, sent false", knowsFive, client.Fields{"send_incidents": false}, unknownKey, true, []string{"send_incidents"}},
		{"older Flightdeck, sent with the others", knowsFive, all, unknownKey, true, []string{"send_incidents"}},
		{"older than all, all sent", olderThanAll, all, unknownKey, true,
			[]string{"models", "auto_merge", "send_ci_failures", "send_errors", "send_incidents", "wait_for_checks"}},
		{"older than all, only send_errors sent", olderThanAll, client.Fields{"send_errors": false}, unknownKey, false, []string{"send_errors"}},
		{"a Flightdeck that knows it", knowsAll, all, unknownKey, false, nil},
		{"not sent", knowsFive, client.Fields{"max_in_progress": int64(2)}, unknownKey, false, nil},
		{"not a 422", knowsFive, sent, stale, false, nil},
		{"no read", nil, sent, unknownKey, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentWorkSettingRefused(agentWorkSendIncidents, tc.current, tc.sent, tc.err); got != tc.want {
				t.Fatalf("agentWorkSettingRefused = %t, want %t", got, tc.want)
			}
			var keys []string
			for _, setting := range agentWorkRefusedSettings(tc.current, tc.sent, tc.err) {
				keys = append(keys, setting.key)
			}
			if strings.Join(keys, ",") != strings.Join(tc.refused, ",") {
				t.Fatalf("agentWorkRefusedSettings = %v, want %v", keys, tc.refused)
			}
		})
	}
}

// Creating a project that sets all six newer settings on a Flightdeck older
// than all of them gives six warnings, one on each attribute, and no error,
// so the new project isn't tainted. Once Flightdeck is upgraded to the newest
// release, the next apply is an update of the same project.
func TestProjectAgentWork_everyNewerSettingWithSendIncidentsAtCreateOnAFlightdeckOlderThanAll(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	env.fake.SetAgentWorkRelease(flightdecktest.AgentWorkBeforeAutoMerge)
	identifier := randIdentifier()
	config := sendIncidentsConfig(env, identifier, "    max_in_progress  = 2\n    models           = { \"research\" = \"opus-5-5\" }\n"+
		"    auto_merge       = true\n    send_ci_failures = true\n    send_errors      = true\n    send_incidents   = true\n"+
		"    wait_for_checks  = false")
	keys := []string{"models", "auto_merge", "send_ci_failures", "send_errors", "send_incidents", "wait_for_checks"}
	recorded := runTestRecordingApplyDiagnostics(t, resource.TestCase{
		Steps: []resource.TestStep{
			{Config: config, ExpectNonEmptyPlan: true},
			{
				PreConfig: func() { env.fake.SetAgentWorkRelease(flightdecktest.AgentWorkWithSendIncidents) },
				Config:    config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate)},
				},
				ConfigStateChecks: []statecheck.StateCheck{modelsAre(projectRes, map[string]string{"research": "opus-5-5"})},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectRes, "agent_work.auto_merge", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_ci_failures", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_errors", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "true"),
					resource.TestCheckResourceAttr(projectRes, "agent_work.wait_for_checks", "false"),
				),
			},
			{Config: config, PlanOnly: true},
		},
	})
	if errs := recorded.bySeverity(tfprotov6.DiagnosticSeverityError); len(errs) != 0 {
		t.Errorf("no apply may fail, got %d error(s): %s", len(errs), describeWithPaths(errs))
	}
	warnings := recorded.bySeverity(tfprotov6.DiagnosticSeverityWarning)
	for _, key := range keys {
		at := tftypes.NewAttributePath().WithAttributeName("agent_work").WithAttributeName(key)
		if !diagnosticAt(warnings, "This Flightdeck does not support agent_work."+key+" yet", at, "The project was created") {
			t.Errorf("no create-time warning on agent_work.%s: %s", key, describeWithPaths(warnings))
		}
	}
	unsupported := 0
	for _, w := range warnings {
		if strings.HasPrefix(w.Summary, "This Flightdeck does not support") {
			unsupported++
		}
	}
	if unsupported != len(keys) {
		t.Errorf("want %d warnings about unsupported settings, got %d: %s", len(keys), unsupported, describeWithPaths(warnings))
	}
}

// Flightdeck is upgraded from below auto_merge to the newest release, or
// rolled back from the newest to below auto_merge, between the plan and the
// apply: all six newer settings change at once. Left unset, each keeps the
// value the plan promised, and the next refresh adopts the server's for all
// of them without planning anything.
func TestProjectAgentWork_everyNewerSettingWithSendIncidentsUnsetSurvivesAServerChangeDuringApply(t *testing.T) {
	release := func(all bool) flightdecktest.AgentWorkRelease {
		if all {
			return flightdecktest.AgentWorkWithSendIncidents
		}
		return flightdecktest.AgentWorkBeforeAutoMerge
	}
	for _, before := range []bool{false, true} {
		t.Run(fmt.Sprintf("Flightdeck has them at plan time: %t", before), func(t *testing.T) {
			env := newTestEnv(t, "agent_work")
			env.requireFake(t)
			env.fake.SetAgentWorkRelease(release(before))
			identifier := randIdentifier()
			var id string
			config := func(name string, n int) string {
				return projectConfig(env, identifier, fmt.Sprintf("  name = %q\n  agent_work = {\n    max_in_progress = %d\n  }", name, n))
			}
			check := func(all bool) ([]statecheck.StateCheck, resource.TestCheckFunc) {
				if all {
					return []statecheck.StateCheck{modelsAre(projectRes, map[string]string{})}, resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(projectRes, "agent_work.auto_merge", "false"),
						resource.TestCheckResourceAttr(projectRes, "agent_work.send_ci_failures", "false"),
						resource.TestCheckResourceAttr(projectRes, "agent_work.send_errors", "false"),
						resource.TestCheckResourceAttr(projectRes, "agent_work.send_incidents", "false"),
						resource.TestCheckResourceAttr(projectRes, "agent_work.wait_for_checks", "true"),
					)
				}
				return []statecheck.StateCheck{modelsNull(projectRes)}, resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.auto_merge"),
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_ci_failures"),
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_errors"),
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_incidents"),
					resource.TestCheckNoResourceAttr(projectRes, "agent_work.wait_for_checks"),
				)
			}
			beforeState, beforeCheck := check(before)
			afterState, afterCheck := check(!before)
			runTest(t, resource.TestCase{
				Steps: []resource.TestStep{
					{
						Config:            config("Every change", 2),
						ConfigStateChecks: beforeState,
						Check:             resource.ComposeAggregateTestCheckFunc(captureAttr(projectRes, "id", &id), beforeCheck),
					},
					{
						PreConfig: func() {
							env.fake.OnNextRequest("PATCH", fmt.Sprintf("/api/v1/projects/%s/agent-work", id), func() {
								env.fake.SetAgentWorkRelease(release(!before))
							})
						},
						Config: config("Every change renamed", 3),
						// The plan's values, kept.
						ConfigStateChecks: beforeState,
						Check:             beforeCheck,
					},
					{
						Config: config("Every change renamed", 3),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
						ConfigStateChecks: afterState,
						Check:             afterCheck,
					},
				},
			})
		})
	}
}

// A project imported from a Flightdeck that has models but not send_incidents
// reads send_incidents as null and matches the state the apply left. A later
// change elsewhere plans it as that null, not "known after apply", and keeps
// the settings' lock_version known too.
func TestProjectAgentWork_sendIncidentsImportedFromAnOlderFlightdeck(t *testing.T) {
	env := newTestEnv(t, "agent_work")
	env.requireFake(t)
	env.fake.SetAgentWorkRelease(flightdecktest.AgentWorkWithModels)
	identifier := randIdentifier()
	config := func(name string) string {
		return projectConfig(env, identifier, fmt.Sprintf(`
  name = %q
  agent_work = {
    send_errors = true
  }`, name))
	}
	runTest(t, resource.TestCase{
		Steps: []resource.TestStep{
			{
				Config: config("Imported"),
				Check:  resource.TestCheckNoResourceAttr(projectRes, "agent_work.send_incidents"),
			},
			{
				ResourceName:            projectRes,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"features"},
			},
			{
				Config: config("Imported renamed"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(projectRes, plancheck.ResourceActionUpdate),
						plancheck.ExpectKnownValue(projectRes, tfjsonpath.New("agent_work").AtMapKey("send_incidents"), knownvalue.Null()),
						plancheck.ExpectKnownValue(projectRes, tfjsonpath.New("agent_work").AtMapKey("send_errors"), knownvalue.Bool(true)),
						plancheck.ExpectKnownValue(projectRes, tfjsonpath.New("agent_work").AtMapKey("lock_version"), knownvalue.Int64Exact(1)),
					},
				},
			},
		},
	})
}
