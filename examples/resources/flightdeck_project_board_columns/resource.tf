resource "flightdeck_project" "app" {
  name       = "Mobile App"
  identifier = "APP"
}

resource "flightdeck_state" "review" {
  project_id = flightdeck_project.app.id
  name       = "In Review"
  group      = "started"
}

resource "flightdeck_state" "qa" {
  project_id = flightdeck_project.app.id
  name       = "QA"
  group      = "started"
}

# Review and QA share one column. Every state left out keeps a column of its
# own, which Flightdeck adds; all_columns shows the whole board.
resource "flightdeck_project_board_columns" "app" {
  project_id = flightdeck_project.app.id

  columns = [
    {
      name      = "Checking"
      state_ids = [flightdeck_state.review.id, flightdeck_state.qa.id]
    },
  ]
}
