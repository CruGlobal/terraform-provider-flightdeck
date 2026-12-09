# Import by the project's numeric id. The import takes in every column on the
# board, so the first plan after it shows the ones the configuration leaves out
# leaving `columns`. Applying that changes nothing on the board only when the
# columns your configuration leaves out are the ones Flightdeck would add
# anyway; otherwise it replaces them with those.
terraform import flightdeck_project_board_columns.app 42
