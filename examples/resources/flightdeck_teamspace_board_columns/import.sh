# Import by the teamspace's numeric id. The import takes in every column on the
# board, so the first plan after it shows the ones the configuration leaves out
# leaving `columns`. Applying that changes nothing on the board only when the
# columns your configuration leaves out are the ones Flightdeck would add
# anyway; otherwise it replaces them with those.
terraform import flightdeck_teamspace_board_columns.platform 12
