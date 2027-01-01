#!/bin/sh
# Prints install/box.yaml with the image of a release.
set -eu
image=${1:?usage: release-box.sh IMAGE@DIGEST}
box=$(dirname "$0")/../install/box.yaml
[ "$(grep -c '^  image: .* # CHANGE$' "$box")" = 1 ] || { echo "no image to change in $box" >&2; exit 1; }
sed "s|^  image: .* # CHANGE$|  image: $image|" "$box"
