#!/bin/sh
# Starts the bundled Ory Kratos exactly as docker-compose.yml defines it and
# checks the account script against it. Uses a compose project and volume of its
# own, so a running installation is not touched. Needs a .env file to exist
# (cp .env.example .env); its values are not used.
set -eu
cd "$(dirname "$0")/.."

GGL_BASE_URL=https://games.example.com
KRATOS_SECRET_COOKIE=$(openssl rand -hex 16)
KRATOS_SECRET_CIPHER=$(openssl rand -hex 16)
export GGL_BASE_URL KRATOS_SECRET_COOKIE KRATOS_SECRET_CIPHER

compose() { docker compose -p ggl-kratos-test --env-file /dev/null -f docker-compose.yml "$@"; }
user() { compose exec -T kratos sh /etc/config/kratos/user.sh "$@"; }
trap 'compose down --volumes >/dev/null 2>&1' EXIT
trap 'exit 1' INT TERM

fail() {
  echo "FAIL: $*" >&2
  compose logs --tail 30 kratos >&2
  exit 1
}

# login IDENTIFIER PASSWORD: prints the answer of Kratos, from inside the container.
login() {
  compose exec -T kratos sh -c '
    flow=$(wget -qO- http://127.0.0.1:4433/self-service/login/api | sed "s/^{\"id\":\"\([0-9a-f-]*\)\".*/\1/")
    wget -qO- --header "Content-Type: application/json" \
      --post-data "{\"method\":\"password\",\"identifier\":\"$1\",\"password\":\"$2\"}" \
      "http://127.0.0.1:4433/self-service/login?flow=$flow"' sh "$1" "$2" 2>/dev/null || true
}

compose up -d --no-deps --wait kratos
[ -z "$(docker port "$(compose ps -q kratos)")" ] || fail "a Kratos port is published"

printf 'alice@example.com\nalice\nfirst-secret-1\nfirst-secret-1\n' | user create --admin >/dev/null 2>&1 || fail "create"
login alice first-secret-1 | grep -q '"role":"admin"' || fail "sign in as the new administrator"
if login alice wrong-secret-1 | grep -q '"session"'; then fail "a wrong password was accepted"; fi
if printf 'alice@example.com\nalice\nfirst-secret-1\nfirst-secret-1\n' | user create >/dev/null 2>&1; then fail "a duplicate was created"; fi

printf 'second-secret-2\nsecond-secret-2\n' | user password alice@example.com >/dev/null 2>&1 || fail "password"
if login alice first-secret-1 | grep -q '"session"'; then fail "the old password still works"; fi
login alice second-secret-2 | grep -q '"role":"admin"' || fail "the new password does not work, or the role was lost"
user reset-2fa alice >/dev/null 2>&1 || fail "reset-2fa"
echo "bundled Kratos: ok"
