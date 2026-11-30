#!/bin/sh
TOK=$(curl -s -X POST -H 'Content-Type: application/json' \
  -d "{\"username\":\"admin\",\"password\":\"${AIRSIM_ADMIN_PASSWORD:?set AIRSIM_ADMIN_PASSWORD}\"}" \
  http://127.0.0.1:7575/api/auth/login | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
at() {
  printf '== %s\n' "$1"
  curl -s -X POST -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
    --data-binary "{\"cmd\":\"$1\",\"timeout_ms\":3000}" \
    http://127.0.0.1:7575/api/devices/DJ4G/actions/at
  echo
}
at 'AT+QCFG="usbcfg"'
at 'AT+QCFG="usbnet"'
at 'AT+QCFG=?'
