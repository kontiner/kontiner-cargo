#!/usr/bin/env bash
# Ends the permission to push that build.sh got. ../action.yml runs this.
set -euo pipefail
docker logout "$REGISTRY"
token=$(curl -fsS --retry 3 -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$CARGO_URL" | jq -r .value)
jq -n --arg username "$USERNAME" '{username: $username}' |
  curl -fsS --retry 3 -X POST -H "Authorization: Bearer $token" --data-binary @- "$CARGO_URL/github/registry-logout"
