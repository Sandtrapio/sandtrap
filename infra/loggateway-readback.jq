# Stage 1 read-back check for the log ingest gateway (SB-164, ADR 0007).
#
# Input: a Loki query_range response. Argument: --arg markers "m1,m2", the
# distinct markers that were pushed. Run it with jq -r.
#
# For each marker it counts the log records (the .values of every stream) that
# contain it, how many of them sit in a stream with telemetry_origin="external",
# and how many in a stream that has a sandbox_id label. A marker passes only if
# it appears at least once, every copy is external and none has a sandbox_id.
# The last line is PASS only if every marker passes. A marker that is missing,
# or stored under another origin, or stored with a sandbox_id, fails.
[ .data.result[]? | .stream as $s | .values[] | {line: .[1], stream: $s} ] as $rows
| [ ($markers | split(","))[] as $m
    | [ $rows[] | select(.line | contains($m)) ] as $hits
    | { marker: $m,
        records: ($hits | length),
        external: ($hits | map(select(.stream.telemetry_origin == "external")) | length),
        sandbox_id: ($hits | map(select(.stream | has("sandbox_id"))) | length) }
    | . + { ok: (.records >= 1 and .external == .records and .sandbox_id == 0) }
  ]
| (.[] | "\(.marker) records=\(.records) external=\(.external) sandbox_id=\(.sandbox_id) \(if .ok then "ok" else "FAIL" end)"),
  (if length > 0 and all(.[]; .ok) then "PASS" else "FAIL" end)
