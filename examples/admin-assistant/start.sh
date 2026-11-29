#!/bin/sh
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
set -eu
exec python3 -B "$(dirname "$0")/preview.py"
