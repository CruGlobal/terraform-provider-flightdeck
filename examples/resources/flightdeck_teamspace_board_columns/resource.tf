resource "flightdeck_project" "app" {
  name       = "Mobile App"
  identifier = "APP"
}

resource "flightdeck_state" "review" {
  project_id = flightdeck_project.app.id
  name       = "In Review"
  group      = "started"
}

resource "flightdeck_teamspace" "platform" {
  name = "Platform"
}

resource "flightdeck_teamspace_project" "app" {
  teamspace_id = flightdeck_teamspace.platform.id
  project_id   = flightdeck_project.app.id
}

# A team's board has one column per status, which is a state name shared by
# the team's projects. Names match ignoring case and spaces at either end.
resource "flightdeck_teamspace_board_columns" "platform" {
  teamspace_id = flightdeck_teamspace.platform.id

  columns = [
    {
      name        = "Doing"
      state_names = ["In Progress", flightdeck_state.review.name]
    },
  ]

  # The team gets its statuses from its projects, so link the project first.
  depends_on = [flightdeck_teamspace_project.app]
}
