resource "flightdeck_project" "app" {
  name        = "Mobile App"
  identifier  = "APP"
  description = "The customer-facing mobile application"
  emoji       = "📱"
  network     = "private_project" # explicit members only; new projects are public

  # The deployed app this project belongs to (needs a workspace owner or admin
  # token). Optional: the first release event that names an app binds it.
  app = "mobile-app"

  # Only the feature keys listed here are managed; others keep their value.
  features = {
    intake = true
    errors = true
  }

  # terraform_managed defaults to true, which makes the settings Terraform owns
  # read only in Flightdeck's app (a change made there would be undone by the
  # next apply). Setting it needs a workspace owner or admin token.
}

# A project whose settings stay editable in Flightdeck's app. Before removing a
# project from Terraform without destroying it (a `removed` block or
# `terraform state rm`), apply terraform_managed = false like this, or it stays
# read only in the app.
resource "flightdeck_project" "sandbox" {
  name              = "Sandbox"
  identifier        = "SBX"
  terraform_managed = false
}

# Self-healing (workspace admins only). `rollback` is the loop's mode:
# "report" notes what it would do and never touches production, and "auto"
# lets Flightdeck roll production back by itself when every check passes.
# `monitor_rollback` lets an incident from a monitor trip the loop too, through
# a flightdeck_routing_key with self_healing_trigger on; "report" records what
# it would do first. `hotfix_incident_fixes` builds a fix that merges while an
# incident is open as a hotfix of the live release; a person still promotes it.
resource "flightdeck_project" "payments" {
  name       = "Payments"
  identifier = "PAY"

  self_healing = {
    feature_enabled        = true
    rollback               = "report"
    monitor_rollback       = "report"
    hotfix_incident_fixes  = true
    bake_minutes           = 30
    burn_rate              = 10.0
    max_rollbacks_per_hour = 2
  }
}

# Auto-promote (workspace owners and admins only) lets Flightdeck promote a
# project's release candidates to production by itself once every check
# passes. It needs auto-rollback as its safety net, and it goes to Flightdeck
# in the same request as self_healing. Each window part you set replaces only
# that part.
resource "flightdeck_project" "storefront" {
  name       = "Storefront"
  identifier = "STORE"

  self_healing = {
    feature_enabled = true
    rollback        = "auto"
  }

  auto_promote = {
    mode           = "deps_only" # only when every waiting change is a Dependabot update
    soak_hours     = 24
    heads_up_hours = 4
    window = {
      days      = ["mon", "tue", "wed", "thu"]
      start     = "09:00"
      end       = "15:00"
      time_zone = "America/Chicago"
    }
    freeze_dates = ["2030-12-24", "2030-12-31"] # [] clears the list
  }
}

# A project's Slack channel (project admins). Provisioning is asynchronous:
# enabling the channel enqueues the job, and `channel_id` and
# `provision_status` are filled in once it has run.
resource "flightdeck_project" "support" {
  name       = "Support"
  identifier = "SUP"

  slack_channel = {
    enabled = true
    name    = "team-support" # omit to use the project-name default

    # "link" uses a channel that already exists and never invites anyone.
    # For a private channel, invite the Flightdeck app to it in Slack first.
    # "create" makes a new channel and invites the project's members. Leave
    # it out to keep whatever the project already has.
    mode = "link"

    # Only the categories listed here are managed; the API merges them, so
    # removing one leaves it as it is rather than restoring its default.
    event_filter = {
      logged        = true
      field_changed = false
    }
  }
}

# Agent work (workspace owners and admins only) lets AutoPilot agents take the
# work items a person marks with the agent label, and open pull requests for
# them. A flightdeck_label in the project depends on the project, so pointing
# label_id at one would be a dependency cycle; for a project that already
# exists, the label takes its project_id from a data source instead.
data "flightdeck_project" "billing" {
  identifier = "BILL"
}

resource "flightdeck_label" "agent_ready" {
  project_id = data.flightdeck_project.billing.id
  name       = "agent-ready"
}

# A second label sends an item to an agent for research first, rather than to
# be built. It must be a different label from the agent label, and it only
# sends work while research is one of the project's kinds.
resource "flightdeck_label" "research_first" {
  project_id = data.flightdeck_project.billing.id
  name       = "research-first"
}

# The service account agents work as. It needs a project role that can edit
# work items, because a claimed item is assigned to it.
data "flightdeck_workspace_member" "agent" {
  email = "agent-bot@example.com"
}

resource "flightdeck_project_member" "agent" {
  project_id = data.flightdeck_project.billing.id
  user_id    = data.flightdeck_workspace_member.agent.id
  role       = "member"
}

resource "flightdeck_project" "billing" {
  name       = "Billing"
  identifier = "BILL"

  agent_work = {
    enabled = true
    # Add a kind only once AutoPilot allows it for the project.
    kinds             = ["implement-work-item", "fix-error", "research"]
    label_id          = flightdeck_label.agent_ready.id
    research_label_id = flightdeck_label.research_first.id
    agent_account_id  = data.flightdeck_workspace_member.agent.id
    max_in_progress   = 1
    daily_budget_usd  = 10
    task_max_usd      = 2.5 # whole cents: more decimal places fail the plan
    # Ask AutoPilot to turn on GitHub auto-merge for the agents' pull
    # requests. AutoPilot's app and the repository must allow it too, and
    # GitHub merges only once the required checks and reviews pass.
    auto_merge = true
    # Send items Flightdeck files for failed CI runs to an agent without
    # waiting for a person to add the agent label. Only workflows on the
    # GitHub integration's ci_workflows list count.
    send_ci_failures = true
    # Send items Flightdeck's error alert rules file to an agent as
    # fix-error, without waiting for a person to add the agent label. It
    # needs "fix-error" in kinds, and only items filed after it is turned on
    # count.
    send_errors = true
    # Send the work item self-healing files for an incident to an agent as an
    # urgent fix-error, without waiting for a person to add the agent label.
    # It needs "fix-error" in kinds, and only items filed after it is turned
    # on count.
    send_incidents = true
    # Don't have agents wait for CI (on by default): for a repository whose
    # CI takes longer than an agent should wait. The agent finishes once it
    # has pushed, and Flightdeck re-runs or follows up on a failed run itself
    # for workflows on the GitHub integration's ci_workflows list.
    wait_for_checks = false
    # The AI model each kind of work runs on. A kind left out uses
    # AutoPilot's default. Flightdeck names the models it offers, and
    # refuses one it doesn't. Opus spends the budget faster than Sonnet.
    models = {
      "implement-work-item" = "opus-5-5"
      "research"            = "sonnet-5-5"
    }
  }
}
