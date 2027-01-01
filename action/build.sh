#!/usr/bin/env bash
# Builds the image of an application, pushes it with a permission from Kontiner
# Cargo, and asks Kontiner Cargo to deploy it. ../action.yml runs this.
set -euo pipefail
cd "$DIRECTORY"
docker buildx inspect kontiner-cargo >/dev/null 2>&1 || docker buildx create --name kontiner-cargo --driver docker-container >/dev/null

# Sends a request to Kontiner Cargo, and prints the answer. GitHub signs who asks.
cargo() {
  local token status
  token=$(curl -fsS --retry 3 -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$CARGO_URL" | jq -r .value)
  status=$(curl -sS -o "$RUNNER_TEMP/answer.json" -w '%{http_code}' -X POST -H "Authorization: Bearer $token" --data-binary "$2" "$CARGO_URL/github/$1")
  if [ "$status" != 200 ]; then
    echo "::error::Kontiner Cargo refused $1: $(jq -r '.error.message // empty' "$RUNNER_TEMP/answer.json" 2>/dev/null || true) ($status)" >&2
    return 1
  fi
  cat "$RUNNER_TEMP/answer.json"
  rm "$RUNNER_TEMP/answer.json"
}

build=(docker buildx build --builder kontiner-cargo --platform linux/amd64 --provenance=false)

# The variables for the build. They are no secrets.
mkdir -p "$RUNNER_TEMP/variables"
cargo build-variables "" >"$RUNNER_TEMP/variables.json"
arguments=() plan=() secrets=()
for i in $(jq '.variables | keys[]' "$RUNNER_TEMP/variables.json"); do
  name=$(jq -r ".variables[$i].name" "$RUNNER_TEMP/variables.json")
  jq -j ".variables[$i].value" "$RUNNER_TEMP/variables.json" >"$RUNNER_TEMP/variables/$name"
  value=$(cat "$RUNNER_TEMP/variables/$name"; echo x) # x keeps the line ends before it
  value=${value%x}
  arguments+=(--build-arg "$name=$value")
  plan+=(--env "$name=$value")
  secrets+=(--secret "id=$name,src=$RUNNER_TEMP/variables/$name")
done

if [ -f Dockerfile ]; then
  build+=(--file Dockerfile "${arguments[@]}")
else
  echo "There is no Dockerfile, so Railpack finds out how to build this."
  name="railpack-v$RAILPACK-x86_64-unknown-linux-musl.tar.gz"
  curl -fsSL --retry 3 -o "$RUNNER_TEMP/$name" "https://github.com/railwayapp/railpack/releases/download/v$RAILPACK/$name"
  echo "$RAILPACK_SHA256  $RUNNER_TEMP/$name" | sha256sum --check --quiet
  mkdir -p "$RUNNER_TEMP/railpack"
  tar -xzf "$RUNNER_TEMP/$name" -C "$RUNNER_TEMP/railpack"
  "$RUNNER_TEMP/railpack/railpack" prepare . "${plan[@]}" --plan-out "$RUNNER_TEMP/railpack-plan.json"
  build+=(--build-arg "BUILDKIT_SYNTAX=$RAILPACK_FRONTEND" --file "$RUNNER_TEMP/railpack-plan.json")
  # Railpack takes them as secrets. The hash makes it build again when a value changes.
  build+=("${secrets[@]}" --build-arg "secrets-hash=$(sha256sum "$RUNNER_TEMP/variables.json" | cut -d ' ' -f 1)")
fi
"${build[@]}" --output type=cacheonly .

# Only now, so that the permission to push is as short as possible.
login=$(cargo registry-login "")
get() { jq -r ".$1" <<<"$login"; }
echo "::add-mask::$(get password)"
{ echo "registry=$(get registry)"; echo "username=$(get username)"; } >>"$GITHUB_OUTPUT"
get password | docker login "$(get registry)" --username "$(get username)" --password-stdin
"${build[@]}" --tag "$(get repository)/$IMAGE:$GITHUB_SHA" --metadata-file "$RUNNER_TEMP/image.json" --push .

digest=$(jq '{digest: ."containerimage.digest"}' "$RUNNER_TEMP/image.json")
# Once more after a pause: to send it twice deploys it once.
answer=$(cargo deploy "$digest" || { sleep 20; cargo deploy "$digest"; })
jq -r 'if .deployment then "::notice::Kontiner Cargo deploys this as \(.deployment.id)." else "::notice::This is not deployed. \(.notDeployed)" end' <<<"$answer"
