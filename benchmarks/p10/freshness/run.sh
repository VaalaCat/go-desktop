#!/bin/bash
cd "$(dirname "$0")"
printf '1\n'|./bin/go-desktop-check --auto --save-screen
printf '%s\n' "$?" > status
