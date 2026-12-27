# Reads every stored event and says whether the replay $name was flagged by $rule at $level. The
# replay's sessions are those with a program started from its own sandbox. It prints rules and
# levels only, never a path.
([.[] | select(.kind == "proc.exec" and (.proc.exe // "" | contains("/" + $name + "/"))) | .session.id]
  | unique) as $sessions
| [.[] | select(.session.id as $id | any($sessions[]; . == $id))
    | .level as $l | .rules[]? | {rule: split("-")[0], level: $l}]
| unique
| if any(.[]; . == {rule: $rule, level: $level}) then "flagged"
  elif ($sessions | length) == 0 then "MISSED: no session recorded"
  elif length == 0 then "MISSED: no rule fired"
  else "MISSED: got " + (map(.rule + " " + .level) | join(", "))
  end
