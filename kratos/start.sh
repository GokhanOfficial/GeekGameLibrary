#!/bin/sh
# Entry point of the bundled Kratos: derives everything that depends on the
# public address from GGL_BASE_URL, migrates the database and starts the server.
set -eu

base=${GGL_BASE_URL:?}
base=${base%/}
case $base in
  http://* | https://*) ;;
  *) echo "GGL_BASE_URL must start with https:// or http://" >&2; exit 1 ;;
esac
host=${base#*://}
host=${host%%/*}
host=${host%%:*}
if [ "${#SECRETS_CIPHER}" -ne 32 ] || [ "${#SECRETS_COOKIE}" -lt 32 ]; then
  echo "KRATOS_SECRET_COOKIE and KRATOS_SECRET_CIPHER must be 32 characters each (openssl rand -hex 16)" >&2
  exit 1
fi

export SERVE_PUBLIC_BASE_URL="$base/_auth/"
export SELFSERVICE_DEFAULT_BROWSER_RETURN_URL="$base/"
export SELFSERVICE_FLOWS_LOGIN_UI_URL="$base/login"
export SELFSERVICE_FLOWS_REGISTRATION_UI_URL="$base/login"
export SELFSERVICE_FLOWS_SETTINGS_UI_URL="$base/settings"
export SELFSERVICE_FLOWS_LOGOUT_AFTER_DEFAULT_BROWSER_RETURN_URL="$base/login"
export SELFSERVICE_METHODS_PASSKEY_CONFIG_RP_ID="$host"
export SELFSERVICE_METHODS_PASSKEY_CONFIG_RP_ORIGINS="$base"

config=/etc/config/kratos/kratos.yml
kratos migrate sql -e --yes -c "$config"
exec kratos serve -c "$config"
