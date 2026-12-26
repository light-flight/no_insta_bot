#!/usr/bin/env bash
# Disable tracing before reading secrets, even when invoked with bash -x.
set +x
set -euo pipefail
cd "$(dirname "$0")"

# Read only known settings. Never execute .env as shell code.
if [[ -f .env ]]; then
  while IFS='=' read -r key value || [[ -n "$key" ]]; do
    case "$key" in
      TELEGRAM_BOT_TOKEN|DEPLOY_HOST|DEPLOY_USER|DEPLOY_PORT|DEPLOY_KEY)
        printf -v "$key" '%s' "${value%$'\r'}" ;;
    esac
  done < .env
fi
: "${DEPLOY_HOST:?Set DEPLOY_HOST}" "${DEPLOY_USER:?Set DEPLOY_USER}"
[[ ${TELEGRAM_BOT_TOKEN:-} =~ ^[0-9]+:[A-Za-z0-9_-]+$ ]] || { echo "Invalid TELEGRAM_BOT_TOKEN" >&2; exit 1; }

ssh_cmd=(ssh -T -o BatchMode=yes -o StrictHostKeyChecking=yes -o ForwardAgent=no -p "${DEPLOY_PORT:-22}")
if [[ -n ${DEPLOY_KEY:-} ]]; then ssh_cmd+=(-i "$DEPLOY_KEY"); fi
ssh_cmd+=(-l "$DEPLOY_USER" -- "$DEPLOY_HOST")

tmp=$(mktemp -d)
trap 'rm -f "$tmp/no-insta-bot"; rmdir "$tmp"' EXIT
go test ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$tmp/no-insta-bot" .

# The build context contains only the executable and deployment manifests.
COPYFILE_DISABLE=1 tar -cf - Dockerfile .dockerignore compose.yaml -C "$tmp" no-insta-bot |
  "${ssh_cmd[@]}" 'set -e; umask 077; mkdir -p "$HOME/no-insta-bot"; cd "$HOME/no-insta-bot"; tar -xf -'

# The host directory is private. Compose mounts the file read-only for the non-root bot.
printf '%s\n' "$TELEGRAM_BOT_TOKEN" | "${ssh_cmd[@]}" '
  set -eu
  cd "$HOME/no-insta-bot"
  chmod 700 .
  umask 077
  secret=$(mktemp .token.XXXXXXXX)
  cat > "$secret"
  test -s "$secret"
  chmod 400 "$secret"
  if [ "$(id -u)" = 0 ]; then
    chown 65532:65532 "$secret"
  else
    export BOT_UID=$(id -u)
  fi
  mv -f "$secret" telegram-token
  docker compose up --build --force-recreate -d --wait bot
'
