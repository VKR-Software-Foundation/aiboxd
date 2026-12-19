#!/usr/bin/env bash
# Run demo/stdin-probe.mjs against a live aiboxd.
#
# This is the shell half of the stdin measurement: it does not start, build, or
# configure a daemon. The operator runs `aiboxd -backend=real` (privileged,
# with assets) and points AIBOXD_URL at it — the same contract as
# conformance-guest and agent-demo.
#
# The probe is INSTRUMENTATION, not a feature: it answers whether kata-agent
# WriteStdin reaches an exec started on an earlier, now-closed dial (fact 1) and
# whether a process with StdinPort==0 / Terminal:false gets a writable stdin
# pipe at all (fact 2). It exits non-zero if any assertion failed.
#
# Both variables are REQUIRED and neither has a credential default:
#
#   AIBOXD_URL         the daemon's base URL. Defaults to
#                        http://127.0.0.1:8081, which is aiboxd's own default
#                        listen address.
#   AIBOXD_AUTH_TOKEN  the token the daemon was started with. There is no
#                        default: inventing one would present a credential the
#                        server was never started with, so it is refused instead
#                        (conformance/guest.mjs:42-45, Makefile conformance-guest).
#
# Neither value is printed. The probe itself redacts the token everywhere and
# exits 3 if it ever reaches its output.

set -euo pipefail

readonly DEFAULT_URL="http://127.0.0.1:8081"

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ -z "${AIBOXD_AUTH_TOKEN-}" ]]; then
  echo "FAILED: AIBOXD_AUTH_TOKEN is not set." >&2
  echo "        It must be the token aiboxd was started with (-auth-token or AIBOXD_AUTH_TOKEN);" >&2
  echo "        the daemon requires a bearer token on every request and refuses to start without one." >&2
  echo "        There is no default: a made-up token would only 401 every request." >&2
  exit 2
fi

# The daemon compares the configured token verbatim, so only a blank value is
# rejected here; a padded token is passed through and fails as it should.
if [[ -z "${AIBOXD_AUTH_TOKEN// /}" ]]; then
  echo "FAILED: AIBOXD_AUTH_TOKEN is set but blank." >&2
  exit 2
fi

export AIBOXD_URL="${AIBOXD_URL:-$DEFAULT_URL}"
export AIBOXD_AUTH_TOKEN

# Deliberately NOT validated here beyond non-empty: a malformed URL should
# surface as the SDK's own error, not be pre-judged by a second parser.
if [[ -z "${AIBOXD_URL// /}" ]]; then
  echo "FAILED: AIBOXD_URL is set but blank." >&2
  exit 2
fi

echo "running stdin probe against ${AIBOXD_URL}"
echo "the probe has NOT been run before this invocation; its output is the measurement"
echo

exec node "${here}/stdin-probe.mjs" "$@"
