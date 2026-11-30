#!/bin/sh
TOK=$(curl -s -m 5 -X POST -H 'Content-Type: application/json' \
  -d "{\"username\":\"admin\",\"password\":\"${AIRSIM_ADMIN_PASSWORD:?set AIRSIM_ADMIN_PASSWORD}\"}" \
  http://127.0.0.1:7575/api/auth/login | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
for i in 1 2 3 4;
do
  curl -s -m 6 -X POST -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
    -d '{"cmd":"AT+CLCC","timeout_ms":1500}' \
    http://127.0.0.1:7575/api/devices/DJ4G/actions/at
  echo
  sleep 1
done
