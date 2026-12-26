#!/bin/sh
# Prints the image tags a build is pushed under, comma-separated.
#
#   image-tags.sh <image> <commit> <ref type> <ref name>
#
# Used by both workflows. `latest` is the newest release and nothing else: it is
# what every compose file pulls by default, and it used to follow main, which
# put unreleased code on people's servers. A patch to an older release line
# must not take it back, so the tag is compared with every other one.
set -eu
image=$1 commit=$2 ref_type=$3 ref_name=$4

tags="$image:sha-$commit"
if [ "$ref_type" != tag ]; then
  echo "$tags,$image:main"
  exit
fi

version=${ref_name#v}
tags="$tags,$image:$version"
newest=$(
  { echo "$version"; git ls-remote --tags --refs origin 'v*' | sed 's|.*/v||'; } |
    grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -n 1
)
if [ "$version" = "$newest" ]; then
  tags="$tags,$image:latest"
fi
echo "$tags"
