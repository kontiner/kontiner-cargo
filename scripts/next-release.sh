#!/bin/sh
# Prints the tag of the next release of HEAD, or nothing if none is due: HEAD is
# released already, a newer commit is, or only documentation changed. Needs the
# full history with its tags. For a new minor or major version, push a tag
# by hand, such as v0.2.0. That has no image: the next release is v0.2.1.
set -eu

last=$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' | head -n 1 || true)
if [ -z "$last" ]; then
	echo v0.1.0
	exit
fi
# The checks of an older commit can end after those of a newer one.
if git merge-base --is-ancestor HEAD "$last"; then
	exit
fi
if git diff --quiet "$last" HEAD -- . ':(exclude)*.md'; then
	exit
fi
echo "${last%.*}.$((${last##*.} + 1))"
