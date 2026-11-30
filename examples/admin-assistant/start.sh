#!/bin/sh
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
set -eu
if [ "${ASSISTANT_EVAL:-0}" != 1 ]; then
    export PREVIEW_CONSOLE_WRITES="${PREVIEW_CONSOLE_WRITES:-1}"
fi
exec python3 -B "$(dirname "$0")/preview.py"
