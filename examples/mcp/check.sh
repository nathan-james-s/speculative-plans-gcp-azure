#!/bin/sh
# Checks both MCP servers with the MCP Inspector's CLI mode, non-interactively
# (`make mcp-check`). It needs the local dev API with the sample estate running
# (`make dev-sample` in another terminal) and bin/iac (`make build`).
#
# Local server (iac mcp, stdio): tools/list, then list_units, check_source, plan,
# drift_check and generate_config (on import-example) on a copy of
# examples/sample-estate/local in its own git repository, committed and pushed
# to a local bare "origin" whose default branch is main: drift_check checks and
# records that branch's latest commit for the workspace.
# Remote endpoint (/mcp, streamable HTTP): tools/list, get_status and get_result
# of the run the local plan started, list_units of the workspace's recorded
# commit (latest and by revision), start_full_drift of the latest recorded
# commit (which must name it and its uploader) and by revision, and
# start_full_drift of a commit nobody recorded, which must refuse with a tool
# error that carries the data notice.
#
# Every value here is for the memory host only: "entra:dev-alice" is a
# development token the dev API accepts literally; no cloud is involved.
set -eu

: "${MCP_INSPECTOR_VERSION:?set MCP_INSPECTOR_VERSION (make mcp-check reads it from versions.env)}"
API="${IAC_API_URL:-http://127.0.0.1:8080}"
CONFIG=examples/mcp/inspector.json

fail() { echo "mcp-check: $*" >&2; exit 1; }

command -v npx >/dev/null 2>&1 || fail "npx was not found. The MCP Inspector needs Node.js (^22.23.4, ^24.22.1, or >=26.12.1); install it and run again."
command -v jq >/dev/null 2>&1 || fail "jq was not found; install it to check the Inspector's JSON output."
[ -x bin/iac ] || fail "bin/iac is missing; run make build."
curl -fsS "$API/healthz" >/dev/null 2>&1 || fail "no dev API at $API; start it with make dev-sample in another terminal."

inspect() { # server, then Inspector CLI arguments
	server=$1
	shift
	# The dev API allows 120 requests a minute per caller, and the runs the
	# local tools follow use a good part of that: a call refused for the rate
	# limit is retried once, after the window has passed.
	for attempt in 1 2; do
		if out=$(npx -y "@modelcontextprotocol/inspector@$MCP_INSPECTOR_VERSION" --cli --config "$CONFIG" --server "$server" --format json "$@" 2>"$ERR"); then
			rc=0
		else
			rc=$?
		fi
		cat "$ERR" >&2
		case "$out$(cat "$ERR")" in
		*'"rate_limited"'*)
			if [ "$attempt" -eq 1 ]; then
				echo "mcp-check: the dev API's rate limit was reached; waiting a minute" >&2
				sleep 61
				continue
			fi
			;;
		esac
		break
	done
	printf '%s\n' "$out"
	return "$rc"
}

# expect_tools SERVER NAME... fails unless tools/list names exactly these tools.
expect_tools() {
	server=$1
	shift
	want=$(printf '%s\n' "$@" | sort | tr '\n' ' ')
	got=$(inspect "$server" --method tools/list | jq -r '.result.tools[].name' | sort | tr '\n' ' ')
	[ "$got" = "$want" ] || fail "$server lists tools [$got], want [$want]"
	echo "ok  $server tools/list: $got"
}

# call SERVER TOOL ARG... prints the structured result; a tool error fails.
call() {
	server=$1
	tool=$2
	shift 2
	args=""
	for a in "$@"; do args="$args --tool-arg $a"; done
	# shellcheck disable=SC2086 # each argument is key=value without spaces
	out=$(inspect "$server" --method tools/call --tool-name "$tool" $args) ||
		fail "$server $tool failed (Inspector exit $?): $out"
	printf "%s\n" "$out" | jq -e '.result.isError != true and .result.structuredContent.data_notice != null' >/dev/null ||
		fail "$server $tool: unexpected result $out"
	echo "ok  $server $tool" >&2
	printf "%s\n" "$out" | jq '.result.structuredContent'
}

