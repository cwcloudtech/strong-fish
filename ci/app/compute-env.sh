#!/usr/bin/env bash

export APPS="ui api ui-and-mobile wiki"
export APP_PREFIX="sf"
export VERSION="$(grep -oE "^[0-9\.]+$" VERSION)"
export UI_VERSION="${VERSION}-mobile"
export VERSION_SHA="${VERSION}-${CI_COMMIT_SHORT_SHA}"
export SF_API_URL="https://api.strong-fish.com"
export SF_UI_URL="https://www.strong-fish.com"
export SF_DOC_URL="https://doc.strong-fish.com"
export SF_ABOUT_URL="https://doc.strong-fish.com/docs/about"
export SF_GIT_REPO_URL="https://gitlab.cwcloud.tech/oss/strong-fish"
# The CWCloud console root; the AI subscriptions screens link to <it>/signup.
# Overridable from the runner (a CI/CD variable of the same name wins).
export SF_CWCLOUD_CONSOLE_URL="${SF_CWCLOUD_CONSOLE_URL:-https://console.cwcloud.tech}"
export SF_CORS_ENABLED="off"
export SF_MAX_IMAGE_SIZE="2097152"
export SF_ACTIVATION_MODE="email"
# Lifetime of the assistant's per-prompt ai-agent-* tool key (swept into
# .env.sf.api by deploy.sh's SF_ grep). Default 2 in code.
export SF_AI_TOOL_KEY_TTL_HOURS="${SF_AI_TOOL_KEY_TTL_HOURS:-2}"

# Discord webhook for the API's own event notifications (sign-in/out, finished
# sessions, new posts). It reuses DISCORD_TOKEN_PUBLIC - the same runner secret
# ci/common/notif.sh posts deploy notices with - under the name the API reads
# (DISCORD_TOKEN, matching ~/uprodit). deploy.sh writes it into .env.sf.api.
export DISCORD_TOKEN="${DISCORD_TOKEN_PUBLIC:-}"
# The same for Slack (optional): with both, each notice goes to both.
export SLACK_TOKEN="${SLACK_TOKEN_PUBLIC:-}"

echo "VERSION=${VERSION}" > .env.ci
echo "VERSION_SHA=${VERSION_SHA}" >> .env.ci

# Mobile release-signing key (ai-instruct-128). MOBILE_KEYSTORE_BASE64 /
# MOBILE_KEYSTORE_PASSWORD / MOBILE_KEY_ALIAS / MOBILE_KEY_PASSWORD are
# GitLab CI/CD variables (masked, protected on main). Decoded to a file here
# because docker-compose-build.yml's build secret needs a path on disk;
# MOBILE_KEYSTORE_PASSWORD/MOBILE_KEY_ALIAS/MOBILE_KEY_PASSWORD are already
# plain env vars, so compose reads them directly. When the variable isn't
# set (e.g. a fork or local run), MOBILE_KEYSTORE_FILE stays unset and
# docker-compose-build.yml's default (/dev/null) keeps the build working
# with the debug-signing fallback.
if [[ -n "${MOBILE_KEYSTORE_BASE64:-}" ]]; then
  export MOBILE_KEYSTORE_FILE="$(pwd)/mobile-release.keystore"
  echo "${MOBILE_KEYSTORE_BASE64}" | base64 -d > "${MOBILE_KEYSTORE_FILE}"
fi

# docker-compose-build.yml sources these three straight from the
# environment (no `:-default` fallback available for compose secrets), so
# they must always be at least an empty string for local/fork bake runs
# where the real CI/CD variables aren't set.
export MOBILE_KEYSTORE_PASSWORD="${MOBILE_KEYSTORE_PASSWORD:-}"
export MOBILE_KEY_ALIAS="${MOBILE_KEY_ALIAS:-}"
export MOBILE_KEY_PASSWORD="${MOBILE_KEYSTORE_PASSWORD}"
