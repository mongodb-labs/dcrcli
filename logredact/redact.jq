# Input is one raw log line. Only generated status tokens and validated JSON
# reach stdout; jq diagnostics never enter SSH output or the archive.
def listed($names): . as $v | ($names | index($v)) != null;
def uint: type == "number" and . >= 0 and . <= 9007199254740991 and floor == .;
# map_values updates members in their input order, including empty containers.
def masked:
  if type == "object" or type == "array" then map_values(masked)
  else "###" end;
def event:
  if (.s | type == "string") and (.c | type == "string")
     and (.id | uint) and (.t."$date" | type == "string" and
       test($policy.timestampPattern))
  then . as $raw |
    (.id == 51803 and .c == "COMMAND" and .msg == "Slow query") as $slow |
    masked |
    .t."$date" = $raw.t."$date" | .id = ($raw.id | floor) |
    if ($raw.s | listed($policy.severities)) then .s = $raw.s else . end |
    if ($raw.c | listed($policy.components)) then .c = $raw.c else . end |
    if $slow then
      .msg = "Slow query" |
      if ($raw.attr | type) == "object" then
        reduce $policy.metrics[] as $key (.;
          if ($raw.attr[$key] | uint) then .attr[$key] = ($raw.attr[$key] | floor) else . end)
      else . end
    else . end
  else error("unsupported event") end;
if utf8bytelength > $limit then "oversized"
elif test("\\A[ \\t\\r]*\\z") then "blank"
else try (fromjson | event | tojson)
     catch "malformed"
end