WORK=$(mktemp -d)
ORIGIN=$(mktemp -d)
ERR=$(mktemp)
trap 'rm -rf "$WORK" "$ORIGIN" "$ERR"' EXIT
cp -R examples/sample-estate/local/live examples/sample-estate/local/network-prod examples/sample-estate/local/import-example "$WORK/"
git -C "$WORK" init -q
git -C "$WORK" add .
git -C "$WORK" -c user.name=mcp-check -c user.email=mcp-check@example.invalid commit -q -m sample
git init -q --bare "$ORIGIN"
git -C "$ORIGIN" symbolic-ref HEAD refs/heads/main
git -C "$WORK" remote add origin "$ORIGIN"
git -C "$WORK" push -q origin HEAD:refs/heads/main
REV=$(git -C "$WORK" rev-parse HEAD)

expect_tools iac-local check_source drift_check generate_config get_result get_status list_units plan
call iac-local list_units "dir=$WORK/live" | jq -e '.units | index("live/app") != null' >/dev/null ||
	fail "list_units did not find live/app"
call iac-local check_source "dir=$WORK/live/app" | jq -e '.passed == true' >/dev/null ||
	fail "check_source did not pass on the sample"
RUN=$(call iac-local plan "dir=$WORK/live/app" | jq -r '.runs[0].run_id')
[ -n "$RUN" ] && [ "$RUN" != null ] || fail "plan returned no run ID"
call iac-local generate_config "dir=$WORK/import-example" |
	jq -e '.finished == true and (.generated | contains("resource \"terraform_data\" \"imported\""))' >/dev/null ||
	fail "generate_config returned no configuration for import-example"
call iac-local drift_check "dir=$WORK/live/network" mode=refresh_only |
	jq -e --arg rev "$REV" '.finished == true and .exit_code == 0 and .results[0].drift_code.revision == $rev' >/dev/null ||
	fail "drift_check of the pushed sample did not finish with no drift on commit $REV"

expect_tools specplan-remote get_result get_status list_units start_full_drift
call specplan-remote get_status "run_id=$RUN" | jq -e '.run.status == "succeeded"' >/dev/null ||
	fail "remote get_status of $RUN is not succeeded"
call specplan-remote get_result "run_id=$RUN" | jq -e '.result.units[0].summary.counts != null' >/dev/null ||
	fail "remote get_result of $RUN has no summary"

call specplan-remote list_units workspace=payments-dev | jq -e '.units | index("live/app") != null' >/dev/null ||
	fail "remote list_units of payments-dev's latest recorded commit did not find live/app"
call specplan-remote list_units "revision=$REV" workspace=payments-dev | jq -e '.units | index("live/app") != null' >/dev/null ||
	fail "remote list_units of commit $REV did not find live/app"
call specplan-remote start_full_drift scope=live/network workspace=payments-dev |
	jq -e --arg rev "$REV" '.run.id != null and .run.operation == "drift_full" and .drift_code.revision == $rev and .drift_code.uploaded_by == "entra:dev-alice"' >/dev/null ||
	fail "remote start_full_drift of the latest recorded commit did not start a run on $REV"
call specplan-remote start_full_drift "revision=$REV" scope=live/network workspace=payments-dev |
	jq -e '.run.id != null and .run.operation == "drift_full"' >/dev/null ||
	fail "remote start_full_drift of commit $REV started no run"

# A commit nobody recorded can't be checked: a tool error (Inspector exit 5)
# that carries the data notice when the Inspector prints the result.
set +e
out=$(inspect specplan-remote --method tools/call --tool-name start_full_drift \
	--tool-arg revision=0123abc --tool-arg scope=live/app --tool-arg workspace=payments-dev)
code=$?
set -e
[ "$code" -eq 5 ] || fail "start_full_drift of an unknown commit: Inspector exit $code, want 5 (tool error)"
if printf '%s\n' "$out" | jq -e '.result' >/dev/null 2>&1; then
	printf '%s\n' "$out" | jq -e '.result.isError == true and .result.structuredContent.data_notice != null and .result.structuredContent.check == "not_found"' >/dev/null ||
		fail "start_full_drift of an unknown commit: the tool error lacks the data notice: $out"
fi
echo "ok  specplan-remote start_full_drift of an unknown commit refused"
echo "mcp-check: both servers passed"
