#!/bin/sh
# Builds the fitting engine that internal/dogma embeds. Needs only Docker.
# CI runs it too and fails when the file in the repository is another one.
set -eu
cd "$(dirname "$0")"
docker build --platform linux/amd64 "$@" --output type=local,dest=../internal/dogma .
